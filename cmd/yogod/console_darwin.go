package main

import (
	"os"
	"syscall"
	"unsafe"
)

// attachConsole 在 macOS 上只回答"stderr 是不是终端"。
//
// 从终端敲的子命令输出本来就接在终端上；登录项（LaunchAgent）启动的
// serve 没有终端，stderr 被 launchd 丢掉 —— 这时返回 false，让 main 在
// 启动失败时弹系统提示框，而不是悄无声息地退出。
func attachConsole() bool {
	var t syscall.Termios
	_, _, errno := syscall.Syscall(syscall.SYS_IOCTL, os.Stderr.Fd(),
		uintptr(syscall.TIOCGETA), uintptr(unsafe.Pointer(&t)))
	return errno == 0
}
