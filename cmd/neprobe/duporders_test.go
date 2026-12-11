package main

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
)

// 订单号重复的诊断（--dup-orders）：用假网易跑一遍——重复且相同的、重复且不同的几种（付费类型和钻石数、退款状态、跨了
// 北京日界的发货时间、拆成两条的钻石数、编号人名一类的键、长串）、平台没解析的键、拆开重取、脱敏。

const (
	dupPE = "4689800000000000001" // 手机版的作品
	dupPC = "4689800000000000002" // 电脑版那件，relate_item_id 指向手机版
)

// dupFakeRows 是手机版这件作品的订单原文。订单号、买家编号、昵称、备注都带 SECRET（不能进报告）。
func dupFakeRows() []string {
	row := func(id, pointType string, point int, refund, ship string, extra string) string {
		s := fmt.Sprintf(`{"app_orderid":"%s","point_type":"%s","point":%d,"refund_status":"%s","ship_time":"%s","app_uid":"UID-SECRET-%s"`,
			id, pointType, point, refund, ship, id)
		if extra != "" {
			s += "," + extra
		}
		return s + "}"
	}
	return []string{
		row("ORDER-SECRET-A", "付费钻石", 60, "", "2026-11-18 10:00:00", `"pay_channel":1`),
		row("ORDER-SECRET-A", "付费钻石", 60, "", "2026-11-18 10:00:00", `"pay_channel":1`),
		row("ORDER-SECRET-B", "付费钻石", 60, "", "2026-11-19 09:00:00",
			`"pay_channel":1,"nickname":"昵称SECRET甲","remark":"备注SECRET这是一长串说明文字一"`),
		row("ORDER-SECRET-B", "绿宝石", 0, "", "2026-11-19 09:00:00",
			`"pay_channel":2,"nickname":"昵称SECRET乙","remark":"备注SECRET短一点","extra":{"k":"嵌套SECRET值"}`),
		row("ORDER-SECRET-C", "付费钻石", 30, "", "2026-11-19 12:00:00", ""),
		row("ORDER-SECRET-C", "付费钻石", 30, "已退款", "2026-11-19 12:00:00", ""),
		row("ORDER-SECRET-D", "付费钻石", 30, "", "2026-11-20 23:59:59", ""),
		row("ORDER-SECRET-D", "付费钻石", 30, "", "2026-11-21 00:00:01", ""),
		row("ORDER-SECRET-E", "付费钻石", 100, "", "2026-11-22 08:00:00", ""),
		row("ORDER-SECRET-E", "付费钻石", 60, "", "2026-11-22 08:00:00", ""),
		row("ORDER-SECRET-G", "付费钻石", 10, "", "2026-11-23 08:00:00", ""),
		// 混合支付（真机实测的形态）：只差付费类型和钻石数。
		row("ORDER-SECRET-M", "运营免费钻石", 500, "", "2026-11-24 10:00:00", `"price":600`),
		row("ORDER-SECRET-M", "付费钻石", 100, "", "2026-11-24 10:00:00", `"price":600`),
	}
}

// dupIncomes 按请求的时段筛出发货时间在里面的行；perReply > 0 时一次最多给这么多条（总数照实，模拟截断）。totals 不为 nil
// 时，用它按这一段的全部行（截断之前）给出回复里另加的字段（如 total_diamonds）。
func dupIncomes(t *testing.T, rows []string, perReply int, totals ...func(in []string) string) func(string, url.Values) string {
	return func(path string, q url.Values) string {
		if !strings.Contains(path, "/pe/"+dupPE+"/") {
			return `{"status":"ok","data":{"count":0,"orders":[]}}`
		}
		begin, err1 := time.Parse("2006-01-02T15:04:05.000Z", q.Get("begin_time"))
		end, err2 := time.Parse("2006-01-02T15:04:05.000Z", q.Get("end_time"))
		if err1 != nil || err2 != nil {
			t.Errorf("时段写法不对：%v", q)
		}
		var in []string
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
		count := len(in)
		extra := ""
		for _, f := range totals {
			extra += f(in)
		}
		if perReply > 0 && len(in) > perReply {
			in = in[:perReply]
		}
		return fmt.Sprintf(`{"status":"ok","data":{"count":%d%s,"orders":[%s]}}`, count, extra, strings.Join(in, ","))
	}
}

