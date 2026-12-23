package device

import (
	"context"
	"errors"
	"maps"
	"testing"
	"time"

	"github.com/wednesque/yogod/internal/frame"
	"github.com/wednesque/yogod/internal/proto"
)

var dotOnlyMode = Mode{Matrix: true, KeysOwn: true, Effect: -1}

func expirePause(c *Controller) {
	c.mu.Lock()
	c.sharedUntil = time.Time{}
	c.mu.Unlock()
}

func TestFirmwareResumeVerifiesEffect(t *testing.T) {
	for _, scenario := range []string{"drift", "ignored", "interrupted"} {
		t.Run(scenario, func(t *testing.T) {
			ctx := context.Background()
			c, f := fakeController(t)
			m := Mode{Matrix: true, Keys: true, Effect: 3, Brightness: 70}
			if err := c.ApplyMode(ctx, m); err != nil {
				t.Fatal(err)
			}
			m.Keys = false
			if err := c.ApplyMode(ctx, m); err != nil {
				t.Fatal(err)
			}
			f.commits, f.packets = nil, nil
			f.ignoreWrites = scenario == "ignored"
			foreign := replyBytes(t, proto.CmdWriteConfig, 0, 24, 240, nil)
			f.afterPacket = func(p proto.Packet) {
				if p.Cmd != proto.CmdEndSyncLED {
					return
				}
				// 有线真机黑帧后退出逐键会话，原厂模式 3 实际回到 4。
				f.cfg[proto.OffBLMode], f.cfg[55] = 4, 73
				if scenario == "interrupted" {
					c.handleReply(foreign)
					f.cfg[proto.OffBLMode] = 2
				}
			}
			before := c.Generation()
			m.Keys = true
			err := c.ApplyMode(ctx, m)
			if countCmd(f, proto.CmdEndSyncLED) != 1 || f.cfg[55] != 73 {
				t.Fatal("unexpected repeated release or stale snapshot")
			}
			switch scenario {
			case "drift":
				if err != nil || f.cfg.BLMode() != 3 || len(f.commits) != 1 || c.Generation() == before {
					t.Fatalf("effect after release=%d commits=%d err=%v", f.cfg.BLMode(), len(f.commits), err)
				}
			case "ignored":
				if err == nil || c.appliedMode != nil {
					t.Fatal("reported success after ignored write")
				}
			case "interrupted":
				if !errors.Is(err, ErrShared) || c.appliedMode != nil || countCmd(f, proto.CmdWriteConfig) != 0 || f.cfg.BLMode() != 2 {
					t.Fatal("did not stop at external write")
				}
			}
		})
	}
}

func TestRestoreInterruptedAtPacketBoundaries(t *testing.T) {
	for _, cut := range []string{"read", "end", "first", "second", "confirm"} {
		t.Run(cut, func(t *testing.T) {
			c, f := fakeController(t)
			ctx := context.Background()
			f.cfg = f.cfg.Patch(dotOnlyMode.Patch())
			f.cfg[2], f.cfg[3] = 254, 90
			c.SetBacklightRestore(proto.Patch{2: 7, 3: 55})
			interrupted := false
			var after []proto.Packet
			foreign := replyBytes(t, proto.CmdWriteConfig, 0, 24, 240, nil)
			f.afterPacket = func(p proto.Packet) {
				if interrupted {
					after = append(after, p)
					return
				}
				when := ""
				switch p.Cmd {
				case proto.CmdReadConfig:
					if p.Offset == 48 {
						when = "read"
					}
				case proto.CmdEndSyncLED:
					when = "end"
				case proto.CmdWriteConfig:
					when = map[uint16]string{0: "first", 24: "second", 48: "confirm"}[p.Offset]
				}
				if when != cut {
					return
				}
				interrupted = true
				c.handleReply(foreign)
				f.cfg[2], f.cfg[3], f.cfg[46], f.cfg[63] = 2, 66, 39, 14
			}
			err := c.ApplyMode(ctx, dotOnlyMode)
			if !interrupted || !c.Shared() || len(after) > 0 || err != nil && !errors.Is(err, ErrShared) {
				t.Fatalf("boundary=%s err=%v extra=%v", cut, err, after)
			}
			before := len(f.commits)
			f.afterPacket = nil
			expirePause(c)
			if err := c.ResetOutput(ctx); err != nil {
				t.Fatal(err)
			}
			if err := c.ApplyMode(ctx, dotOnlyMode); err != nil {
				t.Fatal(err)
			}
			if err := c.Reconcile(ctx); err != nil {
				t.Fatal(err)
			}
			if len(f.commits) != before || f.cfg[2] != 2 || f.cfg[3] != 66 || f.cfg[46] != 39 || f.cfg[63] != 14 {
				t.Fatalf("stale snapshot: %v", f.cfg)
			}
			t.Logf("cut=%s commits before/after=%d/%d final=%v", cut, before, len(f.commits), f.cfg[2:10])
		})
	}
}

