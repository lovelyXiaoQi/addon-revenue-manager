package iam

import (
	"strings"
	"testing"
	"time"

	"arris/internal/auth"
)

// 本文件是安全复查第二轮 F2、H5、H9 和评审 L4 在 iam 这一层的回归测试。

// F2：拿着别人的会话、知道密码的人反复试第二因素：以前每输错 4 次动态验证码就"改一次密码（新密码填成当前的）"，
// 校验当前密码通过就把计数清零，复查时 14 次输错没有一次被锁。现在新密码在验证之前就被拒（不碰计数），
// 第二因素单独计数，第 5 次输错之后锁住，每次输错都写审计。
func TestSamePasswordNoLongerResetsTheSecondFactorCounter(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"member"}, totp: true})
	_, p := e.sessionP(alice)
	wrong := e.wrongTOTP(alice.TOTPSecret)
	guesses := 0
	for round := 0; round < 3; round++ {
		for k := 0; k < 4 && guesses < 5; k++ {
			guesses++
			err := e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: testPassword, Code: wrong})
			wantErr(t, err, 400, "invalid_totp")
		}
		_, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: testPassword,
			Code: e.totp(alice.TOTPSecret, 0)})
		wantErrMsg(t, err, 400, "weak_password", "相同")
	}
	err := e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(alice.TOTPSecret, 0)})
	wantErr(t, err, 429, "too_many_attempts")
	if rows := e.audits("auth.reauth_failed"); len(rows) != 5 || rows[0].Detail.String != `{"op":"totp_disable","reason":"totp"}` {
		t.Fatalf("每次输错写审计：%d 行 %+v", len(rows), rows)
	}
	if r := e.lastAudit("auth.factor_locked"); r.Target.String != "alice" {
		t.Fatalf("第二因素被锁写审计：%+v", r)
	}
	// 密码那一路没受影响（第二因素错的时候密码是对的，不算密码输错）。
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE scope = 'reauth' AND outcome = 0`); n != 0 {
		t.Fatalf("密码的失败 %d 次", n)
	}
}

// F2：启用了双因素身份认证的账号改密码也要动态验证码或恢复码。没带：400 second_factor_required（不算一次验证）；
// 错了：计第二因素的失败、密码不变；对了：改成。
func TestChangingPasswordNeedsTheSecondFactorWhenEnabled(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"member"}, totp: true})
	_, p := e.sessionP(alice)
	change := func(code string) error {
		_, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword, Code: code})
		return err
	}
	wantErrMsg(t, change(""), 400, "second_factor_required", "动态验证码或恢复码")
	if e.reauthFailures("alice") != 0 {
		t.Fatal("没带动态验证码不算一次验证")
	}
	v0, _, h0 := e.hasher.counts()
	wantErr(t, change(e.wrongTOTP(alice.TOTPSecret)), 400, "invalid_totp")
	if e.count(`SELECT COUNT(*) FROM login_attempts WHERE scope = 'factor' AND outcome = 0`) != 1 ||
		e.count(`SELECT COUNT(*) FROM login_attempts WHERE scope = 'reauth'`) != 0 {
		t.Fatal("计第二因素的失败；密码的名额撤销（不算失败也不算成功）")
	}
	if v, _, h := e.hasher.counts(); v != v0+1 || h != h0+1 {
		t.Fatalf("校验一次当前密码、算一次新密码的哈希：%d %d", v-v0, h-h0)
	}
	if _, err := e.login("alice", testPassword, e.totp(alice.TOTPSecret, 1)); err != nil {
		t.Fatalf("密码没变：%v", err)
	}
	e.clock.Advance(time.Minute)
	must(t, change(e.totp(alice.TOTPSecret, 0)))
	if _, err := e.login("alice", goodNewPassword, e.totp(alice.TOTPSecret, 1)); err != nil {
		t.Fatalf("新密码：%v", err)
	}
	// 恢复码也行。
	codes := e.insertRecoveryCodes(alice.ID)
	bob := e.makeUser("bob", userOpts{roles: []string{"member"}, totp: true})
	_, bp := e.sessionP(bob)
	bobCodes := e.insertRecoveryCodes(bob.ID)
	_, err := e.svc.ChangePassword(e.ctx, bp, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword, Code: codes[0]})
	wantErr(t, err, 400, "invalid_recovery_code")
	_, err = e.svc.ChangePassword(e.ctx, bp, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword, Code: bobCodes[0]})
	must(t, err)
	// 没启用的账号照旧只要当前密码。
	carol := e.makeUser("carol", userOpts{roles: []string{"member"}})
	_, cp := e.sessionP(carol)
	_, err = e.svc.ChangePassword(e.ctx, cp, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword})
	must(t, err)
}

// F2：密码对了、第二因素错了，不清密码的计数（以前密码对了就记成功、清零）；密码的计数只被真的做成的操作清零。
func TestPasswordCounterIsOnlyClearedByACompletedOperation(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"member"}, totp: true})
	_, p := e.sessionP(alice)
	for i := 0; i < 4; i++ {
		err := e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: "nope", Code: "123456"})
		wantErr(t, err, 400, "invalid_password")
	}
	err := e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.wrongTOTP(alice.TOTPSecret)})
	wantErr(t, err, 400, "invalid_totp")
	err = e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: "nope", Code: "123456"})
	wantErr(t, err, 400, "invalid_password")
	err = e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(alice.TOTPSecret, 0)})
	wantErr(t, err, 429, "too_many_attempts")
	if rows := e.audits("auth.reauth_failed"); len(rows) != 6 || !strings.Contains(rows[0].Detail.String, `"reason":"password"`) {
		t.Fatalf("密码输错也写审计：%+v", rows)
	}
}

// L4：改密码、设置双因素身份认证换发的会话沿用旧会话的绝对过期时间（以前从头算 12 小时，能靠反复改密码一直续下去）。
func TestReissuedSessionsKeepTheOldExpiry(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"member"}})
	sess := e.session(alice)
	expires := sess.ExpiresAt
	e.clock.Advance(90 * time.Minute) // 空闲超时 2 小时：中间用一次
	e.reload(sess.Token)
	e.clock.Advance(90 * time.Minute)
	p := e.reload(sess.Token)
	changed, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword})
	must(t, err)
	if changed.Session.ExpiresAt != expires {
		t.Fatalf("改密码换发的会话 %d, want %d", changed.Session.ExpiresAt, expires)
	}
	e.clock.Advance(time.Hour)
	p = e.reload(changed.Session.Token)
	setup, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: goodNewPassword})
	must(t, err)
	enabled, err := e.svc.TOTPEnable(e.ctx, p, e.totp(setup.Secret, 0))
	must(t, err)
	if enabled.Session.ExpiresAt != expires {
		t.Fatalf("设置双因素身份认证换发的会话 %d, want %d", enabled.Session.ExpiresAt, expires)
	}
}

// highRisk 是一个高危的管理操作：没确认身份时应回答 reauth_required、什么都不改。
type highRisk struct {
	name string
	do   func(e *env, p *Principal, target *testUser, role int64) error
}

var highRiskOps = []highRisk{
	{"新建带权限的账号", func(e *env, p *Principal, _ *testUser, _ int64) error {
		_, err := e.svc.CreateUser(e.ctx, p, CreateUserInput{Username: "eve", DisplayName: "eve", RoleIDs: []int64{e.roleID("admin")}})
		return err
	}},
	{"改账号的角色", func(e *env, p *Principal, u *testUser, _ int64) error {
		_, err := e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{RoleIDs: &[]int64{e.roleID("admin")}})
		return err
	}},
	{"改账号的单独写法", func(e *env, p *Principal, u *testUser, _ int64) error {
		_, err := e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{Nodes: &[]string{"payments.manage"}})
		return err
	}},
	{"停用账号", func(e *env, p *Principal, u *testUser, _ int64) error {
		_, err := e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{IsActive: ptr(false)})
		return err
	}},
	{"重置密码", func(e *env, p *Principal, u *testUser, _ int64) error {
		_, err := e.svc.ResetPassword(e.ctx, p, u.ID)
		return err
	}},
	{"重置双因素身份认证", func(e *env, p *Principal, u *testUser, _ int64) error {
		return e.svc.ResetTOTP(e.ctx, p, u.ID)
	}},
	{"强制退出", func(e *env, p *Principal, u *testUser, _ int64) error {
		return e.svc.RevokeUserSessions(e.ctx, p, u.ID)
	}},
	{"改角色的权限", func(e *env, p *Principal, _ *testUser, role int64) error {
		_, err := e.svc.UpdateRole(e.ctx, p, role, UpdateRoleInput{Nodes: &[]string{"members.*"}})
		return err
	}},
	{"删掉有人持有的角色", func(e *env, p *Principal, _ *testUser, role int64) error {
		return e.svc.DeleteRole(e.ctx, p, role)
	}},
	{"解除登录锁定", func(e *env, p *Principal, u *testUser, _ int64) error {
		return e.svc.UnlockUser(e.ctx, p, u.ID)
	}},
}

// H5：偷到一个管理员会话的人（不知道密码和动态验证码）做不了高危的管理操作：每一种都回答 403 reauth_required，
// 什么都不改、不写审计；确认身份之后同样的请求能做。修之前只要有会话就行。
func TestHighRiskAdminOperationsNeedARecentStepUp(t *testing.T) {
	for _, op := range highRiskOps {
		t.Run(op.name, func(t *testing.T) {
			e := newEnv(t)
			boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
			role := e.makeRole("ops", "members.view")
			target := e.makeUser("carol", userOpts{roles: []string{"ops"}, totp: true})
			e.session(target)
			token, p := e.sessionP(boss) // 登录了、没确认身份
			before := e.count(`SELECT COUNT(*) FROM audit_log`)
			v0, _, h0 := e.hasher.counts()
			wantErrMsg(t, op.do(e, p, target, role), 403, "reauth_required", "身份确认")
			if n := e.count(`SELECT COUNT(*) FROM audit_log`); n != before {
				t.Fatal("没确认身份：不该写审计")
			}
			if v, _, h := e.hasher.counts(); v != v0 || h != h0 {
				t.Fatal("没确认身份：不该算哈希")
			}
			if e.count(`SELECT COUNT(*) FROM users WHERE username = 'eve'`) != 0 ||
				e.count(`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, target.ID) != 1 ||
				e.count(`SELECT COUNT(*) FROM roles WHERE id = ?`, role) != 1 {
				t.Fatal("没确认身份：什么都不该改")
			}
			up, err := e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 0)})
			must(t, err)
			// 确认换发了会话：确认之前的令牌作废，用新令牌重发原请求。
			if _, err := e.authenticate(token); err == nil {
				t.Fatal("确认之后旧令牌应作废")
			}
			must(t, op.do(e, e.reload(up.Session.Token), target, role))
		})
	}
}

