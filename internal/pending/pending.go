// Package pending 判断"待处理事项"：要有人去处理的事。总览的待处理面板（internal/api 的 GET /api/overview/todos）
// 和通知（internal/notify）用的是同一套判断，只写在这里：
//
//   - KindAccountExpired、KindAccountError：启用中的网易账号登录已失效、最近一次检查出错（状态和原因来自账号管理器）。
//     定时拉取只拉会话正常的账号，这两类不处理，它下面的组件就一直拉不到流水。停用的账号是有意停的，不催；没有凭据
//     （none）的是还没登录过，在账号页一眼就能看到，也不催；
//   - KindBankMissing：已经结束（结算日早于今天）的结算期里，有流水却还没录入到账的"账号 × 平台"（ledger 的
//     AccountRow.MissingBank，与结算期的进度、状态同一口径）。到账会按网易结算单
//     自动填：读成功过结算单、网易还没出这个月的不催（在等网易），出了却没填上（同月多张、状态或金额用不了）的才催，从没读成功
//     过结算单的照旧催（ledger.BankMissingRows）；
//   - KindPeriodUncalculated、KindBankMismatch、KindDeductionsChanged、KindSharesChanged：到账已填还没算分成的期（结束了的）、
//     到账和网易结算单不一致的、扣除项在计算之后改过的、分成设置在计算之后变了的（ledger.PeriodNotes；只给总览用，不发通知）；
//   - KindSyncFailed：还在定时拉取的"组件 × 平台"连续失败了 SyncFailuresToReport 次以上（从未上架的不拉，不算）；
//   - KindPayoutDue：到了打款周期（ledger.Balances 的 OverdueSoon）的成员：在职的，以及结余不为 0、或还在某个组件
//     今天生效的比例里的已停用成员（同成员结余的列表，停用了不等于不用给他打款）；
//   - KindSharesMissing：有过流水（各平台净钻石合计大于 0；设了跳过拉取的平台，库里已有的流水照算——结算也照算）、
//     今天却没有生效的分成比例的组件——它们的流水对应的到账会留在公账。只看流水：从未上架的、各平台都免费的没有流水，
//     不提；有流水的照提，哪怕标着免费、状态说没上过架（钱是真的）。
//   - KindSubmissionsPending：待审批的提交有几份（合成一件，给能审批的人）；
//   - KindSubmissionsReturned：某个人建的提交被退回了几份（合成一件，给提交人自己）。这两种通知不按它们对照（上传审批的通知
//     是提交单在改状态时记下的，见 internal/notify 的 SubmissionEvent），只给总览用；
//   - 发往网易、作品操作里停下来等人的几类（sends.go 的 Stops：结果不明、失败、等确认、排队、账号名下未了结的新建、作品操作结果
//     不明 / 排队、副包缺失、传到网易还没提审、审核通过还没上架）。其中结果不明、失败、传完超过 1 小时没确认、未了结的新建、作品操作
//     结果不明另发通知（internal/notify 按同一份判断对照）；
//   - 推广位里停下来等人的几类（promotions.go：等待二次确认、二次确认已过期、结果不明、可重试的未提交、网易待更正；判断在
//     internal/promotions，和推广位页面同一套）。只给总览和侧栏「推广位」角标用，不发通知。
//
// 前端设想过的"登录快过期"没有做：网易不告诉会话什么时候过期，推算不出来。
//
// 这里只给事实（编号、名字、状态、日期），不给金额；谁能看到哪一类、怎么说给人听，由调用方决定。
package pending

import (
	"context"
	"math/big"
	"strings"

	"arris/internal/accounts"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
	"arris/internal/ledger"
	"arris/internal/submissions"
)

// 待处理事项的种类。取值就是总览接口里的 kind，不能改。
const (
	KindAccountExpired = "account_expired"
	KindAccountError   = "account_error"
	KindBankMissing    = "bank_missing"

	KindPeriodUncalculated = "period_uncalculated"
	KindBankMismatch       = "bank_mismatch"
	KindDeductionsChanged  = "deductions_changed"
	KindSharesChanged      = "shares_changed"
	KindSyncFailed         = "sync_failed"
	KindPayoutDue          = "payout_due"
	KindSharesMissing      = "shares_missing"

	KindSubmissionsPending  = "submissions_pending"
	KindSubmissionsReturned = "submissions_returned"
)

// SubmissionsPending 是待审批的提交有几份。
func SubmissionsPending(ctx context.Context, q db.Querier) (int, error) {
	return submissions.CountPending(ctx, q)
}

