package db

import (
	"context"
	"strings"
	"testing"
)

// 0017：用 0016 的结构建库，放进表单配置（只有 mc_consts）、几份提交，升级后：表单配置原样都在、多出的两列是空的；还没结束的
// 更新类提交补了一行"要读"的现状（没有 seed），新建作品的、已结束的、已批准的没有；新列、新表的约束挡得住不合规的行；外键、
// integrity 都对。
func TestUpgradeFromVersion16AddsFormOptionsAndBases(t *testing.T) {
	conn := openAt(t, t.TempDir(), 16)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	digest := strings.Repeat("0", 64)
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'frank', 'Frank', 'x', 0, 0)`)
	exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0), (2, '账号 2', 'ok', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '齿轮工坊', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, first_seen_at, last_seen_at) VALUES
		(1, 1, 1, 'pe', '4600000000000000001', 0, 0), (2, 1, 1, 'pc', '4600000000000000002', 0, 0)`)
	exec(`INSERT INTO netease_form_configs (account_id, raw, sha256, fetched_at, changed_at) VALUES (1, '{"channel":{}}', ?, 5, 5)`, digest)
	exec(`INSERT INTO netease_form_configs (account_id, failures, last_error, last_error_at) VALUES (2, 1, '网易出错', 6)`)
	exec(`INSERT INTO submissions (id, kind, account_id, platform, listing_id, title, initial_form_digest, state, content_digest, created_by,
		created_at, updated_at, ended_at) VALUES
		(1, 'update', 1, 'pe', 1, '更新', ?, 'draft', NULL, 1, 0, 0, NULL),
		(2, 'new', 1, 'pe', NULL, '新作品', ?, 'draft', NULL, 1, 0, 0, NULL),
		(3, 'update', 1, 'pc', 2, '撤销了', ?, 'cancelled', NULL, 1, 0, 0, 9)`, digest, digest, digest)
	exec(`UPDATE submissions SET state = 'approved', content_digest = ? WHERE id = 1`, digest)
	exec(`INSERT INTO submissions (id, kind, account_id, platform, listing_id, title, initial_form_digest, state, created_by, created_at,
		updated_at) VALUES (5, 'update', 1, 'pc', 2, '退回的', ?, 'returned', 1, 0, 0)`, digest)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 17 {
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
	var cfg string
	if err := conn.QueryRow(`SELECT group_concat(account_id || ':' || COALESCE(raw, '-') || ':' || COALESCE(price_raw, '-') || ':' ||
		COALESCE(tags_raw, '-') || ':' || failures, ' ') FROM (SELECT * FROM netease_form_configs ORDER BY account_id)`).Scan(&cfg); err != nil ||
		cfg != `1:{"channel":{}}:-:-:0 2:-:-:-:1` {
		t.Fatalf("表单配置：%s %v", cfg, err)
	}
	var bases string
	if err := conn.QueryRow(`SELECT group_concat(submission_id || ':' || status || ':' || COALESCE(seed, '-') || ':' || COALESCE(raw, '-') || ':' ||
		info_images || ':' || (requested_at > 0), ' ') FROM (SELECT * FROM submission_bases ORDER BY submission_id)`).Scan(&bases); err != nil ||
		bases != `5:pending:-:-:[]:1` {
		t.Fatalf("现状：%s %v", bases, err)
	}

	exec(`INSERT INTO netease_form_configs (account_id, raw, price_raw, tags_raw, sha256, fetched_at, changed_at) VALUES (2, '{}', '{}', '{}', ?, 1, 1)
		ON CONFLICT (account_id) DO UPDATE SET raw = excluded.raw, price_raw = excluded.price_raw, tags_raw = excluded.tags_raw,
		sha256 = excluded.sha256, fetched_at = 1, changed_at = 1, failures = 0, last_error = NULL, last_error_at = NULL`, digest)
	exec(`INSERT INTO submission_bases (submission_id, status, seed, raw, form, extra, fetched_at, requested_at, info_images)
		VALUES (1, 'ready', '{}', '{}', '{}', '{}', 1, 1, '["https://x19.fp.ps.netease.com/a.png"]')`)
	for what, q := range map[string]string{
		"定价设置不是对象": `UPDATE netease_form_configs SET price_raw = '[]' WHERE account_id = 1`,
		"有定价设置没有 mc_consts": `UPDATE netease_form_configs SET raw = NULL, sha256 = NULL, fetched_at = NULL, changed_at = NULL, failures = 1,
			last_error = 'x', last_error_at = 1, price_raw = '{}' WHERE account_id = 2`,
		"有标签表没有定价设置":    `UPDATE netease_form_configs SET tags_raw = '{}' WHERE account_id = 1`,
		"现状的提交不存在":      `INSERT INTO submission_bases (submission_id, status, requested_at) VALUES (99, 'pending', 1)`,
		"状态不认识":         `INSERT INTO submission_bases (submission_id, status, requested_at) VALUES (2, 'done', 1)`,
		"ready 没有原文":    `INSERT INTO submission_bases (submission_id, status, requested_at) VALUES (2, 'ready', 1)`,
		"failed 没有原因":   `INSERT INTO submission_bases (submission_id, status, requested_at) VALUES (2, 'failed', 1)`,
		"有原因却不是 failed": `INSERT INTO submission_bases (submission_id, status, requested_at, error, error_at) VALUES (2, 'pending', 1, 'x', 1)`,
		"有原文没有时刻":       `INSERT INTO submission_bases (submission_id, status, raw, form, extra, requested_at) VALUES (2, 'pending', '{}', '{}', '{}', 1)`,
		"原文不是对象":        `INSERT INTO submission_bases (submission_id, status, raw, form, extra, fetched_at, requested_at) VALUES (2, 'ready', '[]', '{}', '{}', 1, 1)`,
		"图片地址不是数组":      `INSERT INTO submission_bases (submission_id, status, requested_at, info_images) VALUES (2, 'pending', 1, '{}')`,
		"没有要求读的时刻":      `INSERT INTO submission_bases (submission_id, status) VALUES (2, 'pending')`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("%s：应该被挡住", what)
		}
	}
	exec(`INSERT INTO submission_bases (submission_id, status, requested_at, error, error_at) VALUES (2, 'failed', 1, '网易出错', 2)`)
}
