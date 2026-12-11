package db

import (
	"context"
	"strings"
	"testing"
)

// 0025（发往网易）：用 0024 的结构建库，放进一份已批准的提交和它的文件，升级后：原来的行原样；多出 submission_sends、
// submission_receipts，约束挡得住阶段、结果、作品编号、回执的形状不对；删提交连带删掉发送任务和回执，删文件连带删回执，
// 删账号时发起人置空。integrity、外键都对。
func TestUpgradeFromVersion24AddsSubmissionSends(t *testing.T) {
	conn := openAt(t, t.TempDir(), 24)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	digest := strings.Repeat("0", 64)
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'frank', 'Frank', 'x', 0, 0)`)
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`)
	exec(`INSERT INTO submissions (id, kind, account_id, platform, title, initial_form_digest, state, created_by, created_at, updated_at)
		VALUES (1, 'new', 1, 'pe', '新作品', '` + digest + `', 'approved', 1, 0, 0)`)
	exec(`INSERT INTO submission_files (id, submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
		VALUES (7, 1, 'package', NULL, 'a.zip', 10, '` + digest + `', 'application/zip', '1/7', 0)`)

	if err := MigrateTo(context.Background(), conn, 25); err != nil {
		t.Fatalf("升级：%v", err)
	}
	var state string
	if err := conn.QueryRow(`SELECT state || '|' || title FROM submissions WHERE id = 1`).Scan(&state); err != nil || state != "approved|新作品" {
		t.Fatalf("原来的提交：%s %v", state, err)
	}
	exec(`INSERT INTO submission_sends (submission_id, phase, started_by, started_at, updated_at) VALUES (1, 'uploading', 1, 5, 5)`)
	exec(`INSERT INTO submission_receipts (file_id, submission_id, sha256, file_type, secure, body, sign, url, fsize, uploaded_at)
		VALUES (7, 1, '` + digest + `', 'zip_package', 1, '{"url": "u"}', 'SIG', 'u', 10, 6)`)
	exec(`UPDATE submission_sends SET item_id = '4690000000000007885', result = 'ok' WHERE submission_id = 1`)
	for what, q := range map[string]string{
		"不认识的阶段":      `UPDATE submission_sends SET phase = 'sending' WHERE submission_id = 1`,
		"不认识的结果":      `UPDATE submission_sends SET result = 'maybe' WHERE submission_id = 1`,
		"作品编号不是 19 位": `UPDATE submission_sends SET item_id = '123' WHERE submission_id = 1`,
		"作品编号带字母":     `UPDATE submission_sends SET item_id = '46900000000000078a5' WHERE submission_id = 1`,
		"核对结果不是 JSON": `UPDATE submission_sends SET check_result = 'x' WHERE submission_id = 1`,
		"回执是空的":       `UPDATE submission_receipts SET body = '' WHERE file_id = 7`,
		"摘要长度不对":      `UPDATE submission_receipts SET sha256 = 'abc' WHERE file_id = 7`,
		"secure 不是真假": `UPDATE submission_receipts SET secure = 2 WHERE file_id = 7`,
		"指向不存在的提交":    `INSERT INTO submission_sends (submission_id, started_at, updated_at) VALUES (99, 0, 0)`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("%s 应被挡住", what)
		}
	}
	exec(`DELETE FROM users WHERE id = 1`)
	var startedBy any
	_ = conn.QueryRow(`SELECT started_by FROM submission_sends WHERE submission_id = 1`).Scan(&startedBy)
	if startedBy != nil {
		t.Fatalf("删账号之后发起人：%v", startedBy)
	}
	exec(`DELETE FROM submission_files WHERE id = 7`)
	var n int
	_ = conn.QueryRow(`SELECT COUNT(*) FROM submission_receipts`).Scan(&n)
	if n != 0 {
		t.Fatalf("删文件之后回执还有 %d 个", n)
	}
	exec(`DELETE FROM submissions WHERE id = 1`)
	_ = conn.QueryRow(`SELECT COUNT(*) FROM submission_sends`).Scan(&n)
	if n != 0 {
		t.Fatalf("删提交之后发送任务还有 %d 个", n)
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
