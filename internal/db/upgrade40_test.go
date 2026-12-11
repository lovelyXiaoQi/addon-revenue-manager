package db

import (
	"context"
	"testing"
)

// 0040（b107）：用 0039 的结构建库，放进一次做成了的挂到主包，升级后多 detached_at（空）；原来的列原样。integrity 对。
func TestUpgradeFromVersion39Detached(t *testing.T) {
	conn := openAt(t, t.TempDir(), 39)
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
	exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, master_item_id, created_at, updated_at)
		VALUES (5, 1, 'pe', '4600000000000000001', 'attach_master', 'done', '4600000000000000050', 0, 0)`)
	if err := MigrateTo(context.Background(), conn, 40); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT state || '|' || master_item_id || '|' || COALESCE(detached_at, '-') FROM work_operations`).Scan(&row); err != nil ||
		row != "done|4600000000000000050|-" {
		t.Fatalf("%s %v", row, err)
	}
	var chk string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
}
