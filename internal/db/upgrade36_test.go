package db

import (
	"context"
	"testing"
)

// 0036（b99）：用 0035 的结构建库，放进一次挂到主包，升级后多 lost_acked（空）；不是合法 JSON 的写不进。integrity 对。
func TestUpgradeFromVersion35LostAcked(t *testing.T) {
	conn := openAt(t, t.TempDir(), 35)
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
	exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, lost_acknowledged, created_at, updated_at)
		VALUES (5, 1, 'pe', '4600000000000000001', 'attach_master', 'done', 1, 0, 0)`)
	if err := MigrateTo(context.Background(), conn, 36); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT state || '|' || lost_acknowledged || '|' || COALESCE(lost_acked, '-') FROM work_operations`).Scan(&row); err != nil ||
		row != "done|1|-" {
		t.Fatalf("%s %v", row, err)
	}
	exec(`UPDATE work_operations SET lost_acked = '["4600000000000000009"]'`)
	if _, err := conn.Exec(`UPDATE work_operations SET lost_acked = 'not json'`); err == nil {
		t.Fatal("不是 JSON 也写进去了")
	}
	var chk string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
}
