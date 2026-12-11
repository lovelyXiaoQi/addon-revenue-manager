package qqbot

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"net/http"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/coder/websocket"

	"arris/internal/guard"
)

// 本文件是到 QQ 网关的长连接（官方“WebSocket 方式”、“通用数据结构”页）：
// 取网关 → 拨号 → Hello → Identify / Resume → READY / RESUMED → 心跳 → 收事件；断线后按关闭码决定
// Resume、重新 Identify 还是停下。平台在没有公网 IP 的虚拟机上，只能主动连出去。

// Intent 是事件订阅的位。
type Intent int64

const (
	// IntentGroupAndC2C：群 @、单聊消息、群进退、好友增删、两种推送开关（1<<25）。
	IntentGroupAndC2C Intent = 1 << 25
	// IntentInteraction：按钮互动（1<<26）。
	IntentInteraction Intent = 1 << 26
)

// 分片固定 [0,1]：一个机器人一条连接，单进程。腾讯要多分片时会回 4010/4011，那时停下。
var defaultShard = [2]int{0, 1}

const (
	opDispatch       = 0
	opHeartbeat      = 1
	opIdentify       = 2
	opResume         = 6
	opReconnect      = 7
	opInvalidSession = 9
	opHello          = 10
	opHeartbeatAck   = 11
)

// 本地策略（官方没给具体数）。
const (
	defaultHandshakeTimeout = 30 * time.Second // 拨号到 Hello、鉴权到 READY / RESUMED 各自的截止
	maxHandshakeFactor      = 4                // 恢复补发有进展时续等，但鉴权到 RESUMED 总共不超过 4 个截止
	writeTimeout            = 10 * time.Second
	readLimit               = 4 << 20
	defaultQueueSize        = 256
	minHeartbeat            = time.Second
	maxHeartbeat            = 10 * time.Minute
	recentKeys              = 512 // 记住最近提交的这么多个 s 的事件键，用来分辨“重复”和“倒退”

	stableAfter        = 5 * time.Minute  // 在线这么久才清失败计数和“连续同因”（刚连上不清）
	shortConn          = 5 * time.Second  // 连上不到这么久就断的算“很快断开”
	shortConnLimit     = 3                // 连续这么多次很快断开……
	shortConnWait      = 60 * time.Second // ……至少等这么久
	invalidSessionWait = 3 * time.Second  // op 9 之后至少等
	tooFastWait        = 60 * time.Second // 4008 之后至少等
	discoveryWait      = 30 * time.Second // 取网关失败之后至少等，再翻倍，最多 discoveryMaxWait
	discoveryMaxWait   = 10 * time.Minute
	storeRetryWait     = 30 * time.Second
	resetJitter        = 10 * time.Second // 配额重置之后再带一点抖动去核实

	dialWindow          = 5 * time.Second // 官方：每 5 秒最多 max_concurrency 个
	defaultDialsPerHour = 6
	defaultDialsPerDay  = 48
	maxSameHandshake    = 3 // 握手阶段同一个原因连续这么多次（中间没有稳定在线）转人工
	maxSameBadFrame     = 5 // 连续这么多条连接都收到解不开的帧转人工
	maxSameTimeout      = 5 // Hello / READY / RESUMED 同一种超时连续这么多次转人工
	maxSameDialRefused  = 2 // 升级被拒（HTTP 401、403）连续这么多次转人工
)

// 常规断线的退避阶梯（取自官方 Node SDK），之后一直 60 秒；每次再加 0～20% 的随机延迟。
var backoffLadder = []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second, 60 * time.Second}

// State 是长连接的状态（给设置页看）。
type State string

const (
	StateOffline      State = "offline"       // 没在运行，或断线后等下次拨号（见 Status.NextAttempt）
	StateConnecting   State = "connecting"    // 取网关、拨号、等 Hello、Identify 后等 READY
	StateResuming     State = "resuming"      // Resume 后等补发结束的 RESUMED
	StateOnline       State = "online"        // READY 或 RESUMED 处理完了
	StateWaitingQuota State = "waiting_quota" // 建会话的配额或本地的小时、日上限用到头了，等窗口
	StateTerminal     State = "terminal"      // 不能自动恢复（Status.Reason）；管理员处理后重新 Start
)

// Status 是长连接当前的状态。时间都来自 StreamOptions.Now。Reason 只有本包写好的几种说法、关闭码和错误码，
// 不含凭据、编号和对方的原文。
type Status struct {
	State       State
	Reason      string    // 终态的原因或最近一次断线的原因
	CloseCode   int       // 最近一次的关闭码（0：没有）
	Since       time.Time // 进入当前状态的时刻
	NextAttempt time.Time // 离线、等配额时下一次拨号的时刻
	LastReady   time.Time // 最近一次 READY
	LastResumed time.Time // 最近一次 RESUMED
	LastAck     time.Time // 最近一次心跳回执
	AckLatency  time.Duration
	// SessionsRemaining 是本地估计的还能建的会话数（腾讯给的数减去本机预扣的），-1 表示还没取到；QuotaResetAt 是
	// 可信的重置时刻（零值：不知道）。
	SessionsRemaining int
	QuotaResetAt      time.Time
	Dials             int  // 这个 Stream 拨号的次数
	Gap               *Gap // 最近一次被迫新建会话时可能漏收事件的时段
	// 异常计数：Duplicates 同一会话里已提交过的同一个事件又来了（没再交给 Handler）；Regressions s 不大于已提交的、
	// 但不是同一个事件（照样交给 Handler，不提交）；Isolated 解析或 Handler panic 被隔离的条数；NoSeq 缺 s 的分发事件
	// （交给了 Handler，但断线后不能靠 Resume 找回）。
	Duplicates, Regressions, Isolated, NoSeq int
	// Early 是鉴权之前、或新建会话的 READY 之前收到的分发事件：不交给 Handler、不提交（还没有会话）。
	Early int
}

