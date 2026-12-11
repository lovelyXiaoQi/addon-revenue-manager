package main

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"arris/internal/bjtime"
	"arris/internal/netease"
)

// ───────────────────────── 收益预估的核实（--incomes）─────────────────────────
//
// 给"收益预估"取真实数据（各节标题里的 V1–V10 是核实项的编号）：读网易的结算单列表，再按参考实现 MDM（MCDevManager，
// 见 NOTICE）的模型用订单接口的钻石算一遍，看和官方的结算单差多少，并反推实际生态费率。
// 只发 GET；不读结算单详情 incomes/{id}（回复里有银行卡号、真实姓名），不申请结算 incomes/apply（写操作）。
//
// 这份报告含收益金额（负责人自己的账号、存在本机、只给主会话看）。结算单的 _id、像银行卡、姓名、手机、邮箱的键不写值；
// users/me 只取 pay_type、income、unextract_income、cur_month_incentive_fund 四个键；订单号、买家、作品名不写，作品 ID
// 只留前后 4 位。钱用 big.Rat 算，写出来时四舍五入到分。

const (
	incomesDefaultMonths   = 2
	incomesMaxMonths       = 4
	incomesDefaultItems    = 100
	incomesMaxItems        = 200
	incomesDefaultRequests = 300
	incomesMaxRequests     = 600
)

// incomesOptions 是 --incomes 的参数。
type incomesOptions struct {
	months int // --incomes-months：算最近几个已有结算单的月份
	items  int // --incomes-items：最多算几件作品
}

// settlementKeys 是结算单里照写原值的键（按这个顺序写）。
var settlementKeys = []string{"data_month", "platform", "status", "type", "op_time", "income", "tax", "play_plan_income", "incentive_income",
	"available_income", "total_diamond", "adjust_diamond", "tech_service_fee", "total_usage_price"}

// incomesSensitiveKey 认出编号和个人信息一类的键：只写键名，不写值。
var incomesSensitiveKey = regexp.MustCompile(`(?i)(^_id$|bank|card|name|mobile|phone|mail|urs|qq|province|city|provider|address|idcard|id_no|account)`)

func (a *app) incomes(ctx context.Context, in *input, opt incomesOptions, maxRequests int, dataDir string) int {
	client, pacer := a.pacedClient(maxRequests)
	r := &incomesRun{a: a, c: client, s: in.session, pacer: pacer, red: newRedactor(), opt: opt}
	text := r.report(ctx, in.describe)
	code := a.saveReport(text, dataDir, "incomes")
	a.keepSession(in, dataDir)
	return code
}

// incomesRun 是一次 --incomes。
type incomesRun struct {
	a     *app
	c     *netease.Client
	s     *netease.Session
	pacer *pacedTransport
	red   *redactor
	opt   incomesOptions

	pe       []settlement // 手机版的结算单
	months   []*monthResult
	payType  string
	incentiv []string // 激励金明细里出现过的 month
}

// settlement 是一张结算单（原文）和认出来的月份。
type settlement struct {
	row         map[string]json.RawMessage
	month       string // data_month 原文
	year, mon   int
	monthParsed bool
}

func (r *incomesRun) errText(err error) string { return probeErrText(err, r.pacer, r.red) }

func (r *incomesRun) report(ctx context.Context, input string) string {
	w := &textWriter{}
	w.line(0, "输入："+input)
	w.line(0, "只读：只发 GET。不读结算单详情（incomes/{id}，回复里有银行卡号、真实姓名），不申请结算（incomes/apply）。"+
		"结算单的 _id、像银行卡、姓名、手机、邮箱的键不写值；订单号、买家、作品名不写，作品 ID 只留前后 4 位。钱用分数精确算，写出来时四舍五入到分。")
	for _, section := range []func(context.Context, *textWriter){r.settlements, r.accountType, r.incentives, r.goods, r.overview, r.model} {
		section(ctx, w)
		w.blank()
	}
	r.conclusions(w)
	w.blank()
	if r.pacer.hit {
		w.line(0, fmt.Sprintf("请求数到了上限（%d 个），到上限之后的请求都没发；可以用 --max-requests 放大（最多 %d）。", r.pacer.max, incomesMaxRequests))
	}
	w.line(0, fmt.Sprintf("请求：一共 %d 个，全是 GET（相邻两个至少隔 1 秒）。", r.pacer.count()))
	scrubbed, n, checked := r.red.scrub(w.String())
	if n > 0 {
		scrubbed += fmt.Sprintf("脱敏复查：在报告里发现 %d 处疑似敏感内容（检查了 %d 个原文），已经替换成 ***。这说明工具本身有缺陷，请告诉开发方。\n", n, checked)
	} else {
		scrubbed += fmt.Sprintf("脱敏复查：检查了 %d 个原文（订单号、作品名、作品 ID、结算单编号、个人信息等），报告里一处也没有出现。\n", checked)
	}
	return scrubbed
}

