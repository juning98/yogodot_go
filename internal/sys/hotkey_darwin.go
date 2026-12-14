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

// macOS 虚拟键码：kVK_F18 / kVK_F19 / kVK_F20。
// 在官方 HUB 里把旋钮的左转 / 右转 / 按下映射成这三个键。
var knobKeycodes = []C.int{0x4F, 0x50, 0x5A}

var (
	knobHandler atomic.Pointer[func(KnobKey)]
	knobErr     atomic.Pointer[func(error)]
)

// StartKnobKeys 把 F18 / F19 / F20 注册成全局热键，按下时回调 on。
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
	C.yogod_hotkeys_register(&knobKeycodes[0], C.int(len(knobKeycodes)))
	return nil
}

//export yogodHotKey
func yogodHotKey(id C.int, status C.int) {
	if id < 0 {
		if f := knobErr.Load(); f != nil {
			(*f)(fmt.Errorf("sys: 注册 F%d 热键失败（OSStatus %d）", 17-int(id), int(status)))
		}
		return
	}
	if f := knobHandler.Load(); f != nil {
		go (*f)(KnobKey(id))
	}
}
