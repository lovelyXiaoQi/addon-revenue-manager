package main

import (
	"encoding/json"
	"fmt"
	"math/big"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
)

// 收益预估的核实（--incomes）：用编的算例（甲 120 万、乙 30 万、丙 5 万钻 → 税前 6935.00 元）跑一遍。
// 订单号、买家、作品名、结算单编号、银行卡、姓名、手机都带 SECRET 或是长数字（不能进报告）。

const (
	incA      = "4689930000000000001" // 甲
	incB      = "4689930000000000002" // 乙
	incC      = "4689930000000000003" // 丙
	incPrereq = "4689930000000000004" // 前置模组（pri_type 9）：不算
	incNever  = "4689930000000000005" // 从未上架：不算
)

func incomesOrders() map[string][]string {
	row := func(id, pointType string, point int, refund, ship string) string {
		return fmt.Sprintf(`{"app_orderid":"%s","point_type":"%s","point":%d,"refund_status":"%s","ship_time":"%s","app_uid":"BUYER-SECRET-%s"}`,
			id, pointType, point, refund, ship, id)
	}
	return map[string][]string{
		incA: {
			row("ORDER-SECRET-A1", "付费钻石", 1200000, "", "2026-11-05 10:00:00"),
			row("ORDER-SECRET-A1", "运营免费钻石", 5000, "", "2026-11-05 10:00:00"),
			row("ORDER-SECRET-A2", "付费钻石", 10000, "已退款", "2026-11-06 10:00:00"),
			row("ORDER-SECRET-A3", "付费钻石", 100000, "", "2026-10-01 10:00:00"),
		},
		incB: {row("ORDER-SECRET-B1", "付费钻石", 300000, "", "2026-11-07 10:00:00")},
		incC: {row("ORDER-SECRET-C1", "付费钻石", 50000, "", "2026-11-08 10:00:00")},
	}
}

