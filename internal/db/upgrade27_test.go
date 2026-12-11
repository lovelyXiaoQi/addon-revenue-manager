package db

import (
	"context"
	"testing"
)

// 0027：用 0026 的结构建库，放进有人做的和没人做的分成比例、拉取记录、流水争议、审计，升级后四个"账号已删除"的标记都是 0；
// 标记是 1 时那一列必须是空的（表上挡住），置空同时标 1 可以；外键、integrity 都对。
func TestUpgradeFromVersion26AddsDeletedMarks(t *testing.T) {
	conn := openAt(t, t.TempDir(), 26)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'op', '操作员', 'x', 0, 0)`)
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '甲', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, first_seen_at, last_seen_at) VALUES (1, 1, 1, 'pe', '4600000000000000001', 0, 0)`)
	exec(`INSERT INTO share_sets (id, component_id, effective_from, created_at, created_by) VALUES (1, 1, '2026-01-01', 0, 1), (2, 1, '2026-02-01', 0, NULL)`)
	exec(`INSERT INTO sync_runs (id, kind, requested_by, started_at) VALUES (1, 'manual', 1, 0), (2, 'schedule', NULL, 0)`)
	exec(`INSERT INTO flow_disputes (id, listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds,
		old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds, new_refund_diamonds,
		new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at, resolution, resolved_by, resolved_at)
		VALUES (1, 1, '2026-11-01', 'shrunk', 'b', 5, 0, 5, 0, 5, 1, 1, 0, 1, 0, 1, 1, 1, 1, 'keep', 1, 2)`)
	exec(`INSERT INTO audit_log (id, user_id, username, action, created_at) VALUES (1, 1, 'op', 'x', 0), (2, NULL, 'system', 'y', 0)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 27 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	count := func(q string) int {
		t.Helper()
		var n int
		if err := conn.QueryRow(q).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(`SELECT (SELECT COUNT(*) FROM share_sets WHERE created_by_deleted <> 0) + (SELECT COUNT(*) FROM sync_runs WHERE requested_by_deleted <> 0)
		+ (SELECT COUNT(*) FROM flow_disputes WHERE resolved_by_deleted <> 0) + (SELECT COUNT(*) FROM audit_log WHERE user_deleted <> 0)`); n != 0 {
		t.Fatalf("升级后标记都应是 0：%d", n)
	}
	for what, q := range map[string]string{
		"比例的设置人还在":   `UPDATE share_sets SET created_by_deleted = 1 WHERE id = 1`,
		"拉取的发起人还在":   `UPDATE sync_runs SET requested_by_deleted = 1 WHERE id = 1`,
		"争议的裁决人还在":   `UPDATE flow_disputes SET resolved_by_deleted = 1 WHERE id = 1`,
		"审计的操作人还在":   `UPDATE audit_log SET user_deleted = 1 WHERE id = 1`,
		"标记不是 0 或 1": `UPDATE audit_log SET user_deleted = 2 WHERE id = 2`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("%s：应被约束挡住", what)
		}
	}
	// 删账号的做法：先置空同时标 1，再删那一行。
	exec(`UPDATE share_sets SET created_by = NULL, created_by_deleted = 1 WHERE created_by = 1`)
	exec(`UPDATE sync_runs SET requested_by = NULL, requested_by_deleted = 1 WHERE requested_by = 1`)
	exec(`UPDATE flow_disputes SET resolved_by = NULL, resolved_by_deleted = 1 WHERE resolved_by = 1`)
	exec(`UPDATE audit_log SET user_id = NULL, user_deleted = 1 WHERE user_id = 1`)
	exec(`DELETE FROM users WHERE id = 1`)
	if n := count(`SELECT (SELECT COUNT(*) FROM share_sets WHERE created_by_deleted = 1) + (SELECT COUNT(*) FROM sync_runs WHERE requested_by_deleted = 1)
		+ (SELECT COUNT(*) FROM flow_disputes WHERE resolved_by_deleted = 1) + (SELECT COUNT(*) FROM audit_log WHERE user_deleted = 1)`); n != 4 {
		t.Fatalf("标了 %d 处", n)
	}
	var chk string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity_check：%s %v", chk, err)
	}
	if n := count(`SELECT COUNT(*) FROM pragma_foreign_key_check`); n != 0 {
		t.Fatalf("外键：%d", n)
	}
}
