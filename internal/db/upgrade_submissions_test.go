package db

import (
	"context"
	"strings"
	"testing"
)

// 上传与审批（迁移 0015_submissions）：用上一版（0014）的结构建库、放进账号、角色（默认的和自己建的）、组件、上架项，
// 升级后：三张新表在、已有的数据不变、外键和 integrity 都对；默认的「成员」角色多了 uploads.submit、uploads.view.own，
// 别的角色不动（管理员还是 *）；表上的约束挡得住不合规的行。测试里不写死迁移的编号，只认"升到最新"。
func TestUpgradeAddsSubmissionTablesAndMemberNodes(t *testing.T) {
	conn := openAt(t, t.TempDir(), 14)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'frank', 'Frank', 'x', 0, 0)`)
	exec(`INSERT INTO roles (name, display_name, created_at) VALUES ('custom', '自建', 0)`)
	exec(`INSERT INTO role_permissions (role_id, node) SELECT id, 'income.view.own' FROM roles WHERE name = 'custom'`)
	exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '甲', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at)
		VALUES (1, 1, 1, 'pe', '4600000000000000001', 'online', 0, 0), (2, 1, 1, 'pc', '4600000000000000002', 'online', 0, 0)`)
	nodes := func(role string) string {
		t.Helper()
		var s string
		if err := conn.QueryRow(`SELECT COALESCE(group_concat(node, ','), '') FROM (SELECT node FROM role_permissions rp
			JOIN roles r ON r.id = rp.role_id WHERE r.name = ? ORDER BY node)`, role).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	before := map[string]string{}
	for _, r := range []string{"admin", "finance", "member", "viewer", "visitor", "custom"} {
		before[r] = nodes(r)
	}

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest <= 14 {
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
	for r, was := range before {
		got := nodes(r)
		if r == "member" {
			if want := was + ",uploads.submit,uploads.view.own"; got != want {
				t.Errorf("成员角色：%s，want %s", got, want)
			}
			continue
		}
		if got != was {
			t.Errorf("角色 %s 不该变：%s → %s", r, was, got)
		}
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM listings`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("上架项：%d %v", n, err)
	}

	digest := strings.Repeat("0", 64)
	ok := []string{
		`INSERT INTO submissions (id, kind, account_id, platform, title, initial_form_digest, state, created_by, created_at, updated_at)
			VALUES (1, 'new', 1, 'pe', '新作品', '` + digest + `', 'draft', 1, 0, 0)`,
		`INSERT INTO submissions (id, kind, account_id, platform, listing_id, initial_form_digest, state, created_at, updated_at)
			VALUES (2, 'update', 1, 'pe', 1, '` + digest + `', 'draft', 0, 0)`,
		`INSERT INTO submission_files (submission_id, role, name, size, sha256, content_type, path, uploaded_at)
			VALUES (1, 'package', 'a.zip', 10, '` + digest + `', 'application/zip', '1/1', 0)`,
		`INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
			VALUES (1, 'image', 3, 'a.png', 10, '` + digest + `', 'image/png', '1/2', 0)`,
		`INSERT INTO upload_sessions (id, submission_id, role, name, size, user_id, created_at, updated_at, expires_at)
			VALUES ('` + digest + `', 1, 'video', 'a.mp4', 100, 1, 0, 0, 1)`,
		// 撤销了的不占着上架项：同一个上架项可以再建一份。
		`UPDATE submissions SET state = 'cancelled', ended_at = 5 WHERE id = 2`,
		`INSERT INTO submissions (id, kind, account_id, platform, listing_id, initial_form_digest, state, created_at, updated_at)
			VALUES (3, 'update', 1, 'pe', 1, '` + digest + `', 'draft', 0, 0)`,
	}
	for _, q := range ok {
		exec(q)
	}
	for what, q := range map[string]string{
		"new 带上架项": `INSERT INTO submissions (kind, account_id, platform, listing_id, initial_form_digest, state, created_at, updated_at)
			VALUES ('new', 1, 'pe', 2, '` + digest + `', 'draft', 0, 0)`,
		"update 不带上架项": `INSERT INTO submissions (kind, account_id, platform, initial_form_digest, state, created_at, updated_at)
			VALUES ('update', 1, 'pe', '` + digest + `', 'draft', 0, 0)`,
		"一个上架项两份没结束的": `INSERT INTO submissions (kind, account_id, platform, listing_id, initial_form_digest, state, created_at, updated_at)
			VALUES ('update', 1, 'pe', 1, '` + digest + `', 'pending', 0, 0)`,
		"不认识的状态":    `UPDATE submissions SET state = 'weird' WHERE id = 1`,
		"待审批没有内容摘要": `UPDATE submissions SET state = 'pending' WHERE id = 1`,
		"撤销了没有结束时刻": `UPDATE submissions SET state = 'cancelled' WHERE id = 1`,
		"草稿有结束时刻":   `UPDATE submissions SET ended_at = 1 WHERE id = 1`,
		"资料不是对象":    `UPDATE submissions SET form = '[1]' WHERE id = 1`,
		"作品名太长":     `UPDATE submissions SET title = '` + strings.Repeat("长", 61) + `' WHERE id = 1`,
		"同一份提交两个资源包": `INSERT INTO submission_files (submission_id, role, name, size, sha256, content_type, path, uploaded_at)
			VALUES (1, 'package', 'b.zip', 10, '` + digest + `', 'application/zip', '1/3', 0)`,
		"同一个图位两张": `INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
			VALUES (1, 'image', 3, 'b.png', 10, '` + digest + `', 'image/png', '1/4', 0)`,
		"宣传图没有图位": `INSERT INTO submission_files (submission_id, role, name, size, sha256, content_type, path, uploaded_at)
			VALUES (1, 'image', 'b.png', 10, '` + digest + `', 'image/png', '1/5', 0)`,
		"资源包带图位": `INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
			VALUES (1, 'video', 1, 'b.mp4', 10, '` + digest + `', 'video/mp4', '1/6', 0)`,
		"会话收到的比声明的多": `UPDATE upload_sessions SET received = 101`,
		"不存在的提交": `INSERT INTO submission_files (submission_id, role, name, size, sha256, content_type, path, uploaded_at)
			VALUES (99, 'proof', 'b.png', 10, '` + digest + `', 'image/png', '99/7', 0)`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("%s：应该被挡住", what)
		}
	}
	// 详情插图可以有好几个；不同图位各一张。
	exec(`INSERT INTO submission_files (submission_id, role, name, size, sha256, content_type, path, uploaded_at)
		VALUES (1, 'detail_image', 'c.png', 10, '` + digest + `', 'image/png', '1/8', 0), (1, 'detail_image', 'd.png', 10, '` + digest + `', 'image/png', '1/9', 0)`)
	exec(`INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, path, uploaded_at)
		VALUES (1, 'image', 4, 'e.png', 10, '` + digest + `', 'image/png', '1/10', 0)`)
}
