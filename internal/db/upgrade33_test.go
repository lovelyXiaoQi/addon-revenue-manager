package db

import (
	"context"
	"testing"
)

// 0033（b89）：用 0032 的结构建库，放进一次作品操作，升级后多八列：摘要只收 64 位小写十六进制，几列 JSON 只收 JSON，
// lost_acknowledged 默认 0；原来的行原样。integrity、外键都对。
func TestUpgradeFromVersion32AttachReview(t *testing.T) {
	conn := openAt(t, t.TempDir(), 32)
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
	if err := MigrateTo(context.Background(), conn, 33); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT kind || '|' || state || '|' || lost_acknowledged || '|' || COALESCE(list_digest, '-') || '|' || COALESCE(confirmed_by, '-')
		FROM work_operations`).Scan(&row); err != nil || row != "apply_review|done|0|-|-" {
		t.Fatalf("%s %v", row, err)
	}
	for _, q := range []string{`UPDATE work_operations SET list_digest = 'ABC' WHERE id = 1`, `UPDATE work_operations SET related_before = '{' WHERE id = 1`,
		`UPDATE work_operations SET related_changed = 'x' WHERE id = 1`, `UPDATE work_operations SET residue_dropped = '[' WHERE id = 1`,
		`UPDATE work_operations SET lost_acknowledged = 2 WHERE id = 1`, `UPDATE work_operations SET confirmed_by = 99 WHERE id = 1`} {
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
