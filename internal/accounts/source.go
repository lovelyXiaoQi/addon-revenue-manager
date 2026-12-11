package accounts

import (
	"context"
	"errors"
	"fmt"
	"net"
	"slices"
	"strings"
	"time"
	"unicode"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
	"arris/internal/netease"
)

// Manager 是调度器的流水来源。
var _ flow.Source = (*Manager)(nil)

// minOrderWindow：订单列表被截断时把时段对半拆，拆到不足一分钟还被截断就放弃。一分钟里卖出超过网易单次上限的单
// 不现实，到这一步多半是网易的 count 和列表对不上，再拆也没用。
const minOrderWindow = time.Minute

// maxTimeoutSplits：一次 DailyTotals 里因为订单请求超时而把时段拆开重拉，最多拆这么多次；再超时就把超时的错误照原样
// 交出去。超时不一定是时段太大：网易整个连不上（包被丢掉）时，每次都要等满客户端的超时（netease 默认 30 秒）才知道，
// 不设上限的话一次拉取会沿着拆下去等几十分钟，这期间调度器一直占着这个账号（同一个账号一次只跑一批拉取），别的作品都
// 排在后面。3 次：一次拉取最多等 4 次超时（3 次拆开，加最后交出去的那一次）；真机上 62 天超时、35 天不超时的那件作品
// 拆一次就够，3 次能把一条线上的时段缩到八分之一。
const maxTimeoutSplits = 3

func neteasePlatform(p string) (netease.Platform, error) {
	switch p {
	case catalog.PlatformPE:
		return netease.PlatformPE, nil
	case catalog.PlatformPC:
		return netease.PlatformPC, nil
	}
	return "", errBadPlatform()
}

// validItemID：作品 ID 是数字（网易的是 19 位）。先在这里查，免得格式错误被当成网易出错记到账号上。
func validItemID(id string) bool {
	if id == "" || len(id) > 32 {
		return false
	}
	for i := 0; i < len(id); i++ {
		if id[i] < '0' || id[i] > '9' {
			return false
		}
	}
	return true
}

// source 是 flow.Source 两个方法共用的调用方式：账号停用时不调网易；已知失效的会话不再拿去试；
// "未登录"以外的失败不记到账号上（不是账号级检查）。
func (m *Manager) source(ctx context.Context, id int64, what string, fn func(*netease.Session) error) error {
	outcome, err := m.call(ctx, id, callOpts{what: what, source: true, automatic: true}, fn)
	if err != nil {
		return err
	}
	return outcome
}

// ListItems 返回账号在某个平台（pe / pc）上的作品列表（实现 flow.Source）。网易给的证据不够说明是全部作品（没给总数、
// 翻页途中总数变了、有的行没有作品 ID、翻到空页时作品数还不够它说的，见 netease.ListItems）时 Complete 为假、Problem
// 说明原因，拿到的照样返回。
//
// 账号状态：成功时标回 ok、更新 last_ok_at、清掉 last_error；网易说未登录时照常处理（标 expired、自动重新登录、冷却、
// 发事件）；其他失败不改账号的 session_state，也不写 last_error / last_error_at，只把错误返回——单件作品的失败由调度器
// 记在它自己的拉取状态上，账号的 error 状态只由 Check、KeepAlive 判定（见包说明）。
//
// 错误：400 bad_platform；账号停用、没有凭据、会话失效又没能自动重新登录时，返回包着 flow.ErrAccountUnavailable 的错误
// （错误链里有 409 netease_unavailable）；网易那边出错是 502 netease_error（错误链里有原来的 *netease.APIError，文案不变）。
func (m *Manager) ListItems(ctx context.Context, accountID int64, platform string) (flow.ItemList, error) {
	p, err := neteasePlatform(platform)
	if err != nil {
		return flow.ItemList{}, err
	}
	var list netease.ItemList
	err = m.source(ctx, accountID, "读取作品列表", func(s *netease.Session) error {
		var err error
		list, err = m.Client.ListItems(ctx, s, p)
		return err
	})
	if err != nil {
		return flow.ItemList{}, err
	}
	out := flow.ItemList{Items: make([]catalog.RemoteItem, len(list.Items)), Complete: list.Complete, Want: list.Want,
		Problem: list.Problem}
	for i, it := range list.Items {
		out.Items[i] = catalog.RemoteItem(it)
	}
	return out, nil
}

