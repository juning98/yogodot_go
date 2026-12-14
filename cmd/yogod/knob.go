package main

import (
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wednesque/yogod/internal/agent"
	"github.com/wednesque/yogod/internal/sys"
)

// knobFocus 是旋钮选中某个会话后，点阵屏显示它多久（之后回到优先级最高的那个）。
const knobFocus = 12 * time.Second

// knob 把键盘旋钮变成「在等你处理的 Agent 之间切换 + 跳过去」：
//
//	转动：在等你授权 / 等你补充 / 出错的会话之间循环，点阵屏显示选中的那个；
//	按下：用深链接打开选中会话所在的应用（没选就取最该处理的那个）。
//
// 旋钮本身由用户在官方 HUB 里映射成 F18 / F19 / F20，见 sys.StartKnobKeys。
type knob struct {
	a    *app
	open func(string) error // 打开深链接；测试替换

	// mu 让旋钮动作一次一个；sel 单独原子读写 —— 广播状态时会回头读选中项，
	// 那条路不能再去抢 mu（handle 持着 mu 时会广播）。
	mu  sync.Mutex
	sel atomic.Value // string：选中会话的 key
}

func newKnob(a *app) *knob {
	return &knob{a: a, open: func(u string) error { return exec.Command("open", u).Run() }}
}

// waitingStates 是「需要你」的三种状态。
func waiting(s agent.Session) bool {
	return s.State == agent.StateWait || s.State == agent.StateAsk || s.State == agent.StateError
}

// handle 执行一次旋钮动作，返回给页面看的一句话。
//
// 调用方必须持有 a.controlMu（锁序 controlMu → k.mu）：HTTP 的非 GET 请求本来就在
// 这把锁里，热键回调自己加锁。所以这里切场景用不加锁的 switchScene。
func (k *knob) handle(key sys.KnobKey) string {
	snap := k.a.ag.Snapshot()
	var list []agent.Session
	for _, s := range snap.Sessions { // 已按优先级 + 最近排好
		if waiting(s) {
			list = append(list, s)
		}
	}
	k.mu.Lock()
	defer k.mu.Unlock()

	if key == sys.KnobPress {
		target := k.pickLocked(list, snap)
		k.sel.Store("")
		k.a.comp.SetFocus("", 0)
		k.a.api.Broadcast()
		if target == nil {
			return "没有会话可以跳转"
		}
		u := jumpURL(*target)
		if u == "" {
			return fmt.Sprintf("不知道怎么打开 %s 的会话", target.Agent)
		}
		if err := k.open(u); err != nil {
			logf("旋钮跳转失败 %s：%v", u, err)
			return "跳转失败：" + err.Error()
		}
		return "已跳到 " + sessionLabel(*target)
	}

	if len(list) == 0 {
		k.sel.Store("")
		k.a.comp.SetFocus("", 0)
		k.a.api.Broadcast()
		return "没有在等你的会话"
	}
	idx := knobStep(list, k.selected(), key)
	k.sel.Store(list[idx].Key)
	k.a.comp.SetFocus(list[idx].Key, knobFocus)
	// 点阵要能看到选择：不在伴侣场景时切过去
	if k.a.st.Snapshot().Mode != "companion" {
		if err := k.a.switchScene("companion", k.a.comp); err != nil {
			logf("旋钮切到伴侣场景失败：%v", err)
		}
	}
	k.a.api.Broadcast()
	return fmt.Sprintf("%d/%d %s", idx+1, len(list), sessionLabel(list[idx]))
}

// knobStep 算转一格之后选中第几个：没选中（或选中的已经不在等）时先选第一个，
// 也就是最该处理的那个；之后顺时针往后、逆时针往前，首尾相接。list 不能为空。
func knobStep(list []agent.Session, sel string, key sys.KnobKey) int {
	idx := -1
	for i, s := range list {
		if s.Key == sel {
			idx = i
		}
	}
	switch {
	case idx < 0:
		return 0
	case key == sys.KnobNext:
		return (idx + 1) % len(list)
	default:
		return (idx - 1 + len(list)) % len(list)
	}
}

// pickLocked 选按下时要跳的会话：仍存在的选中项 > 第一个在等的 > 最近的会话。
func (k *knob) pickLocked(list []agent.Session, snap agent.Snapshot) *agent.Session {
	if sel := k.selected(); sel != "" {
		for _, s := range snap.Sessions {
			if s.Key == sel {
				s := s
				return &s
			}
		}
	}
	if len(list) > 0 {
		return &list[0]
	}
	return snap.Top
}

// selected 返回当前选中会话的 key（页面高亮用）。
func (k *knob) selected() string {
	s, _ := k.sel.Load().(string)
	return s
}

func sessionLabel(s agent.Session) string {
	name := s.Name
	if name == "" {
		name = s.Project
	}
	if name == "" {
		return s.Agent
	}
	return s.Agent + " · " + name
}

// jumpURL 返回能直接打开这个会话的深链接；不认识的工具返回空串。
//
//	Claude Code（桌面版 Code 页）：claude://code/continue?session=<会话 id>
//	Codex（桌面版）：              codex://threads/<线程 id>
//
// 事件里的 sessionId 是 "<工具>:<原生 id>"，去掉前缀就是应用自己的 id。
func jumpURL(s agent.Session) string {
	raw := s.SessionID
	if i := strings.Index(raw, ":"); i >= 0 && raw[:i] == s.Agent {
		raw = raw[i+1:]
	}
	switch s.Agent {
	case "claude-code", "claude":
		if raw == "" {
			return "claude://code/needs-input"
		}
		return "claude://code/continue?session=" + url.QueryEscape(raw)
	case "codex":
		if raw == "" {
			return "codex://"
		}
		return "codex://threads/" + url.PathEscape(raw)
	}
	return ""
}
