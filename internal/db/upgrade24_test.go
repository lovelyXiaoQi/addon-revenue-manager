package db

import (
	"context"
	"testing"
)

// 0024（评审 r9 L3）：用 0023 的结构建库，放进上架项，升级后：原来的列原样、新加的 sync_pc_flag、can_sync_pc 为空；只收 0、1、
// 空；integrity、外键都对。
func TestUpgradeFromVersion23AddsListingSyncPCFlags(t *testing.T) {
	conn := openAt(t, t.TempDir(), 23)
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

	if err := MigrateTo(context.Background(), conn, 24); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT platform || '|' || item_id || '|' || status || '|' || first_seen_at || '|' || last_seen_at || '|' ||
		COALESCE(sync_pc_flag, 'null') || '|' || COALESCE(can_sync_pc, 'null') FROM listings WHERE id = 5`).Scan(&row); err != nil ||
		row != "pe|4600000000000000001|online|3|4|null|null" {
		t.Fatalf("升级后的上架项：%s %v", row, err)
	}
	exec(`UPDATE listings SET sync_pc_flag = 1, can_sync_pc = 0 WHERE id = 5`)
	for _, q := range []string{`UPDATE listings SET sync_pc_flag = 2 WHERE id = 5`, `UPDATE listings SET can_sync_pc = -1 WHERE id = 5`,
		`UPDATE listings SET can_sync_pc = 'true' WHERE id = 5`} {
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
