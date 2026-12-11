package api

import (
	"bytes"
	"encoding/csv"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"arris/internal/catalog"
)

// flowEnv 在组件环境上再加一个跟谁都没关系的组件「隐藏作品」（账号 2，手机版），以及 2027-01-10 至 01-14 的流水：
//
//	齿轮工坊 手机版  01-10：3 单 900 钻（退款 300）；01-12：2 单 600 钻
//	齿轮工坊 电脑版  01-12：1 单 400 钻
//	核心前置库 手机版（跳过拉取）01-12：5 单 5000 钻——跳过的平台不算
//	田园厨房 手机版  01-11：4 单 1200 钻；01-14：1 单 100 钻
//	隐藏作品 手机版  01-13：7 单 7000 钻
//
// 分成比例只有齿轮工坊有（Frank 60% / 小明 40%），所以成员小明能看到的只有齿轮工坊。
type flowEnv struct {
	*componentEnv
	hidden int64
}

func newFlowEnv(t *testing.T) *flowEnv {
	e := &flowEnv{componentEnv: newComponentEnv(t)}
	e.hidden = e.addComponent(e.acct2, itemHidden, "隐藏作品", catalog.PlatformPE)
	e.addFlow(e.gear, "pe", "2027-01-10", 3, 900, 300)
	e.addFlow(e.gear, "pe", "2027-01-12", 2, 600, 0)
	e.addFlow(e.gear, "pc", "2027-01-12", 1, 400, 0)
	e.addFlow(e.lib, "pe", "2027-01-12", 5, 5000, 0)
	e.addFlow(e.kitchen, "pe", "2027-01-11", 4, 1200, 0)
	e.addFlow(e.kitchen, "pe", "2027-01-14", 1, 100, 0)
	e.addFlow(e.hidden, "pe", "2027-01-13", 7, 7000, 0)
	return e
}

const week = "from=2027-01-09&to=2027-01-15"

// netByDay 把每日序列缩成 "日期:净钻石" 的列表，只列非 0 的日子（并检查序列是逐日连续的）。
func netByDay(t *testing.T, points []dayPointView, from, to string) string {
	t.Helper()
	if len(points) == 0 || points[0].Day != from || points[len(points)-1].Day != to {
		t.Fatalf("序列应覆盖 %s 至 %s：%+v", from, to, points)
	}
	var parts []string
	for _, p := range points {
		if p.NetDiamonds != 0 || p.OrderCount != 0 {
			parts = append(parts, fmt.Sprintf("%s:%d", p.Day[5:], p.NetDiamonds))
		}
	}
	return strings.Join(parts, " ")
}

func (e *flowEnv) daily(c *client, query string) []dayPointView {
	e.t.Helper()
	var points []dayPointView
	c.get("/api/flow/daily?" + query).wantStatus(http.StatusOK).decode(&points)
	return points
}

func TestFlowDailyFillsGapsAndFilters(t *testing.T) {
	e := newFlowEnv(t)
	points := e.daily(e.c, week)
	if len(points) != 7 {
		t.Fatalf("7 天每天一项：%+v", points)
	}
	// 没有数据的日子补 0；同一天各组件、各平台相加；跳过拉取的平台不算。
	if points[0] != (dayPointView{Day: "2027-01-09"}) || points[6] != (dayPointView{Day: "2027-01-15"}) {
		t.Fatalf("没有数据的日子应全 0：%+v", points)
	}
	if points[1] != (dayPointView{Day: "2027-01-10", OrderCount: 3, RefundCount: 1, GrossDiamonds: 900, RefundDiamonds: 300, NetDiamonds: 600}) {
		t.Fatalf("01-10：%+v", points[1])
	}
	if points[3] != (dayPointView{Day: "2027-01-12", OrderCount: 3, GrossDiamonds: 1000, NetDiamonds: 1000}) {
		t.Fatalf("01-12（齿轮工坊两个平台，前置库跳过）：%+v", points[3])
	}
	if got := netByDay(t, points, "2027-01-09", "2027-01-15"); got != "01-10:600 01-11:1200 01-12:1000 01-13:7000 01-14:100" {
		t.Fatalf("全部：%s", got)
	}
	// 按平台、按账号、按组件筛。
	for query, want := range map[string]string{
		"&platform=pc":                                  "01-12:400",
		"&platform=pe":                                  "01-10:600 01-11:1200 01-12:600 01-13:7000 01-14:100",
		"&account_id=" + itoa(e.acct2):                  "01-11:1200 01-13:7000 01-14:100",
		"&component_id=" + itoa(e.gear):                 "01-10:600 01-12:1000",
		"&component_id=" + itoa(e.lib):                  "", // 只有跳过拉取的平台
		"&account_id=" + itoa(e.acct1) + "&platform=pc": "01-12:400",
	} {
		if got := netByDay(t, e.daily(e.c, week+query), "2027-01-09", "2027-01-15"); got != want {
			t.Errorf("%s：%s, want %s", query, got, want)
		}
	}
	// 一天也行；正好 366 天也行。
	if got := netByDay(t, e.daily(e.c, "from=2027-01-13&to=2027-01-13"), "2027-01-13", "2027-01-13"); got != "01-13:7000" {
		t.Fatalf("一天：%s", got)
	}
	if n := len(e.daily(e.c, "from=2026-01-16&to=2027-01-16")); n != 366 {
		t.Fatalf("366 天：%d", n)
	}
}

