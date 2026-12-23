package device

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/wednesque/yogod/internal/frame"
	"github.com/wednesque/yogod/internal/proto"
)

// fakeLink 模拟协议应答，离线验证完整事务与配置分段，不触碰真实 HID。
type fakeLink struct {
	c            *Controller
	mu           sync.Mutex
	cfg          proto.Config
	packets      []proto.Packet
	ignoreWrites bool
	staging      *proto.Config
	// noEndLEDReply 让「结束逐键推流」（cmd 47）没有回包。
	noEndLEDReply bool
	afterPacket   func(proto.Packet)
	failChunk     *uint16
	delayReads    int
	delayed       *proto.Config
	commits       []proto.Config
}

// fakeEndKeySync 模拟固件收到 cmd 47：背光停在逐键推流时切回推流前的灯效（真机实测）。
func fakeEndKeySync(cfg *proto.Config) {
	if cfg[proto.OffBLMode] == proto.BLModeStream {
		cfg[proto.OffBLMode] = 4
	}
}

func (f *fakeLink) Write(ctx context.Context, raw []byte) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	p, _ := proto.Unmarshal(raw)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.packets = append(f.packets, p)
	var reply []byte
	switch p.Cmd {
	case proto.CmdWriteConfig:
		if f.failChunk != nil && *f.failChunk == p.Offset {
			return errors.New("injected write failure")
		}
		if !f.ignoreWrites {
			if f.staging == nil {
				cfg := f.cfg
				f.staging = &cfg
			}
			end := int(p.Offset) + int(p.Length)
			copy(f.staging[p.Offset:end], p.Data[:p.Length])
			if end == proto.ConfigLen {
				f.commits = append(f.commits, *f.staging)
				if f.delayReads > 0 {
					f.delayed = f.staging
				} else {
					f.cfg = *f.staging
				}
				f.staging = nil
			}
		}
	case proto.CmdReadConfig:
		if p.Offset == 0 && f.delayed != nil {
			if f.delayReads == 0 {
				f.cfg, f.delayed = *f.delayed, nil
			} else {
				f.delayReads--
			}
		}
		reply = append([]byte{}, f.cfg[p.Offset:int(p.Offset)+int(p.Length)]...)
	case proto.CmdPowerInfo:
		reply = []byte{80, 0}
	case proto.CmdEndSyncDot:
		reply = []byte{0}
	case proto.CmdEndSyncLED:
		fakeEndKeySync(&f.cfg)
		if !f.noEndLEDReply {
			reply = []byte{0}
		}
	}
	if f.afterPacket != nil {
		f.afterPacket(p)
	}
	if reply != nil {
		f.c.mu.Lock()
		ch := f.c.pending[p.Seq].ch
		f.c.mu.Unlock()
		if ch != nil {
			ch <- reply
		}
	}
	return nil
}
func (*fakeLink) Read(context.Context, time.Duration) ([]byte, error) { return nil, nil }
func (*fakeLink) Close() error                                        { return nil }
func fakeController(t *testing.T) (*Controller, *fakeLink) {
	t.Helper()
	done := make(chan struct{})
	close(done)
	c := &Controller{awake: true, pending: map[byte]pendingReq{}, stopRead: make(chan struct{}), readDone: done, lastHand: time.Now()}
	f := &fakeLink{c: c}
	seedRealisticConfig(&f.cfg)
	c.link = f
	t.Cleanup(func() { _ = c.Close() })
	return c, f
}

// seedRealisticConfig 填几处真机配置里总是非 0 的字节：全 0 的段会被当成接收器的空回包拒掉。
func seedRealisticConfig(cfg *proto.Config) {
	cfg[12], cfg[13] = 1, 34 // 第 0 段：非背光的灯光字段
	cfg[24] = 1              // 第 24 段
	cfg[proto.OffSleepL] = 180
}

