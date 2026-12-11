package netease

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/bjtime"
)

// 本文件是 Cookie 模式探测里“核实上游事实”的几项（Client.Diagnose 调用）。平台最近的几处保护是按“不信上游”的保守
// 假设做的：只对亲眼看见上架的作品免拉上架之前的日子；订单按订单号去重、核对总数，对不上就当这次没拿全；作品列表按
// 不重复的 item_id 数判完整；同一个本地账号换了网易身份就拒绝。这几项拿真实数据核对这些假设：
//
//   - 作品的上架时间（online_time）会不会变：逐个作品列出几个时间各是哪天，再挑几个作品查“上架时间”之前的订单反证；
//   - 订单回复靠不靠得住：订单号、总数、发货时间和所查时段的关系，按平台拉流水的核对规则看每次回复会不会被判没拿全；
//     再把有订单的一天拆成两半各查一次、整天查一次，看两半加起来是不是整天；
//   - 作品列表的总数：count、条数、不重复的 item_id 数是不是一回事（数字记在 ListCheck 里）；
//   - 账号的身份标识：users/me 的 user_id 是什么样、前后两次是否相同。
//
// 只读，只用账号信息、作品列表、订单这三个接口；新增的请求最多 diagMaxListingProbes + 3 个。报告里不写作品名、作品 ID
// （逐个列出的作品用“手机版作品#n”指代，请求明细里也是）、订单号、user_id 的值、具体时刻；日期只到日。

const (
	diagMaxListingProbes  = 8   // 拿订单反证上架时间：最多查这么多个作品（每个一次请求）
	diagMaxFallbackProbes = 4   // 没有符合条件的作品时，改挑上架时间最近的这么多个
	diagProbeRecentDays   = 120 // 符合条件：上架时间在最近这么多天内……
	diagProbeMinGapDays   = 60  // ……而创建时间比它早这么多天以上
	diagProbeWindowDays   = 30  // 查上架那天之前这么多天的订单（到前一天为止）
)

// UpstreamFacts 是“核实上游事实”的结论。作品总数的数字在 CookieDiagnosis.PE / PC 里，订单回复的统计在各个
// OrderCheck.Reply 里，这里放其余的。
type UpstreamFacts struct {
	Listing  ListingFacts
	Split    SplitCheck
	Identity IdentityCheck
}

// ───────────────────────── 一、作品的上架时间 ─────────────────────────

// ListingFacts 是“作品的上架时间会不会变”的检查。
type ListingFacts struct {
	Platforms []ListingPlatform // 手机版、电脑版（作品列表没拿到的平台没有）
	Rule      string            // 这次挑反证作品用的规则
	Probes    []ListingProbe
	Note      string // 没查反证时的说明
}

// ListingPlatform 是一个平台的作品逐个列出的时间，和汇总。
type ListingPlatform struct {
	Platform string // pe / pc
	Rows     []ListingRow
	// online_time 和 repeat_apply_review_time 都认得出的作品里，online_time 早于、等于、晚于后者的个数（按认出的时刻比）。
	BeforeRepeat, SameAsRepeat, AfterRepeat int

	NotOnlineWithTime    int          // status 不是 online、online_time 却有值的（含写成 0 的）
	NotOnlineWithoutTime int          // status 不是 online、online_time 为空的
	ZeroOnline           int          // online_time 写成 0（或全是 0）的
	OnlineShapes         []ValueCount // online_time 的原始写法（数字换成 #）
}

// ListingRow 是一个作品。作品名、ID 都不写：N 是它在这个平台的作品列表里排第几（去重后，按列表的顺序）。
type ListingRow struct {
	N          int
	Status     string // status 的取值（带引号）
	RealStatus string // item_real_status 的取值；没有这个字段时是“（缺失）”

	Online, Create, ApplyReview, RepeatReview, AppointOnline ItemDay

	OnlineMinusCreate    int // online_time 那天减 create_time 那天，天数
	HasOnlineMinusCreate bool
	OnlineMinusRepeat    int // online_time 那天减 repeat_apply_review_time 那天（可正可负）
	HasOnlineMinusRepeat bool
}

// ItemDay 是作品列表里一个时间字段落在哪个北京日。Day、Empty、Zero、BadLen 只有一个成立。
type ItemDay struct {
	Day    string // YYYY-MM-DD
	Empty  bool   // 没有值：没有这个字段、null、空串（去掉空白后）
	Zero   bool   // 写成 0（数字或文字里的数字全是 0，如 "0000-00-00 00:00:00"）
	BadLen int    // 认不出时原文有几个字
}

