package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
)

// settleEnv 照 internal/ledger 测试里的那组数字（service_test.go 的 newWorld）搭一个结算环境，
// 算出来的钱因此可以和 ledger 的测试逐分对照：
//
//	三个网易账号「账号 1/2/3」；成员甲、乙、丙就是 Frank、小明、司马某，丁是新建的；
//	账号 1：齿轮工坊（手机版 1,932,400 钻 + 电脑版 412,800 钻，甲 40% / 乙 40% / 丙 20%）、没登记的作品（78,000）；
//	账号 2：田园厨房（986,300，乙 60% / 丁 40%）、旅行背包（524,900，丙 100%）、没登记的作品（90,500）；
//	账号 3：星辉矿业（301,200，甲 50% / 丁 50%）、方块家具（110,400，丁 100%）、没登记的作品（27,300）。
//
// 流水都在 2026-11-01（每个 10 单），比例从 2026-03-01 起；另有齿轮工坊手机版 2026-11-22 的 999,999 钻，
// 落在 2026-11 结算期（10-23 至 11-21）之外。测试时钟的"今天"是 2027-01-15，2026-11 已经结束。
// 管理员 frank 绑定的是甲。
type settleEnv struct {
	*adminEnv
	acct      map[string]int64
	member    map[string]int64
	component map[string]int64 // "账号 1/齿轮工坊" → 组件
}

func newSettleEnv(t *testing.T) *settleEnv {
	e := &settleEnv{adminEnv: newAdminEnv(t), acct: map[string]int64{}, component: map[string]int64{},
		member: map[string]int64{"甲": memberFrank, "乙": memberWalter, "丙": memberSM}}
	for i, label := range []string{"账号 1", "账号 2", "账号 3"} {
		e.acct[label] = e.addAccount(label, i)
	}
	ding, err := e.cat.CreateMember(e.ctx, "丁", nil)
	if err != nil {
		t.Fatal(err)
	}
	e.member["丁"] = ding.ID
	items := map[string]string{}
	add := func(account, platform, name string, net int64) {
		key := account + "/" + name
		item, ok := items[key]
		if !ok {
			item = fmt.Sprintf("46%017d", len(items)+1)
			items[key] = item
		}
		e.component[key] = e.addComponent(e.acct[account], item, name, platform)
		e.addFlow(e.component[key], platform, "2026-11-01", 10, net, 0)
	}
	add("账号 1", "pe", "齿轮工坊", 1_932_400)
	add("账号 1", "pc", "齿轮工坊", 412_800)
	add("账号 1", "pe", "没登记的作品", 78_000)
	add("账号 2", "pe", "田园厨房", 986_300)
	add("账号 2", "pe", "旅行背包", 524_900)
	add("账号 2", "pe", "没登记的作品", 90_500)
	add("账号 3", "pe", "星辉矿业", 301_200)
	add("账号 3", "pe", "方块家具", 110_400)
	add("账号 3", "pe", "没登记的作品", 27_300)
	e.setShares(e.component["账号 1/齿轮工坊"], "2026-03-01", e.share("甲", 4000), e.share("乙", 4000), e.share("丙", 2000))
	e.setShares(e.component["账号 2/田园厨房"], "2026-03-01", e.share("乙", 6000), e.share("丁", 4000))
	e.setShares(e.component["账号 2/旅行背包"], "2026-03-01", e.share("丙", 10000))
	e.setShares(e.component["账号 3/星辉矿业"], "2026-03-01", e.share("甲", 5000), e.share("丁", 5000))
	e.setShares(e.component["账号 3/方块家具"], "2026-03-01", e.share("丁", 10000))
	e.addFlow(e.component["账号 1/齿轮工坊"], "pe", "2026-11-22", 1, 999_999, 0)
	e.coverFlows("2026-10-23", "2026-11-21") // 和调度器一样，2026-11 每一天都拉过（计算前的把关才不拦）
	return e
}

// coverFlows 给每个"组件 × 平台"在 [from, to] 里还没有流水行的日子补一行全 0（拉过、确实没有订单），时间取测试时钟：
// 都在这些日子结束以后，算拉全了。已有的行不动。
func (h *harness) coverFlows(from, to string) {
	h.t.Helper()
	for _, d := range bjtime.Range(bjtime.MustParse(from), bjtime.MustParse(to)) {
		if _, err := h.conn.Exec(`INSERT OR IGNORE INTO flow_daily (listing_id, day, fetched_at) SELECT id, ?, ? FROM listings`,
			string(d), h.clock.Now().Unix()); err != nil {
			h.t.Fatal(err)
		}
	}
}

func (e *settleEnv) share(member string, bps int) catalog.ShareInput {
	return catalog.ShareInput{MemberID: e.member[member], RatioBps: bps}
}

func (e *settleEnv) periodPath(id int64, rest ...string) string {
	return "/api/periods/" + itoa(id) + strings.Join(rest, "")
}

func (e *settleEnv) bankPath(periodID int64, account, platform string) string {
	return e.periodPath(periodID, "/accounts/", itoa(e.acct[account]), "/", platform)
}

func (e *settleEnv) createPeriod(c *client, year, month int) periodView {
	e.t.Helper()
	var p periodView
	c.post("/api/periods", map[string]any{"year": year, "month": month}).wantStatus(http.StatusOK).decode(&p)
	return p
}

// setBank 录入到账金额（fen 为 nil 是清除），成功时是 204、没有响应体。
func (e *settleEnv) setBank(c *client, periodID int64, account, platform string, fen any) {
	e.t.Helper()
	r := c.do(http.MethodPut, e.bankPath(periodID, account, platform), map[string]any{"bank_amount_fen": fen})
	r.wantStatus(http.StatusNoContent)
	if len(r.body) != 0 {
		e.t.Fatalf("204 不该有响应体：%q", r.body)
	}
}

func (e *settleEnv) detail(c *client, id int64) periodDetailView {
	e.t.Helper()
	var d periodDetailView
	c.get(e.periodPath(id)).wantStatus(http.StatusOK).decode(&d)
	return d
}

func (e *settleEnv) periods(c *client) []periodSummaryView {
	e.t.Helper()
	var list []periodSummaryView
	c.get("/api/periods").wantStatus(http.StatusOK).decode(&list)
	return list
}

func (e *settleEnv) calculate(c *client, id int64) calcResultView {
	e.t.Helper()
	var res calcResultView
	c.post(e.periodPath(id, "/calculate"), nil).wantStatus(http.StatusOK).decode(&res)
	return res
}

// earnedBy 把成员应得缩成 "名字:金额" 的列表（按成员 id）。
func earnedBy(shares []memberShareView) string {
	var parts []string
	for _, m := range shares {
		parts = append(parts, fmt.Sprintf("%s:%d", m.MemberName, m.EarnedFen))
	}
	return strings.Join(parts, " ")
}

func (e *settleEnv) accountRow(d periodDetailView, account, platform string) accountRowView {
	e.t.Helper()
	for _, r := range d.Accounts {
		if r.AccountID == e.acct[account] && r.Platform == platform {
			return r
		}
	}
	e.t.Fatalf("没有 %s/%s 这一行：%+v", account, platform, d.Accounts)
	return accountRowView{}
}

func (e *settleEnv) record(d periodDetailView, key, platform string) recordRowView {
	e.t.Helper()
	for _, r := range d.Records {
		if r.ComponentID == e.component[key] && r.Platform == platform {
			return r
		}
	}
	e.t.Fatalf("没有 %s/%s 这一行：%+v", key, platform, d.Records)
	return recordRowView{}
}

func eqFen(p *int64, want int64) bool { return p != nil && *p == want }

