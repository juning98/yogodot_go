//go:build windows

package sys

import (
	"fmt"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"
)

var (
	procPostThreadMessageW = moduser32.NewProc("PostThreadMessageW")
	procPeekMessageW       = moduser32.NewProc("PeekMessageW")
	procRegisterHotKey     = moduser32.NewProc("RegisterHotKey")
	procUnregisterHotKey   = moduser32.NewProc("UnregisterHotKey")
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

// StartKnobKeys 保留原入口；托盘使用可显式退出的 ListenKnobKeys。
func StartKnobKeys(on func(KnobKey), onErr func(error)) error {
	_, err := ListenKnobKeys(on, onErr)
	return err
}

type keyLoop struct {
	thread uintptr
	done   chan struct{}
	once   sync.Once
}

func (l *keyLoop) stop() {
	l.once.Do(func() {
		select {
		case <-l.done:
			return
		default:
		}
		procPostThreadMessageW.Call(l.thread, wmQuit, 0, 0)
		select {
		case <-l.done:
		case <-time.After(time.Second):
		}
	})
}

func ListenKnobKeys(on func(KnobKey), onErr func(error)) (func(), error) {
	loop, err := registerKnobKeys(knobHotkeys, on, onErr)
	if err != nil {
		return nil, err
	}
	return loop.stop, nil
}

func registerKnobKeys(bindings []knobHotkey, on func(KnobKey), onErr func(error)) (*keyLoop, error) {
	ready := make(chan error, 1)
	l := &keyLoop{done: make(chan struct{})}
	keys := make(chan KnobKey, 64)
	go func() {
		runtime.LockOSThread()
		defer close(l.done)
		l.thread, _, _ = procGetCurrentThreadId.Call()
		var m msgStruct
		// 创建线程消息队列后才允许调用方投递 WM_QUIT。
		procPeekMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0, 0)
		var failed []string
		registered := make(map[uintptr]KnobKey)
		defer func() {
			for id := range registered {
				procUnregisterHotKey.Call(0, id)
			}
		}()
		for i, h := range bindings {
			id := uintptr(i + 1)
			r, _, err := procRegisterHotKey.Call(0, id, h.mods|modNoRepeat, h.vk)
			if r == 0 {
				failed = append(failed, fmt.Sprintf("%s（%v）", h.label, err))
				continue
			}
			registered[id] = h.key
		}
		if len(registered) == 0 {
			ready <- fmt.Errorf("sys: 旋钮热键全部注册失败：%s", strings.Join(failed, "、"))
			return
		}
		if len(failed) > 0 && onErr != nil {
			onErr(fmt.Errorf("sys: 这些旋钮热键被别的程序占用：%s", strings.Join(failed, "、")))
		}
		ready <- nil
		for {
			r, _, _ := procGetMessageW.Call(uintptr(unsafe.Pointer(&m)), 0, 0, 0)
			if int32(r) <= 0 {
				return
			}
			if key, ok := registered[m.WParam]; m.Message == wmHotkey && ok {
				// 单个有界队列保持顺序。极端过载时丢弃多余消息，避免卡住退出。
				select {
				case keys <- key:
				default:
				}
			}
		}
	}()
	if err := <-ready; err != nil {
		return nil, err
	}
	go func() {
		for {
			select {
			case <-l.done:
				return
			case key := <-keys:
				if on != nil {
					on(key)
				}
			}
		}
	}()
	return l, nil
}
