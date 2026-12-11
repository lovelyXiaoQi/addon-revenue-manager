package db

import (
	"context"
	"testing"
)

// 0034（b92）：用 0033 的结构建库，放进一次作品操作，升级后多四列（预约时刻只收"YYYY-MM-DD HH:MM:00"，确认的名字 1–200 个字）；
// 新的种类（delete、online、appoint_online、cancel_appoint）照 kind 原来的约束就能存。integrity、外键都对。
func TestUpgradeFromVersion33Lifecycle(t *testing.T) {
	conn := openAt(t, t.TempDir(), 33)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '齿轮工坊', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at)
		VALUES (5, 1, 1, 'pe', '4600000000000000001', 'init', 3, 4)`)
	exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, created_at, updated_at)
		VALUES (5, 1, 'pe', '4600000000000000001', 'apply_review', 'done', 0, 0)`)
	if err := MigrateTo(context.Background(), conn, 34); err != nil {
		t.Fatalf("升级：%v", err)
	}
	for _, k := range []string{"delete", "online", "appoint_online", "cancel_appoint"} {
		exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, created_at, updated_at, appoint_time, confirm_name)
			VALUES (5, 1, 'pe', '4600000000000000001', ?, 'failed', 0, 0, '2026-12-20 10:00:00', '齿轮工坊')`, k)
	}
	for _, q := range []string{`UPDATE work_operations SET appoint_time = '2026-12-20 10:00:30' WHERE id = 2`,
		`UPDATE work_operations SET appoint_time = '2026-12-20T10:00:00Z' WHERE id = 2`, `UPDATE work_operations SET confirm_name = '' WHERE id = 2`} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("%s 应被挡住", q)
		}
	}
	var chk string
	var fk int
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Fatalf("外键：%d %v", fk, err)
	}
}
