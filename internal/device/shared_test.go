package device

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/wednesque/yogod/internal/frame"
	"github.com/wednesque/yogod/internal/proto"
)

// echoLink 模拟真机：每条命令都回一包，回包原样回显命令、偏移、长度和序号
// （读配置实测如此），并且走 Controller.handleReply —— 和真实的读循环同一条路。
// inject 在回包之前插入一包「别的程序」的回包。
type echoLink struct {
	c      *Controller
	mu     sync.Mutex
	cfg    proto.Config
	inject func(p proto.Packet) []byte
}

func (l *echoLink) Write(ctx context.Context, raw []byte) error {
	p, _ := proto.Unmarshal(raw)
	l.mu.Lock()
	var data []byte
	switch p.Cmd {
	case proto.CmdReadConfig:
		data = append([]byte{}, l.cfg[p.Offset:int(p.Offset)+int(p.Length)]...)
	case proto.CmdWriteConfig:
		copy(l.cfg[p.Offset:int(p.Offset)+int(p.Length)], p.Data[:p.Length])
	case proto.CmdPowerInfo:
		data = []byte{70, 0}
	case proto.CmdEndSyncDot:
		data = []byte{0}
	case proto.CmdEndSyncLED:
		fakeEndKeySync(&l.cfg)
		data = []byte{0}
	}
	inject := l.inject
	l.mu.Unlock()
	if inject != nil {
		if foreign := inject(p); foreign != nil {
			l.c.handleReply(foreign)
		}
	}
	reply := proto.NewLen(p.Cmd, p.Offset, p.Length, data)
	reply.Seq = p.Seq
	b, _ := reply.Marshal()
	go l.c.handleReply(b[:])
	return nil
}
func (*echoLink) Read(context.Context, time.Duration) ([]byte, error) { return nil, nil }
func (*echoLink) Close() error                                        { return nil }

func echoController(t *testing.T) (*Controller, *echoLink) {
	t.Helper()
	done := make(chan struct{})
	close(done)
	c := &Controller{awake: true, pending: map[byte]pendingReq{}, stopRead: make(chan struct{}), readDone: done, lastHand: time.Now()}
	l := &echoLink{c: c}
	seedRealisticConfig(&l.cfg)
	l.cfg[proto.OffBLMode] = 4
	c.link = l
	t.Cleanup(func() { _ = c.Close() })
	return c, l
}

// 正常运行（模式、画面、配置读写、电量、对账）不能把自己的回包当成别的程序。
func TestNormalTrafficNeverPausesItself(t *testing.T) {
	c, l := echoController(t)
	ctx := context.Background()
	steps := []func() error{
		func() error { return c.ApplyMode(ctx, Mode{Matrix: true, Keys: true, Effect: -1}) },
		func() error { return c.SendMatrix(ctx, frame.Matrix{}) },
		func() error { return c.SendKeys(ctx, frame.Keys{}) },
		func() error { return c.ApplyMode(ctx, Mode{Matrix: true, KeysOwn: true, Effect: -1}) },
		func() error { _, err := c.Power(ctx, true); return err },
		func() error { return c.Reconcile(ctx) },
		func() error { _, err := c.PatchConfig(ctx, proto.Patch{proto.OffDotBright: 60}); return err },
	}
	for i, step := range steps {
		if err := step(); err != nil {
			t.Fatalf("第 %d 步出错：%v", i+1, err)
		}
		if c.Shared() {
			t.Fatalf("第 %d 步之后把自己的回包当成了别的程序", i+1)
		}
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	// 第一步留下逐键推流模式（254）；进入「背光归键盘」时结束推流一次，固件切回
	// 推流前的灯效（假键盘里是 4），之后不再碰背光字段
	if l.cfg[proto.OffBLMode] != 4 || l.cfg[proto.OffDotBright] != 60 {
		t.Fatalf("配置不对：blMode=%d dotBright=%d", l.cfg[proto.OffBLMode], l.cfg[proto.OffDotBright])
	}
}

// 读配置时插进来一包同序号、别的偏移的回包（官方 HUB 在读别的段）：
// yogod 读到的必须还是自己那一段，并且随后让路。插在最后一段，前两段已经读完。
func TestConfigReadIgnoresForeignReplyWithSameSeq(t *testing.T) {
	c, l := echoController(t)
	l.mu.Lock()
	for i := range l.cfg {
		l.cfg[i] = byte(i)
	}
	l.inject = func(p proto.Packet) []byte {
		if p.Cmd != proto.CmdReadConfig || p.Offset != 48 {
			return nil
		}
		fake := proto.NewLen(proto.CmdReadConfig, 24, 24, make([]byte, 24)) // 全 0 的别的段
		fake.Seq = p.Seq
		b, _ := fake.Marshal()
		return b[:]
	}
	l.mu.Unlock()
	cfg, err := c.ReadConfig(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < proto.ConfigLen; i++ {
		if cfg[i] != byte(i) {
			t.Fatalf("offset %d 读成了 %d：拿了别的程序的回包", i, cfg[i])
		}
	}
	if !c.Shared() {
		t.Fatal("看到别的程序读配置后应让路")
	}
}

// 端到端：读电量时先到一包同序号的官方 HUB 配置回包 —— 电量照样读对，并且让路。
func TestPowerReadIgnoresForeignReplyWithSameSeq(t *testing.T) {
	c, l := echoController(t)
	l.mu.Lock()
	l.inject = func(p proto.Packet) []byte {
		if p.Cmd != proto.CmdPowerInfo {
			return nil
		}
		fake := proto.NewLen(proto.CmdReadConfig, 0, 24, []byte{4, 100, 3})
		fake.Seq = p.Seq
		b, _ := fake.Marshal()
		return b[:]
	}
	l.mu.Unlock()
	pw, err := c.powerInfo(context.Background(), true)
	if err != nil {
		t.Fatal(err)
	}
	if pw == nil || pw.Percent != 70 {
		t.Fatalf("电量应是 70，实际 %+v（拿了别的程序的回包）", pw)
	}
	if !c.Shared() {
		t.Fatal("看到别的程序读配置后应让路")
	}
}
