package iam

import (
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/auth"
)

// reload 用同一个会话令牌重新加载 Principal（模拟下一个请求）。
func (e *env) reload(token string) *Principal {
	e.t.Helper()
	p, err := e.authenticate(token)
	if err != nil {
		e.t.Fatalf("会话应仍然有效: %v", err)
	}
	return p
}

// sessionP 给账号开一个会话，返回令牌和 Principal。
func (e *env) sessionP(u *testUser) (string, *Principal) {
	e.t.Helper()
	sess := e.session(u)
	return sess.Token, e.reload(sess.Token)
}

// enroll 走一遍绑定流程，返回新密钥、恢复码和换发的会话令牌（确认绑定会作废这个账号的全部会话、换发一个新的）。
// 已经开了两步验证的（换绑）要带上现在的验证码或恢复码 code。
func (e *env) enroll(p *Principal, code string) (string, []string, string) {
	e.t.Helper()
	setup, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword, Code: code})
	if err != nil {
		e.t.Fatal(err)
	}
	// 发行方是团队名称；这些测试都没设过名称，是「组件管理平台」（按 UTF-8 转义）。
	if !strings.HasPrefix(setup.OTPAuthURI, "otpauth://totp/%E7%BB%84%E4%BB%B6%E7%AE%A1%E7%90%86%E5%B9%B3%E5%8F%B0:"+p.Username+
		"?secret="+setup.Secret) {
		e.t.Fatalf("otpauth 地址: %s", setup.OTPAuthURI)
	}
	if setup.ExpiresAt != e.clock.Now().Add(10*time.Minute).Unix() {
		e.t.Fatalf("待确认的密钥 10 分钟内有效: %d", setup.ExpiresAt)
	}
	res, err := e.svc.TOTPEnable(e.ctx, p, e.totp(setup.Secret, 0))
	if err != nil {
		e.t.Fatal(err)
	}
	if res.Me.CSRFToken != res.Session.CSRFToken {
		e.t.Fatal("换发的会话和返回的 CSRF 令牌应对得上")
	}
	return setup.Secret, res.Codes, res.Session.Token
}

// 移植自 test_initial_password_must_be_changed_first。
func TestInitialPasswordMustBeChangedFirst(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}, mustChange: true})
	res, p := e.mustLogin(alice)
	if !res.Me.User.MustChangePassword {
		t.Fatal("应提示必须改密码")
	}
	wantErr(t, p.Require("members.view"), 403, "password_change_required")

	changed, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword})
	must(t, err)
	if changed.Me.User.MustChangePassword || changed.Me.CSRFToken == p.CSRFToken || changed.Me.CSRFToken != changed.Session.CSRFToken {
		t.Fatalf("改密码后: %+v", changed.Me)
	}
	np := e.reload(changed.Session.Token)
	must(t, np.Require("members.view"))
	e.expectAudit("auth.password_changed", alice, "", "")

	var mustChange int
	var changedAt int64
	must(t, e.conn.QueryRow(`SELECT must_change_password, password_changed_at FROM users WHERE id = ?`, alice.ID).Scan(&mustChange, &changedAt))
	if mustChange != 0 || changedAt != e.clock.Now().Unix() {
		t.Fatal("应清除必须改密码的标记并记下时间")
	}
	// 新密码能登录，旧密码不行。
	if _, err := e.login("alice", goodNewPassword, ""); err != nil {
		t.Fatal(err)
	}
	_, err = e.login("alice", testPassword, "")
	wantErr(t, err, 401, "invalid_credentials")
}

// 移植自 test_password_policy。
func TestPasswordPolicyOnChange(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	_, p := e.sessionP(alice)
	for _, c := range []struct{ weak, reason string }{
		{"short", "至少"},
		{"alice-is-great-2026", "用户名"},
		{"password1234", "容易被猜到"},
		{"qwertyuiop123", "容易被猜到"},
		{testPassword, "相同"},
	} {
		_, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: c.weak})
		wantErrMsg(t, err, 400, "weak_password", c.reason)
	}
	if len(e.audits("auth.password_changed")) != 0 {
		t.Fatal("没改成不写审计")
	}
}