// DailyTotals 返回作品 itemID 在平台 platform 上 [from, to]（北京日期，含两端）内每天的付费钻石订单汇总
// （实现 flow.Source）。计数规则见 netease.AggregateDaily：只算付费钻石，退款中和已退款算退款，按发货时间的北京日期归日。
// 没有订单的日子不在结果里（调度器会把它们记成 0）。只返回按天的数字，不保存、不返回买家 ID 和订单号。
//
// 网易截断了订单列表（条数少于 count）或回复太大时，把时段一分为二分别重拉再相加：跨了北京日界就在日界处分，
// 否则在整秒处分；前一段到 x.999 秒，后一段从下一秒的 .000 开始，两端都含，不重叠也不遗漏。拆到不足一分钟仍被截断、
// 或请求次数超过 MaxOrderRequests，就整次失败。有发货时间解析不了的付费订单时也整次失败：新平台只存按天的汇总，
// 那些订单无处安放，悄悄丢掉流水就少算了。
//
// 订单请求超时、而这一段比一天长时，同回复太大一样拆开重拉（不知道整段有几条，只核对两半各自）：订单多的作品，大时段的
// 订单网易可能在客户端的超时内给不出来（2026-12 真机：一件热门作品 62 天的超时、35 天的不超时，补缺口每轮整段重试、
// 整段超时，永远补不上）。只认这次请求自己超时（见 requestTimedOut）：调用方的 ctx 取消或到期是调用方不等了，不拆，
// 原样返回 ctx 的错误。一天以内的超时不是时段大小的问题，照旧失败，下一轮再试。一次拉取里因超时拆开最多
// maxTimeoutSplits 次，之后再超时就把超时的错误照原样交出去（502 netease_error，说明里是"请求超时"）。每拆一次记一行
// INFO（Manager.Log 为 nil 时不记）：账号、平台、作品、哪一段、这次拉取里第几次；不写订单号和买家。请求次数照旧算进
// MaxOrderRequests。
//
// 订单的证据要对得上，对不上整次失败、什么都不交（宁可留着缺口，也不把"不知道"存成"没有订单"）。一次拉取里按订单的身份
// ——订单号（app_orderid）加付费类型（point_type），见 orderKey——去重，拆开的各段合起来再去重。一笔订单用几种钻石付时
// 网易按付费类型各给一行、count 按行算：这几行各是一条，只有付费钻石那一行算流水（订单数算 1 单）。同一个身份、内容也
// 一样（北京日期、钻石数、退不退款都相同）的几行是网易把一条订单连出了几行（2026-12 真机实测：都在 10-31，每个正好两行、
// 在同一次回复里，只有作品名不同），只算一次。网易的 count 是行数（这样的重复各算一条），所以完整不完整拿"网易给了几行"
// 和 count 比，不拿不重复的身份数比：
//
//   - 网易没给总数、给的不是整数或是负数（netease.Orders.CountKnown 为假）；
//   - 有订单没有订单号；有订单的发货时间不在所查的那一段里；
//   - 同一个身份出现了不止一条，内容却不一样（归到的北京日期、钻石数、退不退款任一不同）：不知道哪条是对的，不能取决于
//     行的先后；
//   - 同一个订单号、不同付费类型的几行，北京日期或退不退款不一致（一笔订单不会在两天发货，退款是整笔的）；
//   - 上面两种，说明里写这一段回复（拆开重拉时是合并的两半）里一共有几个，举最多两个例子，写出哪几项不同、各自的值，
//     不写订单号（见 orderMerge.err）；
//   - 总数是 0 却给了订单；一条也没给、总数却不是 0；拆开重拉时各段的行数之和比整段时网易说的少，或者少了整段那次已经
//     给过的订单（按身份）；
//   - 给的行数比总数多（拆开重拉时是各段的行数之和）：那一段整个在过去的（结束时刻早于这次开始拉的时刻）不行——过去的
//     订单不会变多；含当前时刻的那一段可以（两次请求之间又有了新订单）。
//
// 并掉的重复行（同一身份、内容相同，只数最后用上的那几次回复里的）有多少、落在哪几个北京日期，拉完以后记一行 INFO 日志
// （Manager.Log 为 nil 时不记），不写订单号和买家。
//
// 付费订单的钻石数是负数、大于 netease.MaxOrderPoint，或者某天的合计越界：网易给的数据有问题，整次失败（502
// netease_orders_invalid）。
//
// 账号状态同 ListItems：只有"未登录"会改它；这件作品出的其他错（包括订单不完整）不改账号的状态、不写 last_error。
//
// 错误：400 bad_platform / bad_item_id / bad_date（参数不对，不调网易）；包着 flow.ErrAccountUnavailable 的错误（同 ListItems）；
// 502 netease_error（网易那边出错）；502 netease_orders_incomplete（订单不完整，这次作废）；502 netease_orders_invalid。
func (m *Manager) DailyTotals(ctx context.Context, accountID int64, platform, itemID string, from, to bjtime.Day) (map[bjtime.Day]flow.Totals, error) {
	p, err := neteasePlatform(platform)
	if err != nil {
		return nil, err
	}
	if !validItemID(itemID) {
		return nil, errBadItemID()
	}
	if _, err := bjtime.Parse(string(from)); err != nil {
		return nil, errBadDate("日期格式应为 YYYY-MM-DD")
	}
	if _, err := bjtime.Parse(string(to)); err != nil {
		return nil, errBadDate("日期格式应为 YYYY-MM-DD")
	}
	if from > to {
		return nil, errBadDate("开始日期不能晚于结束日期")
	}
	f := &orderFetch{m: m, ctx: ctx, accountID: accountID, platform: p, itemID: itemID, limit: m.maxOrderRequests(), now: m.now()}
	got, err := f.fetch(from.Start(), to.End())
	if err != nil {
		return nil, err
	}
	orders := make([]netease.Order, 0, len(got.orders))
	for _, o := range got.orders {
		orders = append(orders, o)
	}
	byDay, undated, err := netease.AggregateDailyChecked(orders)
	if err != nil {
		return nil, errOrdersInvalid(err.Error())
	}
	if undated.OrderCount > 0 {
		return nil, errIncomplete(fmt.Sprintf("%d 条付费订单的发货时间无法解析", undated.OrderCount))
	}
	out := make(map[bjtime.Day]flow.Totals, len(byDay))
	for day, t := range byDay {
		out[day] = flow.Totals(t)
	}
	m.logFolded(accountID, platform, itemID, from, to, got.folded)
	return out, nil
}

