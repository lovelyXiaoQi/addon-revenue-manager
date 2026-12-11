package netease

import (
	"fmt"
	"strings"
)

// 本文件把“核实上游事实”的四节写成给人看的中文（见 diagnose_facts.go、DiagnoseReport.Text）。

func (w *reportWriter) facts(cd *CookieDiagnosis) {
	w.listingFacts(cd)
	w.replyFacts(cd)
	w.totalsFacts(cd)
	w.identityFacts(cd)
}

// ───────────────────────── 一、作品的上架时间 ─────────────────────────

func (w *reportWriter) listingFacts(cd *CookieDiagnosis) {
	lf := cd.Facts.Listing
	w.heading("上游事实一：作品的上架时间（online_time）会不会变")
	if len(lf.Platforms) == 0 {
		w.finding("没法做："+lf.Note+"。", "")
		return
	}
	w.fact("作品不写名字和 ID，用“手机版作品#n”“电脑版作品#n”指代（n 是在这个平台作品列表里的第几个，两个平台各自编号）；时间只写北京日期。")
	w.listingProbes(lf)
	for _, lp := range lf.Platforms {
		w.listingPlatform(lp)
	}
}

func (w *reportWriter) listingProbes(lf ListingFacts) {
	if len(lf.Probes) == 0 {
		w.finding("拿订单反证：没查。"+lf.Note+"。", "")
		return
	}
	items, orders := listingEvidence(lf.Probes)
	answered, strayed := 0, 0 // 拿到回复的；说有订单（或给了订单）、给的却没有一条在所查时段里的
	for _, p := range lf.Probes {
		if p.OK {
			answered++
			if (p.Returned > 0 || p.Count > 0) && p.Window.Inside == 0 {
				strayed++
			}
		}
	}
	head := fmt.Sprintf("拿订单反证：查了 %d 个作品在 online_time 那天之前 %d 天（到前一天为止）的订单，拿到回复的 %d 个。",
		len(lf.Probes), diagProbeWindowDays, answered)
	var conclusion, meaning string
	switch {
	case items > 0:
		conclusion = fmt.Sprintf("有 %d 个作品在“上架时间”之前就有订单（发货时间在所查时段里的共 %d 条）：online_time 不是首次上架的时间。", items, orders)
		meaning = "重新上架或更新通过之后，online_time 会变成后来的时间。平台只对亲眼看见上架的作品免拉上架之前的日子，这个做法要保留；" +
			"任何地方都不能拿 online_time 当首次上架的日子。"
	case answered == 0:
		conclusion = "都没拿到回复。"
		meaning = "这一项这次没测出结论。"
	case strayed > 0:
		conclusion = fmt.Sprintf("没有发货时间在“上架时间”之前的订单；不过有 %d 个作品的回复说有订单，给的却没有一条在所查时段里。", strayed)
		meaning = "网易没有严格按所查时段筛订单，或者回复自相矛盾（见“上游事实二”），这一项的结论要打折扣；就这几个作品看，没找到 online_time 被改过的证据。"
	default:
		conclusion = "这些作品在 online_time 之前都没有订单。"
		meaning = "没找到 online_time 被改过的证据；但那段时间没人买也是这样，证明不了 online_time 不会变，要结合下面 online_time 和 repeat_apply_review_time 的先后看。"
	}
	details := []string{"挑法：" + lf.Rule}
	for _, p := range lf.Probes {
		details = append(details, listingProbeText(p))
	}
	w.finding(head+conclusion, meaning, details...)
}

func listingProbeText(p ListingProbe) string {
	name := fmt.Sprintf("%s（%s 段，online_time 是 %d 天前", p.Item, p.Segment, p.DaysAgo)
	if p.HasGap {
		name += fmt.Sprintf("，online_time 减 create_time %d 天", p.Gap)
	}
	name += "）"
	if !p.OK {
		return name + "：" + resultText(p.CallResult)
	}
	s := fmt.Sprintf("%s：%s，给了 %d 条", name, countText(p.Count, p.HasCount), p.Returned)
	if p.Returned > 0 {
		s += "；发货时间：" + windowText(p.Window)
	}
	return s
}

