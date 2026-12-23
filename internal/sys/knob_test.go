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

func TestCodexWindowOwnership(t *testing.T) {
	app := App{BundleID: "com.openai.codex", Exes: []string{"codex.exe", "chatgpt.exe"}}
	chat := appWindow{handle: 1, visible: true, titled: true, exe: "C:/WindowsApps/OpenAI.ChatGPT_1.0__2p2nqsd0c76g0/app/ChatGPT.exe", codexTitle: true}
	shared := appWindow{handle: 2, visible: true, titled: true, exe: "C:/WindowsApps/OpenAI.Codex_1.0__2p2nqsd0c76g0/app/ChatGPT.exe"}
	codex := appWindow{handle: 3, visible: true, titled: true, exe: "C:/Apps/Codex.exe"}
	for _, list := range [][]appWindow{{chat, shared, codex}, {codex, shared, chat}} {
		if got := pickActivationWindow(list, app).handle; got != 3 {
			t.Fatalf("wrong window: %d", got)
		}
	}
	if pickActivationWindow([]appWindow{shared, chat}, app).handle != 0 {
		t.Fatal("ambiguous chat selected")
	}
	shared.codexTitle = true
	if pickActivationWindow([]appWindow{chat, shared}, app).handle != 2 {
		t.Fatal("confirmed hosted window lost")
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
