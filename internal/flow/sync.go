package flow

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strconv"
	"sync"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/guard"
)

// Source 是流水的来源。真实实现包着网易客户端和各账号的会话（见 internal/accounts），测试里用假的。
type Source interface {
	// ListItems 返回某账号在某平台上的作品列表；网易只给了一部分时 Complete 为假（见 ItemList）。
	ListItems(ctx context.Context, accountID int64, platform string) (ItemList, error)
	// DailyTotals 返回某个作品在 [from, to]（北京日期，含两端）内每天的付费钻石订单汇总。
	// 没有订单的日子可以不出现在结果里。
	DailyTotals(ctx context.Context, accountID int64, platform, itemID string, from, to bjtime.Day) (map[bjtime.Day]Totals, error)
}

// ItemList 是 Source 读到的某账号某平台的作品列表。Complete 为假：网易给的证据不够说明这是全部作品（没给总数、翻页
// 途中总数变了、有的行没有作品 ID、作品数还不够它说的 Want），Problem 是原因；Items 是拿到的那些——照常新增、更新，
// 但不能据此把没拿到的作品标成消失（见 catalog.Store.MirrorPartial）。
type ItemList struct {
	Items    []catalog.RemoteItem
	Complete bool
	Want     int64  // 网易说的作品数；不知道时为 0
	Problem  string // Complete 为假时的原因（给人看的一句话）；空 = 按 Want 和拿到的件数说
}

// errListIncomplete：作品列表不完整。拿到的已经镜像了，这次不标任何作品消失；记成这个平台刷新失败（拉取记录、日志里
// 看得到），定时那一路按失败的间隔很快再试。
func errListIncomplete(platform string, list ItemList) error {
	problem := list.Problem
	if problem == "" {
		problem = fmt.Sprintf("网易说有 %d 件，只拿到 %d 件", list.Want, len(list.Items))
	}
	return apperr.New(http.StatusBadGateway, "netease_list_incomplete", "网易作品列表不完整："+problem)
}

// ErrAccountUnavailable 表示账号没有可用的登录会话。Source 遇到这种情况应返回（或包装）它，
// 这样调度器会停下这个账号剩余的拉取，而不是把每个组件都记一次失败。
var ErrAccountUnavailable = errors.New("网易账号不可用")

// abortedMessage 是被取消（服务退出）的拉取在拉取记录里的说明。
const abortedMessage = "已中止"

// restartAbortMessage 是服务启动时收掉上次没收尾的拉取记录时写的说明（见 Store.AbortUnfinishedRuns）。
const restartAbortMessage = "已中止：服务重启"

// legacyRestartAbortMessage 是 2026-12 之前 restartAbortMessage 的写法：库里已经写下的记录还是它，认"被中止"时两种都认
// （见 refreshStreak）。
const legacyRestartAbortMessage = "已中止：服务重启时这次拉取还没有结束"

// listingsRetryBase：定时任务刷新作品列表失败后，隔这么久再试；连续失败时逐次加倍，最长 6 小时（同 backoff）。
// 10 分钟是拉取计划里刷新间隔的下限：偶尔一次超时，下一次刷新不比正常晚；网易持续出错、作品列表自相矛盾这类
// 不会自己好的，几次之后一天只试几次，不再每分钟一条失败记录、一条 WARN。账号重新登录过就不等（见 listingsDue）。
const listingsRetryBase = 10 * time.Minute

// EmptyReply 是一次因为"空回复"没有覆盖库里流水的拉取（开头一段变成零单、整段为空的流水争议，见 DisputeError）：
// 哪个"组件 × 平台"、哪段日期、库里这几天原有多少单。
type EmptyReply struct {
	AccountID int64
	ListingID int64
	From, To  bjtime.Day
	Orders    int64
	At        int64 // Unix 秒
}

// DefaultFormConfigTimeout 是定时任务读一个账号的表单配置最多等多久（Syncer.FormConfigTimeout 为 0 时）。真机一次几百
// 毫秒；账号管理器的限速、重试都算在里面。
const DefaultFormConfigTimeout = 15 * time.Second

func (y *Syncer) formConfigTimeout() time.Duration {
	if y.FormConfigTimeout > 0 {
		return y.FormConfigTimeout
	}
	return DefaultFormConfigTimeout
}

// DefaultStatementsTimeout 是定时任务读一个账号的结算单最多等多久（Syncer.StatementsTimeout 为 0 时）：两个平台、头一回还要读
// 一次 users/me，最多三个请求；账号管理器的限速、重试都算在里面。
const DefaultStatementsTimeout = 30 * time.Second

func (y *Syncer) statementsTimeout() time.Duration {
	if y.StatementsTimeout > 0 {
		return y.StatementsTimeout
	}
	return DefaultStatementsTimeout
}

// Statements 是定时任务顺带读的各网易账号的结算单（收益预估用；internal/statements 实现）。
type Statements interface {
	// StatementsDue 报告账号 accountID 的结算单这时要不要读（有平台没读过、过期了、失败后退避期满）。
	StatementsDue(ctx context.Context, accountID int64, now time.Time) (bool, error)
	// RefreshStatements 读一次到期的平台并存下（成功、失败都由它记），返回读的错误。
	RefreshStatements(ctx context.Context, accountID int64) error
}

// FormConfigs 是定时任务顺带读的各网易账号的作品表单配置（mc_consts，宣传图图位从这里来；internal/formconfig 实现）。
type FormConfigs interface {
	// FormConfigDue 报告账号 accountID 的表单配置这时要不要读（没读过、过期了、失败后退避期满）。
	FormConfigDue(ctx context.Context, accountID int64, now time.Time) (bool, error)
	// RefreshFormConfig 读一次并存下（成功、失败都由它记），返回读的错误。
	RefreshFormConfig(ctx context.Context, accountID int64) error
}