// H5：不是高危的照常能做：只改显示名、新建没有权限的账号、新建角色、改角色的描述、删掉没人持有的角色。
// （解除登录锁定以前在这里，H2 之后要身份确认、不能对自己。）
func TestLowRiskAdminOperationsNeedNoStepUp(t *testing.T) {
	e := newEnv(t)
	e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, p := e.sessionP(e.makeUser("root", userOpts{roles: []string{"admin"}, totp: true}))
	carol := e.makeUser("carol", userOpts{roles: []string{"member"}})
	_, err := e.svc.UpdateUser(e.ctx, p, carol.ID, UpdateUserInput{DisplayName: ptr("Carol")})
	must(t, err)
	// 带着和现在一样的角色（前端整张表单一起提交）：没改到权限，不要确认。
	_, err = e.svc.UpdateUser(e.ctx, p, carol.ID, UpdateUserInput{DisplayName: ptr("Carol"), RoleIDs: &[]int64{e.roleID("member")}})
	must(t, err)
	_, err = e.svc.CreateUser(e.ctx, p, CreateUserInput{Username: "blank", DisplayName: "blank"})
	must(t, err)
	role, err := e.svc.CreateRole(e.ctx, p, CreateRoleInput{Name: "helper", DisplayName: "助手", Nodes: []string{"members.view"}})
	must(t, err)
	_, err = e.svc.UpdateRole(e.ctx, p, role.ID, UpdateRoleInput{Description: ptr("只看成员")})
	must(t, err)
	must(t, e.svc.DeleteRole(e.ctx, p, role.ID))
}