func TestDeviceTransactionsDoNotInterleaveFramePackets(t *testing.T) {
	c, f := fakeController(t)
	ctx := context.Background()
	var wg sync.WaitGroup
	wg.Add(3)
	go func() {
		defer wg.Done()
		if err := c.SendKeys(ctx, frame.Keys{}); err != nil {
			t.Error(err)
		}
	}()
	go func() {
		defer wg.Done()
		if err := c.SendMatrix(ctx, frame.Matrix{}); err != nil {
			t.Error(err)
		}
	}()
	go func() {
		defer wg.Done()
		if _, err := c.Power(ctx, true); err != nil {
			t.Error(err)
		}
	}()
	wg.Wait()
	f.mu.Lock()
	defer f.mu.Unlock()
	seen := map[proto.Cmd]bool{}
	var last proto.Cmd
	for _, p := range f.packets {
		if p.Cmd != last {
			if seen[p.Cmd] {
				t.Fatalf("transaction packets interleaved at %v", p.Cmd)
			}
			seen[p.Cmd] = true
			last = p.Cmd
		}
	}
	if !seen[proto.CmdSyncLED] || !seen[proto.CmdMatrix] || !seen[proto.CmdPowerInfo] {
		t.Fatalf("missing operation: %v", seen)
	}
}
func TestOutputSwitchesOnlyWriteOneBlackFrame(t *testing.T) {
	for _, channel := range []string{"matrix", "keys"} {
		t.Run(channel, func(t *testing.T) {
			c, f := fakeController(t)
			ctx := context.Background()
			mode := Mode{Matrix: true, Keys: true, Effect: -1}
			if err := c.ApplyMode(ctx, mode); err != nil {
				t.Fatal(err)
			}
			f.mu.Lock()
			f.packets = nil
			f.mu.Unlock()
			cmd, count := proto.CmdMatrix, MatrixPacketCount
			if channel == "matrix" {
				mode.Matrix = false
			} else {
				mode.Keys = false
				cmd, count = proto.CmdSyncLED, KeysPacketCount
			}
			if err := c.ApplyMode(ctx, mode); err != nil {
				t.Fatal(err)
			}
			if err := c.ApplyMode(ctx, mode); err != nil {
				t.Fatal(err)
			}
			if len(f.packets) != count {
				t.Fatalf("want one black frame, got %d packets", len(f.packets))
			}
			for _, p := range f.packets {
				if p.Cmd != cmd || p.Data != [proto.PayloadLen]byte{} {
					t.Fatalf("switch reconfigures device or touches other channel: %+v", p)
				}
			}
			// 恢复软件动画不重配模式、不等待回读；引擎紧接着发当前帧。
			mode.Matrix, mode.Keys = true, true
			if err := c.ApplyMode(ctx, mode); err != nil {
				t.Fatal(err)
			}
			if len(f.packets) != count {
				t.Fatal("restore performed configuration IO")
			}
		})
	}
}

func TestConfigurationChangesCommitFinalSegment(t *testing.T) {
	c, f := fakeController(t)
	f.cfg[proto.OffBLMode] = 4
	if _, err := c.PatchConfig(context.Background(), proto.Patch{proto.OffDotBright: 90}); err != nil {
		t.Fatal(err)
	}
	committed := false
	for _, p := range f.packets {
		if p.Cmd == proto.CmdEndSyncLED {
			t.Fatalf("点阵配置不该结束背光同步：%+v", p)
		}
		if p.Cmd == proto.CmdWriteConfig && p.Offset == 0 && p.Data[proto.OffBLMode] != 4 {
			t.Fatalf("背光段必须原样写回：%+v", p)
		}
		if p.Cmd == proto.CmdWriteConfig && int(p.Offset)+int(p.Length) == proto.ConfigLen {
			committed = true
		}
	}
	if !committed || f.cfg[proto.OffDotBright] != 90 || f.cfg[proto.OffBLMode] != 4 {
		t.Fatal("configuration was not committed")
	}
}

// 真机行为：固件暂存区里有没提交的旧段时，写末段会把整块一起生效。
// yogod 改点阵必须三段全写，不能让旧的背光段被顺带提交（官方 HUB 设的灯被盖掉）。
func TestPatchOverwritesStaleStagedSegments(t *testing.T) {
	c, f := fakeController(t)
	f.cfg[proto.OffBLMode] = 2 // 用户在 HUB 里设的
	stale := f.cfg
	stale[proto.OffBLMode] = 4 // 暂存区里更早写入、没提交的旧值
	f.staging = &stale
	if _, err := c.PatchConfig(context.Background(), proto.Patch{proto.OffDotMode: proto.DotModeCustom}); err != nil {
		t.Fatal(err)
	}
	if f.cfg[proto.OffBLMode] != 2 {
		t.Fatalf("暂存区的旧背光被提交了：blMode=%d", f.cfg[proto.OffBLMode])
	}
	if f.cfg[proto.OffDotMode] != proto.DotModeCustom {
		t.Fatal("点阵模式没有生效")
	}
}

