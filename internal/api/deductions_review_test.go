package api

import (
	"net/http"
	"strings"
	"testing"
)

// b59：扣除项落没落到行上（applied）；指向没录到账的"账号 × 平台"、没在算的组件的不报错；有 income.manage 的人也看得到扣除项；
// 用了扣除项的期给没算过的行录到账只写那一行，改算过的行的到账整期算过的行都作废、审计带 period_cleared；结算单用不了时给出原因。
func TestDeductionsAppliedAPI(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	var got deductionsView
	e.c.do(http.MethodPut, e.periodPath(p.ID, "/deductions"), map[string]any{"revision": 0, "items": []map[string]any{
		{"name": "增值税", "stage": "tax", "kind": "percent", "value": 600},
		{"name": "账号3推广", "stage": "cost", "kind": "fixed", "value": 50_000, "account_id": e.acct["账号 3"], "platform": "pe"},
		{"name": "宣传", "stage": "cost", "kind": "fixed", "value": 20_000, "component_id": e.component["账号 2/田园厨房"]},
	}}).wantStatus(http.StatusOK).decode(&got)
	applied := func(v *deductionsView) string {
		var out []string
		for _, it := range v.Items {
			out = append(out, map[bool]string{true: "是", false: "否"}[it.Applied])
		}
		return strings.Join(out, ",")
	}
	if a := applied(&got); a != "否,否,否" || got.Frozen { // 一行都没录到账、没算过
		t.Fatalf("%s %+v", a, got)
	}
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	e.setBank(e.c, p.ID, "账号 1", "pc", 136_224)
	d := e.detail(e.c, p.ID)
	if a := applied(d.Deductions); a != "是,否,否" || d.Deductions.Error != nil {
		t.Fatalf("预览：%s %+v", a, d.Deductions.Error)
	}
	e.calculate(e.c, p.ID)
	d = e.detail(e.c, p.ID)
	if a := applied(d.Deductions); a != "是,否,否" || d.Deductions.ChangedAfterCalculation || !d.Deductions.Frozen {
		t.Fatalf("定格：%s %+v", a, d.Deductions)
	}
	// 全期金额：增值税是两行定格的合计（39806 + 8173），没落上的为 null。
	if it := d.Deductions.Items; it[0].AmountFen == nil || *it[0].AmountFen != 47_979 || it[1].AmountFen != nil || it[2].AmountFen != nil {
		t.Fatalf("全期金额：%+v", it)
	}

	// 只有 income.view.own + income.manage 的人：看不到各行的到账，但看得到扣除项。
	mgr := e.loggedIn(e.makeUser("mgr", userOpts{nodes: []string{"income.view.own", "income.manage"}, member: memberFrank, totp: true}))
	var md periodDetailView
	mgr.get(e.periodPath(p.ID)).wantStatus(http.StatusOK).decode(&md)
	if md.Deductions == nil || len(md.Deductions.Items) != 3 || len(md.Accounts) != 0 {
		t.Fatalf("income.manage：%+v %d", md.Deductions, len(md.Accounts))
	}

	// 录账号 2 手机版（没算过）的到账：只写这一行，账号 1 两行定格的原样，审计不带 period_cleared。
	e.setBank(e.c, p.ID, "账号 2", "pe", 528_561)
	d = e.detail(e.c, p.ID)
	if !e.accountRow(d, "账号 1", "pe").Calculated || !e.accountRow(d, "账号 1", "pc").Calculated || e.accountRow(d, "账号 2", "pe").Calculated ||
		!d.Deductions.Frozen {
		t.Fatalf("没算过的行不影响别的行：%+v", d.Accounts)
	}
	if a := e.lastAuditDetail("income.bank_amounts_set"); strings.Contains(a, "period_cleared") || strings.Contains(a, "calculation_cleared") {
		t.Fatalf("审计：%s", a)
	}
	// 改账号 1 手机版（算过）的到账：这一期用了扣除项，算过的两行一并作废。
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_000)
	d = e.detail(e.c, p.ID)
	for _, a := range d.Accounts {
		if a.Calculated {
			t.Fatalf("整期作废：%s %s", a.AccountLabel, a.Platform)
		}
	}
	a := e.lastAuditDetail("income.bank_amounts_set")
	if !strings.Contains(a, `"period_cleared":true`) || !strings.Contains(a, `"calculation_cleared":true`) ||
		!strings.Contains(a, `"cleared_rows":[{"account_id":`+itoa(e.acct["账号 1"])+`,"platform":"pe"},{"account_id":`+itoa(e.acct["账号 1"])+`,"platform":"pc"}]`) {
		t.Fatalf("审计：%s", a)
	}
	// 现在都没算过、按预览：账号 2 手机版在要算的行里，田园厨房的组件成本落得上了。
	if a := applied(d.Deductions); a != "是,否,是" {
		t.Fatalf("%s", a)
	}

	// 结算单用不了：状态不对、到账是负数各给原因；能用的没有原因。
	for _, s := range []struct {
		account, id, status string
		income, fee         int64
	}{
		{"账号 1", "s1", "fail", 700_000, 0},
		{"账号 2", "s2", "pay_success", 0, 100},
		{"账号 3", "s3", "pay_success", 300_000, 0},
	} {
		if _, err := e.conn.Exec(`INSERT INTO netease_statements (account_id, platform, netease_id, month, income_fen, tax_fen, play_plan_fen,
			incentive_fen, available_fen, tech_service_fee_fen, total_usage_fen, total_diamond, adjust_diamond, status, type, op_time,
			first_seen_at, last_seen_at) VALUES (?, 'pe', ?, '2026-11', ?, 0, 0, 0, 0, ?, 0, 0, 0, ?, 'company_owned', '', 1, 1)`,
			e.acct[s.account], s.id, s.income, s.fee, s.status); err != nil {
			t.Fatal(err)
		}
	}
	d = e.detail(e.c, p.ID)
	reason := func(account string) string {
		sc := e.accountRow(d, account, "pe").StatementCheck
		if sc.Reason == nil {
			return sc.State
		}
		return sc.State + ":" + *sc.Reason
	}
	if got := reason("账号 1") + " " + reason("账号 2") + " " + reason("账号 3"); got != "unusable:bad_status unusable:negative unfilled" {
		t.Fatalf("%s", got)
	}
}

