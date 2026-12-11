package db

import (
	"context"
	"testing"
)

// 0010：用 0009 的结构建库、放进 QQ 机器人的配置，升级后都在；模糊指令识别的新表能用，取默认值；约束挡得住不对的值，
// 尤其是"没有通过测试的模型配置不能启用"。
func TestUpgradeFromVersion9AddsQQAI(t *testing.T) {
	conn := openAt(t, t.TempDir(), 9)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'a', 'A', 'h', 0, 0)`)
	exec(`INSERT INTO qq_bot (id, app_id, secret_enc, enabled, updated_at, updated_by) VALUES (1, '102', 'enc', 1, 0, 1)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 10 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	var app string
	if err := conn.QueryRow(`SELECT app_id FROM qq_bot WHERE id = 1`).Scan(&app); err != nil || app != "102" {
		t.Fatalf("机器人的配置：%q %v", app, err)
	}

	exec(`INSERT INTO qq_ai (id, revision, profile, updated_at, updated_by) VALUES (1, 1, 1, 0, 1)`)
	var enabled, maxTokens, timeout int
	var thinking, param, base string
	if err := conn.QueryRow(`SELECT enabled, thinking, token_param, max_tokens, timeout_seconds, base_url FROM qq_ai WHERE id = 1`).
		Scan(&enabled, &thinking, &param, &maxTokens, &timeout, &base); err != nil {
		t.Fatal(err)
	}
	if enabled != 0 || thinking != "default" || param != "max_tokens" || maxTokens != 96 || timeout != 4 || base != "" {
		t.Fatalf("默认值：%d %s %s %d %d %q", enabled, thinking, param, maxTokens, timeout, base)
	}
	exec(`UPDATE qq_ai SET base_url = 'https://api.example.com', model = 'm', key_enc = 'enc', passed_profile = 1, enabled = 1`)
	for _, q := range []string{
		`INSERT INTO qq_ai (id, revision, profile, updated_at) VALUES (2, 1, 1, 0)`, // 只有一行
		`UPDATE qq_ai SET profile = 2`,    // 启用着，配置变了却没测过
		`UPDATE qq_ai SET key_enc = NULL`, // 启用着却没有密钥
		`UPDATE qq_ai SET model = ''`,     // 启用着却没有模型
		`UPDATE qq_ai SET max_tokens = 300`,
		`UPDATE qq_ai SET timeout_seconds = 0`,
		`UPDATE qq_ai SET thinking = 'custom'`,
		`UPDATE qq_ai SET token_param = 'max_output_tokens'`,
		`UPDATE qq_ai SET revision = 0`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("应该被挡住：%s", q)
		}
	}
	// 停用的同时清密钥、配置换代：可以（reset-encrypted 就是这样做的）。
	exec(`UPDATE qq_ai SET key_enc = NULL, enabled = 0, profile = profile + 1, revision = revision + 1`)
}
