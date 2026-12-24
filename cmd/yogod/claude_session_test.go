package main

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/wednesque/yogod/internal/agent"
	"github.com/wednesque/yogod/internal/sys"
)

const (
	testCLI        = "01234567-89ab-4cde-8234-56789abcdef0"
	testLocal      = "local_55555555-6666-4777-8888-999999999999"
	testOther      = "local_aaaaaaab-bbbb-4ccc-8ddd-eeeeeeeeeeee"
	testClaudeLink = "claude://code/continue?session="
)

// 所有路径都指向临时目录，测试不依赖本机安装的 Claude 或任何真实会话。
func claudeTestDirs(t *testing.T) (string, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("APPDATA", filepath.Join(home, "Roaming"))
	t.Setenv("LOCALAPPDATA", filepath.Join(home, "Local"))
	t.Setenv("XDG_CONFIG_HOME", filepath.Join(home, "Config"))
	conf, err := os.UserConfigDir()
	if err != nil {
		t.Fatal(err)
	}
	local := conf
	if runtime.GOOS == "windows" {
		local = os.Getenv("LOCALAPPDATA")
	}
	return filepath.Join(local, "Claude-3p", "claude-code-sessions", "account", "org"),
		filepath.Join(conf, "Claude", "claude-code-sessions", "account", "org")
}

func putClaudeRecord(t *testing.T, dir, id, data string) string {
	t.Helper()
	if err := os.MkdirAll(dir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, id+".json")
	if err := os.WriteFile(path, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	return path
}

func claudeRecord(id string) string {
	return fmt.Sprintf(`{"sessionId":%q,"ignored":{"sessionId":"unrelated"},"cliSessionId":%q}`, id, testCLI)
}

func TestClaudeSessionLink(t *testing.T) {
	local, _ := claudeTestDirs(t)
	putClaudeRecord(t, local, testLocal, claudeRecord(testLocal))
	for _, c := range []struct{ agent, session, want string }{
		{"claude-code", "claude-code:" + testCLI, testClaudeLink + testLocal},
		{"claude", strings.ToUpper(testCLI), testClaudeLink + testLocal},
		{"claude-code", testLocal, testClaudeLink + testLocal},
		{"claude-code", "claude-code:" + testOther, testClaudeLink + testOther},
		{"codex", "codex:" + testCLI, "codex://threads/" + testCLI},
		{"codex", testLocal, "codex://threads/" + testLocal},
		{"claude-code", "claude-code:", "claude://code/needs-input"},
		{"claude-code", "claude-code:unrelated?&", "claude://code/continue?session=unrelated%3F%26"},
	} {
		s := agent.Session{Agent: c.agent, SessionID: c.session}
		if got := jumpURL(s); got != c.want {
			t.Errorf("jumpURL(%s, %s)=%q want %q", c.agent, c.session, got, c.want)
		}
	}
}

func TestClaudeSessionRefreshAndConflict(t *testing.T) {
	local, standard := claudeTestDirs(t)
	target := agent.Session{Agent: "claude-code", SessionID: "claude-code:" + testCLI}
	check := func(want string) {
		t.Helper()
		if got := jumpURL(target); got != testClaudeLink+want {
			t.Errorf("got %q want %q", got, testClaudeLink+want)
		}
	}
	check(testCLI)
	putClaudeRecord(t, standard, testLocal, claudeRecord(testLocal))
	check(testLocal)
	putClaudeRecord(t, local, testLocal, claudeRecord(testLocal))
	check(testLocal)
	putClaudeRecord(t, local, testOther, claudeRecord(testOther))
	check(testCLI) // 多个不同桌面会话不能按目录顺序任选。
	putClaudeRecord(t, local, testOther, `{"sessionId":`)
	check(testLocal)
}

func TestClaudeSessionRejectsInvalidMetadata(t *testing.T) {
	local, _ := claudeTestDirs(t)
	putClaudeRecord(t, local, testLocal, claudeRecord(testOther))
	putClaudeRecord(t, local, testOther, fmt.Sprintf(`{"sessionId":%q,"data":{"cliSessionId":%q}}`, testOther, testCLI))
	putClaudeRecord(t, local, "local_bad", claudeRecord("local_bad"))
	putClaudeRecord(t, local, "x", claudeRecord(testLocal))
	putClaudeRecord(t, filepath.Join(local, "nested"), testLocal, claudeRecord(testLocal))
	putClaudeRecord(t, filepath.Join(filepath.Dir(local), "other"), testLocal, strings.Repeat(" ", (1<<20)+1)+claudeRecord(testLocal))
	sid := agent.Session{Agent: "claude-code", SessionID: testCLI}
	if got := jumpURL(sid); got != testClaudeLink+testCLI {
		t.Fatalf("unsafe match: %q", got)
	}
}

func TestKnobClaudeResolvedOnce(t *testing.T) {
	local, _ := claudeTestDirs(t)
	putClaudeRecord(t, local, testLocal, claudeRecord(testLocal))
	s := agent.Session{Agent: "claude-code", SessionID: "claude-code:" + testCLI}
	target := knobTarget{agent: s.Agent, session: &s}
	var calls []string
	k := knob{
		openLink: func(link string) error { calls = append(calls, link); return nil },
		activate: func(app sys.App) (bool, error) { calls = append(calls, app.Launch); return false, nil },
		launch:   func(sys.App) error { t.Fatal("duplicate launch"); return nil },
	}
	k.jump(target)
	if len(calls) != 2 || calls[0] != testClaudeLink+testLocal || calls[1] != "claude://" || s.SessionID != "claude-code:"+testCLI {
		t.Fatalf("calls=%v session=%s", calls, s.SessionID)
	}
	calls = nil
	checks := 0
	k.jumpWhile(target, func() bool { checks++; return checks == 1 })
	if len(calls) != 0 {
		t.Fatalf("stale jump: %v", calls)
	}
}