// jsonKeys 返回一个 JSON 对象的键（排好序）。
func jsonKeys(t *testing.T, raw json.RawMessage) []string {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatalf("%s: %v", raw, err)
	}
	var keys []string
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func wantKeys(t *testing.T, what string, raw json.RawMessage, want ...string) {
	t.Helper()
	want = slices.Clone(want) // 调用方可能传的是共用的切片（jobKeys...），不就地排序
	slices.Sort(want)
	if got := jsonKeys(t, raw); !slices.Equal(got, want) {
		t.Fatalf("%s 的字段：%v\nwant %v", what, got, want)
	}
}

// 一条完整的结算流程：建结算期 → 录各账号各平台的到账 → 计算 → 详情里的应得与 ledger 的测试分文不差 →
// 改到账金额后这一行原来的计算作废 → 重算；算完以后回补改了流水，已计算的行仍是定格的数字。
func TestPeriodSettlementFlow(t *testing.T) {
	e := newSettleEnv(t)

	p := e.createPeriod(e.c, 2026, 11)
	if p.Year != 2026 || p.Month != 11 || p.StartDay != "2026-10-23" || p.EndDay != "2026-11-21" || p.SettlementDay != 21 ||
		p.Notes != "" || p.CreatedAt != e.clock.Now().Unix() || p.ID == 0 {
		t.Fatalf("新建的结算期：%+v", p)
	}
	e.wantAudit(e.admin, "income.period_created", "2026-11", `{"end_day":"2026-11-21","start_day":"2026-10-23"}`)
	target := itoa(p.ID)

	// 还没录到账：待录入；"账号 × 平台"四行，都是实时数字。没设分成比例的 3 件不一行一行列出（b53：只列有分成的组件）。
	d := e.detail(e.c, p.ID)
	if d.Status != "pending" || d.BankTotalFen != 0 || d.CompanyFen != 0 || len(d.Accounts) != 4 || len(d.Records) != 6 ||
		len(d.MemberShares) != 0 || d.Progress != (periodProgressView{Rows: 4, Accounts: 3}) {
		t.Fatalf("还没录到账：%+v", d)
	}
	for _, c := range []struct {
		account, platform string
		total, registered int64
	}{{"账号 1", "pe", 2_010_400, 1_932_400}, {"账号 1", "pc", 412_800, 412_800}, {"账号 2", "pe", 1_601_700, 1_511_200},
		{"账号 3", "pe", 438_900, 411_600}} {
		if r := e.accountRow(d, c.account, c.platform); r.TotalDiamonds != c.total || r.RegisteredDiamonds != c.registered ||
			r.BankAmountFen != nil || r.DistributableFen != nil || r.CalculatedAt != 0 || r.AccountLabel != c.account || !r.AccountActive {
			t.Errorf("%s/%s：%+v", c.account, c.platform, r)
		}
	}
	// 网易账号停用了：这一行带 account_active=false（界面据此说明流水检查的缺口从哪来）。
	if _, err := e.conn.Exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, e.acct["账号 3"]); err != nil {
		t.Fatal(err)
	}
	if r := e.accountRow(e.detail(e.c, p.ID), "账号 3", "pe"); r.AccountActive {
		t.Fatalf("停用的账号：%+v", r)
	}
	if _, err := e.conn.Exec(`UPDATE netease_accounts SET is_active = 1 WHERE id = ?`, e.acct["账号 3"]); err != nil {
		t.Fatal(err)
	}
	if d.Accounts[0].AccountID != e.acct["账号 1"] || d.Accounts[0].Platform != "pe" || d.Accounts[1].Platform != "pc" {
		t.Fatalf("账号按顺序、手机版在前：%+v", d.Accounts)
	}
	for _, r := range d.Records {
		if r.Frozen || r.EarnedFen != nil {
			t.Fatalf("还没计算，不该有定格的数字：%+v", r)
		}
	}

	// 录入三笔到账：账号 3 没录。
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	e.setBank(e.c, p.ID, "账号 1", "pc", 136_224)
	e.setBank(e.c, p.ID, "账号 2", "pe", 528_561)
	e.wantAudit(e.admin, "income.bank_amounts_set", target, fmt.Sprintf(
		`{"account_id":%d,"amount_fen":528561,"period":"2026-11","platform":"pe","previous_fen":null}`, e.acct["账号 2"]))
	if d = e.detail(e.c, p.ID); d.Status != "partial" || d.BankTotalFen != 1_328_217 || d.CompanyFen != 0 ||
		d.Progress != (periodProgressView{Rows: 4, Entered: 3, Accounts: 3, AccountsEntered: 2}) {
		t.Fatalf("录了还没算：%+v", d)
	}

	// 计算：与 ledger 的 TestCalculateDistributesPerAccountAndPlatform 分文不差。
	res := e.calculate(e.c, p.ID)
	if res.Rows != 3 || res.DistributableFen != 1_272_612 || res.CompanyFen != 55_605 || fmt.Sprint(res.ByMember) !=
		fmt.Sprint([]memberEarnedView{{1, "Frank", 309_566}, {2, "小明", 504_854}, {3, "司马某", 328_000}, {e.member["丁"], "丁", 130_192}}) {
		t.Fatalf("计算结果：%+v", res)
	}
	e.wantAudit(e.admin, "income.calculated", target, fmt.Sprintf(`{"company_fen":55605,"distributable_fen":1272612,`+
		`"members":[{"earned_fen":309566,"member_id":1},{"earned_fen":504854,"member_id":2},{"earned_fen":328000,"member_id":3},`+
		`{"earned_fen":130192,"member_id":%d}],"period":"2026-11","rows":3}`, e.member["丁"]))
	calculatedAt := e.clock.Now().Unix()

	d = e.detail(e.c, p.ID)
	if d.Status != "partial" || d.BankTotalFen != 1_328_217 || d.CompanyFen != 55_605 ||
		d.Progress != (periodProgressView{Rows: 4, Entered: 3, Calculated: 3, Accounts: 3, AccountsEntered: 2, CalculatedAt: calculatedAt}) {
		t.Fatalf("算完：%+v", d)
	}
	for _, c := range []struct {
		account, platform                   string
		bank, distributable, company, total int64
	}{{"账号 1", "pe", 663_432, 637_692, 25_740, 2_010_400}, {"账号 1", "pc", 136_224, 136_224, 0, 412_800},
		{"账号 2", "pe", 528_561, 498_696, 29_865, 1_601_700}} {
		r := e.accountRow(d, c.account, c.platform)
		if !eqFen(r.BankAmountFen, c.bank) || !eqFen(r.DistributableFen, c.distributable) || !eqFen(r.CompanyFen, c.company) ||
			r.TotalDiamonds != c.total || r.CalculatedAt != calculatedAt || r.EmailMasked != "" {
			t.Errorf("%s/%s：%+v", c.account, c.platform, r)
		}
	}
	if r := e.accountRow(d, "账号 3", "pe"); r.BankAmountFen != nil || r.CalculatedAt != 0 || r.TotalDiamonds != 438_900 {
		t.Fatalf("账号 3 没录：%+v", r)
	}
	if earnedBy(d.MemberShares) != "Frank:309566 小明:504854 司马某:328000 丁:130192" {
		t.Fatalf("成员应得：%s", earnedBy(d.MemberShares))
	}
	gearPE := e.record(d, "账号 1/齿轮工坊", "pe")
	if !gearPE.Frozen || !eqFen(gearPE.EarnedFen, 637_692) || len(gearPE.Shares) != 3 || gearPE.AccountLabel != "账号 1" ||
		gearPE.Name != "齿轮工坊" || gearPE.Totals.NetDiamonds != 1_932_400 || gearPE.Totals.OrderCount != 10 {
		t.Fatalf("齿轮工坊手机版：%+v", gearPE)
	}
	if r := e.record(d, "账号 2/旅行背包", "pe"); !eqFen(r.EarnedFen, 173_217) || !r.Frozen {
		t.Fatalf("旅行背包：%+v", r)
	}
	// 没登记的作品定格了流水、不分钱，不在 records 里列出（b53），账号那一行记着它的个数。
	for _, r := range d.Records {
		if r.ComponentID == e.component["账号 2/没登记的作品"] {
			t.Fatalf("没设分成的组件不该列出：%+v", r)
		}
	}
	if a := e.accountRow(d, "账号 2", "pe"); a.UnregisteredComponents != 1 {
		t.Fatalf("没设分成的组件个数：%+v", a)
	}
	if r := e.record(d, "账号 3/星辉矿业", "pe"); r.Frozen || r.EarnedFen != nil || len(r.Shares) != 2 {
		t.Fatalf("账号 3 没算，是实时数字：%+v", r)
	}
	// 每个成员的应得来自哪些"组件 × 平台"：与 ledger 的 TestComponentOnBothPlatformsSharesOneSetOfRatios 相同。
	wantItems := map[string]string{
		"Frank": "账号 1/pe/齿轮工坊/4000:255077 账号 1/pc/齿轮工坊/4000:54489",
		"小明":    "账号 1/pe/齿轮工坊/4000:255077 账号 1/pc/齿轮工坊/4000:54490 账号 2/pe/田园厨房/6000:195287",
		"司马某":   "账号 1/pe/齿轮工坊/2000:127538 账号 1/pc/齿轮工坊/2000:27245 账号 2/pe/旅行背包/10000:173217",
		"丁":     "账号 2/pe/田园厨房/4000:130192",
	}
	for _, m := range d.MemberShares {
		var parts []string
		var sum int64
		for _, it := range m.Items {
			if it.ComponentID == nil || *it.ComponentID != e.component[it.AccountLabel+"/"+it.Name] || it.AccountID == nil ||
				*it.AccountID != e.acct[it.AccountLabel] || it.RatioBps == nil || it.ItemID == "" {
				t.Fatalf("明细：%+v", it)
			}
			parts = append(parts, fmt.Sprintf("%s/%s/%s/%d:%d", it.AccountLabel, it.Platform, it.Name, *it.RatioBps, it.EarnedFen))
			sum += it.EarnedFen
		}
		if strings.Join(parts, " ") != wantItems[m.MemberName] || sum != m.EarnedFen || !eqFen(m.PaidFen, 0) || !eqFen(m.UnpaidFen, m.EarnedFen) {
			t.Errorf("%s 的明细：%s（合计 %d，已付 %v，未付 %v）", m.MemberName, strings.Join(parts, " "), sum, m.PaidFen, m.UnpaidFen)
		}
	}

	// 列表：与详情同一口径。管理员绑定的是甲。
	list := e.periods(e.c)
	if len(list) != 1 || list[0].ID != p.ID || list[0].Status != "partial" || list[0].NetDiamonds != 4_463_800 ||
		!eqFen(list[0].BankTotalFen, 1_328_217) || !eqFen(list[0].MyEarnedFen, 309_566) || list[0].Progress != d.Progress ||
		list[0].StartDay != "2026-10-23" || list[0].SettlementDay != 21 {
		t.Fatalf("列表：%+v", list)
	}

	// 改到账金额：这一行在定格的数据上按新金额 500,000 重新分配（可分配 471,749，田园厨房 307,892 按 60/40、旅行背包
	// 163,857），一直是已计算；别的行不动。
	e.setBank(e.c, p.ID, "账号 2", "pe", 500_000)
	e.wantAudit(e.admin, "income.bank_amounts_set", target, fmt.Sprintf(
		`{"account_id":%d,"amount_fen":500000,"company_fen":28251,"distributable_fen":471749,"members":[{"earned_fen":184735,"member_id":2},`+
			`{"earned_fen":163857,"member_id":3},{"earned_fen":123157,"member_id":%d}],"period":"2026-11","platform":"pe","previous_fen":528561,`+
			`"redistributed":true}`, e.acct["账号 2"], e.member["丁"]))
	d = e.detail(e.c, p.ID)
	if r := e.accountRow(d, "账号 2", "pe"); !eqFen(r.BankAmountFen, 500_000) || r.CalculatedAt != calculatedAt ||
		!eqFen(r.DistributableFen, 471_749) || !eqFen(r.CompanyFen, 28_251) || r.TotalDiamonds != 1_601_700 {
		t.Fatalf("账号 2 手机版按定格的数据重新分配：%+v", r)
	}
	if r := e.accountRow(d, "账号 1", "pc"); r.CalculatedAt != calculatedAt || !eqFen(r.DistributableFen, 136_224) {
		t.Fatalf("账号 1 电脑版不受影响：%+v", r)
	}
	if r := e.record(d, "账号 2/田园厨房", "pe"); !r.Frozen || !eqFen(r.EarnedFen, 307_892) {
		t.Fatalf("田园厨房仍是定格的数字：%+v", r)
	}
	if earnedBy(d.MemberShares) != "Frank:309566 小明:494302 司马某:318640 丁:123157" || d.CompanyFen != 53_991 || d.Status != "partial" {
		t.Fatalf("重新分配后的应得：%s，公账 %d", earnedBy(d.MemberShares), d.CompanyFen)
	}

	// 重算：流水和比例都没变，结果与重新分配的一样。
	res = e.calculate(e.c, p.ID)
	if res.Rows != 3 || res.DistributableFen != 1_245_665 || res.CompanyFen != 53_991 {
		t.Fatalf("重算：%+v", res)
	}
	d = e.detail(e.c, p.ID)
	if earnedBy(d.MemberShares) != "Frank:309566 小明:494302 司马某:318640 丁:123157" || d.CompanyFen != 53_991 {
		t.Fatalf("重算后的应得：%s，公账 %d", earnedBy(d.MemberShares), d.CompanyFen)
	}
	if r := e.accountRow(d, "账号 2", "pe"); !eqFen(r.DistributableFen, 471_749) || !eqFen(r.CompanyFen, 28_251) {
		t.Fatalf("账号 2 手机版：%+v", r)
	}

	// 算完以后回补改了流水：已计算的齿轮工坊电脑版仍是定格的数字；没算的账号 3 跟着实时流水变。
	e.addFlow(e.component["账号 1/齿轮工坊"], "pc", "2026-11-01", 12, 500_000, 0)
	e.addFlow(e.component["账号 3/星辉矿业"], "pe", "2026-11-01", 12, 400_000, 0)
	d = e.detail(e.c, p.ID)
	if r := e.record(d, "账号 1/齿轮工坊", "pc"); !r.Frozen || r.Totals.NetDiamonds != 412_800 || r.Totals.OrderCount != 10 {
		t.Fatalf("已计算的是定格的数字：%+v", r)
	}
	if r := e.record(d, "账号 3/星辉矿业", "pe"); r.Frozen || r.Totals.NetDiamonds != 400_000 || r.Totals.OrderCount != 12 {
		t.Fatalf("没计算的是实时数字：%+v", r)
	}
	if r := e.accountRow(d, "账号 3", "pe"); r.TotalDiamonds != 400_000+110_400+27_300 {
		t.Fatalf("账号 3：%+v", r)
	}

	// 清除到账：这一行回到"没录"，它有流水，所以仍是部分完成；齿轮工坊电脑版改用实时数字。
	e.setBank(e.c, p.ID, "账号 1", "pc", nil)
	e.wantAudit(e.admin, "income.bank_amounts_set", target, fmt.Sprintf(
		`{"account_id":%d,"amount_fen":null,"calculation_cleared":true,"period":"2026-11","platform":"pc","previous_fen":136224}`,
		e.acct["账号 1"]))
	d = e.detail(e.c, p.ID)
	if r := e.accountRow(d, "账号 1", "pc"); r.BankAmountFen != nil || r.CalculatedAt != 0 || r.TotalDiamonds != 500_000 {
		t.Fatalf("清除后：%+v", r)
	}
	if r := e.record(d, "账号 1/齿轮工坊", "pc"); r.Frozen || r.Totals.NetDiamonds != 500_000 {
		t.Fatalf("清除后用实时数字：%+v", r)
	}

	// 改备注：返回改后的结算期；空字符串是清空。
	var updated periodView
	e.c.patch(e.periodPath(p.ID), map[string]any{"notes": "账号 3 下月补录"}).wantStatus(http.StatusOK).decode(&updated)
	if updated.Notes != "账号 3 下月补录" || updated.ID != p.ID || updated.EndDay != "2026-11-21" {
		t.Fatalf("改备注：%+v", updated)
	}
	e.wantAudit(e.admin, "income.period_notes_set", target, `{"notes":"账号 3 下月补录","period":"2026-11"}`)
	if e.detail(e.c, p.ID).Period.Notes != "账号 3 下月补录" {
		t.Fatal("详情里的备注")
	}
	e.c.patch(e.periodPath(p.ID), map[string]any{"notes": ""}).wantStatus(http.StatusOK).decode(&updated)
	if updated.Notes != "" {
		t.Fatalf("清空备注：%+v", updated)
	}
}

