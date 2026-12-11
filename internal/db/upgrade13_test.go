package db

import (
	"context"
	"testing"
)

// 0013：用 0012 的结构建库，放进流水、变多的记录、没裁决的和采用了的争议、拉取状态，升级后：seen_since 取"涨到现在这个
// 订单数"最早的那一次变多，没有的是 0；争议的 old_seen_since 取库里那一天（订单数还是争议时的）的 seen_since，采用了的、
// 库里没有的是 0；reached_today_at 是 NULL；数据都在，外键和 integrity 都对；负数挡得住。
func TestUpgradeFromVersion12BackfillsSeenSince(t *testing.T) {
	conn := openAt(t, t.TempDir(), 12)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '甲', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at)
		VALUES (1, 1, 1, 'pe', '4600000000000000001', 'online', 0, 0)`)
	exec(`INSERT INTO flow_daily (listing_id, day, order_count, gross_diamonds, net_diamonds, fetched_at) VALUES
		(1, '2026-11-20', 2, 200, 200, 900),
		(1, '2026-11-21', 3, 300, 300, 0),
		(1, '2026-11-22', 1, 100, 100, 950),
		(1, '2026-11-23', 0, 0, 0, 950)`)
	// 11-20：0→2（100）、2→3（300，之后被采用成 2）、2→... 没有；涨到 2 的最早一次是 100。11-22：0→1（500）、1→2（600，后来又少了）。
	exec(`INSERT INTO flow_growth (listing_id, day, at, old_order_count, old_net_diamonds, new_order_count, new_net_diamonds) VALUES
		(1, '2026-11-20', 100, 0, 0, 2, 200), (1, '2026-11-20', 300, 2, 200, 3, 300), (1, '2026-11-20', 700, 1, 100, 2, 200),
		(1, '2026-11-22', 500, 0, 0, 1, 100), (1, '2026-11-22', 600, 1, 100, 2, 200)`)
	const cols = `(listing_id, day, kind, batch, stored, old_order_count, old_refund_count, old_gross_diamonds, old_refund_diamonds,
		old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds, new_refund_diamonds, new_net_diamonds,
		new_fetched_at, first_seen_at, last_seen_at, resolution, resolved_by, resolved_at, version)`
	exec(`INSERT INTO flow_disputes ` + cols + ` VALUES
		(1, '2026-11-21', 'shrunk', 'b1', 1, 3, 0, 300, 0, 300, 800, 1, 0, 100, 0, 100, 900, 900, 900, NULL, NULL, NULL, 2),
		(1, '2026-11-22', 'shrunk', 'b0', 1, 2, 0, 200, 0, 200, 650, 1, 0, 100, 0, 100, 700, 700, 700, 'accept', NULL, 710, 1),
		(1, '2026-11-19', 'untrusted', 'u1', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 900, 900, 900, NULL, NULL, NULL, 1),
		(1, '2026-11-20', 'lead_zero', 'b2', 1, 2, 0, 200, 0, 200, 900, 0, 0, 0, 0, 0, 900, 900, 900, NULL, NULL, NULL, 1)`)
	exec(`INSERT INTO sync_state (listing_id, last_success_at, failures) VALUES (1, 950, 0)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 13 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	var chk string
	var fk int
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Fatalf("外键：%d %v", fk, err)
	}
	seen := map[string]int64{}
	rows, err := conn.Query(`SELECT day, seen_since FROM flow_daily WHERE listing_id = 1`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var day string
		var at int64
		if err := rows.Scan(&day, &at); err != nil {
			t.Fatal(err)
		}
		seen[day] = at
	}
	rows.Close()
	// 11-20 现在 2 单：涨到 2 的最早一次 100；11-21 3 单没有变多的记录：0；11-22 1 单：500；11-23 0 单：0。
	if seen["2026-11-20"] != 100 || seen["2026-11-21"] != 0 || seen["2026-11-22"] != 500 || seen["2026-11-23"] != 0 || len(seen) != 4 {
		t.Fatalf("seen_since：%v", seen)
	}
	old := map[string]int64{}
	rows, err = conn.Query(`SELECT batch, old_seen_since FROM flow_disputes`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var b string
		var at int64
		if err := rows.Scan(&b, &at); err != nil {
			t.Fatal(err)
		}
		old[b] = at
	}
	rows.Close()
	// b1：库里 11-21 还是争议时的 3 单，它的 seen_since（0）；b2：11-20 还是 2 单：100；b0：已经采用成 1 单（不是争议时的
	// 2 单）：0；u1：库里没有：0。
	if old["b1"] != 0 || old["b2"] != 100 || old["b0"] != 0 || old["u1"] != 0 || len(old) != 4 {
		t.Fatalf("old_seen_since：%v", old)
	}
	exec(`UPDATE flow_daily SET seen_since = 1234 WHERE day = '2026-11-21'`)
	exec(`UPDATE flow_disputes SET old_seen_since = 1234 WHERE batch = 'b1'`)
	var reached any
	var success int64
	if err := conn.QueryRow(`SELECT reached_today_at, last_success_at FROM sync_state WHERE listing_id = 1`).Scan(&reached, &success); err != nil ||
		reached != nil || success != 950 {
		t.Fatalf("拉取状态：%v %d %v", reached, success, err)
	}
	exec(`UPDATE sync_state SET reached_today_at = 960 WHERE listing_id = 1`)
	// 新写的行不给 seen_since 时是 0（不明）。
	exec(`INSERT INTO flow_daily (listing_id, day, order_count, gross_diamonds, net_diamonds, fetched_at) VALUES (1, '2026-11-24', 1, 1, 1, 1)`)
	for _, q := range []string{
		`UPDATE flow_daily SET seen_since = -1 WHERE day = '2026-11-20'`,
		`UPDATE flow_disputes SET old_seen_since = -1 WHERE batch = 'b1'`,
		`UPDATE sync_state SET reached_today_at = -1`,
		`UPDATE flow_daily SET seen_since = 'x' WHERE day = '2026-11-20'`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("应该被挡住：%s", q)
		}
	}
}