// SubmissionsReturned 是账号 userID 建的、被退回的提交有几份。
func SubmissionsReturned(ctx context.Context, q db.Querier, userID int64) (int, error) {
	return submissions.CountReturned(ctx, q, userID)
}

// SyncFailuresToReport：连续失败这么多次才算"拉取失败"。偶尔一次超时会按退避时间自动重试，不打扰人。
const SyncFailuresToReport = 2

// FirstFlowDay 是看"有没有过流水"时往前看到的最早一天；网易的流水不会早于它。
const FirstFlowDay bjtime.Day = "2000-01-01"

// AccountLister 是网易账号管理器（*accounts.Manager）的 List：按排序号、id 返回全部账号（含停用的）的安全视图。
type AccountLister interface {
	List(ctx context.Context) ([]accounts.Account, error)
}

// Finder 从各业务服务读出待处理事项。字段都必须有。
type Finder struct {
	Netease AccountLister
	Catalog *catalog.Store
	Flow    *flow.Store
	Ledger  *ledger.Service
}

// Account 是一个要处理的网易账号：Kind 是 KindAccountExpired 或 KindAccountError，Account 是账号的安全视图
// （没有密码和 Cookie，邮箱是脱敏的）。
type Account struct {
	Kind string
	accounts.Account
}

// Accounts 返回启用中、登录已失效或最近一次检查出错的网易账号，按平台里的顺序。
func (f *Finder) Accounts(ctx context.Context) ([]Account, error) {
	list, err := f.Netease.List(ctx)
	if err != nil {
		return nil, err
	}
	return AccountsIn(list), nil
}

// AccountsIn 是 Accounts 的判断：list 是账号管理器 List 的结果。
func AccountsIn(list []accounts.Account) []Account {
	var out []Account
	for _, a := range list {
		var kind string
		switch {
		case !a.IsActive:
			continue
		case a.SessionState == accounts.StateExpired:
			kind = KindAccountExpired
		case a.SessionState == accounts.StateError:
			kind = KindAccountError
		default:
			continue
		}
		out = append(out, Account{Kind: kind, Account: a})
	}
	return out
}

// Inactive 返回 list 里停用了的账号：它们不再定时拉取，下面的拉取状态不再变化。
func Inactive(list []accounts.Account) map[int64]bool {
	out := map[int64]bool{}
	for _, a := range list {
		if !a.IsActive {
			out[a.ID] = true
		}
	}
	return out
}

// AccountPlatform 是结算期里的一个"账号 × 平台"。
type AccountPlatform struct {
	AccountID    int64
	AccountLabel string
	Platform     string
}

// BankMissing 是一个已经结束、还有"账号 × 平台"有流水却没录入到账的结算期。
type BankMissing struct {
	Period ledger.Period
	// Accounts 是还没录入到账的"账号 × 平台"，按平台里账号的顺序、手机版在前。
	Accounts []AccountPlatform
	// Labels 是它们给人看的名字：账号在这一期有两个平台时带上 PE / PC（如"账号 1 PC"），只有一个平台时只写账号名。
	Labels []string
}

// BankMissing 返回已经结束（结算日早于 today）、还有"账号 × 平台"有流水却没录入到账的结算期，早的在前。
func (f *Finder) BankMissing(ctx context.Context, today bjtime.Day) ([]BankMissing, error) {
	sums, err := f.Ledger.Summaries(ctx)
	if err != nil {
		return nil, err
	}
	checks, err := f.Ledger.StatementChecks(ctx)
	if err != nil {
		return nil, err
	}
	var out []BankMissing
	for i := len(sums) - 1; i >= 0; i-- { // Summaries 是新的在前
		sum := sums[i]
		if sum.Period.EndDay >= today {
			continue // 还没到结算日的不催
		}
		platformsOf := map[int64]int{}
		for _, r := range sum.Accounts {
			platformsOf[r.AccountID]++
		}
		b := BankMissing{Period: sum.Period}
		// 与结算期的进度同一口径：在等网易出结算单的不催。
		for _, r := range ledger.BankMissingRows(sum, checks) {
			label := r.AccountLabel
			if platformsOf[r.AccountID] > 1 {
				label += " " + strings.ToUpper(r.Platform)
			}
			b.Labels = append(b.Labels, label)
			b.Accounts = append(b.Accounts, AccountPlatform{AccountID: r.AccountID, AccountLabel: r.AccountLabel, Platform: r.Platform})
		}
		if len(b.Labels) > 0 {
			out = append(out, b)
		}
	}
	return out, nil
}

// PulledListing 是一个还在定时拉取的"组件 × 平台"。
type PulledListing struct {
	Component *catalog.Component
	Platform  string
}

