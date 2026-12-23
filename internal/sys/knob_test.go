package sys

import "testing"

func TestPickAppWindow(t *testing.T) {
	claude := []string{"claude.exe"}
	ws := []appWindow{
		{handle: 1, exe: `C:\Windows\explorer.exe`, visible: true, titled: true},
		{handle: 2, exe: `C:\Users\u\AppData\Local\AnthropicClaude\app-1.0\Claude.exe`, visible: true, tool: true, titled: true},
		{handle: 3, exe: `C:\Users\u\AppData\Local\AnthropicClaude\app-1.0\Claude.exe`, visible: true, owned: true, titled: true},
		{handle: 4, exe: `C:\Users\u\AppData\Local\AnthropicClaude\app-1.0\Claude.exe`, visible: false, titled: true},
		{handle: 5, exe: `C:\Users\u\AppData\Local\AnthropicClaude\app-1.0\Claude.exe`, visible: true},
		{handle: 6, exe: `C:\Users\u\AppData\Local\AnthropicClaude\app-1.0\Claude.exe`, visible: true, titled: true},
	}
	if got := pickAppWindow(ws, claude); got != 6 {
		t.Errorf("应挑可见、无所有者、非工具、有标题的主窗口 6，实际 %d", got)
	}
	if got := pickAppWindow(ws[:5], claude); got != 5 {
		t.Errorf("没有带标题的窗口时退而取可见的无标题窗口 5，实际 %d", got)
	}
	if got := pickAppWindow(ws[:4], claude); got != 0 {
		t.Errorf("只有藏起来、工具或附属窗口时应找不到，实际 %d", got)
	}
	if got := pickAppWindow(ws, []string{"codex.exe", "chatgpt.exe"}); got != 0 {
		t.Errorf("进程名不匹配时应找不到，实际 %d", got)
	}
	if got := pickAppWindow([]appWindow{{handle: 9, exe: "D:/Apps/ChatGPT.EXE", visible: true, titled: true}}, []string{"codex.exe", "chatgpt.exe"}); got != 9 {
		t.Errorf("进程名不区分大小写、/ 也算分隔符，实际 %d", got)
	}
}

func TestAppKnown(t *testing.T) {
	if (App{}).Known() {
		t.Error("空 App 不应算已知")
	}
	if !(App{Exes: []string{"claude.exe"}}).Known() || !(App{BundleID: "x"}).Known() {
		t.Error("有任一平台标识就算已知")
	}
}
