package notify

import (
	"context"
	"database/sql"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"arris/internal/accounts"
	"arris/internal/db"
	"arris/internal/flow"
	"arris/internal/guard"
	"arris/internal/netease"
	"arris/internal/pending"
	"arris/internal/secret"
)

// AuditFunc 记一行审计日志。实现由 HTTP 层提供（internal/api 的 AuditHook），操作人、来源和时间由它决定。
// 由人发起的修改（渠道、设置、手动重发）在自己的事务里、写成功之后调用它恰好一次，q 就是这个事务；测试渠道在发完之后
// 调用，q 是库本身。
type AuditFunc func(ctx context.Context, q db.Querier, action, target string, detail any) error

// 审计动作。
const (
	ActionChannelCreated = "settings.notify_channel_created"
	ActionChannelUpdated = "settings.notify_channel_updated"
	ActionChannelDeleted = "settings.notify_channel_deleted"
	ActionChannelTested  = "settings.notify_channel_tested"
	ActionSettings       = "settings.notify_updated"
	ActionResent         = "settings.notify_resent"
)

// Service 是通知：发现要通知的事、落库、按渠道发送，以及管理渠道和设置。用 New 创建，导出的字段在 Start 和第一次
// 使用之前设好，之后不要再改。可以被多个 goroutine 同时使用。
type Service struct {
	DB  *sql.DB
	Box *secret.Box
	// Finder 是待处理事项的判断（与总览共用），也提供账号、组件、流水、账本的读取。
	Finder *pending.Finder
	Now    func() time.Time
	Log    *slog.Logger
	// Audit 是审计回调；nil 时不记（只在测试里）。
	Audit AuditFunc
	// PublicOrigin 是平台对外的地址（config.PublicOrigin），消息里的链接用它；为空时消息不带链接。
	PublicOrigin string
	// FeishuTestBase 不为空时，飞书的请求改发到这个本机地址（只用于测试，见 CheckTestBase），并且不再检查对方的 IP。
	FeishuTestBase string
	// Netease 是从网易读审核反馈、站内消息列表、首页新闻的地方（*accounts.Manager）。nil 时不读：不看站内消息和新闻，
	// 审核未通过、系统下架的通知不带原因。
	Netease NeteaseReader
	// 以下为 0 时取 Default* 的值（测试里调小）。
	SendTimeout   time.Duration
	Gather        time.Duration
	Cooldown      time.Duration
	WatchEvery    time.Duration
	DispatchEvery time.Duration
	InboxEvery    time.Duration
	MailEvery     time.Duration
	NewsEvery     time.Duration
	ReasonWait    time.Duration
	ReasonTimeout time.Duration
	// SendGap 是同一个渠道两条消息之间至少隔多久；0 取 DefaultSendGap，负数表示不隔（测试）。
	SendGap time.Duration
	// QQHealth（可选）是 QQ 机器人此刻的问题（internal/qqchan 的运行时给）：每一轮对照时问一次，有问题发 qq_down 到别的
	// 渠道，好了发 qq_recovered。nil 时不看。
	QQHealth func() QQHealth
	// QQWake（可选）在有新的通知、送达记录可能要发时调用（不能阻塞）：QQ 的运行时借此在有可用的回复锚点时马上带出。
	QQWake func()
	// QQTest（可选）是 QQ 渠道的测试消息（TestChannel）：运行时在主动发送开着、目标群已授权时真发一条固定的测试消息，
	// 返回 nil（发出了）或 *SendError；不能主动发时返回 QQPassiveOnly()。nil 时一律回答 passive_only。
	QQTest func(ctx context.Context) error

	// senderFor 只给本包的测试用：换掉按配置造 Sender 的办法。
	senderFor func(ch *channelRow) (Sender, error)
	// mailPrepFor 只给本包的测试用：换掉 prepareMail（测"整理某一封时 panic 了"）。
	mailPrepFor func(m netease.Mail) mailPrep

	inbox    inbox
	kick     chan struct{} // 叫检查的 goroutine 马上对照一次
	wake     chan struct{} // 叫发送的 goroutine 马上看一次
	poke     chan struct{} // 叫读网易的 goroutine 马上醒一次（有原因要取）
	pollMu   sync.Mutex    // 看站内消息、新闻不并发
	guards   guard.Guard   // 后台兜底（见 guard 方法）
	faults   faultTracker  // 各处兜底连续接住了几次（见 faults.go）
	evalMu   sync.Mutex    // Evaluate 不并发
	disp     dispatchState
	logs     logLimiter
	client   *http.Client
	clientMu sync.Mutex

	runMu   sync.Mutex
	cancel  context.CancelFunc
	loops   sync.WaitGroup
	started bool
	stopped bool
}

