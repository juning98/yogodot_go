//go:build windows

package sys

import (
	"strings"
	"testing"
	"time"
)

func TestKnobBindings(t *testing.T) {
	want := []knobHotkey{
		{0x81, 0, KnobPrev, "F18"}, {0x82, 0, KnobNext, "F19"}, {0x83, 0, KnobPress, "F20"},
		{0x79, 11, KnobPrev, "Ctrl+Alt+Win+F10"}, {0x78, 11, KnobNext, "Ctrl+Alt+Win+F9"}, {0x77, 11, KnobPress, "Ctrl+Alt+Win+F8"},
	}
	if len(want) != len(knobHotkeys) || modNoRepeat != 0x4000 {
		t.Fatal("hotkey contract")
	}
	for i, h := range want {
		if knobHotkeys[i] != h {
			t.Fatal(i, h)
		}
	}
}

// 在桌面上短暂注册真实热键，消息只发给测试线程，不向前台程序模拟按键。
func TestLiveKnobRegistration(t *testing.T) {
	var warning string
	record := func(err error) { warning = err.Error() }
	first, err := registerKnobKeys(knobHotkeys[:1], nil, nil)
	if err != nil {
		t.Skipf("本机已占用或无桌面：%v", err)
	}
	defer first.stop()
	partial, err := registerKnobKeys(knobHotkeys, nil, record)
	if err != nil {
		t.Skipf("本机其余键不可用：%v", err)
	}
	defer partial.stop()
	if !strings.Contains(warning, "F18") {
		t.Fatalf("missing conflict: %s", warning)
	}
	t.Log("partial:", warning)
	if loop, err := registerKnobKeys(knobHotkeys, nil, nil); err == nil {
		loop.stop()
		t.Fatal("duplicate succeeded")
	} else {
		for _, h := range knobHotkeys {
			if !strings.Contains(err.Error(), h.label) {
				t.Fatal("missing conflict label", h.label)
			}
		}
		t.Log("all conflicts reported")
	}
	first.stop()
	partial.stop()
	warning = ""
	events := make(chan KnobKey, 64)
	l, err := registerKnobKeys(knobHotkeys, func(k KnobKey) { events <- k }, record)
	if err != nil {
		t.Fatal(err)
	}
	defer l.stop()
	if warning != "" {
		t.Skipf("存在外部热键冲突：%s", warning)
	}
	for i := 0; i < 48; i++ {
		id := uintptr(i%6 + 1)
		if ok, _, e := procPostThreadMessageW.Call(l.thread, wmHotkey, id, 0); ok == 0 {
			t.Fatal(e)
		}
	}
	for i := 0; i < 48; i++ {
		select {
		case key := <-events:
			if key != knobHotkeys[i%6].key {
				t.Fatalf("event %d=%d", i, key)
			}
		case <-time.After(time.Second):
			t.Fatal("stalled pump")
		}
	}
	l.stop()
	blocked, release := make(chan struct{}), make(chan struct{})
	defer close(release)
	again, err := registerKnobKeys(knobHotkeys, func(KnobKey) { close(blocked); <-release }, record)
	if err != nil || warning != "" {
		t.Fatal("not released", err, warning)
	}
	defer again.stop()
	procPostThreadMessageW.Call(again.thread, wmHotkey, 3, 0)
	select {
	case <-blocked:
	case <-time.After(time.Second):
		t.Fatal("missing press")
	}
	again.stop()
	select {
	case <-again.done:
	default:
		t.Fatal("blocked callback prevented shutdown")
	}
	t.Log("registered 6 keys, delivered 48 WM_HOTKEY messages, re-registered and stopped with blocked callback")
}

func TestLiveWindowClassification(t *testing.T) {
	ws := topWindows()
	app := App{BundleID: "com.openai.codex", Exes: []string{"codex.exe", "chatgpt.exe"}}
	for _, w := range ws {
		if !w.visible || w.owned || w.tool || !matchExe(w.exe, app.Exes) {
			continue
		}
		t.Logf("candidate: chatgpt.exe=%t codexPackage=%t codexTitle=%t matched=%t", matchExe(w.exe, []string{"chatgpt.exe"}), strings.Contains(strings.ToLower(w.exe), "openai.codex_"), w.codexTitle, pickActivationWindow([]appWindow{w}, app).handle != 0)
	}
	if err := bringToFront(appWindow{}); err == nil {
		t.Fatal("invalid window reported as activated")
	}
}
