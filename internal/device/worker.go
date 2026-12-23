package device

import (
	"context"
	"fmt"
	"maps"
	"time"

	"github.com/wednesque/yogod/internal/color"
	"github.com/wednesque/yogod/internal/frame"
	"github.com/wednesque/yogod/internal/proto"
)

// Mode 描述两路输出的目标模式。关闭时写一次黑帧，随后停止该路刷新。
// Effect=-1 表示软件键盘配色；其它值是固件效果号。
// KeysOwn 表示背光完全归键盘自己（见 EffectKeyboardOwn）：此时 Keys 恒为 false，
// 但不写黑帧、不写背光配置。
type Mode struct {
	Matrix     bool
	Keys       bool
	KeysOwn    bool
	Effect     int
	Light      color.RGB
	Brightness byte
}

func (m Mode) Patch() proto.Patch {
	p := proto.Patch{}
	// 日常开关保留底层模式。固件提交配置会重启两路灯效，不能用来独立开关。
	p[proto.OffTFTOnOff] = 0
	p[proto.OffDotMode] = proto.DotModeCustom
	p[proto.OffDotBright] = 90
	p[proto.OffDotSpeed] = 3
	if m.KeysOwn {
		// 背光字段一个都不碰：配置读改写时原样保留用户在 HUB 里设的灯效
		return p
	}
	p[proto.OffBLMode], p[proto.OffBLBright] = proto.BLModeStream, 90
	p[proto.OffBLColorful] = 0
	if m.Effect >= 0 {
		p[proto.OffBLBright] = m.Brightness
		p[proto.OffBLMode] = byte(m.Effect)
		p[proto.OffBLR], p[proto.OffBLG], p[proto.OffBLB] = m.Light[0], m.Light[1], m.Light[2]
		if eff, ok := EffectByID(m.Effect); ok && eff.Colorful {
			p[proto.OffBLColorful] = 1
		}
	}
	return p
}

// call 把完整操作交给唯一设备工作循环，包括配置读改写、整帧分包、
// 电量查询和重连。调用者取消等待后，结果仍可安全投递到私有单槽通道。
func call[T any](c *Controller, ctx context.Context, fn func() (T, error)) (T, error) {
	var zero T
	c.workOnce.Do(func() {
		c.work = make(chan func(), 16)
		c.workStop = make(chan struct{})
		go func() {
			for {
				select {
				case <-c.workStop:
					return
				case work := <-c.work:
					work()
				}
			}
		}()
	})
	type result struct {
		value T
		err   error
	}
	done := make(chan result, 1)
	job := func() {
		if err := ctx.Err(); err != nil {
			done <- result{zero, err}
			return
		}
		v, err := fn()
		done <- result{v, err}
	}
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-c.workStop:
		return zero, ErrNotConnected
	case c.work <- job:
	}
	select {
	case <-ctx.Done():
		return zero, ctx.Err()
	case <-c.workStop:
		return zero, ErrNotConnected
	case r := <-done:
		return r.value, r.err
	}
}

func command(c *Controller, ctx context.Context, fn func() error) error {
	_, err := call(c, ctx, func() (struct{}, error) { return struct{}{}, fn() })
	return err
}

func (c *Controller) Close() error {
	c.stopOnce.Do(func() {
		_ = command(c, context.Background(), c.close)
		close(c.workStop)
	})
	return nil
}

func (c *Controller) Reopen(ctx context.Context) error {
	return command(c, ctx, func() error { return c.reopen(ctx) })
}

// Probe 只用于链路异常。唤醒必须由有效的配置应答确认，电量回包不能代替。
func (c *Controller) Probe(ctx context.Context) error {
	return command(c, ctx, func() error {
		if c.Shared() {
			return ErrShared
		}
		if !c.ping(ctx) {
			return ErrNotConnected
		}
		return nil
	})
}

func (c *Controller) Generation() uint64 { return c.generation.Load() }

func (c *Controller) ReadConfig(ctx context.Context) (proto.Config, error) {
	return call(c, ctx, func() (proto.Config, error) { return c.readConfig(ctx) })
}

func (c *Controller) WriteConfig(ctx context.Context, cfg proto.Config) error {
	return command(c, ctx, func() error { c.appliedMode = nil; c.generation.Add(1); return c.writeConfig(ctx, cfg) })
}

