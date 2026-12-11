package ledger

import (
	"cmp"
	"context"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
)

// 这个文件是结算期的"流水齐不齐"：每个"账号 × 平台"里要拉流水的"组件 × 平台"有没有把结算期里已经过去的每一天
// 都拉全（Coverage），以及算过之后流水有没有变（Drift）。计算分成前据此把关（见 CalculateWith），详情里据此提示。
//
// 一天拉全了 = flow 存了这个"组件 × 平台"这一天的一行，并且是在这一天结束以后拉的（flow.CompleteDay）：拉过、确实
// 没有订单的日子 flow 也写全 0 的一行，所以"没有这一行"就是没拉过；当天拉的只是到那一刻为止的一部分。
//
// 从未上架的"组件 × 平台"不检查（不拉它的流水，它也没有销售）；结算期中途才上架的，上架下限之前的日子不算缺
// （flow.ListingStarts：下限是平台亲眼看见它从未上架变成上架时、最后一次确认它还没上架的那一天；没有下限的每天都算）。
// 设了跳过拉取的不查缺口，但库里已有的流水照常计入。已经从网易作品列表消失的：卖过的，消失那天及之前的缺口照样拦计算
// （消失那天它在列表里待过一段，那段时间可能有销售），别的只提醒。没裁决的流水争议（flow_disputes）不论哪个"组件 × 平台"
// 都拦计算；关联日（flow_dispute_links：同一个上架项在被争议的日子上一次核对无误之后订单变多过、照常写进了流水的日子，
// 所属那批争议还没裁决完）也拦——一笔订单从旧期最后一天挪到新期第一天时，两期在那批争议裁决之前都可能算一次。

// DayRange 是一段连续的北京日期（含两端）。
type DayRange struct{ From, To bjtime.Day }

// ListingGap 是一个"组件 × 平台"在结算期里已经过去、却没拉全的日子。已经消失又卖过的作品分成两段：消失那天及之前的
// （Blocking）和那天以后的（只提醒），各是一项。
type ListingGap struct {
	ListingID     int64
	ComponentID   int64
	ComponentName string // 网易侧的作品名，可能为空
	ItemID        string // 这个平台上的作品自己的 ID（电脑版的和手机版的不同）
	Vanished      bool   // 网易作品列表里已经看不到它
	// Blocking：拦计算。还在列表里的都拦；已经消失的，卖过的（库里有过它的订单）在消失那天及之前的拦，别的只提醒。
	Blocking    bool
	MissingDays int
	Ranges      []DayRange // 没拉全的日子，连续的合成一段，从早到晚
}

// DisputeGap 是一条没裁决的流水争议（flow_disputes）：这一天上游给的订单比库里少，库里的值保留、这一天算没拉全。
type DisputeGap struct {
	ID            int64
	ListingID     int64
	ComponentID   int64
	ComponentName string
	ItemID        string // 这个平台上的作品自己的 ID
	Day           bjtime.Day
	Kind          string // flow.DisputeLeadZero / DisputeEmpty / DisputeShrunk / DisputeUntrusted
	Batch         string // 属于哪一次拉取
	Version       int64  // 上游候选值的版本（每变一次加一；裁决、确认照算时核对）
	// StoredMissing：库里没有这一天（只有 DisputeUntrusted：相邻日的上游值被否过、这一天的上游值未采信），Stored 为零值。
	StoredMissing bool
	Stored        flow.Totals
	Upstream      flow.Totals
	UpstreamAt    int64 // 上游候选值那一次的取数开始时刻
	// LinkedDays 是这批争议的关联日（flow.DisputeLinksOf）：同一个上架项订单变多过的日子，可能在别的期。
	LinkedDays []MovedDay
}

// MovedDay 是一批争议的一个关联日：多出来的订单记在了哪个"组件 × 平台"的哪一天、那天在哪一期。
type MovedDay struct {
	Batch         string
	ListingID     int64
	ComponentID   int64
	ComponentName string
	ItemID        string // 这个平台上的作品自己的 ID
	Platform      string
	Day           bjtime.Day
	Period        string // 那天所在的结算期（"2026-12"）；不在任何结算期里为空
	// 变多之前（被争议的日子上一次核对无误之后第一次变多之前）和此刻的订单数与净钻石（flow.DisputeLink）。
	OldOrders, NewOrders int64
	OldNet, NewNet       int64
}

// DisputeDay 是关联日所属批次里一条还没裁决的争议：编号、版本、日子和它所在的结算期（"2026-11"；不在任何结算期里为空）。
type DisputeDay struct {
	ID      int64
	Version int64
	Day     bjtime.Day
	Period  string
}

// LinkGap 是这一期里的一个关联日（flow.OpenDisputeLinks）：同一个上架项在被争议的日子上一次核对无误之后，这一天订单变多过、
// 照常写进了流水，而那批争议（订单变少的日子，可能在别的期）还没裁决完。多出来的可能就是挪过来的那几单，裁决之前这一期也
// 可能多算，拦计算。
type LinkGap struct {
	MovedDay
	Disputes []DisputeDay // 那批争议里还没裁决的日子，从早到晚
}