// Gap 是可能漏收事件的时段：旧会话最后提交的时刻到新会话 READY。
type Gap struct{ From, To time.Time }

// ResumePoint 是恢复点：同一个 AppID、分片、意图下，用 SessionID + Seq 发 Resume，腾讯补发 Seq 之后的事件。
// 上层可以在处理事件的事务里存它（见 Event.Session、Event.Seq），进程重启后通过 StreamOptions.Resume 交回来。
type ResumePoint struct {
	AppID     string
	SessionID string
	Seq       int64 // 已提交的 s；0 表示没有，不能 Resume
	Intents   Intent
	Shard     [2]int
	At        time.Time // 最后一次提交的时刻
}

func (p ResumePoint) complete() bool { return p.SessionID != "" && p.Seq > 0 }

// StreamOptions 是长连接的设置。只有 Handler 必填。
//
// 回调（Handler、OnState、Trace）的约定：Handler 收到的 ctx 在 Stop 时取消，必须尽快返回（落库、发请求都要带这个
// ctx）；不遵守时 Stop 会一直等它。OnState、Trace 同步执行，不要阻塞。回调里要停止长连接只能调 RequestStop，
// 或者调 Stop（本包认得出是从自己的回调里调的，只发停止请求、不等待）；不要在回调另起的 goroutine 里调 Stop 再等它。
type StreamOptions struct {
	// Intents 为 0 时是 IntentGroupAndC2C。
	Intents Intent
	// Handler 按收到的次序、一次一个地处理分发事件（含 READY、RESUMED 和不认识的 t）。返回 nil 后这条的 s 才算提交；
	// READY、RESUMED 也是 Handler 成功之后才公布（恢复点、在线状态）。返回错误（比如落不了库）时断开连接，从上一个
	// 提交的 s 恢复，这条会再来一次。普通事件的 Handler panic 时这一条隔离（算已提交，Status.Isolated 加一）；READY、
	// RESUMED 的 panic 按失败处理。
	Handler func(ctx context.Context, ev *Event) error
	// Resume 是上次进程留下的恢复点（与 AppID、分片、意图都对得上才用）。
	Resume *ResumePoint
	// Quota 为 nil 时只记在内存里。几个 Stream 用同一个机器人时传同一个。
	Quota QuotaStore
	// Budget（可选）是几个 Stream 共用的建连次数上限；用完进终态。
	Budget *DialBudget
	// 本地自动拨号的滚动上限，0 时是每小时 6 次、每 24 小时 48 次。
	MaxDialsPerHour, MaxDialsPerDay int
	// AllowGateway（测试用，可为 nil）代替 ValidGatewayURL 判断网关地址能不能用。生产环境不要设。
	AllowGateway func(raw string) bool
	// OnState（可选）在状态变化时调用，可能来自不同的 goroutine。
	OnState func(Status)
	// Trace（可选）记协议层的每一步（探测工具用），可能来自不同的 goroutine。内容只有本包认识的事件名、
	// 固定的说法、数字和类型，不含凭据、编号、对方的原文和键名。
	Trace func(Trace)
	// Logger 为 nil 时不记日志。日志只有阶段、关闭码、等待时长。
	Logger *slog.Logger
	Now    func() time.Time
	// Sleep 等 d（或 ctx 结束）。退避、配额窗口都经过它，测试里可以换掉。
	Sleep func(ctx context.Context, d time.Duration) error
	// Jitter 返回 [0,1) 的随机数。
	Jitter func() float64
}

// TraceKind 是 Trace 记的是哪一步。
type TraceKind string

