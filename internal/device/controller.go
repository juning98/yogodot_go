// Package device 管理键盘协议与单一设备工作循环。
//
// 分工：
//
//	internal/hid     打开一个口，读字节、写字节（不懂协议）
//	internal/proto   报文长什么样、命令号是什么（纯函数）
//	internal/device  一条命令怎么发、多久发一次、发不出去怎么办（本包）
//	internal/engine  该显示什么（场景、动画、熄屏策略）
package device

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wednesque/yogod/internal/frame"
	"github.com/wednesque/yogod/internal/hid"
	"github.com/wednesque/yogod/internal/proto"
)

// 时序参数。全部来自旧版 kbd.py 的实测值，不是拍脑袋定的。
const (
	// ReplyTimeout 是等一条命令回包的时间。2.4G 转发有延迟，键盘刚醒更慢。
	ReplyTimeout = 900 * time.Millisecond
	// HandshakeEvery 是会话空闲期限：持续通信会续期，空闲超时后重新握手。
	HandshakeEvery = 4 * time.Second
	// PowerEvery 是电量轮询间隔。电量变化慢，没必要频繁占用通道。
	PowerEvery = 30 * time.Second
	// PacketGap 是同一帧内包与包之间的空隙，别把 2.4G 链路的按键上报挤掉。
	PacketGap = 3 * time.Millisecond

	// MinMatrixGap / MinKeysGap 是默认档的帧间隔（点阵 6.25fps / 键灯 10fps）。
	// 它们存在的理由是 2.4G 链路上给按键上报留路 —— 不是省电：
	// 耗电大头是灯一直亮着，跟推帧频率无关。
	// 有线与 2.4G 实测（yogod bench）30fps 键灯都零失败，
	// 更高的档位见 RateTier，用户可在控制台切换。
	MinMatrixGap = 160 * time.Millisecond
	MinKeysGap   = 100 * time.Millisecond
	// ConnectTimeout 是单次打开口的超时。
	ConnectTimeout = 900 * time.Millisecond
)

// ErrNotConnected 表示设备不可用。
var ErrNotConnected = errors.New("device: 未连接")

// ErrNoDevice 表示枚举成功，但当前没有键盘或接收器的厂商口。
var ErrNoDevice = fmt.Errorf("device: 没找到键盘或接收器（VID %04X, FF60/61）", hid.VID)

// ErrShared 表示另一个程序（如官方 HUB）正在读写键盘配置：yogod 暂停发送，
// 免得双方的回包串号 —— 拿错回包再写回配置，会把键盘配置写坏。
// 只有不是自己发的读写配置回包才算「别的程序」，画面和电量的回包不参与判断。
var ErrShared = errors.New("device: 另一个程序（如官方 HUB）正在使用键盘，yogod 暂停发送")

// Debugf 非空时记录每次配置写入和模式应用（yogod 在 YOGO_DEBUG=1 时接上日志）。
var Debugf func(format string, args ...any)

func debugf(format string, args ...any) {
	if Debugf != nil {
		Debugf(format, args...)
	}
}

// SharedBackoff 是看到别的程序的回包后，yogod 暂停发送多久。
const SharedBackoff = 10 * time.Second

// pendingReq 是一条在等回包的请求。读配置必须核对序号、命令、偏移和声明长度：
// 别的程序（官方 HUB）用的也是 1..250 的序号，只认序号会把它的回包当成自己的。
type pendingReq struct {
	ch     chan []byte
	cmd    proto.Cmd
	off    uint16
	length byte
}

// sentReq 记最近发出的请求，用来认出自己迟到的回包（不算别的程序的）。
type sentReq struct {
	seq    byte
	cmd    proto.Cmd
	off    uint16
	length byte
	at     time.Time
}

// RateTier 是用户可选的推帧档位。
//
// 每一档都在真机上用 yogod bench 爬坡验证过（有线与 2.4G 各一遍）。
// 键灯 30fps 传输实测零失败，但 285 包/秒（15+30 双通道）在 2.4G 上
// 已实测会让打字发跳 —— 所以极速收到 15/25，流畅是不跳的日常档。
type RateTier int