// b59：没设分成的组件流水不齐，照样拦计算；缺口列在 gaps 里、带 unregistered，records 里不列它。
func TestUnregisteredGapIsListed(t *testing.T) {
	e := newGapEnv(t)
	other := e.addComponent(e.acct, "4600000000000000003", "另一件没登记的", "pe")
	e.save(other, "2026-10-06", "2026-11-01") // 11-02 起没拉
	d := e.detail()
	row := d.Accounts[0]
	flags := map[int64]bool{}
	for _, g := range row.Coverage.Gaps {
		flags[g.ComponentID] = g.Unregistered
	}
	if v, ok := flags[e.gear]; !ok || v {
		t.Fatalf("设了分成的缺口：%+v", row.Coverage.Gaps)
	}
	if v, ok := flags[other]; !ok || !v || row.Coverage.UnregisteredIncomplete != 1 {
		t.Fatalf("没设分成的缺口：%+v %d", row.Coverage.Gaps, row.Coverage.UnregisteredIncomplete)
	}
	for _, r := range d.Records {
		if r.ComponentID == other || r.ComponentID == e.misc {
			t.Fatalf("没设分成的不列：%+v", r)
		}
	}
}

// b59：修改扣除项的校验错误、计算时扣除算不下去，错误体带 index（第几项，从 0 数起）；详情的 deductions.error 也带。
func TestDeductionErrorIndexAPI(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	path := e.periodPath(p.ID, "/deductions")
	got := e.c.do(http.MethodPut, path, map[string]any{"revision": 0, "items": []map[string]any{
		{"name": "增值税", "stage": "tax", "kind": "percent", "value": 600},
		{"name": "宣传", "stage": "cost", "kind": "fixed", "value": 1},
		{"name": "宣传", "stage": "cost", "kind": "percent", "value": 1},
	}}).wantError(http.StatusBadRequest, "duplicate_deduction_name")
	if got.Index == nil || *got.Index != 2 {
		t.Fatalf("%+v", got)
	}
	got = e.c.do(http.MethodPut, path, map[string]any{"revision": 0, "items": []map[string]any{
		{"name": "增值税", "stage": "tax", "kind": "percent", "value": 600},
		{"name": "宣传", "stage": "cost", "kind": "fixed", "value": 1, "component_id": e.component["账号 2/没登记的作品"]},
	}}).wantError(http.StatusBadRequest, "component_not_registered")
	if got.Index == nil || *got.Index != 1 {
		t.Fatalf("%+v", got)
	}
	e.c.do(http.MethodPut, path, map[string]any{"revision": 0, "items": []map[string]any{
		{"name": "增值税", "stage": "tax", "kind": "percent", "value": 600},
		{"name": "宣传", "stage": "cost", "kind": "fixed", "value": 90_000_000, "component_id": e.component["账号 1/齿轮工坊"]},
	}}).wantStatus(http.StatusOK)
	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	got = e.c.post(e.periodPath(p.ID, "/calculate"), nil).wantError(http.StatusConflict, "component_cost_exceeds")
	if got.Index == nil || *got.Index != 1 {
		t.Fatalf("计算：%+v", got)
	}
	d := e.detail(e.c, p.ID)
	if d.Deductions.Error == nil || d.Deductions.Error.Index == nil || *d.Deductions.Error.Index != 1 || d.Deductions.Items[0].AmountFen != nil {
		t.Fatalf("详情：%+v", d.Deductions)
	}
}