func newIncomesRun(t *testing.T) *testRun {
	tr := newTestRun(t)
	tr.write(t, cookieFileName, "NTES_SESS=SESS-SECRET-1; S_INFO=INFO-SECRET-1")
	item := func(id, name string, pri, real int) string {
		return fmt.Sprintf(`{"item_id":"%s","item_name":"%s","status":"online","pri_type":%d,"item_real_status":%d}`, id, name, pri, real)
	}
	tr.fake.itemLists = map[string]string{
		"/items/categories/pe/": `{"status":"ok","data":{"count":5,"item":[` + strings.Join([]string{item(incA, "作品SECRET甲", 2, 1),
			item(incB, "作品SECRET乙", 2, 1), item(incC, "作品SECRET丙", 2, 1), item(incPrereq, "作品SECRET前置", 9, 1),
			item(incNever, "作品SECRET未上架", 2, 99)}, ",") + `]}}`,
	}
	orders := incomesOrders()
	tr.fake.incomes = func(path string, q url.Values) string {
		begin, _ := time.Parse("2006-01-02T15:04:05.000Z", q.Get("begin_time"))
		end, _ := time.Parse("2006-01-02T15:04:05.000Z", q.Get("end_time"))
		var in []string
		for id, rows := range orders {
			if !strings.Contains(path, "/pe/"+id+"/") {
				continue
			}
			for _, r := range rows {
				var o struct {
					Ship string `json:"ship_time"`
				}
				_ = json.Unmarshal([]byte(r), &o)
				at, _ := time.ParseInLocation("2006-01-02 15:04:05", o.Ship, bjtime.Zone)
				if !at.Before(begin) && !at.After(end) {
					in = append(in, r)
				}
			}
		}
		return fmt.Sprintf(`{"status":"ok","data":{"count":%d,"orders":[%s]}}`, len(in), strings.Join(in, ","))
	}
	settle := func(id, month, income, tax, incentive string, total int, extra string) string {
		return fmt.Sprintf(`{"_id":"%s","data_month":"%s","platform":"pe","status":"init","type":"individual_withhold","op_time":"2026-12-01 10:00:00",`+
			`"income":"%s","tax":"%s","play_plan_income":"0.00","incentive_income":"%s","available_income":"%s","total_diamond":%d,"adjust_diamond":0,`+
			`"tech_service_fee":0,"total_usage_price":0,"available_detail":[{"data_month":"%s","income":"%s"}]%s}`,
			id, month, income, tax, incentive, income, total, month, income, extra)
	}
	pe := `{"status":"ok","data":{"count":3,"incomes":[` + strings.Join([]string{
		settle("SETTLE-SECRET-11", "2026-11", "6935.00", "1109.60", "1300.00", 1560000, `,"card_no":"62220000SECRET","real_name":"姓名SECRET"`),
		settle("SETTLE-SECRET-10", "202610", "555.00", "0.00", "100.00", 100000, ""),
		settle("SETTLE-SECRET-09", "2026-9", "1.00", "0.00", "0.00", 10, ""),
	}, ",") + `]}}`
	tr.fake.status = func(path string, q url.Values) int {
		if path == "/incomes" && q.Get("platform") == "pc" {
			return http.StatusPermanentRedirect
		}
		return 0
	}
	tr.fake.custom = func(path string, q url.Values) (string, bool) {
		switch path {
		case "/incomes", "/incomes/":
			if q.Get("platform") == "pe" {
				return pe, true
			}
			return `{"status":"ok","data":{"count":0,"incomes":[]}}`, true
		case "/users/me":
			return `{"status":"ok","data":{"user_id":"` + testUserID + `","pay_type":"individual_withhold","income":"123.45","unextract_income":"10.00",` +
				`"cur_month_incentive_fund":0,"card_no":"CARD-SECRET-ME","real_name":"真名SECRET","mobile":"13800138000"}}`, true
		case "/incentive_fund/detail":
			return `{"status":"ok","data":{"count":1,"incentive_details":[{"activity_id":"ACT-SECRET-1","incentive_count":"1300.00","month":"2026-11",` +
				`"source":"模组激励","status":"done","update_time":"2026-12-02 10:00:00"}]}}`, true
		case "/goods/pe/summary":
			return `{"status":"ok","data":{"count":0,"items":[]}}`, true
		case "/data_analysis/overview":
			return `{"status":"ok","data":{"this_month_diamond":123,"last_month_diamond":1550000,"yesterday_diamond":10,"days_14_diamond":[1,2]}}`, true
		}
		return "", false
	}
	return tr
}

