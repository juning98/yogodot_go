//go:build windows

package sys

import (
	"fmt"
	"runtime"
	"strings"
	"unsafe"
)

var (
	procRegisterHotKey   = moduser32.NewProc("RegisterHotKey")
	procUnregisterHotKey = moduser32.NewProc("UnregisterHotKey")
)

// RegisterHotKey 的修饰键位（winuser.h）。
const (
	modAlt      = 0x0001
	modControl  = 0x0002
	modWin      = 0x0008
	modNoRepeat = 0x4000 // 按住不放不连发
	hyperMods   = modControl | modAlt | modWin
	wmHotkey    = 0x0312
)

// knobHotkey 是一个旋钮热键：虚拟键码 + 修饰键位 → 动作。
type knobHotkey struct {
	vk, mods uintptr
	key      KnobKey
	label    string
}

// knobHotkeys 和 macOS 是同一套键（官方 HUB 的宏在两边发的是同样的物理键，
// HUB 里的「Win」在 macOS 上是 ⌘、在 Windows 上是 Win 键）：
//
//   - F18 / F19 / F20：键位表里有这几个键的键盘直接映射；
//   - Ctrl+Alt+Win + F10 / F9 / F8：HUB 键位表只有 F1–F12 时，用三个宏发这组组合键。
var knobHotkeys = []knobHotkey{
	{0x81, 0, KnobPrev, "F18"}, // VK_F18
	{0x82, 0, KnobNext, "F19"},
	{0x83, 0, KnobPress, "F20"},
	{0x79, hyperMods, KnobPrev, "Ctrl+Alt+Win+F10"}, // VK_F10
	{0x78, hyperMods, KnobNext, "Ctrl+Alt+Win+F9"},
	{0x77, hyperMods, KnobPress, "Ctrl+Alt+Win+F8"},
}

// StartKnobKeys 把旋钮键（见 knobHotkeys）注册成全局热键，按下时回调 on。
//
// 用 RegisterHotKey：只接这几个键、不监听其它输入，被注册的键也不会再传给前台程序。
// 热键消息投递到注册它的线程，所以起一个锁定在 OS 线程上的 goroutine 自己泵消息，
// 不依赖托盘的消息循环。回调就在这个线程上执行。
// 一部分键被别的程序占用时照常启用其余的，通过 onErr 报告；全部失败才返回错误。
func StartKnobKeys(on func(KnobKey), onErr func(error)) error {
	ready := make(chan error, 1)
	go func() {
		runtime.LockOSThread() // 不解锁：这个线程从此只给热键用

		var failed []string
		ok := 0
		for i, h := range knobHotkeys {
			r, _, err := procRegisterHotKey.Call(0, uintptr(i+1), h.mods|modNoRepeat, h.vk)
			if r == 0 {
				failed = append(failed, fmt.Sprintf("%s（%v）", h.label, err))
				continue
			}
			ok++
		}
		if ok == 0 {
			ready <- fmt.Errorf("sys: 旋钮热键全部注册失败：%s", strings.Join(failed, "、"))
			return
		}
		if len(failed) > 0 && onErr != nil {
			onErr(fmt.Errorf("sys: 这些旋钮热键被别的程序占用：%s", strings.Join(failed, "、")))
		}
		ready <- nil

		var m msgStruct
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 { // WM_QUIT 或出错
				for i := range knobHotkeys {
					procUnregisterHotKey.Call(0, uintptr(i+1))
				}
				return
			}
			if m.Message != wmHotkey {
				continue
			}
			if i := int(m.WParam) - 1; i >= 0 && i < len(knobHotkeys) && on != nil {
				on(knobHotkeys[i].key)
			}
		}
	}()
	return <-ready
}