// Syncer 按拉取计划把流水同步进库。
type Syncer struct {
	Store   *Store
	Catalog *catalog.Store
	Source  Source
	Now     func() time.Time
	Log     *slog.Logger
	// FormConfigs 不为 nil 时，定时任务每一轮刷新完作品列表之后顺带读到期的表单配置（见 refreshDueFormConfigs）。
	FormConfigs FormConfigs
	// FormConfigTimeout 是读一个账号的表单配置最多等多久；0 时用 DefaultFormConfigTimeout。
	FormConfigTimeout time.Duration
	// Statements 不为 nil 时，定时任务每一轮读完表单配置之后顺带读到期的结算单（见 refreshDueStatements）。
	Statements Statements
	// StatementsTimeout 是读一个账号的结算单最多等多久；0 时用 DefaultStatementsTimeout。
	StatementsTimeout time.Duration
	// OnEmptyReply 在网易回复的开头一段一单都没有、库里这几天却有订单、因此没有覆盖时调用（不论这个"组件 × 平台"
	// 这次最后算不算失败：补缺口时延长的那段被挡下、退回平时的窗口拉成功了，也报），可以为 nil。在拉取的 goroutine 里
	// 同步调用，要马上返回（通知那边只是排进队列）。导出的字段在第一次使用前设好，之后不要再改。
	OnEmptyReply func(EmptyReply)

	mu       sync.Mutex
	busyLog  map[string]time.Time       // 后台的读碰上账号正忙、记过 INFO 的时刻（键是"哪种读/账号"，见 noteBusy）
	gates    map[int64]accountGate      // 各账号的拉取锁
	listings map[int64]listingsSchedule // 定时任务刷新各账号作品列表的进度（只在内存里）
	catchUps map[int64]catchUpState     // 补缺口失败后的退避，键是 listing（只在内存里：进程重启后马上再试）

	// waiting 只给测试用：由人发起的拉取要排队等一个正忙的账号时，开始等之前调用。
	waiting func(accountID int64)

	// guards 是后台兜底（见 internal/guard）：拉某一个作品、刷新某一个平台的列表、处理某一个账号时 panic 了，这一件按
	// 失败算（记失败、退避，拉取记录照常收尾），账号锁照常放开，别的照常。
	guards guard.Guard
}

// errProgram：拉取、刷新作品列表时平台自己出了程序错误（panic，详情只在服务日志里）。按失败处理：记进拉取状态、退避。
var errProgram = errors.New("程序错误（见服务日志）")

func NewSyncer(store *Store, cat *catalog.Store, source Source, log *slog.Logger) *Syncer {
	if log == nil {
		log = slog.Default()
	}
	return &Syncer{
		Store: store, Catalog: cat, Source: source, Now: time.Now, Log: log,
		gates:    make(map[int64]accountGate),
		listings: make(map[int64]listingsSchedule),
		catchUps: make(map[int64]catchUpState),
	}
}

// accountGate 是一个账号的拉取锁：同一个账号同一时间只跑一批拉取（定时的、手动的、刷新作品列表都算），既避免
// 并发请求触发网易限流，也保证会话 Cookie 的更新不交错。用容量为 1 的通道而不是 sync.Mutex：排队等它的时候
// 能响应取消，服务退出时不必等别人把一整批跑完。
type accountGate chan struct{}

func (y *Syncer) gate(accountID int64) accountGate {
	y.mu.Lock()
	defer y.mu.Unlock()
	g, ok := y.gates[accountID]
	if !ok {
		g = make(accountGate, 1)
		y.gates[accountID] = g
	}
	return g
}

// tryLock 账号空闲时占住它；正忙时立刻返回 false（定时任务用：正忙就跳过，下一轮再来）。
func (g accountGate) tryLock() bool {
	select {
	case g <- struct{}{}:
		return true
	default:
		return false
	}
}

func (g accountGate) unlock() { <-g }