// fetchSlash 先试不带尾斜杠的写法；回 3xx 时再试带尾斜杠的，how 写明哪种通。
func (r *incomesRun) fetchSlash(fetch func(slash bool) (json.RawMessage, error)) (data json.RawMessage, how string, err error) {
	data, err = fetch(false)
	if err == nil {
		return data, "不带尾斜杠", nil
	}
	var ae *netease.APIError
	if !errors.As(err, &ae) || ae.HTTPStatus < 300 || ae.HTTPStatus > 399 {
		return nil, "", err
	}
	first := r.errText(err)
	data, err = fetch(true)
	if err != nil {
		return nil, "", fmt.Errorf("不带尾斜杠：%s；带尾斜杠：%w", first, err)
	}
	return data, "带尾斜杠（不带的：" + first + "）", nil
}

// value 写一个取值的原文（一行 JSON），放行（复查时不当原文换掉）。
func (r *incomesRun) value(raw json.RawMessage) string {
	if len(bytes.TrimSpace(raw)) == 0 {
		return "-"
	}
	s := canonical(raw)
	if jsonType(raw) == "字符串" {
		var str string
		_ = json.Unmarshal(raw, &str)
		r.red.show(str)
	} else {
		r.red.show(s)
	}
	return r.red.show(s)
}

// num 写一个整数，放行它的数字（订单的钻石数进了复查的原文表，写进报告的合计、差值可能和它一样）。
func (r *incomesRun) num(v int64) string {
	abs := v
	if abs < 0 {
		abs = -abs
	}
	r.red.show(strconv.FormatInt(abs, 10))
	return strconv.FormatInt(v, 10)
}

// signed 同 num，正数带 +。
func (r *incomesRun) signed(v int64) string {
	if v >= 0 {
		return "+" + r.num(v)
	}
	return r.num(v)
}

// ───── 一、结算单列表（V1）─────

func (r *incomesRun) settlements(ctx context.Context, w *textWriter) {
	w.line(0, "一、结算单列表（V1；GET incomes?platform=pe|pc&start=0&span=1000）")
	for _, p := range []string{"pe", "pc"} {
		label := map[string]string{"pe": "手机版（platform=pe）", "pc": "电脑版（platform=pc）"}[p]
		fmt.Fprintf(r.a.stderr, "  读取%s的结算单……\n", label)
		data, how, err := r.fetchSlash(func(slash bool) (json.RawMessage, error) { return r.c.IncomesRaw(ctx, r.s, p, slash) })
		if err != nil {
			w.line(1, label+"：没拿到（"+r.errTextOf(err)+"）。")
			continue
		}
		obj, ok := jsonObject(data)
		if !ok {
			w.line(1, label+"："+how+"；data 是"+jsonType(data)+"，认不出。")
			continue
		}
		var rows []json.RawMessage
		if raw, has := obj["incomes"]; has && jsonType(raw) == "数组" {
			_ = json.Unmarshal(raw, &rows)
		}
		var list []settlement
		for _, raw := range rows {
			row, ok := jsonObject(raw)
			if !ok {
				continue
			}
			for k, v := range row {
				if incomesSensitiveKey.MatchString(k) {
					r.red.walk(v, "", 0)
				}
			}
			st := settlement{row: row, month: plain(row["data_month"])}
			st.year, st.mon, st.monthParsed = parseDataMonth(st.month)
			list = append(list, st)
		}
		months := []string{}
		for _, st := range list {
			if st.monthParsed {
				months = append(months, fmt.Sprintf("%04d-%02d", st.year, st.mon))
			}
		}
		slices.Sort(months)
		span := "没有认得出的 data_month"
		if len(months) > 0 {
			span = "最早 " + months[0] + "，最晚 " + months[len(months)-1]
		}
		var top []string
		for _, k := range sortedKeys(keysOf(obj)) {
			top = append(top, k+"（"+jsonType(obj[k])+"）")
		}
		w.line(1, fmt.Sprintf("%s：%s；data 的键：%s；count %s，给了 %d 张；%s。", label, how, listOr(top), r.value(obj["count"]), len(list), span))
		others := map[string]string{}
		for _, st := range list {
			w.line(2, r.settlementLine(st.row))
			for k, v := range st.row {
				if !slices.Contains(settlementKeys, k) && k != "available_detail" {
					if incomesSensitiveKey.MatchString(k) {
						others[k] = "只写键名"
					} else {
						others[k] = jsonType(v)
					}
				}
			}
		}
		if len(others) > 0 {
			var parts []string
			for _, k := range sortedKeys(keysOfStrings(others)) {
				parts = append(parts, k+"（"+others[k]+"）")
			}
			w.line(2, "别的键："+strings.Join(parts, "、"))
		}
		if p == "pe" {
			r.pe = list
		}
	}
}

func (r *incomesRun) errTextOf(err error) string {
	var ae *netease.APIError
	if errors.As(err, &ae) || errors.Is(err, errBudget) {
		return r.errText(err)
	}
	return err.Error()
}

// settlementLine 写一张结算单：照写的键的原值，available_detail 的形状。
func (r *incomesRun) settlementLine(row map[string]json.RawMessage) string {
	var parts []string
	for _, k := range settlementKeys {
		parts = append(parts, k+" "+r.value(row[k]))
	}
	if raw, has := row["available_detail"]; has {
		parts = append(parts, "available_detail "+elementsShape(raw))
	}
	return strings.Join(parts, " | ")
}

func keysOfStrings(m map[string]string) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

var dataMonthRe = regexp.MustCompile(`^(\d{4})-?(\d{1,2})$`)

