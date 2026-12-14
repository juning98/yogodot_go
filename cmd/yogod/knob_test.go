package main

import (
	"testing"
	"time"

	"github.com/wednesque/yogod/internal/agent"
	"github.com/wednesque/yogod/internal/sys"
)

func TestKnobStepCyclesFromMostUrgent(t *testing.T) {
	list := []agent.Session{{Key: "a"}, {Key: "b"}, {Key: "c"}}
	if i := knobStep(list, "", sys.KnobPrev); i != 0 {
		t.Fatalf("第一次转应选最该处理的那个，实际 %d", i)
	}
	if i := knobStep(list, "gone", sys.KnobNext); i != 0 {
		t.Fatalf("选中的已不在等时应回到第一个，实际 %d", i)
	}
	if i := knobStep(list, "c", sys.KnobNext); i != 0 {
		t.Fatalf("顺时针到底应回到开头，实际 %d", i)
	}
	if i := knobStep(list, "a", sys.KnobPrev); i != 2 {
		t.Fatalf("逆时针从开头应到末尾，实际 %d", i)
	}
	if i := knobStep(list, "b", sys.KnobNext); i != 2 {
		t.Fatalf("顺时针应往后一格，实际 %d", i)
	}
}

func TestJumpURL(t *testing.T) {
	cases := []struct {
		s    agent.Session
		want string
	}{
		{agent.Session{Agent: "claude-code", SessionID: "claude-code:ca2a4df8-37ca"}, "claude://code/continue?session=ca2a4df8-37ca"},
		{agent.Session{Agent: "codex", SessionID: "codex:019b-thread"}, "codex://threads/019b-thread"},
		{agent.Session{Agent: "claude-code", SessionID: "claude-code:"}, "claude://code/needs-input"},
		{agent.Session{Agent: "cursor", SessionID: "cursor:x"}, ""},
		// 前缀不是自己的工具名：整段当原生 id
		{agent.Session{Agent: "codex", SessionID: "raw:id"}, "codex://threads/raw:id"},
	}
	for _, c := range cases {
		if got := jumpURL(c.s); got != c.want {
			t.Errorf("jumpURL(%s/%s) = %q，想要 %q", c.s.Agent, c.s.SessionID, got, c.want)
		}
	}
}

func TestWaitingStates(t *testing.T) {
	for st, want := range map[agent.State]bool{
		agent.StateWait: true, agent.StateAsk: true, agent.StateError: true,
		agent.StateBusy: false, agent.StateIdle: false, agent.StateDone: false,
	} {
		if waiting(agent.Session{State: st}) != want {
			t.Errorf("%s 是否算在等你：想要 %v", st, want)
		}
	}
}

// 回归：handle 持着 mu 时会广播状态，广播又回头读选中项 —— selected 不能等 mu。
func TestKnobSelectedDoesNotWaitForHandle(t *testing.T) {
	k := &knob{}
	k.sel.Store("s1")
	k.mu.Lock()
	defer k.mu.Unlock()
	done := make(chan string, 1)
	go func() { done <- k.selected() }()
	select {
	case got := <-done:
		if got != "s1" {
			t.Fatalf("selected = %q", got)
		}
	case <-time.After(time.Second):
		t.Fatal("selected 在 handle 持锁时卡住了（会死锁）")
	}
}