// 进入「背光归键盘」时背光是用户自己的：记下来作为以后还原的目标。
func TestKeyboardOwnRemembersUsersBacklight(t *testing.T) {
	c, f := fakeController(t)
	f.cfg[proto.OffBLMode], f.cfg[proto.OffBLBright] = 2, 66
	c.SetBacklightRestore(proto.Patch{proto.OffBLMode: 4})
	if err := c.ApplyMode(context.Background(), Mode{Matrix: true, KeysOwn: true, Effect: -1}); err != nil {
		t.Fatal(err)
	}
	r := c.backlightRestore()
	if r[proto.OffBLMode] != 2 || r[proto.OffBLBright] != 66 {
		t.Fatalf("还原目标应更新成用户当前的背光，实际 %v", r)
	}
}

func TestFirmwareOutputSwitchKeepsConfiguration(t *testing.T) {
	c, f := fakeController(t)
	ctx := context.Background()
	mode := Mode{Matrix: true, Keys: true, Effect: 3, Brightness: 70}
	if err := c.ApplyMode(ctx, mode); err != nil {
		t.Fatal(err)
	}
	f.packets = nil
	mode.Keys = false
	if err := c.ApplyMode(ctx, mode); err != nil {
		t.Fatal(err)
	}
	mode.Keys = true
	if err := c.ApplyMode(ctx, mode); err != nil {
		t.Fatal(err)
	}
	// 已经恢复正确时，唯一的控制操作仍然是 47，另有一次只读确认。
	if len(f.packets) != KeysPacketCount+1+len(proto.ConfigChunks) || f.packets[KeysPacketCount].Cmd != proto.CmdEndSyncLED {
		t.Fatal("expected a single black frame, release and readback")
	}
	for i, p := range f.packets[KeysPacketCount+1:] {
		if p.Cmd != proto.CmdReadConfig || p.Offset != proto.ConfigChunks[i].Offset {
			t.Fatalf("unexpected firmware reconfiguration: %+v", p)
		}
	}
	for _, p := range f.packets[:KeysPacketCount] {
		if p.Cmd != proto.CmdSyncLED || p.Data != [proto.PayloadLen]byte{} {
			t.Fatalf("unexpected packet: %+v", p)
		}
	}
}
func TestModeReadbackMustMatchBeforeCaching(t *testing.T) {
	c, f := fakeController(t)
	ctx := context.Background()
	mode := Mode{Matrix: true, Keys: true, Effect: -1}
	f.ignoreWrites = true
	if err := c.ApplyMode(ctx, mode); err == nil {
		t.Fatal("unapplied config reported success")
	}
	if c.appliedMode != nil {
		t.Fatal("failed config cached")
	}
	f.ignoreWrites = false
	if err := c.ApplyMode(ctx, mode); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	before := len(f.packets)
	f.mu.Unlock()
	if err := c.ApplyMode(ctx, mode); err != nil {
		t.Fatal(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.packets) != before {
		t.Fatal("unchanged mode performed IO")
	}
}

func TestFailedModeInvalidatesPreviousMode(t *testing.T) {
	c, f := fakeController(t)
	ctx := context.Background()
	mode := Mode{Matrix: true, Keys: true, Effect: -1}
	if err := c.ApplyMode(ctx, mode); err != nil {
		t.Fatal(err)
	}
	f.ignoreWrites = true
	off := mode
	off.Effect = 3
	off.Brightness = 70
	if err := c.ApplyMode(ctx, off); err == nil {
		t.Fatal("ignored write succeeded")
	}
	if c.appliedMode != nil {
		t.Fatal("old mode survived partially failed update")
	}
	f.ignoreWrites = false
	if err := c.ApplyMode(ctx, mode); err != nil {
		t.Fatal(err)
	}
	if c.appliedMode == nil || *c.appliedMode != mode {
		t.Fatal("old desired mode not restored")
	}
}

// 背光归键盘自己：用户在 HUB 里设的背光配置一个字节都不能动，也不能推背光帧；
// 进入时只退出一次逐键推流，之后开关点阵也不碰背光。
func TestKeyboardOwnNeverTouchesBacklight(t *testing.T) {
	c, f := fakeController(t)
	ctx := context.Background()
	user := map[int]byte{
		proto.OffBLMode: 4, proto.OffBLBright: 55, proto.OffBLSpeed: 2, proto.OffBLColorful: 1,
		proto.OffBLR: 10, proto.OffBLG: 20, proto.OffBLB: 30,
	}
	for off, v := range user {
		f.cfg[off] = v
	}
	mode := Mode{Matrix: true, KeysOwn: true, Effect: -1}
	for _, m := range []Mode{mode, {KeysOwn: true, Effect: -1}, mode, mode} {
		if err := c.ApplyMode(ctx, m); err != nil {
			t.Fatal(err)
		}
	}
	for off, v := range user {
		if f.cfg[off] != v {
			t.Errorf("背光配置 offset %d 被改成 %d（原 %d）", off, f.cfg[off], v)
		}
	}
	if f.cfg[proto.OffDotMode] != proto.DotModeCustom {
		t.Fatal("点阵没有切到自定义推帧")
	}
	endLED := 0
	for _, p := range f.packets {
		switch p.Cmd {
		case proto.CmdSyncLED:
			t.Fatalf("推了背光帧：%+v", p)
		case proto.CmdEndSyncLED:
			endLED++
		}
	}
	// 背光是用户自己的灯效（不在推流）：cmd 47 一次都不能发 —— 它会让固件切回推流前的旧灯效
	if endLED != 0 {
		t.Fatalf("背光不在推流时不该结束逐键推流，实际发了 %d 次", endLED)
	}
	if _, ok := mode.Patch()[proto.OffBLMode]; ok {
		t.Fatal("配置补丁里不该有背光字段")
	}
}

// 进入「背光归键盘」时：背光停在逐键推流（yogod 留下的）就用备份写回；
// 背光是用户自己设的模式时，即使有备份也一个字节都不动。
func TestKeyboardOwnRestoresOnlyFromStreamMode(t *testing.T) {
	restore := proto.Patch{proto.OffBLMode: 4, proto.OffBLBright: 55, proto.OffBLR: 10}
	for _, tc := range []struct {
		name   string
		mode   byte
		wantBL byte
	}{
		{"stuck-in-stream", proto.BLModeStream, 4},
		{"user-effect", 7, 7},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, f := fakeController(t)
			f.cfg[proto.OffBLMode] = tc.mode
			c.SetBacklightRestore(restore)
			if err := c.ApplyMode(context.Background(), Mode{Matrix: true, KeysOwn: true, Effect: -1}); err != nil {
				t.Fatal(err)
			}
			if f.cfg[proto.OffBLMode] != tc.wantBL {
				t.Fatalf("背光模式 = %d，想要 %d", f.cfg[proto.OffBLMode], tc.wantBL)
			}
			for _, p := range f.packets {
				if p.Cmd == proto.CmdSyncLED {
					t.Fatalf("推了背光帧：%+v", p)
				}
			}
		})
	}
}