// parseDataMonth 认 data_month 的写法："2026-10"、"202610"、"2026-1"。
func parseDataMonth(s string) (year, month int, ok bool) {
	m := dataMonthRe.FindStringSubmatch(strings.TrimSpace(s))
	if m == nil {
		return 0, 0, false
	}
	year, _ = strconv.Atoi(m[1])
	month, _ = strconv.Atoi(m[2])
	return year, month, month >= 1 && month <= 12
}

// ───── 二、账号类型（V7）─────

var incomesMeKeys = []string{"pay_type", "income", "unextract_income", "cur_month_incentive_fund"}

func (r *incomesRun) accountType(ctx context.Context, w *textWriter) {
	w.line(0, "二、账号类型（V7；GET users/me，只取 pay_type、income、unextract_income、cur_month_incentive_fund，别的键不写）")
	fmt.Fprintln(r.a.stderr, "  读取账号信息……")
	data, err := r.c.UserInfoRaw(ctx, r.s)
	if err != nil {
		w.line(1, "没拿到："+r.errText(err)+"。")
		return
	}
	r.red.walk(data, "", 0)
	obj, ok := jsonObject(data)
	if !ok {
		w.line(1, "data 不是对象。")
		return
	}
	var parts []string
	for _, k := range incomesMeKeys {
		raw, has := obj[k]
		if !has {
			parts = append(parts, k+" 没有这个字段")
			continue
		}
		parts = append(parts, fmt.Sprintf("%s（%s）%s", k, jsonType(raw), r.value(raw)))
	}
	r.payType = plain(obj["pay_type"])
	w.line(1, strings.Join(parts, "；"))
}

// ───── 三、激励金明细（V5）─────

var incentiveKeys = []string{"month", "source", "status", "incentive_count", "update_time"}

func (r *incomesRun) incentives(ctx context.Context, w *textWriter) {
	w.line(0, "三、激励金明细（V5；GET incentive_fund/detail?platform=pe&start=0&span=1000）")
	fmt.Fprintln(r.a.stderr, "  读取激励金明细……")
	data, how, err := r.fetchSlash(func(slash bool) (json.RawMessage, error) { return r.c.IncentiveFundRaw(ctx, r.s, "pe", slash) })
	if err != nil {
		w.line(1, "没拿到（"+r.errTextOf(err)+"）。")
		return
	}
	obj, ok := jsonObject(data)
	if !ok {
		w.line(1, how+"；data 是"+jsonType(data)+"，认不出。")
		return
	}
	var rows []json.RawMessage
	listKey := "incentive_details"
	if raw, has := obj[listKey]; has && jsonType(raw) == "数组" {
		_ = json.Unmarshal(raw, &rows)
	}
	var top []string
	for _, k := range sortedKeys(keysOf(obj)) {
		top = append(top, k+"（"+jsonType(obj[k])+"）")
	}
	w.line(1, fmt.Sprintf("%s；data 的键：%s；count %s，%s %d 条。", how, listOr(top), r.value(obj["count"]), listKey, len(rows)))
	others := map[string]string{}
	for _, raw := range rows {
		row, ok := jsonObject(raw)
		if !ok {
			continue
		}
		var parts []string
		for _, k := range incentiveKeys {
			parts = append(parts, k+" "+r.value(row[k]))
		}
		w.line(2, strings.Join(parts, " | "))
		if m := plain(row["month"]); m != "?" {
			r.incentiv = append(r.incentiv, m)
		}
		for k, v := range row {
			if !slices.Contains(incentiveKeys, k) {
				r.red.walk(v, "", 0)
				others[k] = jsonType(v)
			}
		}
	}
	if len(others) > 0 {
		var parts []string
		for _, k := range sortedKeys(keysOfStrings(others)) {
			parts = append(parts, k+"（"+others[k]+"）")
		}
		w.line(2, "别的键（只写键名和类型）："+strings.Join(parts, "、"))
	}
}

// ───── 四、商品化模组（V10）─────

func (r *incomesRun) goods(ctx context.Context, w *textWriter) {
	w.line(0, "四、商品化模组（V10；GET goods/pe/summary）")
	fmt.Fprintln(r.a.stderr, "  读取商品化模组……")
	data, how, err := r.fetchSlash(func(slash bool) (json.RawMessage, error) { return r.c.GoodsSummaryRaw(ctx, r.s, slash) })
	if err != nil {
		w.line(1, "没拿到（"+r.errTextOf(err)+"）。")
		return
	}
	r.red.walk(data, "", 0)
	obj, ok := jsonObject(data)
	if !ok {
		w.line(1, how+"；data 是"+jsonType(data)+"。")
		return
	}
	var top []string
	for _, k := range sortedKeys(keysOf(obj)) {
		top = append(top, k+"（"+jsonType(obj[k])+"）")
	}
	w.line(1, fmt.Sprintf("%s；data 的键：%s；count %s。", how, listOr(top), r.value(obj["count"])))
}

// ───── 五、数据分析概览（V9）─────

var overviewKeys = []string{"this_month_diamond", "last_month_diamond", "yesterday_diamond"}