// 响应的形状与 web/src/types/periods.ts 一致（成员应得多出 paid_fen、unpaid_fen），没有"上架项"。
func TestPeriodShapes(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	e.calculate(e.c, p.ID)

	periodKeys := []string{"id", "year", "month", "start_day", "end_day", "settlement_day", "notes", "created_at"}
	progressKeys := []string{"rows", "entered", "calculated", "unverified", "accounts", "accounts_entered", "calculated_at"}
	var list []json.RawMessage
	e.c.get("/api/periods").wantStatus(http.StatusOK).decode(&list)
	wantKeys(t, "列表项", list[0], append(slices.Clone(periodKeys), "status", "progress", "net_diamonds", "bank_total_fen", "my_earned_fen")...)

	r := e.c.get(e.periodPath(p.ID)).wantStatus(http.StatusOK)
	if strings.Contains(string(r.body), "listing") {
		t.Fatalf("对外不该出现上架项：%s", r.body)
	}
	var d map[string]json.RawMessage
	r.decode(&d)
	wantKeys(t, "详情", r.body, "period", "status", "progress", "sync", "accounts", "records", "member_shares", "bank_total_fen", "company_fen",
		"unfinished_days", "confirm", "deductions")
	wantKeys(t, "结算期", d["period"], periodKeys...)
	wantKeys(t, "进度", d["progress"], progressKeys...)
	wantKeys(t, "拉取情况", d["sync"], "last_success_at", "synced_to", "failing", "incomplete", "missing_days", "disputed_days", "linked_days")
	wantKeys(t, "待确认内容", d["confirm"], "empty", "gaps", "disputes", "links", "unfinished_days", "item_lists")
	var accounts, records, shares []json.RawMessage
	_ = json.Unmarshal(d["accounts"], &accounts)
	_ = json.Unmarshal(d["records"], &records)
	_ = json.Unmarshal(d["member_shares"], &shares)
	wantKeys(t, "账号 × 平台", accounts[0], "account_id", "account_label", "account_active", "email_masked", "platform", "total_diamonds",
		"registered_diamonds", "bank_amount_fen", "distributable_fen", "company_fen", "calculated", "calculated_at", "unverified",
		"item_list_complete_at", "item_list_after_end", "coverage", "drift", "statement", "statements",
		"bank_source", "bank_statement_id", "statement_check", "tax_fen", "cost_fen", "after_tax_fen", "net_fen", "component_cost_fen",
		"deductions", "deductions_preview", "unregistered_components", "shares_drift")
	var account map[string]json.RawMessage
	_ = json.Unmarshal(accounts[0], &account)
	wantKeys(t, "流水齐不齐", account["coverage"], "components", "incomplete", "missing_days", "first_missing", "vanished",
		"vanished_missing_days", "gaps", "disputed_days", "disputes", "linked_days", "links", "unregistered_incomplete")
	wantKeys(t, "和结算单的对照", account["statement_check"], "state", "statement_id", "amount_fen", "count", "reason")
	wantKeys(t, "扣除项", d["deductions"], "revision", "items", "changed_after_calculation", "error", "frozen")
	wantKeys(t, "算过之后流水变了没有", account["drift"], "live_total_diamonds", "diff_diamonds", "components")
	wantKeys(t, "组件 × 平台", records[0], "component_id", "account_id", "account_label", "platform", "item_id", "name", "skip_sync", "totals",
		"shares", "earned_fen", "frozen", "missing_days", "covered_through", "live_net_diamonds", "allotted_fen",
		"component_cost_fen")
	wantKeys(t, "成员应得", shares[0], "member_id", "member_name", "earned_fen", "paid_fen", "unpaid_fen", "items")
	var row map[string]json.RawMessage
	_ = json.Unmarshal(records[0], &row)
	wantKeys(t, "流水", row["totals"], "order_count", "refund_count", "gross_diamonds", "refund_diamonds", "net_diamonds")
	var entries, items []json.RawMessage
	_ = json.Unmarshal(row["shares"], &entries)
	wantKeys(t, "比例", entries[0], "member_id", "member_name", "ratio_bps")
	var share map[string]json.RawMessage
	_ = json.Unmarshal(shares[0], &share)
	_ = json.Unmarshal(share["items"], &items)
	wantKeys(t, "应得明细", items[0], "component_id", "name", "item_id", "account_id", "account_label", "platform", "ratio_bps", "earned_fen")
	if string(row["item_id"]) != `"4600000000000000001"` {
		t.Fatalf("作品 ID 是字符串：%s", row["item_id"])
	}

	var calc map[string]json.RawMessage
	e.c.post(e.periodPath(p.ID, "/calculate"), nil).wantStatus(http.StatusOK).decode(&calc)
	wantKeys(t, "计算结果", mustRaw(calc), "rows", "distributable_fen", "company_fen", "by_member", "incomplete", "vanished",
		"item_list_unverified", "unfinished_days")
	var byMember []json.RawMessage
	_ = json.Unmarshal(calc["by_member"], &byMember)
	wantKeys(t, "各成员", byMember[0], "member_id", "member_name", "earned_fen")

	var created map[string]json.RawMessage
	e.c.post("/api/periods", map[string]any{"year": 2026, "month": 12}).wantStatus(http.StatusOK).decode(&created)
	wantKeys(t, "新建的结算期", mustRaw(created), periodKeys...)
	// 还没算过的结算期没有成员应得、没有扣除：空数组而不是 null（没设比例的组件不再列出，b53）。
	r = e.c.get(e.periodPath(jsonInt(t, created["id"]))).wantStatus(http.StatusOK)
	for _, key := range []string{`"member_shares":[]`, `"deductions":[]`} {
		if !strings.Contains(string(r.body), key) {
			t.Fatalf("应有 %s：%s", key, r.body)
		}
	}
}

