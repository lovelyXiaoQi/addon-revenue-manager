package auth

import (
	"context"
	"database/sql"
	"errors"
	"net/netip"
	"slices"
	"time"

	"arris/internal/db"
)

// 失败和进行中的记录保留 30 天，够排查问题；窗口之外的记录不参与计数。
const loginAttemptRetention = 30 * 24 * time.Hour

// 成功的记录、"密码对了、等动态验证码"的记录只在计数窗口里有用，保留 1 天就够：比任何一个窗口都长，删掉窗口之外的
// 不会改变任何计数。成功登录另有审计和 users.last_login_at。
const successRetention = 24 * time.Hour

// 尝试的种类（login_attempts.scope）。
const (
	// ScopeLogin 是陌生设备的登录：按用户名、按来访地址计数。
	ScopeLogin = "login"
	// ScopeDevice 是带着有效"已识别设备"标记的登录：失败只按这个标记自己计数，不受按用户名、按来访地址的失败锁定影响。
	ScopeDevice = "device"
	// ScopeReauth 是已登录之后的重新验证里的密码（改密码、设置和停用双因素身份认证、重新生成恢复码、身份确认）：按账号计数，
	// 与登录的计数互不相干——门外的人撞密码不会让已登录的人改不了密码，已登录的会话也不能借它绕过登录的限次。
	ScopeReauth = "reauth"
	// ScopeFactor 是已登录之后的重新验证里的动态验证码或恢复码：按账号单独计数，只有它自己验证成功才清零。
	// 密码对了不清它：不然"输错几次动态验证码、再做一次只要密码的验证"就能一直清零，第二因素就能随便试。
	ScopeFactor = "factor"
)

// 尝试的结果（login_attempts.outcome）。进行中的也算进失败的限次：算哈希之前就占下名额，
// 一批并发请求里能走到算哈希那一步的，不会比限次多。
const (
	outcomeFailure = 0
	outcomeSuccess = 1
	outcomePending = 2
	// outcomeAwaiting：登录时密码对了、账号启用了双因素身份认证、请求里没带动态验证码。不算失败也不算成功，
	// 单独计数（MaxAwaitingPerUser），给"拿着正确的密码只发第一步"的请求设个上限：它每次都要算一次哈希。
	outcomeAwaiting = 3
)

// 被拒的原因（Block.Limit）。
const (
	LimitUser   = "user"   // 陌生设备：这个用户名失败太多
	LimitIP     = "ip"     // 陌生设备：这个来访地址失败太多
	LimitDevice = "device" // 已识别设备：这个标记失败太多
	LimitReauth = "reauth" // 重新验证：这个账号的密码输错太多
	LimitFactor = "factor" // 重新验证：这个账号的动态验证码或恢复码输错太多
	// LimitUserRate 是这个账号成功的登录太频繁。
	LimitUserRate = "user_rate"
	// LimitAwaiting 是这个账号"密码对了、没带动态验证码"的登录太多。
	LimitAwaiting = "awaiting"
)

// 成功登录的限速和"只发第一步"的上限（默认值；Throttle 上的同名字段为 0 时用它们）。
//
// 只按账号，不按来访地址：没登录的人产生不了成功的登录，按地址的成功限额挡不住外人，却会让同一个出口后面的全体成员
// 连坐（部署上所有人都经同一台中转）。一个人连着登录、退出十几次也碰不到：手动登录一次至少几秒，10 分钟里 20 次
// 已经很多。拿着正确的密码刷登录的人被压到每 10 分钟 20 次，每次登录写的会话、标记都有个数上限。
//
// "只发第一步"的上限比成功的限速宽一截：正常的两步登录每次成功之前各有一次，再留出连点两下、输错再来的余量。
const (
	DefaultSuccessWindow      = 10 * time.Minute
	DefaultMaxSuccessPerUser  = 20
	DefaultMaxAwaitingPerUser = 30
)