// New 返回使用默认设置的 Service。finder 的四个字段都必须有。
func New(conn *sql.DB, box *secret.Box, finder *pending.Finder) *Service {
	return &Service{
		DB: conn, Box: box, Finder: finder, Now: time.Now, Log: slog.New(slog.DiscardHandler),
		kick: make(chan struct{}, 1), wake: make(chan struct{}, 1), poke: make(chan struct{}, 1),
	}
}

func (s *Service) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Service) log() *slog.Logger {
	if s.Log != nil {
		return s.Log
	}
	return slog.New(slog.DiscardHandler)
}

func orDefault(v, def time.Duration) time.Duration {
	if v > 0 {
		return v
	}
	return def
}

func (s *Service) gather() time.Duration {
	if s.Gather < 0 {
		return 0
	}
	return orDefault(s.Gather, DefaultGather)
}

// cooldownFor 是 kind 这一种两条之间至少隔多久：spec.cooldown 比 Service 的短时用它（测试里把 Service 的调得更短时照 Service 的）。
func (s *Service) cooldownFor(kind string) time.Duration {
	d := s.cooldown()
	if c := specs[kind].cooldown; c > 0 && c < d {
		return c
	}
	return d
}

func (s *Service) cooldown() time.Duration {
	if s.Cooldown < 0 {
		return 0
	}
	return orDefault(s.Cooldown, DefaultCooldown)
}

func (s *Service) sendTimeout() time.Duration { return orDefault(s.SendTimeout, DefaultSendTimeout) }

func (s *Service) inboxEvery() time.Duration { return orDefault(s.InboxEvery, DefaultInboxEvery) }
func (s *Service) mailEvery() time.Duration  { return orDefault(s.MailEvery, DefaultMailEvery) }
func (s *Service) newsEvery() time.Duration  { return orDefault(s.NewsEvery, DefaultNewsEvery) }
func (s *Service) reasonWait() time.Duration { return orDefault(s.ReasonWait, DefaultReasonWait) }
func (s *Service) reasonTimeout() time.Duration {
	return orDefault(s.ReasonTimeout, DefaultReasonTimeout)
}

func (s *Service) sendGap() time.Duration {
	if s.SendGap < 0 {
		return 0
	}
	return orDefault(s.SendGap, DefaultSendGap)
}

func (s *Service) audit(ctx context.Context, q db.Querier, action, target string, detail any) error {
	if s.Audit == nil {
		return nil
	}
	return s.Audit(ctx, q, action, target, detail)
}

// httpClient 是发飞书用的客户端（第一次用到时按当时的设置建好）。
func (s *Service) httpClient() *http.Client {
	s.clientMu.Lock()
	defer s.clientMu.Unlock()
	if s.client == nil {
		s.client = newFeishuClient(s.sendTimeout(), s.FeishuTestBase == "")
	}
	return s.client
}

// ───────────────────────── 外面报来的事 ─────────────────────────

// inbox 是还没对照过的、外面报来的事：账号管理器确认过的账号、拉取碰到的空回复。只在内存里——服务重启时丢了也
// 没关系：账号的状态每一轮都会对照（只是等满 confirm 才发），空回复下次回补还会碰到。
type inbox struct {
	mu        sync.Mutex
	confirmed map[int64]bool
	empties   []flow.EmptyReply
	dropped   int
}

// maxQueuedEmpties：没来得及对照的空回复最多攒这么多（一次回补几十个组件都碰到也够），多了丢掉。
const maxQueuedEmpties = 1000

// AccountEvent 交给网易账号管理器的 OnEvent（和审计一起）：只记下、叫检查的 goroutine 马上对照一次，马上返回。
// "会话失效""自动重新登录失败"让这个账号的失效马上算确认了（事件是在状态写好之后才报的）；别的事件（自动重新登录成功、
// 保活失败）只是叫它早点对照。
func (s *Service) AccountEvent(e accounts.Event) {
	if e.Kind == accounts.EventSessionExpired || e.Kind == accounts.EventAutoReloginFailed {
		s.inbox.mu.Lock()
		if s.inbox.confirmed == nil {
			s.inbox.confirmed = map[int64]bool{}
		}
		s.inbox.confirmed[e.AccountID] = true
		s.inbox.mu.Unlock()
	}
	s.kickWatcher()
}

