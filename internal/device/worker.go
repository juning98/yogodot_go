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
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return nil
	}
	err := command(c, context.Background(), c.close)
	c.stopOnce.Do(func() { close(c.workStop) })
	return err
}

func (c *Controller) Reopen(ctx context.Context) error {
	return command(c, ctx, func() error { return c.reopen(ctx) })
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
		previous := c.appliedMode
		debugf("应用模式 %+v（之前 %+v）", m, previous)
		c.appliedMode = nil // 写到一半失败后，旧模式也不能继续当作已确认状态。
		configChanged := previous == nil || !maps.Equal(previous.Patch(), m.Patch())
		if previous == nil {
			if err := c.endDotSync(ctx); err != nil {
				return err
			}
		}
		if configChanged {
			patch := m.Patch()
			if _, err := c.patchConfig(ctx, patch); err != nil {
				return err
			}
			// 提交后固件要一会儿才生效（真机实测立刻回读常是旧值）：稍等重读几次
			cfg, err := c.readConfigApplied(ctx, patch)
			if err != nil {
				return err
			}
			for off, want := range patch {
				if cfg[off] != want {
					return fmt.Errorf("device: 配置尚未生效（offset %d）", off)
				}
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
		// 黑帧临时接管固件背光；恢复固件效果只退出逐键推流，不改共享配置。
		if m.Keys && m.Effect >= 0 && !configChanged && !previous.Keys {
			if _, err := c.transact(ctx, proto.New(proto.CmdEndSyncLED, 0, nil), false); err != nil {
				return err
			}
		}
		// 刚把背光交还给键盘（含启动、重连、唤醒后第一次应用）：
		// 背光还停在逐键推流模式（yogod 自己留下的）时，用备份把背光字段写回去；
		// 没有备份就退出推流一次，键盘回到自己配置里的灯效。之后就再不碰背光。
		// 背光是用户自己的（官方 HUB 设的）就记下来，以后要还原就还原成它，
		// 而不是更早的备份。
		if m.KeysOwn && (previous == nil || !previous.KeysOwn) {
			cfg, err := c.readConfig(ctx)
			if err != nil {
				return err
			}
			// 「结束逐键推流」（cmd 47）会让固件切回它记住的推流前灯效 —— 即使现在根本
			// 没在推流（真机实测：HUB 设的灯效 2 被切回 4）。所以只在背光确实停在推流
			// 模式时才发；是用户自己的灯效就一个包都不发，只记下来作为以后还原的目标。
			// 上一次还原没确认完时，读到的灯效可能是 cmd 47 切出来的，不能记成用户的。
			if cfg.BLMode() == proto.BLModeStream {
				c.blRestorePending = true
			} else if !c.blRestorePending {
				c.rememberOwnBacklight(BacklightOf(cfg))
			}
			if c.blRestorePending {
				c.tryRestoreBacklight(ctx, cfg)
			}
		}
		if !m.KeysOwn {
			// 背光又归 yogod 管了：没完成的还原作废
			c.blRestorePending = false
			c.setRestoreNote("")
		}
		c.appliedMode = &m
		return nil
	})
}

// tryRestoreBacklight 把停在逐键推流的背光交还键盘，并回读确认。成败和点阵分开：
// 失败时点阵照常（模式照样记成已应用），状态里说明原因，下次对账（Reconcile）再试。
// cfg 是刚读到的配置。只在 blRestorePending 时调用。
func (c *Controller) tryRestoreBacklight(ctx context.Context, cfg proto.Config) {
	if err := c.restoreBacklight(ctx, cfg); err != nil {
		debugf("背光还原没完成：%v", err)
		c.setRestoreNote("背光还原没完成，稍后自动重试：" + err.Error())
		return
	}
	c.blRestorePending = false
	c.setRestoreNote("")
}