func TestRestoreRestartAndSaveFailure(t *testing.T) {
	ctx := context.Background()
	c, f := fakeController(t)
	f.cfg = f.cfg.Patch(dotOnlyMode.Patch())
	f.cfg[2], f.cfg[3] = 254, 90
	fail := true
	marked := false
	c.SetBacklightRestore(proto.Patch{2: 7, 3: 55})
	c.SetBacklightPersistence(false, func(active bool) error {
		if fail {
			return errors.New("disk full")
		}
		marked = active
		return nil
	}, nil)
	if err := c.ApplyMode(ctx, dotOnlyMode); err != nil || !c.blRestorePending || countCmd(f, proto.CmdEndSyncLED) != 0 {
		t.Fatal("unsafe start without marker")
	}
	fail = false
	f.noEndLEDReply = true
	if err := c.Reconcile(ctx); err != nil || !marked || f.cfg[2] != 4 {
		t.Fatal("missing interruption marker")
	}
	next, nf := fakeController(t)
	nf.cfg = f.cfg
	next.SetBacklightRestore(proto.Patch{2: 7, 3: 55})
	next.SetBacklightPersistence(marked, func(b bool) error { marked = b; return nil }, func(proto.Patch) error { return errors.New("disk full") })
	saved := watchOwnBacklight(next)
	if err := next.ApplyMode(ctx, dotOnlyMode); err != nil || len(*saved) != 0 || len(nf.commits) > 0 || next.Status().RestoreNote == "" {
		t.Fatal("restart adopted firmware temporary")
	}
	next.handleReply(replyBytes(t, proto.CmdWriteConfig, 0, 24, 200, nil))
	expirePause(next)
	nf.cfg[2], nf.cfg[3] = 2, 66
	if err := next.Reconcile(ctx); err != nil || !marked || len(*saved) > 0 || next.Status().RestoreNote == "" {
		t.Fatal("save failure not reported")
	}
	next.saveOwn = func(proto.Patch) error { return nil }
	if err := next.Reconcile(ctx); err != nil || marked || len(*saved) != 1 || (*saved)[0][2] != 2 || next.Status().RestoreNote != "" {
		t.Fatal("retry failed")
	}
}

func TestRestoreEndsOnExitOrDetach(t *testing.T) {
	ctx := context.Background()
	for _, action := range []string{"exit", "disconnect"} {
		t.Run(action, func(t *testing.T) {
			c, f, _ := interruptedRestore(t)
			if action == "exit" {
				if err := c.ApplyMode(ctx, Mode{Matrix: true, Keys: true, Effect: 3, Brightness: 45}); err != nil {
					t.Fatal(err)
				}
				if c.blRestorePending || c.Status().RestoreNote != "" || f.cfg[2] != 3 {
					t.Fatal("obsolete pending on exit")
				}
			} else {
				if err := c.detach(); err != nil {
					t.Fatal(err)
				}
				if c.blRestorePending || c.Awake() || c.Connected() {
					t.Fatal("old transaction retained")
				}
			}
		})
	}
}

func TestBackupBeforeFirstTakeover(t *testing.T) {
	ctx := context.Background()
	c, f := fakeController(t)
	f.cfg[2] = 2
	f.cfg[proto.OffDotMode] = proto.DotModeCustom
	// YOGO 75 PRO 有线真机会在结束点阵同步时把点阵模式从 6 变成 0。
	// 首次备份必须在这条命令之前，随后写入仍须使用命令后的新快照。
	f.afterPacket = func(p proto.Packet) {
		if p.Cmd == proto.CmdEndSyncDot {
			f.cfg[proto.OffDotMode] = 0
			f.cfg[55] = 73
		}
	}
	orig := f.cfg
	calls := 0
	c.OnInitialConfig(func(cfg proto.Config) error {
		calls++
		if cfg != orig {
			return errors.New("wrong original")
		}
		if calls == 1 {
			return errors.New("disk full")
		}
		return nil
	})
	m := Mode{Matrix: true, Keys: true, Effect: -1}
	if c.ApplyMode(ctx, m) == nil || len(f.commits) != 0 || f.cfg != orig || countCmd(f, proto.CmdEndSyncDot) != 0 {
		t.Fatalf("takeover before backup: dot=%d, endDot=%d", f.cfg.DotMode(), countCmd(f, proto.CmdEndSyncDot))
	}
	if err := c.ApplyMode(ctx, m); err != nil {
		t.Fatal(err)
	}
	if f.cfg[55] != 73 || f.cfg.DotMode() != proto.DotModeCustom {
		t.Fatal("did not refresh snapshot after end dot")
	}
	if err := c.ApplyMode(ctx, dotOnlyMode); err != nil || calls != 2 || f.cfg[2] != 2 {
		t.Fatal("original not preserved")
	}
}