// ListingsChanged 交给作品操作（internal/works 的 Changed）：平台记的作品状态可能变了（刚读过作品列表），叫检查的 goroutine
// 马上对照一次（作品审核的通知、被驳回时去取原因都在那一轮里），马上返回。
func (s *Service) ListingsChanged() { s.kickWatcher() }

// EmptyReply 交给拉取调度器的 OnEmptyReply：只记下、叫检查的 goroutine 马上对照一次，马上返回。
func (s *Service) EmptyReply(r flow.EmptyReply) {
	s.inbox.mu.Lock()
	if len(s.inbox.empties) < maxQueuedEmpties {
		s.inbox.empties = append(s.inbox.empties, r)
	} else {
		s.inbox.dropped++
	}
	s.inbox.mu.Unlock()
	s.kickWatcher()
}

type inputs struct {
	confirmed map[int64]bool
	empties   []flow.EmptyReply
	dropped   int
}

func (s *Service) takeInputs() inputs {
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	in := inputs{confirmed: s.inbox.confirmed, empties: s.inbox.empties, dropped: s.inbox.dropped}
	s.inbox.confirmed, s.inbox.empties, s.inbox.dropped = nil, nil, 0
	if in.confirmed == nil {
		in.confirmed = map[int64]bool{}
	}
	return in
}

// putBack 把没能落库的报告放回去，下一轮再对照。
func (s *Service) putBack(in inputs) {
	s.inbox.mu.Lock()
	defer s.inbox.mu.Unlock()
	if s.inbox.confirmed == nil {
		s.inbox.confirmed = map[int64]bool{}
	}
	for id := range in.confirmed {
		s.inbox.confirmed[id] = true
	}
	room := maxQueuedEmpties - len(s.inbox.empties)
	if room > len(in.empties) {
		room = len(in.empties)
	}
	if room > 0 {
		s.inbox.empties = append(in.empties[:room:room], s.inbox.empties...)
	}
}

func (s *Service) kickWatcher() {
	select {
	case s.kick <- struct{}{}:
	default:
	}
}

func (s *Service) wakeDispatcher() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
	if s.QQWake != nil {
		s.QQWake()
	}
}

func (s *Service) kickInbox() {
	select {
	case s.poke <- struct{}{}:
	default:
	}
}

// ───────────────────────── 启动与退出 ─────────────────────────

// Start 启动后台 goroutine：一个每 WatchEvery（以及有事报来时）对照一次当前的数据、发现要通知的事、落库；一个把
// 落了库的通知发到各渠道（每个渠道一个 goroutine，慢的渠道不耽误别的）；设了 Netease 时还有一个读网易（取审核原因、
// 看站内消息和首页新闻，见 inboxLoop）。上次进程被强杀时正在发的，先改回"等着发"。只能调用一次；ctx 结束或者 Stop 时退出。
func (s *Service) Start(ctx context.Context) {
	s.runMu.Lock()
	defer s.runMu.Unlock()
	if s.started || s.stopped {
		return
	}
	s.started = true
	// 先收掉不再往外发的种类升级前留下的（见 retireLeftovers），QQ 的运行时在这之后才启动，不会把它们带出去。
	if err := retireLeftovers(ctx, s.DB); err != nil {
		s.log().Error("通知：收掉不再发送的通知出错", "error", err.Error())
	}
	if n, err := s.resetSending(ctx); err != nil {
		s.log().Error("通知：收尾上次没发完的送达记录出错", "error", err.Error())
	} else if n > 0 {
		s.log().Warn("通知：上次退出时有正在发送的通知，不知道发没发出去，会重新发送", "deliveries", n)
	}
	loopCtx, cancel := context.WithCancel(ctx)
	s.cancel = cancel
	s.loops.Add(2)
	go func() {
		defer s.loops.Done()
		s.watchLoop(loopCtx)
	}()
	go func() {
		defer s.loops.Done()
		s.dispatchLoop(loopCtx)
	}()
	if s.Netease != nil {
		s.loops.Add(1)
		go func() {
			defer s.loops.Done()
			s.inboxLoop(loopCtx)
		}()
	}
}

// Stop 让后台的 goroutine 退出：不再对照、不再开始发新的；正在发的那一条发完（它有自己的超时，最多 SendTimeout 多一点），
// 结果照常记下；还没轮到的留在库里，下次启动接着发。可以重复调用；没有 Start 过也可以调用。
func (s *Service) Stop() {
	s.runMu.Lock()
	if s.stopped {
		s.runMu.Unlock()
		return
	}
	s.stopped = true
	cancel := s.cancel
	s.runMu.Unlock()
	if cancel != nil {
		cancel()
	}
	s.disp.stop()
	s.loops.Wait()
	s.disp.wg.Wait()
}

