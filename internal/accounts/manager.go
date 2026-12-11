// Package accounts 管理平台托管的网易我的世界开发者账号：保管每个账号的凭据和登录状态，
// 替定时拉取（实现 flow.Source）和管理界面去调网易（internal/netease）。
//
// # 凭据
//
// 密码和整个会话（netease.Session 的 JSON：登录 Cookie 加设备 Cookie）用 secret.Box 按各自的用途加密后
// 存在 netease_accounts 表里。网易会轮换 Cookie：每次调用之后会话变了就加密回存。
//
// # 调网易
//
// 同一个账号的所有网易请求（定时拉取、界面上的操作、保活）排队执行，并按 MinInterval 限速——这是非官方接口，
// 请求太密账号有被风控的风险。间隔是管理员可调的设置（netease.connection，见 connection.go），改了用 SetMinInterval
// 立即生效。排队分前台（人发起、有人在等的，调用方用 Foreground 标在 ctx 上）和后台（定时拉取、保活这些，没有标记的都是）
// 两级：有前台在等时后台的下一个请求让它先走，后台也不会被饿死；限速两级共用（见 queue.go）。网络请求从不放在数据库事务里：
// 库以 _txlock=immediate 打开，事务一开始就拿写锁，一个慢请求会卡住全库的写入。
//
// # 登录状态（session_state）
//
//   - none：没有凭据；
//   - ok：最近一次调用网易成功；
//   - expired：网易说未登录（会话失效）；
//   - error：最近一次账号级检查（Check、KeepAlive）因为别的原因失败（网络、网易返回错误），或保存的会话解不开。
//
// 账号的 error 状态只由 Check、KeepAlive 这两个账号级的检查判定。拉取（flow.Source 的 ListItems、DailyTotals）
// 遇到"未登录"以外的失败时，不改账号的状态、也不写 last_error，只把错误返回给调度器：那多半只关乎一件作品
// （网易对它返回错误、格式不对、一次超时），调度器会记在这件作品自己的拉取状态上并按间隔退避；而 flow 的定时任务
// 只拉 session_state 为 ok 的账号，记到账号上就会让整个账号的拉取停下来。拉取成功时照样把账号标回 ok。
//
// 发现未登录时，存了密码就自动重新登录一次并重试刚才的请求。自动重新登录失败（包括网易要验证码——那要人来做）后，
// 至少 30 分钟不再自动尝试；连续失败时间隔加倍，最长 6 小时，免得一个错的密码被反复提交、把网易账号锁住。
// 失效或出错的账号定时任务不会碰，要靠 KeepAlive 定期检查才能恢复。
//
// # 验证码
//
// 管理员登录时网易要验证码，就把这次登录流程留在内存里（不入库）、返回 Challenge；界面拿 Kind 和 CaptchaID
// 打开验证码页（netease.CaptchaFrame），把易盾给的 validate 交给 AnswerChallenge。挑战 5 分钟过期，只有发起人
// 能回答，每人同时只有一个，总数有上限。
//
// # 事件与安全
//
// 系统自己发起的事（发现会话失效、自动重新登录成功或失败、保活失败）没有操作人，通过 OnEvent 回调告诉外面
// （接审计日志和通知）。用户在界面上的操作由 HTTP 层写审计，本包只把结果返回清楚。
// 本包不打日志；密码、Cookie、验证码答案不会出现在错误信息、last_error 和事件里；视图里的邮箱是脱敏的。
package accounts

import (
	"context"
	"database/sql"
	"errors"
	"log/slog"
	"sync"
	"time"

	"arris/internal/flow"
	"arris/internal/guard"
	"arris/internal/netease"
	"arris/internal/secret"
)

// 加密用途：密码和会话各用各的子密钥，一种的密文拿去当另一种解不开。
const (
	// PurposePassword 加密保存的网易密码。
	PurposePassword = "netease-password"
	// PurposeSession 加密整个会话（netease.Session 的 JSON）。
	PurposeSession = "netease-session"
)

// 登录状态，即 netease_accounts.session_state 的取值。
const (
	StateNone    = "none"
	StateOK      = "ok"
	StateExpired = "expired"
	StateError   = "error"
)