const (
	TraceSample          TraceKind = "sample"           // 取了 /gateway/bot（Value：成功 / 失败）
	TraceDial            TraceKind = "dial"             // 开始拨号（Value：identify / resume）
	TraceDialFailed      TraceKind = "dial_failed"      // 拨号失败（Value：原因）
	TraceHello           TraceKind = "hello"            // 收到 op 10（Latency：腾讯给的心跳周期）
	TraceIdentify        TraceKind = "identify"         // 发出 op 2（Value：意图）
	TraceResume          TraceKind = "resume"           // 发出 op 6（Seq）
	TraceHeartbeat       TraceKind = "heartbeat"        // 发出 op 1（Value：d，null 或数字）
	TraceAck             TraceKind = "ack"              // 收到 op 11（Latency；Value 为 unexpected 时是没在等回执）
	TraceDispatch        TraceKind = "dispatch"         // 收到 op 0（Type、Seq）
	TraceServerHeartbeat TraceKind = "server_heartbeat" // 收到腾讯发来的 op 1
	TraceReconnect       TraceKind = "reconnect"        // 收到 op 7
	TraceInvalidSession  TraceKind = "invalid_session"  // 收到 op 9（Value：d 是 true / false / 别的）
	TraceUnknownOp       TraceKind = "unknown_op"       // 收到不认识的 op
	TraceBadFrame        TraceKind = "bad_frame"        // 收到解不开的帧
	TraceDuplicate       TraceKind = "duplicate"        // 同一会话里已提交过的同一个事件，没再交给 Handler
	TraceRegression      TraceKind = "regression"       // s 不大于已提交的另一个事件：交给 Handler，不提交
	TraceEarly           TraceKind = "early"            // 握手没走完（鉴权之前，或新建会话的 READY 之前）收到的分发事件：没交出
	TraceHandlerPanic    TraceKind = "handler_panic"    // 解析（Value：parse）或 Handler（Value：handler）panic，这一条隔离
	TraceOnline          TraceKind = "online"           // READY / RESUMED 处理完（Value：ready / resumed）
	TraceClosed          TraceKind = "closed"           // 连接结束（Code：关闭码；Value：原因）
	TraceWait            TraceKind = "wait"             // 下次拨号前要等（Latency；Value：原因）
)

// Trace 是协议层的一步。Type 只有本包认识的事件名（不认识的写 unknown）；Shape 只有类型和数量，没有键名。
type Trace struct {
	At      time.Time
	Conn    int // 第几条连接（这个 Stream 里从 1 起）
	Kind    TraceKind
	Op      int
	Type    string
	Seq     int64
	HasSeq  bool
	Value   string
	Code    int
	Latency time.Duration
	Shape   string
	Bytes   int
}

// Stream 是到 QQ 网关的长连接（一个机器人一条，分片 [0,1]）。用 NewStream 创建，Start 启动，Stop 停止，
// Status 看状态。可以在多个 goroutine 里调用这些方法。
type Stream struct {
	c    *Client
	opts StreamOptions

	// 测试里改小。
	handshakeTimeout time.Duration
	minBeat          time.Duration
	queueSize        int

	g guard.Guard

	mu         sync.Mutex
	status     Status
	point      ResumePoint
	recent     map[int64]string // 当前会话最近提交的 s → 事件键
	recentSeqs []int64
	pendingGap time.Time // 清掉恢复点时记下旧会话最后提交的时刻，下一个 READY 处理成功时用它填 Gap
	adopted    bool      // 已经看过 opts.Resume
	gen        int
	cancel     context.CancelFunc
	done       chan struct{}

	cbMu sync.Mutex
	cbG  map[int64]int // 正在执行回调的 goroutine
}

// NewStream 返回一个还没启动的长连接。
func NewStream(c *Client, opts StreamOptions) *Stream {
	if opts.Intents == 0 {
		opts.Intents = IntentGroupAndC2C
	}
	if opts.Quota == nil {
		opts.Quota = &MemoryQuota{}
	}
	if opts.MaxDialsPerHour <= 0 {
		opts.MaxDialsPerHour = defaultDialsPerHour
	}
	if opts.MaxDialsPerDay <= 0 {
		opts.MaxDialsPerDay = defaultDialsPerDay
	}
	if opts.Now == nil {
		opts.Now = time.Now
	}
	if opts.Sleep == nil {
		opts.Sleep = sleepCtx
	}
	if opts.Jitter == nil {
		opts.Jitter = rand.Float64
	}
	s := &Stream{c: c, opts: opts, handshakeTimeout: defaultHandshakeTimeout, minBeat: minHeartbeat, queueSize: defaultQueueSize,
		cbG: map[int64]int{}}
	s.status = Status{State: StateOffline, Since: opts.Now(), SessionsRemaining: -1}
	return s
}

// Start 在后台启动长连接。已经在运行时返回错误；Stop 或进入终态之后可以再 Start。ctx 结束等于 Stop。
func (s *Stream) Start(ctx context.Context) error {
	if s.opts.Handler == nil {
		return errors.New("没有设置事件处理")
	}
	s.mu.Lock()
	if s.done != nil {
		select {
		case <-s.done:
		default:
			s.mu.Unlock()
			return errors.New("长连接已经在运行")
		}
	}
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	s.cancel, s.done = cancel, done
	s.status.Reason, s.status.CloseCode = "", 0
	s.mu.Unlock()
	go func() {
		defer close(done)
		defer cancel()
		s.loop(ctx)
	}()
	return nil
}

// RequestStop 只发停止请求、不等待（回调里用它）。之后用 Done 等后台退出。
func (s *Stream) RequestStop() {
	s.mu.Lock()
	cancel := s.cancel
	s.mu.Unlock()
	if cancel != nil {
		cancel()
	}
}

// Stop 停止并等后台退出：取消等待和拨号，断开连接（不发关闭帧，会话留着下次 Resume），正在处理的事件的 ctx 被取消。
// 没在运行时什么也不做。从本 Stream 的回调里调用时只发停止请求、不等待（等的话就是等自己）。
func (s *Stream) Stop() {
	s.mu.Lock()
	cancel, done := s.cancel, s.done
	s.mu.Unlock()
	if cancel == nil {
		return
	}
	cancel()
	if s.inCallback() {
		return
	}
	<-done
}

