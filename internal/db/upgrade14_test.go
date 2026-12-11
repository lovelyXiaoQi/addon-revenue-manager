package db

import (
	"context"
	"strings"
	"testing"
)

// 0014：用 0013 的结构建库，放进作品和通知对照的底，升级后已有的行都在、新加的 apply_review_time 两列是 NULL；能写原文；
// 空串、超过 64 个字符的挡得住。
func TestUpgradeFromVersion13AddsApplyReviewTime(t *testing.T) {
	conn := openAt(t, t.TempDir(), 13)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '甲', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, online_time, first_seen_at, last_seen_at)
		VALUES (1, 1, 1, 'pe', '4600000000000000001', 'reject', '2026-06-01 10:00:00', 5, 6)`)
	exec(`INSERT INTO notify_listings (listing_id, status) VALUES (1, 'reject')`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 14 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	var status, online string
	var first, last int64
	var listingApply, notifyApply any
	if err := conn.QueryRow(`SELECT l.status, l.online_time, l.first_seen_at, l.last_seen_at, l.apply_review_time, n.apply_review_time
		FROM listings l JOIN notify_listings n ON n.listing_id = l.id WHERE l.id = 1`).
		Scan(&status, &online, &first, &last, &listingApply, &notifyApply); err != nil {
		t.Fatal(err)
	}
	if status != "reject" || online != "2026-06-01 10:00:00" || first != 5 || last != 6 || listingApply != nil || notifyApply != nil {
		t.Fatalf("升级后：%s %s %d %d %v %v", status, online, first, last, listingApply, notifyApply)
	}
	const raw = "2026-12-08T18:12:47.203000+00:00"
	exec(`UPDATE listings SET apply_review_time = ?`, raw)
	exec(`UPDATE notify_listings SET apply_review_time = ?`, raw)
	for _, q := range []string{
		`UPDATE listings SET apply_review_time = ''`,
		`UPDATE notify_listings SET apply_review_time = ''`,
		`UPDATE listings SET apply_review_time = '` + strings.Repeat("9", 65) + `'`,
		`UPDATE notify_listings SET apply_review_time = '` + strings.Repeat("9", 65) + `'`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("应该被挡住：%.60s", q)
		}
	}
}