// Coverage 是一个"账号 × 平台"在结算期里已经过去的日子拉全了没有（今天和以后的日子见 Detail.Unfinished），这一期
// 没裁决的流水争议，和这一期里的关联日。有没裁决的争议的日子只算在 Disputes 里，不算在 Incomplete、MissingDays、
// FirstMissing、Gaps 里（见 loadCovers）：同一天不会既是缺失又是争议。
type Coverage struct {
	Components          int        // 要拉流水的"组件 × 平台"：跳过拉取的、从未上架的、已经从网易作品列表消失的不算
	Incomplete          int        // 有拦计算的缺口的"组件 × 平台"（含已经消失、卖过、消失那天及之前没拉全的）
	MissingDays         int        // 拦计算的"组件 × 平台 × 天"
	FirstMissing        bjtime.Day // 最早一天拦计算的缺口；没有时为空
	Vanished            int        // 有只提醒的缺口的"组件 × 平台"（已经从网易作品列表消失的）
	VanishedMissingDays int
	Gaps                []ListingGap // 没拉全的"组件 × 平台"：拦计算的在前，各自按组件 id
	// Disputes 是这一期里没裁决的流水争议（不论设没设跳过拉取、消没消失），按组件、日子；有就拦计算。
	Disputes []DisputeGap
	// Links 是这一期里的关联日（所属那批争议还没裁决完），按组件、日子；有就拦计算。
	Links []LinkGap
}

// Complete 报告要拉流水的"组件 × 平台"是不是都拉全了（只提醒的缺口不算）。
func (c Coverage) Complete() bool { return c.Incomplete == 0 }

// Blocks 报告这个"账号 × 平台"要不要确认才能算：有拦计算的缺口、没裁决的流水争议，或者关联日。
func (c Coverage) Blocks() bool { return c.Incomplete > 0 || len(c.Disputes) > 0 || len(c.Links) > 0 }

// Drift 是已经计算的"账号 × 平台"现在的流水与计算时定格的数字的比较。
type Drift struct {
	LiveTotalDiamonds int64 // 按现在的流水，这个"账号 × 平台"全部"组件 × 平台"的净钻石（设了跳过拉取的照算）
	DiffDiamonds      int64 // LiveTotalDiamonds − 定格的净钻石（AccountRow.TotalDiamonds）
	Components        int   // 流水与定格时不一样的"组件 × 平台"个数（补上了缺口、晚到的退款、改了跳过拉取……）
}

// Changed 报告流水是不是变了：变了要由人决定要不要重新计算（不会自动重算）。
func (d Drift) Changed() bool { return d.Components > 0 }

// FlowCheck 是结算期里一个"账号 × 平台"的流水检查，与 Detail.Accounts 一一对应。
type FlowCheck struct {
	AccountID int64
	Platform  string
	Coverage  Coverage
	Drift     *Drift // 已经计算的才有
	// ItemListAt 是这个"账号 × 平台"最近一次拿到完整作品列表的时刻（0 = 没拿到过）；ItemListAfterEnd：它在这一期结束之后
	// （没有时计算要确认，见 CalculateWith）。
	ItemListAt       int64
	ItemListAfterEnd bool
	// SharesDrift：已经计算的行，定格时用的分成比例和现在按结算日生效的不一样（见 detail_extras.go）；没变、没算过时为 nil。
	SharesDrift *SharesDrift
}

// SharesDrift 是分成设置在计算之后变了的组件：当时没登记、现在登记了（比例往回填），当时登记的比例改了，或者当时登记、现在没了。
// 不会自动重算。
type SharesDrift struct {
	Components   int
	ComponentIDs []int64 // 按编号
}

// RowCoverage 是一个"账号 × 平台"的覆盖情况（计算结果里用）。
type RowCoverage struct {
	AccountID int64
	Platform  string
	Coverage
}

// listingCover 是一个"组件 × 平台"在结算期里拉全了没有。
type listingCover struct {
	missing []bjtime.Day // 已经过去的日子里没拉全的，从早到晚
	through bjtime.Day   // 从第一天起连续拉全到哪一天（今天有一行也算：今天还没过完）；第一天就没拉全时为空
}

