package iam

import (
	"strings"
	"testing"
	"time"
)

// 走一遍会产生各种秘密（密码、临时密码、会话令牌、CSRF 令牌、两步验证密钥、恢复码）的流程，
// 然后确认它们一个也没有出现在审计表、登录记录表和返回的错误信息里。
func TestSecretsNeverReachTheAuditLogOrErrors(t *testing.T) {
	e := newEnv(t)
	var secrets []string
	var errs []error
	keep := func(s ...string) { secrets = append(secrets, s...) }
	fail := func(err error) {
		t.Helper()
		if err == nil {
			t.Fatal("应失败")
		}
		errs = append(errs, err)
	}

	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	keep(testPassword, boss.TOTPSecret)
	res, admin := e.mustLogin(boss)
	keep(res.Session.Token, res.Session.CSRFToken)
	// 身份确认：密码错、动态验证码错、都对。
	_, err := e.svc.StepUp(e.ctx, admin, SecondFactorInput{Password: "Wrong-Step-Up-Pass-9", Code: e.totp(boss.TOTPSecret, 1)})
	fail(err)
	keep("Wrong-Step-Up-Pass-9")
	_, err = e.svc.StepUp(e.ctx, admin, SecondFactorInput{Password: testPassword, Code: "zzzzz-yyyyy"})
	fail(err)
	keep("zzzzz-yyyyy")
	up, err := e.svc.StepUp(e.ctx, admin, SecondFactorInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 1)})
	must(t, err)
	keep(up.Session.Token, up.Session.CSRFToken)
	admin = e.reload(up.Session.Token)

	created, err := e.svc.CreateUser(e.ctx, admin, CreateUserInput{Username: "walter", DisplayName: "小明", RoleIDs: []int64{e.roleID("member")}})
	must(t, err)
	keep(created.TempPassword)

	_, err = e.login("walter", "WrongPassword-123!", "")
	fail(err)
	keep("WrongPassword-123!")
	// 把密码填进了用户名框（H1）：不合用户名格式的输入不原样写进审计和登录记录。
	_, err = e.login("My Secret Passw0rd!", "whatever", "")
	fail(err)
	keep("My Secret Passw0rd!", "my secret passw0rd!")
	login, err := e.login("walter", created.TempPassword, "")
	must(t, err)
	keep(login.Session.Token, login.Session.CSRFToken)
	p := e.reload(login.Session.Token)
	_, err = e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: "Not-The-Password-7", NewPassword: goodNewPassword})
	fail(err)
	keep("Not-The-Password-7")
	_, err = e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: created.TempPassword, NewPassword: "walter-weak"})
	fail(err)
	keep("walter-weak")
	changed, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: created.TempPassword, NewPassword: goodNewPassword})
	must(t, err)
	keep(goodNewPassword, changed.Session.Token, changed.Session.CSRFToken)

	p = e.reload(changed.Session.Token)
	_, err = e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: "Bad-Setup-Password-1"})
	fail(err)
	keep("Bad-Setup-Password-1")
	setup, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: goodNewPassword})
	must(t, err)
	keep(setup.Secret)
	codes, err := e.svc.TOTPEnable(e.ctx, p, e.totp(setup.Secret, 0))
	must(t, err)
	keep(codes.Codes...)
	keep(codes.Session.Token, codes.Session.CSRFToken)
	e.clock.Advance(time.Minute)
	p = e.reload(codes.Session.Token)
	_, err = e.svc.RegenerateRecoveryCodes(e.ctx, p, SecondFactorInput{Password: goodNewPassword, Code: "zzzzz-zzzzz"})
	fail(err)
	regenerated, err := e.svc.RegenerateRecoveryCodes(e.ctx, p, SecondFactorInput{Password: goodNewPassword, Code: codes.Codes[0]})
	must(t, err)
	keep(regenerated.Codes...)
	_, err = e.login("walter", goodNewPassword, codes.Codes[1])
	fail(err) // 旧恢复码已作废
	if _, err := e.login("walter", goodNewPassword, regenerated.Codes[0]); err != nil {
		t.Fatal(err)
	}

	reset, err := e.svc.ResetPassword(e.ctx, admin, created.User.ID)
	must(t, err)
	keep(reset.TempPassword)
	cliTemp, err := e.svc.CLIResetPassword(e.ctx, "walter")
	must(t, err)
	keep(cliTemp)
	_, err = e.svc.CLICreateUser(e.ctx, CLINewUser{Username: "ops", Roles: []string{"admin"}, Password: "Cli-Given-Passw0rd-Strong"})
	must(t, err)
	keep("Cli-Given-Passw0rd-Strong")
	fail(e.logoutThenChangePassword(admin))

	// 恢复码去掉短横线后的样子也查。
	for _, s := range append([]string(nil), secrets...) {
		if strings.Contains(s, "-") && len(s) == 11 {
			keep(strings.ReplaceAll(s, "-", ""))
		}
	}

	dump := func(query string) string {
		rows, err := queryStrings(e.ctx, e.conn, query)
		must(t, err)
		return strings.Join(rows, "\n")
	}
	auditText := dump(`SELECT COALESCE(username, '') || '|' || action || '|' || COALESCE(target, '') || '|' ||
		COALESCE(detail, '') || '|' || COALESCE(ip, '') FROM audit_log`)
	attempts := dump(`SELECT scope || '|' || user_key || '|' || ip || '|' || COALESCE(device, '') FROM login_attempts`)
	if !strings.Contains(auditText, "auth.login_failed") || !strings.Contains(auditText, "admin.password_reset") ||
		!strings.Contains(auditText, "|auth.reauth_failed|") || !strings.Contains(auditText, "|auth.reauth|") ||
		!strings.Contains(auditText, "|auth.login_failed|~") {
		t.Fatalf("场景没跑全:\n%s", auditText)
	}
	for _, s := range secrets {
		if s == "" {
			t.Fatal("空的秘密")
		}
		if strings.Contains(auditText, s) {
			t.Fatalf("审计表里出现了秘密 %q", s)
		}
		if strings.Contains(attempts, s) {
			t.Fatalf("登录记录里出现了秘密 %q", s)
		}
		for _, err := range errs {
			if strings.Contains(err.Error(), s) {
				t.Fatalf("错误信息里出现了秘密 %q: %v", s, err)
			}
		}
	}
}

// logoutThenChangePassword 登出后再用同一个 Principal 改密码，返回那个错误（错误信息里也不该有令牌）。
func (e *env) logoutThenChangePassword(p *Principal) error {
	if err := e.svc.Logout(e.ctx, p); err != nil {
		return err
	}
	_, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword + "x"})
	return err
}
