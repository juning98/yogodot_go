//go:build windows

package hid

import (
	"context"
	"fmt"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

var (
	procCreateEventW        = modkernel32.NewProc("CreateEventW")
	procResetEvent          = modkernel32.NewProc("ResetEvent")
	procWaitForSingleObject = modkernel32.NewProc("WaitForSingleObject")
	procGetOverlappedResult = modkernel32.NewProc("GetOverlappedResult")
	procReadFile            = modkernel32.NewProc("ReadFile")
	procWriteFile           = modkernel32.NewProc("WriteFile")
)

const (
	waitObject0                  = 0x00000000
	waitTimeout                  = 0x00000102
	errorIOPending syscall.Errno = 997
)

// Link 是一条已打开的 HID 连接。
//
// 所有读写都走 overlapped IO + 独立事件，所以能可靠地做超时 ——
// 旧版用 ctypes 手写的 WaitForSingleObject/CancelIoEx 就是为了这件事。
//
// Link 的 Read 只能由一个 goroutine 调用（读线程），Write 可以并发（内部加锁）。
type Link struct {
	path            string
	h               syscall.Handle
	rxLen, txLen    int
	evRead          syscall.Handle
	evWrite         syscall.Handle
	readMu, writeMu sync.Mutex
	submit          sync.Mutex // 提交操作与关闭时的 CancelIoEx 互斥
	closeOnce       sync.Once
	closeErr        error
	ops             overlappedIO
	closed          atomic.Bool
}

// Open 打开一个 HID 接口并准备好读写。
func Open(path string, rxLen, txLen int) (*Link, error) {
	if txLen <= 0 {
		txLen = 33
	}
	if rxLen <= 0 {
		rxLen = 33
	}
	h, err := openHandle(path, genericRead|genericWrite)
	if err != nil {
		return nil, err
	}
	// 64 个输入缓冲，避免高速推流时回包被丢
	procHidDSetNumInputBuffers.Call(uintptr(h), 64)

	l := &Link{ops: windowsIO{}, path: path, h: h, rxLen: rxLen, txLen: txLen}
	if l.evRead, err = createEvent(); err != nil {
		syscall.CloseHandle(h)
		return nil, err
	}
	if l.evWrite, err = createEvent(); err != nil {
		syscall.CloseHandle(l.evRead)
		syscall.CloseHandle(h)
		return nil, err
	}
	return l, nil
}

// Path 返回设备路径。
func (l *Link) Path() string { return l.path }

// TxLen 返回设备的输出报告长度。
func (l *Link) TxLen() int { return l.txLen }

// Closed 报告连接是否已关。
func (l *Link) Closed() bool { return l.closed.Load() }

func createEvent() (syscall.Handle, error) {
	r, _, err := procCreateEventW.Call(0, 1, 0, 0) // manual reset, initially non-signaled
	if r == 0 {
		return syscall.InvalidHandle, fmt.Errorf("hid: CreateEvent 失败: %w", err)
	}
	return syscall.Handle(r), nil
}

// overlappedIO 隔离 Windows 调用，测试可以控制完成、失败和取消的先后顺序。
type overlappedIO interface {
	start(syscall.Handle, *syscall.Overlapped, []byte, bool) error
	wait(syscall.Handle, time.Duration) uintptr
	cancel(syscall.Handle, *syscall.Overlapped)
	result(syscall.Handle, *syscall.Overlapped) (uint32, error)
	close(syscall.Handle) error
}

type windowsIO struct{}

func (windowsIO) start(h syscall.Handle, ov *syscall.Overlapped, b []byte, write bool) error {
	if r, _, err := procResetEvent.Call(uintptr(ov.HEvent)); r == 0 {
		return fmt.Errorf("ResetEvent: %w", err)
	}
	fn := procReadFile
	if write {
		fn = procWriteFile
	}
	r, _, err := fn.Call(uintptr(h), uintptr(unsafe.Pointer(&b[0])), uintptr(len(b)), 0, uintptr(unsafe.Pointer(ov)))
	if r == 0 && err != errorIOPending {
		return fmt.Errorf("hid: %s: %w", fn.Name, err)
	}
	return nil
}

func (windowsIO) wait(event syscall.Handle, d time.Duration) uintptr {
	ms := max(1, d.Milliseconds())
	r, _, _ := procWaitForSingleObject.Call(uintptr(event), uintptr(ms))
	return r
}
func (windowsIO) cancel(h syscall.Handle, ov *syscall.Overlapped) {
	procCancelIoEx.Call(uintptr(h), uintptr(unsafe.Pointer(ov)))
}
func (windowsIO) result(h syscall.Handle, ov *syscall.Overlapped) (uint32, error) {
	var n uint32
	// TRUE：取消请求发出不代表操作完成。等到内核彻底放下缓冲和 OVERLAPPED。
	r, _, err := procGetOverlappedResult.Call(uintptr(h), uintptr(unsafe.Pointer(ov)), uintptr(unsafe.Pointer(&n)), 1)
	if r == 0 {
		return 0, fmt.Errorf("hid: GetOverlappedResult: %w", err)
	}
	return n, nil
}
func (windowsIO) close(h syscall.Handle) error { return syscall.CloseHandle(h) }

// Write 补齐到固定报告长度，禁止静默截断和把短写算作成功。
func (l *Link) Write(ctx context.Context, b []byte) error {
	l.writeMu.Lock()
	defer l.writeMu.Unlock()
	if len(b) > l.txLen {
		return io.ErrShortBuffer
	}
	buf := make([]byte, l.txLen)
	copy(buf, b)
	n, err := l.transfer(ctx, buf, l.evWrite, true, 800*time.Millisecond)
	if err == nil && int(n) != len(buf) {
		return io.ErrShortWrite
	}
	return err
}

func (l *Link) Read(ctx context.Context, timeout time.Duration) ([]byte, error) {
	l.readMu.Lock()
	defer l.readMu.Unlock()
	buf := make([]byte, l.rxLen)
	n, err := l.transfer(ctx, buf, l.evRead, false, timeout)
	if err != nil {
		return nil, err
	}
	if n == 0 || int(n) > len(buf) {
		return nil, io.ErrUnexpectedEOF
	}
	return buf[:n], nil
}

func (l *Link) transfer(ctx context.Context, buf []byte, event syscall.Handle, write bool, timeout time.Duration) (uint32, error) {
	if deadline, ok := ctx.Deadline(); ok && (write || time.Until(deadline) < timeout) {
		timeout = time.Until(deadline)
	}
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	if timeout <= 0 {
		return 0, context.DeadlineExceeded
	}
	ov := &syscall.Overlapped{HEvent: event}
	var pin runtime.Pinner
	pin.Pin(ov)
	pin.Pin(&buf[0])
	defer pin.Unpin()
	l.submit.Lock()
	if l.closed.Load() {
		l.submit.Unlock()
		return 0, ErrClosed
	}
	err := l.ops.start(l.h, ov, buf, write)
	l.submit.Unlock()
	if err != nil {
		return 0, err
	}

	cancelled := make(chan struct{})
	stop := context.AfterFunc(ctx, func() { l.ops.cancel(l.h, ov); close(cancelled) })
	state := l.ops.wait(event, timeout)
	if !stop() {
		<-cancelled
	}
	if state != waitObject0 {
		l.ops.cancel(l.h, ov)
	}
	n, err := l.ops.result(l.h, ov)
	if l.closed.Load() {
		return 0, ErrClosed
	}
	if state == waitTimeout || ctx.Err() == context.DeadlineExceeded {
		return 0, ErrTimeout
	}
	if ctx.Err() != nil {
		return 0, ctx.Err()
	}
	if state != waitObject0 {
		return 0, fmt.Errorf("hid: 等待 I/O 失败 (%d)", state)
	}
	return n, err
}

func (l *Link) Close() error {
	l.closeOnce.Do(func() {
		l.submit.Lock()
		l.closed.Store(true)
		l.ops.cancel(l.h, nil)
		l.submit.Unlock()
		// 两个方向都已取走最终结果，才可以关事件和设备句柄。
		l.readMu.Lock()
		defer l.readMu.Unlock()
		l.writeMu.Lock()
		defer l.writeMu.Unlock()
		_ = l.ops.close(l.evRead)
		_ = l.ops.close(l.evWrite)
		l.closeErr = l.ops.close(l.h)
	})
	return l.closeErr
}

// ProductName 读取设备产品名。失败返回空串。
func (l *Link) ProductName() string {
	l.submit.Lock()
	defer l.submit.Unlock()
	if l.closed.Load() {
		return ""
	}
	var nameBuf [128]uint16
	if r, _, _ := procHidDGetProductString.Call(uintptr(l.h),
		uintptr(unsafe.Pointer(&nameBuf[0])), 256); r == 0 {
		return ""
	}
	return syscall.UTF16ToString(nameBuf[:])
}