func (w *reportWriter) listingPlatform(lp ListingPlatform) {
	name := platformName(lp.Platform)
	compared := lp.BeforeRepeat + lp.SameAsRepeat + lp.AfterRepeat
	notOnline := lp.NotOnlineWithTime + lp.NotOnlineWithoutTime
	head := fmt.Sprintf("%s（%d 个作品）：", name, len(lp.Rows))
	if compared > 0 {
		head += fmt.Sprintf("online_time 和 repeat_apply_review_time 都认得出的 %d 个里，online_time 早于后者 %d 个、相同 %d 个、晚于后者 %d 个；",
			compared, lp.BeforeRepeat, lp.SameAsRepeat, lp.AfterRepeat)
	} else {
		head += "没有 online_time 和 repeat_apply_review_time 都认得出的作品；"
	}
	if notOnline > 0 {
		head += fmt.Sprintf("status 不是 online 的 %d 个里，online_time 有值 %d 个、为空 %d 个。", notOnline, lp.NotOnlineWithTime, lp.NotOnlineWithoutTime)
	} else {
		head += "status 都是 online。"
	}
	meaning := ""
	if compared > 0 {
		meaning = "repeat_apply_review_time 是最近一次重新提审的时间（多半是提交更新）。仍在架上、online_time 却早于它的，说明那次更新（如果已经通过）没有改 online_time；" +
			"晚于它的，可能是更新通过后 online_time 被改了，也可能是第一次上架之前就重新提审过。"
	}
	details := []string{
		"online_time 的写法（数字换成 #）：" + counts(lp.OnlineShapes),
		optional("", fmt.Sprintf("有 %d 个作品的 online_time 写成 0（平台会当成有上架时间）", lp.ZeroOnline), lp.ZeroOnline > 0),
	}
	for _, row := range lp.Rows {
		details = append(details, listingRowText(name, row))
	}
	w.finding(head, meaning, details...)
}

func listingRowText(platform string, row ListingRow) string {
	s := fmt.Sprintf("%s作品#%d：status=%s，item_real_status=%s；online_time %s、create_time %s、apply_review_time %s、repeat_apply_review_time %s、appoint_online_time %s",
		platform, row.N, row.Status, row.RealStatus, itemDayText(row.Online), itemDayText(row.Create), itemDayText(row.ApplyReview),
		itemDayText(row.RepeatReview), itemDayText(row.AppointOnline))
	var diffs []string
	if row.HasOnlineMinusCreate {
		diffs = append(diffs, fmt.Sprintf("online_time 减 create_time %d 天", row.OnlineMinusCreate))
	}
	if row.HasOnlineMinusRepeat {
		diffs = append(diffs, fmt.Sprintf("online_time 减 repeat_apply_review_time %+d 天", row.OnlineMinusRepeat))
	}
	if len(diffs) > 0 {
		s += "；" + strings.Join(diffs, "，")
	}
	return s
}

func itemDayText(d ItemDay) string {
	switch {
	case d.Day != "":
		return d.Day
	case d.Zero:
		return "写成 0"
	case d.BadLen > 0:
		return fmt.Sprintf("格式不认识（%d 个字）", d.BadLen)
	}
	return "无"
}

// ───────────────────────── 二、订单回复 ─────────────────────────

