package api

import (
	"net/http"
	"strings"
	"testing"
)

// 扣除项的接口：详情里的扣除项和版本；整表替换要身份确认、记审计、带版本（不对 409）；组件范围带组件名；没登记比例的组件 400；
// 算过之后改了标出"计算之后改过"、待处理里算一条；计算后各行给出税费、共有成本、组件成本，组件行给出分到、组件成本，逐行恒等。
func TestDeductionsAPI(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	d := e.detail(e.c, p.ID)
	if d.Deductions == nil || d.Deductions.Revision != 0 || len(d.Deductions.Items) != 0 || d.Deductions.ChangedAfterCalculation {
		t.Fatalf("%+v", d.Deductions)
	}
	gear := e.component["账号 1/齿轮工坊"]
	body := map[string]any{"revision": 0, "items": []map[string]any{
		{"name": "增值税", "stage": "tax", "kind": "percent", "value": 600},
		{"name": "宣传", "stage": "cost", "kind": "fixed", "value": 20_000, "component_id": gear},
	}}
	fresh := e.loggedIn(e.admin)
	fresh.do(http.MethodPut, e.periodPath(p.ID, "/deductions"), body).wantError(http.StatusForbidden, "reauth_required")
	var got deductionsView
	e.c.do(http.MethodPut, e.periodPath(p.ID, "/deductions"), body).wantStatus(http.StatusOK).decode(&got)
	if got.Revision != 1 || len(got.Items) != 2 || got.Items[1].ComponentName == nil || *got.Items[1].ComponentName != "齿轮工坊" ||
		got.Items[0].AccountID != nil || got.Items[0].ComponentID != nil {
		t.Fatalf("%+v", got)
	}
	if a := e.lastAuditDetail("income.deductions_set"); !strings.Contains(a, `"revision":1`) || !strings.Contains(a, `"name":"宣传"`) {
		t.Fatalf("审计：%s", a)
	}
	e.c.do(http.MethodPut, e.periodPath(p.ID, "/deductions"), body).wantError(http.StatusConflict, "deductions_stale")
	e.c.do(http.MethodPut, e.periodPath(p.ID, "/deductions"), map[string]any{"revision": 1, "items": []map[string]any{
		{"name": "宣传", "stage": "cost", "kind": "fixed", "value": 1, "component_id": e.component["账号 2/没登记的作品"]},
	}}).wantError(http.StatusBadRequest, "component_not_registered")

	e.setBank(e.c, p.ID, "账号 1", "pe", 663_432)
	e.setBank(e.c, p.ID, "账号 1", "pc", 136_224)
	d = e.detail(e.c, p.ID)
	pe := e.accountRow(d, "账号 1", "pe")
	if !pe.DeductionsPreview || pe.TaxFen == nil || *pe.TaxFen != 39_806 || *pe.AfterTaxFen != 663_432-39_806 || len(pe.Deductions) != 2 {
		t.Fatalf("预览：%+v", pe)
	}
	e.calculate(e.c, p.ID)
	d = e.detail(e.c, p.ID)
	var earned int64
	for _, m := range d.MemberShares {
		earned += m.EarnedFen
	}
	var total int64
	for _, a := range d.Accounts {
		if a.Calculated {
			if a.DeductionsPreview || *a.BankAmountFen != *a.TaxFen+*a.CostFen+*a.DistributableFen+*a.CompanyFen {
				t.Fatalf("%s %s：%+v", a.AccountLabel, a.Platform, a)
			}
			total += *a.TaxFen + *a.CostFen + *a.ComponentCostFen + *a.CompanyFen
		}
	}
	if total+earned != 663_432+136_224 {
		t.Fatalf("到账 = 税费 + 共有成本 + 组件成本 + 应得 + 公账：%d + %d", total, earned)
	}
	gearPE := e.record(d, "账号 1/齿轮工坊", "pe")
	if gearPE.AllottedFen == nil || gearPE.ComponentCostFen == nil || *gearPE.AllottedFen-*gearPE.ComponentCostFen != *gearPE.EarnedFen {
		t.Fatalf("组件行：%+v", gearPE)
	}
	// 算过之后改扣除项：标出，待处理里算一条；结果不变。
	e.c.do(http.MethodPut, e.periodPath(p.ID, "/deductions"), map[string]any{"revision": 1, "items": []map[string]any{
		{"name": "增值税", "stage": "tax", "kind": "percent", "value": 300},
	}}).wantStatus(http.StatusOK).decode(&got)
	if !got.ChangedAfterCalculation {
		t.Fatalf("%+v", got)
	}
	if !strings.Contains(kindsOf(todosOf(t, e.c)), "deductions_changed") {
		t.Fatalf("待处理：%s", kindsOf(todosOf(t, e.c)))
	}
}

// 改回结算单的数：要身份确认；网易还列着一张时到账变成它的数、来源 statement；没有、不止一张时 409。详情里给出来源与对照。
func TestBankFromStatementAPI(t *testing.T) {
	e := newSettleEnv(t)
	p := e.createPeriod(e.c, 2026, 11)
	e.setBank(e.c, p.ID, "账号 1", "pe", 1)
	path := "/api/periods/" + itoa(p.ID) + "/accounts/" + itoa(e.acct["账号 1"]) + "/pe/statement"
	e.c.post(path, nil).wantError(http.StatusConflict, "statement_missing")
	if _, err := e.conn.Exec(`INSERT INTO netease_statements (account_id, platform, netease_id, month, income_fen, tax_fen, play_plan_fen,
		incentive_fen, available_fen, tech_service_fee_fen, total_usage_fen, total_diamond, adjust_diamond, status, type, op_time,
		first_seen_at, last_seen_at) VALUES (?, 'pe', 's1', '2026-11', 700000, 36468, 0, 0, 0, 100, 0, 0, 0, 'applying', 'company_owned', '', 1, 1)`,
		e.acct["账号 1"]); err != nil {
		t.Fatal(err)
	}
	d := e.detail(e.c, p.ID)
	if a := e.accountRow(d, "账号 1", "pe"); a.BankSource == nil || *a.BankSource != "manual" || a.StatementCheck.State != "mismatch" ||
		*a.StatementCheck.AmountFen != 663_432 {
		t.Fatalf("%+v", a)
	}
	if !strings.Contains(kindsOf(todosOf(t, e.c)), "bank_mismatch") {
		t.Fatalf("待处理：%s", kindsOf(todosOf(t, e.c)))
	}
	e.loggedIn(e.admin).post(path, nil).wantError(http.StatusForbidden, "reauth_required")
	e.c.post(path, nil).wantStatus(http.StatusNoContent)
	d = e.detail(e.c, p.ID)
	if a := e.accountRow(d, "账号 1", "pe"); *a.BankAmountFen != 663_432 || *a.BankSource != "statement" || a.BankStatementID == nil ||
		a.StatementCheck.State != "match" {
		t.Fatalf("%+v", a)
	}
	if a := e.lastAuditDetail("income.bank_amounts_set"); !strings.Contains(a, `"source":"statement"`) {
		t.Fatalf("审计：%s", a)
	}
}
