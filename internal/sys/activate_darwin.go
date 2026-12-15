//go:build darwin

package sys

/*
#cgo LDFLAGS: -framework Cocoa
#include <stdlib.h>
#include "activate_darwin.h"
*/
import "C"

import (
	"fmt"
	"unsafe"
)

// ActivateApp 把正在运行的应用连同全部窗口切到前台（窗口在别的桌面或全屏空间时一并切过去）。
//
// 直接调 NSRunningApplication，而不是执行 `open -b`：yogod 作为登录项在后台运行，
// 真机实测 `open -b` 会让应用变成「前台」，窗口却留在别的桌面不出来。
// 应用没在运行时返回 false（调用方自己决定要不要启动它）。
func ActivateApp(bundleID string) (bool, error) {
	cs := C.CString(bundleID)
	defer C.free(unsafe.Pointer(cs))
	switch C.yogod_activate_app(cs) {
	case 1:
		return true, nil
	case 0:
		return false, nil
	default:
		return false, fmt.Errorf("sys: 系统拒绝激活 %s", bundleID)
	}
}