// logFolded 记一行 INFO：这次拉取并掉了几行同一身份、内容相同的重复行，落在哪几个北京日期（多了只写前几个）。没有就不记。
func (m *Manager) logFolded(accountID int64, platform, itemID string, from, to bjtime.Day, folded map[string]int) {
	if m.Log == nil || len(folded) == 0 {
		return
	}
	const show = 5
	days := make([]string, 0, len(folded))
	n := 0
	for day, c := range folded {
		days = append(days, day)
		n += c
	}
	slices.Sort(days)
	text := strings.Join(days[:min(len(days), show)], "、")
	if len(days) > show {
		text += fmt.Sprintf(" 等 %d 天", len(days))
	}
	m.Log.Info("拉取流水时并掉了同一订单号、同一付费类型、内容相同的重复行", "account", accountID, "platform", platform,
		"item", itemID, "from", string(from), "to", string(to), "folded_rows", n, "days", text)
}

// orderFetch 是一次 DailyTotals 的订单拉取，记着已经发了几次请求、因超时拆开过几次、这次是什么时候开始的。
type orderFetch struct {
	m             *Manager
	ctx           context.Context
	accountID     int64
	platform      netease.Platform
	itemID        string
	limit         int
	requests      int
	timeoutSplits int       // 因订单请求超时拆开过几次（最多 maxTimeoutSplits）
	now           time.Time // 开始拉的时刻：结束得比它早的那一段整个在过去
}