// Throttle 是登录和重新验证的防爆破，计数存在 login_attempts 表里，重启不会清零。失败的窗口都是 Window：
//
//   - 陌生设备按用户名：窗口内、自这个账号上次在陌生设备上成功登录以来的失败，加上窗口内还在进行中的，达到 MaxPerUser，
//     这个用户名被锁。不存在的用户名同样计数（按用户名键），所以"被锁"不会暴露账号是否存在；存在的账号按账号 id 计，
//     大小写、前后空白不同的写法都算同一个。
//   - 陌生设备按来访地址：窗口内这个地址的失败（含进行中的）之和达到 MaxPerIP 即封禁，成功登录不清零。IPv6 按 /64 归并。
//   - 已识别设备：只看这个标记自己，同上（自它上次成功以来）达到 MaxPerDevice 即锁住这个标记。
//   - 重新验证的密码（MaxReauth）、第二因素（MaxFactor）：按账号，各自计数，各自只被自己的成功清零（登录不受影响）。
//
// 成功只清零失败，不清零"进行中"：并发的一批请求里有一个成功了，别的还在算的照样占着名额。
//
// 成功的登录按账号限速（SuccessWindow 内 MaxSuccessPerUser 次），"密码对了、没带动态验证码"另有上限（MaxAwaitingPerUser）。
// 这两种只在凭据已经证明之后由调用方在发会话的事务里裁决（CheckSuccess、CheckAwaiting）：没证明凭据的请求看不出
// 账号存不存在，也看不出它的主人最近登录得多不多。唯一的例外是带着这个账号的已识别设备标记的登录（标记绑定账号、
// 伪造不了，拿着它的人早就知道账号存在）：Check、Reserve 对它也看成功的限速，用正确的密码和标记刷登录的人
// 不用算哈希就被拒。
//
// 用法：在写事务里 Reserve（超限时返回 Block，不占名额），算完哈希后在事务里 Succeed、Await、Fail 或 Release。
// 结算只对"仍在进行中"的那一行生效（命令行解锁时删掉了它，迟到的结算什么都不做；后台的解锁不动进行中的）；结算时删掉进行中的那一行、
// 按结算时刻另插一行（编号自增、不复用），所以计数里的先后和时间都是完成的先后和时间。
// 被拒的尝试不记录（否则没登录的人能借它往表里灌数据）。
type Throttle struct {
	Window       time.Duration
	MaxPerUser   int
	MaxPerIP     int
	MaxPerDevice int
	MaxReauth    int
	MaxFactor    int
	// SuccessWindow、MaxSuccessPerUser、MaxAwaitingPerUser 为 0 时取默认值；小于 0 表示不限。
	SuccessWindow      time.Duration
	MaxSuccessPerUser  int
	MaxAwaitingPerUser int
	Now                func() time.Time
}

// Attempt 是一次尝试。
type Attempt struct {
	Scope   string
	UserKey string // 用户名键（输入的用户名的带密钥摘要），由调用方算好
	UserID  *int64 // 对上了账号时
	IP      string // 原样的来访地址；计数时 IPv6 按 /64 归并
	Device  string // 已识别设备标记的摘要；Scope = ScopeDevice 时必填
}

// Block 说明一次尝试为什么被拒、多久之后能再试（整秒，向上取整，至少 1 秒）。
type Block struct {
	Limit      string
	RetryAfter time.Duration
}

// Ticket 是 Reserve 占下的一个名额，之后必须 Succeed、Await、Fail 或 Release 其中之一（进程中途退出时，
// 留下的"进行中"按失败算，到窗口结束自然失效）。
type Ticket struct {
	ID      int64
	Attempt Attempt
}

// CountingIP 把来访地址规整成计数用的键：IPv4（含映射到 IPv6 的）原样；IPv6 取所在的 /64（一个家庭或一台云主机
// 通常就分到一整个 /64，按单个地址计数等于不限）；解析不了的原样。
func CountingIP(ip string) string {
	addr, err := netip.ParseAddr(ip)
	if err != nil {
		return ip
	}
	addr = addr.Unmap().WithZone("")
	if addr.Is4() {
		return addr.String()
	}
	return netip.PrefixFrom(addr, 64).Masked().String()
}

func (t *Throttle) successWindow() time.Duration {
	if t.SuccessWindow > 0 {
		return t.SuccessWindow
	}
	return DefaultSuccessWindow
}

// orDefault：0 取默认值，小于 0 表示不限（返回 0）。
func orDefault(v, def int) int {
	switch {
	case v == 0:
		return def
	case v < 0:
		return 0
	}
	return v
}