const (
	// RateTierDefault 默认档：点阵 6.25fps / 键灯 10fps。
	// 与官方点阵满速流量同一量级，任何链路都稳。
	RateTierDefault RateTier = iota
	// RateTierSmooth 流畅档：点阵 10fps / 键灯 20fps。
	// 顺滑且远低于 2.4G 打字发跳的阈值，日常推荐。
	RateTierSmooth
	// RateTierExtreme 极速档：点阵 15fps / 键灯 25fps。
	// 顶着实用边界跑；2.4G 下若感觉打字发飘就降回流畅或开输入保护。
	RateTierExtreme
)

// Gaps 返回该档位对应的点阵/键灯最小帧间隔。
func (t RateTier) Gaps() (matrix, keys time.Duration) {
	switch t {
	case RateTierSmooth:
		return 100 * time.Millisecond, 50 * time.Millisecond // 10 / 20 fps
	case RateTierExtreme:
		return 67 * time.Millisecond, 40 * time.Millisecond // 15 / 25 fps
	default:
		return MinMatrixGap, MinKeysGap
	}
}

// Power 是电量与供电状态。
//
// json tag 不能省：这个结构会原样进 /api/state，
// 少了 tag 就变成 PascalCase，页面上读到的是 undefined。
type Power struct {
	// Percent 是电量百分比。
	Percent int `json:"percent"`
	// Charging 表示正在充电。
	Charging bool `json:"charging"`
	// Wired 表示当前走的是数据线（不是 2.4G）。
	Wired bool `json:"wired"`
	// Flag 是设备报的原始供电标志，排查用。
	Flag int `json:"flag"`
}

// Status 是对外报告的设备状态（给 API / 日志 / 托盘用）。
type Status struct {
	Connected   bool   `json:"connected"`
	Awake       bool   `json:"awake"`
	Product     string `json:"product"`
	Wired       bool   `json:"wired"`
	Error       string `json:"error"`
	Power       *Power `json:"power"`
	Shared      bool   `json:"shared"`
	LinkError   string `json:"linkError"`
	RestoreNote string `json:"restoreNote"`
}

// Controller 拥有唯一一条到键盘的连接。
//
// 所有导出方法都是并发安全的。
type deviceLink interface {
	Write(context.Context, []byte) error
	Read(context.Context, time.Duration) ([]byte, error)
	Close() error
}

type Controller struct {
	mu   sync.Mutex // 保护短时状态快照；设备事务由工作循环串行执行
	link deviceLink
	dial func(hid.Interface) (deviceLink, hid.Interface, error)
	info hid.Interface
	seq  proto.SeqRing

	pending map[byte]pendingReq
	recent  [64]sentReq // 环形，最近发出的请求
	recentN int
	// sharedUntil 之前有别的程序在和键盘通信：transact 一律不发。
	sharedUntil   time.Time
	traffic       uint64 // 每次外部读写递增，防止暂停过期后续写旧快照
	foreignWrites uint64 // 仅外部写入会撤销背光还原授权
	lastHand      time.Time
	awake         bool
	lastErr       string
	haveCfg       bool
	lastCfg       proto.Config
	power         *Power
	powerAt       time.Time
	closed        bool
	stopRead      chan struct{}
	readDone      chan struct{}

	workOnce    sync.Once
	work        chan func()
	workStop    chan struct{}
	stopOnce    sync.Once
	generation  atomic.Uint64
	appliedMode *Mode // 仅设备工作循环读写
	restoreBL   proto.Patch
	onOwnBL     func(proto.Patch)
	// blRestorePending：发现背光停在逐键推流、开始把它交还键盘，但还没回读确认（仅设备
	// 工作循环读写）。这期间背光可能已经离开推流模式（cmd 47 生效了而回包丢了），
	// 不能把这时读到的灯效当成用户自己的。
	blRestorePending bool
	restoreRevision  uint64
	interim          proto.Patch // cmd 47 后实读的临时值，不能作为用户备份
	uncertain        bool
	markRestore      func(bool) error
	saveOwn          func(proto.Patch) error
	saveRetry        bool
	initialConfig    func(proto.Config) error
	restoreNote      string // 背光还原没完成的原因，状态里显示；c.mu 保护
}

// packetGap 是同一帧内包与包之间的空隙。
const packetGap = PacketGap

// Open 找到后面真的挂着键盘的那个厂商口。
//
// 插着数据线时会出现两个长得一模一样的 FF60/61，只有一个后面有键盘。
// 所以不能拿第一个，必须逐个握手，谁回包用谁；都不回包就占住一个等它醒。
func Open(ctx context.Context) (*Controller, error) {
	ifaces, err := hid.VendorInterfaces()
	if err != nil {
		return nil, err
	}
	c := &Controller{}
	if err := c.selectPort(ctx, ifaces); err != nil && !(errors.Is(err, ErrShared) && c.Connected()) {
		c.close()
		return nil, err
	}
	return c, nil
}

