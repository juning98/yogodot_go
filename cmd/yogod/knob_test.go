package main

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/wednesque/yogod/internal/agent"
	"github.com/wednesque/yogod/internal/api"
	"github.com/wednesque/yogod/internal/device"
	"github.com/wednesque/yogod/internal/engine"
	"github.com/wednesque/yogod/internal/store"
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
		exes         []string
	}{
		{knobTarget{agent: "claude-code"}, "claude://code/continue?session=last", "com.anthropic.claudefordesktop", []string{"claude.exe"}},
		{knobTarget{agent: "codex"}, "", "com.openai.codex", []string{"codex.exe", "chatgpt.exe"}},
		{knobTarget{agent: "codex", session: &agent.Session{Agent: "codex", SessionID: "codex:t1"}}, "codex://threads/t1", "com.openai.codex", []string{"codex.exe", "chatgpt.exe"}},
		{knobTarget{agent: "claude-code", session: &agent.Session{Agent: "claude-code", SessionID: "claude-code:s1"}}, "claude://code/continue?session=s1", "com.anthropic.claudefordesktop", []string{"claude.exe"}},
		{knobTarget{agent: "cursor"}, "", "", nil},
	}
	for _, c := range cases {
		link, app := jumpPlan(c.t)
		if link != c.link || app.BundleID != c.bundle || strings.Join(app.Exes, ",") != strings.Join(c.exes, ",") {
			t.Errorf("jumpPlan(%s) = %q, %+v；想要 %q, %q, %v", c.t.agent, link, app, c.link, c.bundle, c.exes)
		}
	}
}

// 按下旋钮：先发深链接再切窗口；只有 Agent、没链接、又没开窗口时才启动应用；
// 没切到前台要如实说。
func TestKnobJump(t *testing.T) {
	type call struct{ kind, arg string }
	run := func(target knobTarget, shown bool, actErr error) (string, []call) {
		var calls []call
		k := &knob{
			openLink: func(l string) error { calls = append(calls, call{"link", l}); return nil },
			activate: func(a sys.App) (bool, error) {
				calls = append(calls, call{"activate", a.BundleID})
				return shown, actErr
			},
			launch: func(a sys.App) error { calls = append(calls, call{"launch", a.Launch}); return nil },
		}
		return k.jump(target), calls
	}
	sess := &agent.Session{Agent: "claude-code", SessionID: "claude-code:s1", Name: "proj"}
	note, calls := run(knobTarget{agent: "claude-code", session: sess}, true, nil)
	if len(calls) != 2 || calls[0] != (call{"link", "claude://code/continue?session=s1"}) || calls[1] != (call{"activate", "com.anthropic.claudefordesktop"}) {
		t.Errorf("会话：应先发链接再切窗口，实际 %v", calls)
	}
	if !strings.HasPrefix(note, "已跳到") {
		t.Errorf("提示不对：%q", note)
	}
	// Codex 只有 Agent、窗口不在：启动它
	note, calls = run(knobTarget{agent: "codex"}, false, nil)
	if len(calls) != 2 || calls[0].kind != "activate" || calls[1] != (call{"launch", "codex://"}) {
		t.Errorf("Codex 没开窗口时应启动，实际 %v", calls)
	}
	if !strings.HasPrefix(note, "已打开") {
		t.Errorf("启动后的提示不对：%q", note)
	}
	// Codex 窗口在：只切过去，不再启动
	_, calls = run(knobTarget{agent: "codex"}, true, nil)
	if len(calls) != 1 || calls[0].kind != "activate" {
		t.Errorf("Codex 窗口在时只切窗口，实际 %v", calls)
	}
	// 有链接时即使没找到窗口也不另外启动（链接本身会拉起应用）
	_, calls = run(knobTarget{agent: "claude-code", session: sess}, false, nil)
	for _, c := range calls {
		if c.kind == "launch" {
			t.Errorf("有链接时不应再启动应用，实际 %v", calls)
		}
	}
	// 窗口找到了却没切到前台（前台锁、系统拒绝）：告诉用户
	note, _ = run(knobTarget{agent: "claude-code", session: sess}, true, errors.New("前台锁"))
	if !strings.Contains(note, "没能切到前台") || !strings.Contains(note, "前台锁") {
		t.Errorf("没切到前台时应如实提示，实际 %q", note)
	}
	// 不认识的工具
	if note, calls := run(knobTarget{agent: "cursor"}, false, nil); len(calls) != 0 || !strings.Contains(note, "不知道怎么打开") {
		t.Errorf("不认识的工具：%q %v", note, calls)
	}
}

