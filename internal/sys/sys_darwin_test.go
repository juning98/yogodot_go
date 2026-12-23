//go:build darwin

package sys

import (
	"os"
	"strings"
	"testing"
)

func TestSingleInstanceBlocks(t *testing.T) {
	name := "yogod-test-" + strings.ReplaceAll(t.Name(), "/", "-")
	a, err := AcquireSingleInstance(name)
	if err != nil {
		t.Fatalf("第一次加锁: %v", err)
	}
	defer a.Close()
	if !a.Acquired() {
		t.Fatal("第一个实例应该拿到锁")
	}
	b, err := AcquireSingleInstance(name)
	if err != nil {
		t.Fatalf("第二次加锁: %v", err)
	}
	defer b.Close()
	if b.Acquired() {
		t.Fatal("第二个实例不该拿到锁")
	}
	a.Close()
	a.Close() // 可重复关
	c, err := AcquireSingleInstance(name)
	if err != nil {
		t.Fatalf("释放后再加锁: %v", err)
	}
	defer c.Close()
	if !c.Acquired() {
		t.Fatal("锁释放后应该能再拿到")
	}
	if dir, err := os.UserConfigDir(); err == nil {
		os.RemoveAll(dir + "/" + name)
	}
}

func TestEmptyNameFails(t *testing.T) {
	if _, err := AcquireSingleInstance(""); err == nil {
		t.Fatal("空名字应该报错")
	}
}

// TestInputTimers 只验证查询能用、不会返回负数或 NaN；具体值取决于有没有人在动键鼠。
func TestInputTimers(t *testing.T) {
	if s := IdleSeconds(-1); s < 0 {
		t.Fatalf("IdleSeconds 查不到：%v", s)
	}
	_ = RecentInput(TypingGuardMS)
	_ = RecentKeyInput(TypingGuardMS)
	if err := StartKeyHook(); err != nil {
		t.Fatalf("StartKeyHook: %v", err)
	}
	t.Logf("空闲 %.1fs，锁屏=%v，图形会话=%v", IdleSeconds(0), Locked(), hasGUISession())
}

func TestLaunchAgentPlist(t *testing.T) {
	got := string(launchAgentPlist(`/Users/a b/yogod&<x>`))
	for _, want := range []string{
		"<string>io.github.yogod</string>",
		"<string>/Users/a b/yogod&amp;&lt;x&gt;</string>",
		"<string>-no-console</string>",
		"<key>RunAtLoad</key>",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("plist 缺少 %q", want)
		}
	}
}