func TestFlowQueryValidation(t *testing.T) {
	e := newFlowEnv(t)
	for _, path := range []string{"/api/flow/daily", "/api/flow/components", "/api/flow/export"} {
		for query, detail := range map[string]string{
			"from=2026-01-15&to=2027-01-16": "日期范围不能超过 366 天", // 367 天
			"from=2027-01-15&to=2027-01-14": "开始日期不能晚于结束日期",
			"to=2027-01-14":                 "",
			"from=2027-01-14":               "",
			"from=2027-1-9&to=2027-01-15":   "",
			"from=2027-02-29&to=2027-03-01": "", // 2027 年不是闰年
			week + "&platform=ios":          "",
			week + "&component_id=0":        "",
			week + "&component_id=abc":      "",
			week + "&account_id=-1":         "",
		} {
			r := e.c.get(path + "?" + query)
			got := r.wantError(http.StatusBadRequest, "invalid_input")
			if detail != "" && got.Detail != detail {
				t.Errorf("%s?%s：%s", path, query, got.Detail)
			}
		}
	}
}

func TestFlowComponents(t *testing.T) {
	e := newFlowEnv(t)
	var list []componentFlowView
	r := e.c.get("/api/flow/components?" + week).wantStatus(http.StatusOK)
	r.decode(&list)
	// 按净钻石从多到少；只有跳过拉取平台的核心前置库不返回。
	if len(list) != 3 || list[0].ComponentID != e.hidden || list[1].ComponentID != e.gear || list[2].ComponentID != e.kitchen {
		t.Fatalf("组件流水：%s", r.body)
	}
	gear := list[1]
	if gear.Name != "齿轮工坊" || gear.ItemID != itemGear || gear.AccountID != e.acct1 || gear.AccountLabel != "账号 1" || !gear.HasShares {
		t.Fatalf("齿轮工坊：%+v", gear)
	}
	if len(gear.Platforms) != 2 || gear.Platforms[0].Platform != "pe" || gear.Platforms[1].Platform != "pc" {
		t.Fatalf("平台：%+v", gear.Platforms)
	}
	if gear.Platforms[0].Totals != (totalsView{OrderCount: 5, RefundCount: 1, GrossDiamonds: 1500, RefundDiamonds: 300, NetDiamonds: 1200}) ||
		gear.Platforms[1].Totals != (totalsView{OrderCount: 1, GrossDiamonds: 400, NetDiamonds: 400}) ||
		gear.Totals != (totalsView{OrderCount: 6, RefundCount: 1, GrossDiamonds: 1900, RefundDiamonds: 300, NetDiamonds: 1600}) {
		t.Fatalf("合计：%+v", gear)
	}
	if gear.Platforms[0].Sync == nil || gear.Platforms[0].Sync.Failures != 2 || gear.Platforms[1].Sync == nil || gear.Platforms[1].Sync.LastAttemptAt != 0 {
		t.Fatalf("拉取状态：%+v", gear.Platforms)
	}
	if list[2].HasShares || list[2].AccountLabel != "账号 2" || list[2].Totals.NetDiamonds != 1300 {
		t.Fatalf("田园厨房：%+v", list[2])
	}
	// 和按天序列对得上。
	var sum int64
	for _, c := range list {
		sum += c.Totals.NetDiamonds
	}
	var daySum int64
	for _, p := range e.daily(e.c, week) {
		daySum += p.NetDiamonds
	}
	if sum != daySum || sum != 9900 {
		t.Fatalf("按组件合计 %d，按天合计 %d", sum, daySum)
	}

	// has_shares 看这段时间的最后一天：齿轮工坊的比例 2026-01-01 才开始。
	e.c.get("/api/flow/components?from=2025-12-01&to=2025-12-31").decode(&list)
	for _, c := range list {
		if c.HasShares || c.Totals.NetDiamonds != 0 {
			t.Fatalf("2025 年 12 月：%+v", c)
		}
	}
	// 筛平台：只剩电脑版。
	e.c.get("/api/flow/components?" + week + "&platform=pc").decode(&list)
	if len(list) != 1 || list[0].ComponentID != e.gear || len(list[0].Platforms) != 1 || list[0].Totals.NetDiamonds != 400 {
		t.Fatalf("只看电脑版：%+v", list)
	}
	e.c.get("/api/flow/components?" + week + "&account_id=" + itoa(e.acct2)).decode(&list)
	if len(list) != 2 || list[0].ComponentID != e.hidden {
		t.Fatalf("只看账号 2：%+v", list)
	}
}

