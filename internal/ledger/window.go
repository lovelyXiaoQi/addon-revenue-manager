package ledger

import (
	"context"
	"slices"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
)

// 这个文件是"一段日子里的流水"（Window）：给收益预估（本期到昨天）和网易结算单的对照（某个月对的那段日子）用。和结算期详情
// 同一套口径，只是不看到账、不看定格，任意一段日子都行：
//
//   - 钻石：每个"组件 × 平台"这段日子的流水（设了跳过拉取的、按从未上架处理的，库里已有的照算），按"账号 × 平台"合计；
//   - 齐不齐：同结算期的 Coverage（loadCovers、coverageByKey）——要拉流水的"组件 × 平台"在这段日子里已经过去的每一天都拉全了，
//     没有没裁决的流水争议、关联日；
//   - 交给 Distribute 的条目：同 calculate（itemsOf），比例取 sharesOn 那天生效的。

// Window 是一段日子 [From, To]（北京日期，含两端）里各"账号 × 平台"的流水。Today 是读的那一刻的今天。
type Window struct {
	From, To bjtime.Day
	Today    bjtime.Day
	// Accounts 是有"组件 × 平台"的每个"账号 × 平台"，按账号在平台里的顺序、手机版在前。
	Accounts []WindowAccount
}

// Ended 报告这段日子是不是已经过完（To 在今天之前）。
func (w *Window) Ended() bool { return w.To < w.Today }

// Account 是账号 accountID 在平台 platform 上的那一项；没有时为 nil。
func (w *Window) Account(accountID int64, platform string) *WindowAccount {
	for i := range w.Accounts {
		if w.Accounts[i].AccountID == accountID && w.Accounts[i].Platform == platform {
			return &w.Accounts[i]
		}
	}
	return nil
}

// WindowAccount 是一段日子里一个"账号 × 平台"的流水。
type WindowAccount struct {
	AccountID    int64
	AccountLabel string
	Platform     string
	Listings     []WindowListing // 这个"账号 × 平台"的全部"组件 × 平台"（含这段日子没有流水的），按组件
	Totals       flow.Totals
	Coverage     Coverage
	// BadDays 是这段日子里流水不齐的日子：有拦计算的缺口、没裁决的流水争议或关联日的（去重，从早到晚）。
	BadDays []bjtime.Day
	// GoodNet 是流水齐的那些日子（这段日子去掉 BadDays）里的净钻石合计：外推本期总流水时分子、分母用同一批日子。
	GoodNet int64
	// Items 是交给 Distribute 的条目（同正式结算，见 itemsOf）；Reader.Window 的 sharesOn 为空时为空。
	Items []Item
}

// Complete 报告这段日子的流水齐不齐：没有拦计算的缺口、没裁决的流水争议、关联日（只提醒的缺口——已经消失、没卖过的作品——不算）。
// 没过完的日子不算缺（见 Window.Ended）。
func (a *WindowAccount) Complete() bool { return !a.Coverage.Blocks() }

// WindowListing 是一段日子里一个"组件 × 平台"的流水。
type WindowListing struct {
	ListingID     int64
	ComponentID   int64
	ComponentName string // 网易侧的作品名，可能为空
	ItemID        string // 这个平台上的作品自己的 ID
	Totals        flow.Totals
}

// Window 读 [from, to] 这段日子各"账号 × 平台"的流水（见文件开头）。sharesOn 不为空时按那天生效的比例给出交给 Distribute 的条目。
// 合计越界时回答 422 amount_overflow。
func (r *Reader) Window(ctx context.Context, from, to, sharesOn bjtime.Day) (*Window, error) {
	return r.s.windowIn(ctx, r.q, from, to, sharesOn)
}