func dialHID(it hid.Interface) (deviceLink, hid.Interface, error) {
	l, err := hid.Open(it.Path, it.RxLen, it.TxLen)
	if err != nil {
		return nil, it, err
	}
	if name := l.ProductName(); name != "" {
		it.Product = name
	}
	return l, it, nil
}

// 每次只保留一个读循环。探测成功后直接使用该句柄，避免第二次打开失败、
// 同一路径的旧读循环把新探测误判成 HUB。全睡眠时保留一个可用的等待口。
func (c *Controller) selectPort(ctx context.Context, ifaces []hid.Interface) error {
	oldPath := c.Path()
	for i, it := range ifaces {
		if it.Path == oldPath {
			ifaces[0], ifaces[i] = it, ifaces[0]
			break
		}
	}
	var spare *hid.Interface
	for _, it := range ifaces {
		if err := ctx.Err(); err != nil {
			return err
		}
		if c.Shared() {
			return ErrShared
		}
		if err := c.swap(it); err != nil {
			if errors.Is(err, ErrShared) {
				return err
			}
			continue
		}
		if c.ping(ctx) {
			return nil
		}
		if c.Shared() {
			return ErrShared
		}
		if spare == nil {
			spare = &it
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if spare != nil {
		if !c.Connected() {
			return c.swap(*spare)
		}
		return nil
	}
	if len(ifaces) == 0 {
		if err := c.detach(); err != nil {
			return err
		}
		return ErrNoDevice
	}
	return fmt.Errorf("device: %d 个厂商口都打不开", len(ifaces))
}

// Wired 报告当前是不是数据线直连。有线基本等于在充电。
func (c *Controller) Wired() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return !c.info.IsDongle()
}

// Product 返回产品名。
func (c *Controller) Product() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.info.Product
}

// Connected 报告连接是否还在。
func (c *Controller) Connected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.link != nil && !c.closed
}

// Awake 报告最近一次读配置有没有应答。
func (c *Controller) Awake() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.awake
}

// Status 汇总当前状态。
func (c *Controller) Status() Status {
	c.mu.Lock()
	defer c.mu.Unlock()
	var power *Power
	if c.power != nil {
		p := *c.power
		power = &p
	}
	errText := c.lastErr
	if errText == "" && c.restoreNote != "" {
		errText = c.restoreNote
	}
	shared := time.Now().Before(c.sharedUntil)
	if shared {
		errText = "另一个程序（如官方 HUB）正在使用键盘，yogod 暂停发送"
	}
	return Status{
		Connected: c.link != nil && !c.closed,
		Awake:     c.awake,
		Product:   c.info.Product,
		Wired:     !c.info.IsDongle(),
		Error:     errText,
		Power:     power,
		LinkError: c.lastErr, Shared: shared, RestoreNote: c.restoreNote,
	}
}

// Close 关闭连接。可重复调用。
func (c *Controller) close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	c.closed = true
	c.awake = false
	l := c.link
	stop := c.stopRead
	done := c.readDone
	c.mu.Unlock()

	if l != nil {
		close(stop)
		_ = l.Close()
		<-done
	}
	return nil
}

// Path 返回当前接口的设备路径，用于拓扑对比。
func (c *Controller) Path() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.info.Path
}

// VendorPaths 列出系统当前的厂商口路径（拓扑快照，不碰设备）。
func VendorPaths() ([]string, error) {
	ifaces, err := hid.VendorInterfaces()
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(ifaces))
	for _, it := range ifaces {
		out = append(out, it.Path)
	}
	return out, nil
}

// reopen 与首次连接使用同一套应答判定；让路时连枚举也不做。
func (c *Controller) reopen(ctx context.Context) error {
	c.mu.Lock()
	closed := c.closed
	c.mu.Unlock()
	if closed {
		return ErrNotConnected
	}
	if c.Shared() {
		return ErrShared
	}
	ifaces, err := hid.VendorInterfaces()
	if err != nil {
		return err
	}
	if err = c.selectPort(ctx, ifaces); err != nil {
		return err
	}
	if !c.Awake() {
		return errors.New("device: 键盘没应答，等待唤醒")
	}
	return nil
}

