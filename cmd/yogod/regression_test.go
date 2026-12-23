package main

import (
	"bufio"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wednesque/yogod/internal/agent"
	"github.com/wednesque/yogod/internal/api"
	"github.com/wednesque/yogod/internal/device"
	"github.com/wednesque/yogod/internal/engine"
	"github.com/wednesque/yogod/internal/proto"
	"github.com/wednesque/yogod/internal/store"
	"github.com/wednesque/yogod/internal/sys"
)

func TestRestoreTargetFiles(t *testing.T) {
	dir := t.TempDir()
	if p := loadRestoreTarget(dir); len(p) != 0 {
		t.Fatal("invented target")
	}
	write := func(name string, b []byte) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), b, 0600); err != nil {
			t.Fatal(err)
		}
	}
	backup := make([]byte, proto.ConfigLen)
	backup[2], backup[3] = 7, 55
	write(store.KeyboardBackupFile, backup[:63])
	write(ownBacklightFile, []byte{2, 66})
	if p := loadRestoreTarget(dir); len(p) != 0 {
		t.Fatal("accepted truncated target")
	}
	backup[2] = 254
	write(store.KeyboardBackupFile, backup)
	own := []byte{254, 66, 1, 0, 0, 1, 2, 3}
	write(ownBacklightFile, own)
	if p := loadRestoreTarget(dir); len(p) != 0 {
		t.Fatal("accepted streaming backup")
	}
	backup[2] = 7
	write(store.KeyboardBackupFile, backup)
	if p := loadRestoreTarget(dir); len(p) != 8 || p[2] != 7 || p[3] != 55 {
		t.Fatal("fallback", p)
	}
	own[0] = 2
	write(ownBacklightFile, own)
	if p := loadRestoreTarget(dir); len(p) != 8 || p[2] != 2 || p[3] != 66 || p[9] != 3 {
		t.Fatal("own priority", p)
	}
}

func TestKnobJumpResults(t *testing.T) {
	for _, tool := range []string{"claude-code", "codex"} {
		t.Run(tool, func(t *testing.T) {
			target := knobTarget{agent: tool, session: &agent.Session{Agent: tool, SessionID: tool + ":test"}}
			app := agentApps[tool]
			for _, tc := range []struct {
				name, want string
				shown      bool
				openErr    error
				focusErr   error
			}{
				{"foreground", "已跳到 " + tool + " 窗口，已发起会话链接", true, nil, nil},
				{"not-running", "已发起链接，尚未确认前台", false, nil, nil},
				{"denied", "没能切到前台", true, nil, errors.New("foreground denied")},
				{"missing-protocol", "跳转失败", false, errors.New("not registered"), nil},
			} {
				t.Run(tc.name, func(t *testing.T) {
					opens, activations := 0, 0
					k := knob{
						openLink: func(s string) error {
							opens++
							if !strings.HasPrefix(s, app.Launch) || !strings.HasSuffix(s, "test") {
								t.Fatal("wrong link", s)
							}
							return tc.openErr
						},
						activate: func(a sys.App) (bool, error) {
							activations++
							if a.BundleID != app.BundleID {
								t.Fatal("wrong application", a.BundleID)
							}
							return tc.shown, tc.focusErr
						},
						launch: func(sys.App) error {
							t.Fatal("duplicate launch")
							return nil
						},
					}
					got := k.jump(target)
					if !strings.Contains(got, tc.want) || opens != 1 || (activations == 1) != (tc.openErr == nil) {
						t.Fatalf("got %q, opens=%d activations=%d", got, opens, activations)
					}
				})
			}
		})
	}
}

func TestRestoreNoteDoesNotProbe(t *testing.T) {
	var probes int
	tick := func(st device.Status) {
		if linkNeedsCheck(st) {
			probes++
		}
	}
	st := device.Status{Connected: true, Awake: true, Error: "背光还原没完成", RestoreNote: "背光还原没完成"}
	for i := 0; i < 30; i++ {
		tick(st)
	}
	if probes != 0 {
		t.Fatal("restore warning caused probes", probes)
	}
	st.LinkError = "read failed"
	tick(st)
	st.Awake = false
	tick(st)
	st.Connected = false
	tick(st)
	st.Shared = true
	for i := 0; i < 5; i++ {
		tick(st)
	}
	if probes != 3 {
		t.Fatal("link detection or pause failed", probes)
	}
}

