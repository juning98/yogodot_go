// Package hid 是裸 HID 传输层：Windows 走 setupapi/hid.dll，macOS 走 IOKit。
//
// 这一层只负责"打开一个口、读、写、关"，不懂协议 —— 协议在 internal/device。
// 两个平台对上层给出同一套语义：读到的每包都以 report id 字节开头，
// RxLen / TxLen 都含 report id 字节（与 Windows 的 HidP_GetCaps 一致）。
package hid

import "errors"

// 设备厂商 ID。ATK YOGO 75 PRO 及其接收器都用这个。
const VID = 0x373B

// 厂商通道的 usage page / usage。键盘直连与 2.4G 接收器都会各出一个。
const (
	UsagePageVendor = 0xFF60
	UsageVendor     = 0x61
	// VIA 通道（自定义灯效缓冲区）的接口。
	UsagePageVIA = 0xFF60
	UsageVIA     = 0x61
	// VIA 的 boot 接口是独立的 usage page / usage。
	viaPage = 0xFF60
)

// ErrTimeout 表示一次读写没能在超时内完成。
var ErrTimeout = errors.New("hid: 操作超时")

// ErrClosed 表示连接已经关了。
var ErrClosed = errors.New("hid: 连接已关闭")

// Interface 描述一个枚举到的 HID 接口。
type Interface struct {
	// Path 是 Open 能直接用的设备路径：Windows 上是 CreateFile 路径，
	// macOS 上是 "DevSrvsID:<IORegistry 条目 ID>"。
	Path string
	// VID / PID 是厂商与产品 ID。
	VID, PID uint16
	// UsagePage / Usage 决定这个口是干什么的。
	UsagePage, Usage uint16
	// RxLen / TxLen 是设备报告的长度（含 report id 字节）。
	// 写的时候必须按 TxLen 补齐，否则系统会拒绝这次写入。
	RxLen, TxLen int
	// Product 是产品名。接收器报的名字里带 "Dongle"，键盘直连不带 ——
	// 这是判断"走的是 2.4G 还是数据线"的依据。
	Product string
}

// IsDongle 报告这个口是不是 2.4G 接收器。
func (i Interface) IsDongle() bool {
	return containsFold(i.Product, "dongle")
}

// IsVendor 报告这是不是厂商通信口（FF60/61）。
func (i Interface) IsVendor() bool {
	return i.UsagePage == UsagePageVendor && i.Usage == UsageVendor
}

func containsFold(s, sub string) bool {
	if len(sub) > len(s) {
		return false
	}
	for i := 0; i+len(sub) <= len(s); i++ {
		match := true
		for j := 0; j < len(sub); j++ {
			a, b := s[i+j], sub[j]
			if 'A' <= a && a <= 'Z' {
				a += 'a' - 'A'
			}
			if 'A' <= b && b <= 'Z' {
				b += 'a' - 'A'
			}
			if a != b {
				match = false
				break
			}
		}
		if match {
			return true
		}
	}
	return false
}

// VendorInterfaces 返回所有 ATK 厂商通道口（FF60/61）。
//
// 插着数据线时会出现两个长得一模一样的口，但只有一个后面真的挂着键盘 ——
// 调用方必须逐个握手，谁回包用谁，不能拿第一个。
func VendorInterfaces() ([]Interface, error) {
	all, err := Enumerate()
	if err != nil {
		return nil, err
	}
	var out []Interface
	for _, it := range all {
		if it.VID == VID && it.IsVendor() {
			out = append(out, it)
		}
	}
	return out, nil
}