// detach 等旧循环退出后才安装下一个，避免旧回包跨会话投递。
func (c *Controller) detach() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return ErrNotConnected
	}
	if time.Now().Before(c.sharedUntil) {
		c.mu.Unlock()
		return ErrShared
	}
	old, stop, done := c.link, c.stopRead, c.readDone
	c.link = nil
	c.awake, c.haveCfg = false, false
	c.power, c.powerAt = nil, time.Time{}
	c.lastHand = time.Time{}
	c.lastErr = "设备未连接"
	c.appliedMode = nil
	c.generation.Add(1)
	if c.blRestorePending {
		c.blRestorePending = false
		c.uncertain = true
		c.interim = nil
		c.restoreNote = uncertainBacklight
	}
	c.mu.Unlock()
	if old != nil {
		close(stop)
		_ = old.Close()
		<-done
	}
	return nil
}

func (c *Controller) swap(it hid.Interface) error {
	if err := c.detach(); err != nil {
		return err
	}
	if c.Shared() {
		return ErrShared
	}
	dial := c.dial
	if dial == nil {
		dial = dialHID
	}
	l, info, err := dial(it)
	if err != nil {
		c.mu.Lock()
		c.lastErr = "重连失败：" + err.Error()
		c.mu.Unlock()
		return err
	}
	c.mu.Lock()
	if info.Path != c.info.Path {
		c.recent = [64]sentReq{}
		c.recentN = 0
	}
	c.link, c.info = l, info
	c.pending = make(map[byte]pendingReq)
	c.stopRead, c.readDone = make(chan struct{}), make(chan struct{})
	stop, done := c.stopRead, c.readDone
	c.awake = false
	c.lastErr = "键盘没应答（关机 / 不在 2.4G 档 / 没电）"
	c.mu.Unlock()
	go c.readLoop(l, stop, done)
	return nil
}

// ── 收 ────────────────────────────────────────────────────────────

// readLoop 一直读，按 seq 把回包投递给等待的命令。
func (c *Controller) readLoop(link deviceLink, stop <-chan struct{}, done chan struct{}) {
	defer close(done)
	for {
		select {
		case <-stop:
			return
		default:
		}
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		b, err := link.Read(ctx, time.Second)
		cancel()
		if err != nil {
			if errors.Is(err, hid.ErrTimeout) {
				continue // 超时是正常的：没命令时设备不回包
			}
			// 正常的拆链也会走到这（swap 先关 stop 再 Close），
			// 错误文案由 swap 覆盖，这里只管让循环退出。
			c.mu.Lock()
			if c.link == link && !c.closed {
				c.lastErr = "读失败：" + err.Error()
				c.awake = false
			}
			c.mu.Unlock()
			return
		}
		c.handleReply(b)
	}
}

// handleReply 把一包回包交给在等它的请求。序号、命令、偏移都对上才投递；
// 不是自己发的（也不是自己迟到的回包）就说明别的程序在和键盘通信，暂停发送。
func (c *Controller) handleReply(b []byte) {
	if len(b) < proto.HeaderLen {
		return
	}
	p, ok := proto.Unmarshal(b)
	if !ok {
		return
	}
	c.mu.Lock()
	req, hit := c.pending[p.Seq]
	mine := hit && replyMatches(req, p)
	foreign := !mine && isConfigCmd(p.Cmd) && !c.sentRecentlyLocked(p)
	if foreign {
		c.sharedUntil = time.Now().Add(SharedBackoff)
		c.traffic++
		if p.Cmd == proto.CmdWriteConfig {
			c.foreignWrites++
		}
	}
	c.mu.Unlock()
	if mine {
		select {
		case req.ch <- p.Data[:]:
		default: // 已经有人收过了
		}
	}
}

// isConfigCmd 报告是不是读写配置区的命令。
func isConfigCmd(c proto.Cmd) bool { return c == proto.CmdReadConfig || c == proto.CmdWriteConfig }

// replyMatches 判断回包是不是这条请求的：序号和命令都要对上（真机实测所有命令的回包
// 都原样回显命令和序号）。读配置还要对上偏移 —— 拿错一段配置再写回去，会把键盘配置
// 写坏。命令不对的同序号回包（比如等电量或结束同步时先到的官方 HUB 配置回包）不收，
// 交给 handleReply 判断要不要让路。
func replyMatches(req pendingReq, p proto.Packet) bool {
	if p.Cmd != req.cmd {
		return false
	}
	if req.cmd == proto.CmdReadConfig {
		// HID 报告总是定长。未返回的数据也会补零，不能拿它覆盖原配置。
		return p.Offset == req.off && p.Length == req.length
	}
	return true
}