// 可配置项的默认值。
const (
	// DefaultMinInterval：同一个账号两次网易请求至少隔 2 秒（一次登录算一次请求）。比人在网页上点得慢。
	DefaultMinInterval = 2 * time.Second
	// DefaultKeepAliveIdle：会话正常的账号超过 1 小时没成功调过网易，KeepAlive 才去检查它。
	DefaultKeepAliveIdle = time.Hour
	// DefaultMaxOrderRequests：DailyTotals 因为订单列表被截断（或回复太大、请求超时）而拆分时段，最多发这么多次请求，
	// 超过就报错。
	DefaultMaxOrderRequests = 400
)

const (
	challengeTTL  = 5 * time.Minute
	maxChallenges = 20

	reloginBackoff    = 30 * time.Minute
	reloginBackoffMax = 6 * time.Hour
)

// Manager 管理所有网易账号。用 New 创建；导出的字段在第一次使用前设好，之后不要再改。可以被多个 goroutine 同时使用。
type Manager struct {
	DB     *sql.DB
	Box    *secret.Box
	Client *netease.Client

	Now   func() time.Time
	Sleep func(ctx context.Context, d time.Duration) error // 限速时等待；测试里换成假时钟

	// MinInterval 是同一个账号两次网易请求之间至少隔多久。≤0 表示不限速（只该在测试里用）。运行中要改用 SetMinInterval
	// （它和限速读这个字段都在 mu 里）。
	MinInterval time.Duration
	// ForegroundGrace：前台用完一个账号之后，后台至少再等这么久才在这个账号上开始新的请求（给前台的下一步留位置，见 queue.go
	// 的规则 2）；0 表示不留。MinInterval ≤ 0（不限速）时也不留。读它不加锁：只在第一次使用前设，运行中不改（要在运行中调，得像
	// MinInterval 那样加一个走 mu 的 Set 方法）。
	ForegroundGrace time.Duration
	// KeepAliveIdle：会话正常（ok）的账号最近一次成功调网易超过这么久，KeepAlive 才检查它。
	KeepAliveIdle time.Duration
	// MaxOrderRequests：一次 DailyTotals 最多发多少次订单请求；0 表示 DefaultMaxOrderRequests。
	MaxOrderRequests int
	// OnEvent 接收系统自己发起的事件（见 Event），可以为 nil。它在触发事件的 goroutine 里、放开账号的锁之后被调用，
	// 可能被多个 goroutine 同时调用；要尽快返回，发网络请求之类的慢事自己另开 goroutine。
	OnEvent func(Event)
	// EgressSwitched 回答"连网易的出口刚切换过"（cmd/arris 接到 netease.Egress：切换后 10 分钟内）。会话失效、自动重新登录
	// 失败、保活失败的事件发出时问它一次，是的话事件带 EgressSwitched（日志和审计里看得出来）。nil 时不问。
	EgressSwitched func() bool
	// Log 记后台兜底（见 internal/guard）接住的 panic（调网易、自动重新登录时出了程序错误），以及拉流水时并掉了同一身份、
	// 内容相同的重复行（一次拉取一行 INFO）、订单请求超时后把时段拆开重拉（每拆一次一行 INFO，一次拉取最多 3 行），见
	// DailyTotals。nil 时不记。
	Log *slog.Logger

	mu         sync.Mutex
	states     map[int64]*accountState
	challenges map[string]*pendingLogin
	guards     guard.Guard
	// intervalChanged 在 SetMinInterval 时关掉（下次用到再建一个）：正在等间隔的请求醒来按新间隔重算。在 mu 里读写。
	intervalChanged chan struct{}
}

// errProgram：调网易（或解析它的回复）时平台自己出了程序错误（panic，详情只在服务日志里）。按网易出错处理：
// 拉取记成这一件失败并退避，账号级的检查记到账号上。
var errProgram = errors.New("程序错误（见服务日志）")

