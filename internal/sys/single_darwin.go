//go:build darwin

package sys

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

// Instance 是单实例锁：用户配置目录里一个文件上的 flock。
//
// 两个实例会抢同一把键盘、各开一个菜单栏图标、互相打断 —— 必须挡住。
// 进程退出（包括崩溃）时内核自动释放 flock，不会留下死锁文件。
type Instance struct {
	f        *os.File
	acquired bool
}

// AcquireSingleInstance 拿一把以 name 命名的锁。
//
// 返回的 Instance 无论 acquired 与否都可以安全 Close。
func AcquireSingleInstance(name string) (*Instance, error) {
	if name == "" {
		return nil, errors.New("sys: 单实例锁名字不能为空")
	}
	// 放 ~/Library/Application Support/<name>/ 而不是 $TMPDIR：系统每天清理
	// $TMPDIR 里三天没访问的文件（flock 不更新访问时间），锁文件会被删掉，
	// 之后再启动的实例就拿到一把新锁，两个实例同时抢键盘。
	base, err := os.UserConfigDir()
	if err != nil || base == "" {
		base = os.TempDir()
	}
	dir := filepath.Join(base, name)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("sys: 建锁目录失败: %w", err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "instance.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("sys: 打开锁文件失败: %w", err)
	}
	inst := &Instance{f: f}
	switch err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); {
	case err == nil:
		inst.acquired = true
	case errors.Is(err, syscall.EWOULDBLOCK):
		// 已有实例在跑
	default:
		f.Close()
		return nil, fmt.Errorf("sys: 加锁失败: %w", err)
	}
	return inst, nil
}

// Acquired 报告是否拿到了锁（false 表示已有一个实例在跑）。
func (i *Instance) Acquired() bool { return i != nil && i.acquired }

// Close 释放锁。
func (i *Instance) Close() {
	if i != nil && i.f != nil {
		i.f.Close()
		i.f = nil
	}
}

// Job 在 macOS 上什么都不做：yogod 不起子进程，没有需要随宿主清理的东西。
type Job struct{}

// NewJob 返回一个空 Job，保持与 Windows 相同的调用方式。
func NewJob() (*Job, error) { return &Job{}, nil }

// Assign 什么都不做。
func (j *Job) Assign() error { return nil }

// AssignPID 什么都不做。
func (j *Job) AssignPID(*os.Process) error { return nil }

// Close 什么都不做。
func (j *Job) Close() {}