// 只有 income.view.own 的人：只看与自己有关的组件；看不到的组件和不存在的组件回答完全一样；
// 没绑定成员也没有授权的什么都看不到；响应里没有任何成员的比例。
func TestFlowDataScope(t *testing.T) {
	e := newFlowEnv(t)
	walter := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))

	if got := netByDay(t, e.daily(walter, week), "2027-01-09", "2027-01-15"); got != "01-10:600 01-12:1000" {
		t.Fatalf("小明只看得到有分成的齿轮工坊：%s", got)
	}
	r := walter.get("/api/flow/components?" + week).wantStatus(http.StatusOK)
	var list []componentFlowView
	r.decode(&list)
	if len(list) != 1 || list[0].ComponentID != e.gear || list[0].Totals.NetDiamonds != 1600 {
		t.Fatalf("小明的组件流水：%s", r.body)
	}
	if strings.Contains(string(r.body), "ratio") || strings.Contains(string(r.body), "member") {
		t.Fatalf("不该带出成员的比例：%s", r.body)
	}
	// 按账号、按平台筛只在能看的范围里筛。
	if got := netByDay(t, e.daily(walter, week+"&account_id="+itoa(e.acct2)), "2027-01-09", "2027-01-15"); got != "" {
		t.Fatalf("账号 2 下没有小明能看的组件：%s", got)
	}

	// 试探：看不到的组件（田园厨房、隐藏作品）、跳过拉取的、不存在的组件，三个接口的回答逐字节相同。
	for _, path := range []string{"/api/flow/daily", "/api/flow/components", "/api/flow/export"} {
		probe := func(id int64) *response {
			return walter.get(path + "?" + week + "&component_id=" + itoa(id)).wantStatus(http.StatusOK)
		}
		missing := probe(999999)
		for _, id := range []int64{e.kitchen, e.hidden, e.lib} {
			if got := probe(id); !bytes.Equal(got.body, missing.body) || !sameHeaders(got.header, missing.header) {
				t.Fatalf("%s 组件 %d 的回答与不存在的组件不同：\n%s\n%s", path, id, got.body, missing.body)
			}
		}
		if path == "/api/flow/components" && string(missing.body) != "[]\n" {
			t.Fatalf("看不到时是空列表：%q", missing.body)
		}
	}

	// 负责的组件也能看；单独授权的也能看。
	e.setOwner(e.hidden, memberWalter)
	if got := netByDay(t, e.daily(walter, week), "2027-01-09", "2027-01-15"); got != "01-10:600 01-12:1000 01-13:7000" {
		t.Fatalf("加上负责的隐藏作品：%s", got)
	}
	visitor := e.makeUser("laowu", userOpts{roles: []string{"visitor"}})
	e.grant(visitor.ID, e.kitchen)
	cv := e.loggedIn(visitor)
	if got := netByDay(t, e.daily(cv, week), "2027-01-09", "2027-01-15"); got != "01-11:1200 01-14:100" {
		t.Fatalf("访客只看得到授权的田园厨房：%s", got)
	}

	// 没绑定成员、没有授权：全 0、空列表、只有表头。
	floating := e.loggedIn(e.makeUser("floating", userOpts{roles: []string{"member"}}))
	if got := netByDay(t, e.daily(floating, week), "2027-01-09", "2027-01-15"); got != "" {
		t.Fatalf("没绑定成员的应什么都看不到：%s", got)
	}
	floating.get("/api/flow/components?" + week).wantStatus(http.StatusOK).decode(&list)
	if len(list) != 0 {
		t.Fatalf("%+v", list)
	}
	rows := readCSV(t, floating.get("/api/flow/export?"+week).wantStatus(http.StatusOK))
	if len(rows) != 1 {
		t.Fatalf("只有表头：%v", rows)
	}

	// 没有流水权限的：403（自动检查也覆盖了，这里确认 items.view 不算）。
	e.makeRole("catalog", "items.view")
	e.loggedIn(e.makeUser("cat", userOpts{roles: []string{"catalog"}})).get("/api/flow/daily?"+week).
		wantError(http.StatusForbidden, "forbidden")
}