// Done 在后台退出（Stop 或进入终态）时关闭；还没 Start 过时返回 nil。
func (s *Stream) Done() <-chan struct{} {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.done
}

// Status 返回当前状态。
func (s *Stream) Status() Status {
	s.mu.Lock()
	defer s.mu.Unlock()
	st := s.status
	if st.Gap != nil {
		g := *st.Gap
		st.Gap = &g
	}
	return st
}

// ResumePoint 返回当前的恢复点（只有 READY、RESUMED 处理成功之后的）；没有时 nil。
func (s *Stream) ResumePoint() *ResumePoint {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.point.SessionID == "" {
		return nil
	}
	p := s.point
	return &p
}

func (s *Stream) now() time.Time { return s.opts.Now() }

func (s *Stream) sleep(ctx context.Context, d time.Duration) {
	_ = s.opts.Sleep(ctx, d)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (s *Stream) gatewayOK(raw string) bool {
	if s.opts.AllowGateway != nil {
		return s.opts.AllowGateway(raw)
	}
	return ValidGatewayURL(raw)
}

// ───────────────────────── 回调 ─────────────────────────

// goid 是当前 goroutine 的编号（runtime.Stack 第一行“goroutine N [”）。只用来认出“回调里调了 Stop”。
func goid() int64 {
	var buf [64]byte
	b := buf[:runtime.Stack(buf[:], false)]
	b = b[min(len(b), len("goroutine ")):]
	if i := strings.IndexByte(string(b), ' '); i > 0 {
		b = b[:i]
	}
	id, _ := strconv.ParseInt(string(b), 10, 64)
	return id
}

// callback 执行一个回调，执行期间记下这个 goroutine（Stop 从这里调用时不等待）。
func (s *Stream) callback(fn func()) {
	id := goid()
	s.cbMu.Lock()
	s.cbG[id]++
	s.cbMu.Unlock()
	defer func() {
		s.cbMu.Lock()
		if s.cbG[id]--; s.cbG[id] <= 0 {
			delete(s.cbG, id)
		}
		s.cbMu.Unlock()
	}()
	fn()
}

func (s *Stream) inCallback() bool {
	id := goid()
	s.cbMu.Lock()
	defer s.cbMu.Unlock()
	return s.cbG[id] > 0
}

func (s *Stream) trace(t Trace) {
	if s.opts.Trace == nil {
		return
	}
	if t.At.IsZero() {
		t.At = s.now()
	}
	s.g.Run(s.opts.Logger, "qqbot.Stream.Trace", func() { s.callback(func() { s.opts.Trace(t) }) })
}

// update 在锁里改状态，状态变了就通知。
func (s *Stream) update(fn func(st *Status)) {
	s.mu.Lock()
	before := s.status.State
	fn(&s.status)
	if s.status.State != before {
		s.status.Since = s.now()
	}
	st := s.status
	s.mu.Unlock()
	if st.State != before && s.opts.OnState != nil {
		s.g.Run(s.opts.Logger, "qqbot.Stream.OnState", func() { s.callback(func() { s.opts.OnState(st) }) })
	}
}

func (s *Stream) count(fn func(st *Status)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	fn(&s.status)
}

func (s *Stream) log(level slog.Level, msg string, args ...any) {
	if s.opts.Logger != nil {
		s.opts.Logger.Log(context.Background(), level, msg, args...)
	}
}

// ───────────────────────── 后台主循环 ─────────────────────────

// supervisor 是主循环自己的计数（只有主循环的 goroutine 用）。
type supervisor struct {
	failures    int       // 连续失败（稳定在线 stableAfter 才清）
	short       int       // 连续很快断开的次数
	cause       string    // 上一次断开的原因（关闭码、op 9、协议错误……）
	causeN      int       // 同一个原因连续出现了几次（换了原因从 1 起；稳定在线才清）
	op9Retried  bool      // op 9 d=true 已经用同一个恢复点重试过一次（上线后清）
	notBefore   time.Time // 下一次拨号不早于
	discoveryN  int       // 连续取网关失败
	forceSample bool      // 下一轮先重新取网关（连续拨号失败、记账里的地址不合规）
}

func (s *Stream) loop(ctx context.Context) {
	defer s.update(func(st *Status) {
		if st.State != StateTerminal {
			st.State, st.NextAttempt = StateOffline, time.Time{}
		}
	})
	s.adoptResume()
	sv := &supervisor{}
	for ctx.Err() == nil {
		stop := false
		if !s.g.Run(s.opts.Logger, "qqbot.Stream", func() { stop = s.step(ctx, sv) }) {
			// 程序错误：按一次失败退避，别马上再来。
			sv.failures++
			sv.notBefore = s.now().Add(s.backoff(sv))
		}
		if stop {
			return
		}
	}
}

// adoptResume 第一次启动时接过上次进程留下的恢复点。
func (s *Stream) adoptResume() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.adopted {
		return
	}
	s.adopted = true
	r := s.opts.Resume
	if r == nil || r.AppID != s.c.appID || r.SessionID == "" {
		return
	}
	if r.Intents != s.opts.Intents || r.Shard != defaultShard || r.Seq <= 0 {
		// 换了订阅、分片或缺序号：只能新建会话，旧会话最后提交之后的事件可能漏收。
		s.pendingGap = r.At
		return
	}
	s.point = *r
}

