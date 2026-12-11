package db

import (
	"context"
	"testing"
)

// 0012：用 0011 的结构建库，放进没裁决的和裁决过的争议（带版本）、一个关联日，再删掉编号最大的那一条争议，升级后：
// 各条原样在（stored 都是 1）、编号不复用、关联日照旧、外键和 integrity 都对；变多的记录能记，new 不比 old 多的挡得住；
// 相邻日不可信（untrusted）能记库里没有的那一天，别的种类、保留库里的、库里没有却带着旧值的都挡得住。
func TestUpgradeFromVersion11KeepsDisputesAndLinks(t *testing.T) {
	conn := openAt(t, t.TempDir(), 11)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'a', 'A', 'h', 0, 0)`)
	exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '甲', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at)
		VALUES (1, 1, 1, 'pe', '4600000000000000001', 'online', 0, 0)`)
	const cols = `(listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds, old_refund_diamonds,
		old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds, new_refund_diamonds, new_net_diamonds,
		new_fetched_at, first_seen_at, last_seen_at, resolution, resolved_by, resolved_at, version)`
	exec(`INSERT INTO flow_disputes ` + cols + ` VALUES
		(1, '2026-11-20', 'shrunk', 'b1', 2, 0, 200, 0, 200, 100, 1, 0, 100, 0, 100, 200, 200, 300, NULL, NULL, NULL, 3),
		(1, '2026-11-18', 'lead_zero', 'b0', 1, 0, 10, 0, 10, 50, 0, 0, 0, 0, 0, 60, 60, 60, 'keep', 1, 70, 1),
		(1, '2026-11-19', 'empty', 'b9', 4, 0, 40, 0, 40, 50, 0, 0, 0, 0, 0, 60, 60, 60, 'accept', 1, 70, 2)`)
	exec(`DELETE FROM flow_disputes WHERE batch = 'b9'`) // 删掉编号最大的：计数仍是 3
	exec(`INSERT INTO flow_dispute_links (batch, listing_id, day, old_order_count, old_net_diamonds, new_order_count, new_net_diamonds, created_at)
		VALUES ('b1', 1, '2026-11-22', 0, 0, 1, 100, 200)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 12 {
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
	type row struct {
		id, stored, version, oldOrders, oldAt int64
		day, kind, batch                      string
		resolution                            any
	}
	rows, err := conn.Query(`SELECT id, day, kind, batch, stored, version, old_order_count, old_fetched_at, resolution FROM flow_disputes ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.day, &r.kind, &r.batch, &r.stored, &r.version, &r.oldOrders, &r.oldAt, &r.resolution); err != nil {
			t.Fatal(err)
		}
		got = append(got, r)
	}
	rows.Close()
	if len(got) != 2 || got[0].id != 1 || got[0].day != "2026-11-20" || got[0].kind != "shrunk" || got[0].version != 3 || got[0].stored != 1 ||
		got[0].oldOrders != 2 || got[0].oldAt != 100 || got[0].resolution != nil ||
		got[1].id != 2 || got[1].kind != "lead_zero" || got[1].stored != 1 || got[1].resolution != "keep" {
		t.Fatalf("争议：%+v", got)
	}
	var links int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM flow_dispute_links WHERE batch = 'b1' AND new_order_count = 1`).Scan(&links); err != nil || links != 1 {
		t.Fatalf("关联日：%d %v", links, err)
	}
	// 编号不复用：下一条是 4。
	exec(`INSERT INTO flow_disputes (listing_id, day, kind, batch, stored, old_order_count, old_refund_count, old_gross_diamonds,
		old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds, new_refund_diamonds,
		new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
		VALUES (1, '2026-11-17', 'untrusted', 'u1', 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 400, 400, 400)`)
	var next int64
	if err := conn.QueryRow(`SELECT id FROM flow_disputes WHERE batch = 'u1'`).Scan(&next); err != nil || next != 4 {
		t.Fatalf("新编号：%d %v", next, err)
	}
	exec(`UPDATE flow_disputes SET resolution = 'accept', resolved_at = 500 WHERE id = 4`)
	exec(`INSERT INTO flow_growth (listing_id, day, at, old_order_count, old_net_diamonds, new_order_count, new_net_diamonds)
		VALUES (1, '2026-11-22', 150, 0, 0, 1, 100)`)
	for _, q := range []string{
		// 变多的记录：new 不比 old 多、日期不对、没有的上架项
		`INSERT INTO flow_growth (listing_id, day, at, old_order_count, old_net_diamonds, new_order_count, new_net_diamonds) VALUES (1, '2026-11-23', 1, 2, 0, 2, 0)`,
		`INSERT INTO flow_growth (listing_id, day, at, old_order_count, old_net_diamonds, new_order_count, new_net_diamonds) VALUES (1, '2026-11-32', 1, 0, 0, 1, 0)`,
		`INSERT INTO flow_growth (listing_id, day, at, old_order_count, old_net_diamonds, new_order_count, new_net_diamonds) VALUES (9, '2026-11-23', 1, 0, 0, 1, 0)`,
		// 相邻日不可信不能"保留库里的"
		`UPDATE flow_disputes SET resolution = 'keep' WHERE id = 4`,
		// 库里没有的只能是相邻日不可信，旧值都是 0
		`UPDATE flow_disputes SET stored = 0 WHERE id = 1`,
		`INSERT INTO flow_disputes (listing_id, day, kind, batch, stored, old_order_count, old_refund_count, old_gross_diamonds,
			old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds, new_refund_diamonds,
			new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
			VALUES (1, '2026-11-16', 'untrusted', 'u2', 0, 1, 0, 0, 0, 0, 0, 0, 0, 0, 0, 0, 400, 400, 400)`,
		// 别的种类照旧要比库里少
		`INSERT INTO flow_disputes (listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds,
			old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds, new_refund_diamonds,
			new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
			VALUES (1, '2026-11-15', 'shrunk', 'x', 1, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 400, 400, 400)`,
		`UPDATE flow_disputes SET kind = 'other' WHERE id = 1`,
		// 同一天只能有一条没裁决的
		`INSERT INTO flow_disputes (listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds,
			old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds, new_refund_diamonds,
			new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
			VALUES (1, '2026-11-20', 'shrunk', 'y', 2, 0, 0, 0, 0, 0, 1, 0, 0, 0, 0, 0, 400, 400, 400)`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("应该被挡住：%s", q)
		}
	}
}