func TestReadConfigChunksAndWrap(t *testing.T) {
	ctx := context.Background()
	c, l := echoController(t)
	for i := 0; i < 249; i++ {
		c.seq.Next()
	}
	var got []byte
	l.inject = func(p proto.Packet) []byte {
		if p.Cmd == proto.CmdReadConfig {
			got = append(got, p.Seq)
		}
		return nil
	}
	if _, err := c.ReadConfig(ctx); err != nil || len(got) != 3 || got[0] != 250 || got[1] != 1 || got[2] != 2 {
		t.Fatalf("seq=%v err=%v", got, err)
	}
	l.mu.Lock()
	clear(l.cfg[24:48])
	l.mu.Unlock()
	if _, err := c.ReadConfig(ctx); err == nil {
		t.Fatal("accepted empty second chunk")
	}
	ch := make(chan []byte, 1)
	c.mu.Lock()
	c.pending[33] = pendingReq{cmd: proto.CmdReadConfig, off: 0, length: 24, ch: ch}
	c.mu.Unlock()
	c.handleReply(replyBytes(t, proto.CmdReadConfig, 0, 24, 33, nil)[:32])
	// HID 会把只含 1 字节数据的报告也补齐到 33 字节，不能据此拼出其余配置。
	c.handleReply(replyBytes(t, proto.CmdReadConfig, 0, 1, 33, []byte{7}))
	if len(ch) != 0 {
		t.Fatal("short declared payload delivered as full config chunk")
	}
	c.handleReply(replyBytes(t, proto.CmdReadConfig, 0, 24, 34, nil))
	if len(ch) != 0 || !c.Shared() {
		t.Fatal("short or wrong sequence delivered")
	}
}

func interruptedRestore(t *testing.T) (*Controller, *fakeLink, proto.Patch) {
	t.Helper()
	c, f := fakeController(t)
	f.cfg = f.cfg.Patch(dotOnlyMode.Patch())
	f.cfg[2], f.cfg[3] = 7, 55
	a := BacklightOf(f.cfg)
	c.SetBacklightRestore(a)
	f.cfg[2], f.cfg[3] = 254, 90
	f.noEndLEDReply = true
	if err := c.ApplyMode(context.Background(), dotOnlyMode); err != nil || !c.blRestorePending || f.cfg[2] != 4 {
		t.Fatalf("lost reply: %v, cfg=%v", err, f.cfg[2:10])
	}
	f.noEndLEDReply = false
	return c, f, a
}

func TestRestoreAfterExternalTraffic(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cmd     proto.Cmd
		changed bool
	}{
		{"replay", 0, false}, {"read", proto.CmdReadConfig, false}, {"hub", proto.CmdWriteConfig, true}, {"unrelated-write", proto.CmdWriteConfig, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			c, f, a := interruptedRestore(t)
			saved := watchOwnBacklight(c)
			if tc.cmd != 0 {
				c.handleReply(replyBytes(t, tc.cmd, 0, 24, 211, nil))
				if !c.Shared() {
					t.Fatal("no HUB pause")
				}
			}
			if tc.changed {
				f.cfg[2], f.cfg[3] = 2, 66
			}
			f.cfg[50] = 73
			want := f.cfg
			if tc.cmd != proto.CmdWriteConfig {
				want = want.Patch(a)
			}
			expirePause(c)
			if err := c.ResetOutput(ctx); err != nil {
				t.Fatal(err)
			}
			if err := c.ApplyMode(ctx, dotOnlyMode); err != nil {
				t.Fatal(err)
			}
			for i := 0; i < 2; i++ {
				if err := c.Reconcile(ctx); err != nil {
					t.Fatal(err)
				}
			}
			t.Logf("commits=%v final BL=%v saved=%v", f.commits, f.cfg[2:10], *saved)
			if f.cfg != want || countCmd(f, proto.CmdEndSyncLED) != 1 {
				t.Fatalf("wanted BL=%v, got %v", want[2:10], f.cfg[2:10])
			}
			for _, cfg := range f.commits {
				if cfg != want {
					t.Fatal("stale commit")
				}
			}
			if !tc.changed {
				if len(*saved) != 0 {
					t.Fatal("temporary effect persisted")
				}
				if tc.cmd == proto.CmdWriteConfig && c.Status().Error == "" {
					t.Fatal("ambiguous write needs a warning")
				}
				return
			}
			if len(*saved) != 1 || !maps.Equal((*saved)[0], BacklightOf(want)) {
				t.Fatal("new user effect lost")
			}
			next, nf := fakeController(t)
			next.SetBacklightRestore((*saved)[0])
			nf.cfg = want
			if err := next.ApplyMode(ctx, dotOnlyMode); err != nil || nf.cfg != want || len(nf.commits) != 0 {
				t.Fatal("restart changed B")
			}
			if err := next.ApplyMode(ctx, Mode{Matrix: true, Keys: true, Effect: -1}); err != nil {
				t.Fatal(err)
			}
			if err := next.ApplyMode(ctx, dotOnlyMode); err != nil || nf.cfg != want {
				t.Fatal("new restore did not use B")
			}
		})
	}
}