// 计数的种类：失败的（含进行中的），或者窗口内某一种结果的个数。
const (
	countFailures = iota
	countSuccesses
	countAwaiting
)

// counter 是一种计数：where 圈出参与计数的记录。
//   - 失败的计数（countFailures）：窗口内进行中的，加上窗口内、自最近一次 reset 圈出的成功以来的失败（reset 为空表示
//     成功不清零）；
//   - countSuccesses、countAwaiting：窗口内结果是成功、"等动态验证码"的。
type counter struct {
	limit     string
	max       int
	window    time.Duration
	where     string
	args      []any
	reset     string
	resetArgs []any
	kind      int
}

// failureCounters 是 a 在算哈希之前就要看的计数（失败的锁定）。
func (t *Throttle) failureCounters(a Attempt) []counter {
	var uid int64
	if a.UserID != nil {
		uid = *a.UserID
	}
	switch a.Scope {
	case ScopeLogin:
		// 只有陌生设备上的成功登录才清零：主人在已识别设备上登录不解开陌生人的锁，
		// 否则撞密码的人每等到主人登录一次，就又多 MaxPerUser 次机会。
		user := counter{limit: LimitUser, max: t.MaxPerUser, window: t.Window}
		if a.UserID != nil {
			user.where, user.args = `scope = 'login' AND user_id = ?`, []any{uid}
			user.reset, user.resetArgs = `scope = 'login' AND user_id = ? AND outcome = 1`, []any{uid}
		} else {
			user.where, user.args = `scope = 'login' AND user_key = ?`, []any{a.UserKey}
			user.reset, user.resetArgs = `scope = 'login' AND user_key = ? AND outcome = 1`, []any{a.UserKey}
		}
		ip := counter{limit: LimitIP, max: t.MaxPerIP, window: t.Window, where: `scope = 'login' AND ip = ?`,
			args: []any{CountingIP(a.IP)}}
		return []counter{user, ip}
	case ScopeDevice:
		return []counter{{limit: LimitDevice, max: t.MaxPerDevice, window: t.Window,
			where: `scope = 'device' AND device = ?`, args: []any{a.Device},
			reset: `scope = 'device' AND device = ? AND outcome = 1`, resetArgs: []any{a.Device}}}
	case ScopeReauth:
		return []counter{{limit: LimitReauth, max: t.MaxReauth, window: t.Window,
			where: `scope = 'reauth' AND user_id = ?`, args: []any{uid},
			reset: `scope = 'reauth' AND user_id = ? AND outcome = 1`, resetArgs: []any{uid}}}
	case ScopeFactor:
		return []counter{{limit: LimitFactor, max: t.MaxFactor, window: t.Window,
			where: `scope = 'factor' AND user_id = ?`, args: []any{uid},
			reset: `scope = 'factor' AND user_id = ? AND outcome = 1`, resetArgs: []any{uid}}}
	}
	return nil
}

// successCounter 是账号成功登录的限速（陌生设备和已识别设备合计）；a 没对上账号、不是登录时返回 nil。
func (t *Throttle) successCounter(a Attempt) *counter {
	if a.UserID == nil || (a.Scope != ScopeLogin && a.Scope != ScopeDevice) {
		return nil
	}
	return &counter{limit: LimitUserRate, max: orDefault(t.MaxSuccessPerUser, DefaultMaxSuccessPerUser),
		window: t.successWindow(), where: `scope IN ('login', 'device') AND user_id = ?`, args: []any{*a.UserID},
		kind: countSuccesses}
}

// awaitingCounter 是账号"密码对了、没带动态验证码"的上限；a 没对上账号、不是登录时返回 nil。
func (t *Throttle) awaitingCounter(a Attempt) *counter {
	if a.UserID == nil || (a.Scope != ScopeLogin && a.Scope != ScopeDevice) {
		return nil
	}
	return &counter{limit: LimitAwaiting, max: orDefault(t.MaxAwaitingPerUser, DefaultMaxAwaitingPerUser),
		window: t.successWindow(), where: `scope IN ('login', 'device') AND user_id = ?`, args: []any{*a.UserID},
		kind: countAwaiting}
}

// precheckCounters 是 Check、Reserve 看的计数：失败的锁定；带着这个账号的已识别设备标记时再加上成功的限速（见 Throttle）。
func (t *Throttle) precheckCounters(a Attempt) []counter {
	out := t.failureCounters(a)
	if a.Scope == ScopeDevice {
		if c := t.successCounter(a); c != nil {
			out = append(out, *c)
		}
	}
	return out
}