func (r *incomesRun) overview(ctx context.Context, w *textWriter) {
	w.line(0, "五、数据分析概览（V9；GET data_analysis/overview）")
	fmt.Fprintln(r.a.stderr, "  读取数据分析概览……")
	data, how, err := r.fetchSlash(func(slash bool) (json.RawMessage, error) { return r.c.OverviewRaw(ctx, r.s, slash) })
	if err != nil {
		w.line(1, "没拿到（"+r.errTextOf(err)+"）。")
		return
	}
	obj, ok := jsonObject(data)
	if !ok {
		w.line(1, how+"；data 是"+jsonType(data)+"。")
		return
	}
	var top []string
	for _, k := range sortedKeys(keysOf(obj)) {
		top = append(top, k+"（"+jsonType(obj[k])+"）")
	}
	w.line(1, fmt.Sprintf("%s；键（%d 个）：%s", how, len(obj), listOr(top)))
	var parts []string
	for _, k := range overviewKeys {
		parts = append(parts, k+" "+r.value(obj[k]))
	}
	w.line(1, strings.Join(parts, "；"))
}

// ───── 六、按模型算（V2、V3、V4）─────

// monthResult 是一个月份的计算结果（给结论用）。
type monthResult struct {
	label     string
	st        settlement
	complete  bool
	net       int64
	gross     int64
	free      int64
	closest   string
	closestOK bool
	model     modelResult
	income    *big.Rat // 结算单的 income；没有或认不出时 nil
	diffT     *big.Rat // 模型税前 − income
	rates     [3]*big.Rat
	incentive *big.Rat // 结算单的 incentive_income
}

// itemTally 是一件作品一个月份的订单合计。
type itemTally struct {
	id        string
	net       int64 // 付费钻石，扣掉退款中、已退款的
	gross     int64 // 付费钻石，含退款的
	free      int64 // 运营免费钻石
	others    map[string]int64
	complete  bool
	conflicts int
}

func (r *incomesRun) model(ctx context.Context, w *textWriter) {
	w.line(0, "六、按模型算（V2、V3、V4：订单接口的钻石按 MDM 的公式算一遍，和结算单比；只算手机版）")
	w.line(1, "假设：结算单的 data_month 是 M 月，就对应平台的\"M 月期\"（上月结算日的次日到本月结算日，结算日 = 当月天数 − 9，北京日期，含两端）。")
	var months []settlement
	seen := map[string]bool{}
	for _, st := range r.pe {
		key := fmt.Sprintf("%04d-%02d", st.year, st.mon)
		if st.monthParsed && !seen[key] {
			seen[key] = true
			months = append(months, st)
		}
	}
	slices.SortFunc(months, func(a, b settlement) int { return cmp.Or(cmp.Compare(b.year, a.year), cmp.Compare(b.mon, a.mon)) })
	if len(months) == 0 {
		w.line(1, "手机版没有认得出月份的结算单，这一节没算。")
		return
	}
	months = months[:min(len(months), r.opt.months)]

	fmt.Fprintln(r.a.stderr, "  读取手机版的作品列表……")
	list, err := r.c.ItemListRaw(ctx, r.s, netease.PlatformPE)
	if err != nil {
		w.line(1, "手机版的作品列表没拿到："+r.errText(err)+"。这一节没算。")
		return
	}
	var ids []string
	never, prereq := 0, 0
	for _, row := range list.Rows {
		r.red.walkObject(row)
		id := orderID(row["item_id"])
		switch {
		case !isDigits(id):
			continue
		case plain(row["item_real_status"]) == "99":
			never++
			continue
		case plain(row["pri_type"]) == "9":
			prereq++
			continue
		}
		ids = append(ids, id)
	}
	skippedByLimit := 0
	if len(ids) > r.opt.items {
		skippedByLimit = len(ids) - r.opt.items
		ids = ids[:r.opt.items]
	}
	w.line(1, fmt.Sprintf("作品：手机版列表 %d 件，跳过从未上架的（item_real_status 99）%d 件、前置模组（pri_type 9）%d 件；算 %d 件%s。",
		len(list.Rows), never, prereq, len(ids), map[bool]string{true: fmt.Sprintf("（另有 %d 件超出 --incomes-items，没算）", skippedByLimit), false: ""}[skippedByLimit > 0]))
	fmt.Fprintf(r.a.stderr, "  按模型算：%d 个月份 × %d 件作品，订单请求预计至少 %d 个（截断或回复太大时会多）；已经发了 %d 个，上限 %d 个。\n",
		len(months), len(ids), len(months)*len(ids), r.pacer.count(), r.pacer.max)

	d := &dupRun{a: r.a, c: r.c, s: r.s, pacer: r.pacer, red: r.red, codes: map[string]map[string]string{}}
	// 付费类型是枚举（订单的原文里有，进了复查的原文表），报告里照写。
	r.red.show(netease.PointTypePaid)
	r.red.show("运营免费钻石")
	for i, st := range months {
		start, end := periodRange(st.year, st.mon)
		label := fmt.Sprintf("%04d-%02d 月期（%s 至 %s）", st.year, st.mon, start, end)
		w.line(1, fmt.Sprintf("%d. %s", i+1, label))
		mr := &monthResult{label: label, st: st, complete: true}
		var tallies []itemTally
		before := r.pacer.count()
		stopped := -1
		for j, id := range ids {
			if r.pacer.hit {
				stopped = j
				break
			}
			fmt.Fprintf(r.a.stderr, "  取作品 %s %s 至 %s 的订单……\n", maskID(id), start, end)
			f := d.fetch(ctx, dupTarget{platform: netease.PlatformPE, itemID: id}, start.Start(), end.End())
			tallies = append(tallies, tallyOrders(id, f))
		}
		for _, t := range tallies {
			mr.net += t.net
			mr.gross += t.gross
			mr.free += t.free
			mr.complete = mr.complete && t.complete
		}
		if stopped >= 0 {
			mr.complete = false
		}
		var incomplete []string
		others := map[string]int64{}
		conflicts := 0
		for _, t := range tallies {
			if !t.complete {
				incomplete = append(incomplete, maskID(t.id))
			}
			for k, v := range t.others {
				others[k] += v
			}
			conflicts += t.conflicts
		}
		orders := fmt.Sprintf("订单：请求 %d 个", r.pacer.count()-before)
		if stopped >= 0 {
			orders += fmt.Sprintf("；请求数到了上限，算到第 %d 件（后面 %d 件没取）", stopped, len(ids)-stopped)
		}
		if len(incomplete) > 0 {
			orders += "；没取全的作品：" + strings.Join(incomplete, "、")
		}
		if conflicts > 0 {
			orders += fmt.Sprintf("；同一（订单号，付费类型）内容不一样的 %d 个（按先出现的算）", conflicts)
		}
		if mr.complete {
			orders += "；全部取全"
		} else {
			orders += "；流水不完整，下面的数偏低"
		}
		w.line(2, orders+"。")
		otherText := "没有"
		if len(others) > 0 {
			var parts []string
			for _, k := range sortedKeys(keysOfInt(others)) {
				parts = append(parts, fmt.Sprintf("%s %s", r.red.show(k), r.num(others[k])))
			}
			otherText = strings.Join(parts, "、")
		}
		w.line(2, fmt.Sprintf("钻石：Σ净（付费钻石，扣退款中、已退款）%s；Σ总（付费钻石，含退款）%s；Σ运营免费钻石 %s；别的付费类型：%s。",
			r.num(mr.net), r.num(mr.gross), r.num(mr.free), otherText))
		r.compareDiamonds(w, mr)

		var items []modelItem
		for _, t := range tallies {
			items = append(items, modelItem{id: t.id, d: t.net})
		}
		mr.model = runModel(items, ecoDefault())
		r.writeModel(w, mr)
		r.months = append(r.months, mr)
	}
}