func (s *Service) watchLoop(ctx context.Context) {
	t := time.NewTicker(orDefault(s.WatchEvery, DefaultWatchEvery))
	defer t.Stop()
	for {
		// 兜底：这一轮 panic 了就作罢（事务由 db.Tx 回滚），报来的事丢掉（它们可能就是 panic 的起因；空回复下次回补
		// 还会碰到，账号的事件只是让确认早一点），下一轮照常。
		var err error
		s.guard("对照数据", func() { err = s.Evaluate(ctx) })
		if err != nil && ctx.Err() == nil {
			s.logs.error(s.log(), "evaluate", "通知：对照数据出错", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.kick:
		}
	}
}

// inboxLoop 是读网易的 goroutine：每 InboxEvery 醒一次（Evaluate 发现了要取原因的事时马上醒），给等着的"审核未通过"
// "系统下架"取原因；到点了（MailEvery、NewsEvery）就看各账号的站内消息、首页新闻。服务启动后不马上看（第一次是在
// 启动半个 InboxEvery 之后醒来的时候），免得和启动时的保活、拉取挤在一起。网易的请求都经账号管理器（同一个账号排队、
// 限速），用的是 ctx：退出时正在等的请求马上返回。
//
// 处理外部文字的地方每一件（一件审核原因、一个账号的信箱、一封消息、一条新闻）各有兜底（guard），panic 了只丢那一件；
// 这里每一步再兜一层，panic 了这一步作罢、到点照常再来。
func (s *Service) inboxLoop(ctx context.Context) {
	t := time.NewTicker(s.inboxEvery())
	defer t.Stop()
	nextMail := s.now().Add(s.inboxEvery() / 2)
	nextNews := nextMail
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.poke:
		}
		s.guard("读网易：取审核原因", func() { s.fillReasons(ctx) })
		if now := s.now(); !now.Before(nextMail) {
			s.guard("读网易：看站内消息", func() { s.PollMail(ctx) })
			nextMail = s.now().Add(s.mailEvery())
		}
		if now := s.now(); !now.Before(nextNews) {
			s.guard("读网易：看首页新闻", func() { s.PollNews(ctx) })
			nextNews = s.now().Add(s.newsEvery())
		}
	}
}

func (s *Service) dispatchLoop(ctx context.Context) {
	t := time.NewTicker(orDefault(s.DispatchEvery, DefaultDispatchEvery))
	defer t.Stop()
	for {
		s.guard("整理送达记录", func() { s.dispatchDue(ctx) })
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-s.wake:
		}
	}
}

// guard 运行 fn；fn 里 panic 时接住、记一行 ERROR（规矩见 internal/guard：带位置和堆栈，不带 panic 的值），返回 false。
// 这是后台 goroutine 的最后一道兜底：通知的一个 bug、一段古怪的外部文字不能让整个服务退出（systemd 拉起来以后
// 又碰到同一件、又退出）。调用方要决定 panic 了的那一件怎么算（多半是"取不到"），不能让它下一轮再崩一次。
// 同一处连续接住的次数记在 faults 里，够了算一件 program_fault。
func (s *Service) guard(where string, fn func()) bool {
	ok := s.guards.Run(s.log(), "通知："+where, fn)
	s.faults.note(where, ok, s.now().Unix())
	return ok
}

// logLimiter 让同一处、同样的错误最多每小时记一次日志（对照每分钟一次，库出了问题不能每分钟刷一行 ERROR）。
type logLimiter struct {
	mu   sync.Mutex
	last map[string]logMark
}

type logMark struct {
	text string
	at   time.Time
}

func (l *logLimiter) error(log *slog.Logger, key, message string, err error) {
	text := err.Error()
	if l.allow(key, text) {
		log.Error(message, "error", text)
	}
}

// allow：key 这一处上一次记的不是 text，或者已经过了一小时，就记下这一次、返回 true。
func (l *logLimiter) allow(key, text string) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.last == nil {
		l.last = map[string]logMark{}
	}
	m, ok := l.last[key]
	now := time.Now()
	if ok && m.text == text && now.Sub(m.at) < time.Hour {
		return false
	}
	l.last[key] = logMark{text: text, at: now}
	return true
}