// ListingProbe 是拿订单反证一个作品的上架时间：查 online_time 那天之前 30 天（到前一天的 23:59:59.999）的订单。
// 那段时间里有订单，就说明作品那时已经在卖，online_time 不是首次上架的时间。
type ListingProbe struct {
	Item    string // 如“手机版作品#3”（和逐个列出的那几行对得上）
	Segment string
	DaysAgo int // online_time 是几天前（按北京日期）
	Gap     int // online_time 那天减 create_time 那天；HasGap 为假时没有
	HasGap  bool
	CallResult
	Count    int64
	HasCount bool
	Returned int
	Window   ShipWindow // 返回的订单的发货时间和所查时段的比较；Inside 才是“上架之前的订单”
}

// listingItem 是挑反证作品用的（含作品 ID、具体时刻，只在包内用）。
type listingItem struct {
	platform           Platform
	alias, id          string
	online, create     time.Time
	onlineOK, createOK bool
}

// checkListingTimes 逐个列出两个平台作品的几个时间（不发请求），再挑几个作品查上架之前的订单。
func (r *cookieRun) checkListingTimes(pe, pc *itemList) {
	lf := &r.cd.Facts.Listing
	today := bjtime.Of(r.c.now())
	var all []listingItem
	for _, l := range []*itemList{pe, pc} {
		if l == nil {
			continue
		}
		lp := ListingPlatform{Platform: string(l.platform)}
		var shapes counter
		for i, it := range l.items {
			o := it.obj
			row := ListingRow{N: i + 1}
			row.Status = r.allowed(enumValue(presentRaw(o, "status")))
			row.RealStatus = r.allowed(enumValue(presentRaw(o, "item_real_status")))
			raw, has := presentRaw(o, "online_time")
			shapes.add(timeShape(raw, has))
			var online, create, repeat time.Time
			var onlineOK, createOK, repeatOK bool
			row.Online, online, onlineOK = r.itemDay(o, "online_time")
			row.Create, create, createOK = r.itemDay(o, "create_time")
			row.ApplyReview, _, _ = r.itemDay(o, "apply_review_time")
			row.RepeatReview, repeat, repeatOK = r.itemDay(o, "repeat_apply_review_time")
			row.AppointOnline, _, _ = r.itemDay(o, "appoint_online_time")
			if onlineOK && createOK {
				row.OnlineMinusCreate, row.HasOnlineMinusCreate = bjtime.Of(create).DaysUntil(bjtime.Of(online)), true
			}
			if onlineOK && repeatOK {
				row.OnlineMinusRepeat, row.HasOnlineMinusRepeat = bjtime.Of(repeat).DaysUntil(bjtime.Of(online)), true
				switch {
				case online.Before(repeat):
					lp.BeforeRepeat++
				case online.Equal(repeat):
					lp.SameAsRepeat++
				default:
					lp.AfterRepeat++
				}
			}
			if row.Online.Zero {
				lp.ZeroOnline++
			}
			if it.status != ItemStatusOnline {
				if row.Online.Empty {
					lp.NotOnlineWithoutTime++
				} else {
					lp.NotOnlineWithTime++
				}
			}
			lp.Rows = append(lp.Rows, row)
			all = append(all, listingItem{
				platform: l.platform, alias: fmt.Sprintf("%s作品#%d", platformName(string(l.platform)), i+1), id: it.id,
				online: online, create: create, onlineOK: onlineOK, createOK: createOK,
			})
		}
		lp.OnlineShapes = r.enums(&shapes)
		lf.Platforms = append(lf.Platforms, lp)
	}
	if len(lf.Platforms) == 0 {
		lf.Note = "两个平台的作品列表都没拿到，这一项做不了"
		return
	}
	picked, rule := pickListingProbes(all, today)
	lf.Rule = rule
	if len(picked) == 0 {
		lf.Note = "没有认得出 online_time、而且上架时间不晚于今天的作品，没查订单"
		return
	}
	for _, it := range picked {
		lf.Probes = append(lf.Probes, r.probeBeforeListing(it, today))
	}
}

