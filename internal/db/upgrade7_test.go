package db

import (
	"context"
	"database/sql"
	"strings"
	"testing"
)

// 0007：用 0006 的结构建库、放进作品、流水、争议，升级后数据都在；已有的上架项没有下限（看见上架的那天照旧记着，不再
// 当下限用）、也没有确认没上架的日子；争议的版本是 1；关联日的表能用；网易账号不在暂停取数的状态。
func TestUpgradeFromVersion6AddsBoundsAndDisputeVersions(t *testing.T) {
	conn := openAt(t, t.TempDir(), 6)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, session_state, netease_user_id, created_at, updated_at) VALUES (1, '账号 1', 'ok', 'u-1', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES
		(1, 1, '4600000000000000001', '甲', 0, 0), (2, 1, '4600000000000000002', '乙', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, online_time, first_seen_at, last_seen_at,
		ever_listed, listed_seen_day) VALUES
		(1, 1, 1, 'pe', '4600000000000000001', 'online', '2026-11-01 10:00:00', 0, 0, 1, '2026-11-04'),
		(2, 2, 1, 'pe', '4600000000000000002', 'reviewing', NULL, 0, 0, 0, NULL)`)
	exec(`INSERT INTO flow_daily (listing_id, day, order_count, gross_diamonds, net_diamonds, fetched_at) VALUES
		(1, '2026-11-04', 0, 0, 0, 0), (1, '2026-11-05', 2, 200, 200, 1800000000)`)
	exec(`INSERT INTO flow_disputes (listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds,
		old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds, new_refund_diamonds,
		new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
		VALUES (1, '2026-11-04', 'shrunk', 'b1', 1, 0, 100, 0, 100, 1700000000, 0, 0, 0, 0, 0, 1800000000, 1, 1)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 7 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	rows, err := conn.Query(`SELECT id, COALESCE(listed_seen_day, '-'), COALESCE(unlisted_seen_day, '-'), COALESCE(listed_from_day, '-'),
		ever_listed FROM listings ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var id, ever int
		var seen, unlisted, from string
		if err := rows.Scan(&id, &seen, &unlisted, &from, &ever); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{itoa(int64(id)), seen, unlisted, from, itoa(int64(ever))}, "|"))
	}
	rows.Close()
	if strings.Join(got, ";") != "1|2026-11-04|-|-|1;2|-|-|-|0" {
		t.Fatalf("上架项：%v", got)
	}
	var n, version int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM flow_daily`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("流水：%d %v", n, err)
	}
	if err := conn.QueryRow(`SELECT version FROM flow_disputes WHERE batch = 'b1'`).Scan(&version); err != nil || version != 1 {
		t.Fatalf("争议的版本：%d %v", version, err)
	}
	var blocked sql.NullInt64
	var uid string
	if err := conn.QueryRow(`SELECT identity_mismatch_at, netease_user_id FROM netease_accounts WHERE id = 1`).Scan(&blocked, &uid); err != nil ||
		blocked.Valid || uid != "u-1" {
		t.Fatalf("网易账号：%v %q %v", blocked, uid, err)
	}

	// 新的列和表能用；约束挡得住不对的值。
	exec(`UPDATE listings SET unlisted_seen_day = '2026-11-20', listed_from_day = '2026-11-20' WHERE id = 2`)
	for _, q := range []string{
		`UPDATE listings SET unlisted_seen_day = '2026/11/20' WHERE id = 2`,
		`UPDATE listings SET listed_from_day = '2026-11-31' WHERE id = 2`,
		`UPDATE flow_disputes SET version = 0`,
		`INSERT INTO flow_dispute_links (batch, listing_id, day, old_order_count, old_net_diamonds, new_order_count, new_net_diamonds, created_at)
		 VALUES ('b1', 1, '2026-11-05', 2, 200, 2, 200, 1)`,
		`INSERT INTO flow_dispute_links (batch, listing_id, day, old_order_count, old_net_diamonds, new_order_count, new_net_diamonds, created_at)
		 VALUES ('b1', 99, '2026-11-05', 1, 100, 2, 200, 1)`,
		`INSERT INTO flow_dispute_links (batch, listing_id, day, old_order_count, old_net_diamonds, new_order_count, new_net_diamonds, created_at)
		 VALUES ('b1', 1, 'bad', 1, 100, 2, 200, 1)`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("应被挡住：%s", q)
		}
	}
	link := `INSERT INTO flow_dispute_links (batch, listing_id, day, old_order_count, old_net_diamonds, new_order_count, new_net_diamonds, created_at)
		 VALUES ('b1', 1, '2026-11-05', 1, 100, 2, 200, 1)`
	exec(link)
	if _, err := conn.Exec(link); err == nil {
		t.Error("同一批次同一天只有一行")
	}
	fk, err := conn.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if fk.Next() {
		t.Fatal("foreign_key_check 有输出")
	}
	fk.Close()
	var integrity string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&integrity); err != nil || integrity != "ok" {
		t.Fatalf("integrity_check：%q %v", integrity, err)
	}
}
