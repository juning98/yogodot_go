package device

import (
	"context"
	"errors"
	"sync/atomic"
	"testing"
	"time"

	"github.com/wednesque/yogod/internal/hid"
	"github.com/wednesque/yogod/internal/proto"
)

// 已 Close 的控制器不允许 Reopen —— 否则退出路径会把设备又打开。
// 这个测试不需要真键盘：Close 在空控制器上是安全的，Reopen 必须先查 closed。
func TestReopenOnClosedController(t *testing.T) {
	c := &Controller{}
	if err := c.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := c.Reopen(context.Background()); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("关闭后 Reopen 应返回 ErrNotConnected，实际 %v", err)
	}
}

// swap 失败（接口打不开）必须留下一个"无链路"的干净态：
// link 为 nil、awake 为 false —— 这样监视器下轮还会再试，
// 而不是捏着半装好的连接当成正常。
func TestSwapFailureLeavesControllerLinkless(t *testing.T) {
	c := &Controller{}
	err := c.swap(hid.Interface{Path: `\\?\yogod\not\a\real\device`})
	if err == nil {
		t.Fatal("假路径上 swap 应失败")
	}
	if c.link != nil {
		t.Error("swap 失败后 link 应为 nil")
	}
	if c.Awake() {
		t.Error("swap 失败后 awake 应为 false")
	}
}

type portLink struct {
	replies chan []byte
	closed  chan struct{}
	active  *atomic.Bool
	reads   atomic.Int32
	writes  atomic.Int32
}

func (p *portLink) Close() error { close(p.closed); return nil }
func (p *portLink) Read(context.Context, time.Duration) ([]byte, error) {
	p.reads.Add(1)
	defer p.reads.Add(-1)
	select {
	case <-p.closed:
		return nil, hid.ErrClosed
	case b := <-p.replies:
		return b, nil
	}
}
func (p *portLink) Write(ctx context.Context, b []byte) error {
	pkt, ok := proto.Unmarshal(b)
	if !ok || len(b) != 33 || b[0] != 0 {
		return errors.New("invalid report")
	}
	if pkt.Cmd == proto.CmdWriteConfig || pkt.Cmd == proto.CmdSyncLED {
		p.writes.Add(1)
	}
	if p.active.Load() && pkt.Cmd == proto.CmdReadConfig {
		if pkt.Offset == 0 {
			pkt.Data[2] = 2
		}
		if pkt.Offset == 24 {
			pkt.Data[0] = 1
		}
	}
	raw, err := pkt.Marshal()
	if err != nil {
		return err
	}
	p.replies <- raw[:]
	return nil
}

func TestNoDeviceAtStartupThenConnect(t *testing.T) {
	ctx := context.Background()
	c := &Controller{}
	defer c.Close()
	if err := c.selectPort(ctx, nil); !errors.Is(err, ErrNoDevice) {
		t.Fatalf("empty enumeration: %v", err)
	}
	if err := c.ApplyMode(ctx, dotOnlyMode); !errors.Is(err, ErrNotConnected) {
		t.Fatalf("apply while disconnected: %v", err)
	}
	if st := c.Status(); st.Connected || st.Awake || st.Power != nil {
		t.Fatalf("unexpected offline status: %+v", st)
	}

	link := &portLink{replies: make(chan []byte, 32), closed: make(chan struct{}), active: &atomic.Bool{}}
	link.active.Store(true)
	c.dial = func(it hid.Interface) (deviceLink, hid.Interface, error) { return link, it, nil }
	rx := hid.Interface{Path: "rx", Product: "YOGO Dongle"}
	if err := command(c, ctx, func() error { return c.selectPort(ctx, []hid.Interface{rx}) }); err != nil {
		t.Fatal(err)
	}
	if st := c.Status(); !st.Connected || !st.Awake || st.Wired || st.Error != "" {
		t.Fatalf("receiver not ready: %+v", st)
	}
}

func TestPortSelectionAndRecovery(t *testing.T) {
	for _, order := range []string{"receiver-first", "wired-first", "all-sleeping"} {
		t.Run(order, func(t *testing.T) {
			ctx := context.Background()
			c := &Controller{}
			defer c.Close()
			var active atomic.Bool
			active.Store(order != "all-sleeping")
			var ports []*portLink
			c.dial = func(it hid.Interface) (deviceLink, hid.Interface, error) {
				if it.Path == "bad" {
					return nil, it, errors.New("open failed")
				}
				l := &portLink{replies: make(chan []byte, 32), closed: make(chan struct{}), active: &atomic.Bool{}}
				if it.Path == "wired" {
					l.active = &active
				}
				ports = append(ports, l)
				return l, it, nil
			}
			wired := hid.Interface{Path: "wired", Product: "YOGO"}
			dongle := hid.Interface{Path: "rx", Product: "YOGO Dongle"}
			list := []hid.Interface{{Path: "bad"}, dongle, wired}
			if order == "wired-first" {
				list[1], list[2] = wired, dongle
			}
			selectPort := func(list []hid.Interface) error {
				return command(c, ctx, func() error { return c.selectPort(ctx, list) })
			}
			if err := selectPort(list); err != nil {
				t.Fatal(err)
			}
			if order == "all-sleeping" {
				if c.Awake() || !c.Connected() || c.Status().Error == "" {
					t.Fatal("wrong waiting state")
				}
				if err := c.ApplyMode(ctx, dotOnlyMode); err == nil {
					t.Fatal("applied when sleeping")
				}
				for _, l := range ports {
					if l.writes.Load() != 0 {
						t.Fatal("wrote during standby")
					}
				}
				active.Store(true)
				if err := selectPort(list); err != nil {
					t.Fatal(err)
				}
			}
			if !c.Awake() || !c.Wired() || c.Path() != "wired" {
				t.Fatal(c.Status())
			}
			before := c.Generation()
			if err := selectPort(list); err != nil || c.Generation() == before || !c.Awake() {
				t.Fatal("same-path reopen")
			}
			if _, err := c.ReadConfig(ctx); err != nil {
				t.Fatal(err)
			}
			if _, ok := c.Config(); !ok {
				t.Fatal("missing cache")
			}
			c.handleReply(replyBytes(t, proto.CmdReadConfig, 24, 24, 240, nil))
			before = c.Generation()
			if !errors.Is(c.Reopen(ctx), ErrShared) || c.Generation() != before {
				t.Fatal("reopened during HUB")
			}
			expirePause(c)
			if err := selectPort([]hid.Interface{{Path: "bad"}}); err == nil || errors.Is(err, ErrNoDevice) || c.Awake() || c.Connected() {
				t.Fatal("old path gone")
			}
			if _, ok := c.Config(); ok || c.Status().Power != nil {
				t.Fatal("stale cache")
			}
			if err := selectPort([]hid.Interface{wired}); err != nil || !c.Awake() {
				t.Fatal("could not reopen")
			}
			if err := selectPort(nil); !errors.Is(err, ErrNoDevice) || c.Connected() {
				t.Fatal("no interfaces")
			}
			for i := 0; i < 2; i++ {
				if err := c.Close(); err != nil {
					t.Fatal(err)
				}
			}
			for _, l := range ports {
				select {
				case <-l.closed:
				default:
					t.Fatal("leaked spare")
				}
				if l.reads.Load() != 0 {
					t.Fatal("leaked read loop")
				}
			}
			t.Logf("opened and closed %d handles", len(ports))
		})
	}
}
