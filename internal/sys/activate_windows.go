//go:build windows

package sys

import (
	"errors"
	"strings"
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
	procGetWindowTextW           = moduser32.NewProc("GetWindowTextW")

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
		codexTitle := false
		if visible != 0 && matchExe(exe, []string{"chatgpt.exe"}) {
			var title [256]uint16
			procGetWindowTextW.Call(h, uintptr(unsafe.Pointer(&title[0])), uintptr(len(title)))
			name := syscall.UTF16ToString(title[:])
			codexTitle = name == "Codex" || strings.HasSuffix(name, " - Codex") || strings.HasSuffix(name, " — Codex")
		}
		out = append(out, appWindow{
			pid: pid, codexTitle: codexTitle,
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

// ActivateApp 只对已确认的目标窗口尝试切换。找不到窗口时可由调用方发协议链接。
func ActivateApp(app App) (bool, error) {
	if len(app.Exes) == 0 {
		return false, errors.New("sys: 不知道这个应用在 Windows 上的进程名")
	}
	w := pickActivationWindow(topWindows(), app)
	if w.handle == 0 {
		return false, nil
	}
	return true, bringToFront(w)
}

func windowPID(h uintptr) uint32 {
	var pid uint32
	procGetWindowThreadProcessId.Call(h, uintptr(unsafe.Pointer(&pid)))
	return pid
}

// 不把输入队列附到无响应的前台线程，也不向任意进程授予前台权限。
// 同一进程可以承载多个窗口，只有实际选中的窗口在前台且未最小化才算成功。
func bringToFront(w appWindow) error {
	if w.pid == 0 || windowPID(w.handle) != w.pid {
		return errors.New("sys: 目标窗口已关闭或归属改变")
	}
	if iconic, _, _ := procIsIconic.Call(w.handle); iconic != 0 {
		procShowWindowAsync.Call(w.handle, swRestore)
	}
	procSetForegroundWindow.Call(w.handle)
	for i := 0; i < 10; i++ {
		fg, _, _ := procGetForegroundWindow.Call()
		if fg == w.handle && windowPID(fg) == w.pid {
			if iconic, _, _ := procIsIconic.Call(fg); iconic == 0 {
				return nil
			}
		}
		time.Sleep(10 * time.Millisecond)
	}
	return errors.New("sys: Windows 未确认目标窗口已切到前台")
}

// LaunchApp 用应用注册的协议地址启动它（Windows 上不按路径找安装位置）。
func LaunchApp(app App) error {
	if app.Launch == "" {
		return errors.New("sys: 不知道怎么在 Windows 上启动这个应用")
	}
	return OpenBrowser(app.Launch)
}
