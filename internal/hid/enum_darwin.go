//go:build darwin

// macOS 实现：IOKit 的 IOHIDDevice。不独占设备，厂商口（FF60）不需要「输入监控」授权。
package hid

/*
#cgo LDFLAGS: -framework IOKit -framework CoreFoundation
#include "hid_darwin.h"
*/
import "C"

import (
	"fmt"
	"strconv"
	"strings"
	"unsafe"
)

// pathPrefix 是 macOS 设备路径的前缀，后面跟 IORegistry 条目 ID（与 hidapi 的写法一致）。
const pathPrefix = "DevSrvsID:"

// Enumerate 列出系统里所有 HID 接口。
func Enumerate() ([]Interface, error) {
	capacity := 128
	for {
		buf := make([]C.yogod_hid_info, capacity)
		n := int(C.yogod_hid_enumerate(&buf[0], C.int(capacity)))
		if n < 0 {
			return nil, fmt.Errorf("hid: IOServiceGetMatchingServices 失败")
		}
		if n > capacity {
			// 枚举过程中设备变多了：按真实数量重来一遍
			capacity = n + 16
			continue
		}
		out := make([]Interface, 0, n)
		for _, d := range buf[:n] {
			out = append(out, describe(d))
		}
		return out, nil
	}
}

func describe(d C.yogod_hid_info) Interface {
	it := Interface{
		Path:      pathPrefix + strconv.FormatUint(uint64(d.entry_id), 10),
		VID:       uint16(d.vid),
		PID:       uint16(d.pid),
		UsagePage: uint16(d.usage_page),
		Usage:     uint16(d.usage),
		Product:   C.GoString((*C.char)(unsafe.Pointer(&d.product[0]))),
	}
	// Windows 的 HidP_GetCaps 报的长度总含 report id 字节；IOKit 只在接口
	// 真用 report id 时才含。统一成含的那种，厂商口因此是 33 字节一包。
	extra := 1
	if d.report_ids != 0 {
		extra = 0
	}
	if d.max_in > 0 {
		it.RxLen = int(d.max_in) + extra
	}
	if d.max_out > 0 {
		it.TxLen = int(d.max_out) + extra
	}
	return it
}

// parsePath 从 "DevSrvsID:<id>" 取出注册表条目 ID。
func parsePath(path string) (uint64, error) {
	if !strings.HasPrefix(path, pathPrefix) {
		return 0, fmt.Errorf("hid: 不认识的设备路径 %q", path)
	}
	id, err := strconv.ParseUint(strings.TrimPrefix(path, pathPrefix), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("hid: 不认识的设备路径 %q", path)
	}
	return id, nil
}