func replyBytes(t *testing.T, cmd proto.Cmd, off uint16, length byte, seq byte, data []byte) []byte {
	t.Helper()
	p := proto.NewLen(cmd, off, length, data)
	p.Seq = seq
	raw, err := p.Marshal()
	if err != nil {
		t.Fatal(err)
	}
	return raw[:]
}

// 回包要序号、命令、偏移都对上：别的程序（官方 HUB）同序号的回包不能被当成自己的，
// 看到它还要暂停发送；自己迟到的回包不算别人的。
func TestRepliesMustMatchAndForeignTrafficPausesSending(t *testing.T) {
	c, _ := fakeController(t)
	ch := make(chan []byte, 1)
	c.mu.Lock()
	c.pending[7] = pendingReq{ch: ch, cmd: proto.CmdReadConfig, off: 0, length: 24}
	c.mu.Unlock()

	// HUB 读的是 offset 24，序号碰巧也是 7
	c.handleReply(replyBytes(t, proto.CmdReadConfig, 24, 24, 7, []byte{9, 9, 9}))
	select {
	case b := <-ch:
		t.Fatalf("别的程序的回包被当成自己的：%v", b[:3])
	default:
	}
	if !c.Shared() {
		t.Fatal("看到别的程序的回包后应暂停发送")
	}
	if _, err := c.transact(context.Background(), proto.New(proto.CmdPowerInfo, 0, nil), false); !errors.Is(err, ErrShared) {
		t.Fatalf("暂停期间 transact 应返回 ErrShared，实际 %v", err)
	}

	// 对上的回包照常投递
	c.handleReply(replyBytes(t, proto.CmdReadConfig, 0, 24, 7, []byte{4, 100}))
	select {
	case b := <-ch:
		if b[0] != 4 || b[1] != 100 {
			t.Fatalf("投递的数据不对：%v", b[:2])
		}
	default:
		t.Fatal("对上的回包没有投递")
	}
}