func keysOfInt(m map[string]int64) map[string]bool {
	out := map[string]bool{}
	for k := range m {
		out[k] = true
	}
	return out
}

// tallyOrders 把一件作品一段时间取到的订单按平台的身份去重（同一身份内容一样的只算一次，不一样的按先出现的算并计数），
// 再按付费类型合计。
func tallyOrders(id string, f *dupFetch) itemTally {
	t := itemTally{id: id, others: map[string]int64{}, complete: f.problem == ""}
	type ident struct{ id, pointType string }
	seen := map[ident]string{}
	for _, leaf := range f.leaves {
		if leaf.note != "" || !leaf.countKnown {
			t.complete = false
		}
		for _, row := range leaf.rows {
			pt := plain(row["point_type"])
			key := ident{orderID(row["app_orderid"]), pt}
			content := canonical(row["point"]) + "|" + plain(row["refund_status"]) + "|" + canonical(row["ship_time"])
			if prev, ok := seen[key]; ok {
				if prev != content {
					t.conflicts++
				}
				continue
			}
			seen[key] = content
			point, _ := jsonInt(row["point"])
			refund := plain(row["refund_status"])
			switch pt {
			case netease.PointTypePaid:
				t.gross += point
				if refund != netease.RefundStatusDone && refund != netease.RefundStatusPending {
					t.net += point
				}
			case "运营免费钻石":
				t.free += point
			default:
				t.others[pt] += point
			}
		}
	}
	return t
}

// compareDiamonds 把三种口径的钻石（和加上免费钻石的）与结算单的 total_diamond 比。
func (r *incomesRun) compareDiamonds(w *textWriter, mr *monthResult) {
	td, ok := jsonInt(mr.st.row["total_diamond"])
	if !ok {
		w.line(2, "结算单的 total_diamond 没有或不是整数，比不了。")
		return
	}
	cands := []struct {
		name string
		v    int64
	}{{"Σ净", mr.net}, {"Σ总", mr.gross}, {"Σ免费", mr.free}, {"Σ净+免费", mr.net + mr.free}, {"Σ总+免费", mr.gross + mr.free}}
	var parts []string
	best, bestDiff := "", int64(-1)
	for _, c := range cands {
		diff := c.v - td
		parts = append(parts, fmt.Sprintf("%s %s（差 %s，%s）", c.name, r.num(c.v), r.signed(diff), ratioText(diff, td)))
		ad := diff
		if ad < 0 {
			ad = -ad
		}
		if bestDiff < 0 || ad < bestDiff {
			best, bestDiff = c.name, ad
		}
	}
	mr.closest, mr.closestOK = best, true
	w.line(2, fmt.Sprintf("和结算单的 total_diamond %s 比（差 = 我们 − 结算单）：%s；最接近的是 %s。", r.num(td),
		strings.Join(parts, "；"), best))
}

// ratioText 是 diff / base 的百分比（两位小数）；base 是 0 时写"结算单是 0"。
func ratioText(diff, base int64) string {
	if base == 0 {
		return "结算单是 0"
	}
	return percentText(new(big.Rat).SetFrac64(diff, base))
}

