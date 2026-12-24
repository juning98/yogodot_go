//go:build windows

package sys

import (
	"errors"
	"fmt"
	"net/url"
	"runtime"
	"strings"
	"syscall"
	"unsafe"
)

var (
	ole32            = syscall.NewLazyDLL("ole32.dll")
	oleaut32         = syscall.NewLazyDLL("oleaut32.dll")
	coInitializeEx   = ole32.NewProc("CoInitializeEx")
	coUninitialize   = ole32.NewProc("CoUninitialize")
	coCreateInstance = ole32.NewProc("CoCreateInstance")
	sysAllocString   = oleaut32.NewProc("SysAllocString")
	sysFreeString    = oleaut32.NewProc("SysFreeString")
	assocQueryString = syscall.NewLazyDLL("shlwapi.dll").NewProc("AssocQueryStringW")
)

// OpenBrowser 把控制台和会话链接交给用户的桌面打开。直接调用 ShellExecuteW
// 会把新应用放到 yogod 的进程树中。桌面不可用时报告错误，不能退回直接启动。
func OpenBrowser(link string) error {
	if err := checkProtocol(link); err != nil {
		return err
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	const apartmentThreaded = 2
	hr, _, _ := coInitializeEx.Call(0, apartmentThreaded)
	if int32(hr) < 0 {
		return shellError("CoInitializeEx", hr)
	}
	defer coUninitialize.Call()
	return openFromDesktop(link)
}

// Explorer 的自动化接口可能接受未注册的协议，随后显示“选择应用”对话框。
// 先检查当前用户的协议关联，也兼容通过应用包注册的协议。
func checkProtocol(link string) error {
	u, err := url.Parse(link)
	if err != nil || len(u.Scheme) < 2 || !strings.HasPrefix(link[len(u.Scheme):], "://") || strings.ContainsAny(link, "\x00\r\n\"") {
		return errors.New("sys: 无效的应用链接")
	}
	scheme, err := syscall.UTF16PtrFromString(u.Scheme)
	if err != nil {
		return err
	}
	const isProtocol, progID = 0x1000, 20
	var n uint32
	hr, _, _ := assocQueryString.Call(isProtocol, progID, uintptr(unsafe.Pointer(scheme)), 0, 0, uintptr(unsafe.Pointer(&n)))
	if int32(hr) < 0 || n == 0 {
		return errors.New("sys: 未注册此链接的协议处理程序")
	}
	return nil
}

type shellGUID syscall.GUID

var (
	clsidShellWindows  = shellGUID{0x9ba05972, 0xf6a8, 0x11cf, [8]byte{0xa4, 0x42, 0, 0xa0, 0xc9, 0x0a, 0x8f, 0x39}}
	iidShellWindows    = shellGUID{0x85cb6900, 0x4d95, 0x11cf, [8]byte{0x96, 0x0c, 0, 0x80, 0xc7, 0xf4, 0xee, 0x85}}
	iidServiceProvider = shellGUID{0x6d5140c1, 0x7436, 0x11ce, [8]byte{0x80, 0x34, 0, 0xaa, 0, 0x60, 0x09, 0xfa}}
	sidTopLevelBrowser = shellGUID{0x4c96be40, 0x915c, 0x11cf, [8]byte{0x99, 0xd3, 0, 0xaa, 0, 0x4a, 0xe8, 0x37}}
	iidShellBrowser    = shellGUID{0x000214e2, 0, 0, [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidDispatch        = shellGUID{0x00020400, 0, 0, [8]byte{0xc0, 0, 0, 0, 0, 0, 0, 0x46}}
	iidFolderViewDual  = shellGUID{0xe7a1af80, 0x4d96, 0x11cf, [8]byte{0x96, 0x0c, 0, 0x80, 0xc7, 0xf4, 0xee, 0x85}}
)

type shellObject struct{ vtbl *[16]uintptr }

func (o *shellObject) release() {
	syscall.SyscallN(o.vtbl[2], uintptr(unsafe.Pointer(o))) // IUnknown::Release
}

func shellError(step string, hr uintptr) error {
	return fmt.Errorf("sys: Windows 桌面 %s 失败 (HRESULT %#08x)", step, uint32(hr))
}

// 取得正在运行的 Explorer 的 Application，不能在本进程创建 Shell.Application。
// https://learn.microsoft.com/windows/win32/shell/samples-execinexplorer
func openFromDesktop(link string) error {
	const localServer, desktop, needDispatch, background = 4, 8, 1, 0
	var windows, dispatch, provider, browser, view, folder, dual, app *shellObject
	hr, _, _ := coCreateInstance.Call(uintptr(unsafe.Pointer(&clsidShellWindows)), 0, localServer,
		uintptr(unsafe.Pointer(&iidShellWindows)), uintptr(unsafe.Pointer(&windows)))
	if int32(hr) < 0 || windows == nil {
		return shellError("ShellWindows", hr)
	}
	defer windows.release()

	var empty shellVariant
	var hwnd int32
	hr, _, _ = syscall.SyscallN(windows.vtbl[15], uintptr(unsafe.Pointer(windows)), uintptr(unsafe.Pointer(&empty)),
		uintptr(unsafe.Pointer(&empty)), desktop, uintptr(unsafe.Pointer(&hwnd)), needDispatch, uintptr(unsafe.Pointer(&dispatch)))
	if hr != 0 || dispatch == nil {
		return shellError("FindWindowSW", hr)
	}
	defer dispatch.release()

	hr, _, _ = syscall.SyscallN(dispatch.vtbl[0], uintptr(unsafe.Pointer(dispatch)), uintptr(unsafe.Pointer(&iidServiceProvider)), uintptr(unsafe.Pointer(&provider)))
	if int32(hr) < 0 || provider == nil {
		return shellError("IServiceProvider", hr)
	}
	defer provider.release()

	hr, _, _ = syscall.SyscallN(provider.vtbl[3], uintptr(unsafe.Pointer(provider)), uintptr(unsafe.Pointer(&sidTopLevelBrowser)),
		uintptr(unsafe.Pointer(&iidShellBrowser)), uintptr(unsafe.Pointer(&browser)))
	if int32(hr) < 0 || browser == nil {
		return shellError("QueryService", hr)
	}
	defer browser.release()

	hr, _, _ = syscall.SyscallN(browser.vtbl[15], uintptr(unsafe.Pointer(browser)), uintptr(unsafe.Pointer(&view)))
	if int32(hr) < 0 || view == nil {
		return shellError("QueryActiveShellView", hr)
	}
	defer view.release()

	hr, _, _ = syscall.SyscallN(view.vtbl[15], uintptr(unsafe.Pointer(view)), background, uintptr(unsafe.Pointer(&iidDispatch)), uintptr(unsafe.Pointer(&folder)))
	if int32(hr) < 0 || folder == nil {
		return shellError("GetItemObject", hr)
	}
	defer folder.release()

	hr, _, _ = syscall.SyscallN(folder.vtbl[0], uintptr(unsafe.Pointer(folder)), uintptr(unsafe.Pointer(&iidFolderViewDual)), uintptr(unsafe.Pointer(&dual)))
	if int32(hr) < 0 || dual == nil {
		return shellError("IShellFolderViewDual", hr)
	}
	defer dual.release()

	hr, _, _ = syscall.SyscallN(dual.vtbl[7], uintptr(unsafe.Pointer(dual)), uintptr(unsafe.Pointer(&app)))
	if int32(hr) < 0 || app == nil {
		return shellError("get_Application", hr)
	}
	defer app.release()
	return app.openLink(link)
}

// VARIANT 的数据区占两个指针宽度。通过 IDispatch 只传一个 BSTR，避免
// 386 和 64 位平台按值传递可选 VARIANT 参数时的调用约定差异。
type shellVariant struct {
	kind         uint16
	_            [3]uint16
	value, extra uintptr
}

func (app *shellObject) openLink(link string) error {
	var null shellGUID
	var id int32
	name, _ := syscall.UTF16PtrFromString("ShellExecute")
	hr, _, _ := syscall.SyscallN(app.vtbl[5], uintptr(unsafe.Pointer(app)), uintptr(unsafe.Pointer(&null)),
		uintptr(unsafe.Pointer(&name)), 1, 0, uintptr(unsafe.Pointer(&id)))
	if int32(hr) < 0 {
		return shellError("GetIDsOfNames", hr)
	}
	ptr, err := syscall.UTF16PtrFromString(link)
	if err != nil {
		return err
	}
	bstr, _, _ := sysAllocString.Call(uintptr(unsafe.Pointer(ptr)))
	if bstr == 0 {
		return errors.New("sys: 分配应用链接失败")
	}
	defer sysFreeString.Call(bstr)
	const vtBSTR, method = 8, 1
	params := struct {
		args              *shellVariant
		named             *int32
		count, namedCount uint32
	}{args: &shellVariant{kind: vtBSTR, value: bstr}, count: 1}
	hr, _, _ = syscall.SyscallN(app.vtbl[6], uintptr(unsafe.Pointer(app)), uintptr(id), uintptr(unsafe.Pointer(&null)),
		0, method, uintptr(unsafe.Pointer(&params)), 0, 0, 0)
	if int32(hr) < 0 {
		return shellError("ShellExecute", hr)
	}
	return nil
}