func TestOwnLateReplyIsNotForeign(t *testing.T) {
	c, _ := fakeController(t)
	c.mu.Lock()
	c.rememberSentLocked(proto.Packet{Cmd: proto.CmdMatrix, Offset: 48, Seq: 12})
	c.mu.Unlock()
	c.handleReply(replyBytes(t, proto.CmdMatrix, 48, 24, 12, nil))
	if c.Shared() {
		t.Fatal("自己发过的请求的回包（写命令回包、迟到回包）不应判成别的程序")
	}
}

// 读配置以外的命令不比偏移：电量回包的偏移和请求不一样也照收。
func TestNonConfigRepliesIgnoreOffset(t *testing.T) {
	c, _ := fakeController(t)
	ch := make(chan []byte, 1)
	c.mu.Lock()
	c.pending[9] = pendingReq{ch: ch, cmd: proto.CmdPowerInfo, off: 0}
	c.mu.Unlock()
	c.handleReply(replyBytes(t, proto.CmdPowerInfo, 2, 2, 9, []byte{70, 0}))
	select {
	case b := <-ch:
		if b[0] != 70 {
			t.Fatalf("电量数据不对：%v", b[:2])
		}
	default:
		t.Fatal("电量回包应按序号投递")
	}
	if c.Shared() {
		t.Fatal("自己的电量回包不应触发让路")
	}
}

// 只有不是自己发的读写配置回包才算别的程序：画面帧之类的陌生回包不触发让路，
// 免得没实测过的回显格式把点阵卡住。
func TestOnlyForeignConfigTrafficPauses(t *testing.T) {
	c, _ := fakeController(t)
	c.handleReply(replyBytes(t, proto.CmdMatrix, 0, 24, 99, nil))
	c.handleReply(replyBytes(t, proto.CmdPowerInfo, 0, 0, 98, nil))
	if c.Shared() {
		t.Fatal("非配置命令的陌生回包不应触发让路")
	}

	// 自己写配置的回包（偏移回显和请求不同）不算别人
	c.mu.Lock()
	c.rememberSentLocked(proto.Packet{Cmd: proto.CmdWriteConfig, Offset: 48, Seq: 20})
	c.mu.Unlock()
	c.handleReply(replyBytes(t, proto.CmdWriteConfig, 0, 16, 20, nil))
	if c.Shared() {
		t.Fatal("自己写配置的回包不应触发让路")
	}

	// 官方 HUB 在写配置：序号不是自己发的
	c.handleReply(replyBytes(t, proto.CmdWriteConfig, 0, 24, 33, nil))
	if !c.Shared() {
		t.Fatal("别的程序写配置时应让路")
	}
}

// 背光停在逐键推流（yogod 留下的）且没有还原目标：结束推流一次，交还给固件。
func TestKeyboardOwnEndsStreamOnceWhenStreaming(t *testing.T) {
	c, f := fakeController(t)
	f.cfg[proto.OffBLMode] = proto.BLModeStream
	mode := Mode{Matrix: true, KeysOwn: true, Effect: -1}
	for i := 0; i < 2; i++ {
		if err := c.ApplyMode(context.Background(), mode); err != nil {
			t.Fatal(err)
		}
	}
	endLED := 0
	for _, p := range f.packets {
		if p.Cmd == proto.CmdEndSyncLED {
			endLED++
		}
	}
	if endLED != 1 {
		t.Fatalf("推流模式下进入应结束推流一次，实际 %d 次", endLED)
	}
}