// reservation 是一次“检查各道闸门、能拨就预扣”的结果。
type reservation struct {
	ok        bool
	sample    bool
	wait      time.Time
	why       waitReason
	url       string
	budgetOut bool // 建连上限用完了（这次没扣会话记账）
}

// reserve 在记账的锁里看最新的记账：要重新取样、要等、还是预扣一次。建连上限（Budget）也在同一次决定里扣：
// 上限用完时不扣会话记账，免得两个 Stream 抢最后一个名额时多扣一次。
func (s *Stream) reserve(ctx context.Context, sv *supervisor, now time.Time) (reservation, error) {
	var res reservation
	var seen QuotaLedger
	err := s.opts.Quota.UpdateQuota(ctx, func(q *QuotaLedger) error {
		if q.AppID != s.c.appID {
			*q = QuotaLedger{AppID: s.c.appID}
		}
		b := quotaBook{*q}
		b.prune(now)
		defer func() { *q, seen = b.QuotaLedger, b.QuotaLedger }()
		if sv.forceSample || !b.trusted(now, s.gatewayOK) {
			res.sample = true
			return nil
		}
		at, why := b.nextDial(now, sv.notBefore, s.opts.MaxDialsPerHour, s.opts.MaxDialsPerDay, s.opts.Jitter())
		if at.After(now) {
			res.wait, res.why = at, why
			return nil
		}
		if bud := s.opts.Budget; bud != nil && !bud.take() {
			res.budgetOut = true
			return nil
		}
		b.Dials = append(b.Dials, now)
		b.Remaining--
		res.ok, res.url = true, b.URL
		return nil
	})
	if err == nil {
		s.syncQuota(seen)
	}
	return res, err
}

// refund 退回 at 那次预扣（连调用凭证都没换到，没有真的去拨号）。
func (s *Stream) refund(ctx context.Context, at time.Time) {
	var seen QuotaLedger
	err := s.opts.Quota.UpdateQuota(ctx, func(q *QuotaLedger) error {
		for i, t := range q.Dials {
			if t.Equal(at) {
				q.Dials = append(q.Dials[:i:i], q.Dials[i+1:]...)
				q.Remaining++
				break
			}
		}
		seen = *q
		return nil
	})
	if err == nil {
		s.syncQuota(seen)
	}
	if b := s.opts.Budget; b != nil {
		b.refund()
	}
}

func (s *Stream) syncQuota(q QuotaLedger) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if q.Total > 0 {
		s.status.SessionsRemaining = q.Remaining
		s.status.QuotaResetAt = time.Time{}
		if q.ResetKnown {
			s.status.QuotaResetAt = q.ResetAt
		}
	}
}

// step 走一轮：要取网关就取；没到时间就等；到了就预扣、拨号、跑一条连接，再决定下一步。返回 true 时退出。
func (s *Stream) step(ctx context.Context, sv *supervisor) (stop bool) {
	now := s.now()
	if b := s.opts.Budget; b != nil && b.Left() <= 0 {
		return s.terminal(ReasonDialBudget, 0)
	}
	r, err := s.reserve(ctx, sv, now)
	if err != nil {
		if ctx.Err() != nil {
			return true
		}
		s.update(func(st *Status) {
			st.State, st.Reason, st.NextAttempt = StateOffline, "会话记账读写失败", now.Add(storeRetryWait)
		})
		s.log(slog.LevelWarn, "QQ 长连接的会话记账读写失败，暂不拨号")
		s.sleep(ctx, storeRetryWait)
		return false
	}
	switch {
	case r.budgetOut:
		return s.terminal(ReasonDialBudget, 0)
	case r.sample:
		sv.forceSample = false
		return s.sample(ctx, sv)
	case !r.wait.IsZero():
		state := StateOffline
		if r.why == waitQuota || r.why == waitHour || r.why == waitDay {
			state = StateWaitingQuota
		}
		s.update(func(st *Status) { st.State, st.NextAttempt = state, r.wait })
		s.trace(Trace{Kind: TraceWait, Latency: r.wait.Sub(now), Value: string(r.why)})
		s.sleep(ctx, r.wait.Sub(now))
		return false
	}
	plan := s.plan(r.url)
	res := s.connect(ctx, plan)
	if res.kind == endToken {
		s.refund(context.WithoutCancel(ctx), now)
	}
	if ctx.Err() != nil {
		return true
	}
	return s.decide(sv, plan, res)
}

