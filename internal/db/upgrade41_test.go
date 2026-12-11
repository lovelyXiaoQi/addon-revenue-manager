package db

import (
	"context"
	"testing"
)

// 0041（b106）：用 0040 的结构建库，放进一个上架项，升级后多 review_rounds、review_reads 两张表（空）；同一件作品同一轮只能有一行；
// 来源、结果只收认得的值。integrity、外键都对。
func TestUpgradeFromVersion40ReviewRounds(t *testing.T) {
	conn := openAt(t, t.TempDir(), 40)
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
	if err := MigrateTo(context.Background(), conn, 41); err != nil {
		t.Fatalf("升级：%v", err)
	}
	exec(`INSERT INTO review_rounds (listing_id, apply_review_time, status, source, first_seen_at, last_seen_at) VALUES (5, 'a', 'reject', 'notify', 1, 1)`)
	exec(`INSERT INTO review_reads (listing_id, fetched_at, outcome) VALUES (5, 1, 'none')`)
	for _, bad := range []string{
		`INSERT INTO review_rounds (listing_id, apply_review_time, status, source, first_seen_at, last_seen_at) VALUES (5, 'a', 'reject', 'notify', 2, 2)`,
		`INSERT INTO review_rounds (listing_id, apply_review_time, status, source, first_seen_at, last_seen_at) VALUES (5, 'b', 'reject', 'other', 2, 2)`,
		`UPDATE review_reads SET outcome = 'maybe'`,
	} {
		if _, err := conn.Exec(bad); err == nil {
			t.Fatalf("%s 写进去了", bad)
		}
	}
	var chk string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
}
