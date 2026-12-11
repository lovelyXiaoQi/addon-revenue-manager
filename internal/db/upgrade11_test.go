package db

import (
	"context"
	"testing"
)

// 0011：用 0010 的结构建库、放进一个已确认的 QQ 目标群，升级后都在；授权状态的三列是空的（没查到过），能记已授权、未授权，
// 别的取值挡得住。
func TestUpgradeFromVersion10AddsQQGrant(t *testing.T) {
	conn := openAt(t, t.TempDir(), 10)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'a', 'A', 'h', 0, 0)`)
	exec(`INSERT INTO qq_target (app_id, group_id, state, confirmed_at, confirmed_by) VALUES ('102', 'g', 'confirmed', 0, 1)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 11 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	var group string
	var state, checked, denied any
	if err := conn.QueryRow(`SELECT group_id, grant_state, grant_checked_at, grant_denied_since FROM qq_target WHERE app_id = '102'`).
		Scan(&group, &state, &checked, &denied); err != nil {
		t.Fatal(err)
	}
	if group != "g" || state != nil || checked != nil || denied != nil {
		t.Fatalf("升级后：%v %v %v %v", group, state, checked, denied)
	}
	exec(`UPDATE qq_target SET grant_state = 'denied', grant_checked_at = 10, grant_denied_since = 5`)
	exec(`UPDATE qq_target SET grant_state = 'allowed', grant_denied_since = NULL`)
	for _, q := range []string{
		`UPDATE qq_target SET grant_state = 'unknown'`,
		`UPDATE qq_target SET grant_checked_at = 'x'`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("应该被挡住：%s", q)
		}
	}
}
