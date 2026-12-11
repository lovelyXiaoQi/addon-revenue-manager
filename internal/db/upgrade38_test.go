package db

import (
	"context"
	"testing"
)

// 0038（b103）：用 0037 的结构建库，放进一个上架项，升级后多 appoint_online_time（空，等下一次读作品列表）；status_at 全部置空
// （r17 P1：不回填，只记之后亲眼看到的变化）；别的列原样。
func TestUpgradeFromVersion37AppointOnline(t *testing.T) {
	conn := openAt(t, t.TempDir(), 37)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '齿轮工坊', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, status_at, first_seen_at, last_seen_at)
		VALUES (5, 1, 1, 'pe', '4600000000000000001', 'accept', 4, 3, 4)`)
	if err := MigrateTo(context.Background(), conn, 38); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT status || '|' || last_seen_at || '|' || COALESCE(status_at, '-') || '|' || COALESCE(appoint_online_time, '-')
		FROM listings`).Scan(&row); err != nil || row != "accept|4|-|-" {
		t.Fatalf("%s %v", row, err)
	}
	var chk string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
}