func (r *incomesRun) writeModel(w *textWriter, mr *monthResult) {
	m := mr.model
	w.line(2, fmt.Sprintf("模型（e = 30%%，D_i 用 Σ净 的口径）：S %s 钻（%s 元）；分成返还比例 r %s；各档位的作品数：%s；"+
		"Σdev %s 元；模组激励合计 %d 元；流水激励 %d 元；T（税前）%s 元。",
		r.num(m.S), yuanText(new(big.Rat).SetFrac64(m.S, 100)), percentText(m.r), tierCountsText(m.tierCounts), yuanText(m.devYuan), m.incentiveSum,
		m.flowIncentive, yuanText(m.T)))
	taxM, taxB := taxMDM(m.T), taxBrackets(m.T)
	settleTax, taxOK := ratOf(mr.st.row["tax"])
	tax := fmt.Sprintf("税（个人，劳务报酬）：只 20%% 一档（MDM 的写法）%s 元；含 30%%、40%% 两档 %s 元", yuanText(taxM), yuanText(taxB))
	if taxOK {
		tax += fmt.Sprintf("；结算单 tax %s 元（差：%s、%s 元）", yuanText(settleTax), yuanText(new(big.Rat).Sub(taxM, settleTax)),
			yuanText(new(big.Rat).Sub(taxB, settleTax)))
	} else {
		tax += "；结算单的 tax 认不出"
	}
	if r.payType == "company_owned" {
		tax += "（pay_type 是 company_owned：企业自行开票，按说不扣税）"
	}
	w.line(2, tax+"。")
	income, incomeOK := ratOf(mr.st.row["income"])
	play, playOK := ratOf(mr.st.row["play_plan_income"])
	incentive, incentiveOK := ratOf(mr.st.row["incentive_income"])
	if incentiveOK {
		mr.incentive = incentive
	}
	if !incomeOK {
		w.line(2, "结算单的 income 认不出，和税前、反推都比不了。")
		return
	}
	mr.income = income
	mr.diffT = new(big.Rat).Sub(m.T, income)
	w.line(2, fmt.Sprintf("和结算单的 income %s 元比：模型的税前差 %s 元（%s）。", yuanText(income), yuanText(mr.diffT), ratRatioText(mr.diffT, income)))
	if !playOK {
		play = new(big.Rat)
	}
	A := new(big.Rat).Sub(income, play)
	F := new(big.Rat).SetInt64(m.incentiveSum + m.flowIncentive)
	mr.rates[0] = reverseRate(m.W, A, F)
	mr.rates[1] = reverseRate(m.W, A, new(big.Rat))
	if incentiveOK {
		mr.rates[2] = reverseRate(m.W, A, incentive)
	}
	w.line(2, fmt.Sprintf("反推生态费率（第 3 节）：W（零生态费时的分成）%s 元；F（模组激励 + 流水激励）%s 元；A = income − play_plan_income = %s 元。",
		yuanText(m.W), yuanText(F), yuanText(A)))
	names := []string{"减 F：e = 1 − (A − F) / W", "不减激励：e = 1 − A / W", "减 incentive_income：e = 1 − (A − incentive_income) / W"}
	for k, name := range names {
		w.line(3, name+"："+rateText(mr.rates[k]))
	}
	w.line(2, "每件作品（本期有付费钻石流水的；作品 ID 打码）：")
	none := 0
	for _, it := range m.items {
		if it.d == 0 {
			none++
			continue
		}
		w.line(3, fmt.Sprintf("%s | D_i %s | 档位 %d | dev_i %s 钻（%s 元）| 激励 %d 元", maskID(it.id), r.num(it.d), it.tier, ratText(it.dev, 2),
			yuanText(new(big.Rat).Quo(it.dev, big.NewRat(100, 1))), it.incentive))
	}
	if none > 0 {
		w.line(3, fmt.Sprintf("另有 %d 件本期没有付费钻石流水。", none))
	}
}

func rateText(e *big.Rat) string {
	if e == nil {
		return "算不了（W 是 0，或结算单里没有这个数）"
	}
	in := e.Sign() >= 0 && e.Cmp(big.NewRat(1, 1)) <= 0
	return percentText(e) + map[bool]string{true: "（在 0～1 之间）", false: "（不在 0～1 之间）"}[in]
}

func tierCountsText(c [6]int) string {
	var parts []string
	for t := 1; t <= 5; t++ {
		parts = append(parts, fmt.Sprintf("%d 档 %d 件", t, c[t]))
	}
	return strings.Join(parts, "、") + fmt.Sprintf("、无激励 %d 件", c[0])
}

// ───── 模型（参考实现 MDM 的公式，同 internal/estimate/model.go）─────

// modelItem 是一件作品本期的流水（钻石）。
type modelItem struct {
	id string
	d  int64
}

// modelRow 是一件作品的计算结果。
type modelRow struct {
	id        string
	d         int64
	s         *big.Rat // 开发者分成比例
	dev       *big.Rat // 开发者所得（钻石）
	tier      int
	incentive int64 // 模组激励（元）
}

