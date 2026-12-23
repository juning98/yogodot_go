//go:build darwin

package hid

/*
#include "hid_darwin.h"
*/
import "C"

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"runtime/cgo"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"
)

// writeRetryGap / writeAttempts：写被接收器拒掉后，隔多久重发、最多发几次。
const (
	writeRetryGap = 2 * time.Millisecond
	writeAttempts = 4
)

// 写 goroutine 交回的哨兵值（IOReturn 都是 0 或 0xE... 开头，不会撞上）。
const (
	resClosed  C.int = -1 // 连接已关
	resExpired C.int = -2 // 调用方已放弃，没有发
)

// ErrRemoved 表示设备已经从系统里消失（拔掉接收器、线缆热切换）。
var ErrRemoved = errors.New("hid: 设备已断开")

// Link 是一条已打开的 HID 连接。
//
// IOKit 的输入报告是回调投递的：每条连接有一个锁住 OS 线程的 goroutine
// 跑 CFRunLoop，回调把报告塞进带缓冲的 channel，Read 从 channel 取并做超时。
// 写走同步的 IOHIDDeviceSetReport，外面包一层超时。
//
// Read 只能由一个 goroutine 调用（读线程），Write 可以并发（内部加锁）。
type Link struct {
	path         string
	c            *C.yogod_hid_link
	handle       cgo.Handle
	rxLen, txLen int
	product      string

	in       chan []byte
	done     chan struct{} // Close 时关闭，叫醒挂起的 Read
	gone     chan struct{} // 设备移除时关闭
	goneOnce sync.Once
	loopDone chan struct{}

	writeMu sync.Mutex // 一次一个 Write
	ioMu    sync.Mutex // 一次一个 SetReport（超时返回后它可能还在跑）
	closed  atomic.Bool
}

// Open 打开一个 HID 接口并准备好读写。
func Open(path string, rxLen, txLen int) (*Link, error) {
	if txLen <= 0 {
		txLen = 33
	}
	if rxLen <= 0 {
		rxLen = 33
	}
	id, err := parsePath(path)
	if err != nil {
		return nil, err
	}
	l := &Link{
		path:     path,
		rxLen:    rxLen,
		txLen:    txLen,
		in:       make(chan []byte, 64), // 64 个输入缓冲，避免高速推流时回包被丢
		done:     make(chan struct{}),
		gone:     make(chan struct{}),
		loopDone: make(chan struct{}),
	}
	l.handle = cgo.NewHandle(l)
	var cerr C.int
	// IOKit 交来的报告不带 report id 字节，缓冲按去掉那一字节的长度开
	l.c = C.yogod_hid_open(C.uint64_t(id), C.int(rxLen-1), C.uintptr_t(l.handle), &cerr)
	if l.c == nil {
		l.handle.Delete()
		return nil, fmt.Errorf("hid: 打开 %s 失败（IOReturn 0x%08x）", path, uint32(cerr))
	}
	var name [256]C.char
	C.yogod_hid_product(l.c, &name[0], C.int(len(name)))
	l.product = C.GoString(&name[0])

	attached := make(chan struct{})
	go func() {
		// 回调投递到调度它的那个线程的 run loop，这个线程必须一直归它
		runtime.LockOSThread()
		defer runtime.UnlockOSThread()
		defer close(l.loopDone)
		C.yogod_hid_attach(l.c)
		close(attached)
		C.yogod_hid_loop(l.c)
	}()
	// 回调挂好、设备调度到 run loop 之后再返回：之后发出的请求，回包一定收得到
	<-attached
	return l, nil
}

//export yogodHIDInput
func yogodHIDInput(h C.uintptr_t, data *C.uint8_t, n C.long) {
	l, ok := cgo.Handle(h).Value().(*Link)
	if !ok || n <= 0 {
		return
	}
	// 前面补上 report id（0），和 Windows ReadFile 交出来的包同形
	b := make([]byte, int(n)+1)
	copy(b[1:], unsafe.Slice((*byte)(unsafe.Pointer(data)), int(n)))
	select {
	case l.in <- b:
	default:
		// 缓冲满了：丢最旧的一包，留最新的
		select {
		case <-l.in:
		default:
		}
		select {
		case l.in <- b:
		default:
		}
	}
}

//export yogodHIDRemoved
func yogodHIDRemoved(h C.uintptr_t) {
	if l, ok := cgo.Handle(h).Value().(*Link); ok {
		l.goneOnce.Do(func() { close(l.gone) })
	}
}

// Path 返回设备路径。
func (l *Link) Path() string { return l.path }

// TxLen 返回设备的输出报告长度。
func (l *Link) TxLen() int { return l.txLen }

// Closed 报告连接是否已关。
func (l *Link) Closed() bool { return l.closed.Load() }

