package db

import (
	"context"
	"database/sql"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// openAt 在 dir 下建一个只迁移到结构版本 version 的库。
func openAt(t *testing.T, dir string, version int) *sql.DB {
	t.Helper()
	conn, err := Open(filepath.Join(dir, "arris.db"))
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { conn.Close() })
	if err := MigrateTo(context.Background(), conn, version); err != nil {
		t.Fatalf("MigrateTo(%d): %v", version, err)
	}
	return conn
}

func userVersion(t *testing.T, conn *sql.DB) int {
	t.Helper()
	var v int
	if err := conn.QueryRow(`PRAGMA user_version`).Scan(&v); err != nil {
		t.Fatal(err)
	}
	return v
}

// 0002：用 0001 的结构（7071b9b 建出来的库）建库、放几行数据，升级后数据都在，新的列和 scope 能用，
// 以前记下的"没对上账号的输入原文"抹掉了，别的行不动。
func TestUpgradeFromVersion1KeepsDataAndEnablesTheNewColumns(t *testing.T) {
	conn := openAt(t, t.TempDir(), 1)
	if v := userVersion(t, conn); v != 1 {
		t.Fatalf("旧库的 user_version = %d", v)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES
		(1, 'alice', 'Alice', 'h1', 0, 0), (2, 'bob', 'Bob', 'h2', 0, 0)`)
	exec(`INSERT INTO sessions (id, token_hash, user_id, csrf_token, created_at, last_seen_at, expires_at, ip, user_agent)
		VALUES (7, 'tok', 1, 'csrf', 100, 200, 43300, '10.0.0.1', 'ua')`)
	exec(`INSERT INTO login_attempts (id, scope, user_key, user_id, ip, device, outcome, created_at) VALUES
		(1, 'login', 'alice', 1, '10.0.0.1', NULL, 0, 10),
		(2, 'login', 'correct-horse-battery-staple', NULL, '10.0.0.2', NULL, 0, 11),
		(3, 'login', '~0123abcd', NULL, '10.0.0.2', NULL, 0, 12),
		(4, 'device', 'alice', 1, '10.0.0.1', 'devhash', 1, 13),
		(5, 'reauth', 'bob', 2, '10.0.0.3', NULL, 0, 14)`)
	exec(`INSERT INTO audit_log (id, user_id, username, action, target, detail, ip, created_at) VALUES
		(1, NULL, NULL, 'auth.login_failed', 'correct-horse-battery-staple', NULL, '10.0.0.2', 1),
		(2, NULL, NULL, 'auth.login_failed', 'alice', '{"user_id":"1"}', '10.0.0.2', 2),
		(3, NULL, 'nobody', 'auth.login_failed', 'nobody', NULL, '10.0.0.9', 3),
		(4, NULL, NULL, 'auth.login_failed', NULL, '{"reason":"malformed_username"}', '10.0.0.2', 4),
		(5, 1, 'alice', 'auth.login_failed', NULL, NULL, '10.0.0.2', 5),
		(6, NULL, NULL, 'auth.login_failed', 'raw-guess', 'not json', '10.0.0.2', 6),
		(7, 1, 'alice', 'admin.user_created', 'carol', '{"role_ids":[]}', '10.0.0.1', 7),
		(8, NULL, NULL, 'auth.login_failed', '~0123456789ab', NULL, '10.0.0.2', 8),
		(9, NULL, NULL, 'auth.user_locked', 'alice', '{"until":99}', '10.0.0.2', 9),
		(10, NULL, NULL, 'auth.login_failed', 'dave', '{"user_id":"3"}', '10.0.0.2', 10),
		(11, NULL, NULL, 'auth.login_failed', 'ALICE', NULL, '10.0.0.2', 11),
		(12, NULL, NULL, 'auth.login_failed', '~historical-label', '{"user_id":"1"}', '10.0.0.2', 12),
		(13, NULL, 'pw-typed', 'auth.login_failed', 'bob', '{"reason":"totp"}', '10.0.0.2', 13),
		(14, 1, 'alice', 'auth.login_failed', 'raw', NULL, '10.0.0.2', 14)`)
	exec(`INSERT INTO notify_channels (id, type, name, categories, created_at, updated_at) VALUES (1, 'feishu', '群', '["*"]', 0, 0)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	latest, err := LatestVersion()
	if err != nil {
		t.Fatal(err)
	}
	if v := userVersion(t, conn); v != latest || latest < 2 {
		t.Fatalf("升级后 user_version = %d, want %d", v, latest)
	}
	// 再跑一次什么都不做。
	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatal(err)
	}

	// 会话原样，多了 reauth_at（NULL），能写。
	var expires, lastSeen int64
	var reauth sql.NullInt64
	if err := conn.QueryRow(`SELECT expires_at, last_seen_at, reauth_at FROM sessions WHERE id = 7`).Scan(&expires, &lastSeen, &reauth); err != nil {
		t.Fatal(err)
	}
	if expires != 43300 || lastSeen != 200 || reauth.Valid {
		t.Fatalf("会话：%d %d %v", expires, lastSeen, reauth)
	}
	exec(`UPDATE sessions SET reauth_at = 300 WHERE id = 7`)

	// 登录记录：编号、各列原样；没对上账号的原文换成了 "~"；新的 scope 能写，乱写的照样被挡。
	rows, err := conn.Query(`SELECT id, scope, user_key, COALESCE(user_id, 0), ip, COALESCE(device, ''), outcome, created_at FROM login_attempts ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var id, uid, outcome, at int64
		var scope, key, ip, device string
		if err := rows.Scan(&id, &scope, &key, &uid, &ip, &device, &outcome, &at); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{itoa(id), scope, key, itoa(uid), ip, device, itoa(outcome), itoa(at)}, "|"))
	}
	rows.Close()
	want := []string{
		"1|login|alice|1|10.0.0.1||0|10",
		"2|login|~|0|10.0.0.2||0|11",
		"3|login|~|0|10.0.0.2||0|12", // 没对上账号的一律换成 "~"，不看它是不是已经长得像摘要
		"4|device|alice|1|10.0.0.1|devhash|1|13",
		"5|reauth|bob|2|10.0.0.3||0|14",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("登录记录：\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	exec(`INSERT INTO login_attempts (scope, user_key, user_id, ip, outcome, created_at) VALUES ('factor', '~k', 1, '10.0.0.1', 0, 20)`)
	exec(`INSERT INTO login_attempts (scope, user_key, user_id, ip, outcome, created_at) VALUES ('login', '~k', 1, '10.0.0.1', 3, 21)`)
	if _, err := conn.Exec(`INSERT INTO login_attempts (scope, user_key, ip, outcome, created_at) VALUES ('bogus', '~k', 'x', 0, 0)`); err == nil {
		t.Fatal("不认识的 scope 应被 CHECK 挡住")
	}
	if _, err := conn.Exec(`INSERT INTO login_attempts (scope, user_key, ip, outcome, created_at) VALUES ('login', '~k', 'x', 4, 0)`); err == nil {
		t.Fatal("不认识的 outcome 应被 CHECK 挡住")
	}
	// 编号不复用（AUTOINCREMENT）：删掉最大的那条再插，新编号照样往后排。
	var maxID int64
	if err := conn.QueryRow(`SELECT MAX(id) FROM login_attempts`).Scan(&maxID); err != nil || maxID != 7 {
		t.Fatalf("最大编号 %d %v", maxID, err)
	}
	exec(`DELETE FROM login_attempts WHERE id = ?`, maxID)
	res, err := conn.Exec(`INSERT INTO login_attempts (scope, user_key, ip, outcome, created_at) VALUES ('login', '~k', 'x', 2, 22)`)
	if err != nil {
		t.Fatal(err)
	}
	if id, _ := res.LastInsertId(); id != maxID+1 {
		t.Fatalf("删掉 #%d 之后新插的编号 = %d, 不该复用", maxID, id)
	}
	var indexes []string
	irows, err := conn.Query(`SELECT name FROM sqlite_master WHERE type = 'index' AND tbl_name = 'login_attempts' AND sql IS NOT NULL ORDER BY name`)
	if err != nil {
		t.Fatal(err)
	}
	for irows.Next() {
		var name string
		if err := irows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		indexes = append(indexes, name)
	}
	irows.Close()
	if !slices.Equal(indexes, []string{"idx_login_attempts_device", "idx_login_attempts_ip", "idx_login_attempts_key", "idx_login_attempts_user"}) {
		t.Fatalf("登录记录的索引：%v", indexes)
	}
	// 外键照旧：删账号连带删它的记录。
	exec(`DELETE FROM users WHERE id = 2`)
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM login_attempts WHERE id = 5`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("删账号应连带删它的登录记录：%d %v", n, err)
	}

	// 审计：只抹没对上账号的输入原文。
	type auditRow struct {
		username, target, detail sql.NullString
	}
	audits := map[int64]auditRow{}
	arows, err := conn.Query(`SELECT id, username, target, detail FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	for arows.Next() {
		var id int64
		var r auditRow
		if err := arows.Scan(&id, &r.username, &r.target, &r.detail); err != nil {
			t.Fatal(err)
		}
		audits[id] = r
	}
	arows.Close()
	str := func(v sql.NullString) string {
		if !v.Valid {
			return "NULL"
		}
		return v.String
	}
	for id, want := range map[int64]string{
		1:  "NULL|~|NULL",                 // 没对上账号：原文抹掉
		2:  `NULL|alice|{"user_id":"1"}`,  // 对上了账号：不动
		3:  "NULL|~|NULL",                 // 旧写法（操作人是输入的名字）：对象、操作人都抹掉
		4:  "NULL|NULL|NULL",              // 两边都没记名字：详情来源不明，一并抹掉
		5:  "alice|NULL|NULL",             // 旧写法、对上了账号（操作人是账号）：不动
		6:  "NULL|~|NULL",                 // 详情不是 JSON：照样抹掉
		7:  `alice|carol|{"role_ids":[]}`, // 别的动作不动
		8:  "NULL|~|NULL",                 // "~" 开头不能证明洗过：对不上账号就抹
		9:  `NULL|alice|{"until":99}`,     // 锁定事件、对上了账号：不动
		10: "NULL|~|NULL",                 // 账号已经删掉了：对不上，抹掉
		11: "NULL|ALICE|NULL",             // 大小写不同也算对上
		12: "NULL|~|NULL",                 // 详情里有 user_id 不能证明对上了
		13: `NULL|bob|{"reason":"totp"}`,  // 对象对上了、操作人对不上：只清操作人
		14: "alice|~|NULL",                // 操作人对上了、对象对不上：只抹对象
	} {
		r := audits[id]
		if got := str(r.username) + "|" + str(r.target) + "|" + str(r.detail); got != want {
			t.Errorf("审计 %d：%s, want %s", id, got, want)
		}
	}
	var categories string
	if err := conn.QueryRow(`SELECT categories FROM notify_channels WHERE id = 1`).Scan(&categories); err != nil || categories != `["*"]` {
		t.Fatalf("通知渠道不该被动：%q %v", categories, err)
	}

	var check string
	if err := conn.QueryRow(`PRAGMA integrity_check`).Scan(&check); err != nil || check != "ok" {
		t.Fatalf("integrity_check：%q %v", check, err)
	}
	fk, err := conn.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if fk.Next() {
		t.Fatal("foreign_key_check 有输出")
	}
	fk.Close()
}

// 只升到指定的版本；比程序认识的还新的版本报错。
func TestMigrateToStopsAtTheRequestedVersion(t *testing.T) {
	conn := openAt(t, t.TempDir(), 1)
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM pragma_table_info('sessions') WHERE name = 'reauth_at'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("版本 1 不该有 reauth_at：%d %v", n, err)
	}
	latest, _ := LatestVersion()
	if err := MigrateTo(context.Background(), conn, latest+1); err == nil {
		t.Fatal("升到程序不认识的版本应报错")
	}
	if v := userVersion(t, conn); v != 1 {
		t.Fatalf("出错时不该动：%d", v)
	}
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

// 0003：用 0002 的结构建库、放进作品和流水，升级后数据都在；上架的历史事实按规则回填（有上架时间、状态是 online、
// 有过订单的记"曾经上架过"，"看见转变的那一天"一律留空）；"上一次完整列表的时刻"那几项设置删掉；争议表能用。
func TestUpgradeFromVersion2BackfillsListingHistory(t *testing.T) {
	conn := openAt(t, t.TempDir(), 2)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES (1, 'alice', 'Alice', 'h1', 0, 0)`)
	exec(`INSERT INTO netease_accounts (id, label, session_state, nickname, created_at, updated_at) VALUES (1, '账号 1', 'ok', '昵称', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES
		(1, 1, '4600000000000000001', '甲', 0, 0), (2, 1, '4600000000000000002', '乙', 0, 0), (3, 1, '4600000000000000003', '丙', 0, 0),
		(4, 1, '4600000000000000004', '丁', 0, 0), (5, 1, '4600000000000000005', '戊', 0, 0), (6, 1, '4600000000000000006', '己', 0, 0)`)
	// 1 有上架时间；2 状态 online、没有时间；3 下架了、时间被清空、有过订单；4 审核中、没有订单（只有拉过的 0）；
	// 5 上架时间全是空白；6 状态写成大写 ONLINE（不算）。
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, online_time, first_seen_at, last_seen_at) VALUES
		(1, 1, 1, 'pe', '4600000000000000001', 'offline', '2026-01-02 10:00:00', 0, 0),
		(2, 2, 1, 'pe', '4600000000000000002', 'online', NULL, 0, 0),
		(3, 3, 1, 'pe', '4600000000000000003', 'offline', NULL, 0, 0),
		(4, 4, 1, 'pe', '4600000000000000004', 'reviewing', NULL, 0, 0),
		(5, 5, 1, 'pe', '4600000000000000005', 'init', char(12288, 9), 0, 0),
		(6, 6, 1, 'pe', '4600000000000000006', 'ONLINE', '', 0, 0)`)
	exec(`INSERT INTO flow_daily (listing_id, day, order_count, gross_diamonds, net_diamonds, fetched_at) VALUES
		(3, '2026-11-01', 2, 200, 200, 1800000000), (4, '2026-11-01', 0, 0, 0, 1800000000), (1, '2026-11-02', 1, 50, 50, 1800000000)`)
	exec(`INSERT INTO settings (key, value, updated_at) VALUES ('catalog.complete_list.1.pe', '1800000000', 0),
		('catalog.complete_list.1.pc', '1800000000', 0), ('sync', '{"enabled":true}', 0)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 3 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	rows, err := conn.Query(`SELECT id, ever_listed, listed_seen_day IS NULL, absent_count, COALESCE(status, ''), COALESCE(online_time, '<null>')
		FROM listings ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var id, ever, absent int64
		var noSeen bool
		var status, online string
		if err := rows.Scan(&id, &ever, &noSeen, &absent, &status, &online); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{itoa(id), itoa(ever), strconv.FormatBool(noSeen), itoa(absent), status, online}, "|"))
	}
	rows.Close()
	want := []string{
		"1|1|true|0|offline|2026-01-02 10:00:00",
		"2|1|true|0|online|<null>",
		"3|1|true|0|offline|<null>",
		"4|0|true|0|reviewing|<null>",
		"5|0|true|0|init|" + string([]rune{12288, 9}),
		"6|0|true|0|ONLINE|",
	}
	if !slices.Equal(got, want) {
		t.Fatalf("上架的历史：\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM flow_daily`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("流水：%d %v", n, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM settings WHERE key LIKE 'catalog.complete_list.%'`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("旧的完整列表时刻没删：%d %v", n, err)
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM settings`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("别的设置不动：%d %v", n, err)
	}
	var uid sql.NullString
	if err := conn.QueryRow(`SELECT netease_user_id FROM netease_accounts WHERE id = 1`).Scan(&uid); err != nil || uid.Valid {
		t.Fatalf("网易身份：%v %v", uid, err)
	}
	// 争议表能写；同一天只能有一条没裁决的；裁决了的可以有多条。
	ins := `INSERT INTO flow_disputes (listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds,
		old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds, new_refund_diamonds,
		new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at, resolution, resolved_by, resolved_at)
		VALUES (3, '2026-11-01', 'shrunk', 'b1', 2, 0, 200, 0, 200, 1800000000, 1, 0, 100, 0, 100, 1800000100, 1, 1, ?, ?, ?)`
	exec(ins, nil, nil, nil)
	if _, err := conn.Exec(ins, nil, nil, nil); err == nil {
		t.Fatal("同一天两条没裁决的应被挡住")
	}
	exec(`UPDATE flow_disputes SET resolution = 'keep', resolved_by = 1, resolved_at = 2`)
	exec(ins, nil, nil, nil)
	if _, err := conn.Exec(ins, "bogus", 1, 2); err == nil {
		t.Fatal("不认识的裁决应被挡住")
	}
	if _, err := conn.Exec(`UPDATE flow_disputes SET new_order_count = 5 WHERE resolution IS NULL`); err == nil {
		t.Fatal("上游不比库里少的不是争议")
	}
	fk, err := conn.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if fk.Next() {
		t.Fatal("foreign_key_check 有输出")
	}
	fk.Close()
}

