package db

import (
	"context"
	"strings"
	"testing"
)

// 表结构的约束挡得住业务代码的失误：日期格式、0 元打款、月份、新版应得为负或重复；结算期、组件、listing 有账目或流水时
// 删不掉。有意不挡的：负的到账和公账留存、没有组件拆分的历史应得为负。
// （审阅报告 F6：修之前这些都写得进去，删结算期、删没定格过的组件会连带清掉账目和流水。）
func TestSchemaConstraints(t *testing.T) {
	conn := openMigrated(t, t.TempDir())
	exec := func(q string, args ...any) error {
		_, err := conn.Exec(q, args...)
		return err
	}
	must := func(q string, args ...any) {
		t.Helper()
		if err := exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	for _, q := range []string{
		`INSERT INTO members (id, name, created_at, updated_at) VALUES (1, '甲', 0, 0)`,
		`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0)`,
		`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '46', '齿轮工坊', 0, 0)`,
		`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (2, 1, '47', '空的', 0, 0)`,
		`INSERT INTO listings (id, component_id, account_id, platform, item_id, first_seen_at, last_seen_at) VALUES (1, 1, 1, 'pe', '46', 0, 0)`,
		`INSERT INTO listings (id, component_id, account_id, platform, item_id, first_seen_at, last_seen_at) VALUES (2, 2, 1, 'pe', '47', 0, 0)`,
		`INSERT INTO periods (id, year, month, start_day, end_day, settlement_day, created_at) VALUES (1, 2026, 11, '2026-10-23', '2026-11-21', 21, 0)`,
		`INSERT INTO periods (id, year, month, start_day, end_day, settlement_day, created_at) VALUES (2, 2026, 12, '2026-11-22', '2026-12-22', 22, 0)`,
		`INSERT INTO flow_daily (listing_id, day, order_count, gross_diamonds, refund_diamonds, net_diamonds, fetched_at) VALUES (1, '2026-11-01', 2, 300, 100, 200, 0)`,
		`INSERT INTO period_accounts (period_id, account_id, platform, bank_amount_fen, company_fen) VALUES (1, 1, 'pe', -5, -7)`,
		`INSERT INTO period_shares (period_id, member_id, account_id, platform, earned_fen) VALUES (1, 1, 1, 'pe', -1)`,
		`INSERT INTO period_shares (period_id, member_id, account_id, platform, listing_id, component_id, ratio_bps, earned_fen) VALUES (1, 1, 1, 'pe', 1, 1, 10000, 5)`,
		`INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (1, -300, '2026-12-01', 0)`,
		`INSERT INTO share_sets (component_id, effective_from, created_at) VALUES (1, '2026-03-01', 0)`,
		`INSERT INTO sync_state (listing_id, synced_from_day, synced_to_day) VALUES (1, '2026-10-01', NULL)`,
	} {
		must(q) // 合规的写得进去：负的到账和公账留存、导入的历史应得为负、冲正
	}
	for _, c := range []struct{ what, q string }{
		{"0 元打款", `INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (1, 0, '2026-12-01', 0)`},
		{"打款日期乱写", `INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (1, 1, '2026/12/1', 0)`},
		{"打款日期不存在", `INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (1, 1, '2026-02-30', 0)`},
		{"打款日期带时刻", `INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (1, 1, '2026-12-01 10:00', 0)`},
		{"流水日期", `INSERT INTO flow_daily (listing_id, day, fetched_at) VALUES (1, '2026-1-2', 0)`},
		{"净钻石对不上", `INSERT INTO flow_daily (listing_id, day, gross_diamonds, net_diamonds, fetched_at) VALUES (1, '2026-11-02', 0, 100, 0)`},
		{"月份 13", `INSERT INTO periods (year, month, start_day, end_day, settlement_day, created_at) VALUES (2030, 13, '2030-12-23', '2031-01-22', 22, 0)`},
		{"结算期日期", `INSERT INTO periods (year, month, start_day, end_day, settlement_day, created_at) VALUES (2030, 1, 'x', '2030-01-22', 22, 0)`},
		{"比例生效日", `INSERT INTO share_sets (component_id, effective_from, created_at) VALUES (1, '2026-13-01', 0)`},
		{"拉取状态日期", `UPDATE sync_state SET synced_to_day = '2026-11' WHERE listing_id = 1`},
		{"新版应得为负", `INSERT INTO period_shares (period_id, member_id, account_id, platform, listing_id, component_id, ratio_bps, earned_fen) VALUES (1, 1, 1, 'pe', 2, 2, 10000, -1)`},
		{"新版应得重复", `INSERT INTO period_shares (period_id, member_id, account_id, platform, listing_id, component_id, ratio_bps, earned_fen) VALUES (1, 1, 1, 'pe', 1, 1, 10000, 5)`},
		{"删有账目的结算期", `DELETE FROM periods WHERE id = 1`},
		{"删有流水的 listing", `DELETE FROM listings WHERE id = 1`},
		{"删有流水的组件", `DELETE FROM components WHERE id = 1`},
	} {
		err := exec(c.q)
		if err == nil || !strings.Contains(err.Error(), "constraint failed") {
			t.Errorf("%s 应被约束挡住：%v", c.what, err)
		}
	}
	// 没有账目、没有流水的：照样删得掉（组件连带它的 listing）。
	must(`DELETE FROM periods WHERE id = 2`)
	must(`DELETE FROM components WHERE id = 2`)
	var n int
	if err := conn.QueryRowContext(context.Background(), `SELECT COUNT(*) FROM flow_daily`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("流水还在：%d, %v", n, err)
	}
}

// 编号不复用：会被删除、编号又被审计日志或别的表的历史记录引用的表，用 AUTOINCREMENT；
// 删掉最后一行再新建，新行拿到的是没用过的编号。（修之前删掉 id 8 的角色、再新建的角色又是 8，早先审计里的
// role_ids:[5,8] 就指到了新角色上。）其余带整数编号的表不用：不会被删（netease_accounts、listings），编号不出现
// 在任何别处（user_recovery_codes、period_shares），或者主键不是自己发的编号（sync_state、
// notify_listings 的就是 listing_id）。通知渠道会被删、通知会被定期清理，编号都出现在审计和界面里，所以要。
// login_attempts 从 0002 起也要：迟到的结算凭编号找"仍在进行中的那一行"，管理员解锁删掉的编号被新的尝试复用，
// 就会改到别人的记录上。flow_disputes 从 0003 起：争议的编号出现在界面和裁决的审计里。qq_bindings 从 0006 起：绑定的编号
// 出现在解绑接口和审计里；qq_bind_codes 的主键是 user_id，不是自己发的编号。qq_replies 从 0009 起：QQ 回复的编号写在
// 送达记录的说明里（"在 QQ 回复 #12 中带出"），清理之后也不能复用；qq_bot 只有一行（id 恒为 1），qq_anchors 的编号只在
// 它和 qq_replies 之间用（锚点删了，它的回复跟着删），都不用。qq_ai 从 0010 起：只有一行（id 恒为 1），不用。
// submissions、submission_files 从上传与审批那一版起：提交和文件的编号出现在审计、通知和详情 HTML 的插图引用
// （arris-file:<编号>）里，文件被替换、删除后编号不能复用；upload_sessions 的主键是随机编号的摘要，不带整数编号。
// netease_form_configs 从表单配置那一版起：主键就是 account_id（账号不删），不是自己发的编号，不用。submission_bases 从
// 资料表单那一版（0017）起：主键就是 submission_id（提交不删），不用。netease_statements 从结算单那一版（0019）起：结算单不删
// （网易不再列出的也留着），编号只在"新结算单"的通知里引用，不用。access_tokens 从个人访问令牌那一版（0021）起：令牌的编号
// 出现在审计（token_id、对象）和吊销接口里，账号删掉时连带删掉，要。submission_sends、submission_receipts 从发往网易那一版
// （0025）起：主键就是 submission_id、file_id（跟着提交、文件），不是自己发的编号，不用。work_operations 从作品操作那一版（0029）
// 起：操作的编号出现在审计（对象）、接口路径和界面里，要（这一版不删，以后清理旧操作时编号也不能复用）。uncertain_creates 从
// 发送复查那一版（0030）起：账号名下未了结的新建不删（了结只是标上），编号不出现在别处，不用。review_rounds 从审核历史那一版
// （0041）起：一轮审核的结果不删，编号不出现在别处（接口按作品和 apply_review_time 给），不用；review_reads 的主键就是 listing_id，
// 不是自己发的编号，不用。
func TestDeletedIDsAreNeverReused(t *testing.T) {
	conn := openMigrated(t, t.TempDir())
	ctx := context.Background()
	autoinc := map[string]bool{"members": true, "users": true, "roles": true, "sessions": true, "audit_log": true,
		"components": true, "share_sets": true, "sync_runs": true, "periods": true, "payments": true,
		"notify_channels": true, "notifications": true, "login_attempts": true, "flow_disputes": true, "qq_bindings": true,
		"qq_replies": true, "submissions": true, "submission_files": true, "access_tokens": true, "work_operations": true}
	plain := map[string]bool{"netease_accounts": true, "listings": true, "user_recovery_codes": true,
		"period_shares": true, "sync_state": true, "notify_listings": true, "qq_bind_codes": true, "qq_bot": true, "qq_anchors": true,
		"qq_ai": true, "netease_form_configs": true, "submission_bases": true, "netease_statements": true, "submission_sends": true,
		"submission_receipts": true, "uncertain_creates": true, "review_rounds": true, "review_reads": true,
		"promotion_rules":     true, // 0046 每个网易账号至多一行，主键直接用 account_id
		"promotion_schedules": true, // 0049 同样以 account_id 为主键
		"brand":               true} // brand 至多一行（id 固定是 1）
	rows, err := conn.QueryContext(ctx, `SELECT name, sql FROM sqlite_master WHERE type = 'table' AND sql LIKE '%INTEGER PRIMARY KEY%'`)
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for rows.Next() {
		var name, ddl string
		if err := rows.Scan(&name, &ddl); err != nil {
			t.Fatal(err)
		}
		seen[name] = true
		switch has := strings.Contains(ddl, "AUTOINCREMENT"); {
		case autoinc[name] && !has:
			t.Errorf("%s 应该用 AUTOINCREMENT（编号不复用）", name)
		case !autoinc[name] && has:
			t.Errorf("%s 用了 AUTOINCREMENT，却不在这个测试的名单里：改了要在这里写明为什么", name)
		case !has && !plain[name]:
			t.Errorf("%s 带整数编号，这个测试里还没判断过它要不要 AUTOINCREMENT", name)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	rows.Close()
	for name := range autoinc {
		if !seen[name] {
			t.Errorf("没有找到表 %s", name)
		}
	}

	// 删掉最后一行再新建：每张表都拿到新编号。
	for _, q := range []string{
		`INSERT INTO members (name, created_at, updated_at) VALUES ('基准', 0, 0)`,
		`INSERT INTO users (username, display_name, password_hash, created_at, updated_at) VALUES ('base', 'base', 'x', 0, 0)`,
		`INSERT INTO netease_accounts (label, created_at, updated_at) VALUES ('账号 1', 0, 0)`,
		`INSERT INTO components (account_id, item_id, name, created_at, updated_at) VALUES (1, 'base', '基准', 0, 0)`,
	} {
		if _, err := conn.ExecContext(ctx, q); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	for _, c := range []struct{ table, insert string }{
		{"members", `INSERT INTO members (name, created_at, updated_at) VALUES ('m' || ?, 0, 0)`},
		{"users", `INSERT INTO users (username, display_name, password_hash, created_at, updated_at) VALUES ('u' || ?, 'u', 'x', 0, 0)`},
		{"roles", `INSERT INTO roles (name, display_name, created_at) VALUES ('r' || ?, '临时', 0)`},
		{"sessions", `INSERT INTO sessions (token_hash, user_id, csrf_token, created_at, last_seen_at, expires_at) VALUES ('t' || ?, 1, 'c', 0, 0, 0)`},
		{"audit_log", `INSERT INTO audit_log (action, target, created_at) VALUES ('test', 'a' || ?, 0)`},
		{"components", `INSERT INTO components (account_id, item_id, name, created_at, updated_at) VALUES (1, 'i' || ?, '临时', 0, 0)`},
		{"share_sets", `INSERT INTO share_sets (component_id, effective_from, created_at) VALUES (1, date('2026-01-01', '+' || ? || ' days'), 0)`},
		{"sync_runs", `INSERT INTO sync_runs (kind, started_at) VALUES ('schedule', ?)`},
		{"periods", `INSERT INTO periods (year, month, start_day, end_day, settlement_day, created_at) VALUES (2000 + ?, 1, '2026-01-01', '2026-01-21', 21, 0)`},
		{"payments", `INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (1, 100 + ?, '2026-12-01', 0)`},
		{"notify_channels", `INSERT INTO notify_channels (type, name, created_at, updated_at) VALUES ('feishu', 'c' || ?, 0, 0)`},
		{"notifications", `INSERT INTO notifications (kind, category, payload, created_at) VALUES ('test', 'system', '{}', ?)`},
		{"qq_bindings", `INSERT INTO qq_bindings (app_id, scene, group_id, openid, user_id, created_at) VALUES ('app', 'group', 'g' || ?, 'o', 1, 0)`},
		{"qq_replies", `INSERT INTO qq_replies (app_id, group_id, anchor_id, seq, purpose, text, status, created_at, updated_at)
			VALUES ('app', 'g', NULL, 0, 'active', 't' || ?, 'sent', 0, 0)`},
		{"submissions", `INSERT INTO submissions (kind, account_id, platform, title, initial_form_digest, state, created_at, updated_at)
			VALUES ('new', 1, 'pe', 't' || ?, printf('%064d', 0), 'draft', 0, 0)`},
		{"submission_files", `INSERT INTO submission_files (submission_id, role, name, size, sha256, content_type, path, uploaded_at)
			VALUES (1, 'detail_image', 'a.png', 1 + ?, printf('%064d', 0), 'image/png', '1/x', 0)`},
		{"access_tokens", `INSERT INTO access_tokens (user_id, name, token_hash, prefix, scopes, created_at, expires_at)
			VALUES (1, 'cli', printf('%064d', ?), 'abcdefgh', '["uploads.read"]', 0, 1)`},
	} {
		insert := func(i int) int64 {
			t.Helper()
			res, err := conn.ExecContext(ctx, c.insert, i)
			if err != nil {
				t.Fatalf("%s：%v", c.table, err)
			}
			id, err := res.LastInsertId()
			if err != nil {
				t.Fatal(err)
			}
			return id
		}
		insert(1)
		last := insert(2)
		if _, err := conn.ExecContext(ctx, `DELETE FROM `+c.table+` WHERE id = ?`, last); err != nil {
			t.Fatalf("%s：%v", c.table, err)
		}
		if again := insert(3); again <= last {
			t.Errorf("%s：删掉的最后一行是 %d，新建的又拿到 %d", c.table, last, again)
		}
	}
}
