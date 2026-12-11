// Package qqchan 是 QQ 通知渠道的运行时：持有唯一的 qqbot.Client 和长连接（Stream），收群里 @机器人 的消息，交给
// 群内指令（internal/qqcmd）回答，把 QQ 渠道上存着的通知（internal/notify）合进回复里带出。
//
// 真机探测（2026-12-08）定下的几件事：
//
//   - 被动优先。QQ 渠道的通知一律先存着：有人 @机器人 时在回复里带出，最近一小时有可用的回复锚点时作为被动回复马上发出
//     （不占主动的额度）。没有可用的锚点时才发主动消息（active.go；设置里的一项，第一次保存时默认开）。主动消息要群主打开
//     "机器人主动在群聊内发言"，没打开时腾讯回 40034105：授没授权以查到的"机器人群内状态"为准，查到未授权时不去试，
//     查不到时试发兜底、被拒就暂停（grant.go）；
//   - 一个机器人、一个目标群、纯文本（msg_type 0）、不带链接、不做单聊和按钮；
//   - 断线恢复时腾讯不补发漏掉的 @：断开期间的消息当作可能丢了，记下可能漏收的时段（状态里给），不猜、不补发；入站按
//     消息的 d.id 去重（qq_inbox，48 小时）；
//   - 被动回复第 6 条也成功（开发者是群主的群）：每条 @ 最多用的序号数默认 DefaultMaxReplies，设置里可以调到 50。
//
// # 目标群
//
// 有 settings.notify 的人在网页上生成一次性的群确认码（NewTargetCode：8 位数字、5 分钟、库里只存带服务器密钥的摘要、用一次
// 就删、猜错 TargetCodeFailures 次作废）；群主或管理员（消息里的 member_role）在群里 @机器人 发"确认群 <码>"，这个群就成为
// 目标群。换目标群要重新确认；换成别的群时旧积压记过期（不转到新的群）。机器人被移出群（GROUP_DEL_ROBOT）时目标群变成
// 未确认；腾讯说机器人不在群里、被禁言时变成不可用（之后在那个群里有一次成功的回复就回到已确认）。
//
// # 收消息
//
// 长连接的处理函数里只做两件快事：按 d.id 去重并存恢复点（一个小事务），把消息放进有界的工作队列（满了就丢下这一条、
// 计数、限频地记一行日志，连接保持：腾讯恢复连接时不补发，断开重来只会白花一次拨号）。查询和发送都在工作 goroutine 里：
//
//   - "确认群 <码>"：任何群里都受理（目标群就是这样来的）；
//   - 目标群里的别的 @：交给 qqcmd.Service.Handle，回复它给的文字；发问人已绑定、账号可用时（任何指令，包括不认识的话和
//     只 @ 不说话），把存着的通知跟在同一条回复后面带出；
//   - 别的群、单聊、机器人发的：不回复，只计数。
//
// # 带出（见 reply.go）
//
// 一条 @ 的回复：第一条是指令的回复加上装得下的存着的通知（从旧到新，正文预算 MaxReplyRunes 个字符）；装不下的用同一条 @
// 的后面几个序号接着发，最多用到这条 @ 的序号上限；还剩没带出的，在最后一条末尾写"另 N 条"。每一条回复先在一个事务里
// 冻结报文、占住要带出的通知（notify_deliveries.qq_reply_id），再发；有成功的回执后在一个事务里记已送达；被明确拒绝时放回去；
// 结果不明时只用同一个锚点、同一个序号重试同一段文字，还不明就记结果待核（不换锚点重发）。两个 @ 同时到，占住通知的事务
// 是串行的，拿不到同一批。
//
// 最近一小时内有人 @ 过：保留最近一个可用的回复锚点（收到不到 55 分钟、序号还有余量、来自目标群里已绑定且账号可用的人）。
// 新的群通知产生时（notify 的 QQWake），有可用的锚点就马上作为对它的被动回复发出，否则存着。安静时段里不这样马上发
// （有人 @ 时照样带出：那是在回答他）。
//
// # 指令面板
//
// 群里 ＠机器人 时弹出的那一排可点的指令，由平台调腾讯的接口设（panel.go；内容是 panel_items.go 里写死的一张表，带版本号）：目标群
// 确认之后、长连接上线时（腾讯那边不是这一版或不是现在的目标群）、设置页手动重新同步时同步，同一时刻只有一个同步在跑。按固定的
// 备注认出自己的面板；不删任何面板，不碰别人的。状态在 Status 的 Panel 里。
//
// # 出问题
//
// 长连接进终态（凭据不对、封禁、下线……，不管是 qqbot 报来的还是发送、查询时腾讯回的）：运行时停下——不再带出、不再主动发、
// 不再查授权，已经拿着这条连接的工作 goroutine 在请求出门前被挡住（qqbot.WithGate）；终态只记当前连接的，要人处理后重连。
// 发送、查询时腾讯说调用凭证失效（401、11241、11243、11244）先换一个凭证再试一次，还不行才算终态。
//
// 终态、目标群不可用、连续断线超过 OfflineAlarm、主动发送开着而目标群未授权、主动发送因为不认识的错误码暂停：通过 notify 的
// QQHealth 发到别的渠道（种类 qq_down，系统问题；恢复时 qq_recovered），并由 Problems 给总览的待处理事项。
//
// # 安全
//
// AppSecret 用 secret.Box 加密存在 qq_bot（用途 notify.PurposeChannel），恢复点的 session_id 另一个用途（PurposeSession）。
// 日志和审计详情里没有 AppSecret、调用凭证、群和人的编号、确认码、绑定码、消息原文。
package qqchan

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"arris/internal/guard"
	"arris/internal/notify"
	"arris/internal/qqbot"
	"arris/internal/qqcmd"
	"arris/internal/secret"
)

