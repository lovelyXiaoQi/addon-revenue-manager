package db

import (
	"context"
	"testing"
)

// 0042（b115）：用 0041 的结构建库，放进一轮审核，升级后多 inferred（原来的行是 0）；只收 0、1。integrity 对。
func TestUpgradeFromVersion41ReviewInferred(t *testing.T) {
	conn := openAt(t, t.TempDir(), 41)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '齿轮工坊', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at)
		VALUES (5, 1, 1, 'pe', '4600000000000000001', 'reject', 3, 4)`)
	exec(`INSERT INTO review_rounds (listing_id, apply_review_time, status, feedback, source, first_seen_at, last_seen_at)
		VALUES (5, 'a', 'reject', '图标不清晰', 'notify', 1, 2)`)
	if err := MigrateTo(context.Background(), conn, 42); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT apply_review_time || '|' || feedback || '|' || inferred FROM review_rounds`).Scan(&row); err != nil || row != "a|图标不清晰|0" {
		t.Fatalf("%s %v", row, err)
	}
	exec(`INSERT INTO review_rounds (listing_id, apply_review_time, status, source, first_seen_at, last_seen_at, inferred) VALUES (5, 'b', 'reject', 'notify', 3, 3, 1)`)
	if _, err := conn.Exec(`UPDATE review_rounds SET inferred = 2`); err == nil {
		t.Fatal("inferred = 2 写进去了")
	}
	var chk string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
}