// 移植自 test_wrong_current_password_is_rejected_and_counted。
func TestWrongCurrentPasswordIsRejectedAndCounted(t *testing.T) {
	e := newEnv(t)
	_, p := e.sessionP(e.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	for i := 0; i < 5; i++ {
		_, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: "nope", NewPassword: goodNewPassword})
		wantErrMsg(t, err, 400, "invalid_password", "登录密码不正确")
	}
	// 重新验证单独计数（不算进登录的计数），5 次之后锁住重新验证。
	if n := e.reauthFailures("alice"); n != 5 || e.loginFailures("alice") != 0 {
		t.Fatalf("重新验证的失败 = %d, 登录的失败 = %d", n, e.loginFailures("alice"))
	}
	_, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword})
	wantErr(t, err, 429, "too_many_attempts")
}

// 移植自 test_password_change_signs_out_everywhere_else。
func TestPasswordChangeSignsOutEverywhereElse(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	other := e.session(alice)
	token, p := e.sessionP(alice)
	res, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword})
	must(t, err)
	for _, old := range []string{other.Token, token} {
		_, err := e.authenticate(old)
		wantErr(t, err, 401, "not_authenticated")
	}
	e.reload(res.Session.Token)
	if n := e.count(`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, alice.ID); n != 1 {
		t.Fatalf("应只剩新会话, got %d", n)
	}
}

// 校验当前密码期间，管理员重置了密码（会删掉全部会话）：这次改密码不能生效，也不能发新会话。
func TestPasswordChangeAbortsIfTheSessionWasRevokedMeanwhile(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	_, p := e.sessionP(alice)
	var before string
	must(t, e.conn.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, alice.ID).Scan(&before))
	e.hasher.onVerify = func() {
		e.hasher.onVerify = nil
		_, err := e.svc.Sessions.RevokeAll(e.ctx, e.conn, alice.ID)
		must(t, err)
	}
	_, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword})
	wantErrMsg(t, err, 401, "not_authenticated", "登录已过期")
	var after string
	must(t, e.conn.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, alice.ID).Scan(&after))
	if after != before || e.count(`SELECT COUNT(*) FROM sessions`) != 0 {
		t.Fatal("不应改密码、不应发会话")
	}
}

func TestChangePasswordInputLimits(t *testing.T) {
	e := newEnv(t)
	_, p := e.sessionP(e.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	_, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: "", NewPassword: goodNewPassword})
	wantErrMsg(t, err, 400, "invalid_input", "请输入当前密码")
	_, err = e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: strings.Repeat("x", 257)})
	wantErrMsg(t, err, 400, "invalid_input", "新密码不能超过 256 个字符")
	// 129–256 个字符：格式上接受，强度规则拒绝。
	_, err = e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: strings.Repeat("x", 129)})
	wantErrMsg(t, err, 400, "weak_password", "128")
}

// 移植自 test_logout_ends_the_session。
func TestLogoutEndsTheSession(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}, mustChange: true})
	token, p := e.sessionP(alice)
	other := e.session(alice)
	must(t, e.svc.Logout(e.ctx, p)) // 受限会话也能登出
	_, err := e.authenticate(token)
	wantErr(t, err, 401, "not_authenticated")
	e.reload(other.Token) // 只结束当前这一个
	e.expectAudit("auth.logout", alice, "", "")
}

// 移植自 test_list_and_revoke_own_sessions。
func TestListAndRevokeOwnSessions(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	other := e.session(alice)
	e.clock.Advance(time.Minute)
	token, p := e.sessionP(alice)
	e.session(e.makeUser("bob", userOpts{roles: []string{"viewer"}}))

	list, err := e.svc.ListSessions(e.ctx, p)
	must(t, err)
	if len(list) != 2 || !list[0].Current || list[1].Current || list[0].ID != p.SessionID || list[1].ID != other.ID {
		t.Fatalf("会话列表: %+v", list)
	}
	if list[0].IP != testIP || list[0].UserAgent != "test-agent" || list[0].CreatedAt != e.clock.Now().Unix() {
		t.Fatalf("会话字段: %+v", list[0])
	}
	if raw := string(mustJSON(t, list[0])); !strings.Contains(raw, `"current":true`) || strings.Contains(raw, "csrf") {
		t.Fatalf("JSON: %s", raw)
	}

	must(t, e.svc.RevokeOtherSessions(e.ctx, p))
	_, err = e.authenticate(other.Token)
	wantErr(t, err, 401, "not_authenticated")
	e.reload(token)
	e.expectAudit("auth.sessions_revoked", alice, "", `{"count":1}`)
	// 再退一次：没有别的会话可退，什么都没变，不写审计。
	must(t, e.svc.RevokeOtherSessions(e.ctx, p))
	if n := len(e.audits("auth.sessions_revoked")); n != 1 {
		t.Fatalf("没退掉会话也写了审计：%d 行", n)
	}
}

// 移植自 test_cannot_revoke_someone_elses_session。
func TestCannotRevokeSomeoneElsesSession(t *testing.T) {
	e := newEnv(t)
	bobSession := e.session(e.makeUser("bob", userOpts{roles: []string{"viewer"}}))
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	_, p := e.sessionP(alice)
	err := e.svc.RevokeSession(e.ctx, p, bobSession.ID)
	wantErrMsg(t, err, 404, "not_found", "会话不存在")
	e.reload(bobSession.Token)
	wantErr(t, e.svc.RevokeSession(e.ctx, p, 99999), 404, "not_found")

	mine := e.session(alice)
	must(t, e.svc.RevokeSession(e.ctx, p, mine.ID))
	_, err = e.authenticate(mine.Token)
	wantErr(t, err, 401, "not_authenticated")
	e.expectAudit("auth.session_revoked", alice, strconv.FormatInt(mine.ID, 10), "")
}

// 自己的会话管理要求完整会话。
func TestOwnSessionManagementNeedsAFullSession(t *testing.T) {
	e := newEnv(t)
	_, p := e.sessionP(e.makeUser("boss", userOpts{roles: []string{"admin"}}))
	_, err := e.svc.ListSessions(e.ctx, p)
	wantErr(t, err, 403, "totp_setup_required")
	wantErr(t, e.svc.RevokeOtherSessions(e.ctx, p), 403, "totp_setup_required")
	wantErr(t, e.svc.RevokeSession(e.ctx, p, p.SessionID), 403, "totp_setup_required")
}

// ---- 两步验证（移植自 test_totp.py）----

// 移植自 test_privileged_account_must_bind_before_doing_anything。
func TestPrivilegedAccountMustBindBeforeDoingAnything(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}})
	res, p := e.mustLogin(boss)
	if !res.Me.User.TOTPRequired || res.Me.User.TOTPEnabled {
		t.Fatalf("me: %+v", res.Me.User)
	}
	wantErr(t, p.Require("admin.users"), 403, "totp_setup_required")
	if len(e.audits("auth.totp_enabled")) != 0 {
		t.Fatal("还没绑定")
	}

	secret, codes, token := e.enroll(p, "")
	if len(codes) != 10 {
		t.Fatalf("恢复码 %d 个", len(codes))
	}
	seen := map[string]bool{}
	for _, c := range codes {
		seen[c] = true
	}
	if len(seen) != 10 {
		t.Fatal("恢复码应互不相同")
	}
	// 绑定后换发了会话令牌：登录时那个令牌作废了（会话从受限升到完整，旧令牌不能跟着升级）。
	if _, err := e.authenticate(res.Session.Token); err == nil {
		t.Fatal("绑定之后旧的会话令牌应作废")
	}
	np := e.reload(token)
	if !np.TOTPEnabled {
		t.Fatal("应已开启")
	}
	must(t, np.Require("admin.users"))
	e.expectAudit("auth.totp_enabled", boss, "", `{"rebind":false}`)
	// 确认绑定用的验证码不能紧接着拿去登录（是刚用过的那一组：不接受、不计失败）。
	_, err := e.login("boss", testPassword, e.totp(secret, 0))
	wantErr(t, err, 400, "totp_code_reused")
	if _, err := e.login("boss", testPassword, e.totp(secret, 1)); err != nil {
		t.Fatal(err)
	}
}

// 绑定（setup）本身不写审计，也不影响已有的两步验证。
func TestSetupAloneChangesNothing(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, p := e.sessionP(boss)
	_, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 0)})
	must(t, err)
	if n := e.count(`SELECT COUNT(*) FROM audit_log`); n != 0 {
		t.Fatalf("setup 不写审计, got %d", n)
	}
	if _, err := e.login("boss", testPassword, e.totp(boss.TOTPSecret, 1)); err != nil {
		t.Fatalf("确认之前旧密钥照常有效: %v", err)
	}
}

// 移植自 test_enrollment_needs_the_password。
func TestEnrollmentNeedsThePassword(t *testing.T) {
	e := newEnv(t)
	_, p := e.sessionP(e.makeUser("boss", userOpts{roles: []string{"admin"}}))
	_, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: "wrong"})
	wantErrMsg(t, err, 400, "invalid_password", "登录密码不正确")
	if e.reauthFailures("boss") != 1 {
		t.Fatal("应计失败")
	}
	_, err = e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{})
	wantErr(t, err, 400, "invalid_input")
}

func TestEnrollmentNeedsThePasswordChangedFirst(t *testing.T) {
	e := newEnv(t)
	_, p := e.sessionP(e.makeUser("boss", userOpts{roles: []string{"admin"}, mustChange: true}))
	_, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword})
	wantErr(t, err, 403, "password_change_required")
	_, err = e.svc.TOTPEnable(e.ctx, p, "123456")
	wantErr(t, err, 403, "password_change_required")
}

// 移植自 test_enable_rejects_a_wrong_code；另外：没开始绑定时提示先生成二维码。
// F4：确认时输错的验证码计入重新验证的失败次数（不计的话，拿到会话的人能穷举）。
func TestEnableRejectsAWrongCode(t *testing.T) {
	e := newEnv(t)
	_, p := e.sessionP(e.makeUser("boss", userOpts{roles: []string{"admin"}}))
	_, err := e.svc.TOTPEnable(e.ctx, p, "123456")
	wantErrMsg(t, err, 400, "totp_not_started", "请先生成二维码")

	setup, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword})
	must(t, err)
	for i := 0; i < 4; i++ {
		_, err = e.svc.TOTPEnable(e.ctx, p, e.wrongTOTP(setup.Secret))
		wantErrMsg(t, err, 400, "invalid_totp", "验证码不正确")
	}
	if e.reauthFailures("boss") != 4 || e.loginFailures("boss") != 0 {
		t.Fatalf("确认绑定时的错误验证码计入重新验证：%d / %d", e.reauthFailures("boss"), e.loginFailures("boss"))
	}
	if _, err := e.svc.TOTPEnable(e.ctx, p, e.totp(setup.Secret, 0)); err != nil {
		t.Fatal(err)
	}
	// 确认之后旧会话作废（换发了新的）。
	_, err = e.svc.TOTPEnable(e.ctx, p, e.totp(setup.Secret, 1))
	wantErr(t, err, 401, "not_authenticated")
}

// F4：确认码错 5 次之后锁住，正确的码也不收；拿到会话的人没法穷举。
func TestEnableLocksAfterFiveWrongCodes(t *testing.T) {
	e := newEnv(t)
	_, p := e.sessionP(e.makeUser("boss", userOpts{roles: []string{"admin"}}))
	setup, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword})
	must(t, err)
	for i := 0; i < 5; i++ {
		_, err = e.svc.TOTPEnable(e.ctx, p, e.wrongTOTP(setup.Secret))
		wantErr(t, err, 400, "invalid_totp")
	}
	_, err = e.svc.TOTPEnable(e.ctx, p, e.totp(setup.Secret, 0))
	wantErrMsg(t, err, 429, "too_many_attempts", "请 15 分钟后再试")
	if r := e.lastAudit("auth.reauth_locked"); r.Target.String != "boss" || r.UserID.Int64 != p.UserID {
		t.Fatalf("重新验证被锁应写审计: %+v", r)
	}
	if pending := e.count(`SELECT COUNT(*) FROM users WHERE totp_secret_enc IS NOT NULL`); pending != 0 {
		t.Fatal("不应绑定上")
	}
}

// F4：待确认的密钥 10 分钟后作废，并且只能在发起绑定的那个会话里确认。
func TestPendingSecretExpiresAndIsBoundToItsSession(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}})
	_, p := e.sessionP(boss)
	_, other := e.sessionP(boss)
	setup, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword})
	must(t, err)
	_, err = e.svc.TOTPEnable(e.ctx, other, e.totp(setup.Secret, 0))
	wantErr(t, err, 400, "totp_not_started")
	e.clock.Advance(10*time.Minute + time.Second)
	_, err = e.svc.TOTPEnable(e.ctx, p, e.totp(setup.Secret, 0))
	wantErr(t, err, 400, "totp_not_started")
	if e.reauthFailures("boss") != 0 {
		t.Fatal("没有可确认的密钥不算失败")
	}
}

// 移植自 test_enabling_signs_out_other_sessions。
func TestEnablingSignsOutOtherSessions(t *testing.T) {
	e := newEnv(t)
	user := e.makeUser("member1", userOpts{roles: []string{"member"}})
	other := e.session(user)
	token, p := e.sessionP(user)
	_, _, fresh := e.enroll(p, "")
	for _, old := range []string{other.Token, token} {
		_, err := e.authenticate(old)
		wantErr(t, err, 401, "not_authenticated")
	}
	e.reload(fresh)
}

// 移植自 test_optional_for_non_privileged_accounts。
func TestOptionalForNonPrivilegedAccounts(t *testing.T) {
	e := newEnv(t)
	user := e.makeUser("member1", userOpts{roles: []string{"member"}, member: memberSM})
	res, p := e.mustLogin(user)
	if res.Me.User.TOTPRequired {
		t.Fatal("成员角色两步验证可选")
	}
	must(t, p.RequireScope("balance.view"))

	secret, _, token := e.enroll(p, "")
	p = e.reload(token)
	err := e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.wrongTOTP(secret)})
	wantErrMsg(t, err, 400, "invalid_totp", "验证码不正确")
	if e.reauthFailures("member1") != 1 {
		t.Fatal("关闭时验证码错误应计失败")
	}
	must(t, e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(secret, 1)}))
	me, err := e.svc.Me(e.ctx, e.reload(token))
	must(t, err)
	if me.User.TOTPEnabled {
		t.Fatal("应已关闭")
	}
	e.expectAudit("auth.totp_disabled", user, "", "")
	if n := e.count(`SELECT COUNT(*) FROM user_recovery_codes WHERE user_id = ?`, user.ID); n != 0 {
		t.Fatal("关闭后恢复码应删除")
	}
	var last any
	must(t, e.conn.QueryRow(`SELECT totp_last_step FROM users WHERE id = ?`, user.ID).Scan(&last))
	if last != nil {
		t.Fatal("上次时间步应清空")
	}
	// 关掉以后登录不再要验证码。
	if _, err := e.login("member1", testPassword, ""); err != nil {
		t.Fatal(err)
	}
	// 再关一次：还没开启。
	wantErr(t, e.svc.TOTPDisable(e.ctx, e.reload(token), SecondFactorInput{Password: testPassword, Code: "123456"}),
		400, "totp_not_enabled")
}

// 移植自 test_privileged_accounts_cannot_switch_it_off。
func TestPrivilegedAccountsCannotSwitchItOff(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, p := e.sessionP(boss)
	err := e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 1)})
	// 以前的代号是 totp_required，和登录时"请输入两步验证码"一个代号两种意思。
	wantErrMsg(t, err, 400, "totp_mandatory", "此账号必须启用双因素身份认证")
}

// 移植自 test_rebinding_replaces_the_secret。
func TestRebindingReplacesTheSecret(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, p := e.sessionP(boss)
	newSecret, _, _ := e.enroll(p, e.totp(boss.TOTPSecret, 0))
	if newSecret == boss.TOTPSecret {
		t.Fatal("应换新密钥")
	}
	e.expectAudit("auth.totp_enabled", boss, "", `{"rebind":true}`)
	_, err := e.login("boss", testPassword, e.totp(boss.TOTPSecret, 1))
	wantErr(t, err, 401, "invalid_totp")
	if _, err := e.login("boss", testPassword, e.totp(newSecret, 1)); err != nil {
		t.Fatal(err)
	}
}

// 移植自 test_regenerating_recovery_codes_invalidates_old_ones。
func TestRegeneratingRecoveryCodesInvalidatesOldOnes(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}})
	_, p := e.sessionP(boss)
	secret, old, token := e.enroll(p, "")
	p = e.reload(token)
	res, err := e.svc.RegenerateRecoveryCodes(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(secret, 1)})
	must(t, err)
	e.expectAudit("auth.recovery_codes_regenerated", boss, "", "")
	_, err = e.login("boss", testPassword, old[0])
	wantErr(t, err, 401, "invalid_recovery_code")
	if _, err := e.login("boss", testPassword, res.Codes[0]); err != nil {
		t.Fatal(err)
	}
	if raw := string(mustJSON(t, res)); !strings.HasPrefix(raw, `{"recovery_codes":["`) {
		t.Fatalf("JSON: %s", raw)
	}
	// 用恢复码做重新验证也可以。
	p = e.reload(token)
	again, err := e.svc.RegenerateRecoveryCodes(e.ctx, p, SecondFactorInput{Password: testPassword, Code: res.Codes[1]})
	must(t, err)
	if len(again.Codes) != 10 || again.Codes[0] == res.Codes[0] {
		t.Fatal("应换发一套新的")
	}
}

func TestRegenerateNeedsTOTPEnabled(t *testing.T) {
	e := newEnv(t)
	_, p := e.sessionP(e.makeUser("member1", userOpts{roles: []string{"member"}}))
	_, err := e.svc.RegenerateRecoveryCodes(e.ctx, p, SecondFactorInput{Password: testPassword, Code: "123456"})
	wantErrMsg(t, err, 400, "totp_not_enabled", "尚未启用双因素身份认证")
	_, err = e.svc.RegenerateRecoveryCodes(e.ctx, p, SecondFactorInput{Password: testPassword})
	wantErr(t, err, 400, "invalid_input")
}

// 移植自 test_secrets_are_encrypted_at_rest。
func TestSecretsAreEncryptedAtRest(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}})
	_, p := e.sessionP(boss)
	secret, codes, _ := e.enroll(p, "")
	var stored string
	must(t, e.conn.QueryRow(`SELECT totp_secret_enc FROM users WHERE id = ?`, boss.ID).Scan(&stored))
	if !strings.HasPrefix(stored, "v1:") || strings.Contains(stored, secret) {
		t.Fatalf("密钥应加密保存: %s", stored)
	}
	plain, err := e.box.DecryptString(stored, auth.TOTPSecretPurpose)
	if err != nil || plain != secret {
		t.Fatal("应能用服务器密钥解开")
	}
	hashes, err := queryStrings(e.ctx, e.conn, `SELECT code_hash FROM user_recovery_codes`)
	must(t, err)
	for _, c := range codes {
		for _, h := range hashes {
			if strings.Contains(h, strings.ReplaceAll(c, "-", "")) {
				t.Fatal("恢复码不应明文保存")
			}
		}
	}
}

