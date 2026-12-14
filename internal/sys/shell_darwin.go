//go:build darwin

package sys

import (
	"bytes"
	"encoding/xml"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
)

// ErrNoTray 表示菜单栏图标建不起来（不在主线程、没有图形会话）。
var ErrNoTray = errors.New("sys: 菜单栏图标创建失败")

// OpenBrowser 用系统默认浏览器打开一个 URL。
func OpenBrowser(url string) error {
	// open 交给 LaunchServices 后立刻返回；用 Run 等它退出，不留僵尸进程
	return exec.Command("open", url).Run()
}

// Alert 弹一个系统提示框。只在没有终端可说的启动失败路径上用。
func Alert(title, text string) {
	// 文案走 argv 传给 AppleScript，不拼进脚本，免得引号把脚本弄坏
	_ = exec.Command("osascript",
		"-e", "on run argv",
		"-e", "display alert (item 1 of argv) message (item 2 of argv) as critical",
		"-e", "end run",
		title, text).Run()
}

// launchAgentLabel 是登录项（LaunchAgent）的标识。
const launchAgentLabel = "io.github.yogod"

// LaunchAgentPath 返回开机自启 plist 的路径。
func LaunchAgentPath() string {
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return ""
	}
	return filepath.Join(home, "Library", "LaunchAgents", launchAgentLabel+".plist")
}

// AutostartEnabled 报告是否已开启登录自启。
func AutostartEnabled() bool {
	p := LaunchAgentPath()
	if p == "" {
		return false
	}
	_, err := os.Stat(p)
	return err == nil
}

// SetAutostart 开/关登录自启。
//
// 只写/删 ~/Library/LaunchAgents 下的 plist，下次登录生效 —— 和 Windows 的
// 启动文件夹快捷方式一样。这里不调 launchctl：现在就加载会再起一个实例，
// 现在就卸载会把正在跑的这个杀掉。
func SetAutostart(on bool) error {
	p := LaunchAgentPath()
	if p == "" {
		return fmt.Errorf("sys: 找不到用户目录")
	}
	if !on {
		err := os.Remove(p)
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if resolved, err := filepath.EvalSymlinks(exe); err == nil {
		exe = resolved
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	return os.WriteFile(p, launchAgentPlist(exe), 0o644)
}

func launchAgentPlist(exe string) []byte {
	esc := func(s string) string {
		var b bytes.Buffer
		_ = xml.EscapeText(&b, []byte(s))
		return b.String()
	}
	// 登录时不弹控制台页面：常驻在菜单栏，要用时从菜单栏打开
	return []byte(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
	<key>Label</key>
	<string>` + launchAgentLabel + `</string>
	<key>ProgramArguments</key>
	<array>
		<string>` + esc(exe) + `</string>
		<string>serve</string>
		<string>-no-console</string>
	</array>
	<key>RunAtLoad</key>
	<true/>
	<key>ProcessType</key>
	<string>Interactive</string>
</dict>
</plist>
`)
}