func (w *reportWriter) replyFacts(cd *CookieDiagnosis) {
	w.heading("上游事实二：订单回复靠不靠得住（按平台拉流水的核对规则看）")
	w.fact("平台拉流水时按订单号（app_orderid）加付费类型（point_type）去重——一笔订单用几种钻石付时网易按付费类型各给一行，只有付费钻石那一行算流水；" +
		"同一（订单号，付费类型）内容相同的几行并成一条；网易的 count 按行算，平台拿条数和它比。" +
		"没给总数、有订单没有订单号、发货时间不在所查时段里、条数和总数对不上、同一（订单号，付费类型）内容不一致、" +
		"同一订单号的不同付费类型之间北京日期或退款不一致，都整次作废；被截断时把时段拆开重拉。")
	answered := 0
	refunded, refunding := 0, 0
	for _, oc := range cd.Orders {
		st := oc.Reply
		if st == nil || (st.HasCount && st.Count == 0 && st.Returned == 0) {
			continue
		}
		answered++
		w.replyFinding(fmt.Sprintf("作品 %s（%s 段，最近 %d 天）", oc.Item, oc.Segment, oc.Days), st)
		for _, v := range st.RefundStatuses {
			switch v.Value {
			case `"` + RefundStatusDone + `"`:
				refunded += v.Count
			case `"` + RefundStatusPending + `"`:
				refunding += v.Count
			}
		}
	}
	if answered == 0 {
		w.finding("订单一节没有拿到有订单的回复，订单号、总数这几项答不了。", "可以用 --item 指定一个最近有流水的作品再跑一次。")
	} else if refunded+refunding > 0 {
		w.fact(fmt.Sprintf("退款的订单还在列表里：refund_status=\"%s\" %d 条、\"%s\" %d 条。", RefundStatusDone, refunded, RefundStatusPending, refunding))
	} else {
		w.fact("这几次回复里没有退款的订单，退款后那一行还在不在这次看不出。")
	}
	w.splitFinding(cd.Facts.Split)
}

func (w *reportWriter) replyFinding(name string, st *OrderReplyStats) {
	head := fmt.Sprintf("%s：%s，给了 %d 条，不重复的订单号 %d 个，不重复的（订单号，付费类型）%d 个。", name, countText(st.Count, st.HasCount),
		st.Returned, st.Distinct, st.Keys)
	var conclusion, meaning string
	switch {
	case len(st.Rejects) > 0:
		conclusion = "平台会判这次没拿全：" + strings.Join(st.Rejects, "；") + "。"
		meaning = "真实拉取遇到这样的回复会整次作废、留着缺口。"
	case st.Truncated:
		conclusion = "被截断了：平台会把时段拆开重拉。"
	case st.Count == int64(st.Returned):
		conclusion = "count 和条数相等，平台的核对能过。"
	default:
		conclusion = "平台的核对能过（条数比 count 多：时段含当前时刻，算作两次请求之间有了新订单）。"
	}
	if len(st.Rejects) == 0 && !st.Truncated && st.FoldedRows > 0 {
		conclusion += fmt.Sprintf("同一（订单号，付费类型）内容相同的重复行多出 %d 行，平台会并成一条。", st.FoldedRows)
	}
	w.finding(head+conclusion, meaning, replyDetails(st)...)
}

func replyDetails(st *OrderReplyStats) []string {
	out := []string{fmt.Sprintf("app_orderid 的类型：%s；没有订单号的 %d 条；重复的订单号 %d 个（多出 %d 条），其中同一订单号有几种付费类型的（一笔订单用几种钻石付）%d 个；"+
		"同一（订单号，付费类型）内容相同的多出 %d 行", counts(st.IDKinds), st.EmptyIDs, st.DupIDs, st.DupRows, st.MixedIDs, st.FoldedRows)}
	if st.Returned == 0 {
		return out
	}
	window := "发货时间和所查时段：" + windowText(st.Window)
	if st.HasGaps {
		window += fmt.Sprintf("；时段起点到最早的发货时间 %s，最晚的发货时间到时段终点 %s", gapText(st.HeadGap), gapText(st.TailGap))
	}
	point := "point：没有一条是整数"
	if st.HasPoint {
		point = fmt.Sprintf("point：最小 %d，最大 %d", st.PointMin, st.PointMax)
		if st.PointNotInt > 0 {
			point += fmt.Sprintf("（另有 %d 条没有或不是整数）", st.PointNotInt)
		}
	}
	return append(out, window,
		"ship_time 的写法（数字换成 #）："+counts(st.ShipShapes),
		"refund_status 的取值："+counts(st.RefundStatuses),
		"point_type 的取值："+counts(st.PointTypes),
		point)
}