// 移植自 test_wrong_codes_on_sensitive_endpoints_count_toward_lockout。
func TestWrongCodesOnSensitiveEndpointsCountTowardLockout(t *testing.T) {
	e := newEnv(t)
	user := e.makeUser("member1", userOpts{roles: []string{"member"}, totp: true})
	_, p := e.sessionP(user)
	wrong := e.wrongTOTP(user.TOTPSecret)
	for i := 0; i < 5; i++ {
		_, err := e.svc.RegenerateRecoveryCodes(e.ctx, p, SecondFactorInput{Password: testPassword, Code: wrong})
		wantErr(t, err, 400, "invalid_totp")
	}
	err := e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(user.TOTPSecret, 1)})
	wantErr(t, err, 429, "too_many_attempts")
}

// 关闭和重新生成要求完整会话。
func TestDisableAndRegenerateNeedAFullSession(t *testing.T) {
	e := newEnv(t)
	_, p := e.sessionP(e.makeUser("member1", userOpts{roles: []string{"member"}, totp: true, mustChange: true}))
	wantErr(t, e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: testPassword, Code: "123456"}), 403, "password_change_required")
	_, err := e.svc.RegenerateRecoveryCodes(e.ctx, p, SecondFactorInput{Password: testPassword, Code: "123456"})
	wantErr(t, err, 403, "password_change_required")
}