// fetched 是 fetch 的结果：按身份去重后的订单、网易一共给了几行（用上的那几次回复的行数之和；截断了、拆开重拉的那次不算），
// 以及其中并掉的重复行落在哪几个北京日期（日期 → 行数；发货时间认不出的记在"发货时间认不出"下）。
type fetched struct {
	orders map[orderKey]netease.Order
	rows   int64
	folded map[string]int
}

// fetch 拉 [start, end]（两端都含）内的全部订单，按身份去重后返回；被截断、回复太大，或比一天长的一段请求超时就拆开
// 重拉。证据对不上时失败（见 DailyTotals）：完整不完整拿行数和网易说的总数比。
func (f *orderFetch) fetch(start, end time.Time) (*fetched, error) {
	if f.requests >= f.limit {
		return nil, errIncomplete(fmt.Sprintf("拆成 %d 次请求仍未拉全", f.requests))
	}
	f.requests++
	var got *netease.Orders
	err := f.m.source(f.ctx, f.accountID, "拉取流水", func(s *netease.Session) error {
		var err error
		got, err = f.m.Client.ItemOrders(f.ctx, s, f.platform, f.itemID, start, end)
		return err
	})
	if err != nil && !isTooLarge(err) {
		if !f.splittableTimeout(err, start, end) {
			return nil, err
		}
		f.timeoutSplits++
		f.logTimeoutSplit(start, end)
	}
	what := span(start, end)
	past := end.Before(f.now)
	parent := int64(-1)                       // 回复太大、超时时不知道整段有几条
	var parentSeen map[orderKey]netease.Order // 截断了的整段回复里已经给过的订单
	if err == nil {
		if !got.CountKnown {
			return nil, errIncomplete("网易未给出 " + what + " 的订单总数")
		}
		merged := newOrderMerge(make(map[orderKey]netease.Order, len(got.Orders)))
		for _, o := range got.Orders {
			if o.OrderID == "" {
				return nil, errIncomplete("网易给的 " + what + " 的订单有缺订单号的")
			}
			if o.ShipTimeOK && (o.ShipTime.Before(start) || o.ShipTime.After(end)) {
				return nil, errIncomplete(fmt.Sprintf("网易给的 %s 的订单里有发货时间是 %s 的", what,
					o.ShipTime.In(bjtime.Zone).Format("2006-01-02 15:04:05")))
			}
			merged.add(o)
		}
		if err := merged.err(what); err != nil {
			return nil, err
		}
		rows := int64(len(got.Orders))
		switch {
		case got.Count == 0 && rows > 0:
			return nil, errIncomplete(fmt.Sprintf("网易说 %s 没有订单，却给了 %d 条", what, rows))
		case rows > got.Count && past:
			return nil, errIncomplete(fmt.Sprintf("网易说 %s 有 %d 条订单，却给了 %d 条", what, got.Count, rows))
		case rows >= got.Count:
			return &fetched{orders: merged.into, rows: rows, folded: merged.folded}, nil
		case rows == 0:
			// 说有订单却一条也不给：不是条数上限的问题，拆了也没用。
			return nil, errIncomplete(fmt.Sprintf("网易说 %s 有 %d 条订单，却一条也没有给", what, got.Count))
		}
		parent = got.Count // 截断了：拆开重拉
		parentSeen = merged.into
	}
	leftEnd, rightStart, ok := splitWindow(start, end)
	if !ok {
		return nil, errIncomplete(fmt.Sprintf("%s 拆到不足一分钟仍未拉全", what))
	}
	left, err := f.fetch(start, leftEnd)
	if err != nil {
		return nil, err
	}
	right, err := f.fetch(rightStart, end)
	if err != nil {
		return nil, err
	}
	merged := newOrderMerge(left.orders)
	merged.folded = left.folded
	for day, n := range right.folded {
		merged.folded[day] += n
	}
	for _, o := range right.orders {
		merged.add(o)
	}
	if err := merged.err(what); err != nil {
		return nil, err
	}
	// 两段不重叠（发货时间不在所查那一段里的已经作废），整段的行数就是两段的行数之和。
	n := left.rows + right.rows
	switch {
	case parent >= 0 && n < parent:
		return nil, errIncomplete(fmt.Sprintf("网易说 %s 有 %d 条订单，拆开以后一共只给了 %d 条", what, parent, n))
	case parent >= 0 && n > parent && past:
		return nil, errIncomplete(fmt.Sprintf("网易说 %s 有 %d 条订单，拆开以后一共给了 %d 条", what, parent, n))
	}
	for k := range parentSeen {
		if _, ok := merged.into[k]; !ok {
			return nil, errIncomplete(fmt.Sprintf("网易给的 %s 的订单拆开以后少了拆开之前给过的", what))
		}
	}
	return &fetched{orders: merged.into, rows: n, folded: merged.folded}, nil
}