func TestKnobUnresponsiveTarget(t *testing.T) {
	st, err := store.Open(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	ag := agent.NewStore()
	ag.Apply(agent.Event{Name: agent.EvUserMessage, SessionID: "claude-code:test", TurnID: "1", Agent: "claude-code", EventID: "test"})
	a := &app{st: st, dev: &device.Controller{}, ag: ag}
	a.eng = engine.New(a.dev, engine.Options{})
	a.comp = &engine.CompanionScene{Store: ag}
	a.knob = newKnob(a)
	a.knob.jumpTimeout = 250 * time.Millisecond
	entered, release := make(chan struct{}), make(chan struct{})
	var calls atomic.Int32
	a.knob.openLink = func(string) error {
		if calls.Add(1) == 1 {
			close(entered)
		}
		<-release
		return nil
	}
	var activated atomic.Bool
	a.knob.activate = func(sys.App) (bool, error) { activated.Store(true); return true, nil }
	a.api = api.New(api.Deps{Control: &a.controlMu, Engine: a.eng, Device: a.dev, Settings: st, Agent: ag, Pomodoro: engine.NewPomodoro(engine.DefaultPresets[0]),
		Knob: func(action string) (string, error) {
			return a.knobAction(map[string]sys.KnobKey{"prev": sys.KnobPrev, "next": sys.KnobNext, "press": sys.KnobPress}[action]), nil
		},
		KnobSel: a.knob.selectedSession, KnobNote: a.knob.lastNote})
	srv := httptest.NewServer(a.api.Handler())
	defer srv.Close()
	client := &http.Client{Timeout: 2 * time.Second}
	stream, err := client.Get(srv.URL + "/api/events")
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Body.Close()
	reader := bufio.NewReader(stream.Body)
	readState := func() {
		for {
			line, e := reader.ReadString('\n')
			if e != nil {
				t.Fatal(e)
			}
			if strings.HasPrefix(line, "data: ") {
				return
			}
		}
	}
	readState()
	post := func(path, body string) int {
		r, e := client.Post(srv.URL+path, "application/json", strings.NewReader(body))
		if e != nil {
			return 0
		}
		defer r.Body.Close()
		return r.StatusCode
	}
	done := make(chan int, 1)
	go func() { done <- post("/api/knob", `{"action":"press"}`) }()
	select {
	case <-entered:
	case <-time.After(time.Second):
		t.Fatal("no jump")
	}
	for i := 0; i < 20; i++ {
		a.doKnob(sys.KnobPress, true)
	}
	for _, action := range []string{"prev", "next"} {
		if code := post("/api/knob", `{"action":"`+action+`"}`); code != 200 {
			t.Fatalf("knob %s = %d", action, code)
		}
	}
	if code := post("/api/events", `{"event":"user_message_submitted","sessionId":"codex:fake","agent":"codex","eventId":"e2","turnId":"t2"}`); code != 200 {
		t.Errorf("hook HTTP %d", code)
	}
	readState()
	note, _ := a.knob.lastNote()
	if code := <-done; code != 200 {
		t.Errorf("stuck press HTTP %d", code)
	}
	close(release)
	deadline := time.Now().Add(time.Second)
	for a.knob.jumping.Load() && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	got, _ := a.knob.lastNote()
	if note == "" || got != note || calls.Load() != 1 || activated.Load() || a.knob.jumping.Load() {
		t.Fatalf("late result %q -> %q, calls=%d", note, got, calls.Load())
	}
}

func TestKnobFeedback(t *testing.T) {
	target := knobTarget{agent: "claude-code"}
	k := knob{openLink: func(string) error { return nil }, activate: func(sys.App) (bool, error) { return false, nil }}
	if got := k.jump(target); !strings.Contains(got, "未确认") {
		t.Fatal(got)
	}
	k.openLink = func(string) error { return errors.New("protocol missing") }
	if got := k.jump(target); !strings.Contains(got, "失败") {
		t.Fatal(got)
	}
	k.sel.Store("s:old")
	k.selAt.Store(time.Now().Add(-knobFocus - time.Second).UnixNano())
	if k.selectedSession() != "" {
		t.Fatal("stale highlight")
	}
}