// itemDay 读作品条目里的一个时间字段：返回报告里的样子，和认出来的时刻（只在包内用）。
func (d *diagnosis) itemDay(o map[string]json.RawMessage, key string) (ItemDay, time.Time, bool) {
	raw := o[key]
	f := flexOf(raw)
	switch f.kind {
	case flexMissing, flexNull:
		return ItemDay{Empty: true}, time.Time{}, false
	case flexString, flexNumber:
	default:
		return ItemDay{BadLen: utf8.RuneCount(bytes.TrimSpace(raw))}, time.Time{}, false
	}
	text := strings.TrimSpace(f.text)
	switch {
	case text == "":
		return ItemDay{Empty: true}, time.Time{}, false
	case strings.Trim(text, "0-:./ T") == "":
		return ItemDay{Zero: true}, time.Time{}, false
	}
	t, ok := parseItemTime(text)
	if !ok {
		return ItemDay{BadLen: utf8.RuneCountInString(text)}, time.Time{}, false
	}
	day := string(bjtime.Of(t))
	d.allowed(day)
	return ItemDay{Day: day}, t, true
}

// parseItemTime 认作品列表里的时间：10 位数字是 Unix 秒、13 位是毫秒（数字或写成文字的数字），其余按 parseShipTime
// 认的写法（不带时区的按北京时间）——和平台 catalog.OnlineDay 认的写法大体一致。2000 年以前、2100 年以后的不认。
func parseItemTime(text string) (time.Time, bool) {
	var t time.Time
	switch {
	case isDigits(text) && (len(text) == 10 || len(text) == 13):
		n, err := strconv.ParseInt(text, 10, 64)
		if err != nil {
			return time.Time{}, false
		}
		t = time.Unix(n, 0)
		if len(text) == 13 {
			t = time.UnixMilli(n)
		}
	case isDigits(text):
		return time.Time{}, false
	default:
		var ok bool
		if t, ok = parseShipTime(text); !ok {
			return time.Time{}, false
		}
	}
	if y := t.In(bjtime.Zone).Year(); y < 2000 || y >= 2100 {
		return time.Time{}, false
	}
	return t, true
}

// pickListingProbes 挑要查上架之前订单的作品：上架时间在最近 120 天内、而创建时间比它早 60 天以上的，按两者相隔从长到短，
// 最多 8 个；一个都没有时，改挑上架时间最近的最多 4 个。同一个 item_id 只查一次（手机版在前）。
func pickListingProbes(all []listingItem, today bjtime.Day) ([]listingItem, string) {
	var strict, fallback []listingItem
	seen := map[string]bool{}
	for _, it := range all {
		if seen[it.id] || !validItemID(it.id) || !it.onlineOK {
			continue
		}
		ago := bjtime.Of(it.online).DaysUntil(today)
		if ago < 0 {
			continue // 上架时间在将来（定时上架之类）：之前当然没有订单，查了也说明不了什么
		}
		seen[it.id] = true
		fallback = append(fallback, it)
		if ago <= diagProbeRecentDays && it.createOK && gapDays(it) >= diagProbeMinGapDays {
			strict = append(strict, it)
		}
	}
	if len(strict) > 0 {
		slices.SortStableFunc(strict, func(a, b listingItem) int {
			return cmp.Or(cmp.Compare(gapDays(b), gapDays(a)), b.online.Compare(a.online))
		})
		return strict[:min(len(strict), diagMaxListingProbes)],
			fmt.Sprintf("online_time 在最近 %d 天内、create_time 比它早 %d 天以上的作品，按两者相隔从长到短，最多 %d 个",
				diagProbeRecentDays, diagProbeMinGapDays, diagMaxListingProbes)
	}
	slices.SortStableFunc(fallback, func(a, b listingItem) int { return b.online.Compare(a.online) })
	return fallback[:min(len(fallback), diagMaxFallbackProbes)],
		fmt.Sprintf("没有 online_time 在最近 %d 天内、create_time 比它早 %d 天以上的作品，改挑 online_time 最近的，最多 %d 个",
			diagProbeRecentDays, diagProbeMinGapDays, diagMaxFallbackProbes)
}

func gapDays(it listingItem) int {
	return bjtime.Of(it.create).DaysUntil(bjtime.Of(it.online))
}

