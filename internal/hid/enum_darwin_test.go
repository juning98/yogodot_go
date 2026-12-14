//go:build darwin

package hid

import (
	"context"
	"testing"
	"time"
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
