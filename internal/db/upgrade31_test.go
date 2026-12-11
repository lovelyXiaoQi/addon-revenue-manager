package db

import (
	"context"
	"testing"
)

// 0031（b85）：用 0030 的结构建库，放进一次作品操作，升级后多四列：主包编号只收 19 位数字，名单只收 JSON；原来的行原样。
// integrity、外键都对。
func TestUpgradeFromVersion30AddsAttachMaster(t *testing.T) {
	conn := openAt(t, t.TempDir(), 30)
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
	if err := MigrateTo(context.Background(), conn, 31); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT kind || '|' || state || '|' || COALESCE(master_item_id, '-') || '|' || COALESCE(list_before, '-') FROM work_operations`).Scan(&row); err != nil ||
		row != "apply_review|done|-|-" {
		t.Fatalf("%s %v", row, err)
	}
	exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, master_item_id, master_name, list_before, missing, created_at, updated_at)
		VALUES (5, 1, 'pe', '4600000000000000001', 'attach_master', 'unknown', '4600000000000000002', '主包', '[{"item_id":"4600000000000000003"}]', '[]', 0, 0)`)
	for _, q := range []string{`UPDATE work_operations SET master_item_id = '12' WHERE id = 2`, `UPDATE work_operations SET list_before = '[' WHERE id = 2`,
		`UPDATE work_operations SET missing = 'x' WHERE id = 2`} {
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
