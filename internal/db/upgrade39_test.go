package db

import (
	"context"
	"testing"
)

// 0039（b102）：用 0038 的结构建库，放进一次作品操作，升级后多 pass_check、price_new、price_before、price_after（都空）；价格那三列
// 只收合法 JSON，pass_check 只收 0 / 1。integrity 对。
func TestUpgradeFromVersion38SelfTestPrice(t *testing.T) {
	conn := openAt(t, t.TempDir(), 38)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '齿轮工坊', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at)
		VALUES (5, 1, 1, 'pe', '4600000000000000001', 'online', 3, 4)`)
	exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, created_at, updated_at)
		VALUES (5, 1, 'pe', '4600000000000000001', 'online', 'done', 0, 0)`)
	if err := MigrateTo(context.Background(), conn, 39); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT kind || '|' || COALESCE(pass_check, '-') || '|' || COALESCE(price_new, '-') || '|' || COALESCE(price_before, '-') ||
		'|' || COALESCE(price_after, '-') FROM work_operations`).Scan(&row); err != nil || row != "online|-|-|-|-" {
		t.Fatalf("%s %v", row, err)
	}
	exec(`UPDATE work_operations SET kind = 'change_price', price_new = '{"price":1000,"price_rank":2,"price_type":"diamond"}'`)
	for _, bad := range []string{`UPDATE work_operations SET price_after = 'x'`, `UPDATE work_operations SET pass_check = 2`} {
		if _, err := conn.Exec(bad); err == nil {
			t.Fatalf("%s 写进去了", bad)
		}
	}
	var chk string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
}
