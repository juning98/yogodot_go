//go:build !darwin && !windows

package sys

import "errors"

// StartKnobKeys 只在 macOS 和 Windows 上实现。
func StartKnobKeys(func(KnobKey), func(error)) error {
	return errors.New("sys: 旋钮热键只支持 macOS 和 Windows")
}

// ActivateApp 只在 macOS 和 Windows 上实现。
func ActivateApp(App) (bool, error) { return false, errors.New("sys: 只支持 macOS 和 Windows") }

// LaunchApp 只在 macOS 和 Windows 上实现。
func LaunchApp(App) error { return errors.New("sys: 只支持 macOS 和 Windows") }