// probeBeforeListing 查一个作品上架那天之前 30 天（到前一天为止）的订单。请求明细里用代号，不用作品 ID。
func (r *cookieRun) probeBeforeListing(it listingItem, today bjtime.Day) ListingProbe {
	seg, _ := it.platform.segment()
	day := bjtime.Of(it.online)
	p := ListingProbe{Item: it.alias, Segment: seg, DaysAgo: day.DaysUntil(today)}
	if it.createOK {
		p.Gap, p.HasGap = gapDays(it), true
	}
	r.secrets.add(it.id)
	if r.stopped(&p.CallResult) {
		return p
	}
	from, to := day.AddDays(-diagProbeWindowDays).Start(), day.AddDays(-1).End()
	var data json.RawMessage
	exs, err := r.call(fmt.Sprintf("上架之前 %d 天", diagProbeWindowDays), func(ctx context.Context) error {
		var err error
		data, err = r.c.apiGet(withProbeAlias(ctx, it.alias), r.s, "items/categories/"+seg+"/"+it.id+"/incomes/",
			"begin_time="+apiTime(from)+"&end_time="+apiTime(to))
		return err
	})
	p.CallResult = r.result(err, lastOf(exs))
	r.noteHalt(err, true)
	if err != nil {
		return p
	}
	d, ok := objectOf(data)
	if !ok {
		p.OK, p.Problem = false, "网易返回的订单列表格式不对"
		return p
	}
	p.Count, p.HasCount = countOf(d)
	objs, _, _ := objectsIn(d["orders"])
	p.Returned = len(objs)
	for _, o := range objs {
		r.orderSecrets(o)
	}
	p.Window = shipWindow(objs, from, to)
	return p
}

// ───────────────────────── 二、订单回复 ─────────────────────────

// OrderReplyStats 是一次订单回复按平台拉流水的核对规则（accounts 包的 orderFetch）看的统计。订单号、具体时间、
// 每一笔的钻石数都不报。
type OrderReplyStats struct {
	Count    int64
	HasCount bool // 给了不小于 0 的整数（平台要的“总数明确”）
	Returned int
	Distinct int // 不重复的订单号（app_orderid，去掉空白后不为空的）
	// Keys 是不重复的（订单号，付费类型）：平台认的一行订单的身份（一笔订单用几种钻石付时，网易按付费类型各给一行），
	// 平台按它去重；和总数比的是条数（Returned），网易的 count 按行算。
	Keys     int
	IDKinds  []ValueCount // app_orderid 的类型
	EmptyIDs int          // 没有订单号的：缺失、null、空串，或者是真假值、对象
	DupIDs   int          // 出现不止一次的订单号个数
	DupRows  int          // 因此多出来的条数
	MixedIDs int          // 其中同一个订单号有几种付费类型的（一笔订单用几种钻石付）
	// KeyConflicts 是同一（订单号，付费类型）出现不止一次、内容又不一样的个数（北京日期、钻石数、退不退款）；
	// PartConflicts 是同一订单号的不同付费类型之间北京日期或退不退款不一致的订单号个数。平台遇到都整次作废。
	// FoldedRows 是同一（订单号，付费类型）内容相同、多出来的行数：平台会并成一条、只算一次。
	KeyConflicts  int
	PartConflicts int
	FoldedRows    int

	Window  ShipWindow // 发货时间和所查时段（两端都含）的比较
	HeadGap int64      // 秒：所查时段的起点到最早的发货时间（负数表示早于起点）
	TailGap int64      // 秒：最晚的发货时间到所查时段的终点（负数表示晚于终点）
	HasGaps bool       // 有认得出的发货时间

	ShipShapes     []ValueCount
	RefundStatuses []ValueCount
	PointTypes     []ValueCount
	PointMin       int64 // 认得出的 point（整数）里最小的
	PointMax       int64
	HasPoint       bool
	PointNotInt    int // point 没有或不是整数的条数
	PaidUndated    int // 付费订单里发货时间认不出的
	PaidBadPoint   int // 付费订单里 point 不是整数、是负数或超过 MaxOrderPoint 的

	Past bool // 所查时段整个在过去（结束时刻早于发请求的时刻）：平台这时不许给的条数比总数多
	// Rejects 是平台拉流水时这次回复会被判“没拿全”（整次作废）的原因；空 = 对得上，或者只是被截断（Truncated，平台会
	// 把时段拆开重拉）。
	Rejects   []string
	Truncated bool
}