// rememberSentLocked 记下一条发出的请求。调用方持有 c.mu。
func (c *Controller) rememberSentLocked(p proto.Packet) {
	if !isConfigCmd(p.Cmd) {
		return
	}
	c.recent[c.recentN%len(c.recent)] = sentReq{seq: p.Seq, cmd: p.Cmd, off: p.Offset, length: p.Length, at: time.Now()}
	c.recentN++
}

// sentRecentlyLocked 判断一包配置回包是不是自己几秒内发过的请求的（迟到的回包、
// 写配置的回包）。读配置还要对上偏移；写配置只看序号和命令就够了。
func (c *Controller) sentRecentlyLocked(p proto.Packet) bool {
	cutoff := time.Now().Add(-5 * time.Second)
	for _, r := range c.recent {
		if r.seq != p.Seq || r.cmd != p.Cmd || !r.at.After(cutoff) {
			continue
		}
		if p.Cmd == proto.CmdReadConfig && (r.off != p.Offset || r.length != p.Length) {
			continue
		}
		return true
	}
	return false
}

// Shared 报告是否有别的程序正在和键盘通信（yogod 正在让路）。
func (c *Controller) Shared() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Before(c.sharedUntil)
}

// ── 发 ────────────────────────────────────────────────────────────

// transact 发一条命令并等回包。超时返回 (nil, nil)；连接问题时返回 (nil, err)。
func (c *Controller) transact(ctx context.Context, pkt proto.Packet, wait bool) ([]byte, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	c.mu.Lock()
	if c.link == nil || c.closed {
		c.mu.Unlock()
		return nil, ErrNotConnected
	}
	if time.Now().Before(c.sharedUntil) {
		c.mu.Unlock()
		return nil, ErrShared
	}
	if !c.awake && (pkt.Cmd == proto.CmdSyncLED || pkt.Cmd == proto.CmdMatrix || pkt.Cmd == proto.CmdWriteConfig || pkt.Cmd == proto.CmdEndSyncLED || pkt.Cmd == proto.CmdEndSyncDot) {
		c.mu.Unlock()
		return nil, ErrNotConnected
	}
	pkt.Seq = c.seq.Next()
	c.rememberSentLocked(pkt)

	// 65 字节有线口实测会吞掉紧跟在握手后的第一条读命令。
	// 对握手和有提交副作用的配置分段，给固件一次回显机会。帧吞吐保持不变。
	pace := c.info.TxLen > proto.WireLen && !c.info.IsDongle() &&
		(pkt.Cmd == proto.CmdHandshake || pkt.Cmd == proto.CmdWriteConfig)
	wait = wait || pace
	var ch chan []byte
	if wait {
		ch = make(chan []byte, 1)
		c.pending[pkt.Seq] = pendingReq{ch: ch, cmd: pkt.Cmd, off: pkt.Offset, length: pkt.Length}
	}
	link := c.link
	c.mu.Unlock()

	defer func() {
		if ch != nil {
			c.mu.Lock()
			delete(c.pending, pkt.Seq)
			c.mu.Unlock()
		}
	}()

	raw, err := pkt.Marshal()
	if err != nil {
		return nil, err
	}
	wctx, cancel := context.WithTimeout(ctx, ReplyTimeout)
	defer cancel()
	if err := link.Write(wctx, raw[:]); err != nil {
		c.mu.Lock()
		c.lastErr = "写失败：" + err.Error()
		c.mu.Unlock()
		return nil, fmt.Errorf("device: 写失败: %w", err)
	}
	if !wait {
		return nil, nil
	}

	timeout := ReplyTimeout
	if pace {
		// 无回显的固件也能继续。在线及提交成功仍须由实际配置回读判定。
		timeout = 25 * time.Millisecond
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case b := <-ch:
		// 设备答话了，说明链路活着 —— 之前记的"写失败"之类错误作废。
		// 设备监视器靠这个区分"瞬时故障"和"链路真的死了"。
		c.mu.Lock()
		c.lastErr = ""
		c.mu.Unlock()
		return b, nil
	case <-timer.C:
		return nil, nil // 超时：设备可能睡着了，不算硬错误
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// handshake 在会话空闲超时后握手；持续通信续期，与官方 startCorrespond 一致。
func (c *Controller) handshake(ctx context.Context) {
	c.mu.Lock()
	now := time.Now()
	if now.Before(c.sharedUntil) {
		c.mu.Unlock()
		return
	}
	if now.Sub(c.lastHand) < HandshakeEvery {
		c.lastHand = now
		c.mu.Unlock()
		return
	}
	c.lastHand = now
	c.mu.Unlock()
	_, _ = c.transact(ctx, proto.New(proto.CmdHandshake, 0, nil), false)
}

// ping 握手 + 读一小段配置，判断这个口后面是不是真的有键盘。
func (c *Controller) ping(ctx context.Context) bool {
	c.mu.Lock()
	c.lastHand = time.Time{} // 强制握手
	c.mu.Unlock()
	c.handshake(ctx)
	ck := proto.ConfigChunks[0]
	b, err := c.transact(ctx, proto.NewLen(proto.CmdReadConfig, ck.Offset, ck.Length, nil), true)
	ok := err == nil && validChunk(ck, b)
	c.mu.Lock()
	defer c.mu.Unlock()
	c.awake = ok
	if !ok && c.lastErr == "" {
		c.lastErr = "键盘未应答"
	}
	return ok
}

func validChunk(ck proto.Chunk, b []byte) bool {
	return len(b) >= int(ck.Length) && (ck.Offset >= 48 || !allZero(b[:ck.Length]))
}

// EndDotSync 结束固件点阵同步会话。官方自定义播放在设置模式 6 前执行此操作。
func (c *Controller) endDotSync(ctx context.Context) error {
	// cmd 61 自身会改动点阵模式（有线真机 6 → 0）。必须先保存原值，
	// 不能等到随后的 patchConfig 才备份，也不能把这里的快照用于提交。
	if c.needInitialConfig() {
		cfg, r, err := c.freshConfig(ctx)
		if err != nil {
			return err
		}
		if err = c.saveInitialConfig(cfg); err != nil {
			return err
		}
		if err = c.checkRevision(r); err != nil {
			return err
		}
	}
	c.handshake(ctx)
	b, err := c.transact(ctx, proto.New(proto.CmdEndSyncDot, 0, nil), true)
	if err != nil {
		return err
	}
	if b == nil {
		return fmt.Errorf("device: 结束点阵同步超时")
	}
	return nil
}

// ReadConfig 读完整的 64 字节配置。
//
// 键盘刚醒时第一次多半没人应答，所以重试三次并强制重新握手。
func (c *Controller) readConfig(ctx context.Context) (proto.Config, error) {
	var cfg proto.Config
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(220 * time.Millisecond):
			case <-ctx.Done():
				return cfg, ctx.Err()
			}
			c.mu.Lock()
			c.lastHand = time.Time{} // 强制重握手
			c.mu.Unlock()
		}
		c.handshake(ctx)
		ok := true
		for _, ck := range proto.ConfigChunks {
			b, err := c.transact(ctx, proto.NewLen(
				proto.CmdReadConfig, ck.Offset, ck.Length, nil), true)
			if err != nil {
				return cfg, err
			}
			if len(b) < int(ck.Length) {
				ok = false
				lastErr = fmt.Errorf("device: 读配置超时（offset %d）", ck.Offset)
				break
			}
			// 键盘睡着或没连上时，接收器会替它回包：包头照常，数据全 0（真机所见）。
			// 前两段在正常配置里不可能全 0；拿它当真再写回去，会把背光等配置清零。
			if !validChunk(ck, b) {
				ok = false
				lastErr = fmt.Errorf("device: 读配置拿到空数据（offset %d，键盘可能睡着或没连上）", ck.Offset)
				break
			}
			copy(cfg[ck.Offset:], b[:ck.Length])
		}
		if ok {
			c.mu.Lock()
			c.awake = true
			c.lastErr = ""
			c.lastCfg = cfg
			c.haveCfg = true
			c.mu.Unlock()
			return cfg, nil
		}
	}
	c.mu.Lock()
	c.awake = false
	c.lastErr = "读配置超时"
	c.mu.Unlock()
	if lastErr == nil {
		lastErr = errors.New("device: 读配置超时")
	}
	return cfg, lastErr
}