// 按下旋钮时，跳转（打开链接、切窗口）在控制锁和旋钮锁之外执行：跳转卡住时，
// 控制台操作、hook 上报和下一次转动都不能跟着卡住；结果记下来给控制台看。
func TestKnobPressJumpsOutsideLocks(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ag := agent.NewStore()
	ag.Apply(agent.Event{Name: agent.EvUserMessage, SessionID: "claude-code:s1", TurnID: "1", Agent: "claude-code", EventID: "e1"})
	a := &app{st: st, dev: &device.Controller{}, ag: ag}
	a.eng = engine.New(a.dev, engine.Options{})
	a.comp = &engine.CompanionScene{Store: ag}
	a.api = api.New(api.Deps{Control: &a.controlMu, Engine: a.eng, Device: a.dev, Settings: st, Agent: ag,
		Pomodoro: engine.NewPomodoro(engine.DefaultPresets[0])})
	entered, release := make(chan struct{}), make(chan struct{})
	a.knob = &knob{
		a:        a,
		openLink: func(string) error { close(entered); <-release; return nil },
		activate: func(sys.App) (bool, error) { return true, nil },
		launch:   func(sys.App) error { return nil },
	}
	done := make(chan string, 1)
	go func() { done <- a.knobAction(sys.KnobPress) }()
	select {
	case <-entered:
	case <-time.After(3 * time.Second):
		t.Fatal("按下没有走到跳转")
	}
	if !a.controlMu.TryLock() {
		t.Fatal("跳转期间还持有控制锁")
	}
	a.controlMu.Unlock()
	if !a.knob.mu.TryLock() {
		t.Fatal("跳转期间还持有旋钮锁")
	}
	a.knob.mu.Unlock()
	close(release)
	note := <-done
	if !strings.HasPrefix(note, "已跳到") {
		t.Fatalf("结果不对：%q", note)
	}
	if got, at := a.knob.lastNote(); got != note || at.IsZero() {
		t.Fatalf("结果应记下来给控制台：%q %v", got, at)
	}
}

func TestJumpURL(t *testing.T) {
	cases := []struct {
		s    agent.Session
		want string
	}{
		{agent.Session{Agent: "claude-code", SessionID: "claude-code:ca2a4df8-37ca"}, "claude://code/continue?session=ca2a4df8-37ca"},
		{agent.Session{Agent: "claude-code", SessionID: "claude-code:a/b &问?+"}, "claude://code/continue?session=a%2Fb+%26%E9%97%AE%3F%2B"},
		{agent.Session{Agent: "codex", SessionID: "codex:019b-thread"}, "codex://threads/019b-thread"},
		{agent.Session{Agent: "codex", SessionID: "codex:t/1?x#片"}, "codex://threads/t%2F1%3Fx%23%E7%89%87"},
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

// /api/knob 走真正的 HTTP 处理链（带控制锁的那层）：它自己管锁，不能被整请求加锁
// 再锁一次而卡死；之后别的 POST 也照常能拿到控制锁。
func TestKnobEndpointThroughHandler(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ag := agent.NewStore()
	a := &app{st: st, dev: &device.Controller{}, ag: ag}
	a.eng = engine.New(a.dev, engine.Options{})
	a.comp = &engine.CompanionScene{Store: ag}
	a.api = api.New(api.Deps{Control: &a.controlMu, Engine: a.eng, Device: a.dev, Settings: st, Agent: ag,
		Pomodoro: engine.NewPomodoro(engine.DefaultPresets[0]),
		Knob: func(action string) (string, error) {
			key := map[string]sys.KnobKey{"prev": sys.KnobPrev, "next": sys.KnobNext, "press": sys.KnobPress}[action]
			return a.knobAction(key), nil
		}})
	var links []string
	a.knob = &knob{
		a:        a,
		openLink: func(link string) error { links = append(links, link); return nil },
		activate: func(sys.App) (bool, error) { return true, nil },
		launch:   func(sys.App) error { t.Error("已有会话链接，不应重复启动应用"); return nil },
	}
	h := a.api.Handler()
	act := func(action string) {
		t.Helper()
		done := make(chan int, 1)
		go func() {
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, httptest.NewRequest(http.MethodPost, "/api/knob", strings.NewReader(`{"action":"`+action+`"}`)))
			done <- rec.Code
		}()
		select {
		case code := <-done:
			if code != http.StatusOK {
				t.Fatalf("%s：HTTP %d", action, code)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("%s：/api/knob 卡住了（控制锁被锁了两次？）", action)
		}
		if !a.controlMu.TryLock() {
			t.Fatalf("%s 之后控制锁没放开", action)
		}
		a.controlMu.Unlock()
	}
	act("next")
	act("press") // 无会话时选中 Claude，打开最近一次会话。
	ag.Apply(agent.Event{Name: agent.EvApprovalRequested, Agent: "claude-code", SessionID: "claude-code:c1", TurnID: "1", EventID: "e1"})
	ag.Apply(agent.Event{Name: agent.EvUserMessage, Agent: "codex", SessionID: "codex:t1", TurnID: "2", EventID: "e2"})
	act("next")
	act("prev")
	act("press") // 回到等待授权的 Claude 会话。
	act("next")
	act("press") // 按下后已清除选中状态，从 Claude 转到 Codex。
	if len(links) != 3 || links[0] != "claude://code/continue?session=last" ||
		links[1] != "claude://code/continue?session=c1" || links[2] != "codex://threads/t1" {
		t.Fatalf("旋钮跳转链接不符：%v", links)
	}
}