// 看到用户自己的灯效就交给回调（yogod 存盘，重启后还原它）。
func TestKeyboardOwnReportsUsersBacklight(t *testing.T) {
	c, f := fakeController(t)
	f.cfg[proto.OffBLMode], f.cfg[proto.OffBLR] = 2, 255
	var got proto.Patch
	c.OnOwnBacklight(func(p proto.Patch) { got = p })
	if err := c.ApplyMode(context.Background(), Mode{Matrix: true, KeysOwn: true, Effect: -1}); err != nil {
		t.Fatal(err)
	}
	if got[proto.OffBLMode] != 2 || got[proto.OffBLR] != 255 {
		t.Fatalf("回调拿到的背光不对：%v", got)
	}
}

// 等电量时先到一包同序号、不同命令的回包（官方 HUB 读配置的回包）：不能当成电量，
// 还要让路；之后自己的电量回包照常投递。
func TestSameSeqOtherCommandIsNotMine(t *testing.T) {
	c, _ := fakeController(t)
	ch := make(chan []byte, 1)
	c.mu.Lock()
	c.pending[9] = pendingReq{ch: ch, cmd: proto.CmdPowerInfo, off: 0}
	c.mu.Unlock()
	c.handleReply(replyBytes(t, proto.CmdReadConfig, 0, 24, 9, []byte{4, 100}))
	select {
	case b := <-ch:
		t.Fatalf("别的命令的回包被当成电量：%v", b[:2])
	default:
	}
	if !c.Shared() {
		t.Fatal("看到别的程序的配置回包后应让路")
	}
	c.handleReply(replyBytes(t, proto.CmdPowerInfo, 0, 2, 9, []byte{70, 0}))
	select {
	case b := <-ch:
		if b[0] != 70 {
			t.Fatalf("电量数据不对：%v", b[:2])
		}
	default:
		t.Fatal("自己的电量回包应照常投递")
	}

	// 等「结束逐键推流」时也一样
	c2, _ := fakeController(t)
	ch2 := make(chan []byte, 1)
	c2.mu.Lock()
	c2.pending[5] = pendingReq{ch: ch2, cmd: proto.CmdEndSyncLED, off: 0}
	c2.mu.Unlock()
	c2.handleReply(replyBytes(t, proto.CmdWriteConfig, 0, 24, 5, nil))
	select {
	case <-ch2:
		t.Fatal("HUB 写配置的回包被当成结束推流的回包")
	default:
	}
	if !c2.Shared() {
		t.Fatal("看到别的程序写配置后应让路")
	}
}

// countCmd 数假键盘收到了几次某个命令。
func countCmd(f *fakeLink, cmd proto.Cmd) int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, p := range f.packets {
		if p.Cmd == cmd {
			n++
		}
	}
	return n
}

// watchOwnBacklight 记下 yogod 当成「用户自己的背光」存下来的每一份字段。
func watchOwnBacklight(c *Controller) *[]proto.Patch {
	var got []proto.Patch
	var mu sync.Mutex
	c.OnOwnBacklight(func(p proto.Patch) { mu.Lock(); got = append(got, p); mu.Unlock() })
	return &got
}

