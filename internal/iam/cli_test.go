package iam

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"arris/internal/auth"
)

// expectCLIAudit 检查最近一行命令行审计：操作人和来源都是 cli，没有账号 id 和详情。
func (e *env) expectCLIAudit(action, target string) {
	e.t.Helper()
	r := e.lastAudit(action)
	if r.UserID.Valid || r.Username.String != "cli" || r.IP.String != "cli" || r.Target.String != target || r.Detail.Valid {
		e.t.Fatalf("%s 的审计: %+v", action, r)
	}
	if r.At != e.clock.Now().Unix() {
		e.t.Fatal("审计时间")
	}
}

// 命令行建账号时给定密码：密码要过强度检查，账号不要求改密码。
func TestCLICreateFirstAdmin(t *testing.T) {
	e := newEnv(t)
	in := CLINewUser{Username: "frank", Roles: []string{"admin"}, Member: "Frank", Password: goodNewPassword}
	must(t, e.svc.CLICheckNewUser(e.ctx, in))
	res, err := e.svc.CLICreateUser(e.ctx, in)
	must(t, err)
	if res.Username != "frank" || res.DisplayName != "frank" || res.TempPassword != "" || fmt.Sprint(res.Roles) != "[admin]" {
		t.Fatalf("结果: %+v", res)
	}
	e.expectCLIAudit("cli.user_created", "frank")

	login, err := e.login("frank", goodNewPassword, "")
	must(t, err)
	if login.Me.User.MustChangePassword || *login.Me.User.MemberName != "Frank" || !login.Me.User.TOTPRequired {
		t.Fatalf("me: %+v", login.Me.User)
	}
	// 管理员登录后先要绑定两步验证。
	wantErr(t, e.reload(login.Session.Token).RequireFullSession(), 403, "totp_setup_required")
}

func TestCLICreateUserWithTempPassword(t *testing.T) {
	e := newEnv(t)
	res, err := e.svc.CLICreateUser(e.ctx, CLINewUser{Username: "walter", DisplayName: "小明", Roles: []string{"Member", "member"}})
	must(t, err)
	if len(res.TempPassword) != auth.TempPasswordLength || res.DisplayName != "小明" || fmt.Sprint(res.Roles) != "[member]" {
		t.Fatalf("结果: %+v", res)
	}
	login, err := e.login("walter", res.TempPassword, "")
	must(t, err)
	if !login.Me.User.MustChangePassword || login.Me.User.MemberID != nil {
		t.Fatalf("临时密码的账号首次登录必须改密码: %+v", login.Me.User)
	}
	// 没有角色也可以建。
	res, err = e.svc.CLICreateUser(e.ctx, CLINewUser{Username: "nobody"})
	must(t, err)
	if len(res.Roles) != 0 || res.Roles == nil {
		t.Fatalf("角色: %#v", res.Roles)
	}
}

func TestCLICreateUserErrors(t *testing.T) {
	e := newEnv(t)
	e.makeUser("taken", userOpts{})
	cases := []struct {
		name string
		in   CLINewUser
		code string
		msg  string
	}{
		{"角色不存在", CLINewUser{Username: "x1", Roles: []string{"admin", "boss"}}, "bad_role",
			"角色 boss 不存在，可选：admin, finance, member, viewer, visitor"},
		{"成员不存在", CLINewUser{Username: "x1", Member: "路人"}, "bad_member", "成员 路人 不存在"},
		{"用户名格式", CLINewUser{Username: "a b"}, "bad_username", ""},
		{"重名", CLINewUser{Username: "TAKEN"}, "username_taken", "用户名已存在"},
		{"显示名太长", CLINewUser{Username: "x1", DisplayName: strings.Repeat("名", 33)}, "invalid_input", ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			wantErrMsg(t, e.svc.CLICheckNewUser(e.ctx, c.in), 400, c.code, c.msg)
			_, err := e.svc.CLICreateUser(e.ctx, c.in)
			wantErrMsg(t, err, 400, c.code, c.msg)
		})
	}
	for _, weak := range []struct{ password, reason string }{
		{"short", "至少"}, {"newbie-is-great-2026", "用户名"}, {"password1234", "容易被猜到"},
	} {
		_, err := e.svc.CLICreateUser(e.ctx, CLINewUser{Username: "newbie", Password: weak.password})
		wantErrMsg(t, err, 400, "weak_password", weak.reason)
		wantErrMsg(t, e.svc.CheckPasswordPolicy(weak.password, "newbie", "newbie"), 400, "weak_password", weak.reason)
	}
	if n := e.count(`SELECT COUNT(*) FROM users`); n != 1 {
		t.Fatalf("不应建账号: %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log`); n != 0 {
		t.Fatal("不应写审计")
	}
}

func TestCLIResetPassword(t *testing.T) {
	e := newEnv(t)
	u := e.makeUser("Walter", userOpts{roles: []string{"member"}})
	sess := e.session(u)
	for i := 0; i < 5; i++ {
		e.login("walter", "nope", "")
	}
	temp, err := e.svc.CLIResetPassword(e.ctx, " walter ")
	must(t, err)
	_, err = e.authenticate(sess.Token)
	wantErr(t, err, 401, "not_authenticated")
	login, err := e.login("walter", temp, "")
	must(t, err)
	if !login.Me.User.MustChangePassword {
		t.Fatal("重置后必须改密码")
	}
	e.expectCLIAudit("cli.password_reset", "Walter")

	_, err = e.svc.CLIResetPassword(e.ctx, "ghost")
	wantErrMsg(t, err, 404, "not_found", "账号 ghost 不存在")
}