// H5：确认过的状态只属于这个会话、有时效（10 分钟，从确认的那一刻算，期间操作不顺延）、换会话时不带过去；
// 登录本身不算确认。一个管理员连着做六个高危操作只确认一次。
func TestStepUpIsPerSessionAndExpires(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, p := e.mustLogin(boss)
	if p.ReauthAt != 0 {
		t.Fatal("登录不算身份确认")
	}
	_, other := e.sessionP(boss)
	e.clock.Advance(30 * time.Second)
	up, err := e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 0)})
	must(t, err)
	if up.ReauthUntil != e.clock.Now().Add(DefaultStepUpTTL).Unix() || DefaultStepUpTTL != 10*time.Minute {
		t.Fatalf("有效期：%+v", up)
	}
	e.expectAudit("auth.reauth", boss, "", "")
	token := up.Session.Token
	p = e.reload(token)
	asked := 0
	for i := 0; i < 6; i++ {
		u := e.makeUser("staff"+string(rune('a'+i)), userOpts{roles: []string{"member"}})
		_, err := e.svc.ResetPassword(e.ctx, p, u.ID)
		if err != nil {
			wantErr(t, err, 403, "reauth_required")
			asked++
		}
		e.clock.Advance(time.Minute)
	}
	if asked != 0 {
		t.Fatalf("确认一次之后六个操作被要求确认 %d 次", asked)
	}
	// 别的会话没确认过。
	_, err = e.svc.ResetPassword(e.ctx, other, e.makeUser("x1", userOpts{}).ID)
	wantErr(t, err, 403, "reauth_required")
	// 10 分钟到了：再要确认（期间做了操作也不顺延）。
	e.clock.Advance(4 * time.Minute)
	_, err = e.svc.ResetPassword(e.ctx, e.reload(token), e.makeUser("x2", userOpts{}).ID)
	wantErr(t, err, 403, "reauth_required")
	// 换发的会话不带过去：确认之后改密码，新会话要重新确认。
	e.clock.Advance(time.Minute)
	p = e.reload(token)
	up, err = e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 0)})
	must(t, err)
	e.clock.Advance(30 * time.Second)
	changed, err := e.svc.ChangePassword(e.ctx, e.reload(up.Session.Token), ChangePasswordInput{CurrentPassword: testPassword,
		NewPassword: goodNewPassword, Code: e.totp(boss.TOTPSecret, 0)})
	must(t, err)
	np := e.reload(changed.Session.Token)
	if np.ReauthAt != 0 {
		t.Fatal("换发的会话不带确认过的状态")
	}
	_, err = e.svc.ResetPassword(e.ctx, np, e.makeUser("x3", userOpts{}).ID)
	wantErr(t, err, 403, "reauth_required")
}