func (c *Controller) PatchConfig(ctx context.Context, p proto.Patch) (proto.Config, error) {
	return call(c, ctx, func() (proto.Config, error) { c.appliedMode = nil; c.generation.Add(1); return c.patchConfig(ctx, p) })
}

func (c *Controller) Power(ctx context.Context, force bool) (*Power, error) {
	return call(c, ctx, func() (*Power, error) { return c.powerInfo(ctx, force) })
}

func (c *Controller) EndDotSync(ctx context.Context) error {
	return command(c, ctx, func() error { c.appliedMode = nil; c.generation.Add(1); return c.endDotSync(ctx) })
}

// ApplyMode 只有模式变化、重连或实读发现配置漂移时才操作设备配置。
func (c *Controller) ApplyMode(ctx context.Context, m Mode) error {
	return command(c, ctx, func() error {
		if c.appliedMode != nil && *c.appliedMode == m {
			return nil
		}
		if !m.KeysOwn {
			if c.blRestorePending {
				c.uncertain = true
			}
			c.blRestorePending = false
			c.setRestoreNote("")
		}
		previous := c.appliedMode
		debugf("应用模式 %+v（之前 %+v）", m, previous)
		c.appliedMode = nil // 写到一半失败后，旧模式也不能继续当作已确认状态。
		configChanged := previous == nil || !maps.Equal(previous.Patch(), m.Patch())
		if previous == nil {
			if err := c.endDotSync(ctx); err != nil {
				return err
			}
		}
		var cfg proto.Config
		var revision configRevision
		if configChanged {
			revision = c.revision()
			var err error
			cfg, err = c.patchConfig(ctx, m.Patch())
			if err != nil {
				return err
			}
		}
		// 黑帧临时接管固件背光。部分固件执行 47 后切到模式 4，
		// 即使黑帧之前选的是 3。先确认实际模式，漂移时仅修正背光。
		if !configChanged && !previous.Keys && m.Keys && !m.KeysOwn && m.Effect >= 0 {
			r := c.revision()
			if err := c.endKeySync(ctx); err != nil {
				return err
			}
			current, err := c.readConfig(ctx)
			if err != nil {
				return err
			}
			target := BacklightOf(current.Patch(m.Patch()))
			got, err := c.commitPatch(ctx, current, r, target)
			if err != nil {
				return err
			}
			if got != current {
				configChanged = true
				c.generation.Add(1) // 整包提交会重置点阵，需要重放静态画面。
			}
		}
		// 同一事务内熄灯。只在开关边沿或配置被重新应用后写一次，关闭期间零推帧。
		if !m.Matrix && (configChanged || previous.Matrix) {
			if err := c.writeMatrix(ctx, frame.Matrix{}); err != nil {
				return err
			}
		}
		if !m.Keys && !m.KeysOwn && (configChanged || previous.Keys) {
			if err := c.writeKeys(ctx, frame.Keys{}); err != nil {
				return err
			}
		}
		if m.KeysOwn && (previous == nil || !previous.KeysOwn) {
			c.manageBacklight(ctx, cfg, revision)
		}
		if !m.KeysOwn && c.uncertain && configChanged && c.checkRevision(revision) == nil {
			// 只有新模式已实读确认才结束旧标记；退出独占时绝不补写旧值。
			if err := c.markPending(false); err != nil {
				return err
			}
			c.interim = nil
			c.uncertain = false
		}
		c.appliedMode = &m
		return nil
	})
}

const uncertainBacklight = "背光来源无法确认，已保留设备现值，请在官方 HUB 确认灯效"

// OnInitialConfig 在启动时注册。首次可用的正常快照落盘后才允许接管，
// 包括服务启动时键盘睡眠、随后才唤醒的情况。
func (c *Controller) OnInitialConfig(f func(proto.Config) error) { c.initialConfig = f }

// SetBacklightPersistence 在启动时安装持久化回调。中断标记独立于两份备份，
// 即使 cmd 47 生效后立即退出，重启也不能把固件的临时灯效当作用户选择。
func (c *Controller) SetBacklightPersistence(interrupted bool, mark func(bool) error, save func(proto.Patch) error) {
	c.uncertain, c.markRestore, c.saveOwn = interrupted, mark, save
}

