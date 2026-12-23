package sys

import "strings"

// KnobKey 是旋钮的一个动作。
type KnobKey int

const (
	KnobPrev  KnobKey = iota + 1 // 左转（逆时针）
	KnobNext                     // 右转（顺时针）
	KnobPress                    // 按下
)

// App 是一个桌面应用在各平台上的标识，给 ActivateApp / LaunchApp 用。
type App struct {
	BundleID string   // macOS：bundle id
	Exes     []string // Windows：进程映像文件名（不区分大小写），比如 "claude.exe"
	Launch   string   // Windows：应用没在运行、又没有深链接时用来启动它的地址（应用注册的协议）
}

// Known 报告这个应用在至少一个平台上有标识。
func (a App) Known() bool { return a.BundleID != "" || len(a.Exes) > 0 || a.Launch != "" }

// appWindow 是枚举到的一个顶层窗口（Windows）。挑选逻辑放在这里，任何平台上都能测。
type appWindow struct {
	handle     uintptr
	exe        string // 进程映像的完整路径或文件名
	visible    bool
	owned      bool // 有所有者窗口：对话框、浮层之类
	tool       bool // WS_EX_TOOLWINDOW：不进任务栏的辅助窗口
	titled     bool
	codexTitle bool // 只记录应用标题匹配结果，不保存窗口正文
	pid        uint32
}

// pickAppWindow 按 Z 序（EnumWindows 的顺序，最上面的在前）挑应用的主窗口：
// 进程名匹配、可见、没有所有者、不是工具窗口，有标题的优先。找不到返回 0 ——
// 应用没在运行，或者只剩托盘图标（窗口藏起来了）。
func pickAppWindow(ws []appWindow, exes []string) uintptr {
	var fallback uintptr
	for _, w := range ws {
		if !w.visible || w.owned || w.tool || !matchExe(w.exe, exes) {
			continue
		}
		if w.titled {
			return w.handle
		}
		if fallback == 0 {
			fallback = w.handle
		}
	}
	return fallback
}

// matchExe 比较进程映像的文件名（不区分大小写，路径分隔符 \ 和 / 都认）。
func matchExe(path string, exes []string) bool {
	name := path
	if i := strings.LastIndexAny(name, `\/`); i >= 0 {
		name = name[i+1:]
	}
	for _, e := range exes {
		if strings.EqualFold(name, e) {
			return true
		}
	}
	return false
}

// pickActivationWindow 先做应用归属校验，再按 Z 序挑主窗口。
// ChatGPT.exe 既可能是独立聊天应用，也可能是 Codex 的宿主。
func pickActivationWindow(ws []appWindow, app App) appWindow {
	var candidates []appWindow
	for _, w := range ws {
		if app.BundleID == "com.openai.codex" && matchExe(w.exe, []string{"chatgpt.exe"}) {
			path := strings.ToLower(strings.ReplaceAll(w.exe, "\\", "/"))
			if !w.codexTitle || !strings.Contains(path, "/windowsapps/openai.codex_") || !strings.HasSuffix(path, "__2p2nqsd0c76g0/app/chatgpt.exe") {
				continue
			}
		}
		candidates = append(candidates, w)
	}
	h := pickAppWindow(candidates, app.Exes)
	for _, w := range candidates {
		if h != 0 && w.handle == h {
			return w
		}
	}
	return appWindow{}
}
