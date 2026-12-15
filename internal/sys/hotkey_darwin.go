//go:build darwin

package sys

/*
#cgo LDFLAGS: -framework Carbon
#include "hotkey_darwin.h"
*/
import "C"

import (
	"fmt"
	"sync/atomic"
)

// KnobKey 是旋钮的一个动作。
type KnobKey int

const (
	KnobPrev  KnobKey = iota + 1 // 左转（逆时针）
	KnobNext                     // 右转（顺时针）
	KnobPress                    // 按下
)

// knobHotkey 是一个旋钮热键：虚拟键码 + Carbon 修饰键位 → 动作。
type knobHotkey struct {
	code, mods C.int
	key        KnobKey
	label      string
}

// Carbon 修饰键位（Events.h）：cmdKey / optionKey / controlKey。
const (
	carbonCmd     = 0x0100
	carbonOption  = 0x0800
	carbonControl = 0x1000
	hyperMods     = carbonControl | carbonOption | carbonCmd
)

// knobHotkeys 是两套旋钮键，任选一套在官方 HUB 里映射给旋钮的 左转 / 右转 / 按下：
//
//   - F18 / F19 / F20：键位表里有这几个键的键盘直接映射；
//   - Ctrl+Option+⌘ + F10 / F9 / F8：HUB 键位表只有 F1–F12 时，用三个宏发这组组合键。
//     这组组合 macOS 和常见应用都不用，也不会和键盘上的单个 F 键冲突。
//     不用 F11 / F12：macOS 默认把 F11 当「显示桌面」，HUB 录宏时根本收不到这个键。
var knobHotkeys = []knobHotkey{
	{0x4F, 0, KnobPrev, "F18"},
	{0x50, 0, KnobNext, "F19"},
	{0x5A, 0, KnobPress, "F20"},
	{0x6D, hyperMods, KnobPrev, "Ctrl+Option+⌘+F10"},
	{0x65, hyperMods, KnobNext, "Ctrl+Option+⌘+F9"},
	{0x64, hyperMods, KnobPress, "Ctrl+Option+⌘+F8"},
}

var (
	knobHandler atomic.Pointer[func(KnobKey)]
	knobErr     atomic.Pointer[func(error)]
)

// StartKnobKeys 把旋钮键（见 knobHotkeys）注册成全局热键，按下时回调 on。
//
// 用 Carbon 的 RegisterEventHotKey：只接这三个键、不监听其它输入，
// 不需要「输入监控」或「辅助功能」授权；被注册的键不会再传给前台程序。
// 事件由主线程的 Cocoa 主循环派发，所以只在菜单栏图标跑着时生效。
// 注册失败（比如键被别的程序占了）通过 onErr 报告。
func StartKnobKeys(on func(KnobKey), onErr func(error)) error {
	knobHandler.Store(&on)
	if onErr != nil {
		knobErr.Store(&onErr)
	}
	n := len(knobHotkeys)
	codes, mods, ids := make([]C.int, n), make([]C.int, n), make([]C.int, n)
	for i, h := range knobHotkeys {
		codes[i], mods[i], ids[i] = h.code, h.mods, C.int(h.key)
	}
	C.yogod_hotkeys_register(&codes[0], &mods[0], &ids[0], C.int(n))
	return nil
}

//export yogodHotKey
func yogodHotKey(id C.int, status C.int) {
	if id < 0 {
		if f := knobErr.Load(); f != nil {
			label := "?"
			if i := int(-id) - 1; i >= 0 && i < len(knobHotkeys) {
				label = knobHotkeys[i].label
			}
			(*f)(fmt.Errorf("sys: 注册旋钮热键 %s 失败（OSStatus %d）", label, int(status)))
		}
		return
	}
	if f := knobHandler.Load(); f != nil {
		go (*f)(KnobKey(id))
	}
}