// H5：身份确认本身的规则：要完整会话；没启用双因素身份认证的账号不收（只有密码不算确认）；没带动态验证码不算一次验证；
// 输错计入重新验证的计数（和改密码等共用），5 次之后锁住；同一个账号同时在算的哈希最多 2 个。
func TestStepUpRules(t *testing.T) {
	e := newEnv(t)
	_, fresh := e.sessionP(e.makeUser("fresh", userOpts{roles: []string{"admin"}, mustChange: true}))
	_, err := e.svc.StepUp(e.ctx, fresh, SecondFactorInput{Password: testPassword, Code: "123456"})
	wantErr(t, err, 403, "password_change_required")
	_, plain := e.sessionP(e.makeUser("plain", userOpts{roles: []string{"member"}}))
	_, err = e.svc.StepUp(e.ctx, plain, SecondFactorInput{Password: testPassword, Code: "123456"})
	wantErr(t, err, 400, "totp_not_enabled")

	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, p := e.sessionP(boss)
	_, err = e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: testPassword})
	wantErr(t, err, 400, "second_factor_required")
	if e.reauthFailures("boss") != 0 {
		t.Fatal("没带动态验证码不算一次验证")
	}
	for i := 0; i < 3; i++ {
		_, err = e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: "nope", Code: "123456"})
		wantErr(t, err, 400, "invalid_password")
	}
	_, err = e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: "nope", NewPassword: goodNewPassword, Code: "123456"})
	wantErr(t, err, 400, "invalid_password")
	_, err = e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: "nope", Code: "123456"})
	wantErr(t, err, 400, "invalid_password")
	_, err = e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 0)})
	wantErr(t, err, 429, "too_many_attempts")
	if r := e.lastAudit("auth.reauth_locked"); r.Target.String != "boss" {
		t.Fatalf("锁定写审计：%+v", r)
	}
	if rows := e.audits("auth.reauth_failed"); len(rows) != 5 || rows[0].Detail.String != `{"op":"reauth","reason":"password"}` {
		t.Fatalf("输错写审计：%+v", rows)
	}

	// 并发：同一个账号同时在算的最多 2 个，其余 503 busy。
	e2 := newEnv(t)
	boss2 := e2.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, p2 := e2.sessionP(boss2)
	g := newGate(10)
	e2.hasher.onVerify = g.hook
	errs, hashed := runConcurrently(t, g, 10, func(i int) error {
		_, err := e2.svc.StepUp(e2.ctx, p2, SecondFactorInput{Password: "guess", Code: "123456"})
		return err
	})
	busy := 0
	for _, err := range errs {
		if codeOf(err) == "busy" {
			busy++
		}
	}
	if hashed != auth.MaxHashesPerAccount || busy != 10-auth.MaxHashesPerAccount {
		t.Fatalf("同时在算 %d 个、正忙 %d 个", hashed, busy)
	}
}