// Pulled 返回还在定时拉取的"组件 × 平台"（键是内部的 listing ID）：没设成跳过拉取、网易的作品列表里还在、上过架
// （catalog.Listing.NeverListed）、所属网易账号没停用。看上去从未上架、库里却有过订单的也在拉（flow.NeverListedUnsoldSQL），
// 这里不知道哪些卖过，要准的用 PulledSold。其余的拉取状态不再变化，不该拿来催人或者算进度。返回值里的 Component 指向
// components 里的元素。
func Pulled(components []catalog.Component, inactive map[int64]bool) map[int64]PulledListing {
	return PulledSold(components, inactive, nil)
}

// PulledSold 与 Pulled 相同，只是 sold（Finder.SoldNeverListed）里的"组件 × 平台"虽然看上去从未上架也算在拉——
// 与 flow 的调度器挑拉取对象的条件完全相同。
func PulledSold(components []catalog.Component, inactive map[int64]bool, sold map[int64]bool) map[int64]PulledListing {
	out := map[int64]PulledListing{}
	for i := range components {
		c := &components[i]
		if inactive[c.AccountID] {
			continue
		}
		for _, l := range c.Platforms {
			if !l.SkipSync && l.MissingSince == nil && (!l.NeverListed() || sold[l.ID]) {
				out[l.ID] = PulledListing{Component: c, Platform: l.Platform}
			}
		}
	}
	return out
}

// SoldNeverListed 返回 components 里看上去从未上架、库里却有过订单的"组件 × 平台"（键是 listing ID）：它们照常拉取
// （见 flow.NeverListedUnsoldSQL）。只读这几个的流水。
func (f *Finder) SoldNeverListed(ctx context.Context, components []catalog.Component) (map[int64]bool, error) {
	return f.SoldNeverListedIn(ctx, f.Flow.DB, components)
}

// SoldNeverListedIn 同 SoldNeverListed，在 q（例如调用方的只读事务）里查。
func (f *Finder) SoldNeverListedIn(ctx context.Context, q db.Querier, components []catalog.Component) (map[int64]bool, error) {
	var ids []int64
	for _, c := range components {
		for _, l := range c.Platforms {
			if l.NeverListed() {
				ids = append(ids, l.ID)
			}
		}
	}
	if len(ids) == 0 {
		return map[int64]bool{}, nil
	}
	return flow.SoldListingsIn(ctx, q, ids)
}

// SyncFailure 是一个还在定时拉取、连续失败够次数的"组件 × 平台"。
type SyncFailure struct {
	ComponentID   int64
	ComponentName string
	AccountID     int64
	ListingID     int64
	ItemID        string // 这个平台上的作品自己的 ID（电脑版的和手机版的不同）
	Platform      string
	Failures      int
	LastError     string
	LastAttemptAt int64
}

// SyncFailures 返回还在定时拉取、连续失败了 SyncFailuresToReport 次以上的"组件 × 平台"，按组件、手机版在前。
// components 是全部组件（catalog.ListComponents）。
func (f *Finder) SyncFailures(ctx context.Context, components []catalog.Component) ([]SyncFailure, error) {
	list, err := f.Netease.List(ctx)
	if err != nil {
		return nil, err
	}
	states, err := f.Flow.States(ctx)
	if err != nil {
		return nil, err
	}
	sold, err := f.SoldNeverListed(ctx, components)
	if err != nil {
		return nil, err
	}
	return SyncFailuresSold(components, Inactive(list), states, sold), nil
}

// SyncFailuresIn 是 SyncFailures 的判断：inactive 是停用的网易账号，states 是 flow.Store.States 的结果。看上去从未上架、
// 库里却有过订单的不在内，要准的用 SyncFailuresSold。
func SyncFailuresIn(components []catalog.Component, inactive map[int64]bool, states map[int64]flow.State) []SyncFailure {
	return SyncFailuresSold(components, inactive, states, nil)
}

// SyncFailuresSold 与 SyncFailuresIn 相同，只是按 PulledSold 挑还在拉的（sold 是 Finder.SoldNeverListed 的结果）。
func SyncFailuresSold(components []catalog.Component, inactive map[int64]bool, states map[int64]flow.State, sold map[int64]bool) []SyncFailure {
	pulled := PulledSold(components, inactive, sold)
	var out []SyncFailure
	for _, c := range components {
		for _, l := range c.Platforms {
			st := states[l.ID]
			if _, ok := pulled[l.ID]; !ok || st.Failures < SyncFailuresToReport {
				continue
			}
			out = append(out, SyncFailure{ComponentID: c.ID, ComponentName: c.Name, AccountID: c.AccountID, ListingID: l.ID,
				ItemID: l.ItemID, Platform: l.Platform, Failures: st.Failures, LastError: st.LastError, LastAttemptAt: st.LastAttemptAt})
		}
	}
	return out
}