// 常量。
const (
	// DefaultMaxReplies 是每条 @ 消息最多用几个回复序号（腾讯：普通群 5；设置里可以调 MinMaxReplies–MaxMaxReplies）。
	// 下限 3：内容被拒时一条 @ 要用掉"合在一起被拒的那条、单独发的回答、至少一条单独判定的通知"三个序号（reply.go），少于 3
	// 时违规的通知永远轮不到单独判定、回答也可能发不出去。库里早先存的 1、2 读出来按 3 用（loadBot）。
	DefaultMaxReplies = 5
	MinMaxReplies     = 3
	MaxMaxReplies     = 50
	// MaxReplyRunes 是一条回复正文的预算（字符）。实测 2000 字能发，留余量。
	MaxReplyRunes = 1500
	// AnchorTTL 是回复锚点能用多久（从消息时间和收到时刻里早的那个算起；腾讯是 60 分钟，留余量）。
	AnchorTTL = 55 * time.Minute
	// OfflineAlarm：长连接断开这么久还没回来，算问题（发到别的渠道）。
	OfflineAlarm = 2 * time.Minute
	// TargetCodeDigits、TargetCodeTTL、TargetCodeFailures：群确认码（同 qqcmd 的绑定码：随机、短时有效、只存摘要、单次）。
	TargetCodeDigits   = 8
	TargetCodeTTL      = 5 * time.Minute
	TargetCodeFailures = 5
	// InboxRetention：收到过的 @ 的去重记录保留多久；AnchorRetention：锚点和发送账本保留多久。
	InboxRetention  = 48 * time.Hour
	AnchorRetention = 7 * 24 * time.Hour

	// PurposeSession 是恢复点里 session_id 加密的用途。cmd/arris 的密钥核对和 reset-encrypted 要认得它。
	PurposeSession = "qq-gateway-session"
	// purposeTargetCode 是群确认码摘要的用途。
	purposeTargetCode = "qq-target-code"

	defaultWorkers   = 2
	defaultQueueSize = 64
	pushEvery        = time.Minute
	janitorEvery     = time.Hour
	// stuckAfter、sweepEvery：停在发出中超过 stuckAfter 的消息（记账失败、记结果失败、处理时 panic）每 sweepEvery 按进程启动时
	// 的规则处理一遍（recoverSending）。一次发送连同换凭证、两次重试最多几十秒，每次尝试都刷新 updated_at，5 分钟够宽。
	stuckAfter = 5 * time.Minute
	sweepEvery = 2 * time.Minute
	// busyLogEvery：工作队列满、丢下 @ 的警告日志最多这么久记一行。
	busyLogEvery = time.Minute
)