// H9：管理员重置别人的双因素身份认证时作废他的已识别设备（以前只清会话：拿着被偷的浏览器的人在第二因素清掉之后，
// 带着标记只凭密码登录、不受按用户名锁定的影响）。后台和命令行两处。
func TestResettingTOTPForgetsRecognizedDevices(t *testing.T) {
	e := newEnv(t)
	_, admin := e.admin()
	carol := e.makeUser("carol", userOpts{roles: []string{"viewer"}, totp: true})
	res, err := e.login("carol", testPassword, e.totp(carol.TOTPSecret, 0))
	must(t, err)
	if d, _ := e.svc.Devices.Match(e.ctx, e.conn, carol.ID, res.DeviceTokens); d == nil {
		t.Fatal("登录后应有已识别设备")
	}
	must(t, e.svc.ResetTOTP(e.ctx, admin, carol.ID))
	if d, _ := e.svc.Devices.Match(e.ctx, e.conn, carol.ID, res.DeviceTokens); d != nil {
		t.Fatal("重置双因素身份认证后旧标记应作废")
	}
	e.expectAudit("admin.totp_reset", nil, "carol", `{"devices":1}`)

	dave := e.makeUser("dave", userOpts{roles: []string{"viewer"}, totp: true})
	res, err = e.login("dave", testPassword, e.totp(dave.TOTPSecret, 0))
	must(t, err)
	must(t, e.svc.CLIResetTOTP(e.ctx, "dave"))
	if d, _ := e.svc.Devices.Match(e.ctx, e.conn, dave.ID, res.DeviceTokens); d != nil {
		t.Fatal("命令行重置后旧标记也应作废")
	}
}