// PayoutDue 是一个到了打款周期的成员。没有金额：提醒打款只说是谁、截止到哪天。
type PayoutDue struct {
	MemberID        int64
	MemberName      string
	IsActive        bool
	PayoutCycleDays int64      // 打款周期（天）
	LastPaymentDate bjtime.Day // 上次打款日；从未打款时为空
	NextDeadline    bjtime.Day // 上次打款日 + 周期；从未打款时为空
	DaysLeft        int        // 离截止还有几天，已经超过时为负；从未打款时为 0
}

// PayoutsDue 返回到了打款周期的成员，按成员 id；成员的范围同 ledger.Balances(ctx, 0)（含还欠着钱、还在分成里的
// 已停用成员）。DaysLeft 按 today 算。
func (f *Finder) PayoutsDue(ctx context.Context, today bjtime.Day) ([]PayoutDue, error) {
	balances, err := f.Ledger.Balances(ctx, 0)
	if err != nil {
		return nil, err
	}
	var out []PayoutDue
	for _, b := range balances {
		if !b.OverdueSoon {
			continue
		}
		p := PayoutDue{MemberID: b.MemberID, MemberName: b.Name, IsActive: b.IsActive, LastPaymentDate: b.LastPaymentDate,
			NextDeadline: b.NextDeadline}
		if b.PayoutCycleDays != nil {
			p.PayoutCycleDays = *b.PayoutCycleDays
		}
		if b.NextDeadline != "" {
			p.DaysLeft = today.DaysUntil(b.NextDeadline)
		}
		out = append(out, p)
	}
	return out, nil
}

// SharesMissing 返回今天（today）没有生效的分成比例、却有过流水的组件的 ID，按组件 id。components 是全部组件。
// 只按流水判断（见包说明）：免费的、从未上架的不用另外排除，它们没有流水；有流水的不能因为标着免费就不提。设了跳过拉取的
// 平台库里已有的流水照算（结算里照常计入分母和分配）。各平台相加用大整数，不会回绕（两个平台各 2^62 钻也照提）。
// 组件列表的 needs_shares 也按它。
func (f *Finder) SharesMissing(ctx context.Context, components []catalog.Component, today bjtime.Day) ([]int64, error) {
	shares, err := f.Catalog.AllSharesOn(ctx, f.Catalog.DB, today)
	if err != nil {
		return nil, err
	}
	var listingIDs []int64
	for _, c := range components {
		if shares[c.ID] != nil {
			continue
		}
		for _, l := range c.Platforms {
			listingIDs = append(listingIDs, l.ID)
		}
	}
	if len(listingIDs) == 0 {
		return nil, nil
	}
	sums, err := f.Flow.SumListings(ctx, listingIDs, FirstFlowDay, today)
	if err != nil {
		if ledger.IsSQLOverflow(err) {
			return nil, ledger.ErrOverflow()
		}
		return nil, err
	}
	var ids []int64
	for _, c := range components {
		if shares[c.ID] != nil {
			continue
		}
		net := new(big.Int)
		for _, l := range c.Platforms {
			net.Add(net, big.NewInt(sums[l.ID].NetDiamonds))
		}
		if net.Sign() > 0 {
			ids = append(ids, c.ID)
		}
	}
	return ids, nil
}

// PeriodNotes 是结算期要提醒的几件事（见 ledger.PeriodNotes）：到账已填还没算的、和结算单不一致的、扣除项或分成设置在计算之后
// 改过的，早的在前。
func (f *Finder) PeriodNotes(ctx context.Context, today bjtime.Day) ([]ledger.PeriodNote, error) {
	return f.Ledger.PeriodNotes(ctx, today)
}

// RefLabels 是一组"账号 × 平台"给人看的名字：同一个账号在里面有两个平台时带上 PE / PC，只有一个平台时只写账号名（同 BankMissing）。
func RefLabels(refs []ledger.RowRef) []string {
	platformsOf := map[int64]int{}
	for _, r := range refs {
		platformsOf[r.AccountID]++
	}
	out := make([]string, 0, len(refs))
	for _, r := range refs {
		label := r.AccountLabel
		if platformsOf[r.AccountID] > 1 {
			label += " " + strings.ToUpper(r.Platform)
		}
		out = append(out, label)
	}
	return out
}
