package db

import (
	"context"
	"testing"
)

// 0032（b87）：用 0031 的结构建库，放进一条了结了的、一条没了结的未了结新建，升级后原样；resolution 多一种 not_created、
// 多 resolved_by；submission_sends 多 uncertain_create_id。两个索引还在（同一份提交只能有一条没了结的）。integrity、外键都对。
func TestUpgradeFromVersion31UncertainCreates(t *testing.T) {
	conn := openAt(t, t.TempDir(), 31)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`)
	exec(`INSERT INTO users (id, username, display_name, password_hash, is_active, must_change_password, created_at, updated_at)
		VALUES (7, 'op', '运营', 'x', 1, 0, 0, 0)`)
	exec(`INSERT INTO uncertain_creates (id, account_id, item_name, items_before, first_write_at, uncertain_at, marks, created_at, resolved_at,
		resolution, matched_item_id) VALUES (1, 1, '齿轮工坊', '[]', 5, 6, '{}', 7, 8, 'matched', '4600000000000000001'),
		(2, 1, '青铜重工', '["4600000000000000001"]', 9, 10, '{"urls":[]}', 11, NULL, NULL, NULL)`)
	if err := MigrateTo(context.Background(), conn, 32); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var rows string
	if err := conn.QueryRow(`SELECT group_concat(id || '|' || item_name || '|' || COALESCE(resolution, '-') || '|' || COALESCE(matched_item_id, '-') ||
		'|' || COALESCE(resolved_by, '-'), ';') FROM (SELECT * FROM uncertain_creates ORDER BY id)`).Scan(&rows); err != nil ||
		rows != "1|齿轮工坊|matched|4600000000000000001|-;2|青铜重工|-|-|-" {
		t.Fatalf("%s %v", rows, err)
	}
	exec(`UPDATE uncertain_creates SET resolved_at = 20, resolution = 'not_created', resolved_by = 7 WHERE id = 2`)
	for _, q := range []string{`UPDATE uncertain_creates SET resolution = 'gone' WHERE id = 2`, `UPDATE uncertain_creates SET resolved_at = NULL WHERE id = 2`,
		`UPDATE uncertain_creates SET resolved_by = 99 WHERE id = 2`} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("%s 应被挡住", q)
		}
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name IN ('idx_uncertain_creates_open', 'idx_uncertain_creates_submission')`).
		Scan(&n); err != nil || n != 2 {
		t.Fatalf("索引：%d %v", n, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('submission_sends') WHERE name = 'uncertain_create_id'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("submission_sends.uncertain_create_id：%d %v", n, err)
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
