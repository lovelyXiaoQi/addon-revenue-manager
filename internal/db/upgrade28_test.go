package db

import (
	"context"
	"testing"
)

// 0028（b78）：用 0027 的结构建库，放进一份结果不明的发送、一份已经发出的、一份更新的现状，升级后：原来的列原样；结果不明的
// uncertain_at、last_write_at 取它最近一次更新的时刻，已经发出的为空；items_before、clean_checks、prefilled 只收 JSON。
// integrity、外键都对。
func TestUpgradeFromVersion27AddsSendBaseline(t *testing.T) {
	conn := openAt(t, t.TempDir(), 27)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`)
	exec(`INSERT INTO users (id, username, display_name, password_hash, is_active, must_change_password, created_at, updated_at)
		VALUES (1, 'u', 'u', 'x', 1, 0, 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000009', '齿轮工坊', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at)
		VALUES (5, 1, 1, 'pe', '4600000000000000009', 'online', 3, 4)`)
	for id, state := range map[int]string{1: "unknown", 2: "sent", 3: "draft"} {
		kind := "new"
		var listing any
		if id == 3 {
			kind, listing = "update", 5
		}
		exec(`INSERT INTO submissions (id, kind, account_id, platform, title, form, initial_form_digest, state, revision, created_by, created_at, updated_at, ended_at, listing_id)
			VALUES (?, ?, 1, 'pe', 't', '{}', ?, ?, 1, 1, 0, 0, CASE WHEN ? = 'sent' THEN 1 END, ?)`, id, kind,
			"0000000000000000000000000000000000000000000000000000000000000000", state, state, listing)
	}
	exec(`INSERT INTO submission_sends (submission_id, started_by, started_at, updated_at, writes, names_before) VALUES (1, 1, 10, 50, 1, '[]')`)
	exec(`INSERT INTO submission_sends (submission_id, started_by, started_at, updated_at, writes, item_id) VALUES (2, 1, 10, 60, 1, '4600000000000000001')`)
	exec(`INSERT INTO submission_bases (submission_id, status, requested_at, form, fetched_at, extra) VALUES (3, 'ready', 0, '{"item_name":"x"}', 1, '{}')`)
	if err := MigrateTo(context.Background(), conn, 28); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var row string
	if err := conn.QueryRow(`SELECT group_concat(submission_id || ':' || writes || ':' || COALESCE(names_before, '-') || ':' || COALESCE(uncertain_at, '-') || ':' ||
		COALESCE(last_write_at, '-') || ':' || COALESCE(items_before, '-'), ' ') FROM (SELECT * FROM submission_sends ORDER BY submission_id)`).Scan(&row); err != nil ||
		row != "1:1:[]:50:50:- 2:1:-:-:-:-" {
		t.Fatalf("%s %v", row, err)
	}
	if err := conn.QueryRow(`SELECT form || '|' || COALESCE(prefilled, 'null') FROM submission_bases WHERE submission_id = 3`).Scan(&row); err != nil ||
		row != `{"item_name":"x"}|null` {
		t.Fatalf("%s %v", row, err)
	}
	exec(`UPDATE submission_sends SET items_before = '["4600000000000000001"]', clean_checks = '[1,2]' WHERE submission_id = 1`)
	exec(`UPDATE submission_bases SET prefilled = '{"item_name":"x"}' WHERE submission_id = 3`)
	for _, q := range []string{`UPDATE submission_sends SET items_before = 'x' WHERE submission_id = 1`,
		`UPDATE submission_sends SET clean_checks = '[' WHERE submission_id = 1`, `UPDATE submission_bases SET prefilled = '{' WHERE submission_id = 3`} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("%s 应被挡住", q)
		}
	}
	var chk string
	var fk int
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&chk); err != nil || chk != "ok" {
		t.Fatalf("integrity：%s %v", chk, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Fatalf("外键：%d %v", fk, err)
	}
}