// replyStats 统计一次订单回复的 data。from、to 是所查时段（两端都含），past 见 OrderReplyStats.Past。
func (d *diagnosis) replyStats(data map[string]json.RawMessage, from, to time.Time, past bool) *OrderReplyStats {
	st := &OrderReplyStats{Past: past}
	if n, ok := countOf(data); ok && n >= 0 {
		st.Count, st.HasCount = n, true
	}
	objs, _, _ := objectsIn(data["orders"])
	st.Returned = len(objs)
	seen := map[string]int{}
	type rowFacts struct {
		day, point string
		refunded   bool
	}
	keys := map[string]rowFacts{}         // （订单号，付费类型）→ 先见到的那一行
	ids := map[string]rowFacts{}          // 订单号 → 先见到的那一行
	types := map[string]map[string]bool{} // 订单号 → 付费类型
	badKeys, badIDs := map[string]bool{}, map[string]bool{}
	var kinds, shapes, refunds, pointTypes counter
	var first, last time.Time
	for _, o := range objs {
		d.orderSecrets(o)
		raw, has := presentRaw(o, "app_orderid")
		if has {
			kinds.add(jsonKind(raw))
		} else {
			kinds.add("（缺失）")
		}
		id := orderIDText(raw)
		if id != "" {
			seen[id]++
		} else {
			st.EmptyIDs++
		}
		shipRaw, hasShip := presentRaw(o, "ship_time")
		if id != "" {
			pointType := flexOf(o["point_type"]).str()
			refund := flexOf(o["refund_status"]).str()
			rf := rowFacts{day: "?" + flexOf(shipRaw).str(), point: string(o["point"]),
				refunded: refund == RefundStatusDone || refund == RefundStatusPending}
			if t, ok := parseShipTime(flexOf(shipRaw).str()); ok {
				rf.day = string(bjtime.Of(t))
			}
			if p, ok := flexOf(o["point"]).integer(); ok {
				rf.point = strconv.FormatInt(p, 10)
			}
			key := id + "\x00" + pointType
			if prev, ok := keys[key]; !ok {
				keys[key] = rf
			} else if prev != rf {
				badKeys[key] = true
			} else {
				st.FoldedRows++
			}
			if prev, ok := ids[id]; !ok {
				ids[id] = rf
			} else if (prev.day != rf.day || prev.refunded != rf.refunded) && !types[id][pointType] {
				badIDs[id] = true
			}
			if types[id] == nil {
				types[id] = map[string]bool{}
			}
			types[id][pointType] = true
		}
		shapes.add(timeShape(shipRaw, hasShip))
		paid := flexOf(o["point_type"]).str() == PointTypePaid
		t, shipOK := parseShipTime(flexOf(shipRaw).str())
		if shipOK {
			if first.IsZero() || t.Before(first) {
				first = t
			}
			if last.IsZero() || t.After(last) {
				last = t
			}
		} else if paid {
			st.PaidUndated++
		}
		refunds.add(enumValue(presentRaw(o, "refund_status")))
		pointTypes.add(enumValue(presentRaw(o, "point_type")))
		point, pointOK := flexOf(o["point"]).integer()
		if pointOK {
			if !st.HasPoint || point < st.PointMin {
				st.PointMin = point
			}
			if !st.HasPoint || point > st.PointMax {
				st.PointMax = point
			}
			st.HasPoint = true
		} else {
			st.PointNotInt++
		}
		if paid && (!pointOK || point < 0 || point > MaxOrderPoint) {
			st.PaidBadPoint++
		}
	}
	st.Distinct = len(seen)
	st.Keys = len(keys)
	st.KeyConflicts, st.PartConflicts = len(badKeys), len(badIDs)
	for id, n := range seen {
		if n > 1 {
			st.DupIDs++
			st.DupRows += n - 1
			if len(types[id]) > 1 {
				st.MixedIDs++
			}
		}
	}
	st.Window = shipWindow(objs, from, to)
	if !first.IsZero() {
		st.HeadGap = int64(first.Sub(from) / time.Second)
		st.TailGap = int64(to.Sub(last) / time.Second)
		st.HasGaps = true
	}
	st.IDKinds = d.enums(&kinds)
	st.ShipShapes = d.enums(&shapes)
	st.RefundStatuses = d.enums(&refunds)
	st.PointTypes = d.enums(&pointTypes)
	st.judge()
	return st
}

// orderIDText 是平台认的订单号：字符串或数字的原文去掉空白（netease.Order.OrderID）；别的写法当没有。
func orderIDText(raw json.RawMessage) string {
	f := flexOf(raw)
	if f.kind != flexString && f.kind != flexNumber {
		return ""
	}
	return strings.TrimSpace(f.text)
}

