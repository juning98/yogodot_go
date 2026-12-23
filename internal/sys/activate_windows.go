//go:build windows

package sys

import (
	"errors"
	"runtime"
	"sync"
	"syscall"
	"time"
	"unsafe"
)

var (
	procEnumWindows              = moduser32.NewProc("EnumWindows")
	procIsWindowVisible          = moduser32.NewProc("IsWindowVisible")
	procIsIconic                 = moduser32.NewProc("IsIconic")
	procShowWindowAsync          = moduser32.NewProc("ShowWindowAsync")
	procGetWindow                = moduser32.NewProc("GetWindow")
	procGetWindowLongW           = moduser32.NewProc("GetWindowLongW")
	procGetWindowTextLengthW     = moduser32.NewProc("GetWindowTextLengthW")
	procGetWindowThreadProcessId = moduser32.NewProc("GetWindowThreadProcessId")
	procGetForegroundWindow      = moduser32.NewProc("GetForegroundWindow")
	procBringWindowToTop         = moduser32.NewProc("BringWindowToTop")
	procAttachThreadInput        = moduser32.NewProc("AttachThreadInput")
	procAllowSetForegroundWindow = moduser32.NewProc("AllowSetForegroundWindow")

	procOpenProcess                = modk32.NewProc("OpenProcess")
	procQueryFullProcessImageNameW = modk32.NewProc("QueryFullProcessImageNameW")
	procGetCurrentThreadId         = modk32.NewProc("GetCurrentThreadId")
)

const (
	gwOwner                        = 4
	gwlExStyle                     = ^uintptr(19) // GWL_EXSTYLE = -20
	wsExToolWindow                 = 0x00000080
	swRestore                      = 9
	processQueryLimitedInformation = 0x1000
	asfwAny                        = ^uintptr(0) // ASFW_ANY = (DWORD)-1
)

// EnumWindows 的回调只建一次（syscall.NewCallback 数量有上限），结果放进受锁保护的切片。
var (
	enumMu   sync.Mutex
	enumHits []uintptr
	enumCB   = syscall.NewCallback(func(hwnd, _ uintptr) uintptr {
		enumHits = append(enumHits, hwnd)
		return 1 // 继续枚举
	})
)

// topWindows 按 Z 序列出所有顶层窗口和挑主窗口要用的属性。
func topWindows() []appWindow {
	enumMu.Lock()
	enumHits = enumHits[:0]
	procEnumWindows.Call(enumCB, 0)
	hwnds := append([]uintptr(nil), enumHits...)
	enumMu.Unlock()

	exeOf := map[uint32]string{}
	out := make([]appWindow, 0, len(hwnds))
	for _, h := range hwnds {
		var pid uint32
		procGetWindowThreadProcessId.Call(h, uintptr(unsafe.Pointer(&pid)))
		exe, seen := exeOf[pid]
		if !seen {
			exe = processImage(pid)
			exeOf[pid] = exe
		}
		visible, _, _ := procIsWindowVisible.Call(h)
		owner, _, _ := procGetWindow.Call(h, gwOwner)
		ex, _, _ := procGetWindowLongW.Call(h, gwlExStyle)
		tl, _, _ := procGetWindowTextLengthW.Call(h)
		out = append(out, appWindow{
			handle:  h,
			exe:     exe,
			visible: visible != 0,
			owned:   owner != 0,
			tool:    ex&wsExToolWindow != 0,
			titled:  tl != 0,
		})
	}
	return out
}

// processImage 返回进程映像的完整路径；查不到（权限不够、进程已退出）返回空串。
func processImage(pid uint32) string {
	h, _, _ := procOpenProcess.Call(processQueryLimitedInformation, 0, uintptr(pid))
	if h == 0 {
		return ""
	}
	defer syscall.CloseHandle(syscall.Handle(h))
	buf := make([]uint16, 1024)
	n := uint32(len(buf))
	if r, _, _ := procQueryFullProcessImageNameW.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n))); r == 0 {
		return ""
	}
	return syscall.UTF16ToString(buf[:n])
}

// ActivateApp 找到应用的主窗口并切到前台（最小化的先还原）。
//
// 找不到可见的主窗口（没在运行，或只剩托盘图标）返回 false，调用方再决定要不要启动它。
// yogod 在后台，按旋钮时最后一个输入事件（宏抬起的键）发给了前台程序，所以第一次
// SetForegroundWindow 通常会被前台锁拦下；这时挂到当前前台窗口的输入队列上再切一次，
// 这才是常走的路。不模拟按键，免得卡键。
func ActivateApp(app App) (bool, error) {
	if len(app.Exes) == 0 {
		return false, errors.New("sys: 不知道这个应用在 Windows 上的进程名")
	}
	hwnd := pickAppWindow(topWindows(), app.Exes)
	if hwnd == 0 {
		return false, nil
	}
	return true, bringToFront(hwnd)
}

func bringToFront(hwnd uintptr) error {
	var pid uint32
	procGetWindowThreadProcessId.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	if iconic, _, _ := procIsIconic.Call(hwnd); iconic != 0 {
		// 异步还原：目标应用卡住时不跟着卡（这里持有控制锁）
		procShowWindowAsync.Call(hwnd, swRestore)
	}
	procSetForegroundWindow.Call(hwnd)
	if foregroundIs(pid) {
		return nil
	}

	// AttachThreadInput 作用于当前 OS 线程，挂上和解开必须在同一个线程
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	fg, _, _ := procGetForegroundWindow.Call()
	fgThread, _, _ := procGetWindowThreadProcessId.Call(fg, 0)
	me, _, _ := procGetCurrentThreadId.Call()
	if fgThread != 0 && fgThread != me {
		procAttachThreadInput.Call(me, fgThread, 1)
		procBringWindowToTop.Call(hwnd)
		procSetForegroundWindow.Call(hwnd)
		procAttachThreadInput.Call(me, fgThread, 0)
	}
	if foregroundIs(pid) {
		return nil
	}
	return errors.New("sys: Windows 没让切换前台窗口（前台锁）")
}

// foregroundIs 报告前台窗口是否属于进程 pid。切换由目标进程稍后完成，所以等一小会儿；
// 按进程比而不是按窗口句柄比 —— 应用开着对话框时，前台是那个对话框。
func foregroundIs(pid uint32) bool {
	for i := 0; i < 5; i++ {
		fg, _, _ := procGetForegroundWindow.Call()
		var fpid uint32
		if fg != 0 {
			procGetWindowThreadProcessId.Call(fg, uintptr(unsafe.Pointer(&fpid)))
		}
		if fpid != 0 && fpid == pid {
			return true
		}
		time.Sleep(10 * time.Millisecond)
	}
	return false
}

// LaunchApp 用应用注册的协议地址启动它（Windows 上不按路径找安装位置）。
func LaunchApp(app App) error {
	if app.Launch == "" {
		return errors.New("sys: 不知道怎么在 Windows 上启动这个应用")
	}
	return OpenBrowser(app.Launch)
}

// allowForegroundHandoff 把切前台的权限让给接下来被拉起的程序（深链接的协议处理程序），
// 这样应用收到链接后能自己把窗口切到前台。只有本进程自己有权限时才生效，失败无害。
func allowForegroundHandoff() { procAllowSetForegroundWindow.Call(asfwAny) }
