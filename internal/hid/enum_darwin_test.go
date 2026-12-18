//go:build darwin

package hid

import (
	"context"
	"testing"
	"time"

	"github.com/wednesque/yogod/internal/proto"
)

// TestEnumerateSmoke 真的去枚举一次 IOHIDDevice。任何一台 Mac 都有内置键盘/触控板。
func TestEnumerateSmoke(t *testing.T) {
	all, err := Enumerate()
	if err != nil {
		t.Fatalf("Enumerate: %v", err)
	}
	if len(all) == 0 {
		t.Fatal("一个 HID 接口都没枚举到")
	}
	for _, it := range all {
		if _, err := parsePath(it.Path); err != nil {
			t.Errorf("枚举出的路径解析不回来：%v", err)
		}
		if it.VID == VID {
			t.Logf("ATK 设备: %04X:%04X page=%04X usage=%04X rx=%d tx=%d %q",
				it.VID, it.PID, it.UsagePage, it.Usage, it.RxLen, it.TxLen, it.Product)
		}
	}
}

// TestVendorInterfaceHasOutput 确认厂商口可写，且长度按含 report id 的 33 字节报出。
func TestVendorInterfaceHasOutput(t *testing.T) {
	v, err := VendorInterfaces()
	if err != nil {
		t.Fatalf("VendorInterfaces: %v", err)
	}
	if len(v) == 0 {
		t.Skip("没有接键盘/接收器，跳过")
	}
	for _, it := range v {
		if it.TxLen <= 1 || it.RxLen <= 1 {
			t.Errorf("厂商口报告长度不对：%q rx=%d tx=%d", it.Path, it.RxLen, it.TxLen)
		}
	}
}

func TestOpenMissingPath(t *testing.T) {
	if _, err := Open("DevSrvsID:1", 33, 33); err == nil {
		t.Fatal("打开不存在的设备应该失败")
	}
	if _, err := Open(`\\?\hid#does-not-exist#1`, 33, 33); err == nil {
		t.Fatal("Windows 路径在 macOS 上应该被拒绝")
	}
}

// TestReadTimeout 确认超时可控，且 Close 能叫醒并释放 run loop。
func TestReadTimeout(t *testing.T) {
	v, err := VendorInterfaces()
	if err != nil || len(v) == 0 {
		t.Skip("没有键盘/接收器，跳过")
	}
	l, err := Open(v[0].Path, v[0].RxLen, v[0].TxLen)
	if err != nil {
		t.Skipf("打不开厂商口：%v", err)
	}
	start := time.Now()
	_, err = l.Read(context.Background(), 150*time.Millisecond)
	if err != nil && err != ErrTimeout {
		t.Fatalf("期望 ErrTimeout，实际 %v", err)
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("150ms 的超时没生效")
	}
	if err := l.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if _, err := l.Read(context.Background(), time.Second); err != ErrClosed {
		t.Fatalf("关闭后读应返回 ErrClosed，实际 %v", err)
	}
}

// TestOpenCloseImmediately 反复「打开后立刻关闭」：Close 每次都要干净返回 ——
// run loop 已经退出、连接已经释放，不能卡住。需要接着键盘/接收器。
func TestOpenCloseImmediately(t *testing.T) {
	v, err := VendorInterfaces()
	if err != nil || len(v) == 0 {
		t.Skip("没有键盘/接收器，跳过")
	}
	for i := 0; i < 50; i++ {
		l, err := Open(v[0].Path, v[0].RxLen, v[0].TxLen)
		if err != nil {
			t.Fatalf("第 %d 次打开失败：%v", i+1, err)
		}
		start := time.Now()
		if err := l.Close(); err != nil {
			t.Fatalf("第 %d 次关闭失败：%v", i+1, err)
		}
		if d := time.Since(start); d > time.Second {
			t.Fatalf("第 %d 次关闭用了 %v（run loop 没及时退出）", i+1, d)
		}
	}
}

// TestOpenThenHandshakeReply 打开后马上发握手：Open 返回时回调已经挂好，
// 回包不能丢。反复做几轮。需要接着键盘/接收器。
func TestOpenThenHandshakeReply(t *testing.T) {
	v, err := VendorInterfaces()
	if err != nil || len(v) == 0 {
		t.Skip("没有键盘/接收器，跳过")
	}
	for i := 0; i < 10; i++ {
		l, err := Open(v[0].Path, v[0].RxLen, v[0].TxLen)
		if err != nil {
			t.Fatalf("第 %d 次打开失败：%v", i+1, err)
		}
		p := proto.New(proto.CmdHandshake, 0, nil)
		p.Seq = byte(i + 1)
		pkt, err := p.Marshal()
		if err != nil {
			t.Fatal(err)
		}
		if err := l.Write(context.Background(), pkt[:]); err != nil {
			l.Close()
			t.Fatalf("第 %d 次写握手失败：%v", i+1, err)
		}
		got := false
		deadline := time.Now().Add(time.Second)
		for time.Now().Before(deadline) && !got {
			b, err := l.Read(context.Background(), 300*time.Millisecond)
			if err == nil && len(b) > 6 && b[2] == byte(proto.CmdHandshake) && b[6] == byte(i+1) {
				got = true
			}
		}
		l.Close()
		if !got {
			t.Fatalf("第 %d 轮：打开后马上发的握手没收到回包", i+1)
		}
	}
}