// New 返回使用默认配置的 Manager。client 由调用方配置（地址、超时）；它不保存账号状态，可以和别处共用。
func New(conn *sql.DB, box *secret.Box, client *netease.Client) *Manager {
	return &Manager{
		DB:              conn,
		Box:             box,
		Client:          client,
		Now:             time.Now,
		Sleep:           sleepContext,
		MinInterval:     DefaultMinInterval,
		ForegroundGrace: DefaultForegroundGrace,
		KeepAliveIdle:   DefaultKeepAliveIdle,
		states:          make(map[int64]*accountState),
		challenges:      make(map[string]*pendingLogin),
	}
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now()
	}
	return time.Now()
}

func (m *Manager) sleep(ctx context.Context, d time.Duration) error {
	if m.Sleep != nil {
		return m.Sleep(ctx, d)
	}
	return sleepContext(ctx, d)
}

func sleepContext(ctx context.Context, d time.Duration) error {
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

func (m *Manager) maxOrderRequests() int {
	if m.MaxOrderRequests > 0 {
		return m.MaxOrderRequests
	}
	return DefaultMaxOrderRequests
}

// ───────────────────────── 每个账号的锁、限速和重新登录的冷却 ─────────────────────────

// accountState 是一个账号在内存里的状态。账号从不删除，所以这些对象也不回收（每个账号一个，数量很少）。
type accountState struct {
	m  *Manager // 取时钟
	id int64
	// q 是账号的锁：占着它才能用这个账号调网易、改它的凭据（lock / unlock，等锁时能响应 ctx 取消）。等的分前台、后台两级，
	// 见 queue.go。
	q queue
	// upload 容量为 1：往文件服务器传文件时持有（同一个账号同一时间只传一个文件）；不占 sem——文件服务器是另一组主机，传一个
	// 几十 MB 的视频时这个账号的拉取、读现状照常（r10 L1）。
	upload chan struct{}

	// 以下字段只在持有账号的锁时读写。
	lastRequest  time.Time // 上一个网易请求放行的时刻（限速从它算起）；零值 = 这个进程里还没发过
	seeded       bool      // 已按库里的状态推算过冷却期（进程重启后第一次用到这个账号时做）
	failures     int       // 连续失败的重新登录次数（自动的和手动「重新登录」的都算）
	blockedUntil time.Time // 在这之前不自动重新登录
	clears       int       // 清除过几次凭据：等验证码期间被清除的登录作废
}

func (m *Manager) account(id int64) *accountState {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.states == nil {
		m.states = make(map[int64]*accountState)
	}
	st := m.states[id]
	if st == nil {
		st = &accountState{m: m, id: id, upload: make(chan struct{}, 1)}
		m.states[id] = st
	}
	return st
}

// begin 拿到账号的锁并读出它的当前状态。账号不存在时返回 404，不在内存里为它建状态
// （免得有人拿一串编造的 id 把内存撑大）。成功时返回这一次的持有凭据 tok，调用方负责 st.unlock(tok)。
//
// 按 ctx 排前台或后台（见 queue.go）；后台在这里等到能发第一个请求（离上一个请求够间隔、前台的余量过了），等的时候来了前台就
// 让它先走——都在读出账号状态之前，让过路的不会拿着过时的状态。
//
// ctx 带着 flow.WithCallTimeout 的超时时，排队的这一段不算进超时（flow.EnterQueue），轮到了才从头算；排队超过它的上限时返回
// 包着 flow.ErrAccountBusy 的错误（这时 ctx 已经以它为原因取消：调用方照"被取消"处理，不记失败、不退避）。
func (m *Manager) begin(ctx context.Context, id int64) (st *accountState, tok *waiter, row *accountRow, err error) {
	var one int
	err = m.DB.QueryRowContext(ctx, `SELECT 1 FROM netease_accounts WHERE id = ?`, id).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil, nil, errNotFound()
	}
	if err != nil {
		return nil, nil, nil, err
	}
	st = m.account(id)
	leave := flow.EnterQueue(ctx)
	tok, err = st.lock(ctx)
	if err == nil && !IsForeground(ctx) {
		tok, err = m.backgroundTurn(ctx, st, tok) // 出错时已经不占锁
	}
	leave()
	if err != nil {
		if errors.Is(context.Cause(ctx), flow.ErrAccountBusy) {
			return nil, nil, nil, errBusy()
		}
		return nil, nil, nil, err
	}
	row, err = m.loadRow(ctx, id)
	if err != nil {
		st.unlock(tok)
		return nil, nil, nil, err
	}
	m.seedCooldown(st, row)
	return st, tok, row, nil
}