// orderKey 是一行订单的身份：订单号加付费类型。一笔订单用几种钻石付时，网易按付费类型各给一行（2026-12 真机实测：同一个
// 订单号"运营免费钻石"一行、"付费钻石"一行，别的字段全相同；count 按行算），订单号相同、付费类型不同的是同一笔订单的
// 几部分，各算各的（只有付费钻石那一行算流水，见 netease.AggregateDailyChecked）。去重、拆开前后的核对都按它；和网易的
// 总数比按行数（见 DailyTotals）。
type orderKey struct{ id, pointType string }

func keyOf(o netease.Order) orderKey { return orderKey{o.OrderID, o.PointType} }

// orderMerge 把订单按身份（orderKey）去重并进 into：同一个身份已经有了、内容一样的当一条（并掉的按北京日期记进
// folded）；内容不一样（见 sameOrder）的
// 记下来（每个身份记它第一对不一样的两条）。同一个订单号、不同付费类型的几行各是各的，但它们是同一笔订单：北京日期和退不
// 退款要一致（一笔订单不会在两天发货，退款是整笔的），不一致的也记下来（每个订单号记一对）。全部看完再由 err 一起报——
// 这次拉取作废：不知道哪条是对的，结果不能取决于行的先后。
type orderMerge struct {
	into      map[orderKey]netease.Order
	folded    map[string]int           // 并掉的内容相同的重复行：北京日期 → 行数（见 fetched）
	byID      map[string]netease.Order // 每个订单号先见到的那一行（比同一订单号的不同付费类型用）
	conflicts []orderConflict          // 同一身份内容不一致的，按发现的先后
	seen      map[orderKey]bool        // 已经记下的身份
	parts     []orderConflict          // 同一订单号的不同付费类型之间不一致的，按发现的先后
	partSeen  map[string]bool          // 已经记下的订单号
}

// orderConflict 是不一致的两条（先出现的、后出现的）。
type orderConflict struct{ a, b netease.Order }

// newOrderMerge 往 into 里并（into 里已有的各行彼此已经核对过）。
func newOrderMerge(into map[orderKey]netease.Order) *orderMerge {
	m := &orderMerge{into: into, folded: map[string]int{}, byID: map[string]netease.Order{}, seen: map[orderKey]bool{},
		partSeen: map[string]bool{}}
	for _, o := range into {
		if _, ok := m.byID[o.OrderID]; !ok {
			m.byID[o.OrderID] = o
		}
	}
	return m
}

func (m *orderMerge) add(o netease.Order) {
	k := keyOf(o)
	if prev, ok := m.into[k]; ok {
		if sameOrder(prev, o) {
			day := "发货时间认不出"
			if o.ShipTimeOK {
				day = string(bjtime.Of(o.ShipTime))
			}
			m.folded[day]++
			return
		}
		if !m.seen[k] {
			m.seen[k] = true
			m.conflicts = append(m.conflicts, orderConflict{prev, o})
		}
		return
	}
	m.into[k] = o
	first, ok := m.byID[o.OrderID]
	if !ok {
		m.byID[o.OrderID] = o
		return
	}
	if !samePayment(first, o) && !m.partSeen[o.OrderID] {
		m.partSeen[o.OrderID] = true
		m.parts = append(m.parts, orderConflict{first, o})
	}
}