func (c *Controller) markPending(active bool) error {
	if c.markRestore == nil {
		return nil
	}
	return c.markRestore(active)
}

func (c *Controller) manageBacklight(ctx context.Context, cfg proto.Config, r configRevision) {
	if c.checkRevision(r) != nil {
		return
	}
	current := BacklightOf(cfg)
	// 实读的设备现值必须能归属到这一次退出推流，写入来源不明时停止重试。
	changed := cfg.BLMode() != proto.BLModeStream && !maps.Equal(current, c.interim) && !maps.Equal(current, c.backlightRestore())
	if c.blRestorePending && (r.writes != c.restoreRevision || changed) {
		c.blRestorePending = false
		c.uncertain = true
	}
	if c.uncertain {
		// 只有明确的外部写入、灯效不同于已观测的临时值、且两次读数一致时才认领。
		// 读配置本身不代表用户改灯。断线或崩溃后没有可靠对照，保留现值。
		if len(c.backlightRestore()) == 0 && r.writes == c.restoreRevision && maps.Equal(current, c.interim) && c.Status().RestoreNote == "" {
			return
		}
		if cfg.BLMode() == proto.BLModeStream || r.writes == c.restoreRevision || c.interim == nil || maps.Equal(c.interim, current) {
			c.setRestoreNote(uncertainBacklight)
			if c.interim == nil {
				c.interim = current
				c.restoreRevision = r.writes
			}
			return
		}
		again, err := c.readConfig(ctx)
		if err != nil || c.checkRevision(r) != nil || !maps.Equal(BacklightOf(again), current) {
			c.setRestoreNote(uncertainBacklight)
			return
		}
	}
	if !c.blRestorePending && cfg.BLMode() != proto.BLModeStream {
		if err := c.rememberOwnBacklight(current); err != nil {
			c.setRestoreNote("保存用户背光失败，保留设备现值：" + err.Error())
			return
		}
		if c.uncertain {
			if err := c.markPending(false); err != nil {
				c.setRestoreNote(err.Error())
				return
			}
			c.uncertain = false
		}
		c.interim = nil
		c.setRestoreNote("")
		return
	}
	if !c.blRestorePending {
		c.blRestorePending = true
		c.restoreRevision = r.writes
	}
	c.tryRestoreBacklight(ctx, r)
}

// 还原失败不阻塞点阵。只允许原链路上同一次还原重试，模式重放不代表新的授权。
func (c *Controller) tryRestoreBacklight(ctx context.Context, r configRevision) {
	if err := c.restoreBacklight(ctx, r); err != nil {
		debugf("背光还原没完成：%v", err)
		c.setRestoreNote("背光还原没完成，稍后自动重试：" + err.Error())
		return
	}
	c.blRestorePending = false
	c.setRestoreNote("")
}

func (c *Controller) restoreBacklight(ctx context.Context, r configRevision) error {
	restore := c.backlightRestore()
	cfg, err := c.readConfig(ctx)
	if err != nil {
		return err
	}
	if err = c.checkRevision(r); err != nil {
		return err
	}
	if cfg.BLMode() == proto.BLModeStream {
		if err = c.markPending(true); err != nil {
			return fmt.Errorf("无法保存还原标记：%w", err)
		}
		if err = c.checkRevision(r); err != nil {
			return err
		}
		endErr := c.endKeySync(ctx)
		// 回包丢失也要记下此时实读的灯效，不能在下一轮把它当作用户刚设的。
		if err = c.checkRevision(r); err != nil {
			return err
		}
		cfg, err = c.readConfig(ctx)
		if err != nil {
			return err
		}
		if err = c.checkRevision(r); err != nil {
			return err
		}
		if cfg.BLMode() != proto.BLModeStream {
			c.interim = BacklightOf(cfg)
		}
		if endErr != nil {
			return endErr
		}
	} else if !maps.Equal(c.interim, BacklightOf(cfg)) && !maps.Equal(restore, BacklightOf(cfg)) {
		c.blRestorePending = false
		c.uncertain = true
		return fmt.Errorf("%s", uncertainBacklight)
	}
	if len(restore) > 0 {
		if _, err = c.commitPatch(ctx, cfg, r, restore); err != nil {
			return fmt.Errorf("背光恢复没生效：%w", err)
		}
		if err = c.markPending(false); err != nil {
			return err
		}
		c.interim = nil
		return nil
	}
	for i := 0; cfg.BLMode() == proto.BLModeStream && i < 3; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(endKeySyncSettle):
		}
		cfg, err = c.readConfig(ctx)
		if err != nil {
			return err
		}
		if err = c.checkRevision(r); err != nil {
			return err
		}
	}
	if cfg.BLMode() == proto.BLModeStream {
		return fmt.Errorf("背光恢复没生效：仍在逐键推流模式")
	}
	// 无目标时固件自行选择了灯效。确认退出即可，后续重放仍不能持久化该值。
	c.interim = BacklightOf(cfg)
	c.uncertain = true
	return nil
}