// seedCooldown：冷却期只记在内存里。进程重启后第一次用到账号时，如果库里记着"已失效、存了密码、刚失败过"，
// 就从那次失败算起再等 30 分钟，免得每次重启都马上又去试一个可能是错的密码。
func (m *Manager) seedCooldown(st *accountState, row *accountRow) {
	if st.seeded {
		return
	}
	st.seeded = true
	if row.state != StateExpired || !row.passwordEnc.Valid || !row.lastErrorAt.Valid {
		return
	}
	until := time.Unix(row.lastErrorAt.Int64, 0).Add(reloginBackoff)
	if m.now().Before(until) {
		st.failures = 1
		st.blockedUntil = until
	}
}

// backOff 记下一次失败的重新登录：下次自动尝试前要等 30 分钟，连续失败时加倍，最长 6 小时。
func (m *Manager) backOff(st *accountState) {
	st.failures++
	d := reloginBackoff
	for i := 1; i < st.failures && d < reloginBackoffMax; i++ {
		d *= 2
	}
	st.blockedUntil = m.now().Add(min(d, reloginBackoffMax))
}

func resetBackoff(st *accountState) {
	st.failures = 0
	st.blockedUntil = time.Time{}
}

// SetMinInterval 改同一个账号两次网易请求之间的最小间隔，立即生效：每个账号的下一个请求都从它上一个请求起按新间隔算；
// 正在等间隔的请求马上醒来按新间隔重算（改大了接着等，改小了可能就不用再等）；排在账号锁后面的轮到时自然按新间隔。
// 失败退避、自动重新登录的冷却不跟着变（它们防的是锁号，不是限速）。d ≤ 0 表示不限速（只该在测试里用）。
func (m *Manager) SetMinInterval(d time.Duration) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if d == m.MinInterval {
		return
	}
	m.MinInterval = d
	if m.intervalChanged != nil {
		close(m.intervalChanged)
		m.intervalChanged = nil
	}
}

// interval 是现在的最小间隔，和间隔被改时会关掉的通道。
func (m *Manager) interval() (time.Duration, <-chan struct{}) {
	m.mu.Lock()
	defer m.mu.Unlock()
	if m.intervalChanged == nil {
		m.intervalChanged = make(chan struct{})
	}
	return m.MinInterval, m.intervalChanged
}

// throttle 等到这个账号可以发下一个网易请求（离上一个至少 MinInterval，前台后台一样），记下这个请求放行的时刻。要在持有
// 账号的锁时调用。等的时候间隔被改了（SetMinInterval）就醒来按新间隔重算。ctx 取消时返回它的错误，不算发过请求。
func (m *Manager) throttle(ctx context.Context, st *accountState) error {
	for {
		gap, changed := m.interval()
		now := m.now()
		next := st.lastRequest.Add(gap)
		if gap <= 0 || st.lastRequest.IsZero() || !now.Before(next) {
			st.lastRequest = now
			m.noteSent(st, now)
			return nil
		}
		if err := m.sleepUnless(ctx, next.Sub(now), changed); err != nil {
			return err
		}
	}
}

// sleepUnless 等 d；wake 里任何一个先关掉时提前醒来（返回 nil，调用方回去重算）。ctx 取消时返回它的错误。
func (m *Manager) sleepUnless(ctx context.Context, d time.Duration, wake ...<-chan struct{}) error {
	wctx, cancel := context.WithCancel(ctx)
	defer cancel() // 也让下面的 goroutine 退出
	for _, ch := range wake {
		go func() {
			select {
			case <-ch:
				cancel()
			case <-wctx.Done():
			}
		}()
	}
	if err := m.sleep(wctx, d); err != nil {
		if cerr := ctx.Err(); cerr != nil {
			return cerr
		}
		// 间隔改了、来了前台：回去重算
	}
	return nil
}

