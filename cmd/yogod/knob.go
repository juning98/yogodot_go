package main

import (
	"fmt"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wednesque/yogod/internal/agent"
	"github.com/wednesque/yogod/internal/sys"
)

// knobFocus 是旋钮选中某一项后，点阵屏显示它多久（之后回到优先级最高的那个）。
const knobFocus = 12 * time.Second

// knobAgents 是旋钮总会列出的 Agent（这台机器上的两个）；会话里出现过的其它工具排在后面。
var knobAgents = []string{"claude-code", "codex"}

// knob 把键盘旋钮变成「在 Agent 之间切换 + 跳过去」：
//
//	转动：先在等你授权 / 等你补充 / 出错的会话之间切换，再到每个 Agent（Claude Code、
//	      Codex……）—— 没有会话在等时也能在两个 Agent 之间切；点阵屏显示选中的那个；
//	按下：打开选中项 —— 会话就用深链接跳到那个会话，只有 Agent 就打开它最近的会话或应用。
//
// 旋钮本身由用户在官方 HUB 里映射成热键，见 sys.StartKnobKeys。
type knob struct {
	a        *app
	openLink func(string) error          // 打开深链接；测试替换
	activate func(sys.App) (bool, error) // 把应用的窗口切到前台；没有窗口返回 false；测试替换
	launch   func(sys.App) error         // 启动没在运行的应用；测试替换

	// mu 让旋钮动作一次一个；sel 单独原子读写 —— 广播状态时会回头读选中项，
	// 那条路不能再去抢 mu（handle 持着 mu 时会广播）。
	mu    sync.Mutex
	sel   atomic.Value // string：选中项的 id（见 knobTarget）
	selAt atomic.Int64 // 最近一次转动的时间（UnixNano）；超过 knobFocus 选中就失效

	serial      uint64 // 仅由 controlMu 保护，较旧的跳转结果不得覆盖后来的转动
	jumping     atomic.Bool
	jumpTimeout time.Duration
	last        atomic.Pointer[knobNote] // 最近一次旋钮动作的结果，控制台显示（实体旋钮也看得到）
}

// knobNote 是一次旋钮动作的结果。
type knobNote struct {
	text string
	at   time.Time
}

// lastNote 返回最近一次旋钮动作的结果和时间；没有过返回零值。
func (k *knob) lastNote() (string, time.Time) {
	if n := k.last.Load(); n != nil {
		return n.text, n.at
	}
	return "", time.Time{}
}

func newKnob(a *app) *knob {
	return &knob{
		a:        a,
		openLink: sys.OpenBrowser,
		activate: sys.ActivateApp,
		launch:   sys.LaunchApp,
	}
}

// waiting 报告会话是不是「需要你」：等你授权、等你补充、出错。
func waiting(s agent.Session) bool {
	return s.State == agent.StateWait || s.State == agent.StateAsk || s.State == agent.StateError
}

// knobTarget 是旋钮能选中的一项：一个会话，或一个还没有会话的 Agent。
type knobTarget struct {
	id      string // "s:<会话 key>" 或 "a:<agent>"
	agent   string
	session *agent.Session // nil = 这个 Agent 还没有会话
}

// knobTargets 列出旋钮能选的项：先是在等你的会话（按优先级），再是每个 Agent 一项 ——
// 有会话就取它最近的那个，没有也照样列出（固定的 Claude Code、Codex）。
// 已经有会话在等的 Agent 不再重复列一项。
func knobTargets(snap agent.Snapshot) []knobTarget {
	var out []knobTarget
	listed := map[string]bool{}
	for _, s := range snap.Sessions { // 已按优先级 + 最近排好
		if waiting(s) {
			s := s
			out = append(out, knobTarget{id: "s:" + s.Key, agent: s.Agent, session: &s})
			listed[s.Agent] = true
		}
	}
	agents := append([]string{}, knobAgents...)
	for _, s := range snap.Sessions {
		if !slices.Contains(agents, s.Agent) {
			agents = append(agents, s.Agent)
		}
	}
	for _, ag := range agents {
		if listed[ag] {
			continue
		}
		var latest *agent.Session
		for _, s := range snap.Sessions {
			if s.Agent != ag {
				continue
			}
			if latest == nil || s.At > latest.At || (s.At == latest.At && s.EventAt > latest.EventAt) {
				s := s
				latest = &s
			}
		}
		if latest != nil {
			out = append(out, knobTarget{id: "s:" + latest.Key, agent: ag, session: latest})
		} else {
			out = append(out, knobTarget{id: "a:" + ag, agent: ag})
		}
	}
	return out
}

