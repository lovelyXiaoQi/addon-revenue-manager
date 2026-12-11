package db

import (
	"context"
	"testing"
)

// 0037（b97）：用 0036 的结构建库，放进一个上架项，升级后多 status_at，补成 last_seen_at；原来的列原样。integrity 对。
func TestUpgradeFromVersion36StatusAt(t *testing.T) {
	conn := openAt(t, t.TempDir(), 36)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '齿轮工坊', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at)
		VALUES (5, 1, 1, 'pe', '4600000000000000001', 'accept', 3, 4)`)
	if err := MigrateTo(context.Background(), conn, 37); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT status || '|' || first_seen_at || '|' || last_seen_at || '|' || status_at FROM listings`).Scan(&row); err != nil ||
		row != "accept|3|4|4" {
		t.Fatalf("%s %v", row, err)
	}
	var chk string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
}