// defaultRetryWaits：发出去之后结果不明（网络、超时、5xx）时，用同一个序号、同一段文字再发之前等多久。
var defaultRetryWaits = []time.Duration{2 * time.Second, 5 * time.Second}

// Commands 是群内指令（*qqcmd.Service）。
type Commands interface {
	Handle(ctx context.Context, m qqcmd.Message) (qqcmd.Result, error)
}

// Deps 是运行时的依赖。DB、Box、Notify、Commands 必填。
type Deps struct {
	DB       *sql.DB
	Box      *secret.Box
	Notify   *notify.Service
	Commands Commands
	Log      *slog.Logger
	Now      func() time.Time
	Workers  int // 工作 goroutine 的个数；0 = 2

	// 以下只给测试用：NewClient 换掉 qqbot.New（指向假服务器）；StreamHook 改长连接的设置（假网关的地址检查、时钟）；
	// RetryWaits 换掉结果不明时的重试间隔；PanelTimeout 换掉一次同步指令面板最多多久（0 = 2 分钟）。
	NewClient    func(appID, secret string) *qqbot.Client
	StreamHook   func(o *qqbot.StreamOptions)
	RetryWaits   []time.Duration
	PanelTimeout time.Duration
}

// Runtime 是 QQ 渠道的运行时。用 New 创建，Start 之后后台运行，Stop 退出。可以被多个 goroutine 同时使用。
type Runtime struct {
	d      Deps
	tasks  chan task
	wake   chan struct{}
	guards guard.Guard

	runMu   sync.Mutex // Start、Stop、Reload 串行
	started bool
	stopped bool
	ctx     context.Context
	cancel  context.CancelFunc
	loops   sync.WaitGroup

	pushMu    sync.Mutex // 马上带出不并发；带出通知的 @ 回复也拿着它（和马上带出排开，见 process）
	recoverMu sync.Mutex // 处理停在发出中的消息（启动时、定期）不并发

	// termMu 让"记终态"和 Reload 的"清终态"一个一个来：记之前核对终态还是这条连接的（termLink），清的时候把 termLink 置空，
	// 清掉之后才到的旧结果就不会写进库。
	termMu sync.Mutex

	// bg 是长连接回调里另起的写库 goroutine（可能漏收的时段、终态）：Stop 等它们写完。
	bgMu     sync.Mutex
	bgClosed bool
	bg       sync.WaitGroup

	mu           sync.Mutex
	cur          *link // 当前的机器人和长连接；nil = 没连（没配置、停用、终态、还没 Start）
	termLink     *link // 进了终态、终态待记或已记的那条连接（Reload 清终态时置空）
	enabled      bool  // 配置了、启用了、有 AppSecret
	status       qqbot.Status
	downSince    time.Time // 这次运行里长连接不在线的起点（Reload、掉线）；在线时为零
	gapFrom      time.Time // 可能漏收的时段的起点（上一次处理完事件、掉线的时刻）
	lastErr      lastError
	counts       Counts
	busyLogAt    time.Time // 最近一次记"队列满"的日志
	sealed       sealedSession
	activeHits   []time.Time // 最近一分钟主动消息的时刻（限速）
	activeFaults int         // 主动消息连续的故障次数（结果不明、限频、内容被拒）：退避按它翻倍，成功清零
	lastSweep    time.Time   // 最近一次处理停在发出中的消息
	grant        grantInfo   // 目标群主动发言的授权（grant.go）
	grantCh      chan grantReq
	// restricts 是这次运行里主动发送被判受限的次数（setActive 写 restricted 时加 1；原子的，不在 mu 里）。runGrant 查之前记下它：
	// 查的那段时间里又受限了的，查到"变成已授权"不把它恢复（b96：那次受限比这次查询新）。
	restricts   atomic.Int64
	health      notify.QQHealth // 上一次读全了的 Health（读库出错时沿用）
	healthKnown bool
	lastChannel []Problem // 上一次读到的没有 QQ 渠道、QQ 渠道停用的问题（读库出错时沿用）

	// 指令面板（panel.go）：panelCh 排自动同步；panelSem 让同一时刻只有一个同步在跑（自动的、手动的都拿它）；panelBusy 是正在同步
	// （到这一次做完：结果落库、日志记完）；panelGen 在同步记下结果、确认目标群时加 1，排着的自动请求据此作废（panelReq.stale）。
	panelCh   chan panelReq
	panelSem  chan struct{}
	panelBusy atomic.Bool
	panelGen  atomic.Int64
}