// sample 取 /gateway/bot。失败时自己等；凭据不对、网关地址不合规时进终态。
func (s *Stream) sample(ctx context.Context, sv *supervisor) (stop bool) {
	s.update(func(st *Status) { st.State, st.NextAttempt = StateConnecting, time.Time{} })
	g, err := s.c.GatewayBot(ctx)
	if ctx.Err() != nil {
		return true
	}
	now := s.now()
	problem := ""
	switch {
	case err != nil && (KindOf(err) == KindAuth || httpStatus(err) == http.StatusUnauthorized):
		return s.terminal("取网关失败："+apiErrorText(err), 0)
	case err != nil:
		problem = "取网关失败：" + apiErrorText(err)
	case !s.gatewayOK(g.URL):
		return s.terminal("网关地址不是腾讯的 wss 地址", 0)
	case !validSample(g):
		problem = "网关的会话配额不合规"
	}
	if problem == "" {
		q, err := recordSample(ctx, s.opts.Quota, s.c.appID, g, now)
		if err != nil {
			if ctx.Err() != nil {
				return true
			}
			problem = "会话记账读写失败"
		} else {
			s.syncQuota(q)
		}
	}
	if problem != "" {
		s.trace(Trace{Kind: TraceSample, Value: "失败"})
		sv.discoveryN++
		wait := min(discoveryWait<<min(sv.discoveryN-1, 8), discoveryMaxWait)
		s.update(func(st *Status) { st.State, st.Reason, st.NextAttempt = StateOffline, problem, now.Add(wait) })
		s.log(slog.LevelWarn, "QQ 长连接取网关失败", "wait", wait.String())
		s.sleep(ctx, wait)
		return false
	}
	sv.discoveryN = 0
	s.trace(Trace{Kind: TraceSample, Value: "成功"})
	return false
}

func apiErrorText(err error) string {
	var ae *APIError
	if errors.As(err, &ae) {
		switch {
		case ae.Code != 0:
			return "错误码 " + strconv.FormatInt(ae.Code, 10)
		case ae.Kind == KindRedirect:
			return "重定向（没有跟随）"
		case ae.HTTPStatus != 0:
			return "HTTP " + strconv.Itoa(ae.HTTPStatus)
		case ae.Kind == KindNetwork:
			return NetworkClass(err)
		}
	}
	return "未知错误"
}

func httpStatus(err error) int {
	var ae *APIError
	if errors.As(err, &ae) {
		return ae.HTTPStatus
	}
	return 0
}

type connPlan struct {
	gen     int
	url     string
	intents Intent
	resume  *ResumePoint // nil：Identify
}

func (s *Stream) plan(url string) connPlan {
	s.mu.Lock()
	s.gen++
	p := connPlan{gen: s.gen, url: url, intents: s.opts.Intents}
	if s.point.complete() && s.point.AppID == s.c.appID && s.point.Intents == s.opts.Intents && s.point.Shard == defaultShard {
		r := s.point
		p.resume = &r
	}
	s.status.Dials++
	s.mu.Unlock()
	state := StateConnecting
	if p.resume != nil {
		state = StateResuming
	}
	s.update(func(st *Status) { st.State, st.NextAttempt = state, time.Time{} })
	return p
}

func (s *Stream) backoff(sv *supervisor) time.Duration {
	d := backoffLadder[min(max(sv.failures, 1), len(backoffLadder))-1]
	return d + time.Duration(s.opts.Jitter()*0.2*float64(d))
}

// clearPoint 清掉恢复点（下一次 Identify），记下可能漏收的起点（持有 s.mu）。
func (s *Stream) clearPoint() {
	if s.point.SessionID != "" && s.pendingGap.IsZero() {
		s.pendingGap = s.point.At
		if s.pendingGap.IsZero() {
			s.pendingGap = s.now()
		}
	}
	s.point = ResumePoint{}
	s.recent, s.recentSeqs = nil, nil
}

func (s *Stream) terminal(reason string, code int) bool {
	s.update(func(st *Status) {
		st.State, st.Reason, st.CloseCode, st.NextAttempt = StateTerminal, reason, code, time.Time{}
	})
	s.log(slog.LevelError, "QQ 长连接停止，需要人工处理", "reason", reason, "code", code)
	return true
}

// causeOf 是“连续同因”的原因键：关闭码按码分；新建会话被 op 9 拒和恢复时的 op 9 分开；协议错误、握手超时、拨号失败
// 按具体原因分（不同的协议错误不合在一起数）；其余按结束的类别。
func causeOf(p connPlan, r connResult) string {
	switch r.kind {
	case endClosed:
		return "close:" + strconv.Itoa(r.code)
	case endInvalidSession:
		if p.resume == nil && !r.online {
			return "op9:identify"
		}
		return "op9"
	case endProtocol, endHandshakeTimeout, endDial:
		return "end:" + strconv.Itoa(int(r.kind)) + ":" + r.reason
	}
	return "end:" + strconv.Itoa(int(r.kind))
}

