package main

import (
	"regexp"
	"strings"
	"testing"

	"arris/internal/auth"
)

var tempPasswordLine = regexp.MustCompile(`(?m)^    (\S+)$`)

// 创建账号，默认生成临时密码，只打印这一次，首次登录必须修改。
func TestUserCreateWithTempPassword(t *testing.T) {
	e := newCLIEnv(t)
	// 安装脚本打印的写法：选项在用户名后面。
	r := e.run("", "user", "create", "frank", "--role", "admin").wantOK(t)
	m := tempPasswordLine.FindStringSubmatch(r.stdout)
	if m == nil || len(m[1]) != auth.TempPasswordLength {
		t.Fatalf("输出：%q", r.stdout)
	}
	want := "已创建账号 frank，角色：admin\n\n账号 frank 的临时密码（只显示这一次，首次登录后必须修改）：\n\n    " + m[1] + "\n\n"
	if r.stdout != want || r.stderr != "" {
		t.Fatalf("输出：%q", r.stdout)
	}
	if e.count(`SELECT COUNT(*) FROM users u JOIN user_roles ur ON ur.user_id = u.id JOIN roles r ON r.id = ur.role_id
		WHERE u.username = 'frank' AND u.must_change_password = 1 AND r.name = 'admin'`) != 1 {
		t.Fatal("账号、角色或必须改密码的标记不对")
	}
	if e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'cli.user_created' AND username = 'cli' AND target = 'frank'`) != 1 {
		t.Fatal("应写审计 cli.user_created")
	}
	res, err := e.login("frank", m[1])
	if err != nil || !res.Me.User.MustChangePassword {
		t.Fatalf("临时密码应能登录且必须改密码：%v", err)
	}
	// 没有角色也能建；显示名和成员。
	e.exec(`INSERT INTO members (id, name, created_at, updated_at) VALUES (1, 'Frank', 0, 0)`)
	r = e.run("", "user", "create", "--display-name", "小明", "walter", "--member", "Frank").wantOK(t)
	if !strings.HasPrefix(r.stdout, "已创建账号 walter，角色：无\n") {
		t.Fatalf("输出：%q", r.stdout)
	}
	if e.count(`SELECT COUNT(*) FROM users WHERE username = 'walter' AND display_name = '小明' AND member_id = 1`) != 1 {
		t.Fatal("显示名或成员不对")
	}
}

func TestUserCreateWithPasswordFromStdin(t *testing.T) {
	e := newCLIEnv(t)
	r := e.run(goodNewPassword+"\r\n", "user", "create", "frank", "--role", "admin", "--role", "Finance", "--password-stdin").wantOK(t)
	if r.stdout != "已创建账号 frank，角色：admin, finance\n" {
		t.Fatalf("给了密码就不该打印临时密码：%q", r.stdout)
	}
	res, err := e.login("frank", goodNewPassword)
	if err != nil || res.Me.User.MustChangePassword {
		t.Fatalf("给定的密码应能登录、不要求改密码：%v", err)
	}
}

func TestUserCreateErrors(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "user", "create", "frank").wantOK(t)
	for _, tc := range []struct {
		stdin  string
		args   []string
		stderr string
	}{
		{"", []string{"user", "create", "frank"}, "错误：用户名已存在"},
		{"", []string{"user", "create", "FRANK"}, "错误：用户名已存在"},
		{"", []string{"user", "create", "x"}, "错误：用户名只能用 2-32 位字母、数字、下划线、点或短横线"},
		{"", []string{"user", "create", "bob", "--role", "boss"}, "错误：角色 boss 不存在，可选：admin, finance, member, viewer, visitor"},
		{"", []string{"user", "create", "bob", "--member", "nobody"}, "错误：成员 nobody 不存在"},
		{"short\n", []string{"user", "create", "bob", "--password-stdin"}, "错误：密码至少"},
		{"bob-is-the-best-2026\n", []string{"user", "create", "bob", "--password-stdin"}, "用户名"},
		{"", []string{"user", "create", "bob", "--password-stdin"}, "错误：没有从标准输入读到密码"},
		{"\n", []string{"user", "create", "bob", "--password-stdin"}, "错误：没有从标准输入读到密码"},
		// 角色写错时在读密码之前就报出来。
		{goodNewPassword + "\n", []string{"user", "create", "bob", "--role", "boss", "--password-stdin"}, "错误：角色 boss 不存在"},
	} {
		e.run(tc.stdin, tc.args...).wantFail(t, exitError, tc.stderr)
	}
	if e.count(`SELECT COUNT(*) FROM users`) != 1 {
		t.Fatal("出错的命令不该建出账号")
	}
}

func TestUserList(t *testing.T) {
	e := newCLIEnv(t)
	e.run("", "user", "list").wantFail(t, exitError, "错误：数据库不存在：") // 不顺手建库（见 TestCommandsDoNotCreateTheDatabase）
	e.run("", "init").wantOK(t)
	if r := e.run("", "user", "list").wantOK(t); r.stdout != "还没有账号。用 user create 创建第一个管理员。\n" {
		t.Fatalf("输出：%q", r.stdout)
	}
	e.run("", "user", "create", "frank", "--role", "admin", "--role", "finance").wantOK(t)
	e.run("", "user", "create", "walter", "--display-name", "小明").wantOK(t)
	e.exec(`UPDATE users SET is_active = 0, totp_secret_enc = 'v1:x' WHERE username = 'walter'`)
	r := e.run("", "user", "list").wantOK(t)
	// 每行是 f"{username:<20} {display_name:<12} {roles}{flags}" 的样子（宽度按字符数算）。
	want := "frank                frank        admin,finance\n" +
		"walter               小明" + strings.Repeat(" ", 10) + " " + "" + " [已停用] [双因素认证]\n"
	if r.stdout != want {
		t.Fatalf("输出：\n%q\nwant\n%q", r.stdout, want)
	}
}

func TestUserMaintenance(t *testing.T) {
	e := newCLIEnv(t)
	e.run(goodNewPassword+"\n", "user", "create", "frank", "--role", "admin", "--password-stdin").wantOK(t)

	// 重置密码：打印临时密码，旧密码失效，首次登录必须改。
	r := e.run("", "user", "reset-password", "frank").wantOK(t)
	m := tempPasswordLine.FindStringSubmatch(r.stdout)
	if m == nil || !strings.HasPrefix(r.stdout, "\n账号 frank 的临时密码（只显示这一次，首次登录后必须修改）：\n\n    ") {
		t.Fatalf("输出：%q", r.stdout)
	}
	if _, err := e.login("frank", goodNewPassword); err == nil {
		t.Fatal("旧密码应失效")
	}
	if res, err := e.login("frank", m[1]); err != nil || !res.Me.User.MustChangePassword {
		t.Fatalf("临时密码：%v", err)
	}

	// 清除两步验证。
	e.exec(`UPDATE users SET totp_secret_enc = 'v1:x', totp_last_step = 5 WHERE username = 'frank'`)
	r = e.run("", "user", "reset-totp", "frank").wantOK(t)
	if r.stdout != "已清除 frank 的双因素身份认证，已识别设备已作废。\n" {
		t.Fatalf("输出：%q", r.stdout)
	}
	if e.count(`SELECT COUNT(*) FROM users WHERE username = 'frank' AND totp_secret_enc IS NULL AND totp_last_step IS NULL`) != 1 {
		t.Fatal("两步验证应已清除")
	}

	// 解锁。
	for range 5 {
		e.exec(`INSERT INTO login_attempts (scope, user_key, user_id, ip, outcome, created_at)
			VALUES ('login', 'frank', (SELECT id FROM users WHERE username = 'frank'), '1.2.3.4', 0, unixepoch())`)
	}
	if _, err := e.login("frank", m[1]); err == nil || !strings.Contains(err.Error(), "尝试次数过多") {
		t.Fatalf("应已锁定：%v", err)
	}
	r = e.run("", "user", "unlock", "frank").wantOK(t)
	if r.stdout != "已解除 frank 的登录锁定和登录限速。\n" {
		t.Fatalf("输出：%q", r.stdout)
	}
	if _, err := e.login("frank", m[1]); err != nil {
		t.Fatalf("解锁后应能登录：%v", err)
	}
	for _, action := range []string{"cli.password_reset", "cli.totp_reset", "cli.user_unlocked"} {
		if e.count(`SELECT COUNT(*) FROM audit_log WHERE action = ? AND username = 'cli' AND target = 'frank'`, action) != 1 {
			t.Fatalf("应写审计 %s", action)
		}
	}

	// 账号不存在。
	for _, sub := range []string{"reset-password", "reset-totp", "unlock"} {
		e.run("", "user", sub, "nobody").wantFail(t, exitError, "错误：账号 nobody 不存在")
	}
}