// F6：已经开了两步验证的账号换绑，要先拿出现在的验证码或恢复码；没开过的照旧只要密码。
func TestRebindNeedsTheCurrentSecondFactor(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, p := e.sessionP(boss)
	_, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword})
	wantErrMsg(t, err, 400, "second_factor_required", "动态验证码或恢复码")
	if e.reauthFailures("boss") != 0 {
		t.Fatal("没带验证码不算一次失败的验证")
	}
	_, err = e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword, Code: e.wrongTOTP(boss.TOTPSecret)})
	wantErr(t, err, 400, "invalid_totp")
	_, err = e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: "nope", Code: e.totp(boss.TOTPSecret, 0)})
	wantErr(t, err, 400, "invalid_password")
	if e.reauthFailures("boss") != 2 || e.count(`SELECT COUNT(*) FROM users WHERE totp_pending_secret_enc IS NOT NULL`) != 0 {
		t.Fatal("验证码错、密码错都计失败，也不留待绑定的密钥")
	}
	// 用恢复码也行（用掉那一个）。
	codes := e.insertRecoveryCodes(boss.ID)
	_, err = e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword, Code: codes[0]})
	must(t, err)
	if n := e.count(`SELECT COUNT(*) FROM user_recovery_codes WHERE used_at IS NOT NULL`); n != 1 {
		t.Fatalf("用掉的恢复码 = %d", n)
	}
	// 没开过两步验证的：只要密码（带了验证码也不看）。
	member := e.makeUser("member1", userOpts{roles: []string{"member"}})
	_, mp := e.sessionP(member)
	_, err = e.svc.TOTPSetup(e.ctx, mp, TOTPSetupInput{Password: testPassword})
	must(t, err)
}