func allZero(b []byte) bool {
	for _, v := range b {
		if v != 0 {
			return false
		}
	}
	return true
}

// 显式整包写（bench 还原）也必须以实读为前提，且回读确认。
func (c *Controller) writeConfig(ctx context.Context, cfg proto.Config) error {
	p := make(proto.Patch, len(cfg))
	for i, v := range cfg {
		p[i] = v
	}
	_, err := c.patchConfig(ctx, p)
	return err
}

type configRevision struct{ traffic, writes uint64 }

func (c *Controller) revision() configRevision {
	c.mu.Lock()
	defer c.mu.Unlock()
	return configRevision{c.traffic, c.foreignWrites}
}

func (c *Controller) checkRevision(r configRevision) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.traffic != r.traffic || time.Now().Before(c.sharedUntil) {
		return ErrShared
	}
	return nil
}

// 即使最后一段正好读到了自己的回包，也不能拿被外部流量打断的快照去写入。
func (c *Controller) freshConfig(ctx context.Context) (proto.Config, configRevision, error) {
	r := c.revision()
	cfg, err := c.readConfig(ctx)
	if err == nil {
		err = c.checkRevision(r)
	}
	return cfg, r, err
}

func (c *Controller) needInitialConfig() bool {
	return c.initialConfig != nil && !c.uncertain && !c.blRestorePending
}