// decide 按这条连接怎么结束的，决定下一步：Resume、清掉恢复点重新 Identify，还是停下；算出至少要等多久。
// “连续”指同一个原因接连出现、中间没有稳定在线（在线满 stableAfter）；换了原因重新计数。
func (s *Stream) decide(sv *supervisor, p connPlan, r connResult) (stop bool) {
	now := s.now()
	if r.online && r.ended.Sub(r.onlineAt) >= stableAfter {
		sv.failures, sv.cause, sv.causeN = 0, "", 0
	}
	if r.online {
		sv.op9Retried = false
	}
	if cause := causeOf(p, r); cause == sv.cause {
		sv.causeN++
	} else {
		sv.cause, sv.causeN = cause, 1
	}
	sv.failures++
	if r.ended.Sub(r.started) < shortConn {
		sv.short++
	} else {
		sv.short = 0
	}
	wait := s.backoff(sv)
	if sv.short >= shortConnLimit {
		wait = max(wait, shortConnWait)
	}
	keep := true
	reason := r.reason
	switch r.kind {
	case endToken:
		if KindOf(r.err) == KindAuth {
			return s.terminal("换调用凭证失败："+apiErrorText(r.err), 0)
		}
	case endTLS, endRateLimited:
		return s.terminal(r.reason, 0)
	case endDial:
		if r.refused && sv.causeN >= maxSameDialRefused {
			return s.terminal(r.reason, 0)
		}
		if sv.causeN >= 3 {
			sv.forceSample = true // 网关地址可能换了：重新取一次（配额照旧按较小值）
		}
	case endHandshakeTimeout:
		if sv.causeN >= maxSameTimeout {
			return s.terminal("握手连续超时："+r.reason, 0)
		}
	case endClosed:
		pol := closePolicyFor(r.code)
		reason = fmt.Sprintf("关闭码 %d：%s", r.code, pol.text)
		if pol.act == actStop {
			return s.terminal(reason, r.code)
		}
		if pol.once && sv.causeN >= 2 {
			return s.terminal(fmt.Sprintf("关闭码 %d 连续出现：%s", r.code, pol.text), r.code)
		}
		if pol.act == actIdentify {
			keep = false
		}
		if pol.dropToken {
			s.c.dropToken(r.token)
		}
		wait = max(wait, pol.minWait)
	case endInvalidSession:
		// d=true 且有完整的恢复点：用它再试一次 Resume；false、缺失、不是布尔或再次被拒：清掉，重新 Identify。
		wait = max(wait, invalidSessionWait)
		s.mu.Lock()
		complete := s.point.complete()
		s.mu.Unlock()
		if r.resumable && complete && !sv.op9Retried {
			sv.op9Retried = true
		} else {
			keep = false
		}
		if sv.cause == "op9:identify" && sv.causeN >= maxSameHandshake {
			return s.terminal("新建会话连续被判失效（op 9）", 0)
		}
	case endProtocol:
		if sv.causeN >= maxSameHandshake { // 同一个协议错误连续出现
			return s.terminal("握手连续出错："+r.reason, 0)
		}
	case endBadFrame:
		if sv.causeN >= maxSameBadFrame {
			return s.terminal("连续收到解不开的帧", 0)
		}
	}
	sv.notBefore = now.Add(wait)
	s.mu.Lock()
	if !keep {
		s.clearPoint()
	}
	s.mu.Unlock()
	s.update(func(st *Status) {
		st.State, st.Reason, st.CloseCode, st.NextAttempt = StateOffline, reason, r.code, sv.notBefore
	})
	s.log(slog.LevelWarn, "QQ 长连接断开", "conn", p.gen, "reason", reason, "code", r.code, "resume", keep, "wait", wait.String())
	return false
}

// ───────────────────────── 关闭码 ─────────────────────────

type closeAct int

const (
	actResume   closeAct = iota // 有恢复点 Resume，否则 Identify
	actIdentify                 // 清恢复点，Identify
	actStop                     // 不自动重试
)

type closePolicy struct {
	act       closeAct
	minWait   time.Duration
	once      bool // 同一个码连着第二次（中间没有稳定在线）就停
	dropToken bool
	text      string
}

// closePolicyFor 是关闭码决策表（规格第 4 节；官方“WebSocket 方式”页逐码的“可 Resume / 可 Identify”）。
// 官方表禁止重试的码都停；表外的码最多有限恢复一次，再出现就停下待查。
func closePolicyFor(code int) closePolicy {
	switch {
	case code == 4001:
		return closePolicy{act: actStop, text: "无效的 opcode"}
	case code == 4002:
		return closePolicy{act: actStop, text: "无效的 payload"}
	case code == 4003:
		return closePolicy{act: actIdentify, once: true, text: "尚未鉴权"}
	case code == 4004:
		return closePolicy{act: actResume, once: true, dropToken: true, text: "鉴权失败（换凭证之后仍失败就停）"}
	case code == 4005:
		return closePolicy{act: actStop, text: "重复鉴权"}
	case code == 4006:
		return closePolicy{act: actIdentify, text: "session_id 失效"}
	case code == 4007:
		return closePolicy{act: actIdentify, text: "seq 无效，可能漏收"}
	case code == 4008:
		return closePolicy{act: actResume, minWait: tooFastWait, text: "发送过快"}
	case code == 4009:
		return closePolicy{act: actResume, text: "连接到期"}
	case code == 4010:
		return closePolicy{act: actStop, text: "分片参数无效"}
	case code == 4011:
		return closePolicy{act: actStop, text: "分片承载过多，需要多分片部署"}
	case code == 4012:
		return closePolicy{act: actStop, text: "version 无效"}
	case code == 4013:
		return closePolicy{act: actStop, text: "intents 无效"}
	case code == 4014:
		return closePolicy{act: actStop, text: "intents 未获授权"}
	case code >= 4900 && code <= 4913:
		return closePolicy{act: actIdentify, text: "腾讯内部错误"}
	case code == 4914:
		return closePolicy{act: actStop, text: "机器人已下架，只能连沙箱环境"}
	case code == 4915:
		return closePolicy{act: actStop, text: "机器人被封禁"}
	case code == 4000:
		return closePolicy{act: actResume, once: true, text: "未知错误"}
	case code == 1000 || code == 1001 || code == 1005 || code == 1006 || code == 1011 || code == 1012 || code == 1013 || code == 1014:
		return closePolicy{act: actResume, text: "传输层关闭"}
	}
	return closePolicy{act: actResume, once: true, text: "不认识的关闭码"}
}