func mustRaw(m map[string]json.RawMessage) json.RawMessage {
	b, _ := json.Marshal(m)
	return b
}

func jsonInt(t *testing.T, raw json.RawMessage) int64 {
	t.Helper()
	var n int64
	if err := json.Unmarshal(raw, &n); err != nil {
		t.Fatal(err)
	}
	return n
}

// ledger 的错误原样返回；HTTP 层只管类型和必填；失败的写操作不留审计、不改数据。
func TestPeriodErrors(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	empty := e.createPeriod(e.c, 2026, 12)
	auditRows := func() int {
		return e.count(`SELECT COUNT(*) FROM audit_log WHERE action LIKE 'income.%'`)
	}
	before := auditRows()

	for _, tc := range []struct {
		method, path string
		body         any
		status       int
		code, detail string
	}{
		{"POST", "/api/periods", map[string]any{"year": 2026, "month": 11}, 400, "period_exists", "2026-11 的结算期已存在"},
		{"POST", "/api/periods", map[string]any{"year": 1999, "month": 1}, 400, "bad_period", "年份应在 2000–2100 之间，月份应在 1–12 之间"},
		{"POST", "/api/periods", map[string]any{"year": 2026, "month": 13}, 400, "bad_period", ""},
		{"POST", "/api/periods", map[string]any{"year": "2026", "month": 1}, 400, "invalid_input", ""},
		{"POST", "/api/periods", map[string]any{"year": 2026}, 400, "invalid_input", "请求参数不正确：月份（body.month）"},
		{"POST", e.periodPath(empty.ID, "/calculate"), nil, 400, "no_bank_amount", "请先录入到账金额"},
		{"POST", e.periodPath(999, "/calculate"), nil, 404, "not_found", "结算期不存在"},
		{"PUT", e.bankPath(p.ID, "账号 1", "pe"), map[string]any{"bank_amount_fen": -1}, 400, "bad_amount", "金额格式不对"},
		{"PUT", e.bankPath(p.ID, "账号 1", "pe"), map[string]any{"bank_amount_fen": 100_000_000_000}, 400, "bad_amount", ""},
		{"PUT", e.bankPath(p.ID, "账号 1", "pe"), map[string]any{"bank_amount_fen": 6634.32}, 400, "invalid_input", ""},
		{"PUT", e.bankPath(p.ID, "账号 1", "pe"), map[string]any{"bank_amount_fen": "663432"}, 400, "invalid_input", ""},
		{"PUT", e.bankPath(p.ID, "账号 1", "pe"), map[string]any{}, 400, "invalid_input", "请求参数不正确：到账金额（body.bank_amount_fen）"},
		{"PUT", e.bankPath(p.ID, "账号 1", "ios"), map[string]any{"bank_amount_fen": 1}, 400, "bad_platform", "平台只能是 pe 或 pc"},
		{"PUT", e.periodPath(p.ID, "/accounts/999/pe"), map[string]any{"bank_amount_fen": 1}, 404, "not_found", "网易账号不存在"},
		{"PUT", e.periodPath(p.ID, "/accounts/abc/pe"), map[string]any{"bank_amount_fen": 1}, 400, "invalid_input", ""},
		{"PUT", e.bankPath(999, "账号 1", "pe"), map[string]any{"bank_amount_fen": 1}, 404, "not_found", "结算期不存在"},
		{"PATCH", e.periodPath(p.ID), map[string]any{"notes": strings.Repeat("长", 501)}, 400, "bad_notes", "备注不能超过 500 个字符"},
		{"PATCH", e.periodPath(999), map[string]any{"notes": "x"}, 404, "not_found", "结算期不存在"},
		{"PATCH", e.periodPath(p.ID), map[string]any{}, 400, "invalid_input", ""},
		{"PATCH", e.periodPath(p.ID), map[string]any{"notes": "x", "status": "settled"}, 400, "invalid_input", ""},
		{"GET", e.periodPath(999), nil, 404, "not_found", "结算期不存在"},
		{"GET", "/api/periods/abc", nil, 400, "invalid_input", ""},
		{"GET", e.periodPath(999, "/events"), nil, 404, "not_found", "结算期不存在"},
	} {
		r := e.c.do(tc.method, tc.path, tc.body)
		if r.status != tc.status {
			t.Fatalf("%s %s %v：%d %s", tc.method, tc.path, tc.body, r.status, r.body)
		}
		if got := r.wantError(tc.status, tc.code); tc.detail != "" && got.Detail != tc.detail {
			t.Fatalf("%s %s %v：%s", tc.method, tc.path, tc.body, got.Detail)
		}
	}
	if n := auditRows(); n != before {
		t.Fatalf("失败的写操作不该留下审计：%d → %d", before, n)
	}
	if n := e.count(`SELECT COUNT(*) FROM period_accounts`); n != 0 {
		t.Fatalf("失败的录入不该改数据：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM periods`); n != 2 {
		t.Fatalf("失败的新建不该改数据：%d", n)
	}
}

func TestPeriodPermissions(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	writes := []struct {
		method, path string
		body         any
	}{
		{"POST", "/api/periods", map[string]any{"year": 2026, "month": 12}},
		{"PUT", e.bankPath(p.ID, "账号 1", "pe"), map[string]any{"bank_amount_fen": 1}},
		{"POST", e.periodPath(p.ID, "/calculate"), nil},
		{"PATCH", e.periodPath(p.ID), map[string]any{"notes": "x"}},
	}
	// 只读（income.view.all）、只看自己的成员：能看不能改。
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	member := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	viewer.get("/api/periods").wantStatus(http.StatusOK)
	viewer.get(e.periodPath(p.ID)).wantStatus(http.StatusOK)
	viewer.get(e.periodPath(p.ID, "/events")).wantStatus(http.StatusOK)
	member.get("/api/periods").wantStatus(http.StatusOK)
	member.get(e.periodPath(p.ID, "/events")).wantError(http.StatusForbidden, "forbidden") // 本期记录里有到账金额
	for _, c := range []*client{viewer, member} {
		for _, w := range writes {
			c.do(w.method, w.path, w.body).wantError(http.StatusForbidden, "forbidden")
		}
	}
	// 只有组件目录权限的看不到结算期。
	e.makeRole("catalog", "items.view")
	cat := e.loggedIn(e.makeUser("cat", userOpts{roles: []string{"catalog"}}))
	cat.get("/api/periods").wantError(http.StatusForbidden, "forbidden")
	cat.get(e.periodPath(p.ID)).wantError(http.StatusForbidden, "forbidden")
	if n := e.count(`SELECT COUNT(*) FROM periods`); n != 1 {
		t.Fatalf("没权限的写操作不该改数据：%d", n)
	}

	// 财务（income.manage，特权节点，要两步验证）都能做，审计记在财务名下。
	cashier := e.makeUser("cashier", userOpts{roles: []string{"finance"}, totp: true})
	fc := e.loggedIn(cashier)
	fc.reauth(cashier) // 录到账、计算要先完成身份确认
	e.setBank(fc, p.ID, "账号 1", "pe", 663_432)
	e.wantAudit(cashier, "income.bank_amounts_set", itoa(p.ID), fmt.Sprintf(
		`{"account_id":%d,"amount_fen":663432,"period":"2026-11","platform":"pe","previous_fen":null}`, e.acct["账号 1"]))
	e.calculate(fc, p.ID)
	e.wantAudit(cashier, "income.calculated", itoa(p.ID), `{"company_fen":25740,"distributable_fen":637692,`+
		`"members":[{"earned_fen":255077,"member_id":1},{"earned_fen":255077,"member_id":2},{"earned_fen":127538,"member_id":3}],`+
		`"period":"2026-11","rows":1}`)
	fc.patch(e.periodPath(p.ID), map[string]any{"notes": "财务备注"}).wantStatus(http.StatusOK)
	e.wantAudit(cashier, "income.period_notes_set", itoa(p.ID), `{"notes":"财务备注","period":"2026-11"}`)
	e.createPeriod(fc, 2026, 12)
	e.wantAudit(cashier, "income.period_created", "2026-12", `{"end_day":"2026-12-22","start_day":"2026-11-22"}`)
}

// 能计算（income.manage）不等于能看全部：只有 income.view.own 的人从计算结果里只拿到自己的应得。
func TestCalculateResultFollowsDataScope(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	e.makeRole("calc-own", "income.manage", "income.view.own")
	calc := e.makeUser("calc", userOpts{roles: []string{"calc-own"}, totp: true, member: memberWalter})
	own := e.loggedIn(calc)
	own.reauth(calc)
	r := own.post(e.periodPath(p.ID, "/calculate"), nil).wantStatus(http.StatusOK)
	var res calcResultView
	r.decode(&res)
	if res.Rows != 1 || res.DistributableFen != 0 || res.CompanyFen != 0 || fmt.Sprint(res.ByMember) != "[{2 小明 255077}]" {
		t.Fatalf("只看自己的：%s", r.body)
	}
	if regexp.MustCompile(`\b(637692|25740|127538)\b`).Match(r.body) {
		t.Fatalf("不该带出合计和别人的应得：%s", r.body)
	}
}

// only 断言响应里只有某一位成员：出现的 member_id 都是他。
func onlyMember(t *testing.T, body []byte, member int64) {
	t.Helper()
	for _, m := range regexp.MustCompile(`"member_id":(\d+)`).FindAllSubmatch(body, -1) {
		if string(m[1]) != itoa(member) {
			t.Fatalf("出现了别的成员 %s：%s", m[1], body)
		}
	}
}

// 只有 income.view.own 的人只看到与自己有关的数字：自己的应得、自己能看的组件的流水和自己那一项比例；
// 搜不到各账号的到账金额、公账留存、别人的应得和比例；与自己无关的结算期和不存在的一样回答。
func TestPeriodDataScope(t *testing.T) {
	e := newSettleEnv(t)
	nov := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, nov.ID, "账号 1", "pe", 663_432)
	e.setBank(e.c, nov.ID, "账号 1", "pc", 136_224)
	e.setBank(e.c, nov.ID, "账号 2", "pe", 528_561)
	e.calculate(e.c, nov.ID)
	// 2026-09 只有星辉矿业（乙没有分成）有流水：与乙无关。
	e.addFlow(e.component["账号 3/星辉矿业"], "pe", "2026-09-01", 2, 8_000, 0)
	sep := e.createPeriod(e.c, 2026, 9)
	e.c.post("/api/payments", map[string]any{"member_id": memberWalter, "amount_fen": 300_000, "payment_date": "2026-12-10"}).
		wantStatus(http.StatusOK)

	walter := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))

	// 列表：只有 2026-11；净钻石只算齿轮工坊和田园厨房；没有到账合计；自己的应得。
	list := e.periods(walter)
	if len(list) != 1 || list[0].ID != nov.ID || list[0].NetDiamonds != 1_932_400+412_800+986_300 || list[0].BankTotalFen != nil ||
		!eqFen(list[0].MyEarnedFen, 504_854) || list[0].Status != "partial" || list[0].Progress.Rows != 4 {
		t.Fatalf("小明的列表：%+v", list)
	}
	if all := e.periods(e.c); len(all) != 2 {
		t.Fatalf("管理员看得到两期：%+v", all)
	}

	// 详情。
	r := walter.get(e.periodPath(nov.ID)).wantStatus(http.StatusOK)
	var d periodDetailView
	r.decode(&d)
	if len(d.Accounts) != 0 || d.BankTotalFen != 0 || d.CompanyFen != 0 || d.Status != "partial" || d.Progress.Entered != 3 {
		t.Fatalf("看不到各账号的到账和公账：%+v", d)
	}
	var rows []string
	for _, rec := range d.Records {
		if rec.EarnedFen != nil || len(rec.Shares) != 1 || rec.Shares[0].MemberID != memberWalter {
			t.Fatalf("每行只有自己的比例、没有分到的金额：%+v", rec)
		}
		rows = append(rows, fmt.Sprintf("%s/%s/%d", rec.Name, rec.Platform, rec.Shares[0].RatioBps))
	}
	if strings.Join(rows, " ") != "齿轮工坊/pe/4000 齿轮工坊/pc/4000 田园厨房/pe/6000" {
		t.Fatalf("只有能看的组件：%v", rows)
	}
	if len(d.MemberShares) != 1 || d.MemberShares[0].MemberID != memberWalter || d.MemberShares[0].EarnedFen != 504_854 ||
		!eqFen(d.MemberShares[0].PaidFen, 300_000) || !eqFen(d.MemberShares[0].UnpaidFen, 204_854) || len(d.MemberShares[0].Items) != 3 {
		t.Fatalf("只有自己的应得：%+v", d.MemberShares)
	}
	onlyMember(t, r.body, memberWalter)
	if !strings.Contains(string(r.body), `"accounts":[]`) {
		t.Fatalf("accounts 是空数组而不是 null：%s", r.body)
	}
	// 到账（663432、136224、528561、合计 1328217）、可分配（637692、498696）、公账（25740、29865、55605）、
	// 别人的应得（甲 309566、54489，丙 328000、127538、27245、173217，丁 130192）、每行分到的金额（325479）都搜不到；
	// 也没有别人的名字和"账号 × 平台"那一类字段。
	if m := regexp.MustCompile(`\b(663432|136224|528561|1328217|637692|498696|25740|29865|55605|309566|54489|328000|127538|` +
		`27245|173217|130192|325479)\b`).Find(r.body); m != nil {
		t.Fatalf("响应里出现了 %s：%s", m, r.body)
	}
	for _, s := range []string{"Frank", "司马某", `"丁"`, "bank_amount_fen", "distributable_fen", "registered_diamonds"} {
		if strings.Contains(string(r.body), s) {
			t.Fatalf("响应里出现了 %s：%s", s, r.body)
		}
	}

	// 与自己无关的结算期、不存在的结算期：回答逐字节相同。
	missing := walter.get(e.periodPath(999999)).wantStatus(http.StatusNotFound)
	if got := walter.get(e.periodPath(sep.ID)); got.status != missing.status || string(got.body) != string(missing.body) ||
		!sameHeaders(got.header, missing.header) {
		t.Fatalf("无关的结算期：%d %s\n不存在的：%s", got.status, got.body, missing.body)
	}
	e.c.get(e.periodPath(sep.ID)).wantStatus(http.StatusOK)

	// 单独授权了星辉矿业的访客（没绑定成员）：看得到 2026-09、2026-11 里的星辉矿业，没有比例、没有应得。
	visitor := e.makeUser("laowu", userOpts{roles: []string{"visitor"}})
	e.grant(visitor.ID, e.component["账号 3/星辉矿业"])
	vc := e.loggedIn(visitor)
	vlist := e.periods(vc)
	if len(vlist) != 2 || vlist[0].NetDiamonds != 301_200 || vlist[1].NetDiamonds != 8_000 || vlist[0].MyEarnedFen != nil ||
		vlist[0].BankTotalFen != nil {
		t.Fatalf("访客的列表：%+v", vlist)
	}
	vd := e.detail(vc, nov.ID)
	if len(vd.Records) != 1 || vd.Records[0].Name != "星辉矿业" || len(vd.Records[0].Shares) != 0 || len(vd.MemberShares) != 0 ||
		len(vd.Accounts) != 0 {
		t.Fatalf("访客的详情：%+v", vd)
	}

	// 没绑定成员、也没有授权：什么都看不到。
	floating := e.loggedIn(e.makeUser("floating", userOpts{roles: []string{"member"}}))
	if r := floating.get("/api/periods").wantStatus(http.StatusOK); string(r.body) != "[]\n" {
		t.Fatalf("没绑定成员的列表：%s", r.body)
	}
	fmissing := floating.get(e.periodPath(999999))
	if got := floating.get(e.periodPath(nov.ID)); got.status != http.StatusNotFound || string(got.body) != string(fmissing.body) {
		t.Fatalf("没绑定成员的详情：%d %s", got.status, got.body)
	}
}