// reauthCase 是要重新验证密码的一个接口。
type reauthCase struct {
	name string
	call func(e *env, p *Principal, password string) error
	user userOpts
}

var reauthCases = []reauthCase{
	{"改密码", func(e *env, p *Principal, pw string) error {
		_, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: pw, NewPassword: goodNewPassword})
		return err
	}, userOpts{roles: []string{"member"}}},
	{"开始绑定两步验证", func(e *env, p *Principal, pw string) error {
		_, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: pw})
		return err
	}, userOpts{roles: []string{"member"}}},
	{"关闭两步验证", func(e *env, p *Principal, pw string) error {
		return e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: pw, Code: "123456"})
	}, userOpts{roles: []string{"member"}, totp: true}},
	{"重新生成恢复码", func(e *env, p *Principal, pw string) error {
		_, err := e.svc.RegenerateRecoveryCodes(e.ctx, p, SecondFactorInput{Password: pw, Code: "123456"})
		return err
	}, userOpts{roles: []string{"member"}, totp: true}},
	{"身份确认", func(e *env, p *Principal, pw string) error {
		_, err := e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: pw, Code: "123456"})
		return err
	}, userOpts{roles: []string{"member"}, totp: true}},
}

// F5 / M2：重新验证密码的四个接口，并发的一批请求里能被校验的不超过同一个账号的哈希闸门（2 个；以前全都会被校验，
// 拿到会话的人一次就能试几十个密码；7fb6b4a 之后是限次的 5 个），其余直接 503 busy、不算哈希、不计失败。
// （期望从"校验 5 个、其余 429"改成"校验 2 个、其余 503"：重新验证接进了和登录同一把按账号的闸门。）
func TestReauthCannotBeRacedPastTheLimit(t *testing.T) {
	for _, c := range reauthCases {
		t.Run(c.name, func(t *testing.T) {
			e := newEnv(t)
			u := e.makeUser("victim", c.user)
			_, p := e.sessionP(u)
			g := newGate(40)
			e.hasher.onVerify = g.hook
			const n = 40
			errs, hashed := runConcurrently(t, g, n, func(i int) error {
				pw := "guess-" + strconv.Itoa(i)
				if i == n-1 {
					pw = testPassword
				}
				return c.call(e, p, pw)
			})
			if hashed != auth.MaxHashesPerAccount {
				t.Fatalf("校验了 %d 个密码, want %d", hashed, auth.MaxHashesPerAccount)
			}
			busy := 0
			for _, err := range errs {
				if ae, ok := apperrAs(err); ok && ae == "busy" {
					busy++
				}
			}
			if busy != n-auth.MaxHashesPerAccount {
				t.Fatalf("正忙 = %d, want %d", busy, n-auth.MaxHashesPerAccount)
			}
			if f := e.reauthFailures("victim"); f > auth.MaxHashesPerAccount {
				t.Fatalf("记下的失败 %d 个", f)
			}
		})
	}
}

func apperrAs(err error) (string, bool) {
	var re *RetryError
	if errors.As(err, &re) {
		return re.app.Code, true
	}
	return "", false
}

// F1：门外的人把用户名锁住，已登录的人照样能重新验证（改密码等）；重新验证自己失败太多也会被锁。
func TestReauthIsNotLockedByStrangers(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"member"}})
	_, p := e.sessionP(alice)
	for i := 0; i < 5; i++ {
		e.loginFrom("203.0.113.9", "alice", "nope")
	}
	if e.blocked("alice", "198.51.100.1") == nil {
		t.Fatal("陌生设备登录应被锁")
	}
	_, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword})
	must(t, err)
}