func (s *Service) windowIn(ctx context.Context, q db.Querier, from, to, sharesOn bjtime.Day) (*Window, error) {
	w := &Window{From: from, To: to, Today: bjtime.Of(s.Now())}
	listings, err := s.loadListings(ctx, q)
	if err != nil {
		return nil, err
	}
	live, err := s.Flow.SumByListing(ctx, q, from, to)
	if err != nil {
		return nil, err
	}
	var shares map[int64]*catalog.ShareSet
	if sharesOn != "" {
		if shares, err = s.Catalog.AllSharesOn(ctx, q, sharesOn); err != nil {
			return nil, err
		}
	}
	labels, order, err := s.accountLabels(ctx, q)
	if err != nil {
		return nil, err
	}
	open, err := loadOpenFacts(ctx, q, from, to)
	if err != nil {
		return nil, err
	}
	covers, err := loadCovers(ctx, q, checkedIDs(listings), from, to, w.Today, open.disputes)
	if err != nil {
		return nil, err
	}
	coverage := coverageByKey(listings, covers, open)

	byKey := make(map[accountPlatform][]listingInfo)
	var keys []accountPlatform
	for _, l := range listings { // 已按账号、平台（手机版在前）、组件排好
		key := accountPlatform{l.AccountID, l.Platform}
		if _, ok := byKey[key]; !ok {
			keys = append(keys, key)
		}
		byKey[key] = append(byKey[key], l)
	}
	pos := make(map[int64]int, len(order))
	for i, id := range order {
		pos[id] = i
	}
	slices.SortStableFunc(keys, func(a, b accountPlatform) int {
		if pa, pb := pos[a.AccountID], pos[b.AccountID]; pa != pb {
			return pa - pb
		}
		if a.Platform == b.Platform {
			return 0
		}
		if a.Platform > b.Platform { // 手机版（pe）在电脑版（pc）前面
			return -1
		}
		return 1
	})
	for _, key := range keys {
		a := WindowAccount{AccountID: key.AccountID, AccountLabel: labels[key.AccountID], Platform: key.Platform}
		var net, gross, refund, orders, refunds checkedSum
		for _, l := range byKey[key] {
			t := live[l.ID]
			a.Listings = append(a.Listings, WindowListing{ListingID: l.ID, ComponentID: l.ComponentID, ComponentName: l.ComponentName,
				ItemID: l.ListingItemID, Totals: t})
			net.add(t.NetDiamonds)
			gross.add(t.GrossDiamonds)
			refund.add(t.RefundDiamonds)
			orders.add(t.OrderCount)
			refunds.add(t.RefundCount)
		}
		if net.over || gross.over || refund.over || orders.over || refunds.over {
			return nil, errOverflow()
		}
		a.Totals = flow.Totals{OrderCount: orders.v, RefundCount: refunds.v, GrossDiamonds: gross.v, RefundDiamonds: refund.v, NetDiamonds: net.v}
		if c := coverage[key]; c != nil {
			a.Coverage = *c
		}
		a.BadDays = badDays(a.Coverage, from, to)
		a.GoodNet = a.Totals.NetDiamonds
		if len(a.BadDays) > 0 {
			bad, err := netOnDays(ctx, q, byKey[key], a.BadDays)
			if err != nil {
				return nil, err
			}
			a.GoodNet -= bad
		}
		if shares != nil {
			_, a.Items = itemsOf(byKey[key], live, shares)
		}
		w.Accounts = append(w.Accounts, a)
	}
	return w, nil
}

// badDays 是 c 里流水不齐的日子（拦计算的缺口、没裁决的争议、关联日），限在 [from, to] 里，去重、从早到晚。
func badDays(c Coverage, from, to bjtime.Day) []bjtime.Day {
	set := map[bjtime.Day]bool{}
	for _, g := range c.Gaps {
		if !g.Blocking {
			continue
		}
		for _, r := range g.Ranges {
			for _, d := range bjtime.Range(r.From, r.To) {
				set[d] = true
			}
		}
	}
	for _, d := range c.Disputes {
		set[d.Day] = true
	}
	for _, k := range c.Links {
		set[k.Day] = true
	}
	var out []bjtime.Day
	for d := range set {
		if from <= d && d <= to {
			out = append(out, d)
		}
	}
	slices.Sort(out)
	return out
}

// netOnDays 是 listings 在 days 这几天的净钻石合计（按主键 (listing_id, day) 取）。
func netOnDays(ctx context.Context, q db.Querier, listings []listingInfo, days []bjtime.Day) (int64, error) {
	var sum checkedSum
	const chunk = 400 // 一次 IN 里的 listing 个数（加上日子，不超过 SQLite 的参数上限）
	for begin := 0; begin < len(listings); begin += chunk {
		part := listings[begin:min(begin+chunk, len(listings))]
		args := make([]any, 0, len(part)+len(days))
		for _, l := range part {
			args = append(args, l.ID)
		}
		for _, d := range days {
			args = append(args, string(d))
		}
		var v int64
		if err := q.QueryRowContext(ctx, `SELECT COALESCE(SUM(net_diamonds), 0) FROM flow_daily
			WHERE listing_id IN (`+placeholders(len(part))+`) AND day IN (`+placeholders(len(days))+`)`, args...).Scan(&v); err != nil {
			return 0, err
		}
		sum.add(v)
	}
	if sum.over {
		return 0, errOverflow()
	}
	return sum.v, nil
}

// itemsOf 是一个"账号 × 平台"交给 Distribute 的条目和全部钻石（listings 是它的全部"组件 × 平台"，live 是各自的流水）：
// 组件在 shares 里有生效的比例的才是条目（两个平台共用这一套），没有的那部分留在公账；设了跳过拉取的也在（库里已有的流水照算）。
// 正式计算（calculate）和收益预估用的是同一个。
func itemsOf(listings []listingInfo, live map[int64]flow.Totals, shares map[int64]*catalog.ShareSet) (checkedSum, []Item) {
	var total checkedSum
	var items []Item
	for _, l := range listings {
		net := live[l.ID].NetDiamonds
		total.add(net)
		set := shares[l.ComponentID]
		if set == nil {
			continue
		}
		item := Item{ListingID: l.ID, Diamonds: net}
		for _, e := range set.Entries {
			item.Ratios = append(item.Ratios, Ratio{MemberID: e.MemberID, Bps: e.RatioBps})
		}
		items = append(items, item)
	}
	return total, items
}
