package netease

import (
	"encoding/json"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
)

// “核实上游事实”的几项（diagnose_facts.go）。假时钟的“现在”是 2026-11-20 16:00（北京时间）。

const (
	idD = "4668510487232153604"
	idE = "4668510487232153605"
	idF = "4668510487232153606"
	idG = "4668510487232153607"
	idH = "4668510487232153608"
)

// timedItem 是带各种时间字段的作品条目；times 里的值是 noField 时去掉那个字段。
func timedItem(id, name, status string, times map[string]any) map[string]any {
	it := map[string]any{
		"item_id": id, "item_name": name, "status": status, "price_type": "diamond", "price": 500,
		"online_time": nil, "item_real_status": 1, "weak_offline_reason": "说明SECRET文字",
	}
	for k, v := range times {
		if v == noField {
			delete(it, k)
		} else {
			it[k] = v
		}
	}
	return it
}

// 作品 B、C 的上架时间是数字的秒、文字的毫秒：原文不能进报告。
var (
	secsB   = time.Date(2025, 10, 1, 0, 0, 0, 0, time.UTC).Unix()
	millisC = strconv.FormatInt(time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC).UnixMilli(), 10)
)

// factsAccount：手机版 8 个作品，几种时间写法、几种状态都有；电脑版 2 个（一个和手机版同 ID）。
// 作品 A 在“上架时间”（10-01）之前的 09-15 有一笔订单（反证），11-10 上午、下午各两笔（拆开的时间窗用）。
func factsAccount() *fakeAccount {
	acct := standardAccount()
	acct.pe = []map[string]any{
		timedItem(idA, "作品名SECRET甲", "online", map[string]any{"online_time": "2026-10-01 10:00:00", "create_time": "2025-06-01 08:00:00",
			"apply_review_time": "2025-06-02 09:00:00", "repeat_apply_review_time": "2026-09-30 20:00:00", "appoint_online_time": ""}),
		timedItem(idB, "作品名SECRET乙", "online", map[string]any{"online_time": secsB, "create_time": "2025-09-01 10:00:00",
			"repeat_apply_review_time": "2026-03-01 10:00:00"}),
		timedItem(idC, "作品名SECRET丙", "offline", map[string]any{"online_time": millisC, "create_time": "CREATE-SECRET-C",
			"repeat_apply_review_time": "2026-01-01 08:00:00"}),
		timedItem(idD, "作品名SECRET丁", "reject", map[string]any{"online_time": "", "create_time": "2026-11-01 10:00:00"}),
		timedItem(idE, "作品名SECRET戊", "offline", map[string]any{"online_time": 0, "create_time": "2026-02-01 10:00:00"}),
		timedItem(idF, "作品名SECRET己", "init", map[string]any{"create_time": "2026-11-10 10:00:00", "appoint_online_time": "2026-12-01 10:00:00",
			"item_real_status": noField}),
		timedItem(idG, "作品名SECRET庚", "online", map[string]any{"online_time": "2026-11-01T10:00:00+08:00", "create_time": "2026-08-01 10:00:00"}),
		timedItem(idH, "作品名SECRET辛", "appoint_online", map[string]any{"online_time": "2026-12-25 10:00:00", "create_time": "2026-06-01 10:00:00"}),
	}
	acct.pc = []map[string]any{
		timedItem(idA, "作品名SECRET甲", "online", map[string]any{"online_time": "2026-10-05 10:00:00", "create_time": "2025-06-01 08:00:00"}),
		timedItem(idP, "作品名SECRET壬电脑版", "online", map[string]any{"online_time": "2026-09-01 10:00:00", "create_time": "2026-01-01 10:00:00"}),
	}
	acct.orders = map[string][]map[string]any{
		"pe/" + idA: {
			order(1, 100, nil, "2026-09-15T12:00:00+08:00"),
			order(2, 100, nil, "2026-11-10T09:00:00+08:00"),
			order(3, "200", "已退款", "2026-11-10T11:59:59+08:00"),
			order(4, 300, "", "2026-11-10T12:00:00+08:00"),
			order(5, 100, nil, "2026-11-10 15:00:00"),
		},
	}
	return acct
}

// factsSecrets 是 factsAccount 里另外不能进报告的原文（作品 ID、数字写的时间）。
func factsSecrets() []string {
	return []string{idD, idE, idF, idG, idH, strconv.FormatInt(secsB, 10), millisC, "ORDER-", "BUYER-"}
}

// requestsLabeled 是报告的请求明细里说明带着 label 的那些。
func requestsLabeled(r *DiagnoseReport, label string) []string {
	var out []string
	for _, q := range r.Requests {
		if strings.Contains(q.What, label) {
			out = append(out, q.What)
		}
	}
	return out
}