func (c *Controller) saveInitialConfig(cfg proto.Config) error {
	if !c.needInitialConfig() || cfg.BLMode() == proto.BLModeStream {
		return nil
	}
	if err := c.initialConfig(cfg); err != nil {
		return fmt.Errorf("device: 键盘配置备份失败，暂不接管：%w", err)
	}
	c.initialConfig = nil
	if len(c.backlightRestore()) == 0 {
		c.SetBacklightRestore(BacklightOf(cfg))
	}
	return nil
}

func (c *Controller) patchConfig(ctx context.Context, patch proto.Patch) (proto.Config, error) {
	if err := proto.CheckPatch(patch); err != nil {
		return proto.Config{}, err
	}
	cfg, r, err := c.freshConfig(ctx)
	if err != nil {
		return proto.Config{}, err
	}
	if err = c.saveInitialConfig(cfg); err != nil {
		return proto.Config{}, err
	}
	if cfg.BLMode() == proto.BLModeStream && !maps.Equal(BacklightOf(cfg), BacklightOf(cfg.Patch(patch))) {
		if err = c.checkRevision(r); err != nil {
			return proto.Config{}, err
		}
		if err = c.endKeySync(ctx); err != nil {
			return proto.Config{}, err
		}
		// cmd 47 会异步改变配置，不能再使用之前的快照。
		cfg, err = c.readConfig(ctx)
		if err != nil {
			return proto.Config{}, err
		}
	}
	return c.commitPatch(ctx, cfg, r, patch)
}

func (c *Controller) commitPatch(ctx context.Context, cfg proto.Config, r configRevision, patch proto.Patch) (proto.Config, error) {
	if err := c.checkRevision(r); err != nil {
		return proto.Config{}, err
	}
	out := cfg.Patch(patch)
	if cfg == out {
		return cfg, nil
	}
	debugf("写配置：补丁 %v，背光 %v → %v", patch, cfg[2:10], out[2:10])
	// 固件只在末段提交整个暂存区，必须用同一份新快照依次覆盖全部三段。
	for _, ck := range proto.ConfigChunks {
		if err := c.checkRevision(r); err != nil {
			return proto.Config{}, err
		}
		end := int(ck.Offset) + int(ck.Length)
		if _, err := c.transact(ctx, proto.NewLen(proto.CmdWriteConfig, ck.Offset, ck.Length, out[ck.Offset:end]), false); err != nil {
			return proto.Config{}, err
		}
	}
	// 写成功只表示交给了传输层，缓存只能由 readConfig 更新。
	for attempt := 0; attempt < 4; attempt++ {
		if attempt > 0 {
			select {
			case <-time.After(endKeySyncSettle):
			case <-ctx.Done():
				return proto.Config{}, ctx.Err()
			}
		}
		if err := c.checkRevision(r); err != nil {
			return proto.Config{}, err
		}
		got, err := c.readConfig(ctx)
		if err != nil {
			return proto.Config{}, err
		}
		if err = c.checkRevision(r); err != nil {
			return proto.Config{}, err
		}
		if got == out {
			return got, nil
		}
		cfg = got
	}
	for off, want := range out {
		if cfg[off] != want {
			return cfg, fmt.Errorf("device: 配置尚未生效（offset %d 回读 %d，应为 %d）", off, cfg[off], want)
		}
	}
	return cfg, nil
}

