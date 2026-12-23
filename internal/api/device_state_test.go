package api_test

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wednesque/yogod/internal/api"
	"github.com/wednesque/yogod/internal/device"
	"github.com/wednesque/yogod/internal/engine"
	"github.com/wednesque/yogod/internal/frame"
	"github.com/wednesque/yogod/internal/proto"
	"github.com/wednesque/yogod/internal/store"
)

type stateKeyboard struct {
	*device.Controller
	mu      sync.Mutex
	status  device.Status
	sampled chan struct{}
	keys    int
	patch   proto.Patch
}

func TestPreviewCorrectsTransientBroadcast(t *testing.T) {
	h, d := stateHarness(t)
	var selected string
	h.srv = api.New(api.Deps{Device: d, Engine: h.eng, Settings: h.set, Pomodoro: h.pom, Agent: h.ag,
		KnobSel: func() string {
			d.mu.Lock()
			defer d.mu.Unlock()
			return selected
		},
	})
	r := dialSSE(t, h.srv, "/api/events")
	defer r.close()
	read := func() api.State {
		t.Helper()
		event, data := r.next()
		var st api.State
		if event != "state" || json.Unmarshal([]byte(data), &st) != nil {
			t.Fatalf("unexpected event %s", event)
		}
		return st
	}
	read()
	// 手动广播的临时状态在下一次预览采样前就已消失。
	d.status.RestoreNote = "temporary"
	selected = "one"
	h.srv.Broadcast()
	if st := read(); st.Device.RestoreNote == "" || st.KnobSel == "" {
		t.Fatal("missing transient broadcast")
	}
	d.status.RestoreNote = ""
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go h.srv.RunPreview(ctx, 5*time.Millisecond)
	if st := read(); st.Device.RestoreNote != "" || st.KnobSel == "" {
		t.Fatal("uncorrected transient state")
	}
	// 没有其它操作时，过期的旋钮选中项也要经过 SSE 取消高亮。
	d.mu.Lock()
	selected = ""
	d.mu.Unlock()
	if st := read(); st.KnobSel != "" {
		t.Fatal("stale selection after expiry")
	}
}

func (d *stateKeyboard) Status() device.Status {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sampled != nil {
		close(d.sampled)
		d.sampled = nil
	}
	return d.status
}
func (d *stateKeyboard) SendKeys(context.Context, frame.Keys) error { d.keys++; return nil }
func (d *stateKeyboard) PatchConfig(_ context.Context, p proto.Patch) (proto.Config, error) {
	d.patch = p
	return proto.Config{}.Patch(p), nil
}

func stateHarness(t *testing.T) (*harness, *stateKeyboard) {
	h := newHarness(t)
	d := &stateKeyboard{Controller: &device.Controller{}, status: device.Status{Connected: true, Awake: true}}
	h.srv = api.New(api.Deps{Device: d, Engine: h.eng, Settings: h.set, Pomodoro: h.pom, Agent: h.ag})
	return h, d
}

func TestRestoreStateAndEvents(t *testing.T) {
	h, d := stateHarness(t)
	const note = "背光还原没完成，回读失败"
	d.status.Error, d.status.RestoreNote = note, note
	dev := h.state()["device"].(map[string]any)
	if dev["error"] != note || dev["restoreNote"] != note || dev["linkError"] != "" || dev["shared"] != false {
		t.Fatal(dev)
	}
	r := dialSSE(t, h.srv, "/api/events")
	defer r.close()
	ev, data := r.next()
	if ev != "state" || !strings.Contains(data, note) {
		t.Fatal("missing initial note")
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	sampled := make(chan struct{})
	d.mu.Lock()
	d.sampled = sampled
	d.mu.Unlock()
	go h.srv.RunPreview(ctx, 5*time.Millisecond)
	select {
	case <-sampled:
	case <-time.After(time.Second):
		t.Fatal("preview not running")
	}
	for _, shared := range []bool{true, false} {
		d.mu.Lock()
		d.status.Shared = shared
		d.status.Error = ""
		d.status.RestoreNote = ""
		d.mu.Unlock()
		ev, data = r.next()
		var st api.State
		if ev != "state" || json.Unmarshal([]byte(data), &st) != nil || st.Device.Shared != shared || st.Device.RestoreNote != "" {
			t.Fatalf("bad SSE %s", data)
		}
	}
}

func TestDotOnlyCompatibilityEndpoints(t *testing.T) {
	h, d := stateHarness(t)
	id := device.EffectKeyboardOwn
	h.set.Update(func(s *store.Settings) { s.KBEffect = &id })
	o := engine.DefaultOutput()
	o.KeysOwn = true
	h.eng.SetOutput(o)
	resp := h.do(http.MethodPost, "/kb/keys", map[string]any{"rgb565": make([]int, frame.KeysLen)})
	if resp.Code != http.StatusConflict || d.keys != 0 {
		t.Fatalf("HTTP %d, frames=%d", resp.Code, d.keys)
	}
	resp = h.do(http.MethodPost, "/kb/config", map[string]any{"bytes": map[string]int{"2": 3}})
	if resp.Code != 200 || d.patch[2] != 3 || !strings.Contains(resp.Body.String(), `"ok":true`) {
		t.Fatalf("raw patch changed: %d %s", resp.Code, resp.Body.String())
	}
}