// handle 执行一次旋钮动作里要加锁的部分：转动时选中下一项，按下时确定跳转目标、
// 清掉选中状态。返回给页面看的一句话；按下且有目标时返回要跳的目标，由调用方在
// 释放锁之后调用 jump（见 app.knobAction）—— 打开链接、切窗口可能被卡住的前台
// 应用拖住，不能连带卡住控制台操作和 hook 上报。
//
// 调用方必须持有 a.controlMu（锁序 controlMu → k.mu），所以这里切场景用不加锁的 switchScene。
func (k *knob) handle(key sys.KnobKey) (string, *knobTarget) {
	snap := k.a.ag.Snapshot()
	targets := knobTargets(snap)
	k.mu.Lock()
	defer k.mu.Unlock()

	if key == sys.KnobPress {
		t := k.pickLocked(targets, snap)
		k.sel.Store("")
		k.a.comp.SetFocus("", 0)
		k.a.api.Broadcast()
		if t == nil {
			return "没有可以跳转的 Agent", nil
		}
		return "", t
	}

	if len(targets) == 0 {
		return "没有可以切换的 Agent", nil
	}
	ids := make([]string, len(targets))
	for i, t := range targets {
		ids[i] = t.id
	}
	// 从点阵上正显示的那一项出发：选中还在显示期内就是它，否则是当前最顶上的会话。
	// 这样每转一格都会换一张脸，不会先「选中」屏幕上已经在显示的那个。
	idx := knobStep(ids, k.currentLocked(targets, snap), key)
	t := targets[idx]
	k.sel.Store(t.id)
	k.selAt.Store(time.Now().UnixNano())
	if t.session != nil {
		k.a.comp.SetFocus(t.session.Key, knobFocus)
	} else {
		k.a.comp.SetFocusAgent(t.agent, knobFocus)
	}
	// 点阵要能看到选择：不在伴侣场景时切过去
	if k.a.st.Snapshot().Mode != "companion" {
		if err := k.a.switchScene("companion", k.a.comp); err != nil {
			logf("旋钮切到伴侣场景失败：%v", err)
		}
	}
	k.a.api.Broadcast()
	return fmt.Sprintf("%d/%d %s", idx+1, len(targets), targetLabel(t)), nil
}

// knobStep 算转一格之后选中第几项：没选中（或选中的已经不在列表里）时先选第一项，
// 也就是最该处理的那个；之后顺时针往后、逆时针往前，首尾相接。ids 不能为空。
func knobStep(ids []string, sel string, key sys.KnobKey) int {
	idx := slices.Index(ids, sel)
	switch {
	case idx < 0:
		return 0
	case key == sys.KnobNext:
		return (idx + 1) % len(ids)
	default:
		return (idx - 1 + len(ids)) % len(ids)
	}
}

// activeSelection 返回还在显示期内的选中项 id；过期或没选返回空串。
func (k *knob) activeSelection() string {
	sel := k.selected()
	if sel == "" || time.Since(time.Unix(0, k.selAt.Load())) > knobFocus {
		return ""
	}
	return sel
}

// currentLocked 返回点阵上正显示的那一项的 id：显示期内的选中项，否则是最顶上的会话
// （对应列表里它那一项，或它所属 Agent 的那一项）；都没有返回空串。
func (k *knob) currentLocked(targets []knobTarget, snap agent.Snapshot) string {
	if sel := k.activeSelection(); sel != "" {
		return sel
	}
	if snap.Top == nil {
		return ""
	}
	for _, t := range targets {
		if t.session != nil && t.session.Key == snap.Top.Key {
			return t.id
		}
	}
	for _, t := range targets {
		if t.agent == snap.Top.Agent {
			return t.id
		}
	}
	return ""
}

