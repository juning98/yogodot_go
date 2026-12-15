package main

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/wednesque/yogod/internal/device"
	"github.com/wednesque/yogod/internal/proto"
	"github.com/wednesque/yogod/internal/store"
)

// dotOnly 报告是否开着「只控制点阵屏」（背光归键盘自己）。
func (a *app) dotOnly() bool {
	c := a.st.Snapshot()
	return c.KBEffect != nil && *c.KBEffect == device.EffectKeyboardOwn
}

func (a *app) hasKeyboardBackup() bool {
	_, err := store.LoadKeyboardBackup(a.dir)
	return err == nil
}

// backupKeyboard 在还没有备份时，把键盘当前配置存一份（config.bak）。
//
// 只在背光不处于逐键推流时存：推流模式是 yogod 自己写进去的，不是用户的设置。
// 备份只写一次，之后绝不覆盖；已有备份时不读设备。
func (a *app) backupKeyboard(ctx context.Context) {
	if a.hasKeyboardBackup() {
		return
	}
	rctx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	cfg, err := a.dev.ReadConfig(rctx)
	if err != nil {
		logf("读键盘配置失败，暂不备份：%v", err)
		return
	}
	if cfg.BLMode() == proto.BLModeStream {
		return
	}
	if err := store.SaveKeyboardBackup(a.dir, cfg[:]); err != nil {
		logf("键盘配置备份失败：%v", err)
	}
}

// ownBacklightFile 存用户最近一次自己的背光（官方 HUB 设的），8 个字节对应 device.BacklightFields。
const ownBacklightFile = "backlight.own"

// loadBacklightRestore 把还原目标交给设备层：优先用户最近一次自己的背光，其次键盘原配置备份。
// 设备层进入「背光归键盘」时看到新的用户灯效，会通过回调让这里存盘。
func (a *app) loadBacklightRestore() {
	path := filepath.Join(a.dir, ownBacklightFile)
	a.dev.OnOwnBacklight(func(p proto.Patch) {
		raw := make([]byte, len(device.BacklightFields))
		for i, off := range device.BacklightFields {
			raw[i] = p[off]
		}
		if err := os.WriteFile(path, raw, 0o644); err != nil {
			logf("保存用户背光失败：%v", err)
		}
	})
	if raw, err := os.ReadFile(path); err == nil && len(raw) == len(device.BacklightFields) && raw[0] != proto.BLModeStream {
		p := proto.Patch{}
		for i, off := range device.BacklightFields {
			p[off] = raw[i]
		}
		a.dev.SetBacklightRestore(p)
		return
	}
	a.loadBacklightFromBackup()
}

// loadBacklightFromBackup 把备份里的背光字段交给设备层：每次进入「只控制点阵屏」
// （包括启动、重连、唤醒）时，若键盘背光还停在逐键推流模式，就在同一个设备
// 事务里把这些字节写回去。背光是用户自己设的其它模式时一个字节都不动。
func (a *app) loadBacklightFromBackup() {
	raw, err := store.LoadKeyboardBackup(a.dir)
	if err != nil {
		if a.dotOnly() {
			logf("没有键盘原配置的备份：如果背光停在 yogod 的推流画面，请在官方 HUB 里重设一次背光")
		}
		return
	}
	if raw[proto.OffBLMode] == proto.BLModeStream {
		return // 备份本身就是推流模式，写回去没有意义
	}
	var cfg proto.Config
	copy(cfg[:], raw)
	a.dev.SetBacklightRestore(device.BacklightOf(cfg))
}
