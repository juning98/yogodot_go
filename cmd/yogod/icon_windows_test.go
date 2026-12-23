package main

import (
	"bytes"
	"os"
	"path/filepath"
	"syscall"
	"testing"
	"unsafe"
)

func TestTrayIconUpgrade(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "yogod.ico")
	if err := os.WriteFile(path, []byte("old icon"), 0600); err != nil {
		t.Fatal(err)
	}
	if ensureIcon(dir) != path {
		t.Fatal("old tray icon not replaced")
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Equal(got, yogoICO) {
		t.Fatal("wrong embedded icon")
	}
	// 使用托盘同一个加载接口，覆盖不同缩放比例下的常用尺寸。
	user := syscall.NewLazyDLL("user32.dll")
	load := user.NewProc("LoadImageW")
	destroy := user.NewProc("DestroyIcon")
	name, err := syscall.UTF16PtrFromString(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []uintptr{0, 16, 20, 24, 32, 48, 256} {
		const imageIcon, loadFromFile, defaultSize = 1, 0x10, 0x40
		h, _, err := load.Call(0, uintptr(unsafe.Pointer(name)), imageIcon, n, n, loadFromFile|defaultSize)
		if h == 0 {
			t.Fatalf("LoadImageW size=%d: %v", n, err)
		}
		destroy.Call(h)
	}
}