// link 是一代机器人连接：换凭据、重连时整个换掉。工作 goroutine 拿着它发送、查询；它不再是当前连接（重连了、进终态了、
// 停了）之后，请求出门前被挡住（gated）。
type link struct {
	appID      string
	client     *qqbot.Client
	stream     *qqbot.Stream
	maxReplies atomic.Int64 // 设置里改了就地生效
}

type sealedSession struct{ session, enc string }

// lastError 是最近一次发送被腾讯拒绝、本包不认识的结果（"停并留下码和时间"）。
type lastError struct {
	Code   int64
	Reason string
	At     time.Time
}

// Counts 是不回复、只计数的消息（只在内存里，重启从零数起）。
type Counts struct {
	OtherGroup int // 别的群里的 @（不是"确认群"）
	C2C        int // 单聊
	FromBot    int // 机器人发的
	Duplicate  int // 按 d.id 去重挡掉的
	Busy       int // 工作队列满了、丢下的（没有回复）
}

// New 组装运行时（不启动）。
func New(d Deps) *Runtime {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if d.Workers <= 0 {
		d.Workers = defaultWorkers
	}
	if d.RetryWaits == nil {
		d.RetryWaits = defaultRetryWaits
	}
	return &Runtime{d: d, tasks: make(chan task, defaultQueueSize), wake: make(chan struct{}, 1), grantCh: make(chan grantReq, grantQueue),
		panelCh: make(chan panelReq, panelQueue), panelSem: make(chan struct{}, 1)}
}

func (r *Runtime) now() time.Time { return r.d.Now() }

// WireNotify 把运行时接到通知上：notify 每一轮对照时问 Health，有新通知时调 Wake。在 notify.Service.Start 之前调。
func (r *Runtime) WireNotify(s *notify.Service) {
	s.QQHealth = r.Health
	s.QQWake = r.Wake
	s.QQTest = r.SendTest
}

// Wake 叫运行时马上看一眼有没有要带出的（有可用的回复锚点时马上发）。不阻塞。
func (r *Runtime) Wake() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Start 启动后台：工作 goroutine、马上带出的 goroutine、清理，并按库里的配置连长连接（没配置、停用、终态时不连）。
// 上次进程退出时还在发出中的回复先处理（锚点还能用的用同一个序号重发同一段文字，不能用的记结果待核）。只能 Start 一次。
func (r *Runtime) Start(ctx context.Context) error {
	r.runMu.Lock()
	if r.started {
		r.runMu.Unlock()
		return errors.New("qqchan: 已经启动过")
	}
	r.started = true
	r.ctx, r.cancel = context.WithCancel(context.WithoutCancel(ctx))
	r.mu.Lock()
	r.lastSweep = r.now() // 启动时 goRecover 处理全部；定期的从 sweepEvery 之后起
	r.mu.Unlock()
	run := func(name string, fn func(ctx context.Context)) {
		r.loops.Add(1)
		go func() {
			defer r.loops.Done()
			fn(r.ctx)
		}()
	}
	for range r.d.Workers {
		run("worker", r.workLoop)
	}
	run("push", r.pushLoop)
	run("janitor", r.janitorLoop)
	run("grant", r.grantLoop)
	run("panel", r.panelLoop)
	r.backfillChannel(ctx)
	err := r.reloadLocked(ctx, true)
	r.runMu.Unlock()
	return err
}