// gapText 写一段秒数；一天以上的另注天数。
func gapText(sec int64) string {
	s := fmt.Sprintf("%d 秒", sec)
	if sec >= 86400 || sec <= -86400 {
		s += fmt.Sprintf("（约 %.1f 天）", float64(sec)/86400)
	}
	return s
}

func (w *reportWriter) splitFinding(sc SplitCheck) {
	if sc.Skipped != "" {
		w.finding("拆开的时间窗："+sc.Skipped+"。", "")
		return
	}
	name := fmt.Sprintf("把作品 %s（%s 段）有订单的一天（日期不显示）拆成前后两半各查一次、再整天查一次", sc.Item, sc.Segment)
	var details []string
	for _, p := range sc.Parts {
		details = append(details, splitPartText(p))
	}
	if !sc.Compared {
		w.finding(name+"：没能三次都拿到回复，比较不了。", "这一项这次没测出结论。", details...)
		return
	}
	am, pm, whole := sc.Parts[0].Stats, sc.Parts[1].Stats, sc.Parts[2].Stats
	sums := fmt.Sprintf("count %d，两半 %d + %d；条数 %d，两半 %d + %d", whole.Count, am.Count, pm.Count, whole.Returned, am.Returned,
		pm.Returned)
	details = append(details, fmt.Sprintf("同时出现在两半里的订单 %d 笔；整天有、两半都没有的 %d 笔；两半有、整天没有的 %d 笔", sc.InBoth, sc.OnlyInWhole, sc.OnlyInHalves))
	if sc.Consistent() {
		w.finding(name+"：整天 = 两半之和（"+sums+"），没有订单同时出现在两半里。",
			"网易按所查时段两端都含、精确到毫秒筛订单，平台在整秒处拆开（前一段到 .999、后一段从下一个 .000 起）不会重复、也不会漏。"+
				"这只是没发现反例：12:00 前后没有订单时看不出端点的问题。", details...)
		return
	}
	w.finding(name+"：对不上（"+sums+"）。",
		"网易筛订单不是严格按所查时段（两端都含、精确到毫秒）：平台拆开重拉时会重复或漏算，拆法要改。", details...)
}

func splitPartText(p SplitPart) string {
	name := p.Name + "（" + p.Span + "）"
	st := p.Stats
	if st == nil {
		return name + "：" + resultText(p.CallResult)
	}
	s := fmt.Sprintf("%s：%s，给了 %d 条，不重复的订单号 %d 个，不重复的（订单号，付费类型）%d 个", name, countText(st.Count, st.HasCount), st.Returned,
		st.Distinct, st.Keys)
	if st.Returned > 0 {
		s += "；发货时间：" + windowText(st.Window)
	}
	if st.HasGaps {
		s += fmt.Sprintf("；起点到最早的发货时间 %s，最晚的发货时间到终点 %s", gapText(st.HeadGap), gapText(st.TailGap))
	}
	switch {
	case len(st.Rejects) > 0:
		s += "；平台的核对：对不上（" + strings.Join(st.Rejects, "；") + "）"
	case st.Truncated:
		s += "；被截断了"
	}
	return s
}

// ───────────────────────── 三、作品列表的总数 ─────────────────────────

func (w *reportWriter) totalsFacts(cd *CookieDiagnosis) {
	w.heading("上游事实三：作品列表的总数（count）是什么")
	for _, l := range []ListCheck{cd.PE, cd.PC} {
		w.listTotals(l)
	}
}