// modelResult 是一个账号（手机版）一个结算期的计算结果。
type modelResult struct {
	S             int64
	r             *big.Rat
	items         []modelRow // 按流水从高到低
	tierCounts    [6]int
	devYuan       *big.Rat // Σdev / 100（元）
	incentiveSum  int64    // 模组激励合计（元）
	flowIncentive int64    // 流水激励（元）
	T             *big.Rat // 税前（元）
	W             *big.Rat // 零生态费时的分成（元）= Σ D_i × (s_i + (1 − s_i) × r) / 100
}

func ecoDefault() *big.Rat { return big.NewRat(3, 10) }

var incentiveAmounts = [6]int64{0, 100, 500, 1000, 3000, 5000}

// rebateRate 是按账号总流水 S 的分成返还比例 r。
func rebateRate(S int64) *big.Rat {
	switch {
	case S < 100000:
		return big.NewRat(1, 2)
	case S < 300000:
		return big.NewRat(3, 10)
	case S < 500000:
		return big.NewRat(1, 5)
	case S < 1000000:
		return big.NewRat(1, 10)
	}
	return new(big.Rat)
}

// shareRate 是按单个作品流水 D 的开发者分成比例 s。
func shareRate(D int64) *big.Rat {
	switch {
	case D < 1000000:
		return big.NewRat(1, 2)
	case D < 10000000:
		return big.NewRat(21, 40)
	}
	return big.NewRat(11, 20)
}

// tierOf 是按单个作品流水 D 的模组激励档位（0 = 无）。
func tierOf(D int64) int {
	switch {
	case D < 100000:
		return 0
	case D < 500000:
		return 1
	case D < 1000000:
		return 2
	case D < 3000000:
		return 3
	case D < 5000000:
		return 4
	case D < 50000000:
		return 5
	}
	return 0
}

// flowIncentiveOf 是按账号总流水 S 的流水激励（元）。≥ 1000 万钻是 0（MDM 的代码如此）。
func flowIncentiveOf(S int64) int64 {
	switch {
	case S < 1000000:
		return 0
	case S < 5000000:
		return 200
	case S < 10000000:
		return 1000
	}
	return 0
}

// runModel 按参考实现 MDM 的公式算：e 是生态费率。
func runModel(items []modelItem, e *big.Rat) modelResult {
	var m modelResult
	for _, it := range items {
		m.S += it.d
	}
	m.r = rebateRate(m.S)
	sorted := slices.Clone(items)
	slices.SortStableFunc(sorted, func(a, b modelItem) int { return cmp.Or(cmp.Compare(b.d, a.d), cmp.Compare(a.id, b.id)) })
	keep := new(big.Rat).Sub(big.NewRat(1, 1), e)
	devSum := new(big.Rat)
	wSum := new(big.Rat)
	capped := m.S >= 50000000
	for _, it := range sorted {
		s := shareRate(it.d)
		// factor = s + (1 − s) × r
		factor := new(big.Rat).Add(s, new(big.Rat).Mul(new(big.Rat).Sub(big.NewRat(1, 1), s), m.r))
		share := new(big.Rat).Mul(new(big.Rat).SetInt64(it.d), factor)
		wSum.Add(wSum, share)
		dev := new(big.Rat).Mul(share, keep)
		devSum.Add(devSum, dev)
		tier := tierOf(it.d)
		for tier > 0 && m.tierCounts[tier] >= 3 {
			tier--
		}
		inc := incentiveAmounts[tier]
		if capped {
			tier, inc = 0, 0
		}
		m.tierCounts[tier]++
		m.incentiveSum += inc
		m.items = append(m.items, modelRow{id: it.id, d: it.d, s: s, dev: dev, tier: tier, incentive: inc})
	}
	m.flowIncentive = flowIncentiveOf(m.S)
	if capped {
		m.flowIncentive = 0
	}
	hundred := big.NewRat(100, 1)
	m.devYuan = new(big.Rat).Quo(devSum, hundred)
	m.W = new(big.Rat).Quo(wSum, hundred)
	m.T = new(big.Rat).Add(m.devYuan, new(big.Rat).SetInt64(m.incentiveSum+m.flowIncentive))
	return m
}

// taxMDM 是 MDM 的个人税（劳务报酬，只写了 20% 一档）：T < 800 → 0；< 4000 → (T − 800) × 20%；否则 T × 80% × 20%。
func taxMDM(T *big.Rat) *big.Rat {
	switch {
	case T.Cmp(big.NewRat(800, 1)) < 0:
		return new(big.Rat)
	case T.Cmp(big.NewRat(4000, 1)) < 0:
		return new(big.Rat).Mul(new(big.Rat).Sub(T, big.NewRat(800, 1)), big.NewRat(1, 5))
	}
	return new(big.Rat).Mul(T, big.NewRat(4, 25))
}

// taxBrackets 是劳务报酬的预扣（含 30%、40% 两档）：应纳税所得额 = T < 4000 ? T − 800 : T × 80%（T < 800 时 0）；
// ≤ 2 万 × 20%；≤ 5 万 × 30% − 2000；更多 × 40% − 7000。
func taxBrackets(T *big.Rat) *big.Rat {
	var taxable *big.Rat
	switch {
	case T.Cmp(big.NewRat(800, 1)) < 0:
		return new(big.Rat)
	case T.Cmp(big.NewRat(4000, 1)) < 0:
		taxable = new(big.Rat).Sub(T, big.NewRat(800, 1))
	default:
		taxable = new(big.Rat).Mul(T, big.NewRat(4, 5))
	}
	switch {
	case taxable.Cmp(big.NewRat(20000, 1)) <= 0:
		return new(big.Rat).Mul(taxable, big.NewRat(1, 5))
	case taxable.Cmp(big.NewRat(50000, 1)) <= 0:
		return new(big.Rat).Sub(new(big.Rat).Mul(taxable, big.NewRat(3, 10)), big.NewRat(2000, 1))
	}
	return new(big.Rat).Sub(new(big.Rat).Mul(taxable, big.NewRat(2, 5)), big.NewRat(7000, 1))
}

