package db

import (
	"context"
	"strings"
	"testing"
)

// 0016：用 0015 的结构建库，放进提交、文件（含删掉过的最大编号）、上传会话，升级后：已有的行原样都在，图位编号能写到
// 1001–99999（以前只到 1000），超过的照样挡住；文件编号不复用；新表 netease_form_configs 在、约束挡得住不合规的行；外键、
// integrity 都对。
func TestUpgradeFromVersion15AddsFormConfigsAndWidensSlots(t *testing.T) {
	conn := openAt(t, t.TempDir(), 15)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	digest := strings.Repeat("0", 64)
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'frank', 'Frank', 'x', 0, 0)`)
	exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0)`)
	exec(`INSERT INTO submissions (id, kind, account_id, platform, title, initial_form_digest, state, created_by, created_at, updated_at)
		VALUES (1, 'new', 1, 'pe', '新作品', '` + digest + `', 'draft', 1, 0, 0)`)
	exec(`INSERT INTO submission_files (id, submission_id, role, slot, name, size, sha256, content_type, meta, path, uploaded_by, uploaded_at,
		receipt, purged_at) VALUES (1, 1, 'image', 3, 'a.png', 10, '` + digest + `', 'image/png', '{"width":992}', '1/1', 1, 7, 'r', NULL),
		(2, 1, 'package', NULL, 'b.zip', 20, '` + digest + `', 'application/zip', '{}', '1/2', NULL, 8, NULL, 9),
		(5, 1, 'detail_image', NULL, 'c.png', 30, '` + digest + `', 'image/png', '{}', '1/5', 1, 9, NULL, NULL)`)
	exec(`DELETE FROM submission_files WHERE id = 5`) // 删掉过的最大编号：升级后也不能复用
	exec(`INSERT INTO upload_sessions (id, submission_id, role, slot, name, size, received, hash_state, user_id, created_at, updated_at, expires_at)
		VALUES ('` + digest + `', 1, 'image', 6, 'd.png', 100, 40, x'0102', 1, 1, 2, 3)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 16 {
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
	var files string
	if err := conn.QueryRow(`SELECT group_concat(id || ':' || role || ':' || COALESCE(slot, '-') || ':' || name || ':' || size || ':' ||
		content_type || ':' || meta || ':' || path || ':' || COALESCE(uploaded_by, '-') || ':' || uploaded_at || ':' ||
		COALESCE(receipt, '-') || ':' || COALESCE(purged_at, '-'), ' ') FROM (SELECT * FROM submission_files ORDER BY id)`).Scan(&files); err != nil {
		t.Fatal(err)
	}
	if files != `1:image:3:a.png:10:image/png:{"width":992}:1/1:1:7:r:- 2:package:-:b.zip:20:application/zip:{}:1/2:-:8:-:9` {
		t.Fatalf("文件：%s", files)
	}
	var session string
	if err := conn.QueryRow(`SELECT role || ':' || slot || ':' || name || ':' || size || ':' || received || ':' || hex(hash_state) || ':' ||
		user_id || ':' || expires_at FROM upload_sessions`).Scan(&session); err != nil || session != "image:6:d.png:100:40:0102:1:3" {
		t.Fatalf("上传会话：%s %v", session, err)
	}
	// 图位编号放宽：轮播图 1001 能写；超过 99999 的挡住。新文件拿到新编号（删掉过的 5 不复用）。
	res, err := conn.Exec(`INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
		VALUES (1, 'image', 1001, 'e.png', 10, '` + digest + `', 'image/png', '1/6', 0)`)
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := res.LastInsertId(); id != 6 {
		t.Fatalf("新文件的编号 %d，应接着 5 之后", id)
	}
	exec(`INSERT INTO upload_sessions (id, submission_id, role, slot, name, size, user_id, created_at, updated_at, expires_at)
		VALUES ('` + strings.Repeat("1", 64) + `', 1, 'image', 99999, 'f.png', 10, 1, 0, 0, 1)`)
	for what, q := range map[string]string{
		"图位超过 99999": `INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
			VALUES (1, 'image', 100000, 'g.png', 10, '` + digest + `', 'image/png', '1/7', 0)`,
		"同一个图位两张": `INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
			VALUES (1, 'image', 1001, 'h.png', 10, '` + digest + `', 'image/png', '1/8', 0)`,
		"会话的图位超过 99999": `INSERT INTO upload_sessions (id, submission_id, role, slot, name, size, user_id, created_at, updated_at, expires_at)
			VALUES ('` + strings.Repeat("2", 64) + `', 1, 'image', 100000, 'i.png', 10, 1, 0, 0, 1)`,
		"表单配置的账号不存在": `INSERT INTO netease_form_configs (account_id, raw, sha256, fetched_at, changed_at) VALUES (9, '{}', '` + digest + `', 1, 1)`,
		"原文不是对象":     `INSERT INTO netease_form_configs (account_id, raw, sha256, fetched_at, changed_at) VALUES (1, '[]', '` + digest + `', 1, 1)`,
		"有原文没有读到的时刻": `INSERT INTO netease_form_configs (account_id, raw, sha256, changed_at) VALUES (1, '{}', '` + digest + `', 1)`,
		"没读到过也没失败过":  `INSERT INTO netease_form_configs (account_id) VALUES (1)`,
		"失败了没有时刻":    `INSERT INTO netease_form_configs (account_id, failures, last_error) VALUES (1, 1, 'x')`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("%s：应该被挡住", what)
		}
	}
	exec(`INSERT INTO netease_form_configs (account_id, failures, last_error, last_error_at) VALUES (1, 2, '网易出错', 5)`)
	exec(`UPDATE netease_form_configs SET raw = '{"channel":{}}', sha256 = '` + digest + `', fetched_at = 6, changed_at = 6, failures = 0,
		last_error = NULL, last_error_at = NULL WHERE account_id = 1`)
}