func (w *reportWriter) listTotals(l ListCheck) {
	name := fmt.Sprintf("%s（%s 段）", platformName(l.Platform), l.Segment)
	if len(l.PageCounts) == 0 {
		w.finding(name+"：作品列表没拿到（"+resultText(l.CallResult)+"），答不了。", "")
		return
	}
	head := fmt.Sprintf("%s：第一页的 %s，item 一共 %d 条，不重复的 item_id %d 个", name, countText(l.Count, l.HasCount), l.Rows, l.Distinct)
	var conclusion, meaning string
	switch {
	case l.HasCount && l.Count == int64(l.Rows) && l.Rows == l.Distinct:
		conclusion = "，三者相等。"
		meaning = "count 就是不重复的作品数，平台“不重复的 item_id 数等于 count 才算完整”的规则在这个平台上成立。"
	case !l.HasCount:
		conclusion = "，没法和 count 比。"
		meaning = "网易没给总数时，平台把作品列表当成不完整：照常新增、更新，但不判断哪些作品消失了。"
	default:
		conclusion = "，三者不全相等。"
		meaning = "count 不是（或不只是）不重复的作品数：平台会把这个平台的作品列表当成不完整，照常新增、更新，但不判断哪些作品消失了。"
	}
	idText := "item_id 的类型：" + counts(l.IDKinds)
	if l.BadIDs == 0 && len(l.IDKinds) == 1 && l.IDKinds[0].Value == kindString {
		idText += "，都是纯数字的字符串"
	} else if l.BadIDs > 0 {
		idText += fmt.Sprintf("，%d 个缺失、为空或不是纯数字", l.BadIDs)
	}
	if l.IDMaxLen > 0 {
		idText += fmt.Sprintf("；位数 %d～%d", l.IDMinLen, l.IDMaxLen)
	}
	verdict := "本包的 ListItems 报错：" + l.Problem
	switch {
	case l.OK && l.Complete:
		verdict = "本包的 ListItems 判这个列表：完整"
	case l.OK:
		verdict = "本包的 ListItems 判这个列表：不完整（" + l.NotComplete + "）"
	}
	w.finding(head+conclusion, meaning, pagesText(l.PageCounts), idText, verdict)
}

// pagesText 写每一页的 count 和它们是否一样。
func pagesText(list []int64) string {
	parts := make([]string, len(list))
	same, missing := true, 0
	for i, n := range list {
		if n < 0 {
			parts[i] = "（没给）"
			missing++
		} else {
			parts[i] = fmt.Sprint(n)
		}
		if n != list[0] {
			same = false
		}
	}
	s := fmt.Sprintf("共 %d 页，每页的 count：%s", len(list), strings.Join(parts, "、"))
	switch {
	case len(list) == 1:
	case missing > 0:
		s += fmt.Sprintf("（%d 页没给）", missing)
	case same:
		s += "（都一样）"
	default:
		s += "（不一样）"
	}
	return s
}

// ───────────────────────── 四、账号的身份标识 ─────────────────────────

func (w *reportWriter) identityFacts(cd *CookieDiagnosis) {
	id := cd.Facts.Identity
	w.heading("上游事实四：账号的身份标识（users/me 的 user_id）")
	var details []string
	empty := false
	for _, u := range id.Calls {
		details = append(details, u.Call+"："+userIDText(u))
		if u.Got && u.Length == 0 {
			empty = true
		}
	}
	switch {
	case len(id.Calls) == 0:
		w.finding("没有拿到账号信息的回复，答不了。", "")
	case empty:
		w.finding("回复里没有 user_id（或者是空的）。", "平台记不下网易身份；记下以后再遇到空的会拒绝。", details...)
	case id.Compared && !id.Same:
		w.finding("前后两次的 user_id 不一样。", "平台会把同一个账号当成换了人、拒绝保存凭据：不能拿 user_id 认身份。", details...)
	case id.Compared:
		w.finding("两次都有 user_id，前后相同（值不显示）。", "平台按它认网易身份（同一个本地账号换了人就拒绝），这个字段可用。", details...)
	default:
		w.finding("只拿到一次成功的回复，比较不了前后两次。", "", details...)
	}
}

func userIDText(u UserIDCheck) string {
	switch {
	case !u.Got:
		return "没拿到成功的回复"
	case u.Length == 0:
		return "user_id 的类型是" + u.Kind + "，取不到值"
	}
	s := fmt.Sprintf("%s，%d 个字", u.Kind, u.Length)
	if u.Digits {
		return s + "，全是数字"
	}
	return s + "，不全是数字"
}