// loadCovers 算出每个 listing 在 [start, end] 里拉全了没有；today 以后的日子不看，上架下限之前的日子不看
// （flow.ListingStarts，算作拉全了）。ids 只给要检查的（listingInfo.checked）。
//
// disputes 是这段日子里没裁决的流水争议（loadOpenDisputes）：有争议的那一天只算争议、不算缺失（不进 missing，through 跨过
// 它接着往后数）——它的取数时刻被清成了 0，按取数时刻判断会被当成没拉全，可它再拉一次上游还是给同一个值，只能裁决；拦不拦
// 计算由争议本身决定（Coverage.Disputes）。争议裁决或自动了结之后，那一天按它的取数时刻正常判断。
func loadCovers(ctx context.Context, q db.Querier, ids []int64, start, end, today bjtime.Day,
	disputes map[int64][]DisputeGap) (map[int64]listingCover, error) {
	out := make(map[int64]listingCover, len(ids))
	last := min(end, today)
	if start > last {
		return out, nil
	}
	starts, err := flow.ListingStarts(ctx, q, ids, start)
	if err != nil {
		return nil, err
	}
	// 按主键（listing_id, day）只读这些"组件 × 平台"这段日子的行：结算期列表只看少数几行（markUnverified）时不读别的作品。
	fetched := make(map[int64]map[bjtime.Day]int64)
	const chunk = 500 // 一次 IN 里的 listing 个数；SQLite 对参数个数有上限
	for begin := 0; begin < len(ids); begin += chunk {
		part := ids[begin:min(begin+chunk, len(ids))]
		args := make([]any, 0, len(part)+2)
		for _, id := range part {
			args = append(args, id)
		}
		args = append(args, string(start), string(last))
		rows, err := q.QueryContext(ctx, `SELECT listing_id, day, fetched_at FROM flow_daily
			WHERE listing_id IN (`+placeholders(len(part))+`) AND day >= ? AND day <= ?`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, at int64
			var day string
			if err := rows.Scan(&id, &day, &at); err != nil {
				rows.Close()
				return nil, err
			}
			if fetched[id] == nil {
				fetched[id] = make(map[bjtime.Day]int64)
			}
			fetched[id][bjtime.Day(day)] = at
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	days := bjtime.Range(start, last)
	for _, id := range ids {
		var c listingCover
		broken := false
		from := starts[id].From // 从未上架的不会在 ids 里
		disputed := make(map[bjtime.Day]bool, len(disputes[id]))
		for _, g := range disputes[id] {
			disputed[g.Day] = true
		}
		for _, d := range days {
			at, ok := fetched[id][d]
			// 今天的行拉过就算（今天还没过完）；有没裁决的争议的日子算争议、不算缺失（见函数说明）；别的取数时刻为 0 的
			// （取数时刻不明）哪天都不算，今天也一样。
			good := (ok && ((d == today && at != 0) || flow.CompleteDay(d, at))) || d < from || disputed[d]
			if !good && d < today {
				c.missing = append(c.missing, d)
			}
			if good && !broken {
				c.through = d
			} else {
				broken = true
			}
		}
		out[id] = c
	}
	return out, nil
}

// unfinishedDays 是结算期里今天和以后的天数：这些日子还没过完，流水不可能拉全。已经结束的结算期为 0。
func unfinishedDays(p Period, today bjtime.Day) int {
	if p.EndDay < today {
		return 0
	}
	return max(p.StartDay, today).DaysUntil(p.EndDay) + 1
}

// dayRanges 把从早到晚的日子合成连续的几段。
func placeholders(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func dayRanges(days []bjtime.Day) []DayRange {
	var out []DayRange
	for _, d := range days {
		if n := len(out); n > 0 && out[n-1].To.AddDays(1) == d {
			out[n-1].To = d
			continue
		}
		out = append(out, DayRange{From: d, To: d})
	}
	return out
}

// coverageByKey 按"账号 × 平台"汇总覆盖情况、没裁决的流水争议和关联日（open：loadOpenFacts 的结果）。缺口只看要检查的
// （跳过拉取的、从未上架的不看）；争议、关联日不论哪个"组件 × 平台"都算（它的流水照样计入）。listings 的顺序（账号、平台、
// 组件）就是明细的顺序。
//
// 已经从网易作品列表消失的：卖过的（库里有过它的订单），消失那天及之前没拉全的日子照样拦计算——那时它还在卖（消失那天
// 它在列表里待过一段），缺的日子里可能有钱；消失那天以后的、没卖过的，只提醒。
func coverageByKey(listings []listingInfo, covers map[int64]listingCover, open *openFacts) map[accountPlatform]*Coverage {
	disputes := open.disputes
	out := make(map[accountPlatform]*Coverage)
	of := func(key accountPlatform) *Coverage {
		c := out[key]
		if c == nil {
			c = &Coverage{}
			out[key] = c
		}
		return c
	}
	reminders := make(map[accountPlatform][]ListingGap)
	byID := make(map[int64]listingInfo, len(listings))
	for _, l := range listings {
		byID[l.ID] = l
	}
	moved := func(k flow.DisputeLink) MovedDay {
		l := byID[k.ListingID]
		return MovedDay{Batch: k.Batch, ListingID: k.ListingID, ComponentID: l.ComponentID, ComponentName: l.ComponentName,
			ItemID: l.ListingItemID, Platform: l.Platform, Day: k.Day, Period: open.periodOf(k.Day), OldOrders: k.OldOrderCount,
			NewOrders: k.NewOrderCount, OldNet: k.OldNetDiamonds, NewNet: k.NewNetDiamonds}
	}
	for _, l := range listings {
		key := accountPlatform{l.AccountID, l.Platform}
		for _, d := range disputes[l.ID] {
			d.ComponentID, d.ComponentName, d.ItemID = l.ComponentID, l.ComponentName, l.ListingItemID
			for _, k := range open.batchLinks[d.Batch] {
				d.LinkedDays = append(d.LinkedDays, moved(k))
			}
			c := of(key)
			c.Disputes = append(c.Disputes, d)
		}
		for _, k := range open.links[l.ID] {
			g := LinkGap{MovedDay: moved(k)}
			for _, d := range k.Open {
				g.Disputes = append(g.Disputes, DisputeDay{ID: d.ID, Version: d.Version, Day: d.Day, Period: open.periodOf(d.Day)})
			}
			c := of(key)
			c.Links = append(c.Links, g)
		}
		if !l.checked() {
			continue
		}
		c := of(key)
		if !l.Vanished {
			c.Components++
		}
		missing := covers[l.ID].missing
		if len(missing) == 0 {
			continue
		}
		var blocking, remind []bjtime.Day
		switch {
		case !l.Vanished:
			blocking = missing
		case l.Sold:
			for _, d := range missing {
				if d <= l.VanishedDay {
					blocking = append(blocking, d)
				} else {
					remind = append(remind, d)
				}
			}
		default:
			remind = missing
		}
		gap := func(days []bjtime.Day, blocks bool) ListingGap {
			return ListingGap{ListingID: l.ID, ComponentID: l.ComponentID, ComponentName: l.ComponentName, ItemID: l.ListingItemID,
				Vanished: l.Vanished, Blocking: blocks, MissingDays: len(days), Ranges: dayRanges(days)}
		}
		if len(blocking) > 0 {
			c.Incomplete++
			c.MissingDays += len(blocking)
			if c.FirstMissing == "" || blocking[0] < c.FirstMissing {
				c.FirstMissing = blocking[0]
			}
			c.Gaps = append(c.Gaps, gap(blocking, true))
		}
		if len(remind) > 0 {
			c.Vanished++
			c.VanishedMissingDays += len(remind)
			reminders[key] = append(reminders[key], gap(remind, false))
		}
	}
	for key, gaps := range reminders {
		out[key].Gaps = append(out[key].Gaps, gaps...)
	}
	return out
}

// openFacts 是结算期 [from, to] 里还没了结的事：没裁决的流水争议、这一期里的关联日、这些争议所属批次的关联日，以及
// 判断日子在哪一期用的全部结算期。
type openFacts struct {
	disputes   map[int64][]DisputeGap        // 按 listing
	links      map[int64][]flow.DisputeLink  // 关联日在这一期里的，按 listing
	batchLinks map[string][]flow.DisputeLink // 这一期的争议所属批次的关联日（可能在别的期），按批次
	periods    []Period
}

// periodOf 是 day 所在的结算期（"2026-11"）；不在任何结算期里为空。
func (o *openFacts) periodOf(day bjtime.Day) string {
	for _, p := range o.periods {
		if p.StartDay <= day && day <= p.EndDay {
			return p.Label()
		}
	}
	return ""
}

// loadOpenFacts 读 [from, to] 的 openFacts。组件名、作品 ID 由 coverageByKey 补。
func loadOpenFacts(ctx context.Context, q db.Querier, from, to bjtime.Day) (*openFacts, error) {
	disputes, err := loadOpenDisputes(ctx, q, from, to)
	if err != nil {
		return nil, err
	}
	links, err := flow.OpenDisputeLinks(ctx, q, from, to)
	if err != nil {
		return nil, err
	}
	periods, err := listPeriodsIn(ctx, q)
	if err != nil {
		return nil, err
	}
	o := &openFacts{disputes: disputes, links: map[int64][]flow.DisputeLink{}, batchLinks: map[string][]flow.DisputeLink{},
		periods: periods}
	for _, k := range links {
		o.links[k.ListingID] = append(o.links[k.ListingID], k)
	}
	for _, list := range disputes {
		for _, d := range list {
			if _, ok := o.batchLinks[d.Batch]; ok {
				continue
			}
			if o.batchLinks[d.Batch], err = flow.DisputeLinksOf(ctx, q, d.Batch); err != nil {
				return nil, err
			}
		}
	}
	return o, nil
}

// loadOpenDisputes 读 [from, to] 里没裁决的流水争议，按 listing 分开、各自按日子排。组件名和作品 ID 由 coverageByKey 补。
func loadOpenDisputes(ctx context.Context, q db.Querier, from, to bjtime.Day) (map[int64][]DisputeGap, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT id, listing_id, day, kind, batch, version, stored = 0,
		        old_order_count, old_refund_count, old_gross_diamonds, old_refund_diamonds, old_net_diamonds,
		        new_order_count, new_refund_count, new_gross_diamonds, new_refund_diamonds, new_net_diamonds, new_fetched_at
		 FROM flow_disputes WHERE resolution IS NULL AND day >= ? AND day <= ? ORDER BY listing_id, day, id`, string(from), string(to))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64][]DisputeGap)
	for rows.Next() {
		var d DisputeGap
		var day string
		if err := rows.Scan(&d.ID, &d.ListingID, &day, &d.Kind, &d.Batch, &d.Version, &d.StoredMissing,
			&d.Stored.OrderCount, &d.Stored.RefundCount, &d.Stored.GrossDiamonds, &d.Stored.RefundDiamonds, &d.Stored.NetDiamonds,
			&d.Upstream.OrderCount, &d.Upstream.RefundCount, &d.Upstream.GrossDiamonds, &d.Upstream.RefundDiamonds,
			&d.Upstream.NetDiamonds, &d.UpstreamAt); err != nil {
			return nil, err
		}
		d.Day = bjtime.Day(day)
		out[d.ListingID] = append(out[d.ListingID], d)
	}
	return out, rows.Err()
}

// driftOf 比较已经计算的"账号 × 平台"现在的流水和定格的数字。合计越界时回答 errOverflow。
func driftOf(row AccountRow, listings []listingInfo, live map[int64]flow.Totals, frozen map[int64]frozenRecord) (*Drift, error) {
	d := &Drift{}
	var total checkedSum
	for _, l := range listings {
		if l.AccountID != row.AccountID || l.Platform != row.Platform {
			continue
		}
		now := live[l.ID] // 设了跳过拉取的，库里的流水照算
		total.add(now.NetDiamonds)
		if now != frozen[l.ID].Totals {
			d.Components++
		}
	}
	diff, ok := subInt64(total.v, row.TotalDiamonds)
	if total.over || !ok {
		return nil, errOverflow()
	}
	d.LiveTotalDiamonds, d.DiffDiamonds = total.v, diff
	return d, nil
}

// ───────────────────────── 计算前的把关 ─────────────────────────

// CalcOptions 是计算分成的选项。
type CalcOptions struct {
	By *int64 // 操作人（审计里的 calculated_by）
	// AcceptIncomplete：流水没拉全、有没裁决的流水争议或关联日、结算期结束之后没拿到过完整的作品列表、这一期还没结束，也照算。
	// 要由有 income.manage 的人明确确认（网易那边确实取不回来的情况总会有）；缺了什么写进 income.calculated 的审计详情
	// （incomplete、item_list_unverified、unfinished_days），明细完整、不截断。
	AcceptIncomplete bool
	// Confirmed 是确认的人看到的待确认内容（Detail.Confirm 原样带回）。AcceptIncomplete 时，计算的事务里按此刻的库重算一份
	// 比较：此刻有要确认的、又和它对不上时不算，回答 409 confirm_stale（*ConfirmStaleError，带此刻的）——不能让一次确认
	// 盖过确认之后才出现的缺口、争议或候选值。为 nil 时不比较（只给本包的测试和内部调用用；HTTP 层一律带上）。
	Confirmed *Confirmation
}

// Confirmation 是确认照算要确认的内容（"待确认内容"），只含要算的"账号 × 平台"（录了到账的）。各项按固定
// 顺序排（Normalize），可以直接比较（Equal）。
type Confirmation struct {
	Gaps       []ConfirmGap      // 拦计算的缺口：哪个"组件 × 平台"、哪几段日子
	Disputes   []ConfirmDispute  // 没裁决的流水争议：编号和版本（上游候选值变了，版本就变）
	Links      []ConfirmLink     // 关联日：批次、"组件 × 平台"、日子、变多之前和此刻的量、那批没裁决的争议的版本
	Unfinished int               // 这一期还没到的天数（这一期还没结束时）
	ItemLists  []ConfirmItemList // 这一期结束之后没拿到过完整作品列表的"账号 × 平台"
}

// ConfirmGap 是一个"组件 × 平台"拦计算的缺口。
type ConfirmGap struct {
	ListingID int64
	Ranges    []DayRange
}

// ConfirmDispute 是一条没裁决的流水争议和它的版本。
type ConfirmDispute struct{ ID, Version int64 }

// ConfirmLink 是一个关联日：批次、"组件 × 平台"、日子，变多之前和此刻的订单数与净钻石（多出来的量变了就对不上），
// 和那批争议里还没裁决的（编号、版本；候选值变了、裁决了一部分就对不上）。
type ConfirmLink struct {
	Batch                string
	ListingID            int64
	Day                  bjtime.Day
	OldOrders, NewOrders int64
	OldNet, NewNet       int64
	Disputes             []ConfirmDispute
}

func compareDispute(a, b ConfirmDispute) int {
	return cmp.Or(cmp.Compare(a.ID, b.ID), cmp.Compare(a.Version, b.Version))
}

func equalLink(a, b ConfirmLink) bool {
	return a.Batch == b.Batch && a.ListingID == b.ListingID && a.Day == b.Day && a.OldOrders == b.OldOrders &&
		a.NewOrders == b.NewOrders && a.OldNet == b.OldNet && a.NewNet == b.NewNet && slices.Equal(a.Disputes, b.Disputes)
}

// ConfirmItemList 是一个这一期结束之后没拿到过完整作品列表的"账号 × 平台"。
type ConfirmItemList struct {
	AccountID int64
	Platform  string
}

// Empty 报告有没有要确认的。
func (c Confirmation) Empty() bool {
	return len(c.Gaps) == 0 && len(c.Disputes) == 0 && len(c.Links) == 0 && c.Unfinished == 0 && len(c.ItemLists) == 0
}

// Normalize 返回按固定顺序排好的一份（不改 c）：缺口按"组件 × 平台"、日子段按日子，争议按编号，关联日按批次、
// "组件 × 平台"、日子（各自的争议按编号），作品列表按账号、平台。
func (c Confirmation) Normalize() Confirmation {
	out := Confirmation{Unfinished: c.Unfinished}
	for _, g := range c.Gaps {
		ranges := slices.Clone(g.Ranges)
		slices.SortFunc(ranges, func(a, b DayRange) int { return cmp.Or(cmp.Compare(a.From, b.From), cmp.Compare(a.To, b.To)) })
		out.Gaps = append(out.Gaps, ConfirmGap{ListingID: g.ListingID, Ranges: ranges})
	}
	slices.SortStableFunc(out.Gaps, func(a, b ConfirmGap) int { return cmp.Compare(a.ListingID, b.ListingID) })
	out.Disputes = slices.Clone(c.Disputes)
	slices.SortFunc(out.Disputes, compareDispute)
	for _, k := range c.Links {
		k.Disputes = slices.Clone(k.Disputes)
		slices.SortFunc(k.Disputes, compareDispute)
		out.Links = append(out.Links, k)
	}
	slices.SortStableFunc(out.Links, func(a, b ConfirmLink) int {
		return cmp.Or(cmp.Compare(a.Batch, b.Batch), cmp.Compare(a.ListingID, b.ListingID), cmp.Compare(a.Day, b.Day))
	})
	out.ItemLists = slices.Clone(c.ItemLists)
	slices.SortFunc(out.ItemLists, func(a, b ConfirmItemList) int {
		return cmp.Or(cmp.Compare(a.AccountID, b.AccountID), cmp.Compare(a.Platform, b.Platform))
	})
	return out
}

// Equal 报告两份待确认内容是不是一样（与顺序无关）。
func (c Confirmation) Equal(o Confirmation) bool {
	a, b := c.Normalize(), o.Normalize()
	return a.Unfinished == b.Unfinished &&
		slices.EqualFunc(a.Gaps, b.Gaps, func(x, y ConfirmGap) bool { return x.ListingID == y.ListingID && slices.Equal(x.Ranges, y.Ranges) }) &&
		slices.Equal(a.Disputes, b.Disputes) && slices.EqualFunc(a.Links, b.Links, equalLink) && slices.Equal(a.ItemLists, b.ItemLists)
}

// ConfirmStaleError：确认照算带来的待确认内容和此刻的对不上（确认之后又多了缺口、争议、关联日，候选值变了，或者别的
// 变化），没有计算。Current 是此刻的待确认内容。错误链里有 409 confirm_stale。
type ConfirmStaleError struct {
	Current Confirmation
	app     *apperr.Error
}

func (e *ConfirmStaleError) Error() string { return e.app.Message }
func (e *ConfirmStaleError) Unwrap() error { return e.app }

func errConfirmStale(current Confirmation) error {
	return &ConfirmStaleError{Current: current.Normalize(),
		app: apperr.New(http.StatusConflict, "confirm_stale", "待确认的内容已有变化，没有计算")}
}

// gate 是计算前对要算的"账号 × 平台"的把关结果（见 CalculateWith）。
type gate struct {
	incomplete []RowCoverage   // 要确认的：有拦计算的缺口、没裁决的流水争议或关联日
	vanished   []RowCoverage   // 有只提醒的缺口的
	itemLists  []ItemListCheck // 这一期已经结束、结束之后没拿到过完整作品列表的
	unfinished int             // 这一期还没到的天数
}

// gateOf 对 keys 这几个"账号 × 平台"把关。作品列表只对已经结束的期查（没结束的不可能有结束之后的列表，由
// period_not_ended 管）；这一期结没结束是单独的事实，要算的行下面有没有在拉的作品都一样。
func gateOf(p Period, keys []accountPlatform, coverage map[accountPlatform]*Coverage, listTimes map[catalog.AccountPlatform]int64,
	today bjtime.Day) gate {
	g := gate{unfinished: unfinishedDays(p, today)}
	for _, key := range keys {
		if at := listTimes[catalog.AccountPlatform{AccountID: key.AccountID, Platform: key.Platform}]; g.unfinished == 0 && !itemListAfterEnd(p, at) {
			g.itemLists = append(g.itemLists, ItemListCheck{AccountID: key.AccountID, Platform: key.Platform, CompleteAt: at})
		}
		c, ok := coverage[key]
		if !ok {
			continue
		}
		row := RowCoverage{AccountID: key.AccountID, Platform: key.Platform, Coverage: *c}
		if c.Blocks() {
			g.incomplete = append(g.incomplete, row)
		}
		if c.Vanished > 0 {
			g.vanished = append(g.vanished, row)
		}
	}
	return g
}

// confirmation 是这次把关要确认的内容。
func (g gate) confirmation() Confirmation {
	c := Confirmation{Unfinished: g.unfinished}
	for _, r := range g.incomplete {
		for _, gap := range r.Gaps {
			if gap.Blocking {
				c.Gaps = append(c.Gaps, ConfirmGap{ListingID: gap.ListingID, Ranges: gap.Ranges})
			}
		}
		for _, d := range r.Disputes {
			c.Disputes = append(c.Disputes, ConfirmDispute{ID: d.ID, Version: d.Version})
		}
		for _, k := range r.Links {
			link := ConfirmLink{Batch: k.Batch, ListingID: k.ListingID, Day: k.Day, OldOrders: k.OldOrders, NewOrders: k.NewOrders,
				OldNet: k.OldNet, NewNet: k.NewNet}
			for _, d := range k.Disputes {
				link.Disputes = append(link.Disputes, ConfirmDispute{ID: d.ID, Version: d.Version})
			}
			c.Links = append(c.Links, link)
		}
	}
	for _, l := range g.itemLists {
		c.ItemLists = append(c.ItemLists, ConfirmItemList{AccountID: l.AccountID, Platform: l.Platform})
	}
	return c.Normalize()
}

func platformName(p string) string {
	if p == "pc" {
		return "电脑版"
	}
	return "手机版"
}

func rangeText(r DayRange) string {
	if r.From == r.To {
		return string(r.From)
	}
	return string(r.From) + " 至 " + string(r.To)
}

// gapText 是一个"组件 × 平台"缺的日子的说法，例如"齿轮工坊 2026-11-10 至 2026-11-21"；段太多时只列前两段。
func gapText(g ListingGap) string {
	name := g.ComponentName
	if name == "" {
		name = g.ItemID
	}
	var parts []string
	for i, r := range g.Ranges {
		if i == 2 {
			parts = append(parts, fmt.Sprintf("等 %d 段", len(g.Ranges)))
			break
		}
		parts = append(parts, rangeText(r))
	}
	return name + " " + strings.Join(parts, "、")
}

// disputeText 是一条争议的说法，例如"齿轮工坊 2026-11-01 库里 10 单、上游 1 单"；相邻日不可信的写"齿轮工坊 2026-10-31
// 库里没有、上游 0 单（相邻日的上游值被否过，未采信）"。
func disputeText(d DisputeGap) string {
	name := d.ComponentName
	if name == "" {
		name = d.ItemID
	}
	if d.Kind != flow.DisputeUntrusted {
		return fmt.Sprintf("%s %s 库里 %d 单、上游 %d 单", name, d.Day, d.Stored.OrderCount, d.Upstream.OrderCount)
	}
	stored := "没拉全"
	if d.StoredMissing {
		stored = "没有"
	}
	return fmt.Sprintf("%s %s 库里%s、上游 %d 单（相邻日的上游值被否过，未采信）", name, d.Day, stored, d.Upstream.OrderCount)
}

// disputeDayText 是一个争议日的说法：在某一期里的写"2026-11 期 2026-11-30"，不在任何一期里的只写日子。
func disputeDayText(d DisputeDay) string {
	if d.Period == "" {
		return string(d.Day)
	}
	return d.Period + " 期 " + string(d.Day)
}

// linkText 是一个关联日的说法，例如"齿轮工坊 2026-12-01 多 1 单，对应的争议在 2026-11 期 2026-11-30"。
func linkText(k LinkGap) string {
	name := k.ComponentName
	if name == "" {
		name = k.ItemID
	}
	var days []string
	for _, d := range k.Disputes {
		days = append(days, disputeDayText(d))
	}
	return fmt.Sprintf("%s %s 多 %d 单，对应的争议在 %s", name, k.Day, k.NewOrders-k.OldOrders, strings.Join(days, "、"))
}

// errFlowIncomplete 是要算的"账号 × 平台"有拦计算的缺口、没裁决的流水争议或关联日时拒绝计算的回答（409 flow_incomplete）。
// 开头照实际有的写：流水没拉全（有缺失的日子）、有没裁决的流水争议、有没裁决的流水争议的关联日，几样都有时都写。后面列出
// 是哪些组件、哪个平台、哪些天，争议是哪天、库里和上游各几单，关联日是哪天、对应的争议在哪一期哪天；多了只列前几个，完整
// 的在结算期详情里（accounts[].coverage）。itemLists 是结算期结束之后没拿到过完整作品列表的"账号 × 平台"个数，unfinished
// 是还没到的天数，不为 0 时一并写上（确认照算时它们也一并照算）。
func errFlowIncomplete(rows []RowCoverage, labels map[int64]string, itemLists, unfinished int) *apperr.Error {
	const maxRows, maxItems = 3, 3
	var missing, disputed, linked bool
	for _, r := range rows {
		missing = missing || r.Incomplete > 0
		disputed = disputed || len(r.Disputes) > 0
		linked = linked || len(r.Links) > 0
	}
	var heads []string
	if missing {
		heads = append(heads, "流水没拉全")
	}
	if disputed {
		heads = append(heads, "有没裁决的流水争议")
	}
	if linked {
		heads = append(heads, "有没裁决的流水争议的关联日")
	}
	var parts []string
	for i, r := range rows {
		if i == maxRows {
			parts = append(parts, fmt.Sprintf("另有 %d 个「账号 × 平台」", len(rows)-maxRows))
			break
		}
		var facts []string
		if r.Incomplete > 0 {
			var items []string
			for _, g := range r.Gaps {
				if !g.Blocking {
					break // 只提醒的排在后面
				}
				if len(items) == maxItems {
					items = append(items, fmt.Sprintf("共 %d 个", r.Incomplete))
					break
				}
				items = append(items, gapText(g))
			}
			facts = append(facts, fmt.Sprintf("%d 个组件缺 %d 天（%s）", r.Incomplete, r.MissingDays, strings.Join(items, "；")))
		}
		if len(r.Disputes) > 0 {
			var items []string
			for j, d := range r.Disputes {
				if j == maxItems {
					items = append(items, fmt.Sprintf("共 %d 天", len(r.Disputes)))
					break
				}
				items = append(items, disputeText(d))
			}
			facts = append(facts, fmt.Sprintf("%d 天流水有争议（%s）", len(r.Disputes), strings.Join(items, "；")))
		}
		if len(r.Links) > 0 {
			var items []string
			for j, k := range r.Links {
				if j == maxItems {
					items = append(items, fmt.Sprintf("共 %d 天", len(r.Links)))
					break
				}
				items = append(items, linkText(k))
			}
			facts = append(facts, fmt.Sprintf("%d 天是没裁决的流水争议的关联日（%s）", len(r.Links), strings.Join(items, "；")))
		}
		parts = append(parts, fmt.Sprintf("%s %s：%s", labels[r.AccountID], platformName(r.Platform), strings.Join(facts, "，")))
	}
	msg := strings.Join(heads, "，") + "：" + strings.Join(parts, "；") + "。"
	if itemLists > 0 {
		msg += fmt.Sprintf("另有 %d 个「账号 × 平台」在这一期结束之后没有拿到过完整的作品列表。", itemLists)
	}
	if unfinished > 0 {
		msg += fmt.Sprintf("这一期还有 %d 天没到。", unfinished)
	}
	return apperr.New(http.StatusConflict, "flow_incomplete", msg)
}

// errItemListUnverified 是要算的"账号 × 平台"在结算期结束之后一次完整的作品列表都没拿到过时拒绝计算的回答
// （409 item_list_unverified）：可能有没发现的作品，它们的流水不在分母里。
func errItemListUnverified(checks []ItemListCheck, labels map[int64]string) *apperr.Error {
	var names []string
	for _, c := range checks {
		names = append(names, labels[c.AccountID]+" "+platformName(c.Platform))
	}
	return apperr.New(http.StatusConflict, "item_list_unverified",
		"这一期结束之后没有拿到过完整的作品列表："+strings.Join(names, "、")+"。")
}

// errPeriodNotEnded 是结算期还没结束时拒绝计算的回答（409 period_not_ended）：最后几天的流水还没有。
func errPeriodNotEnded(p Period, unfinished int) *apperr.Error {
	return apperr.New(http.StatusConflict, "period_not_ended",
		fmt.Sprintf("这一期到 %s 结束，还有 %d 天没到。", p.EndDay, unfinished))
}

// coverageDetail 是写进审计详情的覆盖情况：每个"账号 × 平台"一项，带缺的"组件 × 平台"和每一段日子，全部列出、不截断
// （确认照算的审计要能单凭它还原确认了什么）。vanished 为真时只写只提醒的缺口，否则写拦计算的缺口（已经消失又卖过的带
// "vanished": true）、没裁决的流水争议（每条带编号、版本、日子、库里和上游的订单数与净钻石、上游那次的取数时刻，库里没有
// 这一天的带 "stored_missing": true）和关联日（批次、日子、变多之前和此刻的订单数与净钻石、对应的争议日和它们的编号、版本）。
func coverageDetail(rows []RowCoverage, vanished bool) []map[string]any {
	out := make([]map[string]any, 0, len(rows))
	for _, r := range rows {
		count, days := r.Incomplete, r.MissingDays
		if vanished {
			count, days = r.Vanished, r.VanishedMissingDays
		}
		items := []map[string]any{}
		for _, g := range r.Gaps {
			if g.Blocking == vanished {
				continue
			}
			ranges := make([]string, 0, len(g.Ranges))
			for _, rg := range g.Ranges {
				ranges = append(ranges, string(rg.From)+"~"+string(rg.To))
			}
			item := map[string]any{"component_id": g.ComponentID, "item_id": g.ItemID, "missing_days": g.MissingDays, "ranges": ranges}
			if g.Vanished && !vanished {
				item["vanished"] = true
			}
			items = append(items, item)
		}
		row := map[string]any{"account_id": r.AccountID, "platform": r.Platform, "components": count, "missing_days": days, "items": items}
		if !vanished {
			row["first_missing"] = string(r.FirstMissing)
			if len(r.Disputes) > 0 {
				disputes := make([]map[string]any, 0, len(r.Disputes))
				for _, d := range r.Disputes {
					item := map[string]any{"dispute_id": d.ID, "version": d.Version, "component_id": d.ComponentID,
						"item_id": d.ItemID, "day": string(d.Day), "kind": d.Kind, "batch": d.Batch,
						"stored_orders": d.Stored.OrderCount, "upstream_orders": d.Upstream.OrderCount,
						"stored_net_diamonds": d.Stored.NetDiamonds, "upstream_net_diamonds": d.Upstream.NetDiamonds,
						"upstream_fetched_at": d.UpstreamAt}
					if d.StoredMissing {
						item["stored_missing"] = true
					}
					disputes = append(disputes, item)
				}
				row["disputed_days"] = len(r.Disputes)
				row["disputes"] = disputes
			}
			if len(r.Links) > 0 {
				links := make([]map[string]any, 0, len(r.Links))
				for _, k := range r.Links {
					days := make([]string, 0, len(k.Disputes))
					open := make([]map[string]any, 0, len(k.Disputes))
					for _, d := range k.Disputes {
						days = append(days, string(d.Day))
						open = append(open, map[string]any{"dispute_id": d.ID, "version": d.Version})
					}
					links = append(links, map[string]any{"batch": k.Batch, "component_id": k.ComponentID, "item_id": k.ItemID,
						"day": string(k.Day), "old_orders": k.OldOrders, "new_orders": k.NewOrders, "old_net_diamonds": k.OldNet,
						"new_net_diamonds": k.NewNet, "dispute_days": days, "disputes": open})
				}
				row["linked_days"] = len(r.Links)
				row["links"] = links
			}
		}
		out = append(out, row)
	}
	return out
}
