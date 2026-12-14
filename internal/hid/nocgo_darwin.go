//go:build darwin && !cgo

package hid

// macOS 版通过 cgo 调 IOKit / Cocoa。交叉编译时 cgo 默认关闭，这里让报错直接说明原因，
// 而不是一串 "undefined"。用 CGO_ENABLED=1 构建（需要 Xcode 命令行工具）。
var _ = macOS_build_requires_CGO_ENABLED_1