// lockAccount 占住账号，正忙时排队等（由人发起的拉取用）；ctx 结束时放弃等待，返回 ctx 的错误。
func (y *Syncer) lockAccount(ctx context.Context, accountID int64) (accountGate, error) {
	g := y.gate(accountID)
	if g.tryLock() {
		return g, nil
	}
	if y.waiting != nil {
		y.waiting(accountID)
	}
	select {
	case g <- struct{}{}:
		return g, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// target 是一个待拉取的"组件 × 平台"（listing）。
type target struct {
	ListingID int64
	AccountID int64
	Platform  string
	ItemID    string // 这个平台上的作品自己的 ID（电脑版的和手机版的不同）
	Interval  int    // 组件单独设置的间隔（分钟）；0 = 用全局默认
	NextDue   int64
	// MissingSince：从网易作品列表消失的时刻（Unix 秒）；0 = 还在。只有 SyncVanished 会拉到消失了的。
	MissingSince int64
}

// interval 是这个"组件 × 平台"的拉取间隔：组件单独设了就用它，否则用全局默认。
func (t target) interval(settings Settings) time.Duration {
	if t.Interval > 0 {
		return time.Duration(t.Interval) * time.Minute
	}
	return time.Duration(settings.DefaultIntervalMinutes) * time.Minute
}

// Filter 选出要拉取的"组件 × 平台"；零值表示全部。按组件选时包括它上架的每个平台。
type Filter struct {
	ListingIDs  []int64
	AccountID   int64
	ComponentID int64
	// OnlyReady 为真时跳过会话不可用的账号（定时任务用）；手动拉取不跳过，让错误明确报出来。
	OnlyReady bool
}

// loadTargets 选出要拉的"组件 × 平台"：没设成跳过拉取、网易作品列表里还在、不按从未上架处理（NeverListedUnsoldSQL：
// 从未上架的没有销售，以前拉它们只攒下了失败；库里有过订单的照拉）、所属账号启用中。
func (y *Syncer) loadTargets(ctx context.Context, f Filter) ([]target, error) {
	return y.loadTargetsWhere(ctx, f, `l.missing_since IS NULL`)
}

// loadTargetsWhere 同 loadTargets，只是"网易作品列表里还在"换成 presence（关于 l.missing_since 的条件）。
func (y *Syncer) loadTargetsWhere(ctx context.Context, f Filter, presence string) ([]target, error) {
	// 订单按这个平台上作品自己的 ID 取（listing 的 item_id）：用手机版的 ID 取电脑版的订单，网易会返回失败。
	// 拉取间隔在组件上，两个平台共用。
	query := `SELECT l.id, c.account_id, l.platform, l.item_id, COALESCE(c.sync_interval_minutes, 0),
	                 COALESCE(st.next_due_at, 0), COALESCE(l.missing_since, 0)
	          FROM listings l
	          JOIN components c ON c.id = l.component_id
	          JOIN netease_accounts a ON a.id = c.account_id
	          LEFT JOIN sync_state st ON st.listing_id = l.id
	          WHERE l.skip_sync = 0 AND ` + presence + ` AND a.is_active = 1 AND NOT ` + NeverListedUnsoldSQL("l")
	var args []any
	if f.OnlyReady {
		query += ` AND a.session_state = 'ok'`
	}
	if f.AccountID != 0 {
		query += ` AND c.account_id = ?`
		args = append(args, f.AccountID)
	}
	if f.ComponentID != 0 {
		query += ` AND l.component_id = ?`
		args = append(args, f.ComponentID)
	}
	if len(f.ListingIDs) > 0 {
		query += ` AND l.id IN (` + placeholders(len(f.ListingIDs)) + `)`
		for _, id := range f.ListingIDs {
			args = append(args, id)
		}
	}
	query += ` ORDER BY c.account_id, l.id`
	rows, err := y.Store.DB.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.ListingID, &t.AccountID, &t.Platform, &t.ItemID, &t.Interval, &t.NextDue, &t.MissingSince); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// Summary 是一次拉取的结果。
type Summary struct {
	RunIDs    []int64
	Total     int // 要拉的"组件 × 平台"个数
	Succeeded int
	Failed    int
	Errors    []string // 每个账号最多一条有代表性的错误
	// Unavailable 是因为账号不可用（Source 返回 ErrAccountUnavailable：没有登录、会话失效又没能自动重新登录、停用）
	// 而没拉完的账号，每个账号一条。这个账号剩下的"组件 × 平台"不再尝试，也不算失败、不退避（账号恢复后它们本来
	// 就是到期状态）：它们算在 Total 里，不在 Succeeded、Failed 里。没有这样的账号时为 nil。
	Unavailable []UnavailableAccount
	// Aborted：ctx 被取消（服务退出），有账号没拉完就停下了。手上那一个不算失败、拉取状态不动，拉取记录以
	// "已中止"收尾；排队时就被取消的账号不记拉取记录。
	Aborted bool
}

// UnavailableAccount 是一个因为不可用而没拉完的网易账号。
type UnavailableAccount struct {
	AccountID int64
	Reason    string // Source 给的原因（给人看的中文，例如"网易账号未登录"）
	Skipped   int    // 因此没拉的"组件 × 平台"个数（含发现不可用的那一个）
}

// skippedOf 是因为账号不可用没拉的个数。
func skippedOf(s Summary) int {
	n := 0
	for _, u := range s.Unavailable {
		n += u.Skipped
	}
	return n
}

func (s *Summary) merge(o Summary) {
	s.RunIDs = append(s.RunIDs, o.RunIDs...)
	s.Total += o.Total
	s.Succeeded += o.Succeeded
	s.Failed += o.Failed
	s.Errors = append(s.Errors, o.Errors...)
	s.Unavailable = append(s.Unavailable, o.Unavailable...)
	s.Aborted = s.Aborted || o.Aborted
}

// span 是一个"组件 × 平台"这次拉的日期 [From, To]。Base 不为空时，From 是为了补缺口从 Base 往前延长的：
// 延长了的这一段拉失败了，就退回 [Base, To] 再拉一次，老日子的问题不拖住新数据（见 runAccount）。
type span struct {
	From, To, Base bjtime.Day
}

// window 决定一个"组件 × 平台"这次拉哪段日期。
type window func(t target) span

// accountPlan 是一个账号这一批要拉的"组件 × 平台"、拉哪段日期，以及拉取记录的种类。
type accountPlan struct {
	accountID int64
	kind      string // schedule / backfill / manual
	targets   []target
	win       window
}

// accountResult 是一个账号这一批的结果。ran 为假：正忙被跳过（定时任务），或排队时被取消（由人发起的）。
type accountResult struct {
	plan accountPlan
	ran  bool
	sum  Summary
}

// RunDue 是定时任务的一轮：刷新到期的作品列表（新作品随之成为组件），顺带读到期的表单配置（FormConfigs），然后拉取
// 到期的"组件 × 平台"；每个账号每天过了回补时间后的第一轮，改为把它所有"组件 × 平台"最近一段日子整段重拉，以修正之后
// 才发生的退款。
// 正有别的拉取在跑的账号这一轮跳过（作品列表、流水都是），下一轮再来。
//
// 拉哪段日期：平时是昨天和今天，回补是回补窗口；没拉全的日子（第一次拉取、账号掉线后恢复、作品从网易列表里消失又
// 回来、连续失败后恢复都会留下）在 catchUpFrom 往后的，顺带往前延长到第一天没拉全的那天，一次补上（见 coverage.go）。
// 亲眼看见刚上架的作品从上架下限（最后一次确认它没上架的那天，见 ListingStarts）起拉：那之前没有销售，不拉，也不算没拉全。
//
// 从未上架的不拉（见 loadTargets）。每一轮先把它们以前攒下的失败清掉（clearUnlisted），拉取计划停了也清。
func (y *Syncer) RunDue(ctx context.Context) (Summary, error) {
	var total Summary
	if err := y.Store.clearUnlisted(ctx); err != nil {
		return total, err
	}
	settings, err := y.Store.LoadSettings(ctx)
	if err != nil {
		return total, err
	}
	if !settings.Enabled {
		return total, nil
	}
	now := y.Now()
	today := bjtime.Of(now)
	backfillFrom := today.AddDays(-(settings.BackfillDays - 1))

	y.refreshDueListings(ctx, settings, now)
	y.refreshDueFormConfigs(ctx, now)
	y.refreshDueStatements(ctx, now)

	targets, err := y.loadTargets(ctx, Filter{OnlyReady: true})
	if err != nil {
		return total, err
	}
	backfilled, err := y.Store.backfilledToday(ctx, today)
	if err != nil {
		return total, err
	}
	backfillTime := now.In(bjtime.Zone).Hour() >= settings.BackfillHour

	var plans []accountPlan
	var ids []int64
	for _, p := range groupByAccount(targets) {
		if backfillTime && !backfilled[p.accountID] {
			p.kind = "backfill"
		} else {
			p.kind = "schedule"
			due := p.targets[:0:0]
			for _, t := range p.targets {
				if t.NextDue <= now.Unix() {
					due = append(due, t)
				}
			}
			p.targets = due
		}
		if len(p.targets) == 0 {
			continue
		}
		for _, t := range p.targets {
			ids = append(ids, t.ListingID)
		}
		plans = append(plans, p)
	}
	if len(plans) == 0 {
		return total, nil
	}
	horizon, err := y.Store.catchUpFrom(ctx, today, backfillFrom)
	if err != nil {
		return total, err
	}
	// 下面的窗口最早从 horizon 开始，上架下限不晚于它的不受影响。
	starts, err := ListingStarts(ctx, y.Store.DB, ids, horizon)
	if err != nil {
		return total, err
	}
	// 昨天和今天总在窗口里，只看更早的。
	gaps, err := y.Store.firstGaps(ctx, ids, horizon, today.AddDays(-2), starts)
	if err != nil {
		return total, err
	}
	for i := range plans {
		// 平时只重拉昨天和今天：昨天的数据在跨零点后还可能变（晚到的订单、当天的退款）。
		base := today.AddDays(-1)
		if plans[i].kind == "backfill" {
			base = backfillFrom
		}
		plans[i].win = func(t target) span {
			// 上架下限之前的不拉。下限是确认没上架的那天，不会晚于今天；时钟往回拨过时按今天算，不倒过来拉。
			from := min(max(base, starts[t.ListingID].From), today)
			s := span{From: from, To: today}
			if gap, ok := gaps[t.ListingID]; ok && gap < from && y.catchUpAllowed(t.ListingID, now) {
				s.Base, s.From = from, gap
			}
			return s
		}
	}

	var finished []int64
	for _, r := range y.runPlans(ctx, plans, settings, nil, false) {
		total.merge(r.sum)
		// 真的整段回补完了才记"今天已回补"：被跳过的（正忙）、被取消的、中途发现账号不可用的，今天晚些时候再补。
		// 个别"组件 × 平台"失败不影响：它们按退避时间自己重试，没拉全的日子也会被补上。
		if r.plan.kind == "backfill" && r.ran && !r.sum.Aborted && len(r.sum.Unavailable) == 0 && len(r.sum.RunIDs) > 0 {
			finished = append(finished, r.plan.accountID)
		}
	}
	// 服务退出时这一笔写不进去：下次启动重新回补，正好补上被中止的那部分。
	if err := y.Store.markBackfilled(ctx, today, finished); err != nil {
		return total, err
	}
	return total, nil
}

// groupByAccount 把待拉取的按账号分组，账号的先后与 targets 里第一次出现的先后相同。
func groupByAccount(targets []target) []accountPlan {
	var out []accountPlan
	index := make(map[int64]int)
	for _, t := range targets {
		i, ok := index[t.AccountID]
		if !ok {
			i = len(out)
			index[t.AccountID] = i
			out = append(out, accountPlan{accountID: t.AccountID})
		}
		out[i].targets = append(out[i].targets, t)
	}
	return out
}

// catchUpState 是一个"组件 × 平台"补缺口失败后的退避：连续失败的次数、什么时候再试。
type catchUpState struct {
	failures int
	retryAt  time.Time
}

// catchUpAllowed 报告这一轮能不能为了补缺口把 listing 的窗口往前延长：上次补缺口失败后，等过了退避时间才再试。
func (y *Syncer) catchUpAllowed(listingID int64, now time.Time) bool {
	y.mu.Lock()
	defer y.mu.Unlock()
	st, ok := y.catchUps[listingID]
	return !ok || !now.Before(st.retryAt)
}

// noteCatchUp 记下一次补缺口的结果：成功就清掉退避；失败时间隔逐次加倍（同 backoff）。
func (y *Syncer) noteCatchUp(listingID int64, ok bool, interval time.Duration) {
	y.mu.Lock()
	defer y.mu.Unlock()
	if ok {
		delete(y.catchUps, listingID)
		return
	}
	if y.catchUps == nil {
		y.catchUps = make(map[int64]catchUpState)
	}
	st := y.catchUps[listingID]
	st.failures++
	st.retryAt = y.Now().Add(backoff(interval, st.failures))
	y.catchUps[listingID] = st
}

// SyncNow 立即拉取选中的"组件 × 平台"（手动触发）。from/to 为空时拉回补窗口那么长的最近一段。
// 账号正忙（有别的拉取在跑）时排队等它；排队时被取消就不拉这个账号（Summary.Aborted）。
// 选中的里面跳过拉取的、网易作品列表里看不到的、从未上架的不拉（同 loadTargets）：全是这样的时候 Total 为 0，没有失败。
// 日期按给的拉，不按上架下限截：人明确要拉的那段照拉。已经从作品列表消失的用 SyncVanished。
func (y *Syncer) SyncNow(ctx context.Context, f Filter, from, to bjtime.Day, by *int64) (Summary, error) {
	settings, err := y.Store.LoadSettings(ctx)
	if err != nil {
		return Summary{}, err
	}
	today := bjtime.Of(y.Now())
	if to == "" {
		to = today
	}
	if from == "" {
		from = to.AddDays(-(settings.BackfillDays - 1))
	}
	if from > to {
		return Summary{}, errors.New("开始日期不能晚于结束日期")
	}
	f.OnlyReady = false
	targets, err := y.loadTargets(ctx, f)
	if err != nil {
		return Summary{}, err
	}
	plans := groupByAccount(targets)
	for i := range plans {
		plans[i].kind = "manual"
		plans[i].win = func(target) span { return span{From: from, To: to} }
	}
	var total Summary
	for _, r := range y.runPlans(ctx, plans, settings, by, true) {
		total.merge(r.sum)
	}
	return total, nil
}

// SyncVanished 对已经从网易作品列表消失的"组件 × 平台"按日期定向补拉（手动）：f 选中的里面已经消失的（没设成跳过拉取、
// 不按从未上架处理、所属账号启用中），每个只拉 [from, to] 里不晚于它消失那天（消失时刻的北京日期）的日子——作品消失当天
// 和之前还可能有销售，消失之后的不拉。from/to 规则同 SyncNow。消失那天早于 from 的不拉、不算失败；全是这样的时候 Total 为 0。
// 自动调度仍然不拉消失了的（见 loadTargets）。拉取记录的种类同手动拉取（manual）。
func (y *Syncer) SyncVanished(ctx context.Context, f Filter, from, to bjtime.Day, by *int64) (Summary, error) {
	settings, err := y.Store.LoadSettings(ctx)
	if err != nil {
		return Summary{}, err
	}
	today := bjtime.Of(y.Now())
	if to == "" {
		to = today
	}
	if from == "" {
		from = to.AddDays(-(settings.BackfillDays - 1))
	}
	if from > to {
		return Summary{}, errors.New("开始日期不能晚于结束日期")
	}
	f.OnlyReady = false
	all, err := y.loadTargetsWhere(ctx, f, `l.missing_since IS NOT NULL`)
	if err != nil {
		return Summary{}, err
	}
	var targets []target
	for _, t := range all {
		if vanished := bjtime.Of(time.Unix(t.MissingSince, 0)); vanished >= from {
			targets = append(targets, t)
		}
	}
	plans := groupByAccount(targets)
	for i := range plans {
		plans[i].kind = "manual"
		plans[i].win = func(t target) span {
			return span{From: from, To: min(to, bjtime.Of(time.Unix(t.MissingSince, 0)))}
		}
	}
	var total Summary
	for _, r := range y.runPlans(ctx, plans, settings, by, true) {
		total.merge(r.sum)
	}
	return total, nil
}

// runPlans 各账号并行、账号内串行地拉取，结果与 plans 一一对应。
// wait 为假时，正忙的账号直接跳过（定时任务下一轮再来）；为真时排队等它空出来（手动触发），排队时被取消就不拉。
func (y *Syncer) runPlans(ctx context.Context, plans []accountPlan, settings Settings, by *int64, wait bool) []accountResult {
	results := make([]accountResult, len(plans))
	var wg sync.WaitGroup
	for i, p := range plans {
		results[i].plan = p
		wg.Add(1)
		go func() {
			defer wg.Done()
			// 兜底：runAccount 自己接住拉每一个作品时的 panic；这里接的是剩下的（排队、记账出了问题），这个账号这一批
			// 按失败算。账号锁在 defer 里放开，panic 了也照样放开。
			if !y.guards.Run(y.Log, "拉取一个账号的流水", func() {
				var g accountGate
				if wait {
					var err error
					if g, err = y.lockAccount(ctx, p.accountID); err != nil {
						// 排队时被取消：这个账号这一批不拉了，没开始也就没有拉取记录。
						results[i].sum = Summary{Total: len(p.targets), Errors: []string{abortedMessage}, Aborted: true}
						return
					}
				} else if g = y.gate(p.accountID); !g.tryLock() {
					return
				}
				defer g.unlock()
				results[i].ran = true
				results[i].sum = y.runAccount(ctx, p, settings, by)
			}) {
				results[i].sum = Summary{Total: len(p.targets), Failed: len(p.targets), Errors: []string{errProgram.Error()}}
			}
		}()
	}
	wg.Wait()
	return results
}

// runAccount 依次拉一个账号的"组件 × 平台"，调用方已经占住了这个账号。
//
// 被取消（服务退出）时：手上那一个是被打断的，不是它自己出了问题——不算失败、不写它的拉取状态，下次到期照常拉；
// 剩下的不再拉；拉取记录照样写结束时间，说明是"已中止"，数字是取消前做完的。网易已经回复、数据已经在手上的那个，
// 整段保存并记下成功（一个事务，不会存一半），不因为取消而扔掉。所以拉取记录、拉取状态、流水的写入都不随 ctx 取消。
//
// 为了补缺口而往前延长了的窗口（span.Base 不为空）拉失败了（不是账号不可用、不是被取消）：记下补缺口的退避，马上退回
// 平时的窗口再拉一次，这一个"组件 × 平台"的成败按退回后的那一次算——网易取不回老日子，不该连今天的流水也拉不到。
func (y *Syncer) runAccount(ctx context.Context, p accountPlan, settings Settings, by *int64) (sum Summary) {
	kind, accountID, targets, win := p.kind, p.accountID, p.targets, p.win
	sum = Summary{Total: len(targets)}
	if ctx.Err() != nil {
		sum.Aborted = true
		sum.Errors = append(sum.Errors, abortedMessage)
		return sum
	}
	runID, err := y.Store.startRun(ctx, kind, accountID, by)
	if err != nil {
		if ctx.Err() != nil {
			sum.Aborted = true
			sum.Errors = append(sum.Errors, abortedMessage)
			return sum
		}
		sum.Errors = append(sum.Errors, err.Error())
		return sum
	}
	sum.RunIDs = []int64{runID}
	keep := context.WithoutCancel(ctx)
	var runErr string
	// 兜底：拉每一个作品时的 panic 在下面就地接住、按那一个失败算；万一记账的部分 panic 了，这里让拉取记录照常收尾
	// （没处理完的算失败），不停在"进行中"。
	finished, current := false, -1 // current：正在处理、还没记下成败的那一个
	defer func() {
		if finished {
			return
		}
		if r := recover(); r != nil {
			y.guards.Report(y.Log, "拉取一个账号的流水", r)
			if current >= 0 { // 手上那一个按失败退避，下一轮不马上再来
				t := targets[current]
				y.guards.Run(y.Log, "记录拉取失败状态", func() {
					_ = y.Store.markFailure(keep, t.ListingID, errProgram.Error(), "", func(failures int) int64 {
						return y.Now().Add(backoff(t.interval(settings), failures)).Unix()
					})
				})
			}
			sum.Failed = sum.Total - sum.Succeeded - skippedOf(sum)
			sum.Errors = append(sum.Errors, errProgram.Error())
			if err := y.Store.finishRun(keep, runID, sum.Total, sum.Succeeded, sum.Failed, errProgram.Error()); err != nil {
				y.Log.Error("记录拉取结果出错", "run", runID, "error", err)
			}
		}
	}()
	for i, t := range targets {
		current = i
		if ctx.Err() != nil {
			current = -1
			sum.Aborted, runErr = true, abortedMessage
			break
		}
		w := win(t)
		interval := t.interval(settings)
		from := w.From
		var err error
		if !y.guards.Run(y.Log, "拉取一个作品的流水", func() { from, err = y.pullOne(ctx, keep, t, w, interval) }) {
			// 兜底：按这一个失败算——记失败、按退避再试，不会每一轮马上再崩一次，也不会被当成拉成功了。
			from, err = w.From, errProgram
		}
		if err != nil && ctx.Err() != nil {
			sum.Aborted, runErr = true, abortedMessage
			break
		}
		if errors.Is(err, ErrAccountUnavailable) {
			// 账号掉线：剩下的不再尝试，也不给每一个记失败；账号恢复后它们本来就是到期状态。
			sum.Unavailable = append(sum.Unavailable, UnavailableAccount{AccountID: accountID, Reason: err.Error(), Skipped: len(targets) - i})
			runErr = err.Error()
			break
		}
		if err != nil {
			sum.Failed++
			if runErr == "" {
				runErr = err.Error()
			}
			y.Log.Warn("拉取流水失败", "listing", t.ListingID, "account", accountID, "error", err)
			markErr := y.Store.markFailure(keep, t.ListingID, err.Error(), errorCode(err), func(failures int) int64 {
				return y.Now().Add(backoff(interval, failures)).Unix()
			})
			if markErr != nil {
				y.Log.Error("记录拉取失败状态出错", "listing", t.ListingID, "error", markErr)
			}
			continue
		}
		// 这次成功了，更早的日子可能还有没裁决的争议（短窗口碰不到它们）：照样写在"最近的错误"里。
		note, err := y.Store.openDisputeNote(keep, t.ListingID)
		if err != nil {
			y.Log.Error("读取流水争议出错", "listing", t.ListingID, "error", err)
		}
		if err := y.Store.markSuccess(keep, t.ListingID, from, w.To, y.Now().Add(interval).Unix(), note); err != nil {
			y.Log.Error("记录拉取成功状态出错", "listing", t.ListingID, "error", err)
		}
		sum.Succeeded++
	}
	if runErr != "" {
		sum.Errors = append(sum.Errors, runErr)
	}
	finished = true
	if err := y.Store.finishRun(keep, runID, sum.Total, sum.Succeeded, sum.Failed, runErr); err != nil {
		y.Log.Error("记录拉取结果出错", "run", runID, "error", err)
	}
	return sum
}

// errorCode 是拉取出错时记进拉取状态的代号：错误链里业务错误（*apperr.Error）的 code；没有时（程序错误、流水争议、
// 本地出错）为空串。
func errorCode(err error) string {
	if ae, ok := apperr.As(err); ok {
		return ae.Code
	}
	return ""
}

// pullOne 拉一个"组件 × 平台"的 [w.From, w.To] 并存进库，返回实际拉的起点和结果。拉回来就存（比库里少的日子记成
// 争议，见 saveFetched）；网易已经回复、数据在手上的，被取消也照样存。为了补缺口往前延长了的（w.Base 不为空）拉失败了
// （不是账号不可用、不是被取消），记下补缺口的退避，退回平时的窗口 [w.Base, w.To] 再拉一次，按这一次算。
//
// 这次产生了争议（*DisputeError）而窗口没到它能拉到的最后一天的（今天；已经从作品列表消失的是消失那天——重新拉取一个过去
// 的结算期、补拉已消失的平台、指定了日期的手动拉取），接着把 [w.To 的下一天, 那一天] 也拉了存进去：订单从争议日挪到了之后
// 的日子时，那边的变多当场被看见、挂成关联日。接着拉的这一段不改这一次的结果（仍是那个争议），没成功时把原因接在后面；
// 争议照记，争议日之后的那几天也就还没在候选值之后取过数，裁决"保留库里的"会被挡下，直到再把它们拉一遍（见
// ResolveDisputesSeenIn）。
func (y *Syncer) pullOne(ctx, keep context.Context, t target, w span, interval time.Duration) (bjtime.Day, error) {
	fetch := func(from, to bjtime.Day) error {
		started := y.Now().Unix() // 一天拉全了没有按开始取数的时刻判断（见 saveFetched）
		days, err := y.Source.DailyTotals(ctx, t.AccountID, t.Platform, t.ItemID, from, to)
		if err != nil {
			return err
		}
		err = y.Store.saveFetched(keep, t.ListingID, from, to, days, started)
		var disputed *DisputeError
		if errors.As(err, &disputed) && y.OnEmptyReply != nil {
			if from, to, orders, ok := disputed.emptyReply(); ok {
				y.OnEmptyReply(EmptyReply{AccountID: t.AccountID, ListingID: t.ListingID, From: from, To: to, Orders: orders, At: y.Now().Unix()})
			}
		}
		return err
	}
	from := w.From
	err := fetch(from, w.To)
	if w.Base != "" {
		switch {
		case err == nil:
			y.noteCatchUp(t.ListingID, true, interval)
		case ctx.Err() == nil && !errors.Is(err, ErrAccountUnavailable):
			y.noteCatchUp(t.ListingID, false, interval)
			y.Log.Warn("补拉没拉全的日子失败，先只拉平时的那一段", "listing", t.ListingID, "account", t.AccountID,
				"from", string(from), "error", err)
			from = w.Base
			err = fetch(from, w.To)
		}
	}
	var disputed *DisputeError
	last, lastText := bjtime.Of(y.Now()), "今天"
	if t.MissingSince != 0 {
		if v := bjtime.Of(time.Unix(t.MissingSince, 0)); v < last {
			last, lastText = v, "消失那天"
		}
	}
	if errors.As(err, &disputed) && w.To < last && ctx.Err() == nil {
		if cerr := fetch(w.To.AddDays(1), last); cerr != nil {
			y.Log.Warn("产生争议之后接着拉到"+lastText+"没有成功", "listing", t.ListingID, "account", t.AccountID,
				"from", string(w.To.AddDays(1)), "to", string(last), "error", cerr)
			err = fmt.Errorf("%w；接着拉到%s：%v", err, lastText, cerr)
		}
	}
	return from, err
}

// backoff：连续失败时逐次加倍等待，最长 6 小时，免得一直打一个出问题的接口。
func backoff(interval time.Duration, failures int) time.Duration {
	const max = 6 * time.Hour
	d := interval
	for i := 1; i < failures && d < max; i++ {
		d *= 2
	}
	if d > max {
		d = max
	}
	return d
}

// ───────────────────────── 作品列表 ─────────────────────────

// readyAccount 是一个启用中、会话正常的账号，带着它上次登录的时间（判断"重新登录过"用）。
type readyAccount struct {
	id        int64
	lastLogin int64 // Unix 秒；0 = 没记
	// fast：作品列表此刻要加快刷新（有结果要等，见 listings_fast.go）；只有 refreshDueListings 填它。
	fast bool
}

func (y *Syncer) readyAccounts(ctx context.Context) ([]readyAccount, error) {
	rows, err := y.Store.DB.QueryContext(ctx,
		`SELECT id, COALESCE(last_login_at, 0) FROM netease_accounts
		 WHERE is_active = 1 AND session_state = 'ok' ORDER BY sort_order, id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []readyAccount
	for rows.Next() {
		var a readyAccount
		if err := rows.Scan(&a.id, &a.lastLogin); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// listingsSchedule 是定时任务刷新一个账号作品列表的进度。只在内存里：进程重启后第一轮就刷新一次。
type listingsSchedule struct {
	at       time.Time // 上次刷新（定时的或人工的）结束的时间
	failures int       // 到那次为止连续失败的次数；0 = 那次成功了
}

// listingsDue 判断定时任务这一轮要不要刷新账号 a 的作品列表：
//
//   - 这个进程还没刷新过它：刷新；
//   - 它在上次刷新之后重新登录过（会话失效后恢复、换了 Cookie、改了密码重新登录）：马上刷新，不等间隔；
//   - 上次成功了：过了拉取计划里的刷新间隔 every 再刷新；账号有结果要等（a.fast，见 listings_fast.go）时过了 ListingsFastEvery 就刷新；
//   - 上次失败了：10 分钟后再试，连续失败时间隔加倍，最长 6 小时（listingsRetryBase）。加快不缩短失败的退避：网易出错时不能每
//     5 分钟撞一次。
func (y *Syncer) listingsDue(a readyAccount, now time.Time, every time.Duration) bool {
	y.mu.Lock()
	s, ok := y.listings[a.id]
	y.mu.Unlock()
	switch {
	case !ok:
		return true
	case a.lastLogin > s.at.Unix():
		return true
	case s.failures == 0 && a.fast:
		return now.Sub(s.at) >= min(every, ListingsFastEvery-listingsFastSlack)
	case s.failures == 0:
		return now.Sub(s.at) >= every
	}
	return now.Sub(s.at) >= backoff(listingsRetryBase, s.failures)
}

// noteListings 记下一次刷新的结果（被取消的不记）。人工刷新也记：不论成败，定时那一路都从这时重新计时——
// 人工失败了，连续失败的次数从 1 算起；时间取结束的时候，刷新途中自动重新登录了也不会紧接着再刷一次。
func (y *Syncer) noteListings(accountID int64, ok, manual bool) {
	y.mu.Lock()
	defer y.mu.Unlock()
	s := y.listings[accountID]
	switch {
	case ok:
		s.failures = 0
	case manual:
		s.failures = 1
	default:
		s.failures++
	}
	s.at = y.Now()
	y.listings[accountID] = s
}

// refreshDueListings 刷新到了时候的账号的作品列表（见 listingsDue）。账号正有别的拉取在跑就跳过、不记，下一轮
// 再来：定时任务不能因为一个账号在跑一大批手动拉取就整个停在那里，别的账号到期的流水也跟着拉不了。
func (y *Syncer) refreshDueListings(ctx context.Context, settings Settings, now time.Time) {
	accounts, err := y.readyAccounts(ctx)
	if err != nil {
		if ctx.Err() == nil {
			y.Log.Error("读取账号列表出错", "error", err)
		}
		return
	}
	every := time.Duration(settings.ListingsRefreshMinutes) * time.Minute
	// 有结果要等的账号加快（见 listings_fast.go）；查不出来时照拉取计划的间隔，记一行。
	fast, err := y.Store.ListingsFastAt(ctx, now)
	if err != nil && ctx.Err() == nil {
		y.Log.Error("读取作品列表要不要加快刷新出错", "error", err)
	}
	for _, a := range accounts {
		if ctx.Err() != nil {
			return
		}
		_, a.fast = fast[a.id]
		if !y.listingsDue(a, now, every) {
			continue
		}
		g := y.gate(a.id)
		if !g.tryLock() {
			continue
		}
		var err error
		// 兜底：refreshLocked 自己接住读、镜像每个平台时的 panic；这里保证 panic 了账号锁也照样放开。
		y.guards.Run(y.Log, "刷新一个账号的作品列表", func() {
			defer g.unlock()
			_, err = y.refreshLocked(ctx, a.id, nil, false)
		})
		if err != nil && ctx.Err() == nil {
			y.Log.Warn("刷新作品列表失败", "account", a.id, "error", err)
		}
	}
}

// refreshDueFormConfigs 读到了时候的账号的作品表单配置（什么时候算到时候、失败怎么退避见 FormConfigs 的实现）。
// 只读启用中、会话正常的账号；账号正有别的拉取在跑就跳过，下一轮再来。和作品列表的刷新分开：不写拉取记录，失败不算
// 作品列表刷新失败，只记一行 WARN（退避由实现记在库里，连续失败时一天只试几次）。每个账号最多等 FormConfigTimeout
// （网易卡住时不拖着这一轮后面的流水拉取；超时按读失败记、照常退避）。超时从轮到这个网易账号起算，在账号管理器里排队的时间
// 不算（见 WithCallTimeout）；排队超过 DefaultQueueLimit 算账号正忙，不记失败、不退避，记一行 INFO，下一轮再来。
func (y *Syncer) refreshDueFormConfigs(ctx context.Context, now time.Time) {
	if y.FormConfigs == nil {
		return
	}
	y.refreshDueReads(ctx, now, backgroundRead{what: "表单配置", due: y.FormConfigs.FormConfigDue, refresh: y.FormConfigs.RefreshFormConfig,
		timeout: y.formConfigTimeout()})
}

// refreshDueStatements 读到了时候的账号的网易结算单（每个账号每 6 小时一次，失败退避；见 Statements 的实现）。做法同
// refreshDueFormConfigs：只读启用中、会话正常的账号，正忙就跳过，每个账号最多等 StatementsTimeout，失败只记一行 WARN。
func (y *Syncer) refreshDueStatements(ctx context.Context, now time.Time) {
	if y.Statements == nil {
		return
	}
	r := backgroundRead{what: "结算单", due: y.Statements.StatementsDue, refresh: y.Statements.RefreshStatements,
		timeout: y.statementsTimeout()}
	if q, ok := y.Statements.(statementsQueue); ok {
		r.queue = q.StatementsQueueLimit
	}
	y.refreshDueReads(ctx, now, r)
}

// statementsQueue（可选，Statements 的实现可以有）：这一轮读账号 accountID 的结算单时在账号管理器里最多排队多久；0 时
// DefaultQueueLimit。internal/statements 的实现在等上个月的结算单（每分钟读一次）时给得短：等不到就这一轮不读，不拖住这一轮
// 后面的拉取（r25 C3）。
type statementsQueue interface {
	StatementsQueueLimit(ctx context.Context, accountID int64, now time.Time) (time.Duration, error)
}

// backgroundRead 是定时任务顺带做的一种按账号的读取（表单配置、结算单）。
type backgroundRead struct {
	what    string
	due     func(ctx context.Context, accountID int64, now time.Time) (bool, error)
	refresh func(ctx context.Context, accountID int64) error
	timeout time.Duration
	// queue（可以为 nil）：这一轮读这个账号时排队最多等多久；nil、返回 0 时 DefaultQueueLimit。
	queue func(ctx context.Context, accountID int64, now time.Time) (time.Duration, error)
}

// busyLogEvery：同一个账号、同一种后台的读，碰上账号正忙时最多这么久记一行 INFO（r25 C3：每分钟读的那种，正忙期间不每分钟一条）。
const busyLogEvery = 30 * time.Minute

// noteBusy 记下这一次读的结果是不是"账号正忙"，返回要记的那一行（空 = 不记）：正忙时同一个账号、同一种读 busyLogEvery 之内只记
// 一次；记过正忙、这一次不忙了（读成了或别的失败）记一行恢复。
func (y *Syncer) noteBusy(what string, accountID int64, busy bool, now time.Time) string {
	key := what + "/" + strconv.FormatInt(accountID, 10)
	y.mu.Lock()
	defer y.mu.Unlock()
	last, logged := y.busyLog[key]
	switch {
	case busy && (!logged || now.Sub(last) >= busyLogEvery):
		if y.busyLog == nil {
			y.busyLog = map[string]time.Time{}
		}
		y.busyLog[key] = now
		return "网易账号正忙，这一轮不读" + what + "，下一轮再来（同一账号 30 分钟内只记一次）"
	case !busy && logged:
		delete(y.busyLog, key)
		return "网易账号不再正忙，" + what + "照常读"
	}
	return ""
}

// refreshDueReads 对每个启用中、会话正常、到了时候的账号做一次 r（账号正有别的拉取在跑就跳过，下一轮再来）。不写拉取记录，
// 失败只记一行 WARN（退避由实现记在库里）；每个账号最多等 r.timeout，从轮到这个网易账号起算（WithCallLimits），排队最多
// r.queue 给的（没有时 DefaultQueueLimit）。账号正忙（排队超过上限，ErrAccountBusy）不算失败，记一行 INFO：同一个账号、同一种读
// busyLogEvery 之内只记一次，不忙了记一行恢复（noteBusy）。
func (y *Syncer) refreshDueReads(ctx context.Context, now time.Time, r backgroundRead) {
	accounts, err := y.readyAccounts(ctx)
	if err != nil {
		if ctx.Err() == nil {
			y.Log.Error("读取账号列表出错", "error", err)
		}
		return
	}
	for _, a := range accounts {
		if ctx.Err() != nil {
			return
		}
		due, err := r.due(ctx, a.id, now)
		if err != nil {
			if ctx.Err() == nil {
				y.Log.Error("读取"+r.what+"的进度出错", "account", a.id, "error", err)
			}
			continue
		}
		if !due {
			continue
		}
		queue := DefaultQueueLimit
		if r.queue != nil {
			q, err := r.queue(ctx, a.id, now)
			if err != nil {
				if ctx.Err() == nil {
					y.Log.Error("读取"+r.what+"的进度出错", "account", a.id, "error", err)
				}
				continue
			}
			if q > 0 {
				queue = q
			}
		}
		g := y.gate(a.id)
		if !g.tryLock() {
			continue
		}
		var err2 error
		y.guards.Run(y.Log, "读取一个账号的"+r.what, func() {
			defer g.unlock()
			rctx, cancel := WithCallLimits(ctx, r.timeout, queue)
			defer cancel()
			err2 = r.refresh(rctx, a.id)
		})
		if ctx.Err() != nil {
			continue
		}
		busy := errors.Is(err2, ErrAccountBusy)
		if line := y.noteBusy(r.what, a.id, busy, y.Now()); line != "" {
			y.Log.Info(line, "account", a.id)
		}
		if err2 != nil && !busy {
			y.Log.Warn("读取"+r.what+"失败", "account", a.id, "error", err2)
		}
	}
}

// PlatformName 是平台给人看的名字（手机版、电脑版）；不认识的原样返回。拉取记录的出错说明、界面都用它。
func PlatformName(platform string) string {
	switch platform {
	case catalog.PlatformPE:
		return "手机版"
	case catalog.PlatformPC:
		return "电脑版"
	}
	return platform
}

// RefreshListings 重新读取某个账号在两个平台上的作品列表并镜像进库（人工的"刷新作品列表"）：新作品自动成为组件，
// 已有组件在哪个平台出现、消失都随之记下（见 catalog.MirrorListings）。不受定时刷新间隔的限制，做完以后（不论
// 成败）定时那一路从这时重新计时。账号正忙时排队等它；排队时被取消就不做，返回 ctx 的错误。
// 一个平台失败不影响另一个；返回的错误是第一个遇到的。中途被取消时，已经镜像了的平台算数，返回 ctx 的错误。
func (y *Syncer) RefreshListings(ctx context.Context, accountID int64, by *int64) (catalog.MirrorResult, error) {
	g, err := y.lockAccount(ctx, accountID)
	if err != nil {
		return catalog.MirrorResult{}, err
	}
	defer g.unlock()
	return y.refreshLocked(ctx, accountID, by, true)
}

// refreshLocked 刷新一个账号的作品列表，调用方已经占住了这个账号。manual：由人发起的。
// 被取消时同 runAccount：正在读的那个平台不算失败；列表已经在手上的照样整个镜像进库（一个事务）；
// 拉取记录以"已中止"收尾；不记刷新的进度（下一轮照常判断要不要刷新）。
//
// 拉取记录的口径同一批拉取（runAccount）：要读两个平台（total = 2）；账号不可用时剩下的平台算"没拉"（不算失败，
// 出错说明就是不可用的原因），不是"1 个平台失败"；别的失败的说明前面写上是哪个平台（"手机版：……"）。
// 读、镜像某个平台时 panic 了（兜底）按那个平台失败算。
func (y *Syncer) refreshLocked(ctx context.Context, accountID int64, by *int64, manual bool) (catalog.MirrorResult, error) {
	var total catalog.MirrorResult
	if err := ctx.Err(); err != nil {
		return total, err
	}
	runID, err := y.Store.startRun(ctx, "listings", accountID, by)
	if err != nil {
		return total, err
	}
	keep := context.WithoutCancel(ctx)
	platforms := []string{catalog.PlatformPE, catalog.PlatformPC}
	var firstErr error
	message := ""
	succeeded, failed, aborted := 0, 0, false
	finished := false
	defer func() { // 兜底：万一记账的部分 panic 了，拉取记录照常收尾，不停在"进行中"
		if finished {
			return
		}
		if r := recover(); r != nil {
			y.guards.Report(y.Log, "刷新一个账号的作品列表", r)
			if err := y.Store.finishRun(keep, runID, len(platforms), succeeded, len(platforms)-succeeded, errProgram.Error()); err != nil {
				y.Log.Error("记录拉取结果出错", "run", runID, "error", err)
			}
			y.noteListings(accountID, false, manual) // 按失败退避，不在下一轮马上再来
			panic(r)                                 // 调用方的兜底放开账号锁
		}
	}()
	for _, platform := range platforms {
		if ctx.Err() != nil {
			aborted = true
			break
		}
		var res catalog.MirrorResult
		listed := false
		if !y.guards.Run(y.Log, "刷新一个平台的作品列表", func() {
			var list ItemList
			// 开始取第一页的时刻：列表是在这之后生成的，"完整列表的时刻""确认没上架的那一天"按它（见 catalog.MirrorListingsAt）。
			started := y.Now().Unix()
			list, err = y.Source.ListItems(ctx, accountID, platform)
			if err != nil {
				return
			}
			listed = true
			if list.Complete {
				res, err = y.Catalog.MirrorListingsAt(keep, accountID, platform, list.Items, started)
			} else if res, err = y.Catalog.MirrorPartialAt(keep, accountID, platform, list.Items, started); err == nil {
				err = errListIncomplete(platform, list)
			}
		}) {
			res, err = catalog.MirrorResult{}, errProgram
		}
		if err != nil && !listed && ctx.Err() != nil {
			aborted = true
			break
		}
		addMirror(&total, res)
		if errors.Is(err, ErrAccountUnavailable) {
			// 同一批拉取：账号不可用，剩下的平台没拉，不算失败。
			if firstErr == nil {
				firstErr, message = err, err.Error()
			}
			break
		}
		if err != nil {
			failed++
			if firstErr == nil {
				firstErr = fmt.Errorf("%s：%w", PlatformName(platform), err)
				message = firstErr.Error()
			}
			continue
		}
		succeeded++
	}
	if aborted {
		message = abortedMessage
	}
	finished = true
	if err := y.Store.finishRun(keep, runID, len(platforms), succeeded, failed, message); err != nil {
		y.Log.Error("记录拉取结果出错", "run", runID, "error", err)
	}
	if aborted {
		return total, ctx.Err()
	}
	y.noteListings(accountID, firstErr == nil, manual)
	return total, firstErr
}

// addMirror 把一个平台的镜像结果加进合计。MirrorResult 的每一项都要加（有测试按字段逐个检查）。
func addMirror(total *catalog.MirrorResult, r catalog.MirrorResult) {
	total.NewComponents += r.NewComponents
	total.Added += r.Added
	total.Updated += r.Updated
	total.Renamed += r.Renamed
	total.Missing += r.Missing
	total.Unseen += r.Unseen
	total.Mismatched += r.Mismatched
}

// Loop 每隔 tick 跑一轮 RunDue，直到 ctx 结束。ctx 结束（服务退出）以后这一轮的出错都是取消带来的，不记日志。
// 兜底：这一轮 panic 了（每个账号、每个作品各自的兜底之外）就作罢，下一轮照常。
func (y *Syncer) Loop(ctx context.Context, tick time.Duration) {
	ticker := time.NewTicker(tick)
	defer ticker.Stop()
	for {
		var err error
		y.guards.Run(y.Log, "定时拉取", func() { _, err = y.RunDue(ctx) })
		if err != nil && ctx.Err() == nil && !errors.Is(err, sql.ErrConnDone) {
			y.Log.Error("定时拉取出错", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
