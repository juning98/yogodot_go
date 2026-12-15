package main

import (
	"os"
	"testing"
)

// 登录项启动时 stderr 不是终端：attachConsole 必须返回 false，启动失败才会弹框。
func TestAttachConsoleFalseWithoutTerminal(t *testing.T) {
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	old := os.Stderr
	os.Stderr = w
	defer func() { os.Stderr = old }()
	if attachConsole() {
		t.Fatal("stderr 是管道时不该当作接着终端")
	}
}
