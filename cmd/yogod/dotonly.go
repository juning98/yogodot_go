package main

import (
	"context"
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

// backlightFields 是配置区里属于背光的字节（模式、亮度、速度、彩色、方向、颜色）。
var backlightFields = []int{
	proto.OffBLMode, proto.OffBLBright, proto.OffBLSpeed, proto.OffBLColorful,
	proto.OffBLColorful + 1, proto.OffBLR, proto.OffBLG, proto.OffBLB,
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

// loadBacklightRestore 把备份里的背光字段交给设备层：每次进入「只控制点阵屏」
// （包括启动、重连、唤醒）时，若键盘背光还停在逐键推流模式，就在同一个设备
// 事务里把这些字节写回去。背光是用户自己设的其它模式时一个字节都不动。
func (a *app) loadBacklightRestore() {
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
	patch := proto.Patch{}
	for _, off := range backlightFields {
		patch[off] = raw[off]
	}
	a.dev.SetBacklightRestore(patch)
}
