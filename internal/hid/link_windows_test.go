//go:build windows

package hid

import (
	"bytes"
	"context"
	"errors"
	"io"
	"runtime"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
	"unsafe"

	"github.com/wednesque/yogod/internal/proto"
)

type testIO struct {
	started  chan syscall.Handle
	canceled chan struct{}
	drain    chan struct{}
	release  chan struct{}
	once     sync.Once
	state    uintptr
	n        uint32
	err      error
	closed   atomic.Int32
	report   []byte
}

func newTestIO() (*Link, *testIO) {
	f := &testIO{started: make(chan syscall.Handle, 4), canceled: make(chan struct{}), drain: make(chan struct{}, 4), release: make(chan struct{}), n: 33}
	return &Link{h: 1, evRead: 2, evWrite: 3, rxLen: 33, txLen: 33, ops: f}, f
}
func (f *testIO) start(_ syscall.Handle, ov *syscall.Overlapped, b []byte, _ bool) error {
	if f.report != nil {
		if !bytes.Equal(f.report, b) {
			return errors.New("incorrectly padded wired packet")
		}
	} else if len(b) != 33 || b[0] != 0 {
		return errors.New("invalid HID report")
	}
	f.started <- ov.HEvent
	return nil
}

func TestWiredReportPadding(t *testing.T) {
	p := proto.NewLen(proto.CmdReadConfig, 0, 24, nil)
	p.Seq = 5
	raw, err := p.Marshal()
	if err != nil || len(raw) != 33 || raw[0] != 0 {
		t.Fatal("invalid protocol packet")
	}
	l, f := newTestIO()
	defer l.Close()
	l.txLen = 65
	f.report = make([]byte, 65)
	copy(f.report, raw[:])
	f.n = 65
	f.cancel(0, nil)
	close(f.release)
	if err = l.Write(context.Background(), raw[:]); err != nil {
		t.Fatal(err)
	}
	if err = l.Write(context.Background(), make([]byte, 66)); !errors.Is(err, io.ErrShortBuffer) {
		t.Fatalf("oversize: %v", err)
	}
}
func (f *testIO) wait(syscall.Handle, time.Duration) uintptr {
	if f.state == waitObject0 {
		<-f.canceled
	}
	return f.state
}
func (f *testIO) cancel(syscall.Handle, *syscall.Overlapped) { f.once.Do(func() { close(f.canceled) }) }
func (f *testIO) result(syscall.Handle, *syscall.Overlapped) (uint32, error) {
	f.drain <- struct{}{}
	<-f.release
	return f.n, f.err
}
func (f *testIO) close(syscall.Handle) error { f.closed.Add(1); return nil }

func awaitIO[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(3 * time.Second):
		t.Fatal("I/O stuck")
		var v T
		return v
	}
}

func TestOverlappedTimeoutDrainsBeforeReuse(t *testing.T) {
	l, f := newTestIO()
	f.state = waitTimeout
	done := make(chan error, 2)
	write := func() { done <- l.Write(context.Background(), []byte{0, 0xaa}) }
	go write()
	awaitIO(t, f.started)
	awaitIO(t, f.canceled)
	awaitIO(t, f.drain)
	if l.writeMu.TryLock() {
		l.writeMu.Unlock()
		t.Fatal("event released before completion")
	}
	go write()
	close(f.release)
	for i := 0; i < 2; i++ {
		if err := awaitIO(t, done); !errors.Is(err, ErrTimeout) {
			t.Fatal(err)
		}
	}
	if len(f.drain) != 1 {
		t.Fatal("second cancellation not drained")
	}
	_ = l.Close()
}

func TestOverlappedResultErrors(t *testing.T) {
	for _, tc := range []struct {
		name      string
		n         uint32
		err, want error
	}{
		{"short", 32, nil, io.ErrShortWrite}, {"removed", 0, syscall.Errno(1167), syscall.Errno(1167)}, {"ok", 33, nil, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l, f := newTestIO()
			defer l.Close()
			f.n, f.err = tc.n, tc.err
			f.cancel(0, nil)
			close(f.release)
			if err := l.Write(context.Background(), []byte{0, 0xaa}); !errors.Is(err, tc.want) {
				t.Fatalf("write=%v", err)
			}
			if _, err := l.Read(context.Background(), time.Second); !errors.Is(err, tc.err) {
				t.Fatalf("read=%v", err)
			}
		})
	}
}

