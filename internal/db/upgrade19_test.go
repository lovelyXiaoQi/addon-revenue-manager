package db

import (
	"context"
	"strings"
	"testing"
)

// 0019：用 0018 的结构建库，放进网易账号，升级后：账号多出 pay_type（空）、原来的列原样；多出结算单和读结算单进度两张表，约束挡得住
// 平台、月份写错的、同一张重复的、最近一次看到早于第一次的、失败次数与时刻对不上的；外键、integrity 都对。
func TestUpgradeFromVersion18AddsStatements(t *testing.T) {
	conn := openAt(t, t.TempDir(), 18)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, session_state, nickname, created_at, updated_at) VALUES (1, '账号 1', 'ok', '昵称', 0, 0)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 19 {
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
	var acct string
	if err := conn.QueryRow(`SELECT label || '|' || nickname || '|' || COALESCE(pay_type, '-') FROM netease_accounts WHERE id = 1`).Scan(&acct); err != nil ||
		acct != "账号 1|昵称|-" {
		t.Fatalf("账号：%s %v", acct, err)
	}
	exec(`UPDATE netease_accounts SET pay_type = 'company_owned' WHERE id = 1`)
	row := `INSERT INTO netease_statements (account_id, platform, netease_id, month, income_fen, tax_fen, play_plan_fen, incentive_fen,
		available_fen, tech_service_fee_fen, total_usage_fen, total_diamond, adjust_diamond, status, type, op_time, first_seen_at, last_seen_at)
		VALUES (1, ?, ?, ?, 100, 0, 0, 0, 100, 0, 0, 10, 0, 'applying', 'company_owned', '', ?, ?)`
	exec(row, "pe", "a1", "2026-11", 5, 6)
	exec(`INSERT INTO netease_statement_reads (account_id, platform, first_ok_at, last_ok_at) VALUES (1, 'pe', 5, 6)`)
	exec(`INSERT INTO netease_statement_reads (account_id, platform, failures, last_error, last_error_at) VALUES (1, 'pc', 1, 'x', 7)`)
	for what, q := range map[string]struct {
		q    string
		args []any
	}{
		"平台不对":      {row, []any{"comp", "a2", "2026-11", 5, 6}},
		"月份写法不对":    {row, []any{"pe", "a2", "202611", 5, 6}},
		"同一张重复":     {row, []any{"pe", "a1", "2026-12", 5, 6}},
		"最近看到早于第一次": {row, []any{"pe", "a3", "2026-11", 6, 5}},
		"编号太长":      {row, []any{"pe", strings.Repeat("a", 65), "2026-11", 5, 6}},
		"没有账号":      {`INSERT INTO netease_statement_reads (account_id, platform, first_ok_at, last_ok_at) VALUES (9, 'pe', 1, 1)`, nil},
		"成功和失败都没有":  {`INSERT INTO netease_statement_reads (account_id, platform) VALUES (1, 'pe')`, nil},
		"失败了没有时刻":   {`UPDATE netease_statement_reads SET failures = 2, last_error_at = NULL WHERE platform = 'pc'`, nil},
		"结算类型太长":    {`UPDATE netease_accounts SET pay_type = ? WHERE id = 1`, []any{strings.Repeat("a", 65)}},
		"结算类型是空串":   {`UPDATE netease_accounts SET pay_type = '' WHERE id = 1`, nil},
	} {
		if _, err := conn.Exec(q.q, q.args...); err == nil {
			t.Errorf("%s：应该被挡住", what)
		}
	}
}