// err 是看完以后的结果：都一致时为 nil；不一致的回答 502 netease_orders_incomplete。说明里分开写同一身份内容不一致的
// （一共几个，举最多 maxConflictExamples 个例子，写出哪几项不同、各自的两个值：北京日期、钻石数、退款状态的原文），和
// 同一订单号的不同付费类型之间不一致的（一共几个订单号，例子写出是哪两种付费类型、北京日期或退款状态各自的值）。不写
// 订单号本身。what 是这一段的时间（span）。
func (m *orderMerge) err(what string) error {
	var parts []string
	if len(m.conflicts) > 0 {
		var examples []string
		for _, c := range m.conflicts[:min(len(m.conflicts), maxConflictExamples)] {
			examples = append(examples, orderDiff(c.a, c.b))
		}
		parts = append(parts, fmt.Sprintf("网易给的 %s 的订单里有同一订单号、同一付费类型、内容不一致的（共 %d 个）。例：%s", what,
			len(m.conflicts), strings.Join(examples, "；")))
	}
	if len(m.parts) > 0 {
		var examples []string
		for _, c := range m.parts[:min(len(m.parts), maxConflictExamples)] {
			examples = append(examples, rawText(c.a.PointType)+" / "+rawText(c.b.PointType)+" 两行，"+orderDiff(c.a, c.b))
		}
		parts = append(parts, fmt.Sprintf("网易给的 %s 的订单里有同一订单号的不同付费类型之间北京日期或退款不一致的（共 %d 个订单号）。例：%s",
			what, len(m.parts), strings.Join(examples, "；")))
	}
	if len(parts) == 0 {
		return nil
	}
	return errIncomplete(strings.Join(parts, "。"))
}

// maxConflictExamples 是同号不同内容的说明里最多举几个订单号的例子。
const maxConflictExamples = 2

// orderDiff 是两条同号订单在 sameOrder 比的那几项（北京日期、钻石数、退不退款）里哪几项不同、各自的值，例如"钻石数
// 60 / 0"；退不退款不同时写退款状态的原文。同一订单号不同付费类型的两行只比北京日期和退不退款（samePayment），钻石数
// 本来就各是各的，不写。
func orderDiff(a, b netease.Order) string {
	var parts []string
	if orderDay(a) != orderDay(b) {
		parts = append(parts, "北京日期 "+dayText(a)+" / "+dayText(b))
	}
	if a.PointType == b.PointType && a.Point != b.Point {
		parts = append(parts, fmt.Sprintf("钻石数 %d / %d", a.Point, b.Point))
	}
	if a.Refunded() != b.Refunded() {
		parts = append(parts, "退款状态 "+rawText(a.RefundStatus)+" / "+rawText(b.RefundStatus))
	}
	return strings.Join(parts, "，")
}

// dayText 是订单归到的北京日期；发货时间认不出来的写"发货时间认不出（原文）"。
func dayText(o netease.Order) string {
	if o.ShipTimeOK {
		return string(bjtime.Of(o.ShipTime))
	}
	return "发货时间认不出（" + rawText(o.ShipTimeRaw) + "）"
}

// rawText 是网易给的一个短取值的原文，写进说明用：空的写"（空）"，换行之类的控制字符换成空格，太长的截到 24 个字。
func rawText(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "（空）"
	}
	s = strings.Map(func(r rune) rune {
		if unicode.IsControl(r) {
			return ' '
		}
		return r
	}, s)
	if r := []rune(s); len(r) > 24 {
		return string(r[:24]) + "…"
	}
	return s
}

// sameOrder 报告同一身份（订单号、付费类型都相同）的两条内容是不是一样：归到的北京日期（发货时间认不出来的按原文）、
// 钻石数、退不退款。
func sameOrder(a, b netease.Order) bool {
	return orderDay(a) == orderDay(b) && a.PointType == b.PointType && a.Point == b.Point && a.Refunded() == b.Refunded()
}

// samePayment 报告同一笔订单（同一订单号）的两行在整笔订单的属性上是不是一致：归到的北京日期、退不退款。
func samePayment(a, b netease.Order) bool {
	return orderDay(a) == orderDay(b) && a.Refunded() == b.Refunded()
}

