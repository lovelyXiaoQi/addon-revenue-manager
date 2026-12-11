package db

import (
	"context"
	"testing"
)

// 0020：用 0019 的结构建库，放进一期算过的结算期，升级后：到账的来源是"手动"、依据的结算单为空、定格的扣除为空（按 0），结算期的
// 扣除项版本是 0、没有扣除项；原来的数字原样；新表的约束挡得住组件范围的税费、比例超过 100%、重名；外键、integrity 都对。
func TestUpgradeFromVersion19AddsDeductions(t *testing.T) {
	conn := openAt(t, t.TempDir(), 19)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '齿轮工坊', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, first_seen_at, last_seen_at) VALUES
		(1, 1, 1, 'pe', '4600000000000000001', 0, 0)`)
	exec(`INSERT INTO periods (id, year, month, start_day, end_day, settlement_day, created_at) VALUES (1, 2026, 11, '2026-10-23', '2026-11-21', 21, 0)`)
	exec(`INSERT INTO period_accounts (period_id, account_id, platform, bank_amount_fen, total_diamonds, registered_diamonds, distributable_fen,
		company_fen, calculated_at) VALUES (1, 1, 'pe', 1000, 10, 10, 1000, 0, 5)`)
	exec(`INSERT INTO period_records (period_id, listing_id, net_diamonds, earned_fen) VALUES (1, 1, 10, 1000)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 20 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	var chk string
	var fk int
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Fatalf("外键：%d %v", fk, err)
	}
	var row string
	if err := conn.QueryRow(`SELECT bank_amount_fen || '|' || bank_source || '|' || COALESCE(bank_statement_id, '-') || '|' ||
		COALESCE(tax_fen, '-') || '|' || COALESCE(cost_fen, '-') || '|' || COALESCE(component_cost_fen, '-') || '|' ||
		COALESCE(deductions_revision, '-') || '|' || distributable_fen || '|' || company_fen FROM period_accounts`).Scan(&row); err != nil ||
		row != "1000|manual|-|-|-|-|-|1000|0" {
		t.Fatalf("到账：%s %v", row, err)
	}
	var rec, rev string
	if err := conn.QueryRow(`SELECT earned_fen || '|' || COALESCE(allotted_fen, '-') || '|' || COALESCE(component_cost_fen, '-') FROM period_records`).
		Scan(&rec); err != nil || rec != "1000|-|-" {
		t.Fatalf("定格：%s %v", rec, err)
	}
	if err := conn.QueryRow(`SELECT deductions_revision FROM periods`).Scan(&rev); err != nil || rev != "0" {
		t.Fatalf("版本：%s %v", rev, err)
	}
	ins := `INSERT INTO period_deductions (period_id, position, name, stage, kind, value, account_id, platform, component_id) VALUES (1, ?, ?, ?, ?, ?, ?, ?, ?)`
	exec(ins, 0, "增值税", "tax", "percent", 600, nil, nil, nil)
	exec(ins, 1, "宣传", "cost", "fixed", 5000, nil, nil, 1)
	exec(ins, 2, "增值税", "cost", "percent", 100, 1, "pe", nil)
	for what, args := range map[string][]any{
		"税费不能按组件":   {3, "a", "tax", "fixed", 1, nil, nil, 1},
		"比例超过 100%": {3, "b", "tax", "percent", 10001, nil, nil, nil},
		"同一阶段重名":    {3, "增值税", "tax", "percent", 1, nil, nil, nil},
		"金额不能是 0":   {3, "c", "cost", "fixed", 0, nil, nil, nil},
		"账号没有平台":    {3, "d", "cost", "fixed", 1, 1, nil, nil},
		"账号和组件都给":   {3, "e", "cost", "fixed", 1, 1, "pe", 1},
		"位置超过 39":   {40, "f", "cost", "fixed", 1, nil, nil, nil},
	} {
		if _, err := conn.Exec(ins, args...); err == nil {
			t.Errorf("%s：应该被挡住", what)
		}
	}
	if _, err := conn.Exec(`UPDATE period_accounts SET bank_source = 'auto'`); err == nil {
		t.Error("来源只能是 manual、statement")
	}
}