func TestPingRequiresFirstChunk(t *testing.T) {
	c, l := echoController(t)
	var length byte
	l.inject = func(p proto.Packet) []byte {
		if p.Cmd == proto.CmdReadConfig {
			length = p.Length
		}
		return nil
	}
	if !c.ping(context.Background()) || length != 24 {
		t.Errorf("ping length=%d", length)
	}
	l.mu.Lock()
	l.cfg = proto.Config{}
	l.mu.Unlock()
	if c.ping(context.Background()) {
		t.Fatal("sleeping dongle reported awake")
	}
}

// 65 字节有线口仍使用含报告 ID 的 33 字节协议。真机若在 16 回包
// 前就发第一个 20，常常只收到 16。用同步信号钉住这两个请求的先后关系。
func TestWiredHandshakeBeforeFirstRead(t *testing.T) {
	c, l := echoController(t)
	c.info.TxLen, c.info.RxLen = 65, 65
	var waiting bool
	writes := 0
	l.inject = func(p proto.Packet) []byte {
		if p.Cmd == proto.CmdHandshake || p.Cmd == proto.CmdWriteConfig {
			c.mu.Lock()
			req, ok := c.pending[p.Seq]
			if p.Cmd == proto.CmdHandshake {
				waiting = ok && req.cmd == p.Cmd
			} else if ok && req.cmd == p.Cmd {
				writes++
			}
			c.mu.Unlock()
		}
		return nil
	}
	if !c.ping(context.Background()) || !waiting {
		t.Fatal("wired first read sent without waiting for handshake")
	}
	if _, err := c.PatchConfig(context.Background(), proto.Patch{31: 27}); err != nil || writes != 3 || c.Shared() {
		t.Fatalf("wired segments=%d err=%v", writes, err)
	}
}

func TestCommitMustBeVerified(t *testing.T) {
	ctx := context.Background()
	c, f := fakeController(t)
	f.ignoreWrites = true
	patch := proto.Patch{proto.OffDotBright: 42}
	if _, err := c.PatchConfig(ctx, patch); err == nil {
		t.Fatal("ignored patch reported success")
	}
	if cfg, ok := c.Config(); ok && cfg != f.cfg {
		t.Fatal("unverified config cached")
	}
	f.ignoreWrites = false
	f.delayReads = 2
	f.packets = nil
	if cfg, err := c.PatchConfig(ctx, patch); err != nil || cfg != f.cfg || cfg.DotBright() != 42 {
		t.Fatalf("late commit: %v", err)
	}
	var i int
	for _, p := range f.packets {
		if p.Cmd == proto.CmdWriteConfig {
			if i >= 3 || proto.ConfigChunks[i] != (proto.Chunk{Offset: p.Offset, Length: p.Length}) {
				t.Fatalf("wrong order: %v", p)
			}
			i++
		}
	}
	if i != 3 {
		t.Fatalf("writes=%d", i)
	}
	f.packets = nil
	if _, err := c.PatchConfig(ctx, patch); err != nil || countCmd(f, proto.CmdWriteConfig) != 0 {
		t.Fatal("identical patch wrote config")
	}
}