func TestCLIResetTOTP(t *testing.T) {
	e := newEnv(t)
	u := e.makeUser("cashier", userOpts{roles: []string{"finance"}, totp: true})
	e.insertRecoveryCodes(u.ID)
	sess := e.session(u)
	must(t, e.svc.CLIResetTOTP(e.ctx, "cashier"))
	_, err := e.authenticate(sess.Token)
	wantErr(t, err, 401, "not_authenticated")
	if e.count(`SELECT COUNT(*) FROM users WHERE id = ? AND totp_secret_enc IS NULL`, u.ID) != 1 ||
		e.count(`SELECT COUNT(*) FROM user_recovery_codes WHERE user_id = ?`, u.ID) != 0 {
		t.Fatal("两步验证应清除")
	}
	e.expectCLIAudit("cli.totp_reset", "cashier")
	wantErr(t, e.svc.CLIResetTOTP(e.ctx, "ghost"), 404, "not_found")
}

func TestCLIUnlock(t *testing.T) {
	e := newEnv(t)
	u := e.makeUser("walter", userOpts{roles: []string{"member"}})
	for i := 0; i < 5; i++ {
		e.login("walter", "nope", "")
	}
	_, err := e.login("walter", testPassword, "")
	wantErr(t, err, 429, "too_many_attempts")
	must(t, e.svc.CLIUnlock(e.ctx, "WALTER"))
	e.expectCLIAudit("cli.user_unlocked", "walter")
	e.mustLogin(u)
	wantErrMsg(t, e.svc.CLIUnlock(e.ctx, "ghost"), 404, "not_found", "账号 ghost 不存在")
}

func TestCLIListUsers(t *testing.T) {
	e := newEnv(t)
	users, err := e.svc.CLIListUsers(e.ctx)
	must(t, err)
	if users == nil || len(users) != 0 {
		t.Fatalf("没有账号时应返回空切片: %#v", users)
	}
	e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	e.makeUser("walter", userOpts{roles: []string{"viewer", "member"}, inactive: true})
	e.makeUser("nobody", userOpts{})
	users, err = e.svc.CLIListUsers(e.ctx)
	must(t, err)
	got := fmt.Sprintf("%+v", users)
	want := "[{Username:boss DisplayName:boss IsActive:true TOTPEnabled:true Roles:[admin]} " +
		"{Username:walter DisplayName:walter IsActive:false TOTPEnabled:false Roles:[member viewer]} " +
		"{Username:nobody DisplayName:nobody IsActive:true TOTPEnabled:false Roles:[]}]"
	if got != want {
		t.Fatalf("列表:\n got %s\nwant %s", got, want)
	}
}

func TestPrune(t *testing.T) {
	e := newEnv(t)
	u := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	stale := e.session(u)
	_, err := e.conn.Exec(`INSERT INTO audit_log (action, created_at) VALUES ('auth.login_failed', ?), ('auth.login_failed', ?), ('auth.login', ?),
		('auth.login', ?)`, e.clock.Now().Add(-91*24*time.Hour).Unix(), e.clock.Now().Add(-89*24*time.Hour).Unix(),
		e.clock.Now().Add(-91*24*time.Hour).Unix(), e.clock.Now().Add(-120*24*time.Hour).Unix())
	must(t, err)
	e.loginFrom("1.1.1.1", "alice", "nope")
	staleDevice, err := e.svc.Devices.Remember(e.ctx, e.conn, u.ID, nil, nil, "", "")
	must(t, err)
	e.clock.Advance(31 * 24 * time.Hour)
	fresh := e.session(u)
	freshDevice, err := e.svc.Devices.Remember(e.ctx, e.conn, u.ID, nil, nil, "", "")
	must(t, err)
	e.loginFrom("1.1.1.1", "alice", "nope")
	e.clock.Advance(30 * 24 * time.Hour) // 第一个设备标记过了 60 天的有效期

	st, err := e.svc.Prune(e.ctx)
	must(t, err)
	// 61 天过去后：-89 天的那条登录失败审计也到了 150 天，一并删掉；auth.login 留 180 天：-120 天的（到了 181 天）删掉，
	// -91 天的不删。过期的旧会话在新建会话时就清掉了（新建时先清这个账号过期的），这里只剩一个。
	if st != (PruneStats{Sessions: 1, Devices: 1, LoginAttempts: 1, FailedLogins: 2, Logins: 1}) {
		t.Fatalf("清理结果: %+v", st)
	}
	if e.count(`SELECT COUNT(*) FROM sessions WHERE id IN (?, ?)`, stale.ID, fresh.ID) != 0 {
		t.Fatal("两个会话都过期了")
	}
	if d, _ := e.svc.Devices.Match(e.ctx, e.conn, u.ID, freshDevice); d == nil {
		t.Fatal("没过期的设备标记不删")
	}
	if d, _ := e.svc.Devices.Match(e.ctx, e.conn, u.ID, staleDevice); d != nil {
		t.Fatal("过期的设备标记应删")
	}
	if e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'auth.login'`) != 1 {
		t.Fatal("别的审计不删")
	}
	st, err = e.svc.Prune(e.ctx)
	must(t, err)
	if st != (PruneStats{}) {
		t.Fatalf("再清一次应什么都不删: %+v", st)
	}
}
