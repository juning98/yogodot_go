package device

import (
	"context"
	"errors"
	"testing"

	"github.com/wednesque/yogod/internal/proto"
)

// zeroLink 模拟键盘睡着、接收器替它回包：包头照常回显，数据全 0。
type zeroLink struct{ echoLink }

func (l *zeroLink) Write(ctx context.Context, raw []byte) error {
	p, _ := proto.Unmarshal(raw)
	if p.Cmd == proto.CmdWriteConfig {
		l.mu.Lock()
		copy(l.cfg[p.Offset:int(p.Offset)+int(p.Length)], p.Data[:p.Length])
		l.mu.Unlock()
	}
	reply := proto.NewLen(p.Cmd, p.Offset, p.Length, nil)
	reply.Seq = p.Seq
	b, _ := reply.Marshal()
	go l.c.handleReply(b[:])
	return nil
}

// 空回包不能当成配置：读应报错，改配置的补丁一个字节都不能写出去。
func TestZeroRepliesNeverBecomeConfig(t *testing.T) {
	c, _ := echoController(t)
	l := &zeroLink{}
	l.c = c
	l.cfg[proto.OffBLMode], l.cfg[proto.OffBLBright] = 2, 60
	c.mu.Lock()
	c.link = l
	c.mu.Unlock()
	ctx := context.Background()
	if _, err := c.ReadConfig(ctx); err == nil {
		t.Fatal("全 0 的配置回包应当报错")
	}
	if _, err := c.PatchConfig(ctx, proto.Patch{proto.OffDotMode: proto.DotModeCustom}); err == nil {
		t.Fatal("读到空数据时不应写配置")
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.cfg[proto.OffBLMode] != 2 || l.cfg[proto.OffBLBright] != 60 {
		t.Fatalf("背光被空数据覆盖：%v", l.cfg[2:10])
	}
}

// 全 0 的电量回包不是 0% 电量：不能让熄屏策略按低电量把灯全灭。
func TestZeroPowerReplyIsNotZeroPercent(t *testing.T) {
	c, _ := echoController(t)
	l := &zeroLink{}
	l.c = c
	c.mu.Lock()
	c.link = l
	c.power = &Power{Percent: 68}
	c.mu.Unlock()
	p, err := c.Power(context.Background(), true)
	if err == nil {
		t.Fatal("全 0 的电量回包应当报错")
	}
	if p == nil || p.Percent != 68 {
		t.Fatalf("应保留上一次的电量，实际 %+v", p)
	}
	if errors.Is(err, ErrShared) {
		t.Fatal("不应判成别的程序")
	}
}