func newDupRun(t *testing.T, perReply int) *testRun {
	tr := newTestRun(t)
	tr.write(t, cookieFileName, "NTES_SESS=SESS-SECRET-1; S_INFO=INFO-SECRET-1")
	tr.fake.itemLists = map[string]string{
		"/items/categories/pe/": `{"status":"ok","data":{"count":1,"item":[{"item_id":"` + dupPE +
			`","item_name":"作品SECRET手机","status":"online","price_type":"diamond","price":60}]}}`,
		"/items/categories/comp/": `{"status":"ok","data":{"count":1,"item":[{"item_id":"` + dupPC +
			`","item_name":"作品SECRET电脑","status":"online","price_type":"diamond","price":60,"relate_item_id":"` + dupPE + `"}]}}`,
	}
	tr.fake.incomes = dupIncomes(t, dupFakeRows(), perReply)
	return tr
}

func (tr *testRun) dupReport(t *testing.T) string {
	t.Helper()
	list, _ := filepath.Glob(filepath.Join(tr.dir, "neprobe-dup-orders-*.txt"))
	if len(list) != 1 {
		t.Fatalf("报告：%v\n%s", list, tr.stderr.String())
	}
	data, err := os.ReadFile(list[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestDupOrdersReport(t *testing.T) {
	tr := newDupRun(t, 0)
	if code := tr.run(t, "--dup-orders", dupPE); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.dupReport(t)
	for _, want := range []string{
		"网易开发者平台协议探测报告（订单号重复的诊断）",
		"时段（北京日期）：2026-11-04 至 2026-12-08（35 天）。",
		"1. 手机版（作品 4689…0001，列表里的状态 online）",
		"2. 电脑版（作品 4689…0002，列表里的状态 online）",
		"取数：1 次请求，没有拆开。",
		"行数 13；网易说的总数 13；不重复的订单号 7 个，不重复的（订单号，付费类型）9 个；没有订单号的行 0。",
		"出现不止一次的订单号 6 个：原始行逐键完全相同的 1 个，有不同的 5 个。",
		"按平台的身份（订单号，付费类型）出现不止一次的 4 个（多出 4 行）：",
		"按平台比的四项（北京日期、付费类型、钻石数、退不退款）相同的 1 个",
		"四项不同的 3 个——平台会判内容不一致、整次作废。",
		"别的原始行有不同的订单号（一笔订单几种付费类型、同一身份内容不一致等；共 5 个，列前 5 个）：",
		"网易给的：count 13，total_diamonds 回复里没有，total_points 回复里没有。",
		"对照：count = 行数。",
		"重复的订单号里只差付费类型和钻石数的（一笔订单用几种钻石付，平台按订单号加付费类型各算一行）1 个，不是的 5 个（其中内容完全相同的 1 个）。",
		"订单 #1：2 行（同一次回复里）",
		"point_type：不同（付费钻石 / 绿宝石）",
		"point：不同（60 / 0）",
		"pay_channel：不同（1 / 2）",
		"nickname：不同（代号 A / B）",
		"remark：不同（长度 18 / 11）",
		"extra：不同（长度 缺 / ",
		"app_uid：相同",
		"refund_status：不同（（空） / 已退款）",
		"ship_time：不同（2026-11-20 23:59:59 / 2026-11-21 00:00:01）",
		"各键在几个订单号上不同：point 3，point_type 2，",
		"发货时间不同的 1 个，其中跨了北京日界的 1 个。",
		"钻石数不同的 3 个（各行之和等于其中最大值、也就是别的行都是 0 的 1 个）：",
		"各行 500、100，和 600，最大 500",
		"各行 60、0，和 60，最大 60",
		"各行 100、60，和 160，最大 100",
		"退款状态不同的取值组合：（空） + 已退款 1 个。",
		"平台没解析的键（原始行里出现过）：app_uid（字符串），extra（对象），nickname（字符串），pay_channel（数字），price（数字），remark（字符串）。",
		"行数 0；网易说的总数 0；不重复的订单号 0 个",
		"脱敏复查：检查了 ",
		"报告里一处也没有出现。",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
	assertNoSecrets(t, text, dupPE, dupPC, "ORDER-", "UID-")
	assertNoSecrets(t, tr.stdout.String(), dupPE, dupPC)
	assertNoSecrets(t, tr.stderr.String(), dupPE, dupPC)
	for _, p := range tr.fake.paths {
		if !strings.HasPrefix(p, "/items/categories/") {
			t.Errorf("只该读作品列表和订单：%s", p)
		}
	}
}

// 一次最多给 4 条：整段被截断，按北京日界拆开重取，拆到每段都给全为止；跨了日界的那一单的两行来自不同的两段。
func TestDupOrdersSplitsLikeThePlatform(t *testing.T) {
	tr := newDupRun(t, 4)
	if code := tr.run(t, "--dup-orders", dupPC, "--days", "40"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.dupReport(t)
	for _, want := range []string{
		"时段（北京日期）：2026-10-30 至 2026-12-08（40 天）。",
		"1. 手机版（作品 4689…0001", // 给的是电脑版的 ID，它指向的手机版也查
		"网易说的总数 整段说 13 条（给的不够，拆开了），拆开后各段说的合计 13 条",
		"行数 13；",
		"出现不止一次的订单号 6 个：原始行逐键完全相同的 1 个，有不同的 5 个。",
		"（其中 1 个的几行来自拆开的不同几段。）",
		"（来自拆开的不同几段）",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
	assertNoSecrets(t, text, dupPE, dupPC, "ORDER-", "UID-")
}

// 请求数到了上限：报告照写，说明没拉全。
func TestDupOrdersRequestBudget(t *testing.T) {
	tr := newDupRun(t, 1)
	if code := tr.run(t, "--dup-orders", dupPE, "--max-requests", "5"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.dupReport(t)
	if !strings.Contains(text, "请求数到了上限（5 个，可以用 --max-requests 放大）") || !strings.Contains(text, "请求：一共 5 个") {
		t.Errorf("%s", text)
	}
	assertNoSecrets(t, text, dupPE, dupPC, "ORDER-", "UID-")
}

func TestDupOrdersBadArguments(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"--dup-orders", "12a"}, "--dup-orders 应该是作品 ID"},
		{[]string{"--dup-orders", "1,2,3,4,5,6,7,8,9,10,11"}, "--dup-orders 最多 10 个作品"},
		{[]string{"--range", "2026-10-09~2026-11-04"}, "--range 只能和 --dup-orders 一起用"},
		{[]string{"--dup-orders", "1", "--range", "2026-10-09~", "--days", "10"}, "--range 和 --days 只能用一个"},
		{[]string{"--dup-orders", "1", "--range", "2026-10-09"}, "--range 2026-10-09 不对：少了 ~"},
		{[]string{"--dup-orders", "1", "--range", "2026-10-32~"}, "开始日期认不出"},
		{[]string{"--dup-orders", "1", "--range", "2026-11-05~2026-11-04"}, "开始日期晚于结束日期"},
		{[]string{"--dup-orders", "1", "--range", "2026-11-05~2026-12-31"}, "结束日期晚于今天"},
		{[]string{"--dup-orders", "1", "--range", "2025-01-01~2026-12-01"}, "一段最长 366 天"},
		{[]string{"--dup-orders", "1", "--range", "2026-10-01~", "--range", "2026-10-02~", "--range", "2026-10-03~", "--range", "2026-10-04~"},
			"--range 最多 3 段"},
		{[]string{"--dup-orders", "1", "--item", "2"}, "--dup-orders 和 --item 只能用一个"},
		{[]string{"--dup-orders", "1", "--days", "400"}, "--days 要在 1 到 366 之间"},
	} {
		tr := newTestRun(t)
		if code := tr.run(t, tc.args...); code != exitUsage || !strings.Contains(tr.stderr.String(), tc.want) {
			t.Errorf("%v：%d %s", tc.args, code, tr.stderr.String())
		}
	}
}

// 脱敏复查：报告里还出现的原文（没登记为有意写出的）换成 ***，数出几处；太短的不算原文。
func TestRedactorScrub(t *testing.T) {
	r := newRedactor()
	r.secret("ORDER-12345678")
	r.secret("abc") // 太短
	r.secret("2026-11-20 10:00:00")
	r.show("2026-11-20 10:00:00")
	text, n, checked := r.scrub("订单 ORDER-12345678、ORDER-12345678；时间 2026-11-20 10:00:00；abc")
	if text != "订单 ***、***；时间 2026-11-20 10:00:00；abc" || n != 2 || checked != 1 {
		t.Fatalf("%q %d %d", text, n, checked)
	}
}

// 付费类型、退款状态的名字是公开的枚举，不当原文：没有重复（报告里不列"按付费类型"）时，"付费钻石全部行之和"这些标签照样
// 原样写出，不被换成 ***（0.7.0 的毛病）；订单号、买家照样打码。
func TestDupOrdersKeepsPointTypeLabels(t *testing.T) {
	row := func(id, pt, refund string) string {
		return fmt.Sprintf(`{"app_orderid":"%s","point_type":"%s","point":300,"refund_status":"%s","ship_time":"2026-11-20 08:00:00","app_uid":"UID-SECRET-9"}`,
			id, pt, refund)
	}
	rows := []string{row("ORDER-SECRET-1", "付费钻石", ""), row("ORDER-SECRET-2", "运营免费钻石", ""), row("ORDER-SECRET-3", "免费积分", ""),
		row("ORDER-SECRET-4", "付费钻石", "退款中")}
	tr := newDupRunRows(t, rows, 0, sumTotals)
	if code := tr.run(t, "--dup-orders", dupPE); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.dupReport(t)
	for _, want := range []string{"付费钻石全部行之和", "付费钻石去重后之和", "付费钻石不含退款全部行之和", "报告里一处也没有出现。"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
	if strings.Contains(text, "***全部行之和") {
		t.Errorf("标签被打码：\n%s", text)
	}
	assertNoSecrets(t, text, dupPE, dupPC, "ORDER-", "UID-")
	r := newRedactor()
	r.row(map[string]json.RawMessage{"point_type": json.RawMessage(`"运营免费钻石"`), "x": json.RawMessage(`{"y":"免费积分"}`),
		"app_orderid": json.RawMessage(`"ORDER-SECRET-5"`)})
	if text, n, checked := r.scrub("运营免费钻石、免费积分、付费钻石；ORDER-SECRET-5"); text != "运营免费钻石、免费积分、付费钻石；***" || n != 1 || checked != 1 {
		t.Fatalf("%q %d %d", text, n, checked)
	}
}

// identityDupRows 是"按平台的身份重复、四项相同"的几种（都在 10-09 到 11-04 里），加两单 11-05 以后的普通订单：
//   - X：两行逐键相同，300 钻、价格 300；
//   - Y：三行逐键相同；
//   - Z：两行四项相同，但发货时间差 5 秒、买家不同；
//   - W：两行逐键相同，每行 150、价格 300（和等于价格）。
func identityDupRows() []string {
	row := func(id string, point int, ship, uid string) string {
		return fmt.Sprintf(`{"app_orderid":"%s","point_type":"付费钻石","point":%d,"refund_status":"","ship_time":"%s","app_uid":"%s","price":300,"price_type":"diamond"}`,
			id, point, ship, uid)
	}
	return []string{
		row("ORDER-SECRET-X", 300, "2026-10-12 10:00:00", "UID-SECRET-1"),
		row("ORDER-SECRET-X", 300, "2026-10-12 10:00:00", "UID-SECRET-1"),
		row("ORDER-SECRET-Y", 300, "2026-10-15 09:00:00", "UID-SECRET-2"),
		row("ORDER-SECRET-Y", 300, "2026-10-15 09:00:00", "UID-SECRET-2"),
		row("ORDER-SECRET-Y", 300, "2026-10-15 09:00:00", "UID-SECRET-2"),
		row("ORDER-SECRET-Z", 300, "2026-10-15 10:00:00", "UID-SECRET-3"),
		row("ORDER-SECRET-Z", 300, "2026-10-15 10:00:05", "UID-SECRET-4"),
		row("ORDER-SECRET-W", 150, "2026-10-20 08:00:00", "UID-SECRET-5"),
		row("ORDER-SECRET-W", 150, "2026-10-20 08:00:00", "UID-SECRET-5"),
		row("ORDER-SECRET-P", 300, "2026-10-21 08:00:00", "UID-SECRET-6"),
		row("ORDER-SECRET-Q", 300, "2026-11-10 08:00:00", "UID-SECRET-7"),
		row("ORDER-SECRET-R", 300, "2026-11-20 08:00:00", "UID-SECRET-8"),
	}
}

// sumTotals 让假网易在回复里给 total_diamonds（全部行的 point 之和）和 total_points（按订单号去重后之和）。
func sumTotals(in []string) string {
	var all, dedup int
	seen := map[string]bool{}
	for _, r := range in {
		var o struct {
			ID    string `json:"app_orderid"`
			Point int    `json:"point"`
		}
		_ = json.Unmarshal([]byte(r), &o)
		all += o.Point
		if !seen[o.ID] {
			seen[o.ID] = true
			dedup += o.Point
		}
	}
	return fmt.Sprintf(`,"total_diamonds":%d,"total_points":"%d"`, all, dedup)
}

func newDupRunRows(t *testing.T, rows []string, perReply int, totals ...func([]string) string) *testRun {
	tr := newDupRun(t, perReply)
	tr.fake.incomes = dupIncomes(t, rows, perReply, totals...)
	return tr
}

// 按平台的身份重复、四项相同的几种：逐键相同和别的键不同分开数；倍数、北京日期、付费类型、钻石数、和价格的关系；网易给的
// 两个合计和几种算法对照；分两段时间各取一遍，对照出重复只在前一段。
func TestDupOrdersIdentityDuplicates(t *testing.T) {
	tr := newDupRunRows(t, identityDupRows(), 0, sumTotals)
	if code := tr.run(t, "--dup-orders", dupPE, "--range", "2026-10-09~2026-11-04", "--range", "2026-11-05~"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.dupReport(t)
	for _, want := range []string{
		"时段（北京日期）：分 2 段各取一遍——2026-10-09 至 2026-11-04（27 天）、2026-11-05 至 2026-12-08（34 天）。",
		"    时段 2026-10-09 至 2026-11-04（27 天）：",
		"行数 10；网易说的总数 10；不重复的订单号 5 个，不重复的（订单号，付费类型）5 个；没有订单号的行 0。",
		"出现不止一次的订单号 4 个：原始行逐键完全相同的 3 个，有不同的 1 个。",
		"按平台的身份（订单号，付费类型）出现不止一次的 4 个（多出 5 行）：",
		"相同的 4 个——平台把每个并成一条、只算一次，网易的总数按行算，平台拿行数和总数比，对得上；四项不同的 0 个",
		"四项相同的里，原始行逐键相同的 3 个，别的键有不同的 1 个。",
		"重复的倍数（四项相同的）：2 行的 3 个，3 行的 1 个。",
		"按北京日期（四项相同的，共 3 天）：2026-10-12 1 个，2026-10-15 2 个，2026-10-20 1 个。",
		"按付费类型（四项相同的）：付费钻石 4 个。",
		"钻石数（四项相同的，同一身份各行一样）：每行 300 的 3 个，每行 150 的 1 个。",
		"各行之和等于价格的 1 个（一份拆成了几行），每行都等于价格、和是价格乘行数的 3 个（同一份给了几遍，或者一笔买了几份），别的 0 个，没有价格或钻石数不是整数的 0 个。",
		"四项相同、别的键有不同的（共 1 个，列前 1 个）：",
		"ship_time：不同（2026-10-15 10:00:00 / 2026-10-15 10:00:05）",
		"app_uid：不同（代号 A / B）",
		"price：相同",
		"网易给的：count 10，total_diamonds 2700，total_points 1350。",
		"行数 10，去重后的条数 5，全部行之和 2700，去重后之和 1350，付费钻石全部行之和 2700，付费钻石去重后之和 1350",
		"对照：count = 行数；total_diamonds = 全部行之和、付费钻石全部行之和、付费钻石不含退款全部行之和；total_points = 去重后之和、付费钻石去重后之和、付费钻石不含退款去重后之和。",
		"    时段 2026-11-05 至 2026-12-08（34 天）：",
		"按平台的身份（订单号，付费类型）出现不止一次的：没有。",
		"对照：count = 行数、去重后的条数；total_diamonds = 全部行之和、",
		"各时段对照：",
		"2026-10-09 至 2026-11-04（27 天）：行数 10，网易说的总数 10，不重复的（订单号，付费类型）5 个，按身份重复的 4 个（四项相同的 4 个，其中逐键相同的 3 个）。",
		"2026-11-05 至 2026-12-08（34 天）：行数 2，网易说的总数 2，不重复的（订单号，付费类型）2 个，按身份重复的 0 个（四项相同的 0 个，其中逐键相同的 0 个）。",
		"报告里一处也没有出现。",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
	assertNoSecrets(t, text, dupPE, dupPC, "ORDER-", "UID-")
}

// 网易的两个合计：没有这两个字段、格式不认识时照实写；拆开取时各段相加，说明是相加的。
func TestDupOrdersUpstreamTotals(t *testing.T) {
	odd := func([]string) string { return `,"total_diamonds":"abc","total_points":12345` }
	tr := newDupRunRows(t, identityDupRows(), 0, odd)
	if code := tr.run(t, "--dup-orders", dupPE, "--range", "2026-10-09~2026-11-04"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	if text := tr.dupReport(t); !strings.Contains(text, "网易给的：count 10，total_diamonds 格式不认识（字符串），total_points 12345。") ||
		!strings.Contains(text, "对照：count = 行数；total_points 哪一种都对不上。") {
		t.Errorf("%s", text)
	}
	tr = newDupRunRows(t, identityDupRows(), 4, sumTotals)
	if code := tr.run(t, "--dup-orders", dupPE, "--range", "2026-10-09~2026-11-04"); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	text := tr.dupReport(t)
	for _, want := range []string{
		"网易说的总数 整段说 10 条（给的不够，拆开了），拆开后各段说的合计 10 条",
		"网易给的（拆成 ",
		"段，各段回复里的数相加）：count 10，total_diamonds 2700，",
		"按平台的身份（订单号，付费类型）出现不止一次的 4 个（多出 5 行）：",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
	assertNoSecrets(t, text, dupPE, dupPC, "ORDER-", "UID-")
}