// backfillChannel 是每个部署一次的补建 QQ 渠道（notify.BackfillQQChannel，在连长连接之前）：目标群是在"确认时自动建 QQ 渠道"
// 之前确认的，可能确认了却一直没有 QQ 渠道，通知发不到群里。当前机器人（qq_bot 的 AppID）的目标群是已确认（confirmed）、
// 又没有 QQ 渠道时照确认时的规则建一个；别的情况（没配置、没确认、被移出、不可用、只有旧 AppID 的目标群、已经有 QQ 渠道）
// 不建。不管建没建都记下做过了：之后管理员特意删掉的渠道不会被建回来。出错只记日志、不挡启动（没记下，下次启动再试）。
func (r *Runtime) backfillChannel(ctx context.Context) {
	created, done, err := r.d.Notify.BackfillQQChannel(ctx, func(tx *sql.Tx) (bool, error) {
		var appID string
		err := tx.QueryRowContext(ctx, `SELECT app_id FROM qq_bot WHERE id = 1`).Scan(&appID)
		if errors.Is(err, sql.ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		tgt, err := loadTarget(ctx, tx, appID)
		return err == nil && tgt != nil && tgt.state == TargetConfirmed, err
	})
	switch {
	case err != nil:
		r.d.Log.Warn("QQ：启动时补建 QQ 渠道出错，下次启动再试", "err", err)
	case created:
		r.d.Log.Info("QQ：目标群已确认却没有 QQ 渠道，启动时补建了一个")
	case !done:
		r.d.Log.Info("QQ：启动时补建 QQ 渠道检查过了，不需要建")
	}
}

// Stop 断开长连接、停掉后台 goroutine，等它们退出（正在发的那一条发完、记下结果；回调里另起的写库 goroutine 写完）。
func (r *Runtime) Stop() {
	r.runMu.Lock()
	defer r.runMu.Unlock()
	if !r.started || r.stopped {
		return
	}
	r.stopped = true
	r.stopLink()
	r.cancel()
	r.loops.Wait()
	r.bgMu.Lock()
	r.bgClosed = true
	r.bgMu.Unlock()
	r.bg.Wait()
}

// spawn 在后台跑一件写库的事（长连接回调里不能阻塞），Stop 等它跑完。Stop 已经在等了就不跑（长连接先停，回调都在那之前）。
func (r *Runtime) spawn(fn func()) {
	r.bgMu.Lock()
	if r.bgClosed {
		r.bgMu.Unlock()
		return
	}
	r.bg.Add(1)
	r.bgMu.Unlock()
	go func() {
		defer r.bg.Done()
		r.safe("写库", fn)
	}()
}

// Reload 按库里现在的配置重连：AppID、AppSecret、启用改了（SaveConfig），或者管理员处理了终态之后（接口的"重连"）。清掉库里
// 记着的终态。没 Start 时什么都不做。
func (r *Runtime) Reload(ctx context.Context) error {
	r.runMu.Lock()
	defer r.runMu.Unlock()
	if !r.started || r.stopped {
		return nil
	}
	return r.reloadLocked(ctx, false)
}

// reloadLocked 换掉当前的连接。first 为真是进程启动：不清终态（终态要人处理），先处理上次没记下结果的回复。
func (r *Runtime) reloadLocked(ctx context.Context, first bool) error {
	r.stopLink()
	cfg, secretText, err := r.loadBot(ctx)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.enabled = cfg != nil && cfg.Enabled && secretText != ""
	r.status = qqbot.Status{State: qqbot.StateOffline, SessionsRemaining: -1}
	r.downSince = time.Time{}
	r.mu.Unlock()
	if cfg == nil {
		return nil
	}
	if !first {
		if err := r.clearTerminal(ctx, cfg.AppID); err != nil {
			return err
		}
	}
	gw, err := r.loadGateway(ctx, cfg.AppID)
	if err != nil {
		return err
	}
	if first {
		r.goRecover(cfg.AppID)
	}
	if !r.enabled || gw.terminal != "" {
		if gw.terminal != "" {
			r.mu.Lock()
			r.status = qqbot.Status{State: qqbot.StateTerminal, Reason: gw.terminal, SessionsRemaining: -1, Since: gw.terminalAt}
			r.mu.Unlock()
		}
		return nil
	}
	newClient := r.d.NewClient
	if newClient == nil {
		newClient = qqbot.New
	}
	l := &link{appID: cfg.AppID, client: newClient(cfg.AppID, secretText)}
	l.maxReplies.Store(int64(cfg.MaxReplies))
	opts := qqbot.StreamOptions{
		Intents: qqbot.IntentGroupAndC2C,
		Resume:  gw.point,
		Quota:   &quotaStore{db: r.d.DB, appID: cfg.AppID},
		Handler: func(ctx context.Context, ev *qqbot.Event) error { return r.onEvent(ctx, l, ev) },
		OnState: func(st qqbot.Status) { r.onState(l, st) },
		Logger:  r.d.Log,
	}
	if r.d.StreamHook != nil {
		r.d.StreamHook(&opts)
	}
	l.stream = qqbot.NewStream(l.client, opts)
	now := r.now()
	r.mu.Lock()
	if r.grant.app != cfg.AppID {
		r.grant = grantInfo{app: cfg.AppID} // 换了机器人：授权状态从头算（同一个机器人重连时保留，上线后会重查；库里的在 grantOf 里读）
	}
	r.cur = l
	r.downSince = now
	if gw.pointAt > 0 {
		r.gapFrom = time.Unix(gw.pointAt, 0)
	} else {
		r.gapFrom = time.Time{}
	}
	r.mu.Unlock()
	if err := l.stream.Start(r.ctx); err != nil {
		r.mu.Lock()
		r.cur = nil
		r.mu.Unlock()
		return err
	}
	r.Wake()
	return nil
}

// stopLink 断开当前的长连接（等它的处理函数返回）。
func (r *Runtime) stopLink() {
	r.mu.Lock()
	l := r.cur
	r.cur = nil
	r.mu.Unlock()
	if l != nil && l.stream != nil {
		l.stream.Stop()
	}
}

// current 是当前的连接；nil = 没连。
func (r *Runtime) current() *link {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cur
}

// alive：l 还是当前的连接（没重连、没进终态、没停）。
func (r *Runtime) alive(l *link) bool { return r.current() == l }

// errStaleLink：这条连接已经不是当前的了（重连了、进了终态、停了），请求没有发出。
var errStaleLink = errors.New("qqchan: 连接已更换或已停止")

// gated 给发送、查询的 ctx 挂上检查点：l 不再是当前连接时请求不出门（qqbot.WithGate，在取到调用凭证之后、发出之前核对）。
func (r *Runtime) gated(ctx context.Context, l *link) context.Context {
	return qqbot.WithGate(ctx, func() error {
		if !r.alive(l) {
			return errStaleLink
		}
		return nil
	})
}

// onState 记长连接的状态：掉线的起点、重新上线时可能漏收的时段（断开期间的 @ 腾讯不补发）、终态。不阻塞：写库放到
// 另一个 goroutine（Stop 等它）。只认当前连接报来的。
func (r *Runtime) onState(l *link, st qqbot.Status) {
	now := r.now()
	r.mu.Lock()
	if r.cur != l {
		r.mu.Unlock()
		return
	}
	prev := r.status.State
	if st.State == qqbot.StateTerminal {
		// qqbot 判了终态（封禁、下线、凭据不对……）：和自己判出终态一样停下。长连接自己已经退出了。
		if st.Reason == "" {
			st.Reason = "长连接终态"
		}
		r.cur, r.termLink, r.status, r.downSince = nil, l, st, time.Time{}
		r.mu.Unlock()
		r.spawn(func() { r.persistTerminal(l, st.Reason, int64(st.CloseCode), now) })
		r.d.Log.Warn("QQ：长连接进了终态，停止", "close_code", st.CloseCode)
		return
	}
	r.status = st
	var gap *qqbot.Gap
	switch {
	case st.State == qqbot.StateOnline:
		if !r.gapFrom.IsZero() && prev != qqbot.StateOnline {
			gap = &qqbot.Gap{From: r.gapFrom, To: now}
		}
		r.downSince, r.gapFrom = time.Time{}, time.Time{}
	case prev == qqbot.StateOnline:
		r.downSince, r.gapFrom = now, now
	}
	r.mu.Unlock()
	if gap != nil {
		g := *gap
		r.spawn(func() { r.saveGap(l.appID, g) })
	}
	if st.State == qqbot.StateOnline && prev != qqbot.StateOnline {
		r.requestGrant(grantOnline, "") // 时机 1：上线时查目标群的主动发言授权（不阻塞）
		r.requestPanel(panelStart)      // 指令面板不是这一版、不是现在的目标群时同步（不阻塞，panel.go）
	}
}

// safe 跑一件事；panic 时接住、记一行日志（不记 panic 的值），这一件按失败处理。
func (r *Runtime) safe(where string, fn func()) bool {
	return r.guards.Run(r.d.Log, "qqchan."+where, fn)
}
