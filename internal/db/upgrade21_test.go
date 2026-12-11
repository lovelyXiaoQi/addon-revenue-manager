package db

import (
	"context"
	"strings"
	"testing"
)

// 0021：用 0020 的结构建库，放进账号和审计，升级后：旧审计的 token_id 为空、原来的列原样；多出 access_tokens，约束挡得住
// 摘要和前缀长度不对、范围不是非空数组、到期不晚于建立、吊销的三列对不上、最近使用的时刻和地址对不上、摘要重复；
// 审计的 token_id 要指向真的令牌；删账号连带删令牌，审计行留着、token_id 置空。外键、integrity 都对。
func TestUpgradeFromVersion20AddsAccessTokens(t *testing.T) {
	conn := openAt(t, t.TempDir(), 20)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'walter', '小明', 'x', 0, 0)`)
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (2, 'boss', 'Boss', 'x', 0, 0)`)
	exec(`INSERT INTO audit_log (id, user_id, username, action, target, detail, ip, created_at)
		VALUES (7, 1, 'walter', 'auth.login', NULL, '{"a":1}', '192.0.2.1', 5)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 21 {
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
	var old string
	if err := conn.QueryRow(`SELECT username || '|' || action || '|' || detail || '|' || ip || '|' || COALESCE(token_id, -1)
		FROM audit_log WHERE id = 7`).Scan(&old); err != nil || old != `walter|auth.login|{"a":1}|192.0.2.1|-1` {
		t.Fatalf("旧审计：%s %v", old, err)
	}

	hash := func(c string) string { return strings.Repeat(c, 64) }
	row := `INSERT INTO access_tokens (user_id, name, token_hash, prefix, scopes, created_at, expires_at, last_used_at, last_used_ip,
		revoked_at, revoked_by, revoke_reason) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
	exec(row, 1, "命令行", hash("a"), "abcdefgh", `["uploads.write"]`, 10, 20, nil, nil, nil, nil, nil)
	exec(row, 1, "旧的", hash("b"), "bcdefghi", `["uploads.read"]`, 10, 20, 15, "192.0.2.1", 16, 2, "admin")
	exec(row, 1, "命令行改密码吊销", hash("c"), "cdefghij", `["uploads.read"]`, 10, 20, nil, nil, 16, nil, "password_reset")
	for what, args := range map[string][]any{
		"摘要太短":          {1, "x", "abc", "abcdefgh", `["uploads.read"]`, 10, 20, nil, nil, nil, nil, nil},
		"摘要重复":          {1, "x", hash("a"), "abcdefgh", `["uploads.read"]`, 10, 20, nil, nil, nil, nil, nil},
		"前缀长度不对":        {1, "x", hash("d"), "abc", `["uploads.read"]`, 10, 20, nil, nil, nil, nil, nil},
		"名字是空的":         {1, "", hash("d"), "abcdefgh", `["uploads.read"]`, 10, 20, nil, nil, nil, nil, nil},
		"名字太长":          {1, strings.Repeat("名", 61), hash("d"), "abcdefgh", `["uploads.read"]`, 10, 20, nil, nil, nil, nil, nil},
		"范围不是数组":        {1, "x", hash("d"), "abcdefgh", `"uploads.read"`, 10, 20, nil, nil, nil, nil, nil},
		"范围是空数组":        {1, "x", hash("d"), "abcdefgh", `[]`, 10, 20, nil, nil, nil, nil, nil},
		"范围不是 JSON":     {1, "x", hash("d"), "abcdefgh", `uploads.read`, 10, 20, nil, nil, nil, nil, nil},
		"到期不晚于建立":       {1, "x", hash("d"), "abcdefgh", `["uploads.read"]`, 20, 20, nil, nil, nil, nil, nil},
		"吊销了没写原因":       {1, "x", hash("d"), "abcdefgh", `["uploads.read"]`, 10, 20, nil, nil, 16, nil, nil},
		"写了原因没吊销":       {1, "x", hash("d"), "abcdefgh", `["uploads.read"]`, 10, 20, nil, nil, nil, nil, "self"},
		"没吊销却有吊销人":      {1, "x", hash("d"), "abcdefgh", `["uploads.read"]`, 10, 20, nil, nil, nil, 2, nil},
		"最近使用没有地址":      {1, "x", hash("d"), "abcdefgh", `["uploads.read"]`, 10, 20, 15, nil, nil, nil, nil},
		"没有这个账号":        {9, "x", hash("d"), "abcdefgh", `["uploads.read"]`, 10, 20, nil, nil, nil, nil, nil},
		"原因太长":          {1, "x", hash("d"), "abcdefgh", `["uploads.read"]`, 10, 20, nil, nil, 16, nil, strings.Repeat("a", 33)},
		"不是 STRICT 的类型": {1, "x", hash("d"), "abcdefgh", `["uploads.read"]`, "十", 20, nil, nil, nil, nil, nil},
	} {
		if _, err := conn.Exec(row, args...); err == nil {
			t.Errorf("%s：应被约束挡住", what)
		}
	}
	if _, err := conn.Exec(`INSERT INTO audit_log (user_id, username, action, token_id, created_at) VALUES (1, 'walter', 'x', 99, 0)`); err == nil {
		t.Error("审计的 token_id 指向不存在的令牌：应被外键挡住")
	}
	exec(`INSERT INTO audit_log (id, user_id, username, action, token_id, created_at) VALUES (8, 1, 'walter', 'uploads.submitted', 1, 30)`)

	// 删账号：令牌连带删掉，审计行留着、token_id 置空；吊销人是被删的账号时置空。
	exec(`DELETE FROM users WHERE id = 2`)
	var by any
	if err := conn.QueryRow(`SELECT revoked_by FROM access_tokens WHERE token_hash = ?`, hash("b")).Scan(&by); err != nil || by != nil {
		t.Fatalf("吊销人：%v %v", by, err)
	}
	exec(`DELETE FROM users WHERE id = 1`)
	var tokens, audits int
	var tid any
	if err := conn.QueryRow(`SELECT COUNT(*) FROM access_tokens`).Scan(&tokens); err != nil || tokens != 0 {
		t.Fatalf("令牌：%d %v", tokens, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM audit_log`).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("审计：%d %v", audits, err)
	}
	if err := conn.QueryRow(`SELECT token_id FROM audit_log WHERE id = 8`).Scan(&tid); err != nil || tid != nil {
		t.Fatalf("审计的 token_id：%v %v", tid, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_foreign_key_check`).Scan(&fk); err != nil || fk != 0 {
		t.Fatalf("外键：%d %v", fk, err)
	}
}