func TestOverlappedClosePending(t *testing.T) {
	for i := 0; i < 30; i++ {
		l, f := newTestIO()
		done := make(chan error, 4)
		go func() { _, err := l.Read(context.Background(), time.Minute); done <- err }()
		go func() { done <- l.Write(context.Background(), nil) }()
		if awaitIO(t, f.started) == awaitIO(t, f.started) {
			t.Fatal("shared read/write event")
		}
		for j := 0; j < 2; j++ {
			go func() { done <- l.Close() }()
		}
		awaitIO(t, f.drain)
		awaitIO(t, f.drain)
		if f.closed.Load() != 0 {
			t.Fatal("premature close")
		}
		close(f.release)
		closed := 0
		for j := 0; j < 4; j++ {
			err := awaitIO(t, done)
			if errors.Is(err, ErrClosed) {
				closed++
			} else if err != nil {
				t.Fatal(err)
			}
		}
		if closed != 2 || f.closed.Load() != 3 || !errors.Is(l.Write(context.Background(), nil), ErrClosed) {
			t.Fatal("invalid close sequence")
		}
	}
}

func TestOverlappedContextCancel(t *testing.T) {
	l, f := newTestIO()
	defer l.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	close(f.release)
	done := make(chan error, 1)
	go func() { _, err := l.Read(ctx, time.Minute); done <- err }()
	awaitIO(t, f.started)
	cancel()
	if !errors.Is(awaitIO(t, done), context.Canceled) {
		t.Fatal("cancellation ignored")
	}
	awaitIO(t, f.drain)
}

func TestOverlappedFailedWaitDrains(t *testing.T) {
	l, f := newTestIO()
	defer l.Close()
	f.state = 0xffffffff
	close(f.release)
	if err := l.Write(context.Background(), nil); err == nil || len(f.drain) != 1 {
		t.Fatal("failed wait left pending I/O")
	}
	awaitIO(t, f.canceled)
}

type observedIO struct {
	windowsIO
	submitted chan struct{}
}

func (o observedIO) start(h syscall.Handle, ov *syscall.Overlapped, b []byte, w bool) error {
	err := o.windowsIO.start(h, ov, b, w)
	close(o.submitted)
	return err
}

// 只提交读请求，不向真机写数据。让 Close 与实际 ReadFile 交叠。
func TestLiveReadCloseCycles(t *testing.T) {
	ports, err := VendorInterfaces()
	if err != nil || len(ports) == 0 {
		t.Skip("无厂商口")
	}
	p := ports[0]
	resources := func() (uint32, int) {
		var n uint32
		h, _ := syscall.GetCurrentProcess()
		if ok, _, err := modkernel32.NewProc("GetProcessHandleCount").Call(uintptr(h), uintptr(unsafe.Pointer(&n))); ok == 0 {
			t.Fatal(err)
		}
		return n, runtime.NumGoroutine()
	}
	before, g0 := resources()
	for i := 0; i < 16; i++ {
		l, err := Open(p.Path, p.RxLen, p.TxLen)
		if err != nil {
			t.Fatal(err)
		}
		o := observedIO{submitted: make(chan struct{})}
		l.ops = o
		done := make(chan error, 1)
		go func() { _, err := l.Read(context.Background(), time.Second); done <- err }()
		awaitIO(t, o.submitted)
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
		if err := awaitIO(t, done); err != nil && !errors.Is(err, ErrClosed) {
			t.Fatal(err)
		}
		if err := l.Close(); err != nil {
			t.Fatal(err)
		}
	}
	after, g1 := resources()
	t.Logf("16 cycles: handles %d -> %d, goroutines %d -> %d", before, after, g0, g1)
	if after > before+8 || g1 > g0+4 {
		t.Fatal("resources kept growing")
	}
}