// DescribeCloseCode 返回关闭码的说明，known 表示在决策表里（表外的码按“不认识”处理）。
func DescribeCloseCode(code int) (text string, known bool) {
	p := closePolicyFor(code)
	return p.text, p.text != "不认识的关闭码"
}

// FatalCloseCode：这个关闭码表示机器人或配置出了要人处理的问题（下架、封禁、意图无权限、协议或配置错误），
// 官方表里不许 Resume 也不许 Identify。
func FatalCloseCode(code int) bool { return closePolicyFor(code).act == actStop }

// ───────────────────────── 一条连接 ─────────────────────────

type endKind int

const (
	endLocal endKind = iota
	endToken
	endDial
	endTLS
	endClosed
	endNetwork
	endNoAck
	endHandshakeTimeout
	endReconnect
	endInvalidSession
	endBadFrame
	endProtocol
	endHandler
	endQueueFull
	endRateLimited // 升级（握手）被限频：HTTP 429
)

type connEnd struct {
	kind      endKind
	code      int
	resumable bool
	refused   bool // 拨号时升级被拒（HTTP 401、403）
	reason    string
}

type connResult struct {
	connEnd
	err      error
	token    string // 这条连接用的调用凭证（4004 时扔掉它）；不往外给
	started  time.Time
	ended    time.Time
	online   bool
	onlineAt time.Time
}

func (s *Stream) connect(ctx context.Context, p connPlan) (res connResult) {
	res.started = s.now()
	defer func() {
		res.ended = s.now()
		s.trace(Trace{Conn: p.gen, Kind: TraceClosed, Code: res.code, Value: res.reason})
	}()
	if !s.gatewayOK(p.url) { // 防呆：reserve 已经校验过
		res.connEnd = connEnd{kind: endDial, reason: "网关地址不合规"}
		return res
	}
	tok, err := s.c.accessToken(ctx)
	if err != nil {
		res.connEnd, res.err = connEnd{kind: endToken, reason: "换调用凭证失败：" + apiErrorText(err)}, err
		return res
	}
	res.token = tok
	mode := "identify"
	if p.resume != nil {
		mode = "resume"
	}
	s.trace(Trace{Conn: p.gen, Kind: TraceDial, Value: mode})
	dctx, cancel := context.WithTimeout(ctx, s.handshakeTimeout)
	// 不跟随重定向：被重定向到别的主机或明文 ws 都不行（noRedirect 让 3xx 直接成为拨号失败）。
	conn, resp, err := websocket.Dial(dctx, p.url, &websocket.DialOptions{HTTPClient: noRedirect(s.c.httpClient())})
	cancel()
	if err != nil {
		res.connEnd = classifyDialError(ctx, err, resp)
		s.trace(Trace{Conn: p.gen, Kind: TraceDialFailed, Value: res.reason})
		return res
	}
	conn.SetReadLimit(readLimit)
	c := &wsConn{
		s: s, p: p, conn: conn, token: tok,
		queue: make(chan frame, s.queueSize), hello: make(chan struct{}), online: make(chan struct{}),
		progress: make(chan struct{}, 1), done: make(chan struct{}), authDone: make(chan struct{}),
	}
	if p.resume != nil {
		// 恢复的连接：腾讯已经知道这个序号，RESUMED 之前的心跳也带它。
		c.lastSeq, c.hasLastSeq = p.resume.Seq, true
	}
	c.run(ctx)
	res.connEnd = c.end
	c.mu.Lock()
	res.online, res.onlineAt = c.isOnline, c.onlineAt
	c.mu.Unlock()
	return res
}

// classifyDialError 把拨号失败说成一句固定的话（不带地址：错误文字里可能有完整的 URL）。TLS 证书校验失败单列，是配置故障。
func classifyDialError(ctx context.Context, err error, resp *http.Response) connEnd {
	class := NetworkClass(err)
	switch {
	case ctx.Err() != nil:
		return connEnd{kind: endLocal, reason: "已停止"}
	case class == "TLS 证书校验失败":
		return connEnd{kind: endTLS, reason: "网关的 TLS 证书校验失败"}
	case resp != nil && resp.StatusCode >= 300 && resp.StatusCode <= 399:
		return connEnd{kind: endDial, reason: "连接网关失败：重定向（没有跟随）"}
	case resp != nil && resp.StatusCode == http.StatusTooManyRequests:
		// 升级被限频：停下，不再拨（再拨只会继续撞限频、耗配额）。
		return connEnd{kind: endRateLimited, reason: "连接网关被限频（HTTP 429）"}
	case resp != nil && (resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden):
		return connEnd{kind: endDial, refused: true, reason: "连接网关被拒绝：HTTP " + strconv.Itoa(resp.StatusCode)}
	case resp != nil && resp.StatusCode != http.StatusSwitchingProtocols:
		return connEnd{kind: endDial, reason: "连接网关失败：HTTP " + strconv.Itoa(resp.StatusCode)}
	}
	return connEnd{kind: endDial, reason: "连接网关失败：" + class}
}