// 详情里的拉取情况：只算这一期（当前用户看得到的那些行）里还在拉取的"组件 × 平台"。synced_to 是这一期实际拉全到
// 哪一天（不超过结算日），不是拉取状态里"拉到过的最晚一天"。
func TestPeriodSyncState(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	state := func(key, platform string, success int64, synced string, failures int) {
		t.Helper()
		if _, err := e.conn.Exec(`INSERT INTO sync_state (listing_id, last_attempt_at, last_success_at, failures, synced_to_day)
			VALUES (?, ?, ?, ?, NULLIF(?, ''))`, e.listingID(e.component[key], platform), success+10, success, failures, synced); err != nil {
			t.Fatal(err)
		}
	}
	drop := func(key, from, to string) { // 这个组件在 [from, to] 里没拉过
		t.Helper()
		if _, err := e.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day BETWEEN ? AND ?`,
			e.listingID(e.component[key], "pe"), from, to); err != nil {
			t.Fatal(err)
		}
	}
	// 账号 3 的三个这一期一天都没拉过；旅行背包拉到 11-15 就断了（拉取状态里的"拉到过的最晚一天"照样是 2027-01-15，
	// 这正是以前会让人以为齐了的地方）；田园厨房、账号 2 的没登记的作品连续失败。
	state("账号 1/齿轮工坊", "pe", 1_799_990_000, "2027-01-15", 0)
	state("账号 1/齿轮工坊", "pc", 1_799_991_000, "2027-01-15", 0)
	state("账号 1/没登记的作品", "pe", 1_799_992_000, "2027-01-15", 0)
	state("账号 2/田园厨房", "pe", 1_799_993_000, "2027-01-15", 3)
	state("账号 2/旅行背包", "pe", 1_799_994_000, "2027-01-15", 0)
	state("账号 2/没登记的作品", "pe", 1_799_999_000, "2027-01-15", 1)
	for _, key := range []string{"账号 3/星辉矿业", "账号 3/方块家具", "账号 3/没登记的作品"} {
		drop(key, "2026-10-23", "2026-11-21")
	}
	drop("账号 2/旅行背包", "2026-11-16", "2026-11-21")
	// 连续失败的只算失败 2 次以上的（与总览的"拉取失败"同一口径）：田园厨房（3 次）算，没登记的作品（1 次）不算。
	want := periodSyncView{LastSuccessAt: 1_799_999_000, SyncedTo: "", Failing: 1, Incomplete: 4, MissingDays: 3*30 + 6}
	if got := e.detail(e.c, p.ID).Sync; got != want {
		t.Fatalf("有一天都没拉过的：%+v", got)
	}
	var todos []map[string]json.RawMessage
	e.c.get("/api/overview/todos").wantStatus(http.StatusOK).decode(&todos)
	failed := 0
	for _, td := range todos {
		if string(td["kind"]) == `"sync_failed"` {
			failed++
		}
	}
	if failed != want.Failing {
		t.Fatalf("总览的拉取失败 %d 条，详情 %d 个：%+v", failed, want.Failing, todos)
	}
	// 账号 3 停用了：它不再拉取，不算进来。账号 2 的没登记的作品设成跳过拉取、田园厨房从网易作品列表里消失：也不算。
	if _, err := e.conn.Exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, e.acct["账号 3"]); err != nil {
		t.Fatal(err)
	}
	if err := e.cat.SetSkipSync(e.ctx, e.component["账号 2/没登记的作品"], "pe", true); err != nil {
		t.Fatal(err)
	}
	if _, err := e.conn.Exec(`UPDATE listings SET missing_since = 1 WHERE id = ?`, e.listingID(e.component["账号 2/田园厨房"], "pe")); err != nil {
		t.Fatal(err)
	}
	want = periodSyncView{LastSuccessAt: 1_799_994_000, SyncedTo: "2026-11-15", Failing: 0, Incomplete: 1, MissingDays: 6}
	if got := e.detail(e.c, p.ID).Sync; got != want {
		t.Fatalf("只算还在拉取的：%+v", got)
	}
	// 只看自己的：只算自己能看的组件（乙：齿轮工坊两个平台；田园厨房已不再拉取）。都拉全了：到结算日。
	walter := e.loggedIn(e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	if got := e.detail(walter, p.ID).Sync; got != (periodSyncView{LastSuccessAt: 1_799_991_000, SyncedTo: "2026-11-21", Failing: 0}) {
		t.Fatalf("小明：%+v", got)
	}
}

// 结算期详情里：各"账号 × 平台"带账号管理器给的脱敏邮箱（没有完整邮箱）；各"组件 × 平台"和成员应得的明细带
// 这个平台上的作品自己的 ID——电脑版那一行是电脑版的 ID，拿去网易对账用。
func TestPeriodShowsMaskedEmailsAndEachPlatformsItemID(t *testing.T) {
	e := newSettleEnv(t)
	e.setAccount(e.acct["账号 1"], "email = 'finance.team@example.net'")
	const pe, pc = "4600000000000000501", "4600000000000000502"
	merged := e.addMergedComponent(e.acct["账号 1"], pe, pc, "双平台作品")
	e.addFlow(merged, "pe", "2026-11-01", 1, 1_000, 0)
	e.addFlow(merged, "pc", "2026-11-01", 1, 2_000, 0)
	e.coverFlows("2026-10-23", "2026-11-21") // 新加的作品也要整期拉过
	e.setShares(merged, "2026-03-01", e.share("乙", 10000))
	p := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	e.setBank(e.c, p.ID, "账号 1", "pc", 136_224)
	e.calculate(e.c, p.ID)

	r := e.c.get(e.periodPath(p.ID)).wantStatus(http.StatusOK)
	if strings.Contains(string(r.body), "finance.team") {
		t.Fatalf("不该有完整邮箱：%s", r.body)
	}
	var d periodDetailView
	r.decode(&d)
	if got := e.accountRow(d, "账号 1", "pe").EmailMasked; got != "fi***@example.net" {
		t.Fatalf("账号 1 的脱敏邮箱：%q", got)
	}
	if got := e.accountRow(d, "账号 1", "pc").EmailMasked; got != "fi***@example.net" {
		t.Fatalf("同一个账号的两个平台：%q", got)
	}
	if got := e.accountRow(d, "账号 2", "pe").EmailMasked; got != "" {
		t.Fatalf("没用邮箱登录过的是空串：%q", got)
	}
	if got := e.record(d, "账号 1/齿轮工坊", "pc").ItemID; got != "4600000000000000001" {
		t.Fatalf("两个平台同一个 ID 的老组件：%s", got)
	}
	var peRow, pcRow *recordRowView
	for i := range d.Records {
		if d.Records[i].ComponentID == merged {
			if d.Records[i].Platform == "pe" {
				peRow = &d.Records[i]
			} else {
				pcRow = &d.Records[i]
			}
		}
	}
	if peRow == nil || pcRow == nil || peRow.ItemID != pe || pcRow.ItemID != pc {
		t.Fatalf("各平台自己的 ID：%+v / %+v", peRow, pcRow)
	}
	var items []memberShareItemView
	for _, m := range d.MemberShares {
		if m.MemberID == memberWalter {
			items = m.Items
		}
	}
	found := map[string]string{}
	for _, it := range items {
		if it.ComponentID != nil && *it.ComponentID == merged {
			found[it.Platform] = it.ItemID
		}
	}
	if found["pe"] != pe || found["pc"] != pc {
		t.Fatalf("成员应得的明细：%+v", items)
	}
}

func TestPeriodEvents(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	other := e.createPeriod(e.c, 2026, 12)
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	e.clock.Advance(time.Minute)
	e.setBank(e.c, p.ID, "账号 1", "pe", nil)
	e.setBank(e.c, p.ID, "账号 1", "pc", 136_224)
	e.calculate(e.c, p.ID)
	e.c.patch(e.periodPath(p.ID), map[string]any{"notes": "备注"}).wantStatus(http.StatusOK)
	e.setBank(e.c, other.ID, "账号 2", "pe", 1) // 别的结算期
	// 详情是别的格式（对不上"账号 × 平台"）的审计：不列。
	if _, err := e.conn.Exec(`INSERT INTO audit_log (username, action, target, detail, created_at) VALUES
		('old', 'income.bank_amounts_set', ?, '{"pe_fen": 100, "pc_fen": null}', 1),
		('old', 'income.calculated', ?, '{"pe": {"甲": 100}, "pc": {}}', 1),
		('old', 'income.fetched', '2026-11', NULL, 1)`, itoa(p.ID), itoa(p.ID)); err != nil {
		t.Fatal(err)
	}
	// 拉取记录：2026-11 是 10-23 至 11-21。平时的拉取运行那天和前一天，回补拉运行那天往前 35 天。
	bj := func(day string, hour, minute, second int) int64 {
		return bjtime.MustParse(day).Start().Unix() + int64(hour*3600+minute*60+second)
	}
	for _, r := range []struct {
		kind              string
		account           int64
		started, finished int64
		succeeded, failed int
	}{
		{"schedule", e.acct["账号 1"], bj("2026-11-20", 10, 0, 0), bj("2026-11-20", 10, 1, 0), 3, 0},
		{"schedule", e.acct["账号 1"], bj("2026-11-23", 10, 0, 0), bj("2026-11-23", 10, 1, 0), 3, 0}, // 拉 11-22、11-23：不沾边
		{"backfill", e.acct["账号 1"], bj("2026-12-20", 4, 0, 0), bj("2026-12-20", 4, 3, 0), 4, 0},
		{"backfill", e.acct["账号 2"], bj("2026-12-20", 4, 0, 5), bj("2026-12-20", 4, 5, 0), 2, 1}, // 同一轮的另一个账号
		{"backfill", e.acct["账号 2"], bj("2026-12-19", 4, 0, 0), bj("2026-12-19", 4, 2, 0), 9, 9}, // 前一天那轮
		{"backfill", e.acct["账号 1"], bj("2026-12-27", 4, 0, 0), bj("2026-12-27", 4, 2, 0), 9, 9}, // 拉 11-23 起：不沾边
		{"manual", e.acct["账号 1"], bj("2026-12-21", 9, 0, 0), bj("2026-12-21", 9, 1, 0), 9, 9},   // 手动的推断不出范围
		{"listings", e.acct["账号 1"], bj("2026-12-22", 9, 0, 0), bj("2026-12-22", 9, 1, 0), 2, 0},
	} {
		if _, err := e.conn.Exec(`INSERT INTO sync_runs (kind, account_id, started_at, finished_at, total, succeeded, failed)
			VALUES (?, ?, ?, ?, ?, ?, ?)`, r.kind, r.account, r.started, r.finished, r.succeeded+r.failed, r.succeeded, r.failed); err != nil {
			t.Fatal(err)
		}
	}
	var backfillID int64
	if err := e.conn.QueryRow(`SELECT id FROM sync_runs WHERE kind = 'backfill' AND started_at = ?`, bj("2026-12-20", 4, 0, 5)).
		Scan(&backfillID); err != nil {
		t.Fatal(err)
	}

	r := e.c.get(e.periodPath(p.ID, "/events")).wantStatus(http.StatusOK)
	var raw []json.RawMessage
	r.decode(&raw)
	var events []periodEventView
	r.decode(&events)
	var got []string
	for _, ev := range events {
		actor := "null"
		if ev.Actor != nil {
			actor = *ev.Actor
		}
		s := ev.Kind + "/" + actor
		switch ev.Kind {
		case "bank_set":
			amount := "null"
			if ev.AmountFen != nil {
				amount = itoa(*ev.AmountFen)
			}
			s += fmt.Sprintf("/%s %s %s", ev.AccountLabel, ev.Platform, amount)
		case "calculated":
			s += fmt.Sprintf("/%d %d %d", ev.Rows, ev.DistributableFen, ev.CompanyFen)
		case "synced":
			s += fmt.Sprintf("/%d %d", ev.Components, ev.Failed)
		}
		got = append(got, s)
	}
	// 新的在前；同一秒里后做的在前。
	want := []string{
		"notes_updated/frank",
		"calculated/frank/1 136224 0",
		"bank_set/frank/账号 1 pc 136224",
		"bank_set/frank/账号 1 pe null",
		"bank_set/frank/账号 1 pe 663432",
		"created/frank",
		"synced/null/6 1",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("本期记录：\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	last := events[len(events)-1]
	if last.ID != -backfillID || last.At != bj("2026-12-20", 4, 5, 0) {
		t.Fatalf("拉取：%+v", last)
	}
	// 每种只带自己的字段。
	wantKeys(t, "created", raw[5], "id", "at", "actor", "actor_deleted", "kind")
	wantKeys(t, "notes_updated", raw[0], "id", "at", "actor", "actor_deleted", "kind")
	wantKeys(t, "bank_set", raw[3], "id", "at", "actor", "actor_deleted", "kind", "account_id", "account_label", "platform", "amount_fen")
	wantKeys(t, "calculated", raw[1], "id", "at", "actor", "actor_deleted", "kind", "rows", "distributable_fen", "company_fen")
	wantKeys(t, "synced", raw[6], "id", "at", "actor", "actor_deleted", "kind", "components", "failed", "total", "skipped", "unavailable", "errors", "aborted", "error")
	if !strings.Contains(string(raw[6]), `"total":7,"skipped":0,"unavailable":[],"errors":[],"aborted":false,"error":""`) {
		t.Fatalf("定时拉取：%s", raw[6])
	}
	if !strings.Contains(string(raw[3]), `"amount_fen":null`) || !strings.Contains(string(raw[1]), `"company_fen":0`) {
		t.Fatalf("清除是 null、0 也要给出：%s %s", raw[3], raw[1])
	}
	if events[0].At != e.clock.Now().Unix() || events[3].At != events[4].At+60 || events[5].At != events[4].At {
		t.Fatalf("时间：%+v", events)
	}

	// 只读的人也能看；系统建的结算期没有操作人；不存在的结算期 404。
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	viewer.get(e.periodPath(p.ID, "/events")).wantStatus(http.StatusOK)
	sys, err := e.led.CreatePeriod(e.ctx, 2025, 1, nil)
	if err != nil {
		t.Fatal(err)
	}
	var sysEvents []periodEventView
	e.c.get(e.periodPath(sys.ID, "/events")).wantStatus(http.StatusOK).decode(&sysEvents)
	if len(sysEvents) != 1 || sysEvents[0].Kind != "created" || sysEvents[0].Actor != nil {
		t.Fatalf("系统建的：%+v", sysEvents)
	}
}