func orderDay(o netease.Order) string {
	if o.ShipTimeOK {
		return string(bjtime.Of(o.ShipTime))
	}
	return "?" + o.ShipTimeRaw
}

// splitWindow 把 [start, end]（精确到毫秒、两端都含）分成 [start, leftEnd] 和 [rightStart, end]，
// rightStart = leftEnd + 1 毫秒（网易的时间参数精确到毫秒）。跨了北京日界就在中间那个日界分（和按天汇总对齐）；
// 在同一天里就在中点附近的整秒处分。不足一分钟不再拆。
func splitWindow(start, end time.Time) (leftEnd, rightStart time.Time, ok bool) {
	first, last := bjtime.Of(start), bjtime.Of(end)
	if first < last {
		cut := first.AddDays((first.DaysUntil(last) + 1) / 2).Start()
		return cut.Add(-time.Millisecond), cut, true
	}
	if end.Sub(start) < minOrderWindow {
		return time.Time{}, time.Time{}, false
	}
	cut := start.Add(end.Sub(start) / 2).Truncate(time.Second)
	if !cut.After(start) {
		cut = start.Truncate(time.Second).Add(time.Second)
	}
	if cut.After(end) {
		return time.Time{}, time.Time{}, false
	}
	return cut.Add(-time.Millisecond), cut, true
}

func span(start, end time.Time) string {
	const layout = "2006-01-02 15:04:05"
	return start.In(bjtime.Zone).Format(layout) + " 到 " + end.In(bjtime.Zone).Format(layout)
}

// isTooLarge 认出 netease 的"回复太大"（netease.ErrResponseTooLarge，包在 *netease.APIError 里，
// 再由 call 包进 *neteaseError）。
func isTooLarge(err error) bool {
	return errors.Is(err, netease.ErrResponseTooLarge)
}

// splittableTimeout 报告这次订单请求的失败能不能当成"时段太大"拆开重拉：请求自己超时了（requestTimedOut）、这一段比一天
// 长、这次拉取里因超时拆开的还不到 maxTimeoutSplits 次。比一天长：一个北京日期是 [D.Start(), D.End()]，两端都含、精确到
// 毫秒，end - start 是 24 小时少 1 毫秒，所以比一天长就是 end - start 至少 24 小时。
func (f *orderFetch) splittableTimeout(err error, start, end time.Time) bool {
	return f.timeoutSplits < maxTimeoutSplits && end.Sub(start) >= 24*time.Hour && requestTimedOut(f.ctx, err)
}

// requestTimedOut 认出"这次请求自己超时了"。netease 把网络错误原样留在 *netease.APIError 的错误链里（Unwrap，再由 call
// 包进 *neteaseError）；客户端自己的超时（http.Client.Timeout：等回复、读回复时到点，以及连接、握手超时）是 Timeout() 为真
// 的 net.Error，http.Client 的那个还认 context.DeadlineExceeded——netease 的说明里写成"请求超时"的就是这两种（见 netease
// 的 netReason），这里用同一个判断。调用方的 ctx 取消或到期时 call 直接交回 ctx 的错误，而 context.DeadlineExceeded 本身
// 也是 Timeout() 为真的 net.Error，所以先看 ctx：那是调用方不等了，不是这一段太大。只是文字相同的错误不算。
func requestTimedOut(ctx context.Context, err error) bool {
	if err == nil || ctx.Err() != nil || errors.Is(err, context.Canceled) {
		return false
	}
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout()
}

// logTimeoutSplit 记一行 INFO：[start, end] 的订单请求超时了，拆开重拉，这是这次拉取里第几次（拆之前已经加上）。
// 一次拉取最多 maxTimeoutSplits 行。
func (f *orderFetch) logTimeoutSplit(start, end time.Time) {
	if f.m.Log == nil {
		return
	}
	f.m.Log.Info("拉取流水时订单请求超时，把这一段拆开重拉", "account", f.accountID, "platform", string(f.platform),
		"item", f.itemID, "window", span(start, end), "split", f.timeoutSplits, "max_splits", maxTimeoutSplits)
}
