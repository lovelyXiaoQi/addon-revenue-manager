package db

import (
	"context"
	"testing"
)

// 0023：用 0022 的结构建库，放进经令牌的、不经令牌的审计，升级后：经令牌的从 access_tokens 回填了名字和前缀，不经令牌的
// 两列为空；之后删掉令牌（随账号），token_id 置空、名字和前缀留着；约束挡得住名字为空、前缀长度不对。外键、integrity 都对。
func TestUpgradeFromVersion22SnapshotsAuditTokens(t *testing.T) {
	conn := openAt(t, t.TempDir(), 22)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'walter', '小明', 'x', 0, 0)`)
	exec(`INSERT INTO access_tokens (id, user_id, name, token_hash, prefix, scopes, created_at, expires_at)
		VALUES (5, 1, '命令行', printf('%064d', 0), 'abcdefgh', '["uploads.write"]', 1, 2)`)
	exec(`INSERT INTO audit_log (id, user_id, username, action, token_id, created_at) VALUES (1, 1, 'walter', 'uploads.submitted', 5, 3)`)
	exec(`INSERT INTO audit_log (id, user_id, username, action, created_at) VALUES (2, 1, 'walter', 'auth.login', 4)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 23 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	row := func(id int) string {
		t.Helper()
		var s string
		if err := conn.QueryRow(`SELECT COALESCE(token_id, -1) || '|' || COALESCE(token_name, '-') || '|' || COALESCE(token_prefix, '-')
			FROM audit_log WHERE id = ?`, id).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := row(1); got != "5|命令行|abcdefgh" {
		t.Fatalf("经令牌的回填：%s", got)
	}
	if got := row(2); got != "-1|-|-" {
		t.Fatalf("不经令牌的：%s", got)
	}
	exec(`DELETE FROM users WHERE id = 1`)
	if got := row(1); got != "-1|命令行|abcdefgh" {
		t.Fatalf("令牌随账号删掉之后：%s", got)
	}
	for what, q := range map[string]string{
		"名字为空":   `INSERT INTO audit_log (action, token_name, token_prefix, created_at) VALUES ('x', '', 'abcdefgh', 0)`,
		"前缀长度不对": `INSERT INTO audit_log (action, token_name, token_prefix, created_at) VALUES ('x', 'n', 'abc', 0)`,
		"名字太长":   `INSERT INTO audit_log (action, token_name, token_prefix, created_at) VALUES ('x', printf('%061d', 0), 'abcdefgh', 0)`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("%s：应被约束挡住", what)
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