// restoreBacklight 有还原目标就写回目标，没有就结束推流；然后回读确认。
// 背光已经离开推流模式（上一次的 cmd 47 生效了）就不再发 cmd 47，直接写还原值。
func (c *Controller) restoreBacklight(ctx context.Context, cfg proto.Config) error {
	restore := c.backlightRestore()
	streaming := cfg.BLMode() == proto.BLModeStream
	switch {
	case len(restore) > 0:
		// 背光段有变化且还在推流时，writePatch 会先结束推流并等它生效，再写还原值
		if _, err := c.writePatch(ctx, restore, streaming); err != nil {
			return err
		}
	case streaming:
		if err := c.endKeySync(ctx); err != nil {
			return err
		}
	}
	return c.confirmBacklightRestored(ctx, restore)
}

func (c *Controller) setRestoreNote(s string) {
	c.mu.Lock()
	c.restoreNote = s
	c.mu.Unlock()
}

// confirmBacklightRestored 回读配置，确认背光已经离开逐键推流模式；有还原目标时
// 还要每个字段都等于目标。固件切换是异步的，最多读 4 次、间隔 150ms。
func (c *Controller) confirmBacklightRestored(ctx context.Context, restore proto.Patch) error {
	cfg, err := c.readConfigApplied(ctx, restore)
	if err != nil {
		return err
	}
	for attempt := 0; cfg.BLMode() == proto.BLModeStream && attempt < 3; attempt++ {
		select {
		case <-time.After(150 * time.Millisecond):
		case <-ctx.Done():
			return ctx.Err()
		}
		if cfg, err = c.readConfig(ctx); err != nil {
			return err
		}
	}
	if cfg.BLMode() == proto.BLModeStream {
		return fmt.Errorf("device: 背光恢复没生效：仍在逐键推流模式")
	}
	for off, want := range restore {
		if cfg[off] != want {
			return fmt.Errorf("device: 背光恢复没生效：字段 %d 回读 %d，应为 %d", off, cfg[off], want)
		}
	}
	return nil
}

// SetBacklightRestore 设置「背光归键盘自己」时用来还原背光的字段（来自键盘原配置备份，
// 或上一次记下的用户灯效）。只在键盘背光停在逐键推流模式时才写，见 ApplyMode。
func (c *Controller) SetBacklightRestore(p proto.Patch) {
	c.mu.Lock()
	c.restoreBL = maps.Clone(p)
	c.mu.Unlock()
}

// OnOwnBacklight 设置一个回调：进入「背光归键盘」时看到用户自己的灯效，就交给它
// （yogod 把它存盘，重启后还原的也是用户最近在 HUB 里设的灯）。
func (c *Controller) OnOwnBacklight(f func(proto.Patch)) {
	c.mu.Lock()
	c.onOwnBL = f
	c.mu.Unlock()
}

func (c *Controller) rememberOwnBacklight(p proto.Patch) {
	c.mu.Lock()
	changed := !maps.Equal(c.restoreBL, p)
	c.restoreBL = maps.Clone(p)
	f := c.onOwnBL
	c.mu.Unlock()
	if changed && f != nil {
		f(maps.Clone(p))
	}
}

// readConfigApplied 读配置，直到 patch 的字段都生效或重试用完（提交后固件要一会儿才生效）。
func (c *Controller) readConfigApplied(ctx context.Context, patch proto.Patch) (proto.Config, error) {
	var cfg proto.Config
	var err error
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(150 * time.Millisecond):
			case <-ctx.Done():
				return cfg, ctx.Err()
			}
		}
		if cfg, err = c.readConfig(ctx); err != nil {
			return cfg, err
		}
		applied := true
		for off, want := range patch {
			if cfg[off] != want {
				applied = false
				break
			}
		}
		if applied {
			return cfg, nil
		}
	}
	return cfg, nil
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
		cfg, err := c.readConfig(ctx)
		if err != nil {
			return err
		}
		for off, want := range c.appliedMode.Patch() {
			if cfg[off] != want {
				c.appliedMode = nil
				c.generation.Add(1)
				return nil
			}
		}
		// 上次背光还原没确认完：在对账时再试（日常对账本身只看点阵字段）
		if c.blRestorePending && c.appliedMode.KeysOwn {
			c.tryRestoreBacklight(ctx, cfg)
		}
		return nil
	})
}

// ResetOutput 在设备重新应答时使模式和成功帧基线失效。
func (c *Controller) ResetOutput(ctx context.Context) error {
	return command(c, ctx, func() error { c.appliedMode = nil; c.generation.Add(1); return nil })
}