func (tr *testRun) incomesReport(t *testing.T) string {
	t.Helper()
	list, _ := filepath.Glob(filepath.Join(tr.dir, "neprobe-incomes-*.txt"))
	if len(list) != 1 {
		t.Fatalf("报告：%v\n%s", list, tr.stderr.String())
	}
	data, err := os.ReadFile(list[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// wantIncomesClean：报告里没有原文；只发 GET，不请求结算单详情和申请结算。
func (tr *testRun) wantIncomesClean(t *testing.T, text string) {
	t.Helper()
	for _, bad := range []string{"SECRET", incA, incB, incC, testUserID, "13800138000", "可以直接发给开发方"} {
		if strings.Contains(text, bad) {
			t.Errorf("报告里不该有 %q", bad)
		}
	}
	if !strings.Contains(text, "报告里一处也没有出现。") {
		t.Errorf("脱敏复查应该什么都没找到")
	}
	allowed := map[string]bool{"/incomes": true, "/incomes/": true, "/users/me": true, "/incentive_fund/detail": true, "/goods/pe/summary": true,
		"/data_analysis/overview": true, "/items/categories/pe/": true}
	for i, p := range tr.fake.paths {
		if tr.fake.methods[i] != "GET" {
			t.Errorf("只发 GET：%s %s", tr.fake.methods[i], p)
		}
		if !allowed[p] && !(strings.HasPrefix(p, "/items/categories/pe/") && strings.HasSuffix(p, "/incomes/")) {
			t.Errorf("不该请求 %s", p)
		}
	}
}

func TestIncomesReport(t *testing.T) {
	tr := newIncomesRun(t)
	if code := tr.run(t, "--incomes"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.incomesReport(t)
	e2 := new(big.Rat).Sub(big.NewRat(1, 1), new(big.Rat).Quo(big.NewRat(693500, 100), big.NewRat(805000, 100)))
	for _, want := range []string{
		"网易开发者平台协议探测报告（收益预估的核实）",
		"本报告含收益金额（负责人自己的账号），只给主会话看，不要外发。",
		// V1
		"  手机版（platform=pe）：不带尾斜杠；data 的键：count（数字）、incomes（数组）；count 3，给了 3 张；最早 2026-09，最晚 2026-11。",
		`    data_month "2026-11" | platform "pe" | status "init" | type "individual_withhold" | op_time "2026-12-01 10:00:00" | income "6935.00" | ` +
			`tax "1109.60" | play_plan_income "0.00" | incentive_income "1300.00" | available_income "6935.00" | total_diamond 1560000 | adjust_diamond 0 | ` +
			`tech_service_fee 0 | total_usage_price 0 | available_detail 1 条，元素是对象；元素的键：data_month（字符串）、income（字符串）`,
		"    别的键：_id（只写键名）、card_no（只写键名）、real_name（只写键名）",
		"  电脑版（platform=pc）：带尾斜杠（不带的：网易返回错误（HTTP 308））；data 的键：count（数字）、incomes（数组）；count 0，给了 0 张；没有认得出的 data_month。",
		// V7
		`  pay_type（字符串）"individual_withhold"；income（字符串）"123.45"；unextract_income（字符串）"10.00"；cur_month_incentive_fund（数字）0`,
		// V5、V10、V9
		`    month "2026-11" | source "模组激励" | status "done" | incentive_count "1300.00" | update_time "2026-12-02 10:00:00"`,
		"    别的键（只写键名和类型）：activity_id（字符串）",
		"  不带尾斜杠；data 的键：count（数字）、items（数组）；count 0。",
		"  this_month_diamond 123；last_month_diamond 1550000；yesterday_diamond 10",
		// 模型
		"  作品：手机版列表 5 件，跳过从未上架的（item_real_status 99）1 件、前置模组（pri_type 9）1 件；算 3 件。",
		"  1. 2026-11 月期（2026-10-23 至 2026-11-21）\n    订单：请求 3 个；全部取全。\n" +
			"    钻石：Σ净（付费钻石，扣退款中、已退款）1550000；Σ总（付费钻石，含退款）1560000；Σ运营免费钻石 5000；别的付费类型：没有。\n" +
			"    和结算单的 total_diamond 1560000 比（差 = 我们 − 结算单）：Σ净 1550000（差 -10000，-0.64%）；Σ总 1560000（差 +0，0.00%）；" +
			"Σ免费 5000（差 -1555000，-99.68%）；Σ净+免费 1555000（差 -5000，-0.32%）；Σ总+免费 1565000（差 +5000，0.32%）；最接近的是 Σ总。\n",
		"    模型（e = 30%，D_i 用 Σ净 的口径）：S 1550000 钻（15500.00 元）；分成返还比例 r 0.00%；各档位的作品数：1 档 1 件、2 档 0 件、3 档 1 件、4 档 0 件、" +
			"5 档 0 件、无激励 1 件；Σdev 5635.00 元；模组激励合计 1100 元；流水激励 200 元；T（税前）6935.00 元。",
		"    税（个人，劳务报酬）：只 20% 一档（MDM 的写法）1109.60 元；含 30%、40% 两档 1109.60 元；结算单 tax 1109.60 元（差：0.00、0.00 元）。",
		"    和结算单的 income 6935.00 元比：模型的税前差 0.00 元（0.00%）。",
		"    反推生态费率（第 3 节）：W（零生态费时的分成）8050.00 元；F（模组激励 + 流水激励）1300.00 元；A = income − play_plan_income = 6935.00 元。\n" +
			"      减 F：e = 1 − (A − F) / W：30.00%（在 0～1 之间）\n" +
			"      不减激励：e = 1 − A / W：" + percentText(e2) + "（在 0～1 之间）\n" +
			"      减 incentive_income：e = 1 − (A − incentive_income) / W：30.00%（在 0～1 之间）\n",
		"      4689…0001 | D_i 1200000 | 档位 3 | dev_i 441000.00 钻（4410.00 元）| 激励 1000 元\n" +
			"      4689…0002 | D_i 300000 | 档位 1 | dev_i 105000.00 钻（1050.00 元）| 激励 100 元\n" +
			"      4689…0003 | D_i 50000 | 档位 0 | dev_i 17500.00 钻（175.00 元）| 激励 0 元\n",
		"  2. 2026-10 月期（2026-09-22 至 2026-10-22）",
		"S 100000 钻（1000.00 元）；分成返还比例 r 30.00%",
		"T（税前）555.00 元。",
		"另有 2 件本期没有付费钻石流水。",
		// 结论
		"  1. total_diamond 最接近的口径：未定（各月不一样或比不了）：2026-11 Σ总；2026-10 Σ净。",
		"  2. 模型的税前和官方 income 差多少：2026-11 差 0.00 元（0.00%）；2026-10 差 0.00 元（0.00%）。",
		"  3. 三种反推费率：2026-11 减 F 30.00%、不减激励 " + percentText(e2) + "、减 incentive_income 30.00%",
		"  4. 激励对不对得上：2026-11 结算单 incentive_income 1300.00 元、模型的 F 1300.00 元（差 0.00 元）；2026-10 结算单 incentive_income 100.00 元、" +
			"模型的 F 100.00 元（差 0.00 元）；激励金明细里的月份：2026-11。",
		"请求：一共 14 个，全是 GET",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺：\n%s", want)
		}
	}
	if strings.Contains(text, "2026-09 月期") {
		t.Error("默认只算最近 2 个月份")
	}
	tr.wantIncomesClean(t, text)
	if t.Failed() {
		t.Log(text)
	}
}

// 请求数到上限：停下，写明算到哪，流水标成不完整。
func TestIncomesBudget(t *testing.T) {
	tr := newIncomesRun(t)
	if code := tr.run(t, "--incomes", "--max-requests", "10"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.incomesReport(t)
	for _, want := range []string{"请求数到了上限，算到第", "流水不完整", "请求数到了上限（10 个）", "请求：一共 10 个"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺：%s\n%s", want, text)
		}
	}
	if n := len(tr.fake.paths); n != 10 {
		t.Errorf("请求数 %d", n)
	}
	tr.wantIncomesClean(t, text)
}

func TestIncomesFlags(t *testing.T) {
	for _, args := range [][]string{
		{"--incomes-months", "3"},
		{"--incomes", "--incomes-months", "5"},
		{"--incomes", "--incomes-items", "0"},
		{"--incomes", "--works"},
		{"--incomes", "--dup-orders", incA},
		{"--incomes", "--max-requests", "601"},
		{"--max-requests", "300"},
	} {
		tr := newIncomesRun(t)
		if code := tr.run(t, args...); code != exitUsage {
			t.Errorf("%v：退出码 %d", args, code)
		}
		if len(tr.fake.paths) != 0 {
			t.Errorf("%v：参数不对不该发请求", args)
		}
	}
}

// 公式的每一档。
func TestIncomeModelTiers(t *testing.T) {
	rat := func(a, b int64) *big.Rat { return big.NewRat(a, b) }
	for s, want := range map[int64]*big.Rat{99999: rat(1, 2), 100000: rat(3, 10), 299999: rat(3, 10), 300000: rat(1, 5), 499999: rat(1, 5),
		500000: rat(1, 10), 999999: rat(1, 10), 1000000: rat(0, 1)} {
		if got := rebateRate(s); got.Cmp(want) != 0 {
			t.Errorf("r(%d) = %s", s, got)
		}
	}
	for d, want := range map[int64]*big.Rat{999999: rat(1, 2), 1000000: rat(21, 40), 9999999: rat(21, 40), 10000000: rat(11, 20)} {
		if got := shareRate(d); got.Cmp(want) != 0 {
			t.Errorf("s(%d) = %s", d, got)
		}
	}
	for d, want := range map[int64]int{99999: 0, 100000: 1, 499999: 1, 500000: 2, 999999: 2, 1000000: 3, 2999999: 3, 3000000: 4, 4999999: 4,
		5000000: 5, 49999999: 5, 50000000: 0} {
		if got := tierOf(d); got != want {
			t.Errorf("档位(%d) = %d", d, got)
		}
	}
	for s, want := range map[int64]int64{999999: 0, 1000000: 200, 4999999: 200, 5000000: 1000, 9999999: 1000, 10000000: 0} {
		if got := flowIncentiveOf(s); got != want {
			t.Errorf("流水激励(%d) = %d", s, got)
		}
	}
	// 每档最多 3 个：4 件都在 3 档，流水最低的那件降到 2 档。
	m := runModel([]modelItem{{"a", 1000000}, {"b", 1000003}, {"c", 1000002}, {"d", 1000001}}, ecoDefault())
	if m.tierCounts[3] != 3 || m.tierCounts[2] != 1 || m.items[3].id != "a" || m.items[3].tier != 2 || m.incentiveSum != 3500 {
		t.Errorf("每档 3 个：%+v %+v", m.tierCounts, m.items)
	}
	// 账号总流水 ≥ 5000 万钻：没有模组激励、流水激励。
	m = runModel([]modelItem{{"a", 30000000}, {"b", 20000000}}, ecoDefault())
	if m.incentiveSum != 0 || m.flowIncentive != 0 || m.tierCounts[0] != 2 {
		t.Errorf("封顶：%+v", m)
	}
	// 税：800 以下 0；4000 以下 (T − 800) × 20%；含 30%、40% 两档的高额。
	for _, c := range []struct {
		T, mdm, brackets string
	}{{"700", "0.00", "0.00"}, {"2000", "240.00", "240.00"}, {"6935", "1109.60", "1109.60"}, {"30000", "4800.00", "5200.00"},
		{"80000", "12800.00", "18600.00"}} {
		T, _ := new(big.Rat).SetString(c.T)
		if got := yuanText(taxMDM(T)); got != c.mdm {
			t.Errorf("MDM 税(%s) = %s", c.T, got)
		}
		if got := yuanText(taxBrackets(T)); got != c.brackets {
			t.Errorf("含高档的税(%s) = %s", c.T, got)
		}
	}
}

// 反推生态费率的算例：W 8000、F 1300、income 7100、play_plan_income 60 → 28.25%；W 是 0 时算不了。
func TestReverseRateExample(t *testing.T) {
	A := new(big.Rat).Sub(big.NewRat(7100, 1), big.NewRat(60, 1))
	if got := percentText(reverseRate(big.NewRat(8000, 1), A, big.NewRat(1300, 1))); got != "28.25%" {
		t.Errorf("%s", got)
	}
	if reverseRate(new(big.Rat), A, new(big.Rat)) != nil {
		t.Error("W 是 0 时算不了")
	}
	for in, want := range map[string]string{"2026-10": "2026-10", "202610": "2026-10", "2026-1": "2026-01"} {
		y, m, ok := parseDataMonth(in)
		if !ok || fmt.Sprintf("%04d-%02d", y, m) != want {
			t.Errorf("%s → %d-%d %v", in, y, m, ok)
		}
	}
	if _, _, ok := parseDataMonth("26-10"); ok {
		t.Error("认不出的写法")
	}
	for _, c := range []struct {
		y, m       int
		start, end string
	}{{2026, 11, "2026-10-23", "2026-11-21"}, {2026, 1, "2025-12-23", "2026-01-22"}, {2026, 3, "2026-02-20", "2026-03-22"}} {
		s, e := periodRange(c.y, c.m)
		if string(s) != c.start || string(e) != c.end {
			t.Errorf("%d-%d：%s %s", c.y, c.m, s, e)
		}
	}
}