// allCounters 是和 a 有关的全部计数（管理端的状态、锁定审计的截止时刻用）。
func (t *Throttle) allCounters(a Attempt) []counter {
	out := t.failureCounters(a)
	for _, c := range []*counter{t.successCounter(a), t.awaitingCounter(a)} {
		if c != nil {
			out = append(out, *c)
		}
	}
	return out
}

func (t *Throttle) since(window time.Duration) int64 {
	return t.Now().Unix() - int64(window/time.Second)
}

// condition 拼出计数 c 圈出的记录：成功、"等动态验证码"的计数是窗口内那一种结果；失败的计数是窗口内进行中的，
// 加上窗口内、自最近一次成功以来的失败（onlyFailures 为真时只要后者：Fail 据此判断"这一次刚好满了"）。
func (t *Throttle) condition(c counter, onlyFailures bool) (string, []any) {
	args := append(append([]any{}, c.args...), t.since(c.window))
	q := c.where + ` AND created_at > ?`
	switch c.kind {
	case countSuccesses:
		return q + ` AND outcome = 1`, args
	case countAwaiting:
		return q + ` AND outcome = 3`, args
	}
	failures := `outcome = 0`
	if c.reset != "" {
		// 按编号判断"之后"：结算时另插一行，编号就是完成的先后（与成功同一秒内的失败也分得清）。
		failures += ` AND id > COALESCE((SELECT MAX(id) FROM login_attempts WHERE ` + c.reset + `), 0)`
		args = append(args, c.resetArgs...)
	}
	if onlyFailures {
		return q + ` AND ` + failures, args
	}
	return q + ` AND (outcome = 2 OR (` + failures + `))`, args
}

// ceilSeconds 把等待时间向上取整到整秒，至少 1 秒：提前说"可以了"的话，再试一次还是被拒。
func ceilSeconds(d time.Duration) time.Duration {
	if d < time.Second {
		return time.Second
	}
	return (d + time.Second - 1) / time.Second * time.Second
}

// blockOf 判断计数 c 是否已满；满了返回多久之后能再试：倒数第 max 条记录离开窗口时，计数就回到上限以下。
// 记录的时间是整秒，留在窗口里的条件是 created_at > now - window，所以到 created_at + window 那一刻它就出去了。
func (t *Throttle) blockOf(ctx context.Context, q db.Querier, c counter) (*Block, error) {
	if c.max <= 0 {
		return nil, nil
	}
	cond, args := t.condition(c, false)
	var at int64
	err := q.QueryRowContext(ctx,
		`SELECT created_at FROM login_attempts WHERE `+cond+` ORDER BY created_at DESC, id DESC LIMIT 1 OFFSET ?`,
		append(args, c.max-1)...).Scan(&at)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	return &Block{Limit: c.limit, RetryAfter: ceilSeconds(time.Unix(at, 0).Add(c.window).Sub(t.Now()))}, nil
}

// worst 看一组计数，取要等最久的那个；都没满时返回 nil。
func (t *Throttle) worst(ctx context.Context, q db.Querier, cs []counter) (*Block, error) {
	var worst *Block
	for _, c := range cs {
		b, err := t.blockOf(ctx, q, c)
		if err != nil {
			return nil, err
		}
		if b != nil && (worst == nil || b.RetryAfter > worst.RetryAfter) {
			worst = b
		}
	}
	return worst, nil
}

// Check 只看不占：这次尝试现在会不会被拒（失败的锁定；已识别设备的登录另看成功的限速）。几种计数都满时取要等最久的那个。
func (t *Throttle) Check(ctx context.Context, q db.Querier, a Attempt) (*Block, error) {
	return t.worst(ctx, q, t.precheckCounters(a))
}

