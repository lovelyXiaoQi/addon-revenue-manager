package db

import (
	"context"
	"strings"
	"testing"
)

// 0018：用 0017 的结构建库，放进各种状态的提交和现状，升级后：review_decision 按已有的列补上（已批准 approved；审批人撤销的
// cancelled；退回过的、退回之后提交人自己撤销的 returned；没审批过的 null）；现状的各列原样搬过去、连续超时次数是 0；新的约束
// 允许原文清空而对照的留着，挡得住没有对照却有原文、ready 却没有对照的；外键、integrity 都对。
func TestUpgradeFromVersion17AddsReviewDecisionAndBaseTimeouts(t *testing.T) {
	conn := openAt(t, t.TempDir(), 17)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	digest := strings.Repeat("0", 64)
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'frank', 'Frank', 'x', 0, 0)`)
	exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '齿轮工坊', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, first_seen_at, last_seen_at) VALUES
		(1, 1, 1, 'pe', '4600000000000000001', 0, 0)`)
	// 1 没审批过的草稿；2 已批准；3 审批人撤销（审批时刻 = 结束时刻）；4 退回之后再提交的待审批；5 退回之后提交人自己撤销的；
	// 6 已退回。
	exec(`INSERT INTO submissions (id, kind, account_id, platform, listing_id, title, initial_form_digest, state, content_digest, created_by,
		reviewed_by, reviewed_at, review_note, created_at, updated_at, ended_at) VALUES
		(1, 'update', 1, 'pe', 1, '草稿', ?1, 'draft', NULL, 1, NULL, NULL, NULL, 0, 0, NULL),
		(2, 'new', 1, 'pe', NULL, '批了', ?1, 'approved', ?1, 1, 1, 5, NULL, 0, 0, NULL),
		(3, 'new', 1, 'pe', NULL, '审批人撤销', ?1, 'cancelled', NULL, 1, 1, 9, '不要了', 0, 0, 9),
		(4, 'new', 1, 'pe', NULL, '再提交', ?1, 'pending', ?1, 1, 1, 5, '改改', 0, 0, NULL),
		(5, 'new', 1, 'pe', NULL, '自己撤销', ?1, 'cancelled', NULL, 1, 1, 5, '改改', 0, 0, 8),
		(6, 'new', 1, 'pe', NULL, '退回', ?1, 'returned', NULL, 1, 1, 5, '改改', 0, 0, NULL)`, digest)
	exec(`INSERT INTO submission_bases (submission_id, status, seed, raw, form, extra, info_images, fetched_at, requested_at, prefilled_at)
		VALUES (1, 'ready', '{"item_name":"齿轮工坊"}', '{"item_id":"x"}', '{"price":300}', '{"images":[]}', '["https://x19.fp.ps.netease.com/a.png"]', 7, 6, 7)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 18 {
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
	var decisions string
	if err := conn.QueryRow(`SELECT group_concat(id || ':' || COALESCE(review_decision, '-'), ' ') FROM (SELECT * FROM submissions ORDER BY id)`).
		Scan(&decisions); err != nil || decisions != "1:- 2:approved 3:cancelled 4:returned 5:returned 6:returned" {
		t.Fatalf("review_decision：%s %v", decisions, err)
	}
	var base string
	if err := conn.QueryRow(`SELECT status || '|' || seed || '|' || raw || '|' || form || '|' || extra || '|' || info_images || '|' || fetched_at || '|' ||
		requested_at || '|' || prefilled_at || '|' || timeouts FROM submission_bases WHERE submission_id = 1`).Scan(&base); err != nil ||
		base != `ready|{"item_name":"齿轮工坊"}|{"item_id":"x"}|{"price":300}|{"images":[]}|["https://x19.fp.ps.netease.com/a.png"]|7|6|7|0` {
		t.Fatalf("现状：%s %v", base, err)
	}
	exec(`UPDATE submission_bases SET raw = NULL WHERE submission_id = 1`) // 原文清空、对照的留着
	exec(`UPDATE submissions SET review_decision = 'approved' WHERE id = 1`)
	for what, q := range map[string]string{
		"审批动作不认识":     `UPDATE submissions SET review_decision = 'withdrawn' WHERE id = 1`,
		"有原文没有对照":     `INSERT INTO submission_bases (submission_id, status, raw, requested_at) VALUES (2, 'pending', '{}', 1)`,
		"ready 没有对照":  `INSERT INTO submission_bases (submission_id, status, requested_at) VALUES (2, 'ready', 1)`,
		"有对照没有时刻":     `INSERT INTO submission_bases (submission_id, status, form, extra, requested_at) VALUES (2, 'pending', '{}', '{}', 1)`,
		"超时次数是负数":     `INSERT INTO submission_bases (submission_id, status, requested_at, timeouts) VALUES (2, 'pending', 1, -1)`,
		"failed 没有原因": `INSERT INTO submission_bases (submission_id, status, requested_at) VALUES (2, 'failed', 1)`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("%s：应该被挡住", what)
		}
	}
	exec(`INSERT INTO submission_bases (submission_id, status, requested_at, timeouts) VALUES (2, 'pending', 1, 2)`)
}