// ───────────────────────── 事件 ─────────────────────────

// 事件种类（Event.Kind）。
const (
	// EventSessionExpired：发现会话失效（账号从别的状态变成 expired 时触发一次）。之后通常紧跟着
	// EventAutoRelogin 或 EventAutoReloginFailed；没存密码时没有后续。
	EventSessionExpired = "session_expired"
	// EventAutoRelogin：用保存的密码自动重新登录成功。
	EventAutoRelogin = "auto_relogin"
	// EventAutoReloginFailed：自动重新登录失败（密码错、网易要验证码、网络问题等），Message 是原因。
	EventAutoReloginFailed = "auto_relogin_failed"
	// EventKeepAliveFailed：保活检查失败（网络、网易返回错误）。会话失效走上面几种，不发这个。每次失败都发，
	// 网易连不上时每轮 KeepAlive 都会有，需要的话由接收方去重。
	EventKeepAliveFailed = "keepalive_failed"
)

// Event 是系统自己发起、没有操作人的事，交给 OnEvent。字段里没有密码、Cookie 和完整邮箱，可以直接写进审计详情。
type Event struct {
	Kind      string `json:"kind"`
	AccountID int64  `json:"account_id"`
	Label     string `json:"label"`
	Message   string `json:"message"`           // 给管理员看的中文说明
	Ret       int    `json:"ret,omitempty"`     // 自动重新登录被网易拒绝时网易的 ret
	Captcha   string `json:"captcha,omitempty"` // 自动重新登录时网易要求的验证码种类（slide / click / smart）
	At        int64  `json:"at"`                // Unix 秒
	// EgressSwitched：连网易的出口刚切换过（见 Manager.EgressSwitched）。只标在会话失效、自动重新登录失败、保活失败上。
	EgressSwitched bool `json:"egress_switched,omitempty"`
}

func (m *Manager) event(kind string, row *accountRow, message string) Event {
	// 事件会写进审计详情和服务日志：网易说明里像邮箱的部分打码。
	return Event{Kind: kind, AccountID: row.id, Label: row.label, Message: netease.RedactEmails(message), At: m.now().Unix()}
}

func (m *Manager) emit(events []Event) {
	if m.OnEvent == nil {
		return
	}
	for _, e := range events {
		switch e.Kind {
		case EventSessionExpired, EventAutoReloginFailed, EventKeepAliveFailed:
			if m.EgressSwitched != nil && m.EgressSwitched() {
				e.EgressSwitched = true
			}
		}
		m.OnEvent(e)
	}
}

// ───────────────────────── 库里的一行 ─────────────────────────

type accountRow struct {
	id          int64
	label       string
	email       string
	passwordEnc sql.NullString
	cookiesEnc  sql.NullString
	state       string
	nickname    string
	lastLoginAt sql.NullInt64
	lastOKAt    sql.NullInt64
	lastError   string
	lastErrorAt sql.NullInt64
	// lastErrorCode：last_error 的代号（见 markError）；没有为空串。
	lastErrorCode string
	isActive      bool
	sortOrder     int64
	// neteaseUserID：记下的网易身份（users/me 的 user_id）；空串 = 还没记过。见 checkIdentity。
	neteaseUserID string
	// identityBlocked：发现过另一个网易身份、还没用记下的身份核对成功（identity_mismatch_at 不为空）：取数一律拒绝。
	identityBlocked bool
	// payType：结算类型（users/me 的 pay_type）原文；还没读到为空串。
	payType string
}

const rowColumns = `id, label, COALESCE(email, ''), password_enc, cookies_enc, session_state, COALESCE(nickname, ''),
	last_login_at, last_ok_at, COALESCE(last_error, ''), last_error_at, is_active, sort_order, COALESCE(netease_user_id, ''),
	COALESCE(last_error_code, ''), identity_mismatch_at IS NOT NULL, COALESCE(pay_type, '')`

