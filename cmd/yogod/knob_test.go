package main

import (
	"strings"
	"testing"
	"time"

	"github.com/wednesque/yogod/internal/agent"
	"github.com/wednesque/yogod/internal/sys"
)

func TestKnobStepCyclesFromMostUrgent(t *testing.T) {
	ids := []string{"a", "b", "c"}
	if i := knobStep(ids, "", sys.KnobPrev); i != 0 {
		t.Fatalf("第一次转应选最该处理的那个，实际 %d", i)
	}
	if i := knobStep(ids, "gone", sys.KnobNext); i != 0 {
		t.Fatalf("选中的已不在列表里时应回到第一个，实际 %d", i)
	}
	if i := knobStep(ids, "c", sys.KnobNext); i != 0 {
		t.Fatalf("顺时针到底应回到开头，实际 %d", i)
	}
	if i := knobStep(ids, "a", sys.KnobPrev); i != 2 {
		t.Fatalf("逆时针从开头应到末尾，实际 %d", i)
	}
	if i := knobStep(ids, "b", sys.KnobNext); i != 2 {
		t.Fatalf("顺时针应往后一格，实际 %d", i)
	}
}

func targetIDs(ts []knobTarget) []string {
	out := make([]string, len(ts))
	for i, t := range ts {
		out[i] = t.id
	}
	return out
}

// 没有任何会话时也能在 Claude Code 和 Codex 之间切换。
func TestKnobTargetsAlwaysListBothAgents(t *testing.T) {
	got := targetIDs(knobTargets(agent.Snapshot{}))
	if len(got) != 2 || got[0] != "a:claude-code" || got[1] != "a:codex" {
		t.Fatalf("没有会话时应列出两个 Agent，实际 %v", got)
	}
}

// 在等你的会话排最前；每个 Agent 再列一项（取它最近的会话），已有会话在等的 Agent 不重复。
func TestKnobTargetsWaitingFirstThenAgents(t *testing.T) {
	snap := agent.Snapshot{Sessions: []agent.Session{
		{Key: "k-claude-wait", Agent: "claude-code", State: agent.StateWait, At: 10},
		{Key: "k-codex-old", Agent: "codex", State: agent.StateIdle, At: 5},
		{Key: "k-codex-new", Agent: "codex", State: agent.StateBusy, At: 9},
		{Key: "k-claude-busy", Agent: "claude-code", State: agent.StateBusy, At: 8},
		{Key: "k-oc", Agent: "opencode", State: agent.StateIdle, At: 1},
	}}
	got := targetIDs(knobTargets(snap))
	want := []string{"s:k-claude-wait", "s:k-codex-new", "s:k-oc"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("旋钮列表 = %v，想要 %v", got, want)
	}
}

func TestJumpPlan(t *testing.T) {
	cases := []struct {
		t            knobTarget
		link, bundle string
	}{
		{knobTarget{agent: "claude-code"}, "claude://code/continue?session=last", "com.anthropic.claudefordesktop"},
		{knobTarget{agent: "codex"}, "", "com.openai.codex"},
		{knobTarget{agent: "codex", session: &agent.Session{Agent: "codex", SessionID: "codex:t1"}}, "codex://threads/t1", "com.openai.codex"},
		{knobTarget{agent: "claude-code", session: &agent.Session{Agent: "claude-code", SessionID: "claude-code:s1"}}, "claude://code/continue?session=s1", "com.anthropic.claudefordesktop"},
		{knobTarget{agent: "cursor"}, "", ""},
	}
	for _, c := range cases {
		link, bundle := jumpPlan(c.t)
		if link != c.link || bundle != c.bundle {
			t.Errorf("jumpPlan(%s) = %q, %q；想要 %q, %q", c.t.agent, link, bundle, c.link, c.bundle)
		}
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

// 第一次转从点阵上正显示的会话出发：不会先「选中」屏幕上已经是它的那一项。
func TestKnobStartsFromDisplayedItem(t *testing.T) {
	claude := agent.Session{Key: "k-claude", Agent: "claude-code", State: agent.StateBusy, At: 9}
	snap := agent.Snapshot{Sessions: []agent.Session{claude}, Top: &claude}
	targets := knobTargets(snap)
	k := &knob{}
	cur := k.currentLocked(targets, snap)
	if cur != "s:k-claude" {
		t.Fatalf("当前显示的应是 Claude 会话，实际 %q", cur)
	}
	ids := targetIDs(targets)
	if got := ids[knobStep(ids, cur, sys.KnobNext)]; got != "a:codex" {
		t.Fatalf("第一次右转应到 Codex，实际 %s", got)
	}
	// 选中过期后回到「显示的是最顶上的会话」
	k.sel.Store("a:codex")
	k.selAt.Store(time.Now().Add(-2 * knobFocus).UnixNano())
	if cur := k.currentLocked(targets, snap); cur != "s:k-claude" {
		t.Fatalf("选中过期后应从显示的会话出发，实际 %q", cur)
	}
	k.selAt.Store(time.Now().UnixNano())
	if cur := k.currentLocked(targets, snap); cur != "a:codex" {
		t.Fatalf("显示期内应从选中项出发，实际 %q", cur)
	}
}