// NextBlock 是 a 刚被拒（或刚记了失败）之后，原样重试还要等多久：重试时先过的那些计数（同 Check），加上 also 列出的
// 几种（这一次被拒的那一种，例如 LimitAwaiting），取要等最久的那个；都没满时返回 nil。两个窗口重叠时（缺码的上限
// 10 秒后恢复、超额的这一次又让按用户名的失败满了），回答的是真的能重试的时刻，而不是先到期的那一个。
func (t *Throttle) NextBlock(ctx context.Context, q db.Querier, a Attempt, also ...string) (*Block, error) {
	cs := t.precheckCounters(a)
	for _, c := range t.allCounters(a) {
		if slices.Contains(also, c.limit) {
			cs = append(cs, c)
		}
	}
	return t.worst(ctx, q, cs)
}

// CheckSuccess 看这个账号成功的登录是不是已经到了限速（按现在的时刻数）。凭据证明之后、发会话之前在同一个事务里调用。
func (t *Throttle) CheckSuccess(ctx context.Context, q db.Querier, a Attempt) (*Block, error) {
	if c := t.successCounter(a); c != nil {
		return t.blockOf(ctx, q, *c)
	}
	return nil, nil
}

// CheckAwaiting 看这个账号"密码对了、没带动态验证码"的登录是不是已经到了上限。密码证明之后调用。
func (t *Throttle) CheckAwaiting(ctx context.Context, q db.Querier, a Attempt) (*Block, error) {
	if c := t.awaitingCounter(a); c != nil {
		return t.blockOf(ctx, q, *c)
	}
	return nil, nil
}

// BlockFor 返回 a 的某一种计数（limit）现在是否满了、要等多久；没满或者没有这种计数时返回 nil。
// 几种限制同时触发时，锁定审计各记各的截止时刻。
func (t *Throttle) BlockFor(ctx context.Context, q db.Querier, a Attempt, limit string) (*Block, error) {
	for _, c := range t.allCounters(a) {
		if c.limit == limit {
			return t.blockOf(ctx, q, c)
		}
	}
	return nil, nil
}

// Reserve 检查这次尝试会不会超限（进行中的也算），不超就记一条"进行中"占住名额。必须在写事务里调用：
// 检查和占位要一起完成，并发的请求才不会都以为还有名额。
func (t *Throttle) Reserve(ctx context.Context, q db.Querier, a Attempt) (*Ticket, *Block, error) {
	if b, err := t.Check(ctx, q, a); err != nil || b != nil {
		return nil, b, err
	}
	id, err := t.insert(ctx, q, a, outcomePending)
	if err != nil {
		return nil, nil, err
	}
	return &Ticket{ID: id, Attempt: a}, nil, nil
}

func (t *Throttle) insert(ctx context.Context, q db.Querier, a Attempt, outcome int) (int64, error) {
	var uid sql.NullInt64
	if a.UserID != nil {
		uid = sql.NullInt64{Int64: *a.UserID, Valid: true}
	}
	var device sql.NullString
	if a.Scope == ScopeDevice {
		device = sql.NullString{String: a.Device, Valid: true}
	}
	res, err := q.ExecContext(ctx,
		`INSERT INTO login_attempts (scope, user_key, user_id, ip, device, outcome, created_at) VALUES (?, ?, ?, ?, ?, ?, ?)`,
		a.Scope, a.UserKey, uid, CountingIP(a.IP), device, outcome, t.Now().Unix())
	if err != nil {
		return 0, err
	}
	return res.LastInsertId()
}