// readCSV 检查导出文件的格式（UTF-8 BOM、CRLF），解析出全部行（第一行是表头）。
func readCSV(t *testing.T, r *response) [][]string {
	t.Helper()
	if ct := r.header.Get("Content-Type"); ct != "text/csv; charset=utf-8" {
		t.Fatalf("Content-Type = %q", ct)
	}
	if !bytes.HasPrefix(r.body, []byte{0xEF, 0xBB, 0xBF}) {
		t.Fatalf("应以 UTF-8 BOM 开头：%q", r.body[:min(len(r.body), 8)])
	}
	body := r.body[3:]
	if !bytes.HasSuffix(body, []byte("\r\n")) || bytes.Count(body, []byte("\n")) != bytes.Count(body, []byte("\r\n")) {
		t.Fatalf("行尾应是 CRLF：%q", body)
	}
	rows, err := csv.NewReader(bytes.NewReader(body)).ReadAll()
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(rows[0], ",") != "日期,网易账号,组件,作品 ID,平台,订单数,退款单数,总钻石,退款钻石,净钻石" {
		t.Fatalf("表头：%v", rows[0])
	}
	return rows
}

func TestFlowExportCSV(t *testing.T) {
	e := newFlowEnv(t)
	r := e.c.get("/api/flow/export?" + week).wantStatus(http.StatusOK)
	if cd := r.header.Get("Content-Disposition"); cd != `attachment; filename="flow_2027-01-09_2027-01-15.csv"; `+
		`filename*=UTF-8''%E6%B5%81%E6%B0%B4_2027-01-09_2027-01-15.csv` {
		t.Fatalf("Content-Disposition = %q", cd)
	}
	wantHeader(t, r, "Cache-Control", "no-store")
	rows := readCSV(t, r)
	got := make([]string, 0, len(rows)-1)
	for _, row := range rows[1:] {
		got = append(got, strings.Join(row, ","))
	}
	// 每个"组件 × 平台"每天一行，只列有数字的日子；同一天按账号顺序、组件、手机版在前；跳过拉取的平台不导出。
	// 作品 ID 前面有个制表符：不然 Excel 把 19 位数字当数字，只留 15 位有效数字。
	want := []string{
		"2027-01-10,账号 1,齿轮工坊,\t" + itemGear + ",手机版,3,1,900,300,600",
		"2027-01-11,账号 2,田园厨房,\t" + itemKitchen + ",手机版,4,0,1200,0,1200",
		"2027-01-12,账号 1,齿轮工坊,\t" + itemGear + ",手机版,2,0,600,0,600",
		"2027-01-12,账号 1,齿轮工坊,\t" + itemGear + ",电脑版,1,0,400,0,400",
		"2027-01-13,账号 2,隐藏作品,\t" + itemHidden + ",手机版,7,0,7000,0,7000",
		"2027-01-14,账号 2,田园厨房,\t" + itemKitchen + ",手机版,1,0,100,0,100",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("导出：\n%q\nwant\n%q", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// 同样的筛选条件。
	rows = readCSV(t, e.c.get("/api/flow/export?"+week+"&platform=pc").wantStatus(http.StatusOK))
	if len(rows) != 2 || rows[1][4] != "电脑版" {
		t.Fatalf("只导出电脑版：%v", rows)
	}

	// 公式注入：作品名来自网易、账号名由管理员填写，以 = + - @ 开头的都要转义成纯文本。
	if _, err := e.conn.Exec(`UPDATE netease_accounts SET label = '+账号 2' WHERE id = ?`, e.acct2); err != nil {
		t.Fatal(err)
	}
	e.addComponent(e.acct2, itemHidden, `=HYPERLINK("http://evil.test","点我")`, catalog.PlatformPE) // 网易侧改名
	e.addComponent(e.acct2, itemKitchen, "@SUM(1,2)", catalog.PlatformPE)
	e.addComponent(e.acct1, itemGear, "-齿轮, \"工坊\"", catalog.PlatformPE)
	rows = readCSV(t, e.c.get("/api/flow/export?"+week).wantStatus(http.StatusOK))
	for _, row := range rows[1:] {
		for i, cell := range row {
			if cell != "" && strings.ContainsRune("=+-@", rune(cell[0])) {
				t.Fatalf("第 %d 列没有转义：%q（%v）", i, cell, row)
			}
		}
	}
	if rows[1][2] != `'-齿轮, "工坊"` || rows[2][1] != "'+账号 2" || rows[2][2] != "'@SUM(1,2)" ||
		rows[5][2] != `'=HYPERLINK("http://evil.test","点我")` {
		t.Fatalf("转义后的内容：%v", rows)
	}

	// 只导出自己能看的：小明只有齿轮工坊。
	walter := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	rows = readCSV(t, walter.get("/api/flow/export?"+week).wantStatus(http.StatusOK))
	if len(rows) != 4 {
		t.Fatalf("小明的导出：%v", rows)
	}
	for _, row := range rows[1:] {
		if row[3] != "\t"+itemGear {
			t.Fatalf("导出了看不到的组件：%v", row)
		}
	}
	if csvItemID("12=3") != "12=3" || csvItemID("=1") != "'=1" || csvItemID("") != "" {
		t.Fatal("不是纯数字的作品 ID 按普通文本转义")
	}
}

// 第 14 条：全角的 ＝＋－＠ 开头、空白（空格、制表符、换行、全角空格、不换行空格）开头的也当公式转义；别的照旧。
func TestCSVTextGuardsWidePrefixesAndLeadingSpace(t *testing.T) {
	for in, want := range map[string]string{
		"＝HYPERLINK(\"http://evil.test\")": "'＝HYPERLINK(\"http://evil.test\")",
		"＋1":                               "'＋1",
		"－1":                               "'－1",
		"＠SUM(1,2)":                        "'＠SUM(1,2)",
		" =1+1":                            "' =1+1",
		"\t=1+1":                           "'\t=1+1",
		"\r=1+1":                           "'\r=1+1",
		"\n=1+1":                           "'\n=1+1",
		"　=1+1":                            "'　=1+1",
		" =1+1":                            "' =1+1",
		"=1":                               "'=1",
		"齿轮工坊":                             "齿轮工坊",
		"账号 1":                             "账号 1",
		"1=1":                              "1=1",
		"":                                 "",
	} {
		if got := csvText(in); got != want {
			t.Errorf("csvText(%q) = %q, want %q", in, got, want)
		}
	}
}

// 导出的每一行是一个"组件 × 平台"：作品 ID 是这个平台上的作品自己的（电脑版那一行是电脑版的 ID），拿去网易对账用。
func TestFlowExportUsesEachPlatformsItemID(t *testing.T) {
	e := newAdminEnv(t)
	acct := e.addAccount("账号 1", 0)
	const pe, pc = "4620000000000001375", "4620000000000009375"
	id := e.addMergedComponent(acct, pe, pc, "齿轮工坊")
	e.addFlow(id, "pe", "2027-01-10", 1, 300, 0)
	e.addFlow(id, "pc", "2027-01-10", 2, 600, 0)
	rows := readCSV(t, e.c.get("/api/flow/export?from=2027-01-10&to=2027-01-10").wantStatus(http.StatusOK))
	if len(rows) != 3 || rows[1][3] != "\t"+pe || rows[1][4] != "手机版" || rows[2][3] != "\t"+pc || rows[2][4] != "电脑版" {
		t.Fatalf("导出：%q", rows)
	}
	// 按组件的合计仍给组件的主 ID。
	var flows []componentFlowView
	e.c.get("/api/flow/components?from=2027-01-10&to=2027-01-10").wantStatus(http.StatusOK).decode(&flows)
	if len(flows) != 1 || flows[0].ItemID != pe {
		t.Fatalf("按组件：%+v", flows)
	}
}