// pickLocked 选按下时要跳的项：显示期内的选中项 > 第一个在等的会话 > 最近的会话。
func (k *knob) pickLocked(targets []knobTarget, snap agent.Snapshot) *knobTarget {
	if sel := k.activeSelection(); sel != "" {
		for _, t := range targets {
			if t.id == sel {
				t := t
				return &t
			}
		}
	}
	if len(targets) > 0 && targets[0].session != nil && waiting(*targets[0].session) {
		return &targets[0]
	}
	if snap.Top != nil {
		top := *snap.Top
		return &knobTarget{id: "s:" + top.Key, agent: top.Agent, session: &top}
	}
	return nil
}

// selected 返回当前选中项的 id。
func (k *knob) selected() string {
	s, _ := k.sel.Load().(string)
	return s
}

// selectedSession 返回选中的会话 key（页面高亮会话行用）；选中的是 Agent 时为空。
func (k *knob) selectedSession() string {
	return strings.TrimPrefix(k.activeSelection(), "s:")
}

func targetLabel(t knobTarget) string {
	if t.session != nil {
		return sessionLabel(*t.session)
	}
	return t.agent
}

// Codex 在部分 Windows 安装中由 ChatGPT.exe 承载，还需在系统层核对应用身份。
var (
	claudeApp = sys.App{BundleID: "com.anthropic.claudefordesktop", Exes: []string{"claude.exe"}, Launch: "claude://"}
	codexApp  = sys.App{BundleID: "com.openai.codex", Exes: []string{"codex.exe", "chatgpt.exe"}, Launch: "codex://"}
	agentApps = map[string]sys.App{"claude-code": claudeApp, "claude": claudeApp, "codex": codexApp}
)

// jump 打开选中项：先发深链接（应用收到后切到那个会话），再把应用窗口切到前台 ——
// yogod 在后台运行，只发深链接时窗口可能留在别的桌面或被前台锁挡住。
// 只有 Agent、没有链接且应用没开窗口时启动它。不持有任何锁调用（见 handle）。
// 返回给用户看的结果，没切到前台也如实说。
func (k *knob) jump(t knobTarget) string {
	return k.jumpWhile(t, func() bool { return true })
}

func (k *knob) jumpWhile(t knobTarget, current func() bool) string {
	if !current() {
		return "选择已更新，已取消跳转"
	}
	label := targetLabel(t)
	link, app := jumpPlan(t)
	if link == "" && !app.Known() {
		return fmt.Sprintf("不知道怎么打开 %s", t.agent)
	}
	if link != "" {
		// Claude 的本地会话查找期间可能又转动了旋钮，或跳转已经超时。
		if !current() {
			return "选择已更新，已取消跳转"
		}
		if err := k.openLink(link); err != nil {
			logf("旋钮跳转失败 %s：%v", t.agent, err)
			return "跳转失败：" + err.Error()
		}
	}
	if !app.Known() || !current() {
		return "已发起链接，尚未确认前台：" + label
	}
	shown, err := k.activate(app)
	if err != nil {
		logf("旋钮激活 %s 失败：%v", t.agent, err)
		return fmt.Sprintf("%s 没能切到前台：%v", label, err)
	}
	if !shown && link == "" && current() {
		if lerr := k.launch(app); lerr != nil {
			logf("旋钮启动 %s 失败：%v", t.agent, lerr)
			return "跳转失败：" + lerr.Error()
		}
		return "已打开启动链接，尚未确认前台：" + label
	}
	if !shown {
		return "已发起链接，尚未确认前台：" + label
	}
	if link != "" {
		return "已跳到 " + t.agent + " 窗口，已发起会话链接"
	}
	return "已跳到 " + label + " 窗口"
}

// jumpPlan 返回打开这一项要用的深链接和应用（都可能为空）。
//
// 有会话就跳到那个会话；只有 Agent 时 Claude 打开最近的会话、Codex 只切到应用。
func jumpPlan(t knobTarget) (link string, app sys.App) {
	app = agentApps[t.agent]
	if t.session != nil {
		link = jumpURL(*t.session)
	} else if t.agent == "claude-code" || t.agent == "claude" {
		link = "claude://code/continue?session=last"
	}
	return link, app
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
		return "claude://code/continue?session=" + url.QueryEscape(claudeDesktopID(raw))
	case "codex":
		if raw == "" {
			return "codex://"
		}
		return "codex://threads/" + url.PathEscape(raw)
	}
	return ""
}