// endKeySyncSettle 是结束逐键推流后等固件切回灯效的时间。
const endKeySyncSettle = 150 * time.Millisecond

// endKeySync 结束逐键推流，并等固件处理完再返回。
//
// 固件收到 cmd 47 后会切回它记住的推流前灯效，这一步是异步的：不等它的话，
// 紧接着写下去的背光配置会被它随后的切换盖掉（真机实测写了 3 读回来是 4）。
func (c *Controller) endKeySync(ctx context.Context) error {
	debugf("结束逐键推流（cmd 47）")
	b, err := c.transact(ctx, proto.New(proto.CmdEndSyncLED, 0, nil), true)
	if err != nil {
		return err
	}
	if b == nil { // transact 超时返回 (nil, nil)：没回包就不能当作已经退出推流
		// 固件可能照样执行了，照样等它切完，免得调用方紧接着写的配置被盖掉
		select {
		case <-time.After(endKeySyncSettle):
		case <-ctx.Done():
		}
		return fmt.Errorf("device: 结束逐键推流没有回包")
	}
	select {
	case <-time.After(endKeySyncSettle):
	case <-ctx.Done():
		return ctx.Err()
	}
	return nil
}

// Config 返回最近一次读到的配置（没读过就是零值）。
func (c *Controller) Config() (proto.Config, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.lastCfg, c.haveCfg
}

// Power 读电量与供电状态。内部有 30 秒缓存。
func (c *Controller) powerInfo(ctx context.Context, force bool) (*Power, error) {
	c.mu.Lock()
	if !force && c.power != nil && time.Since(c.powerAt) < PowerEvery {
		p := *c.power
		c.mu.Unlock()
		return &p, nil
	}
	c.mu.Unlock()

	c.handshake(ctx)
	b, err := c.transact(ctx, proto.NewLen(proto.CmdPowerInfo, 0, 0, nil), true)
	if err != nil {
		return nil, err
	}
	// 全 0 是接收器替睡着的键盘回的包，不是 0% 电量 —— 当真的话会按「电量过低」把灯全灭
	if len(b) < 2 || (b[0] == 0 && b[1] == 0) {
		c.mu.Lock()
		p := c.power
		c.awake = false
		c.lastErr = "电量查询未应答"
		c.mu.Unlock()
		if p == nil {
			return nil, errors.New("device: 读不到电量")
		}
		return p, errors.New("device: 电量查询未应答")
	}

	pct := int(b[0])
	if pct > 100 {
		pct = 100
	}
	flag := int(b[1])
	p := &Power{
		Percent: pct,
		Flag:    flag,
		Wired:   c.Wired(),
	}
	// 官方代码判 "== 2 才是充电"，但这把键盘实测：
	// 无线放电 = 0，插着线充电 = 1。所以按"非 0 且没充满"算，
	// 再拿"走的是有线口"兜底。不要再加"电量涨过就算充电"这类猜测。
	p.Charging = (flag != 0 || p.Wired) && pct < 100

	c.mu.Lock()
	c.power = p
	c.powerAt = time.Now()
	c.mu.Unlock()
	return p, nil
}

// ── 帧推送 ────────────────────────────────────────────────────────

// writeMatrix 把一个 108 字节点阵帧拆包发出去。
//
// 分包细节（尤其是最后一片只有 12 字节有效）在 MatrixPackets 里，
// 那是纯函数、有单元测试 —— 旧版把它埋在循环里，最后一包算错就整块屏缺一角。
func (c *Controller) writeMatrix(ctx context.Context, m frame.Matrix) error {
	c.handshake(ctx)
	// 官方自定义点阵连续发送一帧的 5 个包；有线无需 2.4G 的包间让路。
	gap := packetGap
	if c.Wired() {
		gap = 0
	}
	for _, p := range MatrixPackets(m) {
		if _, err := c.transact(ctx, p, false); err != nil {
			return err
		}
		if gap > 0 {
			time.Sleep(gap)
		}
	}
	return nil
}

func (c *Controller) writeKeys(ctx context.Context, k frame.Keys) error {
	c.handshake(ctx)
	for _, p := range KeysPackets(k) {
		if _, err := c.transact(ctx, p, false); err != nil {
			return err
		}
		if packetGap > 0 {
			time.Sleep(packetGap)
		}
	}
	return nil
}