// 0004：用 0003 的结构建库、放进带请求编号和不带的打款，升级后数据都在；带请求编号的各补一行请求记录（打款的编号、成员、金额、
// 日期、备注照抄）；作品列表的时刻表是空的、能写，同一个"账号 × 平台"只有一行。
func TestUpgradeFromVersion3KeepsPaymentRequests(t *testing.T) {
	conn := openAt(t, t.TempDir(), 3)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO members (id, name, created_at, updated_at) VALUES (1, '甲', 0, 0)`)
	exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0)`)
	exec(`INSERT INTO payments (id, member_id, amount_fen, post_tax_fen, payment_date, notes, request_id, created_at) VALUES
		(1, 1, 125, 100, '2026-10-01', '十月', 'req-a', 11), (2, 1, -125, NULL, '2026-10-02', NULL, NULL, 12),
		(3, 1, 300, NULL, '2026-10-03', NULL, 'req-b', 13)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 4 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM payments`).Scan(&n); err != nil || n != 3 {
		t.Fatalf("打款：%d %v", n, err)
	}
	rows, err := conn.Query(`SELECT request_id, payment_id, member_id, amount_fen, COALESCE(post_tax_fen, -1), payment_date,
		COALESCE(notes, '<null>'), created_at FROM payment_requests ORDER BY request_id`)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for rows.Next() {
		var req, date, notes string
		var pid, member, amount, post, at int64
		if err := rows.Scan(&req, &pid, &member, &amount, &post, &date, &notes, &at); err != nil {
			t.Fatal(err)
		}
		got = append(got, strings.Join([]string{req, itoa(pid), itoa(member), itoa(amount), itoa(post), date, notes, itoa(at)}, "|"))
	}
	rows.Close()
	want := []string{"req-a|1|1|125|100|2026-10-01|十月|11", "req-b|3|1|300|-1|2026-10-03|<null>|13"}
	if !slices.Equal(got, want) {
		t.Fatalf("请求记录：\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	// 打款删了，请求记录还在。
	exec(`DELETE FROM payments WHERE id = 1`)
	if err := conn.QueryRow(`SELECT COUNT(*) FROM payment_requests WHERE request_id = 'req-a'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("删打款不该带走请求记录：%d %v", n, err)
	}
	if _, err := conn.Exec(`INSERT INTO payment_requests (request_id, payment_id, member_id, amount_fen, payment_date, created_at)
		VALUES ('req-a', 9, 1, 1, '2026-10-01', 0)`); err == nil {
		t.Fatal("同一个请求编号只能有一行")
	}
	if err := conn.QueryRow(`SELECT COUNT(*) FROM item_list_checks`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("作品列表的时刻：%d %v", n, err)
	}
	exec(`INSERT INTO item_list_checks (account_id, platform, complete_at) VALUES (1, 'pe', 5)`)
	if _, err := conn.Exec(`INSERT INTO item_list_checks (account_id, platform, complete_at) VALUES (1, 'pe', 6)`); err == nil {
		t.Fatal("同一个账号平台只能有一行")
	}
	if _, err := conn.Exec(`INSERT INTO item_list_checks (account_id, platform, complete_at) VALUES (1, 'xx', 6)`); err == nil {
		t.Fatal("平台只能是 pe、pc")
	}
	fk, err := conn.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if fk.Next() {
		t.Fatal("foreign_key_check 有输出")
	}
	fk.Close()
}

// 0005：用 0004 的结构建库、放进带错误的网易账号和拉取状态，升级后数据都在，新加的错误代号一律是 NULL（不从文字倒推），能写。
func TestUpgradeFromVersion4AddsLastErrorCodes(t *testing.T) {
	conn := openAt(t, t.TempDir(), 4)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, session_state, last_error, last_error_at, created_at, updated_at)
		VALUES (1, '账号 1', 'error', '网易出错', 5, 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (1, 1, '4600000000000000001', '甲', 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, first_seen_at, last_seen_at) VALUES (1, 1, 1, 'pe', '4600000000000000001', 0, 0)`)
	exec(`INSERT INTO sync_state (listing_id, last_attempt_at, last_error, failures) VALUES (1, 10, '订单不完整', 2)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 5 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	var accountErr, syncErr string
	var accountCode, syncCode sql.NullString
	if err := conn.QueryRow(`SELECT last_error, last_error_code FROM netease_accounts WHERE id = 1`).Scan(&accountErr, &accountCode); err != nil {
		t.Fatal(err)
	}
	if err := conn.QueryRow(`SELECT last_error, last_error_code FROM sync_state WHERE listing_id = 1`).Scan(&syncErr, &syncCode); err != nil {
		t.Fatal(err)
	}
	if accountErr != "网易出错" || syncErr != "订单不完整" || accountCode.Valid || syncCode.Valid {
		t.Fatalf("已有的行：%q %v %q %v", accountErr, accountCode, syncErr, syncCode)
	}
	exec(`UPDATE netease_accounts SET last_error_code = 'netease_error' WHERE id = 1`)
	exec(`UPDATE sync_state SET last_error_code = 'netease_orders_incomplete' WHERE listing_id = 1`)
}

// 0006：用 0005 的结构建库、放进账号，升级后账号都在；QQ 绑定和一次性码的两张表是空的、能写；同一个匿名编号只归一个账号、
// 同一个账号在同一个群里只有一个匿名编号；场景只有 group、c2c，群里必须有群的编号、单聊必须没有；一个账号只有一个码、
// 码的摘要不重复；删账号连带删它的绑定和码。
func TestUpgradeFromVersion5AddsQQBindings(t *testing.T) {
	conn := openAt(t, t.TempDir(), 5)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	fails := func(why, q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err == nil {
			t.Fatalf("%s：%s 应被挡住", why, q)
		}
	}
	exec(`INSERT INTO users (id, username, display_name, password_hash, created_at, updated_at) VALUES
		(1, 'alice', 'Alice', 'h1', 0, 0), (2, 'bob', 'Bob', 'h2', 0, 0)`)

	if err := Migrate(context.Background(), conn); err != nil {
		t.Fatalf("升级：%v", err)
	}
	if latest, _ := LatestVersion(); userVersion(t, conn) != latest || latest < 6 {
		t.Fatalf("user_version = %d", userVersion(t, conn))
	}
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM users`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("账号：%d %v", n, err)
	}
	for _, table := range []string{"qq_bindings", "qq_bind_codes"} {
		if err := conn.QueryRow(`SELECT COUNT(*) FROM ` + table).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s：%d %v", table, n, err)
		}
	}

	bind := `INSERT INTO qq_bindings (app_id, scene, group_id, openid, user_id, nickname, created_at) VALUES (?, ?, ?, ?, ?, '', 0)`
	exec(bind, "app", "group", "g1", "o1", 1)
	exec(bind, "app", "group", "g2", "o1", 2) // 另一个群里同一个匿名编号（实际上每个群的编号不同）可以归别人
	exec(bind, "app", "group", "g1", "o2", 2)
	exec(bind, "app2", "group", "g1", "o1", 2) // 另一个机器人
	exec(bind, "app", "c2c", "", "o1", 2)
	fails("同一个匿名编号绑第二个账号", bind, "app", "group", "g1", "o1", 2)
	fails("同一个账号在同一个群里绑第二个匿名编号", bind, "app", "group", "g1", "o3", 1)
	fails("不认识的场景", bind, "app", "guild", "g1", "o9", 1)
	fails("群里没有群的编号", bind, "app", "group", "", "o9", 1)
	fails("单聊带着群的编号", bind, "app", "c2c", "g1", "o9", 1)
	fails("空的匿名编号", bind, "app", "group", "g3", "", 1)
	fails("空的 AppID", bind, "", "group", "g3", "o9", 1)
	fails("不存在的账号", bind, "app", "group", "g3", "o9", 99)

	code := `INSERT INTO qq_bind_codes (user_id, digest, created_at, expires_at) VALUES (?, ?, 0, 300)`
	exec(code, 1, "d1")
	fails("一个账号只有一个码", code, 1, "d2")
	fails("摘要不重复", code, 2, "d1")
	fails("到期不早于生成", `INSERT INTO qq_bind_codes (user_id, digest, created_at, expires_at) VALUES (2, 'd3', 5, 5)`)

	exec(`DELETE FROM users WHERE id = 1`)
	if err := conn.QueryRow(`SELECT (SELECT COUNT(*) FROM qq_bindings WHERE user_id = 1) + (SELECT COUNT(*) FROM qq_bind_codes WHERE user_id = 1)`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("删账号应连带删它的绑定和码：%d %v", n, err)
	}
	fk, err := conn.Query(`PRAGMA foreign_key_check`)
	if err != nil {
		t.Fatal(err)
	}
	if fk.Next() {
		t.Fatal("foreign_key_check 有输出")
	}
	fk.Close()
}