func scanRow(row interface{ Scan(...any) error }) (*accountRow, error) {
	var r accountRow
	err := row.Scan(&r.id, &r.label, &r.email, &r.passwordEnc, &r.cookiesEnc, &r.state, &r.nickname,
		&r.lastLoginAt, &r.lastOKAt, &r.lastError, &r.lastErrorAt, &r.isActive, &r.sortOrder, &r.neteaseUserID, &r.lastErrorCode,
		&r.identityBlocked, &r.payType)
	if err != nil {
		return nil, err
	}
	return &r, nil
}

func (m *Manager) loadRow(ctx context.Context, id int64) (*accountRow, error) {
	r, err := scanRow(m.DB.QueryRowContext(ctx, `SELECT `+rowColumns+` FROM netease_accounts WHERE id = ?`, id))
	if errors.Is(err, sql.ErrNoRows) {
		return nil, errNotFound()
	}
	return r, err
}

// ───────────────────────── 加密 ─────────────────────────

func (m *Manager) sealSession(s *netease.Session) (string, error) {
	data, err := s.MarshalJSON()
	if err != nil {
		return "", err
	}
	return m.Box.Encrypt(data, PurposeSession)
}

func (m *Manager) openSession(token string) (*netease.Session, error) {
	data, err := m.Box.Decrypt(token, PurposeSession)
	if err != nil {
		return nil, err
	}
	s := &netease.Session{}
	if err := s.UnmarshalJSON(data); err != nil {
		return nil, err
	}
	return s, nil
}

// ───────────────────────── 状态写入 ─────────────────────────
//
// 这些写入都在调完网易之后做，用 context.WithoutCancel：网易那边已经生效的事（比如轮换了 Cookie）
// 不能因为调用方走开了就不记。每个都是单行单表的 UPDATE。

// saveSession 回存轮换过的会话。
func (m *Manager) saveSession(ctx context.Context, id int64, s *netease.Session) error {
	sealed, err := m.sealSession(s)
	if err != nil {
		return err
	}
	if _, err := m.DB.ExecContext(ctx, `UPDATE netease_accounts SET cookies_enc = ? WHERE id = ?`, sealed, id); err != nil {
		return err
	}
	s.ResetChanged()
	return nil
}

// storeLogin 存下登录得到的会话：状态 ok，记下登录时间，清掉最近的错误。
func (m *Manager) storeLogin(ctx context.Context, id int64, s *netease.Session) error {
	sealed, err := m.sealSession(s)
	if err != nil {
		return err
	}
	_, err = m.DB.ExecContext(ctx,
		`UPDATE netease_accounts SET cookies_enc = ?, session_state = 'ok', last_login_at = ?, last_error = NULL, last_error_code = NULL, last_error_at = NULL
		 WHERE id = ?`, sealed, m.now().Unix(), id)
	if err != nil {
		return err
	}
	s.ResetChanged()
	return nil
}

// markOK 记下一次成功的调用；nickname、payType 非空时顺带更新昵称、结算类型。
func (m *Manager) markOK(ctx context.Context, id int64, nickname, identity, payType *string) error {
	nick, uid, pay := "", "", ""
	if nickname != nil {
		nick = *nickname
	}
	if identity != nil {
		uid = *identity
	}
	if payType != nil {
		pay = *payType
	}
	// 网易身份只在还没记过时记下（见 checkIdentity：记过而不一样的，调用方已经拒绝了）；这次核对的正是记下的那个身份时，
	// 暂停的取数恢复（identity_mismatch_at 清掉）。
	_, err := m.DB.ExecContext(ctx,
		`UPDATE netease_accounts SET session_state = 'ok', last_ok_at = ?, last_error = NULL, last_error_code = NULL, last_error_at = NULL,
		        nickname = COALESCE(NULLIF(?, ''), nickname), pay_type = COALESCE(NULLIF(?, ''), pay_type),
		        netease_user_id = COALESCE(netease_user_id, NULLIF(?, '')),
		        identity_mismatch_at = CASE WHEN netease_user_id = NULLIF(?, '') THEN NULL ELSE identity_mismatch_at END
		 WHERE id = ?`, m.now().Unix(), nick, pay, uid, uid, id)
	return err
}