// cmd 47 固件执行了、回包却丢了（背光已经离开推流模式，切到了固件记住的灯效 4）：
// 点阵照常，状态里说明背光还原没完成；对账时补写还原值，不再发 cmd 47，
// 也不能把固件切出来的灯效 4 当成用户自己的存下来。
func TestRestoreFinishesAfterLostEndSyncReply(t *testing.T) {
	restore := proto.Patch{proto.OffBLMode: 7, proto.OffBLBright: 55, proto.OffBLR: 10}
	c, f := fakeController(t)
	mode := Mode{Matrix: true, KeysOwn: true, Effect: -1}
	f.cfg = f.cfg.Patch(mode.Patch())
	f.cfg[proto.OffBLMode] = proto.BLModeStream
	f.noEndLEDReply = true
	c.SetBacklightRestore(restore)
	saved := watchOwnBacklight(c)

	if err := c.ApplyMode(context.Background(), mode); err != nil {
		t.Fatalf("背光还原失败不该挡住点阵：%v", err)
	}
	if c.appliedMode == nil {
		t.Fatal("点阵模式应照常记成已应用")
	}
	if !c.blRestorePending || !strings.Contains(c.Status().Error, "背光还原没完成") {
		t.Fatalf("应记着还原没完成并在状态里说明：pending=%v status=%q", c.blRestorePending, c.Status().Error)
	}
	if f.cfg[proto.OffBLMode] != 4 {
		t.Fatalf("前提：cmd 47 已让固件切到灯效 4，实际 %d", f.cfg[proto.OffBLMode])
	}

	f.mu.Lock()
	f.noEndLEDReply = false
	f.mu.Unlock()
	if err := c.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	for off, want := range restore {
		if f.cfg[off] != want {
			t.Fatalf("对账后应补写还原值：字段 %d = %d，应为 %d", off, f.cfg[off], want)
		}
	}
	if c.blRestorePending || c.Status().Error != "" {
		t.Fatalf("还原确认后应清掉待办和提示：pending=%v status=%q", c.blRestorePending, c.Status().Error)
	}
	if n := countCmd(f, proto.CmdEndSyncLED); n != 1 {
		t.Fatalf("背光离开推流模式后不应再发 cmd 47，实际共 %d 次", n)
	}
	if len(*saved) != 0 {
		t.Fatalf("固件切出来的灯效不能当成用户的背光存下来：%v", *saved)
	}
}

// 没有还原目标、cmd 47 回包丢了：对账时确认背光已经离开推流模式就算完成，不再发 cmd 47，
// 也不把固件切出来的灯效记成用户的。
func TestEndSyncWithoutReplyAndNoTarget(t *testing.T) {
	c, f := fakeController(t)
	mode := Mode{Matrix: true, KeysOwn: true, Effect: -1}
	f.cfg[proto.OffBLMode] = proto.BLModeStream
	f.noEndLEDReply = true
	saved := watchOwnBacklight(c)
	if err := c.ApplyMode(context.Background(), mode); err != nil {
		t.Fatalf("背光还原失败不该挡住点阵：%v", err)
	}
	if !c.blRestorePending {
		t.Fatal("cmd 47 没回包时应记着还原没确认")
	}
	if err := c.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.blRestorePending {
		t.Fatal("对账时确认背光已离开推流模式，应清掉待办")
	}
	if n := countCmd(f, proto.CmdEndSyncLED); n != 1 {
		t.Fatalf("不应再发 cmd 47，实际共 %d 次", n)
	}
	if len(*saved) != 0 {
		t.Fatalf("不应把固件切出来的灯效记成用户的：%v", *saved)
	}
}

// 写还原值固件没收下：回读发现不对，状态里说明、点阵照常；固件恢复后对账时补写成功。
func TestBacklightRestoreIsReadBack(t *testing.T) {
	restore := proto.Patch{proto.OffBLMode: 7, proto.OffBLBright: 55, proto.OffBLR: 10}
	c, f := fakeController(t)
	mode := Mode{Matrix: true, KeysOwn: true, Effect: -1}
	f.cfg = f.cfg.Patch(mode.Patch()) // 点阵配置已经是这个模式的：唯一要写的是背光还原
	f.cfg[proto.OffBLMode] = proto.BLModeStream
	f.ignoreWrites = true
	c.SetBacklightRestore(restore)
	saved := watchOwnBacklight(c)
	if err := c.ApplyMode(context.Background(), mode); err != nil {
		t.Fatalf("背光还原失败不该挡住点阵：%v", err)
	}
	if !strings.Contains(c.Status().Error, "背光恢复没生效") {
		t.Fatalf("状态里应说明回读不对，实际 %q", c.Status().Error)
	}
	f.mu.Lock()
	f.ignoreWrites = false
	f.mu.Unlock()
	if err := c.Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	for off, want := range restore {
		if f.cfg[off] != want {
			t.Fatalf("字段 %d = %d，应为 %d", off, f.cfg[off], want)
		}
	}
	if c.blRestorePending {
		t.Fatal("写生效后应清掉待办")
	}
	if n := countCmd(f, proto.CmdEndSyncLED); n != 1 {
		t.Fatalf("不应再发 cmd 47，实际共 %d 次", n)
	}
	if len(*saved) != 0 {
		t.Fatalf("不应把固件切出来的灯效记成用户的：%v", *saved)
	}
}
