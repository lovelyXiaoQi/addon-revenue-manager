package db

import (
	"context"
	"testing"
)

// 0035（b94）：用 0034 的结构建库，放进一次作品操作，升级后多 base_error_code；原来的行原样。integrity、外键都对。
func TestUpgradeFromVersion34BaseErrorCode(t *testing.T) {
	conn := openAt(t, t.TempDir(), 34)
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
	exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, error_code, created_at, updated_at)
		VALUES (5, 1, 'pe', '4600000000000000001', 'attach_master', 'unknown', 'slaves_missing', 0, 0)`)
	if err := MigrateTo(context.Background(), conn, 35); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT error_code || '|' || COALESCE(base_error_code, '-') FROM work_operations`).Scan(&row); err != nil || row != "slaves_missing|-" {
		t.Fatalf("%s %v", row, err)
	}
	var chk string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
}