// blockIdentity 记下这个账号发现了另一个网易身份：之后取数一律拒绝（errIdentityBlocked），直到用记下的身份核对成功
// （markOK、登录、导入 Cookie、自动重新登录核对过身份时清掉）。已经记着的不改时刻。
func (m *Manager) blockIdentity(ctx context.Context, id int64) error {
	_, err := m.DB.ExecContext(ctx, `UPDATE netease_accounts SET identity_mismatch_at = COALESCE(identity_mismatch_at, ?) WHERE id = ?`,
		m.now().Unix(), id)
	return err
}

// unblockIdentity 清掉取数的暂停：调用方刚用记下的网易身份核对成功。
func (m *Manager) unblockIdentity(ctx context.Context, id int64) error {
	_, err := m.DB.ExecContext(ctx, `UPDATE netease_accounts SET identity_mismatch_at = NULL WHERE id = ?`, id)
	return err
}

// hasWorks 报告账号下有没有作品（组件）：镜像过作品列表的就有；流水都挂在作品上。
func (m *Manager) hasWorks(ctx context.Context, id int64) (bool, error) {
	var n int
	err := m.DB.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM components WHERE account_id = ?)`, id).Scan(&n)
	return n == 1, err
}

// SwapOptions 是换凭据（LoginWith、ImportCookieWith）时的附加条件。
type SwapOptions struct {
	// SameAccount：管理员确认新凭据和原来的是同一个网易账号。只在账号已有作品、网易身份还没记下、原来的会话又核对不了
	// 身份时起作用（否则会被拒绝：409 netease_identity_unverified）；原来的会话核对得了时照样以它为准。起没起作用见
	// SwapReport，调用方按它写审计。
	SameAccount bool
}

// SwapReport 是一次换凭据里 SwapOptions.SameAccount 有没有起作用：Used = 凭人的确认放行、新凭据已经存下（账号已有作品、
// 网易身份还没记下、原来的会话核对不了）。UserID 是存下之后账号记下的网易身份（网易这次没给编号时为空，之后的检查再记）。
// 调用方用 WithSwapReport 放进 ctx；LoginWith、ImportCookieWith，以及接着一次带 SameAccount 发起的登录的 AnswerChallenge
// 在起作用时填它，没起作用时不动。
type SwapReport struct {
	Used      bool
	AccountID int64
	UserID    string
}

type swapReportKey struct{}

// WithSwapReport 返回带上 r 的 ctx（见 SwapReport）。
func WithSwapReport(ctx context.Context, r *SwapReport) context.Context {
	return context.WithValue(ctx, swapReportKey{}, r)
}

// SwapReportFrom 是 ctx 里的 *SwapReport；没有时为 nil。AccountService 的别的实现（测试替身）也用它填。
func SwapReportFrom(ctx context.Context) *SwapReport {
	r, _ := ctx.Value(swapReportKey{}).(*SwapReport)
	return r
}

// reportSameAccount 填 ctx 里的 SwapReport：账号 id 的新凭据凭人的确认存下了，记下的身份读此刻的。读不出身份时留空。
func (m *Manager) reportSameAccount(ctx context.Context, id int64) {
	r := SwapReportFrom(ctx)
	if r == nil {
		return
	}
	uid, _ := m.identityOf(context.WithoutCancel(ctx), id)
	r.Used, r.AccountID, r.UserID = true, id, uid
}

// pinBeforeSwap：换凭据之前，账号已有作品而网易身份还没记下的（0003 之前建的账号升级上来），先用原来的会话把身份记下，
// 新凭据再和它核对——不然第一次换进来的凭据是谁的，历史就算谁的。原来的会话核对不了（没有、解不开、失效了、网易出错或没给
// 编号）时拒绝（errIdentityUnverified），除非 sameAccount——这时放行，byConfirm 为真。返回记下的身份（还没记过的为空串）。
// 持有账号的锁时调用。
func (m *Manager) pinBeforeSwap(ctx context.Context, st *accountState, row *accountRow, sameAccount bool) (recorded string, byConfirm bool,
	err error) {
	if row.neteaseUserID != "" {
		return row.neteaseUserID, false, nil
	}
	works, err := m.hasWorks(ctx, row.id)
	if err != nil || !works {
		return "", false, err
	}
	if row.cookiesEnc.Valid {
		if old, derr := m.openSession(row.cookiesEnc.String); derr == nil {
			if err := m.throttle(ctx, st); err != nil {
				return "", false, err
			}
			info, err := m.Client.UserInfo(ctx, old)
			switch {
			case err != nil && ctx.Err() != nil:
				return "", false, ctx.Err()
			case err == nil && info.UserID != "":
				wctx := context.WithoutCancel(ctx)
				if old.Changed() {
					if err := m.saveSession(wctx, row.id, old); err != nil {
						return "", false, err
					}
				}
				if _, err := m.DB.ExecContext(wctx, `UPDATE netease_accounts SET netease_user_id = COALESCE(netease_user_id, ?) WHERE id = ?`,
					info.UserID, row.id); err != nil {
					return "", false, err
				}
				uid, err := m.identityOf(ctx, row.id)
				return uid, false, err
			}
		}
	}
	if sameAccount {
		return "", true, nil
	}
	return "", false, errIdentityUnverified()
}

// identityOf 读账号记下的网易身份；空串 = 还没记过。
func (m *Manager) identityOf(ctx context.Context, id int64) (string, error) {
	var uid string
	err := m.DB.QueryRowContext(ctx, `SELECT COALESCE(netease_user_id, '') FROM netease_accounts WHERE id = ?`, id).Scan(&uid)
	if errors.Is(err, sql.ErrNoRows) {
		return "", errNotFound()
	}
	return uid, err
}

// checkIdentity 核对这次网易说的身份 got（users/me 的 user_id）和账号记下的 recorded：还没记过的不核对（调用方之后记下）；
// 记过的，这次没给或不一样就拒绝（errIdentityMismatch）——同一个本地账号的作品、流水都按它记，换成别人的凭据会混账。
func checkIdentity(recorded, got string) error {
	if recorded == "" || got == recorded {
		return nil
	}
	return errIdentityMismatch(got == "")
}

// last_error 会显示在界面上、写进"检查"的审计详情：存之前把网易说明里像邮箱的部分打码（下面三个都是）。
//
// code 是这个错误的代号，与 last_error 一起写进 last_error_code（与接口出错时的 code 相同，界面按它分支）：能认出具体原因的
// 给具体的（netease_identity_mismatch、netease_login_failed、netease_credentials_unreadable），其余按这次操作回答的代号
// （会话失效、没法自动恢复：netease_unavailable；网易出错、连不上：netease_error）。没有代号的错误给空串（存成 NULL）。
func (m *Manager) markExpired(ctx context.Context, id int64, message, code string) error {
	_, err := m.DB.ExecContext(ctx,
		`UPDATE netease_accounts SET session_state = 'expired', last_error = ?, last_error_code = NULLIF(?, ''), last_error_at = ? WHERE id = ?`,
		netease.RedactEmails(message), code, m.now().Unix(), id)
	return err
}

// markError 记下一次账号层面的失败（Check、KeepAlive 检查失败，保存的会话解不开），状态标 error。
// 已经失效（expired）的保持 expired：网络出错不改变"会话已失效"这件事，也免得它之后再"失效"一次、重复发事件。
func (m *Manager) markError(ctx context.Context, id int64, message, code string) error {
	_, err := m.DB.ExecContext(ctx,
		`UPDATE netease_accounts
		 SET session_state = CASE session_state WHEN 'expired' THEN 'expired' ELSE 'error' END,
		     last_error = ?, last_error_code = NULLIF(?, ''), last_error_at = ?
		 WHERE id = ?`, netease.RedactEmails(message), code, m.now().Unix(), id)
	return err
}

// noteError 只记最近的错误、不动状态：手动重新登录失败时，原来的会话可能还能用。
func (m *Manager) noteError(ctx context.Context, id int64, message, code string) error {
	_, err := m.DB.ExecContext(ctx,
		`UPDATE netease_accounts SET last_error = ?, last_error_code = NULLIF(?, ''), last_error_at = ? WHERE id = ?`,
		netease.RedactEmails(message), code, m.now().Unix(), id)
	return err
}