// judge 照平台拉流水的核对规则（accounts 包的 orderFetch.fetch 和 DailyTotals）判这次回复。
func (st *OrderReplyStats) judge() {
	if !st.HasCount {
		st.Rejects = append(st.Rejects, "没给总数（或者不是不小于 0 的整数）")
	}
	if st.EmptyIDs > 0 {
		st.Rejects = append(st.Rejects, fmt.Sprintf("有 %d 条没有订单号", st.EmptyIDs))
	}
	if n := st.Window.Before + st.Window.After; n > 0 {
		st.Rejects = append(st.Rejects, fmt.Sprintf("有 %d 条发货时间不在所查的时段里", n))
	}
	if st.PaidUndated > 0 {
		st.Rejects = append(st.Rejects, fmt.Sprintf("有 %d 条付费订单的发货时间认不出", st.PaidUndated))
	}
	if st.PaidBadPoint > 0 {
		st.Rejects = append(st.Rejects, fmt.Sprintf("有 %d 条付费订单的 point 不是整数、是负数或超过上限", st.PaidBadPoint))
	}
	if st.KeyConflicts > 0 {
		st.Rejects = append(st.Rejects, fmt.Sprintf("有 %d 个（订单号，付费类型）重复了、内容又不一样", st.KeyConflicts))
	}
	if st.PartConflicts > 0 {
		st.Rejects = append(st.Rejects, fmt.Sprintf("有 %d 个订单号的不同付费类型之间北京日期或退款不一致", st.PartConflicts))
	}
	if !st.HasCount || st.EmptyIDs > 0 {
		return
	}
	rows := int64(st.Returned)
	switch {
	case st.Count == 0 && rows > 0:
		st.Rejects = append(st.Rejects, fmt.Sprintf("总数是 0 却给了 %d 条", rows))
	case rows > st.Count && st.Past:
		st.Rejects = append(st.Rejects, fmt.Sprintf("总数 %d，却给了 %d 条（时段整个在过去）", st.Count, rows))
	case rows >= st.Count:
	case rows == 0:
		st.Rejects = append(st.Rejects, fmt.Sprintf("总数 %d，却一条也没有给", st.Count))
	default:
		st.Truncated = true
	}
}

// SplitCheck 把订单一节里订单最多的作品有订单的一天拆成前后两半各查一次、再整天查一次（日期不报），比较三次的结果。
// 两半的写法和平台拆时段的写法一样：前一段到 .999、后一段从下一个 .000 起，两端都含。
type SplitCheck struct {
	Item    string // 作品 ID（只留前后 4 位；订单一节里有它）
	Segment string
	Skipped string
	Parts   []SplitPart // 前半天、后半天、整天
	// Compared：三次都拿到了成功的回复。下面三个数按订单号认同一笔（没有订单号的用整条原文）。
	Compared     bool
	InBoth       int // 同时出现在两半里的
	OnlyInWhole  int // 整天里有、两半里都没有的
	OnlyInHalves int // 两半里有、整天里没有的
}

// SplitPart 是拆开的一段。
type SplitPart struct {
	Name string // 前半天、后半天、整天
	Span string // 北京时间的起止（不带日期）
	CallResult
	Stats *OrderReplyStats // 没拿到成功的回复时为 nil
}

// busyItem 是订单一节里订单最多的作品（只在包内用）。
type busyItem struct {
	cand  orderCandidate
	item  string
	seg   string
	count int64
	times []time.Time
}

// noteBusiest 记下订单一节里订单（count）最多的作品。
func (r *cookieRun) noteBusiest(cand orderCandidate, oc OrderCheck, sample *orderSample) {
	if oc.Reply == nil || oc.Count <= 0 || sample == nil || len(sample.times) == 0 {
		return
	}
	if r.busiest != nil && oc.Count <= r.busiest.count {
		return
	}
	r.busiest = &busyItem{cand: cand, item: oc.Item, seg: oc.Segment, count: oc.Count, times: sample.times}
}

// pickSplitDay 挑拆开查的那一天：先挑不是今天的（今天的订单还在增加），再挑上午、下午都有订单的，再挑订单多的，再挑近的。
func pickSplitDay(times []time.Time, today bjtime.Day) bjtime.Day {
	type tally struct{ am, pm int }
	byDay := map[bjtime.Day]*tally{}
	var days []bjtime.Day
	for _, t := range times {
		d := bjtime.Of(t)
		c := byDay[d]
		if c == nil {
			c = &tally{}
			byDay[d] = c
			days = append(days, d)
		}
		if t.In(bjtime.Zone).Hour() < 12 {
			c.am++
		} else {
			c.pm++
		}
	}
	score := func(d bjtime.Day) []int {
		c := byDay[d]
		notToday, both := 0, 0
		if d != today {
			notToday = 1
		}
		if c.am > 0 && c.pm > 0 {
			both = 1
		}
		return []int{notToday, both, c.am + c.pm}
	}
	best := days[0]
	for _, d := range days[1:] {
		if c := slices.Compare(score(d), score(best)); c > 0 || (c == 0 && d > best) {
			best = d
		}
	}
	return best
}