func (c *Controller) setRestoreNote(s string) {
	c.mu.Lock()
	c.restoreNote = s
	c.mu.Unlock()
}

// SetBacklightRestore 设置「背光归键盘自己」时用来还原背光的字段（来自键盘原配置备份，
// 或上一次记下的用户灯效）。只在键盘背光停在逐键推流模式时才写，见 ApplyMode。
func (c *Controller) SetBacklightRestore(p proto.Patch) {
	c.mu.Lock()
	c.restoreBL = nil
	if mode, ok := p[proto.OffBLMode]; ok && mode != proto.BLModeStream {
		c.restoreBL = proto.Patch{}
		for _, off := range BacklightFields {
			if v, ok := p[off]; ok {
				c.restoreBL[off] = v
			}
		}
	}
	c.mu.Unlock()
}

// OnOwnBacklight 设置一个回调：进入「背光归键盘」时看到用户自己的灯效，就交给它
// （yogod 把它存盘，重启后还原的也是用户最近在 HUB 里设的灯）。
func (c *Controller) OnOwnBacklight(f func(proto.Patch)) {
	c.mu.Lock()
	c.onOwnBL = f
	c.mu.Unlock()
}

func (c *Controller) rememberOwnBacklight(p proto.Patch) error {
	c.mu.Lock()
	changed := !maps.Equal(c.restoreBL, p)
	f := c.onOwnBL
	c.mu.Unlock()
	if !changed && !c.saveRetry {
		return nil
	}
	// 保存失败也不能在本次运行中回退到更旧的灯效。下一次对账继续尝试落盘。
	c.SetBacklightRestore(p)
	if c.saveOwn != nil {
		if err := c.saveOwn(p); err != nil {
			c.saveRetry = true
			return err
		}
		c.saveRetry = false
	}
	if f != nil {
		f(maps.Clone(p))
	}
	return nil
}

func (c *Controller) backlightRestore() proto.Patch {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.restoreBL
}

func (c *Controller) SendMatrix(ctx context.Context, m frame.Matrix) error {
	return command(c, ctx, func() error { return c.writeMatrix(ctx, m) })
}

func (c *Controller) SendKeys(ctx context.Context, k frame.Keys) error {
	return command(c, ctx, func() error { return c.writeKeys(ctx, k) })
}

// Reconcile 保留实际读配置的慢速检查，不使用帧计数推断链路健康。
func (c *Controller) Reconcile(ctx context.Context) error {
	return command(c, ctx, func() error {
		if c.appliedMode == nil {
			return nil
		}
		cfg, r, err := c.freshConfig(ctx)
		if err != nil {
			return err
		}
		debugf("对账已回读 %d 字节配置", len(cfg))
		for off, want := range c.appliedMode.Patch() {
			if cfg[off] != want {
				c.appliedMode = nil
				c.generation.Add(1)
				return nil
			}
		}
		// 上次背光还原没确认完：在对账时再试（日常对账本身只看点阵字段）
		if c.appliedMode.KeysOwn {
			c.manageBacklight(ctx, cfg, r)
		}
		return nil
	})
}

// ResetOutput 在设备重新应答时使模式和成功帧基线失效。
func (c *Controller) ResetOutput(ctx context.Context) error {
	return command(c, ctx, func() error { c.appliedMode = nil; c.generation.Add(1); return nil })
}
