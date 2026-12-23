//go:build darwin

// macOS 实现：空闲/打字用 CoreGraphics 的事件源计时，锁屏读会话字典。
// 都是只读查询，不装事件钩子，也就不需要「输入监控」或「辅助功能」授权。
package sys

/*
#cgo LDFLAGS: -framework CoreGraphics -framework CoreFoundation
#include <CoreGraphics/CoreGraphics.h>

static double yogod_idle_any(void) {
	return CGEventSourceSecondsSinceLastEventType(kCGEventSourceStateCombinedSessionState, kCGAnyInputEventType);
}

static double yogod_idle_key(void) {
	return CGEventSourceSecondsSinceLastEventType(kCGEventSourceStateCombinedSessionState, kCGEventKeyDown);
}

static int dict_bool(CFDictionaryRef d, CFStringRef key, int fallback) {
	CFTypeRef v = CFDictionaryGetValue(d, key);
	if (v && CFGetTypeID(v) == CFBooleanGetTypeID()) {
		return CFBooleanGetValue((CFBooleanRef)v) ? 1 : 0;
	}
	return fallback;
}

// 1 = 锁屏或会话不在前台（快速切换到了别的用户），0 = 正常，
// -1 = 没有图形会话（比如从 ssh 里跑）
static int yogod_locked(void) {
	CFDictionaryRef d = CGSessionCopyCurrentDictionary();
	if (!d) return -1;
	int locked = dict_bool(d, CFSTR("CGSSessionScreenIsLocked"), 0);
	if (!dict_bool(d, kCGSessionOnConsoleKey, 1)) {
		locked = 1;
	}
	CFRelease(d);
	return locked;
}
*/
import "C"

import (
	"math"
	"time"
)

// TypingGuardMS 是"最近这段时间内算正在打字"的窗口。
const TypingGuardMS = 250

func validSeconds(s float64) bool { return !math.IsNaN(s) && !math.IsInf(s, 0) && s >= 0 }

// IdleSeconds 返回距离上次键盘/鼠标输入过了多少秒。查不到时返回 fallback。
func IdleSeconds(fallback float64) float64 {
	s := float64(C.yogod_idle_any())
	if !validSeconds(s) {
		return fallback
	}
	return s
}

// RecentInput 报告最近 ms 毫秒内有没有键鼠输入（鼠标移动也算）。
func RecentInput(ms int) bool {
	s := float64(C.yogod_idle_any())
	return validSeconds(s) && s*1000 < float64(ms)
}

// StartKeyHook 在 macOS 上不需要装钩子：事件源能单独查"上次按键"的时间。
func StartKeyHook() error { return nil }

// RecentKeyInput 报告最近 ms 毫秒内有没有**按键盘**（鼠标不算）。
func RecentKeyInput(ms int) bool {
	s := float64(C.yogod_idle_key())
	return validSeconds(s) && s*1000 < float64(ms)
}

// Locked 报告屏幕是不是锁了，或者快速用户切换到了别人那边（和 Windows 上
// 输入桌面不归自己时一样算锁屏）。没有图形会话时当作没锁 —— 那种场景下
// 没人看键盘，熄灯交给空闲计时。
func Locked() bool { return C.yogod_locked() == 1 }

// Now 是一个便于测试的时钟入口。
func Now() time.Time { return time.Now() }

// hasGUISession 报告进程是否连着图形会话（从 ssh 里跑时没有）。
func hasGUISession() bool { return C.yogod_locked() != -1 }