func (r *cookieRun) checkWindowSplit() {
	sc := &r.cd.Facts.Split
	b := r.busiest
	if b == nil {
		sc.Skipped = "订单一节里没有拿到订单的作品，没法拆"
		return
	}
	sc.Item, sc.Segment = b.item, b.seg
	day := pickSplitDay(b.times, bjtime.Of(r.c.now()))
	start := day.Start()
	noon := start.Add(12 * time.Hour)
	parts := []struct {
		name, span string
		from, to   time.Time
	}{
		{"前半天", "00:00:00.000～11:59:59.999", start, noon.Add(-time.Millisecond)},
		{"后半天", "12:00:00.000～23:59:59.999", noon, day.End()},
		{"整天", "00:00:00.000～23:59:59.999", start, day.End()},
	}
	var ids [3]map[string]bool
	for i, p := range parts {
		sp := SplitPart{Name: p.name, Span: p.span}
		if r.stopped(&sp.CallResult) {
			sc.Parts = append(sc.Parts, sp)
			continue
		}
		past := p.to.Before(r.c.now())
		var data json.RawMessage
		exs, err := r.call("拆开的时间窗："+p.name, func(ctx context.Context) error {
			var err error
			data, err = r.c.apiGet(ctx, r.s, "items/categories/"+b.seg+"/"+b.cand.id+"/incomes/",
				"begin_time="+apiTime(p.from)+"&end_time="+apiTime(p.to))
			return err
		})
		sp.CallResult = r.result(err, lastOf(exs))
		r.noteHalt(err, true)
		if err == nil {
			if d, ok := objectOf(data); ok {
				sp.Stats = r.replyStats(d, p.from, p.to, past)
				objs, _, _ := objectsIn(d["orders"])
				ids[i] = map[string]bool{}
				for _, o := range objs {
					ids[i][orderIdentity(o)] = true
				}
			} else {
				sp.OK, sp.Problem = false, "网易返回的订单列表格式不对"
			}
		}
		sc.Parts = append(sc.Parts, sp)
	}
	if ids[0] == nil || ids[1] == nil || ids[2] == nil {
		return
	}
	sc.Compared = true
	halves := map[string]bool{}
	for id := range ids[0] {
		halves[id] = true
		if ids[1][id] {
			sc.InBoth++
		}
	}
	for id := range ids[1] {
		halves[id] = true
	}
	for id := range halves {
		if !ids[2][id] {
			sc.OnlyInHalves++
		}
	}
	for id := range ids[2] {
		if !halves[id] {
			sc.OnlyInWhole++
		}
	}
}

// Consistent 报告拆开的结果和整天对不对得上：count 和条数都是两半之和（平台拆开重拉时拿两半的条数之和和整段的 count
// 比），没有订单同时在两半里，也没有一边独有的。
func (sc *SplitCheck) Consistent() bool {
	if !sc.Compared || len(sc.Parts) != 3 {
		return false
	}
	am, pm, whole := sc.Parts[0].Stats, sc.Parts[1].Stats, sc.Parts[2].Stats
	return am.HasCount && pm.HasCount && whole.HasCount && whole.Count == am.Count+pm.Count &&
		whole.Returned == am.Returned+pm.Returned && sc.InBoth == 0 && sc.OnlyInWhole == 0 && sc.OnlyInHalves == 0
}

// ───────────────────────── 四、账号的身份标识 ─────────────────────────

// IdentityCheck 是 users/me 的 user_id：平台按它认网易身份（同一个本地账号换了人就拒绝）。值不报。
type IdentityCheck struct {
	Calls    []UserIDCheck // 带全部 Cookie、只带 NTES_SESS 各一次（第二次没做时只有一个）
	Compared bool          // 两次都拿到了成功的回复
	Same     bool          // 两次的 user_id（去掉空白后）相同
}

// UserIDCheck 是一次账号信息回复里的 user_id。
type UserIDCheck struct {
	Call   string // 带全部 Cookie / 只带 NTES_SESS
	Got    bool   // 拿到了成功的回复（status=ok、data 是对象）
	Kind   string // user_id 的类型；没有这个字段时是“（缺失）”
	Length int    // 平台取到的值（字符串或数字的原文，去掉空白）有几个字
	Digits bool   // 全是数字
}

