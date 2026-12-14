//go:build darwin

package sys

/*
#cgo LDFLAGS: -framework Cocoa
#include <stdlib.h>
#include "tray_darwin.h"
*/
import "C"

import (
	"context"
	"runtime"
	"sync/atomic"
	"unsafe"
)

// Cocoa 的界面只能在进程主线程上跑。把 main goroutine 钉在主线程上，
// serve 在 main goroutine 里调 Tray.Run 时才能建出菜单栏图标。
func init() { runtime.LockOSThread() }

// MenuItem 是菜单栏下拉菜单的一项。
type MenuItem struct {
	ID        int
	Label     string
	Checked   bool
	Disabled  bool
	Separator bool
}

// Tray 是菜单栏图标 + 下拉菜单（Windows 上是托盘图标 + 右键菜单）。
//
// Run 占用主线程跑 Cocoa 主循环，必须从 main goroutine 调用。
// macOS 的惯例是点图标就展开菜单，所以 OnClick 不会被调用 ——「打开控制台」在菜单第一项。
type Tray struct {
	Tip      string
	IconPath string
	// Items 每次展开菜单时调用，这样菜单项能反映实时状态。
	Items func() []MenuItem
	// OnMenu 点菜单项回调（在独立 goroutine 里调，不卡菜单栏）。
	OnMenu func(id int)
	// OnClick 保留给 Windows 的左键单击；macOS 不用。
	OnClick func()
	// OnExit 主循环结束时回调。
	OnExit func()
}

// activeTray 是正在跑的那个图标。Cocoa 回调没有上下文指针可带，进程里也只会有一个。
var activeTray atomic.Pointer[Tray]

// Run 建图标并进入主循环，直到 Quit。不在主线程或没有图形会话时返回 ErrNoTray。
func (t *Tray) Run(ctx context.Context) error {
	if C.yogod_tray_is_main_thread() == 0 || !hasGUISession() {
		return ErrNoTray
	}
	if ctx.Err() != nil {
		return nil
	}
	activeTray.Store(t)
	defer activeTray.Store(nil)

	icon := C.CString(t.IconPath)
	tip := C.CString(t.Tip)
	defer C.free(unsafe.Pointer(icon))
	defer C.free(unsafe.Pointer(tip))
	C.yogod_tray_run(icon, tip)

	if t.OnExit != nil {
		t.OnExit()
	}
	return nil
}

// Quit 让 Run 返回。任意 goroutine 可调，可重复调用。
func (t *Tray) Quit() { C.yogod_tray_quit() }

//export yogodTrayBuild
func yogodTrayBuild() {
	t := activeTray.Load()
	if t == nil || t.Items == nil {
		return
	}
	for _, it := range t.Items() {
		label := C.CString(it.Label)
		C.yogod_tray_add(C.int(it.ID), label, cbool(it.Checked), cbool(it.Disabled), cbool(it.Separator))
		C.free(unsafe.Pointer(label))
	}
}

//export yogodTrayClicked
func yogodTrayClicked(id C.int) {
	t := activeTray.Load()
	if t == nil || t.OnMenu == nil {
		return
	}
	go t.OnMenu(int(id))
}

func cbool(b bool) C.int {
	if b {
		return 1
	}
	return 0
}