// Write 写一包数据。short 的情况会用 0 补齐到设备要求的长度。
// 第一个字节是 report id，与 Windows 的 WriteFile 约定相同。
func (l *Link) Write(ctx context.Context, b []byte) error {
	if l.closed.Load() {
		return ErrClosed
	}
	select {
	case <-l.gone:
		return ErrRemoved
	default:
	}
	l.writeMu.Lock()
	defer l.writeMu.Unlock()

	timeout := 800 * time.Millisecond
	if deadline, ok := ctx.Deadline(); ok {
		timeout = time.Until(deadline)
		if timeout <= 0 {
			return context.DeadlineExceeded
		}
	}

	buf := make([]byte, l.txLen)
	copy(buf, b)
	reportID := buf[0]
	data := buf
	if reportID == 0 {
		// 不用 report id 的设备：IOKit 要的是去掉 id 字节的报告本体
		data = buf[1:]
	}

	deadline := time.Now().Add(timeout)
	// abandoned 在调用方放弃（超时 / 关闭 / 拔出）时置位：还排在 ioMu 后面的这包
	// 就不再发。Windows 超时会 CancelIoEx，迟到的包不能落在更新的包后面。
	var abandoned atomic.Bool
	res := make(chan C.int, 1)
	go func() {
		l.ioMu.Lock()
		defer l.ioMu.Unlock()
		for attempt := 1; ; attempt++ {
			if l.closed.Load() {
				res <- resClosed
				return
			}
			if abandoned.Load() || !time.Now().Before(deadline) {
				res <- resExpired
				return
			}
			r := C.yogod_hid_set_report(l.c, C.int(reportID),
				(*C.uint8_t)(unsafe.Pointer(&data[0])), C.long(len(data)))
			// 2.4G 接收器偶尔会拒掉一包，Windows 的 overlapped 写会排队等过去，
			// IOKit 的同步写直接报错。只对这类错误稍等重发几次；同一包重复写是幂等的。
			if r == 0 || C.yogod_hid_transient(r) == 0 || attempt >= writeAttempts {
				res <- r
				return
			}
			select {
			case <-l.gone:
				res <- r
				return
			case <-l.done:
				res <- resClosed
				return
			case <-time.After(writeRetryGap):
			}
		}
	}()

	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case r := <-res:
		switch {
		case r == 0:
			return nil
		case r == resClosed:
			return ErrClosed
		case r == resExpired:
			return ErrTimeout
		}
		select {
		case <-l.gone:
			return ErrRemoved
		default:
		}
		return fmt.Errorf("hid: IOHIDDeviceSetReport 失败（IOReturn 0x%08x）", uint32(r))
	case <-l.gone:
		abandoned.Store(true)
		return ErrRemoved
	case <-l.done:
		abandoned.Store(true)
		return ErrClosed
	case <-t.C:
		abandoned.Store(true)
		return ErrTimeout
	}
}

// Read 读一包数据，返回实际字节数（含开头的 report id）。超时返回 ErrTimeout。
func (l *Link) Read(ctx context.Context, timeout time.Duration) ([]byte, error) {
	if l.closed.Load() {
		return nil, ErrClosed
	}
	if deadline, ok := ctx.Deadline(); ok {
		if d := time.Until(deadline); d < timeout {
			timeout = d
		}
	}
	if timeout <= 0 {
		return nil, context.DeadlineExceeded
	}
	// 已经收到的回包优先交出去，哪怕设备刚被拔掉
	select {
	case b := <-l.in:
		return b, nil
	default:
	}
	t := time.NewTimer(timeout)
	defer t.Stop()
	select {
	case b := <-l.in:
		return b, nil
	case <-l.gone:
		return nil, ErrRemoved
	case <-l.done:
		return nil, ErrClosed
	case <-t.C:
		return nil, ErrTimeout
	}
}

// Close 关闭连接。可重复调用。
func (l *Link) Close() error {
	if l.closed.Swap(true) {
		return nil
	}
	close(l.done)
	C.yogod_hid_stop(l.c)
	select {
	case <-l.loopDone:
	case <-time.After(3 * time.Second):
		// run loop 没退出就不能释放：宁可漏一点内存，也别让回调踩到已释放的结构
		return fmt.Errorf("hid: 关闭 %s 时 run loop 没有退出", l.path)
	}
	// run loop 已退出，回调不会再来，句柄可以收了
	l.handle.Delete()
	// 等可能还在跑的 SetReport 结束再释放。IOKit 的同步写本身没有超时：
	// 真卡住时宁可漏掉这条连接，也不能让退出和重连跟着卡死。
	if !lockWithin(&l.ioMu, 2*time.Second) {
		return fmt.Errorf("hid: 关闭 %s 时写入仍未返回，连接未释放", l.path)
	}
	C.yogod_hid_free(l.c)
	l.c = nil
	l.ioMu.Unlock()
	return nil
}

// lockWithin 在 d 内拿到锁返回 true；拿不到返回 false（此时没有持锁）。
func lockWithin(mu *sync.Mutex, d time.Duration) bool {
	end := time.Now().Add(d)
	for {
		if mu.TryLock() {
			return true
		}
		if time.Now().After(end) {
			return false
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// ProductName 读取设备产品名。失败返回空串。
func (l *Link) ProductName() string { return l.product }