// settle 把占下的名额结算成 outcome：只在那一行仍是进行中时生效（删掉它，按现在的时刻另插一行），返回是否生效。
func (t *Throttle) settle(ctx context.Context, q db.Querier, tk *Ticket, outcome int) (bool, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM login_attempts WHERE id = ? AND outcome = ?`, tk.ID, outcomePending)
	if err != nil {
		return false, err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return false, err
	}
	_, err = t.insert(ctx, q, tk.Attempt, outcome)
	return err == nil, err
}

// Succeed 把占下的名额记成成功：按用户名、按标记、重新验证的失败从此清零（按来访地址的不清零；还在进行中的照样算）。
// 返回因为这一次刚好满了的成功登录限速（LimitUserRate）：调用方据此写"开始限速"的审计，每次只写一次。
func (t *Throttle) Succeed(ctx context.Context, q db.Querier, tk *Ticket) ([]string, error) {
	ok, err := t.settle(ctx, q, tk, outcomeSuccess)
	if err != nil || !ok {
		return nil, err
	}
	if c := t.successCounter(tk.Attempt); c != nil {
		return t.reached(ctx, q, []counter{*c})
	}
	return nil, nil
}

// Await 把占下的名额记成"密码对了、还要动态验证码"：不算失败、不算成功，计进 MaxAwaitingPerUser。
func (t *Throttle) Await(ctx context.Context, q db.Querier, tk *Ticket) error {
	_, err := t.settle(ctx, q, tk, outcomeAwaiting)
	return err
}

// Release 撤销占下的名额，这次尝试不计数（例如还没校验就出错、服务器太忙没有校验、事务回滚）。
func (t *Throttle) Release(ctx context.Context, q db.Querier, tk *Ticket) error {
	_, err := q.ExecContext(ctx, `DELETE FROM login_attempts WHERE id = ? AND outcome = ?`, tk.ID, outcomePending)
	return err
}

// Fail 把占下的名额记成失败，返回因为这一次刚好满了的计数（LimitUser 等）：调用方据此写"开始锁定"的审计，
// 每次锁定只写一次。
func (t *Throttle) Fail(ctx context.Context, q db.Querier, tk *Ticket) ([]string, error) {
	ok, err := t.settle(ctx, q, tk, outcomeFailure)
	if err != nil || !ok {
		return nil, err
	}
	return t.reached(ctx, q, t.failureCounters(tk.Attempt))
}

// reached 数一遍 cs（失败的数结算了的失败，成功的数成功），返回正好到了上限的那些。
func (t *Throttle) reached(ctx context.Context, q db.Querier, cs []counter) ([]string, error) {
	var out []string
	for _, c := range cs {
		if c.max <= 0 {
			continue
		}
		cond, args := t.condition(c, true)
		var n int
		if err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM login_attempts WHERE `+cond, args...).Scan(&n); err != nil {
			return nil, err
		}
		if n == c.max {
			out = append(out, c.limit)
		}
	}
	return out, nil
}