func TestCommitReReadsAfterEndOrFailure(t *testing.T) {
	ctx := context.Background()
	c, f := fakeController(t)
	f.cfg[2] = 254
	f.afterPacket = func(p proto.Packet) {
		if p.Cmd == proto.CmdEndSyncLED {
			f.cfg[55] = 61
		}
	}
	if _, err := c.PatchConfig(ctx, proto.Patch{2: 7}); err != nil || f.cfg[55] != 61 {
		t.Fatalf("47 changed unrelated bytes: %v cfg[55]=%d", err, f.cfg[55])
	}
	off := uint16(24)
	f.failChunk = &off
	if _, err := c.PatchConfig(ctx, proto.Patch{31: 71}); err == nil || len(f.commits) != 1 {
		t.Fatal("partial commit")
	}
	f.cfg[2], f.cfg[46] = 2, 99
	f.failChunk = nil
	if _, err := c.PatchConfig(ctx, proto.Patch{31: 71}); err != nil || f.cfg[2] != 2 || f.cfg[46] != 99 || f.cfg[31] != 71 {
		t.Fatal("stale retry")
	}
}

func TestLateConfigAfterFrameBurst(t *testing.T) {
	c, _ := fakeController(t)
	c.rememberSentLocked(proto.Packet{Cmd: proto.CmdReadConfig, Offset: 24, Length: 24, Seq: 7})
	for i := 0; i < 300; i++ {
		c.rememberSentLocked(proto.Packet{Cmd: proto.CmdMatrix, Seq: c.seq.Next()})
	}
	b := replyBytes(t, proto.CmdReadConfig, 24, 24, 7, nil)
	c.handleReply(b[:32])
	c.handleReply(b)
	if c.Shared() {
		t.Fatal("own late config misidentified after frame burst")
	}
}

func TestHubPauseStopsAllTraffic(t *testing.T) {
	c, f := fakeController(t)
	ctx := context.Background()
	c.handleReply(replyBytes(t, proto.CmdReadConfig, 0, 24, 201, nil))
	c.mu.Lock()
	c.sharedUntil = time.Now().Add(time.Second)
	c.mu.Unlock()
	before := time.Now()
	c.handleReply(replyBytes(t, proto.CmdWriteConfig, 0, 24, 202, nil))
	if c.sharedUntil.Before(before.Add(SharedBackoff)) {
		t.Fatal("backoff not extended")
	}
	c.appliedMode = &dotOnlyMode
	for _, err := range []error{c.SendMatrix(ctx, frame.Matrix{}), c.SendKeys(ctx, frame.Keys{}), c.Reconcile(ctx), c.WriteConfig(ctx, f.cfg)} {
		if !errors.Is(err, ErrShared) {
			t.Errorf("not paused: %v", err)
		}
	}
	if len(f.packets) > 0 {
		t.Fatal("traffic during HUB pause")
	}
}

func TestNoTargetNeedsConfirmedExit(t *testing.T) {
	for _, mode := range []byte{2, 254} {
		c, f := fakeController(t)
		f.cfg = f.cfg.Patch(dotOnlyMode.Patch())
		f.cfg[2], f.cfg[3] = mode, 66
		c.SetBacklightRestore(proto.Patch{2: 254})
		saved := watchOwnBacklight(c)
		f.afterPacket = func(p proto.Packet) {
			if p.Cmd == proto.CmdEndSyncLED {
				f.cfg[2] = 254
			}
		}
		if err := c.ApplyMode(context.Background(), dotOnlyMode); err != nil {
			t.Fatal(err)
		}
		if mode == 2 {
			if f.cfg[2] != 2 || countCmd(f, proto.CmdEndSyncLED) != 0 || len(*saved) != 1 {
				t.Fatal("normal effect disturbed")
			}
		} else {
			if !c.blRestorePending || c.Status().RestoreNote == "" || len(*saved) != 0 {
				t.Fatal("unconfirmed exit reported success")
			}
			f.afterPacket = nil
			if err := c.Reconcile(context.Background()); err != nil || f.cfg[2] == 254 || c.Status().RestoreNote != "" {
				t.Fatal("exit retry", err)
			}
		}
		if countCmd(f, proto.CmdWriteConfig) != 0 || countCmd(f, proto.CmdSyncLED) != 0 || countCmd(f, proto.CmdResetDevice) != 0 {
			t.Fatal("unexpected writes")
		}
	}
}

func TestInterruptedCommitSurvivesExpiredPause(t *testing.T) {
	c, f := fakeController(t)
	foreign := replyBytes(t, proto.CmdWriteConfig, 24, 24, 222, nil)
	f.afterPacket = func(p proto.Packet) {
		if p.Cmd == proto.CmdWriteConfig && p.Offset == 24 {
			c.handleReply(foreign)
			f.cfg[2] = 6
			expirePause(c)
		}
	}
	if _, err := c.PatchConfig(context.Background(), proto.Patch{31: 22}); !errors.Is(err, ErrShared) || len(f.commits) != 0 || f.cfg[2] != 6 {
		t.Fatal("expired pause permitted stale commit", err)
	}
}
