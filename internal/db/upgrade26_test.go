package db

import (
	"context"
	"testing"
)

// 0026（b77）：用 0025 的结构建库，放进上架项，升级后：原来的列原样、新加的 pri_type 为空、只收 0–999999；发送任务多一列
// dlc_master_detail，只收 JSON。integrity、外键都对。
func TestUpgradeFromVersion25AddsListingPriType(t *testing.T) {
	conn := openAt(t, t.TempDir(), 25)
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
	if err := MigrateTo(context.Background(), conn, 26); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT item_id || '|' || status || '|' || COALESCE(pri_type, 'null') FROM listings WHERE id = 5`).Scan(&row); err != nil ||
		row != "4600000000000000001|online|null" {
		t.Fatalf("%s %v", row, err)
	}
	exec(`UPDATE listings SET pri_type = 9 WHERE id = 5`)
	for _, q := range []string{`UPDATE listings SET pri_type = -1 WHERE id = 5`, `UPDATE listings SET pri_type = 'x' WHERE id = 5`,
		`INSERT INTO submission_sends (submission_id, started_at, updated_at, dlc_master_detail) VALUES (1, 0, 0, 'x')`} {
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