// Unlock 清掉一个账号相关的全部记录：陌生设备按用户名的（按账号 id，或者按用户名键）、它的已识别设备的、重新验证的
// （密码和第二因素）、成功登录的限速和"等动态验证码"的；这些记录从按来访地址的计数里也一并去掉。
// 正在进行中的尝试随之作废（迟到的结算什么都不做）。返回删除的条数。
//
// 只给服务器上的命令行用（本机的恢复手段）；后台的解锁、重置密码用 ClearFailures。
func (t *Throttle) Unlock(ctx context.Context, q db.Querier, userKey string, userID int64) (int64, error) {
	res, err := q.ExecContext(ctx, `DELETE FROM login_attempts WHERE user_id = ? OR user_key = ?`, userID, userKey)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// unlockedKey 是 ClearFailures 摘下来的登录失败记录的用户名键：不是任何输入的摘要（那些都是 "~" 加 64 位十六进制），
// 不会再被哪个用户名的计数数到。
const unlockedKey = "~"

// ClearFailures 清掉账号 userID 已经结算了的失败：陌生设备按用户名的、它的已识别设备的、重新验证的密码和第二因素的。
// 别的都不动：进行中的尝试照常结算（不会因为记录没了而漏记），成功登录的限速、"等动态验证码"的计数照旧，
// 陌生设备的失败在按来访地址的计数里照旧——这些记录只是从账号上摘下来（账号 id 清空、用户名键换成 unlockedKey），
// 不删。返回清掉的条数。后台的解锁、重置密码用它。
func (t *Throttle) ClearFailures(ctx context.Context, q db.Querier, userID int64) (int64, error) {
	res, err := q.ExecContext(ctx,
		`UPDATE login_attempts SET user_id = NULL, user_key = ? WHERE scope = 'login' AND user_id = ? AND outcome = ?`,
		unlockedKey, userID, outcomeFailure)
	if err != nil {
		return 0, err
	}
	detached, err := res.RowsAffected()
	if err != nil {
		return 0, err
	}
	res, err = q.ExecContext(ctx,
		`DELETE FROM login_attempts WHERE scope IN ('device', 'reauth', 'factor') AND user_id = ? AND outcome = ?`,
		userID, outcomeFailure)
	if err != nil {
		return 0, err
	}
	deleted, err := res.RowsAffected()
	return detached + deleted, err
}

// UserStatus 是一个账号在管理界面上看到的锁定情况。
type UserStatus struct {
	// LockedUntil：陌生设备登录这个账号被锁到什么时候（Unix 秒）；没锁为 nil。带着已识别设备标记的登录不受它影响。
	LockedUntil *int64
	// ReauthLockedUntil：这个账号的重新验证（密码或第二因素输错太多）被锁到什么时候；没锁为 nil。
	ReauthLockedUntil *int64
	// ThrottledUntil：这个账号成功的登录太频繁、暂停登录到什么时候；没有为 nil。
	ThrottledUntil *int64
	// FailuresLastDay：最近 24 小时里陌生设备登录这个账号失败了几次（含进行中的）。正在被人撞的账号这个数会一直涨。
	FailuresLastDay int
	// DeviceLockedUntil：这个账号的已识别设备里，失败次数到了上限、被锁着的，最晚锁到什么时候（Unix 秒）；没有为 nil。
	// 带着它的登录只受它自己的失败次数限制（不受 LockedUntil 影响），所以只锁了它时 LockedUntil 是 nil。解除锁定清这一路。
	DeviceLockedUntil *int64
}

// Status 返回账号的锁定情况。
func (t *Throttle) Status(ctx context.Context, q db.Querier, userID int64) (UserStatus, error) {
	var st UserStatus
	until := func(b *Block) *int64 {
		if b == nil {
			return nil
		}
		v := t.Now().Add(b.RetryAfter).Unix()
		return &v
	}
	id := userID
	login := Attempt{Scope: ScopeLogin, UserID: &id}
	b, err := t.BlockFor(ctx, q, login, LimitUser)
	if err != nil {
		return st, err
	}
	st.LockedUntil = until(b)
	if b, err = t.CheckSuccess(ctx, q, login); err != nil {
		return st, err
	}
	st.ThrottledUntil = until(b)
	var worst *Block
	for _, scope := range []string{ScopeReauth, ScopeFactor} {
		b, err := t.Check(ctx, q, Attempt{Scope: scope, UserID: &id})
		if err != nil {
			return st, err
		}
		if b != nil && (worst == nil || b.RetryAfter > worst.RetryAfter) {
			worst = b
		}
	}
	st.ReauthLockedUntil = until(worst)
	err = q.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM login_attempts WHERE scope = 'login' AND user_id = ? AND outcome IN (0, 2) AND created_at > ?`,
		userID, t.Now().Add(-24*time.Hour).Unix()).Scan(&st.FailuresLastDay)
	if err != nil {
		return st, err
	}
	devices, err := t.deviceLock(ctx, q, userID)
	st.DeviceLockedUntil = until(devices)
	return st, err
}

// deviceLock 是这个账号的已识别设备里被锁得最久的那一个（按各自的失败次数，见 ScopeDevice）；都没锁时为 nil。
// 只看窗口里在这个账号名下有过尝试的标记。
func (t *Throttle) deviceLock(ctx context.Context, q db.Querier, userID int64) (*Block, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT DISTINCT device FROM login_attempts WHERE scope = 'device' AND user_id = ? AND device IS NOT NULL AND created_at > ?`,
		userID, t.Now().Add(-t.Window).Unix())
	if err != nil {
		return nil, err
	}
	var devices []string
	for rows.Next() {
		var d string
		if err := rows.Scan(&d); err != nil {
			rows.Close()
			return nil, err
		}
		devices = append(devices, d)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	var worst *Block
	id := userID
	for _, d := range devices {
		b, err := t.BlockFor(ctx, q, Attempt{Scope: ScopeDevice, UserID: &id, Device: d}, LimitDevice)
		if err != nil {
			return nil, err
		}
		if b != nil && (worst == nil || b.RetryAfter > worst.RetryAfter) {
			worst = b
		}
	}
	return worst, nil
}

// Prune 删除 30 天前的失败和进行中的记录、1 天前的成功和"等动态验证码"的记录，返回删除的条数。
func (t *Throttle) Prune(ctx context.Context, q db.Querier) (int64, error) {
	now := t.Now()
	res, err := q.ExecContext(ctx, `DELETE FROM login_attempts WHERE created_at < ? OR (outcome IN (?, ?) AND created_at < ?)`,
		now.Add(-loginAttemptRetention).Unix(), outcomeSuccess, outcomeAwaiting, now.Add(-successRetention).Unix())
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