// noteUserID 记下一次账号信息回复里的 user_id（值只留在包内，用来比较前后两次）。
func (r *cookieRun) noteUserID(call string, last *exchange) {
	u := UserIDCheck{Call: call}
	text := ""
	if data, ok := envelopeData(last); ok {
		for _, v := range data {
			r.secrets.addLeaves(v, true) // 账号信息里全是个人信息
		}
		u.Got = true
		raw, has := presentRaw(data, "user_id")
		u.Kind = "（缺失）"
		if has {
			u.Kind = jsonKind(raw)
		}
		text = orderIDText(raw) // 和 UserInfo 一样：字符串或数字的原文，别的写法当没有
		u.Length = utf8.RuneCountInString(text)
		u.Digits = isDigits(text)
	}
	r.cd.Facts.Identity.Calls = append(r.cd.Facts.Identity.Calls, u)
	r.userIDs = append(r.userIDs, text)
}

// checkIdentity 比较前后两次的 user_id。
func (r *cookieRun) checkIdentity() {
	id := &r.cd.Facts.Identity
	if len(id.Calls) < 2 || !id.Calls[0].Got || !id.Calls[1].Got {
		return
	}
	id.Compared = true
	id.Same = r.userIDs[0] == r.userIDs[1]
}

// ───────────────────────── 三、作品列表的总数 ─────────────────────────

// pageCount 是一页作品列表回复里的 count；没给或不是整数时记 -1（见 ListCheck.PageCounts）。
func pageCount(data map[string]json.RawMessage) int64 {
	if n, ok := countOf(data); ok {
		return n
	}
	return -1
}

// ───────────────────────── 与平台的假设不符的地方 ─────────────────────────

func (r *cookieRun) factsMismatches() {
	cd := r.cd
	f := &cd.Facts
	if items, orders := listingEvidence(f.Listing.Probes); items > 0 {
		r.mismatch(fmt.Sprintf("有 %d 个作品在 online_time 那天之前 %d 天里有订单（发货时间在那段里的共 %d 条）：online_time 不是首次上架的时间，"+
			"会被后来的时间覆盖。平台只对亲眼看见上架的作品免拉上架之前的日子，这个保守做法要保留", items, diagProbeWindowDays, orders))
	}
	for _, lp := range f.Listing.Platforms {
		if lp.ZeroOnline > 0 {
			r.mismatch(fmt.Sprintf("%s有 %d 个作品的 online_time 写成 0：平台（catalog.NeverListed）只把空的当成没有上架时间，会把它们当成上过架",
				platformName(lp.Platform), lp.ZeroOnline))
		}
	}
	for _, oc := range cd.Orders {
		if st := oc.Reply; st != nil && len(st.Rejects) > 0 {
			r.mismatch(fmt.Sprintf("作品 %s 的订单（%s 段，最近 %d 天）按平台拉流水的核对规则对不上：%s。真实拉取遇到这样的回复会整次作废",
				oc.Item, oc.Segment, oc.Days, strings.Join(st.Rejects, "；")))
		}
	}
	if sc := f.Split; sc.Compared && !sc.Consistent() {
		r.mismatch("把一天拆成前后两半取订单，和整天取的对不上（见“上游事实二”）：平台把时段拆开重拉时会重复或漏算")
	}
	for _, p := range f.Split.Parts {
		if p.Stats != nil && len(p.Stats.Rejects) > 0 {
			r.mismatch(fmt.Sprintf("拆开的时间窗（%s）的订单回复按平台拉流水的核对规则对不上：%s", p.Name, strings.Join(p.Stats.Rejects, "；")))
		}
	}
	for _, l := range []*ListCheck{&cd.PE, &cd.PC} {
		if l.OK && !l.Complete {
			r.mismatch(fmt.Sprintf("作品列表（%s 段）本包的 ListItems 判为不完整：%s。平台照常新增、更新作品，但不据此判断哪些作品消失了",
				l.Segment, l.NotComplete))
		}
	}
	for _, u := range f.Identity.Calls {
		if u.Got && u.Length == 0 {
			r.mismatch("账号信息（users/me，" + u.Call + "）的回复里没有 user_id（或者是空的）：平台记下网易身份之后再遇到空的会拒绝，" +
				"一直是空的则认不出换了人")
			break
		}
	}
	if id := f.Identity; id.Compared && !id.Same {
		r.mismatch("同一次运行里前后两次账号信息的 user_id 不一样：平台会把同一个账号当成换了人，拒绝保存凭据")
	}
}

// listingEvidence 数一数反证：在上架时间之前有订单（发货时间落在所查时段里）的作品数和订单数。
func listingEvidence(probes []ListingProbe) (items, orders int) {
	for _, p := range probes {
		if p.OK && p.Window.Inside > 0 {
			items++
			orders += p.Window.Inside
		}
	}
	return items, orders
}
