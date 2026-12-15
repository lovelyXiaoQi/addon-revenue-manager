package db

import (
	"context"
	"testing"
)

// 删账号、删成员靠外键收尾（internal/iam/delete.go、internal/catalog 的 DeleteMember）：每一处指向 users、members 的外键都要在
// 这里写明删除时怎么办。新加的表指向它们时这个测试失败，提醒去核对删除的规矩（CASCADE 的该不该跟着没、SET NULL 的读它的地方
// 是不是按"账号已删除"处理、NO ACTION 的要不要先挡住）。
func TestDeleteReferencesAreClassified(t *testing.T) {
	conn := openMigrated(t, t.TempDir())
	want := map[string]string{
		// 账号：跟着账号没的。
		"access_tokens.user_id -> users":       "CASCADE",
		"login_attempts.user_id -> users":      "CASCADE",
		"login_devices.user_id -> users":       "CASCADE",
		"qq_bind_codes.user_id -> users":       "CASCADE",
		"qq_bindings.user_id -> users":         "CASCADE",
		"qq_target_codes.user_id -> users":     "CASCADE",
		"sessions.user_id -> users":            "CASCADE",
		"upload_sessions.user_id -> users":     "CASCADE", // 删账号之前没结束的提交已经撤销、会话已经作废（CloseForDeletedUserTx）
		"user_components.user_id -> users":     "CASCADE",
		"user_permissions.user_id -> users":    "CASCADE",
		"user_recovery_codes.user_id -> users": "CASCADE",
		"user_roles.user_id -> users":          "CASCADE",
		// 账号：置空，读的地方按"账号已删除"处理（显示名为空 / null，提交的 creator_deleted、reviewer_deleted）。空也可能是"本来
		// 就没有人"的四处，删账号时先自己置空、打上标记（迁移 0027，iam.markDeletedRefs），对外给出 *_deleted。
		"access_tokens.revoked_by -> users":      "SET NULL",
		"brand.updated_by -> users":              "SET NULL", // 只记谁最后改的，不对外给出；审计里有人名
		"audit_log.user_id -> users":             "SET NULL", // username 留着；标 user_deleted
		"flow_disputes.resolved_by -> users":     "SET NULL", // 标 resolved_by_deleted
		"payments.created_by -> users":           "SET NULL",
		"period_accounts.bank_set_by -> users":   "SET NULL",
		"period_accounts.calculated_by -> users": "SET NULL",
		"periods.created_by -> users":            "SET NULL",
		"qq_ai.updated_by -> users":              "SET NULL",
		"qq_bot.updated_by -> users":             "SET NULL",
		"qq_target.confirmed_by -> users":        "SET NULL",
		"settings.updated_by -> users":           "SET NULL",
		"share_sets.created_by -> users":         "SET NULL", // 标 created_by_deleted
		"submission_files.uploaded_by -> users":  "SET NULL",
		"submissions.created_by -> users":        "SET NULL",
		"submissions.reviewed_by -> users":       "SET NULL",
		"submission_sends.started_by -> users":   "SET NULL", // 发起发送的人：详情 send.started_by 为 null
		"sync_runs.requested_by -> users":        "SET NULL", // 标 requested_by_deleted
		"uncertain_creates.resolved_by -> users": "SET NULL", // 手动了结的人：resolution 是 not_created / 手动 matched、resolved_by 空就是账号已删除
		"work_operations.started_by -> users":    "SET NULL", // 作品操作的发起人：started_by_deleted（发起只能由人）
		"work_operations.confirmed_by -> users":  "SET NULL", // 确认排队的人：confirmed_at 有、confirmed_by 空就是账号已删除
		"work_operations.resolved_by -> users":   "SET NULL", // 定结论的人：resolved_at 有、resolved_by 空就是账号已删除
		// 推广素材归组件、预演规则归网易账号。保留历史版本和设置，编辑者只在审计中显示。
		"promotion_materials.updated_by -> users": "SET NULL",
		"promotion_rules.updated_by -> users":     "SET NULL",
		// 删除操作者后保留网易回执、占位和操作审计。
		"promotion_applications.started_by -> users":   "SET NULL",
		"promotion_applications.confirmed_by -> users": "SET NULL",
		"promotion_schedules.approved_by -> users":     "SET NULL", // 授权人消失后调度停止
		// 成员：账目上的硬引用，删除前挡住（409 member_in_use 的 shares、earned、payments）。
		"payments.member_id -> members":      "NO ACTION",
		"period_shares.member_id -> members": "NO ACTION",
		"share_entries.member_id -> members": "NO ACTION",
		// 成员：置空（删除时也显式置空、写进审计）。
		"components.owner_member_id -> members": "SET NULL",
		"users.member_id -> members":            "SET NULL",
	}
	rows, err := conn.QueryContext(context.Background(), `SELECT m.name, f."from", f."table", f.on_delete
		FROM sqlite_master m, pragma_foreign_key_list(m.name) f WHERE m.type = 'table' AND f."table" IN ('users', 'members')`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	seen := map[string]bool{}
	for rows.Next() {
		var table, from, to, onDelete string
		if err := rows.Scan(&table, &from, &to, &onDelete); err != nil {
			t.Fatal(err)
		}
		key := table + "." + from + " -> " + to
		seen[key] = true
		if w, ok := want[key]; !ok {
			t.Errorf("%s（ON DELETE %s）还没写明删账号、删成员时怎么办", key, onDelete)
		} else if w != onDelete {
			t.Errorf("%s 是 ON DELETE %s，这里写的是 %s", key, onDelete, w)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	for key := range want {
		if !seen[key] {
			t.Errorf("没有找到 %s", key)
		}
	}
}
