package db

import (
	"context"
	"testing"
)

// 0030（b83）：用 0029 的结构建库，放进一份发送，升级后：发送多两列（match_cache 只收 JSON、abandoned_at），多一张账号名下未了结
// 的新建表：同一份提交同一时间只有一条没了结的，了结了要写明怎么了结的。integrity、外键都对。
func TestUpgradeFromVersion29AddsUncertainCreates(t *testing.T) {
	conn := openAt(t, t.TempDir(), 29)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`)
	exec(`INSERT INTO users (id, username, display_name, password_hash, is_active, must_change_password, created_at, updated_at)
		VALUES (1, 'u', 'u', 'x', 1, 0, 0, 0)`)
	exec(`INSERT INTO submissions (id, kind, account_id, platform, title, form, initial_form_digest, state, revision, created_by, created_at, updated_at)
		VALUES (1, 'new', 1, 'pe', 't', '{}', ?, 'unknown', 1, 1, 0, 0)`, "0000000000000000000000000000000000000000000000000000000000000000")
	exec(`INSERT INTO submission_sends (submission_id, started_by, started_at, updated_at, writes) VALUES (1, 1, 10, 50, 1)`)
	if err := MigrateTo(context.Background(), conn, 30); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT COALESCE(match_cache, '-') || '|' || COALESCE(abandoned_at, '-') FROM submission_sends WHERE submission_id = 1`).Scan(&row); err != nil ||
		row != "-|-" {
		t.Fatalf("%s %v", row, err)
	}
	insert := `INSERT INTO uncertain_creates (account_id, submission_id, item_name, items_before, uncertain_at, marks, created_at) VALUES (1, 1, 't', '[]', 0, '{}', 0)`
	exec(insert)
	for _, q := range []string{insert, `UPDATE submission_sends SET match_cache = '{' WHERE submission_id = 1`,
		`UPDATE uncertain_creates SET resolved_at = 1 WHERE id = 1`, `UPDATE uncertain_creates SET resolution = 'gone', resolved_at = 1 WHERE id = 1`} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("%s 应被挡住", q)
		}
	}
	exec(`UPDATE uncertain_creates SET resolved_at = 1, resolution = 'sent' WHERE id = 1`)
	exec(insert) // 了结了的不算
	var chk string
	var fk int
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Fatalf("外键：%d %v", fk, err)
	}
}