// reverseRate 是反推生态费率：e = 1 − (A − F) / W；W 是 0 时 nil。
func reverseRate(W, A, F *big.Rat) *big.Rat {
	if W == nil || W.Sign() == 0 {
		return nil
	}
	x := new(big.Rat).Quo(new(big.Rat).Sub(A, F), W)
	return new(big.Rat).Sub(big.NewRat(1, 1), x)
}

// periodRange 是平台的 year-month 结算期（同 internal/ledger 的 PeriodRange）：上月结算日的次日到本月结算日，结算日 = 当月
// 天数 − 9，北京日期，含两端。
func periodRange(year, month int) (start, end bjtime.Day) {
	settle := func(y, m int) int { return time.Date(y, time.Month(m)+1, 0, 0, 0, 0, 0, time.UTC).Day() - 9 }
	py, pm := year, month-1
	if pm == 0 {
		py, pm = year-1, 12
	}
	return bjtime.Date(py, time.Month(pm), settle(py, pm)+1), bjtime.Date(year, time.Month(month), settle(year, month))
}

// ratOf 认一个金额：两位小数的字符串（"123.45"）或数字。
func ratOf(raw json.RawMessage) (*big.Rat, bool) {
	raw = bytes.TrimSpace(raw)
	var s string
	switch jsonType(raw) {
	case "字符串":
		_ = json.Unmarshal(raw, &s)
	case "数字":
		s = string(raw)
	default:
		return nil, false
	}
	v, ok := new(big.Rat).SetString(strings.TrimSpace(s))
	return v, ok
}

// yuanText 是元，四舍五入到分（big.Rat.FloatString：一半时远离 0）。
func yuanText(v *big.Rat) string { return v.FloatString(2) }

func ratText(v *big.Rat, prec int) string { return v.FloatString(prec) }

// percentText 是百分比，两位小数。
func percentText(v *big.Rat) string {
	return new(big.Rat).Mul(v, big.NewRat(100, 1)).FloatString(2) + "%"
}

func ratRatioText(diff, base *big.Rat) string {
	if base.Sign() == 0 {
		return "结算单是 0"
	}
	return percentText(new(big.Rat).Quo(diff, base))
}

// ───── 结论 ─────

func (r *incomesRun) conclusions(w *textWriter) {
	w.line(0, "结论（能下结论的写一句，不能的写“未定”）")
	if len(r.months) == 0 {
		w.line(1, "1–4：未定（没有算出任何一个月份）。")
		return
	}
	var closest, tdiff, rates, incent []string
	allSame := true
	for i, mr := range r.months {
		tag := fmt.Sprintf("%04d-%02d", mr.st.year, mr.st.mon)
		if !mr.complete {
			tag += "（流水不完整）"
		}
		if mr.closestOK {
			closest = append(closest, tag+" "+mr.closest)
			if i > 0 && mr.closest != r.months[0].closest {
				allSame = false
			}
		} else {
			allSame = false
			closest = append(closest, tag+" 比不了")
		}
		if mr.diffT != nil {
			tdiff = append(tdiff, fmt.Sprintf("%s 差 %s 元（%s）", tag, yuanText(mr.diffT), ratRatioText(mr.diffT, mr.income)))
		} else {
			tdiff = append(tdiff, tag+" 比不了")
		}
		rates = append(rates, fmt.Sprintf("%s 减 F %s、不减激励 %s、减 incentive_income %s", tag, shortRate(mr.rates[0]), shortRate(mr.rates[1]), shortRate(mr.rates[2])))
		F := new(big.Rat).SetInt64(mr.model.incentiveSum + mr.model.flowIncentive)
		if mr.incentive != nil {
			incent = append(incent, fmt.Sprintf("%s 结算单 incentive_income %s 元、模型的 F %s 元（差 %s 元）", tag, yuanText(mr.incentive), yuanText(F),
				yuanText(new(big.Rat).Sub(F, mr.incentive))))
		} else {
			incent = append(incent, tag+" 结算单没有 incentive_income")
		}
	}
	first := "未定（各月不一样或比不了）："
	if allSame && r.months[0].closestOK {
		first = "各月都是 " + r.months[0].closest + "："
	}
	w.line(1, "1. total_diamond 最接近的口径："+first+strings.Join(closest, "；")+"。")
	w.line(1, "2. 模型的税前和官方 income 差多少："+strings.Join(tdiff, "；")+"。")
	w.line(1, "3. 三种反推费率："+strings.Join(rates, "；")+"。")
	w.line(1, "4. 激励对不对得上："+strings.Join(incent, "；")+"；激励金明细里的月份："+listOr(r.incentiv)+"。")
}

func shortRate(e *big.Rat) string {
	if e == nil {
		return "算不了"
	}
	return percentText(e)
}