func TestDiagnoseListingTimes(t *testing.T) {
	var progress []string
	r, f, _ := diagnose(t, factsAccount(), DiagnoseOptions{ItemIDs: []string{idA}, Progress: func(n int, what string) {
		progress = append(progress, what)
	}})
	assertClean(t, r, factsSecrets()...)
	lf := r.Cookie.Facts.Listing
	if len(lf.Platforms) != 2 || lf.Platforms[0].Platform != "pe" || len(lf.Platforms[0].Rows) != 8 || len(lf.Platforms[1].Rows) != 2 {
		t.Fatalf("%+v", lf.Platforms)
	}
	pe := lf.Platforms[0]
	day := func(s string) ItemDay { return ItemDay{Day: s} }
	empty := ItemDay{Empty: true}
	want := []ListingRow{
		{N: 1, Status: `"online"`, RealStatus: "1", Online: day("2026-10-01"), Create: day("2025-06-01"), ApplyReview: day("2025-06-02"),
			RepeatReview: day("2026-09-30"), AppointOnline: empty, OnlineMinusCreate: 487, HasOnlineMinusCreate: true,
			OnlineMinusRepeat: 1, HasOnlineMinusRepeat: true},
		{N: 2, Status: `"online"`, RealStatus: "1", Online: day("2025-10-01"), Create: day("2025-09-01"), ApplyReview: empty,
			RepeatReview: day("2026-03-01"), AppointOnline: empty, OnlineMinusCreate: 30, HasOnlineMinusCreate: true,
			OnlineMinusRepeat: -151, HasOnlineMinusRepeat: true},
		{N: 3, Status: `"offline"`, RealStatus: "1", Online: day("2026-01-01"), Create: ItemDay{BadLen: 15}, ApplyReview: empty,
			RepeatReview: day("2026-01-01"), AppointOnline: empty, HasOnlineMinusRepeat: true},
		{N: 4, Status: `"reject"`, RealStatus: "1", Online: empty, Create: day("2026-11-01"), ApplyReview: empty, RepeatReview: empty, AppointOnline: empty},
		{N: 5, Status: `"offline"`, RealStatus: "1", Online: ItemDay{Zero: true}, Create: day("2026-02-01"), ApplyReview: empty, RepeatReview: empty, AppointOnline: empty},
		{N: 6, Status: `"init"`, RealStatus: "（缺失）", Online: empty, Create: day("2026-11-10"), ApplyReview: empty, RepeatReview: empty,
			AppointOnline: day("2026-12-01")},
		{N: 7, Status: `"online"`, RealStatus: "1", Online: day("2026-11-01"), Create: day("2026-08-01"), ApplyReview: empty, RepeatReview: empty,
			AppointOnline: empty, OnlineMinusCreate: 92, HasOnlineMinusCreate: true},
		{N: 8, Status: `"appoint_online"`, RealStatus: "1", Online: day("2026-12-25"), Create: day("2026-06-01"), ApplyReview: empty,
			RepeatReview: empty, AppointOnline: empty, OnlineMinusCreate: 207, HasOnlineMinusCreate: true},
	}
	for i, row := range pe.Rows {
		if row != want[i] {
			t.Errorf("手机版作品#%d：\n%+v\n应为\n%+v", i+1, row, want[i])
		}
	}
	if pe.BeforeRepeat != 1 || pe.SameAsRepeat != 1 || pe.AfterRepeat != 1 || pe.NotOnlineWithTime != 3 || pe.NotOnlineWithoutTime != 2 ||
		pe.ZeroOnline != 1 {
		t.Errorf("手机版的汇总：%+v", pe)
	}
	if !slices.Equal(pe.OnlineShapes, []ValueCount{{"####-##-## ##:##:##", 2}, {"数字（10 位）", 1}, {"#############", 1}, {`""`, 1},
		{"数字（1 位）", 1}, {"null", 1}, {"####-##-##T##:##:##+08:00", 1}}) {
		t.Errorf("online_time 的写法：%v", pe.OnlineShapes)
	}

	// 反证：符合条件的是手机版 A（相隔 487 天）、电脑版 P（243 天）、手机版 G（92 天），按相隔从长到短；电脑版的 A 和手机版同 ID，不重复查。
	// B、C 上架太久，H 的上架时间在将来，D、E、F 没有认得出的上架时间。
	if len(lf.Probes) != 3 || !strings.HasPrefix(lf.Rule, "online_time 在最近 120 天内") {
		t.Fatalf("%q %+v", lf.Rule, lf.Probes)
	}
	pa, pp, pg := lf.Probes[0], lf.Probes[1], lf.Probes[2]
	if pa.Item != "手机版作品#1" || pa.Segment != "pe" || pa.DaysAgo != 50 || pa.Gap != 487 || !pa.OK || pa.Count != 1 || pa.Window.Inside != 1 {
		t.Errorf("A：%+v", pa)
	}
	if pp.Item != "电脑版作品#2" || pp.Segment != "comp" || pp.Gap != 243 || !pp.OK || pp.Count != 0 {
		t.Errorf("P：%+v", pp)
	}
	if pg.Item != "手机版作品#7" || pg.Gap != 92 || pg.DaysAgo != 19 || !pg.OK || pg.Count != 0 {
		t.Errorf("G：%+v", pg)
	}
	// 请求明细和进度里用代号，不用作品 ID 的前后 4 位；查的是上架那天之前 30 天（09-01 00:00 到 09-30 23:59:59.999，北京时间）。
	probes := requestsLabeled(r, "上架之前 30 天")
	if !slices.Equal(probes, []string{"订单 pe 手机版作品#1（上架之前 30 天）", "订单 comp 电脑版作品#2（上架之前 30 天）", "订单 pe 手机版作品#7（上架之前 30 天）"}) {
		t.Errorf("请求明细：%q", probes)
	}
	if n := len(slices.DeleteFunc(slices.Clone(progress), func(s string) bool { return !strings.Contains(s, "上架之前") })); n != 3 {
		t.Errorf("进度：%q", progress)
	}
	var probeCall *platformCall
	for _, c := range f.allCalls() {
		if c.Path == "/items/categories/pe/"+idA+"/incomes/" && strings.Contains(c.Query, "begin_time=2026-08-31T16:00:00.000Z") {
			probeCall = &c
		}
	}
	if probeCall == nil || !strings.Contains(probeCall.Query, "end_time=2026-09-30T15:59:59.999Z") {
		t.Errorf("反证 A 的时段：%+v", probeCall)
	}
	if !hasMismatch(r, "有 1 个作品在 online_time 那天之前 30 天里有订单（发货时间在那段里的共 1 条）") ||
		!hasMismatch(r, "手机版有 1 个作品的 online_time 写成 0") {
		t.Errorf("不符：%v", r.Mismatches)
	}

	text := r.Text()
	for _, want := range []string{
		"、上游事实一：作品的上架时间（online_time）会不会变",
		"有 1 个作品在“上架时间”之前就有订单（发货时间在所查时段里的共 1 条）：online_time 不是首次上架的时间。",
		"· 手机版作品#1（pe 段，online_time 是 50 天前，online_time 减 create_time 487 天）：count=1，给了 1 条；发货时间：窗内 1 条、早于窗口 0 条、晚于窗口 0 条",
		"手机版（8 个作品）：online_time 和 repeat_apply_review_time 都认得出的 3 个里，online_time 早于后者 1 个、相同 1 个、晚于后者 1 个；status 不是 online 的 5 个里，online_time 有值 3 个、为空 2 个。",
		`· 手机版作品#1：status="online"，item_real_status=1；online_time 2026-10-01、create_time 2025-06-01、apply_review_time 2025-06-02、repeat_apply_review_time 2026-09-30、appoint_online_time 无；online_time 减 create_time 487 天，online_time 减 repeat_apply_review_time +1 天`,
		"· 手机版作品#3：status=\"offline\"，item_real_status=1；online_time 2026-01-01、create_time 格式不认识（15 个字）",
		"· 手机版作品#5：status=\"offline\"，item_real_status=1；online_time 写成 0、",
		"· 电脑版作品#2：status=\"online\"",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
	// 逐个列出的那一节里只有日期，没有作品 ID 的前后 4 位（不让代号和 ID 对上）。
	if section := listingSection(text); strings.Contains(section, "…") || strings.Contains(section, "4668") {
		t.Errorf("上架时间一节里出现了作品 ID：\n%s", section)
	}
}

// listingSection 是报告里“上游事实一”那一节（withoutListingSection 去掉的那些行）。
func listingSection(text string) string {
	var b strings.Builder
	in := false
	for _, line := range strings.SplitAfter(text, "\n") {
		if line != "" && line[0] != ' ' && line[0] != '\n' {
			in = strings.Contains(line, "、上游事实一：")
		}
		if in {
			b.WriteString(line)
		}
	}
	return b.String()
}

// 没有符合条件的作品（标准账号的作品都是一年前上架、创建时间认不出）：改挑上架时间最近的，最多 4 个。
func TestDiagnoseListingProbeFallback(t *testing.T) {
	r, _, _ := diagnose(t, standardAccount(), DiagnoseOptions{})
	assertClean(t, r)
	lf := r.Cookie.Facts.Listing
	if !strings.HasPrefix(lf.Rule, "没有 online_time 在最近 120 天内") || len(lf.Probes) != diagMaxFallbackProbes {
		t.Fatalf("%q %+v", lf.Rule, lf.Probes)
	}
	var items []string
	for _, p := range lf.Probes {
		items = append(items, p.Item)
		if !p.OK || p.Count != 0 || p.HasGap {
			t.Errorf("%+v", p)
		}
	}
	if !slices.Equal(items, []string{"手机版作品#1", "手机版作品#2", "手机版作品#3", "电脑版作品#2"}) {
		t.Errorf("%v", items)
	}
	if text := r.Text(); !strings.Contains(text, "这些作品在 online_time 之前都没有订单。") {
		t.Error(text)
	}
	if hasMismatch(r, "online_time 不是首次上架的时间") {
		t.Errorf("%v", r.Mismatches)
	}
}

// 网易不按时段筛订单：反证时返回的订单都在时段外，不能说成“上架之前没有订单”，也不算反证。
func TestDiagnoseListingProbeIgnoredWindow(t *testing.T) {
	acct := standardAccount()
	acct.filterBy = "none"
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	if p := r.Cookie.Facts.Listing.Probes[0]; p.Item != "手机版作品#1" || p.Returned != 3 || p.Window != (ShipWindow{After: 3}) {
		t.Fatalf("%+v", p)
	}
	if text := r.Text(); !strings.Contains(text, "没有发货时间在“上架时间”之前的订单；不过有 1 个作品的回复说有订单，给的却没有一条在所查时段里。") {
		t.Error(text)
	}
	if hasMismatch(r, "online_time 不是首次上架的时间") {
		t.Errorf("%v", r.Mismatches)
	}
	assertClean(t, r)
}

// 符合条件的作品很多：最多查 8 个，按创建到上架相隔从长到短。
func TestDiagnoseListingProbeLimit(t *testing.T) {
	acct := standardAccount()
	acct.pe = nil
	for i := range 10 {
		acct.pe = append(acct.pe, timedItem(fmt.Sprintf("46685104872321537%02d", i), "作品名SECRET", "online", map[string]any{
			"online_time": "2026-11-10 10:00:00", "create_time": bjtime.MustParse("2026-09-01").AddDays(-i).Start().Format("2006-01-02 15:04:05"),
		}))
	}
	r, _, _ := diagnose(t, acct, DiagnoseOptions{MaxRequests: 200})
	lf := r.Cookie.Facts.Listing
	if len(lf.Probes) != diagMaxListingProbes || len(requestsLabeled(r, "上架之前")) != diagMaxListingProbes {
		t.Fatalf("%+v", lf.Probes)
	}
	if lf.Probes[0].Item != "手机版作品#10" || lf.Probes[0].Gap != 79 || lf.Probes[7].Item != "手机版作品#3" {
		t.Errorf("%+v", lf.Probes)
	}
	assertClean(t, r)
}

func TestDiagnoseOrderReplyFacts(t *testing.T) {
	r, _, _ := diagnose(t, factsAccount(), DiagnoseOptions{ItemIDs: []string{idA}})
	assertClean(t, r, factsSecrets()...)
	oc := r.Cookie.Orders[0]
	st := oc.Reply
	if st == nil || !st.HasCount || st.Count != 4 || st.Returned != 4 || st.Distinct != 4 || st.EmptyIDs != 0 || st.DupIDs != 0 ||
		st.Window != (ShipWindow{Inside: 4}) || !st.HasGaps || st.HeadGap <= 0 || st.TailGap <= 0 || len(st.Rejects) != 0 || st.Truncated || st.Past {
		t.Fatalf("%+v", st)
	}
	if !st.HasPoint || st.PointMin != 100 || st.PointMax != 300 || st.PointNotInt != 0 ||
		!slices.Equal(st.IDKinds, []ValueCount{{kindString, 4}}) ||
		!slices.Equal(st.RefundStatuses, []ValueCount{{"null", 2}, {`"已退款"`, 1}, {`""`, 1}}) {
		t.Errorf("%+v", st)
	}
	// 拆开的时间窗：11-10 上午、下午各两笔（含 11:59:59 和 12:00:00 两笔压线的），整天四笔。
	sc := r.Cookie.Facts.Split
	if sc.Item != "4668…3601" || sc.Segment != "pe" || !sc.Compared || !sc.Consistent() || len(sc.Parts) != 3 {
		t.Fatalf("%+v", sc)
	}
	for i, n := range []int{2, 2, 4} {
		if p := sc.Parts[i]; p.Stats == nil || p.Stats.Count != int64(n) || p.Stats.Distinct != n || len(p.Stats.Rejects) != 0 || !p.Stats.Past {
			t.Errorf("%s：%+v", p.Name, p.Stats)
		}
	}
	if am := sc.Parts[0].Stats; am.HeadGap != 9*3600 || am.TailGap != 0 {
		t.Errorf("前半天的两端：%+v", am)
	}
	if split := requestsLabeled(r, "拆开的时间窗"); len(split) != 3 || !strings.HasPrefix(split[0], "订单 pe 作品 4668…3601") {
		t.Errorf("%q", split)
	}
	text := r.Text()
	for _, want := range []string{
		"、上游事实二：订单回复靠不靠得住",
		"作品 4668…3601（pe 段，最近 30 天）：count=4，给了 4 条，不重复的订单号 4 个，不重复的（订单号，付费类型）4 个。count 和条数相等，平台的核对能过。",
		"app_orderid 的类型：字符串×4；没有订单号的 0 条；重复的订单号 0 个（多出 0 条）",
		"point：最小 100，最大 300",
		`退款的订单还在列表里：refund_status="已退款" 1 条、"退款中" 0 条。`,
		"：整天 = 两半之和（count 4，两半 2 + 2；条数 4，两半 2 + 2），没有订单同时出现在两半里。",
		"前半天（00:00:00.000～11:59:59.999）：count=2，给了 2 条，不重复的订单号 2 个，不重复的（订单号，付费类型）2 个；发货时间：窗内 2 条、早于窗口 0 条、晚于窗口 0 条；起点到最早的发货时间 32400 秒，最晚的发货时间到终点 0 秒",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
	if hasMismatch(r, "核对规则对不上") || hasMismatch(r, "拆成前后两半") {
		t.Errorf("%v", r.Mismatches)
	}
}

// 订单回复里有没有订单号的、重复的（同一订单号、同一付费类型，发货时间又不一样）、不是整数的 point：按平台的核对规则会被判
// 没拿全。
func TestDiagnoseOrderReplyProblems(t *testing.T) {
	acct := factsAccount()
	noID := order(6, 100, nil, "2026-11-12T10:00:00+08:00")
	noID["app_orderid"] = ""
	missingID := order(7, 100, nil, "2026-11-12T11:00:00+08:00")
	delete(missingID, "app_orderid")
	numeric := order(8, 100, nil, "2026-11-12T13:00:00+08:00")
	numeric["app_orderid"] = json.Number("90000000000000000001")
	acct.orders["pe/"+idA] = append(acct.orders["pe/"+idA], noID, missingID, order(2, 100, nil, "2026-11-12T12:00:00+08:00"), numeric)
	r, _, _ := diagnose(t, acct, DiagnoseOptions{ItemIDs: []string{idA}})
	assertClean(t, r, append(factsSecrets(), "90000000000000000001")...)
	st := r.Cookie.Orders[0].Reply
	if st.Count != 8 || st.Returned != 8 || st.Distinct != 5 || st.EmptyIDs != 2 || st.DupIDs != 1 || st.DupRows != 1 ||
		!slices.Equal(st.IDKinds, []ValueCount{{kindString, 6}, {"（缺失）", 1}, {kindNumber, 1}}) ||
		st.Keys != 5 || st.KeyConflicts != 1 || st.PartConflicts != 0 || st.MixedIDs != 0 ||
		!slices.Equal(st.Rejects, []string{"有 2 条没有订单号", "有 1 个（订单号，付费类型）重复了、内容又不一样"}) {
		t.Fatalf("%+v", st)
	}
	if !hasMismatch(r, "作品 4668…3601 的订单（pe 段，最近 30 天）按平台拉流水的核对规则对不上：有 2 条没有订单号；有 1 个（订单号，付费类型）重复了、内容又不一样") {
		t.Errorf("%v", r.Mismatches)
	}
	if text := r.Text(); !strings.Contains(text, "平台会判这次没拿全：有 2 条没有订单号；有 1 个（订单号，付费类型）重复了、内容又不一样。") ||
		!strings.Contains(text, "没有订单号的 2 条；重复的订单号 1 个（多出 1 条），其中同一订单号有几种付费类型的（一笔订单用几种钻石付）0 个") {
		t.Error(text)
	}
}

// 混合支付（真机实测的形态）：同一订单号一行运营免费钻石、一行付费钻石，别的都相同，count 按行算。平台的核对能过：
// count、条数、不重复的（订单号，付费类型）三者相等，不重复的订单号少一个；没有并掉的行。
func TestDiagnoseMixedPaymentOrder(t *testing.T) {
	acct := factsAccount()
	free := order(9, 500, nil, "2026-11-12T12:00:00+08:00")
	free["point_type"] = "运营免费钻石"
	paid := order(9, 100, nil, "2026-11-12T12:00:00+08:00")
	acct.orders["pe/"+idA] = append(acct.orders["pe/"+idA], free, paid)
	r, _, _ := diagnose(t, acct, DiagnoseOptions{ItemIDs: []string{idA}})
	assertClean(t, r, factsSecrets()...)
	st := r.Cookie.Orders[0].Reply
	if st.Returned != st.Keys || st.Keys != st.Distinct+1 || st.DupIDs != 1 || st.MixedIDs != 1 || st.KeyConflicts != 0 ||
		st.PartConflicts != 0 || st.FoldedRows != 0 || len(st.Rejects) != 0 {
		t.Fatalf("%+v", st)
	}
	if text := r.Text(); !strings.Contains(text, "count 和条数相等，平台的核对能过。\n") ||
		!strings.Contains(text, "其中同一订单号有几种付费类型的（一笔订单用几种钻石付）1 个；同一（订单号，付费类型）内容相同的多出 0 行") {
		t.Error(text)
	}
}

// 真机实测的另一种形态：同一（订单号，付费类型）出了两行、内容相同（网易那边只有作品名不同），count 按行算。平台会并成
// 一条，核对能过（拿条数和 count 比）；改之前判成"重复的顶替了没给的"。
func TestDiagnoseRepeatedOrderRows(t *testing.T) {
	acct := factsAccount()
	acct.orders["pe/"+idA] = append(acct.orders["pe/"+idA], order(9, 100, nil, "2026-11-12T12:00:00+08:00"),
		order(9, 100, nil, "2026-11-12T12:00:00+08:00"))
	r, _, _ := diagnose(t, acct, DiagnoseOptions{ItemIDs: []string{idA}})
	assertClean(t, r, factsSecrets()...)
	st := r.Cookie.Orders[0].Reply
	if st.Count != int64(st.Returned) || st.Returned != st.Keys+1 || st.FoldedRows != 1 || st.KeyConflicts != 0 || len(st.Rejects) != 0 {
		t.Fatalf("%+v", st)
	}
	if hasMismatch(r, "核对规则对不上") {
		t.Errorf("%v", r.Mismatches)
	}
	if text := r.Text(); !strings.Contains(text, "count 和条数相等，平台的核对能过。同一（订单号，付费类型）内容相同的重复行多出 1 行，平台会并成一条。") ||
		!strings.Contains(text, "同一（订单号，付费类型）内容相同的多出 1 行") {
		t.Error(text)
	}
}

// 网易只按日期筛（不看时刻）：两半各给了整天的订单，拆开重拉会重复。
func TestDiagnoseWindowSplitByDateOnly(t *testing.T) {
	acct := factsAccount()
	acct.filterBy = "day"
	r, _, _ := diagnose(t, acct, DiagnoseOptions{ItemIDs: []string{idA}})
	assertClean(t, r, factsSecrets()...)
	sc := r.Cookie.Facts.Split
	if !sc.Compared || sc.Consistent() || sc.InBoth != 4 || sc.OnlyInWhole != 0 || sc.OnlyInHalves != 0 {
		t.Fatalf("%+v", sc)
	}
	if am := sc.Parts[0].Stats; am.Count != 4 || am.Window != (ShipWindow{Inside: 2, After: 2}) || !slices.Equal(am.Rejects, []string{"有 2 条发货时间不在所查的时段里"}) {
		t.Errorf("%+v", am)
	}
	if !hasMismatch(r, "把一天拆成前后两半取订单，和整天取的对不上") || !hasMismatch(r, "拆开的时间窗（前半天）的订单回复按平台拉流水的核对规则对不上：有 2 条发货时间不在所查的时段里") {
		t.Errorf("%v", r.Mismatches)
	}
	if text := r.Text(); !strings.Contains(text, "：对不上（count 4，两半 4 + 4；条数 4，两半 4 + 4）。") ||
		!strings.Contains(text, "同时出现在两半里的订单 4 笔") {
		t.Error(text)
	}
}

// 没有订单时，拆开的时间窗和订单回复都说清楚答不了；不发拆开的请求。
func TestDiagnoseFactsWithoutOrders(t *testing.T) {
	acct := standardAccount()
	acct.orders = nil
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	if sc := r.Cookie.Facts.Split; sc.Skipped == "" || len(sc.Parts) != 0 || len(requestsLabeled(r, "拆开的时间窗")) != 0 {
		t.Fatalf("%+v", sc)
	}
	if text := r.Text(); !strings.Contains(text, "订单一节没有拿到有订单的回复，订单号、总数这几项答不了。") ||
		!strings.Contains(text, "拆开的时间窗：订单一节里没有拿到订单的作品，没法拆。") {
		t.Error(text)
	}
	assertClean(t, r)
}

func TestOrderReplyJudge(t *testing.T) {
	for _, tc := range []struct {
		st        OrderReplyStats
		rejects   []string
		truncated bool
	}{
		{OrderReplyStats{HasCount: true, Count: 3, Returned: 3, Keys: 3}, nil, false},
		{OrderReplyStats{Returned: 1, Keys: 1}, []string{"没给总数（或者不是不小于 0 的整数）"}, false},
		{OrderReplyStats{HasCount: true, Count: 3, Returned: 3, Keys: 2, FoldedRows: 1}, nil, false}, // 内容相同的重复行并成一条，条数和 count 相等
		{OrderReplyStats{HasCount: true, Count: 0, Returned: 1, Keys: 1}, []string{"总数是 0 却给了 1 条"}, false},
		{OrderReplyStats{HasCount: true, Count: 2, Returned: 3, Keys: 3, Past: true}, []string{"总数 2，却给了 3 条（时段整个在过去）"}, false},
		{OrderReplyStats{HasCount: true, Count: 2, Returned: 3, Keys: 2, FoldedRows: 1, Past: true}, []string{"总数 2，却给了 3 条（时段整个在过去）"}, false},
		{OrderReplyStats{HasCount: true, Count: 2, Returned: 3, Keys: 3}, nil, false}, // 含当前时刻：两次请求之间有了新订单
		{OrderReplyStats{HasCount: true, Count: 5, Returned: 3, Keys: 3}, nil, true},
		{OrderReplyStats{HasCount: true, Count: 5}, []string{"总数 5，却一条也没有给"}, false},
		{OrderReplyStats{HasCount: true, Count: 2, Returned: 2, Keys: 2, Window: ShipWindow{Inside: 1, Before: 1}, PaidUndated: 1, PaidBadPoint: 1},
			[]string{"有 1 条发货时间不在所查的时段里", "有 1 条付费订单的发货时间认不出", "有 1 条付费订单的 point 不是整数、是负数或超过上限"}, false},
		{OrderReplyStats{HasCount: true, Count: 2, Returned: 2, Keys: 2, KeyConflicts: 1, PartConflicts: 1},
			[]string{"有 1 个（订单号，付费类型）重复了、内容又不一样", "有 1 个订单号的不同付费类型之间北京日期或退款不一致"}, false},
	} {
		st := tc.st
		st.judge()
		if !slices.Equal(st.Rejects, tc.rejects) || st.Truncated != tc.truncated {
			t.Errorf("%+v → %q %v", tc.st, st.Rejects, st.Truncated)
		}
	}
}

// 作品列表的总数：翻页途中 count 变了（本包判不完整），电脑版有一个 item_id 是数字。
func TestDiagnoseListTotals(t *testing.T) {
	acct := standardAccount()
	acct.pageCap = 2
	acct.countStep = 1
	acct.pc[1]["item_id"] = json.Number(idP)
	r, _, _ := diagnose(t, acct, DiagnoseOptions{})
	assertClean(t, r)
	pe, pc := r.Cookie.PE, r.Cookie.PC
	if !pe.OK || pe.Complete || pe.NotComplete != "翻页途中网易给的作品总数变了（3 → 4）" || !slices.Equal(pe.PageCounts, []int64{3, 4, 4}) ||
		pe.Rows != 3 || pe.Distinct != 3 || pe.IDMinLen != 19 || pe.IDMaxLen != 19 {
		t.Fatalf("手机版：%+v", pe)
	}
	if !pc.OK || !pc.Complete || !slices.Equal(pc.PageCounts, []int64{2}) || pc.Rows != 2 ||
		!slices.Equal(pc.IDKinds, []ValueCount{{kindString, 1}, {kindNumber, 1}}) {
		t.Fatalf("电脑版：%+v", pc)
	}
	if !hasMismatch(r, "作品列表（pe 段）本包的 ListItems 判为不完整：翻页途中网易给的作品总数变了（3 → 4）") || hasMismatch(r, "作品列表（comp 段）本包的 ListItems 判为不完整") {
		t.Errorf("%v", r.Mismatches)
	}
	text := r.Text()
	for _, want := range []string{
		"、上游事实三：作品列表的总数（count）是什么",
		"手机版（pe 段）：第一页的 count=3，item 一共 3 条，不重复的 item_id 3 个，三者相等。",
		"共 3 页，每页的 count：3、4、4（不一样）",
		"本包的 ListItems 判这个列表：不完整（翻页途中网易给的作品总数变了（3 → 4））",
		"item_id 的类型：字符串×3，都是纯数字的字符串；位数 19～19",
		"电脑版（comp 段）：第一页的 count=2，item 一共 2 条，不重复的 item_id 2 个，三者相等。",
		"item_id 的类型：字符串×1、数字×1；位数 19～19",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
}

func TestDiagnoseIdentity(t *testing.T) {
	// 标准账号：两次都是同一个字符串
	r, _, _ := diagnose(t, standardAccount(), DiagnoseOptions{})
	id := r.Cookie.Facts.Identity
	want := UserIDCheck{Got: true, Kind: kindString, Length: len(testUserID), Digits: true}
	if len(id.Calls) != 2 || !id.Compared || !id.Same || id.Calls[0].Call != "带全部 Cookie" || id.Calls[1].Call != "只带 NTES_SESS" {
		t.Fatalf("%+v", id)
	}
	for _, c := range id.Calls {
		if c.Got != want.Got || c.Kind != want.Kind || c.Length != want.Length || c.Digits != want.Digits {
			t.Errorf("%+v", c)
		}
	}
	if text := r.Text(); !strings.Contains(text, "两次都有 user_id，前后相同（值不显示）。") || !strings.Contains(text, "带全部 Cookie：字符串，11 个字，全是数字") {
		t.Error(text)
	}
	assertClean(t, r)

	// 第二次换了值：列为不符
	acct := standardAccount()
	acct.userIDSess = "20876543299"
	r, _, _ = diagnose(t, acct, DiagnoseOptions{})
	if id := r.Cookie.Facts.Identity; !id.Compared || id.Same || !hasMismatch(r, "前后两次账号信息的 user_id 不一样") {
		t.Fatalf("%+v %v", id, r.Mismatches)
	}
	assertClean(t, r, "20876543299")

	// 数字写的：照样认（和本包 UserInfo 一样取原文）
	acct = standardAccount()
	acct.userID = json.Number(testUserID)
	r, _, _ = diagnose(t, acct, DiagnoseOptions{})
	if id := r.Cookie.Facts.Identity; !id.Same || id.Calls[0].Kind != kindNumber || !id.Calls[0].Digits {
		t.Fatalf("%+v", id)
	}
	assertClean(t, r)

	// 没有这个字段
	acct = standardAccount()
	acct.userID = noField
	r, _, _ = diagnose(t, acct, DiagnoseOptions{})
	if id := r.Cookie.Facts.Identity; id.Calls[0].Kind != "（缺失）" || id.Calls[0].Length != 0 || !hasMismatch(r, "回复里没有 user_id") {
		t.Fatalf("%+v %v", id, r.Mismatches)
	}
	if !strings.Contains(r.Text(), "回复里没有 user_id（或者是空的）。") {
		t.Error(r.Text())
	}

	// 只带 NTES_SESS 不认：只有一次成功的回复，比较不了
	acct = standardAccount()
	acct.sessOnlyOK = false
	r, _, _ = diagnose(t, acct, DiagnoseOptions{})
	if id := r.Cookie.Facts.Identity; id.Compared || len(id.Calls) != 2 || id.Calls[1].Got {
		t.Fatalf("%+v", id)
	}
	if !strings.Contains(r.Text(), "只拿到一次成功的回复，比较不了前后两次。") {
		t.Error(r.Text())
	}
}

func TestParseItemTime(t *testing.T) {
	bj := func(s string) time.Time {
		v, err := time.ParseInLocation("2006-01-02 15:04:05", s, bjtime.Zone)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	for in, want := range map[string]time.Time{
		"2026-10-01 10:00:00":       bj("2026-10-01 10:00:00"),
		"2026-10-01T10:00:00+08:00": bj("2026-10-01 10:00:00"),
		"2026-10-01T02:00:00Z":      bj("2026-10-01 10:00:00"),
		"2026-10-01":                bj("2026-10-01 00:00:00"),
		"1759284000":                bj("2025-10-01 10:00:00"),
		"1759284000000":             bj("2025-10-01 10:00:00"),
	} {
		if got, ok := parseItemTime(in); !ok || !got.Equal(want) {
			t.Errorf("%s → %v %v", in, got, ok)
		}
	}
	for _, in := range []string{"20261001", "123", "17592840001", "abc", "1999-12-31 23:00:00", "2100-01-01 08:00:00"} {
		if _, ok := parseItemTime(in); ok {
			t.Errorf("%s 不该认", in)
		}
	}
}

func TestPickSplitDay(t *testing.T) {
	at := func(s string) time.Time {
		v, _ := time.ParseInLocation("2006-01-02 15:04", s, bjtime.Zone)
		return v
	}
	today := bjtime.Day("2026-11-20")
	cases := []struct {
		times []string
		want  bjtime.Day
	}{
		// 上下午都有的优先于订单多的
		{[]string{"2026-11-10 09:00", "2026-11-10 13:00", "2026-11-11 09:00", "2026-11-11 10:00", "2026-11-11 11:00"}, "2026-11-10"},
		// 都只有半天的：挑订单多的，一样多挑近的
		{[]string{"2026-11-10 09:00", "2026-11-11 13:00"}, "2026-11-11"},
		{[]string{"2026-11-10 09:00", "2026-11-10 10:00", "2026-11-11 13:00"}, "2026-11-10"},
		// 今天的订单还在增加：别的日子优先
		{[]string{"2026-11-20 09:00", "2026-11-20 13:00", "2026-11-19 09:00"}, "2026-11-19"},
		{[]string{"2026-11-20 09:00"}, "2026-11-20"},
	}
	for _, tc := range cases {
		var times []time.Time
		for _, s := range tc.times {
			times = append(times, at(s))
		}
		if got := pickSplitDay(times, today); got != tc.want {
			t.Errorf("%v → %s，应为 %s", tc.times, got, tc.want)
		}
	}
}

// 新加的几项也不让敏感原文进报告：作品名、作品 ID、订单号、买家编号、具体时刻、user_id 都带着标记放进回复里。
func TestDiagnoseFactsLeakNothing(t *testing.T) {
	acct := factsAccount()
	acct.userIDSess = "USER-SECRET-2"
	for _, o := range acct.orders["pe/"+idA] {
		o["remark"] = "备注SECRET"
	}
	var progress []string
	r, _, _ := diagnose(t, acct, DiagnoseOptions{ItemIDs: []string{idA}, Progress: func(_ int, what string) { progress = append(progress, what) }})
	assertClean(t, r, factsSecrets()...)
	all := strings.Join(progress, "\n")
	for _, s := range append(factsSecrets(), "SECRET", idA, idP, "begin_time", "2026-") {
		if strings.Contains(all, s) {
			t.Errorf("进度里出现了 %q：\n%s", s, all)
		}
	}
	// 报告里出现的日期都只到日，而且只在“上游事实一”那一节。
	text := r.Text()
	for _, m := range regexp.MustCompile(`\d{4}-\d{2}-\d{2}.{0,3}`).FindAllString(listingSection(text), -1) {
		if strings.ContainsAny(m[10:], "0123456789:T") {
			t.Errorf("日期后面带了时刻：%q", m)
		}
	}
}
