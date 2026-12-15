//go:build !darwin

package sys

import "errors"

// KnobKey 是旋钮的一个动作。
type KnobKey int

const (
	KnobPrev  KnobKey = iota + 1 // 左转（逆时针）
	KnobNext                     // 右转（顺时针）
	KnobPress                    // 按下
)

// StartKnobKeys 目前只在 macOS 上实现。
func StartKnobKeys(func(KnobKey), func(error)) error {
	return errors.New("sys: 旋钮热键目前只支持 macOS")
}

// ActivateApp 目前只在 macOS 上实现。
func ActivateApp(string) (bool, error) { return false, errors.New("sys: 只支持 macOS") }
