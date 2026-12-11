package db

import (
	"context"
	"database/sql"
	"testing"
)

// 0009：用 0008 的结构建库、放进飞书渠道、通知和送达记录，升级后都在；送达记录的新列取默认值（没被 QQ 回复占着、
// 不是待核、没有错误码）；QQ 的新表能用，约束挡得住不对的值。
func TestUpgradeFromVersion8AddsQQChannel(t *testing.T) {
	conn := openAt(t, t.TempDir(), 8)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO notify_channels (id, type, name, is_active, categories, config_enc, created_at, updated_at)
		VALUES (1, 'feishu', '飞书', 1, '["*"]', 'enc', 0, 0)`)
	exec(`INSERT INTO notifications (id, kind, category, audience, payload, created_at) VALUES (1, 'sync_failed', 'sync', 'group', '{"items":[]}', 0)`)
	exec(`INSERT INTO notify_deliveries (notification_id, channel_id, status, next_attempt_at, expires_at) VALUES (1, 1, 'pending', 0, 86400)`)
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'a', 'A', 'h', 0, 0)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 9 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	var status string
	var reply, code sql.NullInt64
	var review int
	if err := conn.QueryRow(`SELECT status, qq_reply_id, needs_review, provider_code FROM notify_deliveries WHERE notification_id = 1`).
		Scan(&status, &reply, &review, &code); err != nil || status != "pending" || reply.Valid || review != 0 || code.Valid {
		t.Fatalf("送达记录：%s %v %d %v %v", status, reply, review, code, err)
	}

	// 新的表能用。
	exec(`INSERT INTO qq_bot (id, app_id, secret_enc, enabled, updated_at, updated_by) VALUES (1, '102', 'enc', 1, 0, 1)`)
	exec(`INSERT INTO qq_target (app_id, group_id, state, confirmed_at, confirmed_by) VALUES ('102', 'g', 'confirmed', 0, 1)`)
	exec(`INSERT INTO qq_target_codes (app_id, user_id, digest, created_at, expires_at) VALUES ('102', 1, 'd', 0, 300)`)
	exec(`INSERT INTO qq_inbox (app_id, msg_id, seen_at) VALUES ('102', 'm', 0)`)
	exec(`INSERT INTO qq_anchors (id, app_id, group_id, msg_id, base_at, expires_at, max_seq, created_at) VALUES (1, '102', 'g', 'm', 0, 3300, 5, 0)`)
	exec(`INSERT INTO qq_replies (id, app_id, group_id, anchor_id, seq, purpose, text, status, created_at, updated_at)
		VALUES (1, '102', 'g', 1, 1, 'reply', 't', 'sent', 0, 0), (2, '102', 'g', NULL, 0, 'active', 't', 'sending', 0, 0)`)
	exec(`INSERT INTO qq_gateway (app_id, quota, updated_at) VALUES ('102', '{}', 0)`)
	exec(`UPDATE notify_deliveries SET qq_reply_id = 1, needs_review = 1, provider_code = 40054005 WHERE notification_id = 1`)

	for _, q := range []string{
		`INSERT INTO qq_bot (id, app_id, updated_at) VALUES (2, '103', 0)`, // 只有一行
		`UPDATE qq_bot SET max_replies = 51`,                               // 序号上限
		`UPDATE qq_bot SET active_state = 'maybe'`,                         // 主动发送的状态
		`UPDATE qq_target SET state = 'pending'`,                           // 目标群的状态
		`INSERT INTO qq_replies (app_id, group_id, anchor_id, seq, purpose, text, status, created_at, updated_at)
		 VALUES ('102', 'g', 1, 1, 'reply', 't', 'sent', 0, 0)`, // 同一个锚点、同一个序号
		`INSERT INTO qq_replies (app_id, group_id, anchor_id, seq, purpose, text, status, created_at, updated_at)
		 VALUES ('102', 'g', 1, 0, 'active', 't', 'sent', 0, 0)`, // 主动消息不能有锚点
		`INSERT INTO qq_replies (app_id, group_id, anchor_id, seq, purpose, text, status, created_at, updated_at)
		 VALUES ('102', 'g', NULL, 1, 'push', 't', 'sent', 0, 0)`, // 被动回复要有锚点
		`UPDATE notify_deliveries SET needs_review = 2`,
		`INSERT INTO qq_target_codes (app_id, user_id, digest, created_at, expires_at) VALUES ('103', 1, 'e', 0, 0)`,
	} {
		if _, err := conn.Exec(q); err == nil {
			t.Errorf("应该被挡住：%s", q)
		}
	}
}
