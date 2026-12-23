package main

import (
	"errors"
	"os"
	"path/filepath"

	"github.com/wednesque/yogod/internal/device"
	"github.com/wednesque/yogod/internal/proto"
	"github.com/wednesque/yogod/internal/store"
)

// dotOnly 报告是否开着「只控制点阵屏」（背光归键盘自己）。
func (a *app) dotOnly() bool {
	c := a.st.Snapshot()
	return c.KBEffect != nil && *c.KBEffect == device.EffectKeyboardOwn
}

const (
	ownBacklightFile     = "backlight.own"
	pendingBacklightFile = "backlight.pending"
)

// 仅使用可复核的用户备份。上一次异常中断的恢复由独立标记保护，
// 不能把重启后第一次看到的固件临时值写进原始备份。
func (a *app) loadBacklightRestore() {
	path := filepath.Join(a.dir, ownBacklightFile)
	marker := filepath.Join(a.dir, pendingBacklightFile)
	_, err := os.Stat(marker)
	interrupted := !errors.Is(err, os.ErrNotExist)
	a.dev.SetBacklightPersistence(interrupted, func(active bool) error {
		if active {
			return store.WriteAtomic(marker, []byte{1})
		}
		err := os.Remove(marker)
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return err
	}, func(p proto.Patch) error {
		raw := make([]byte, len(device.BacklightFields))
		for i, off := range device.BacklightFields {
			raw[i] = p[off]
		}
		return store.WriteAtomic(path, raw)
	})
	if !interrupted {
		if _, err := store.LoadKeyboardBackup(a.dir); errors.Is(err, os.ErrNotExist) {
			a.dev.OnInitialConfig(func(cfg proto.Config) error {
				return store.SaveKeyboardBackup(a.dir, cfg[:])
			})
		}
	}
	a.dev.SetBacklightRestore(loadRestoreTarget(a.dir))
}

func loadRestoreTarget(dir string) proto.Patch {
	if raw, err := os.ReadFile(filepath.Join(dir, ownBacklightFile)); err == nil && len(raw) == len(device.BacklightFields) && raw[0] != proto.BLModeStream {
		p := proto.Patch{}
		for i, off := range device.BacklightFields {
			p[off] = raw[i]
		}
		return p
	}
	raw, err := store.LoadKeyboardBackup(dir)
	if err != nil || raw[proto.OffBLMode] == proto.BLModeStream {
		return nil
	}
	var cfg proto.Config
	copy(cfg[:], raw)
	return device.BacklightOf(cfg)
}
