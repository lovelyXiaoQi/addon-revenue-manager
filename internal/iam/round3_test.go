package iam

import (
	"errors"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/auth"
)

// 本文件是身份确认与第二因素限次独立评审（4519a0f）在 iam 这一层的回归测试：H1、H2、M2、M3、L1、L2。

// onceHook 让 countingHasher 在第一次校验密码时（事务外、正在算哈希）做一件事，之后不再做。f 里再触发的校验
// 直接跳过（不能用 sync.Once：嵌套的 Do 会等外层的 f 做完，死锁）。
func (e *env) onceHook(f func()) {
	var fired atomic.Bool
	e.hasher.mu.Lock()
	e.hasher.onVerify = func() {
		if fired.CompareAndSwap(false, true) {
			f()
		}
	}
	e.hasher.mu.Unlock()
}

// seedAttempts 直接往 login_attempts 里插 n 条记录（scope、outcome、多少秒以前），模拟已有的计数。
func (e *env) seedAttempts(u *testUser, scope string, outcome, n int, age time.Duration) {
	e.t.Helper()
	for i := 0; i < n; i++ {
		_, err := e.conn.Exec(`INSERT INTO login_attempts (scope, user_key, user_id, ip, outcome, created_at) VALUES (?, ?, ?, ?, ?, ?)`,
			scope, e.svc.userKey(u.Username), u.ID, testIP, outcome, e.clock.Now().Add(-age).Unix())
		must(e.t, err)
	}
}

func retryAfter(t *testing.T, err error) time.Duration {
	t.Helper()
	wantErr(t, err, 429, "too_many_attempts")
	var re *RetryError
	if !errors.As(err, &re) {
		t.Fatalf("应带等待时间：%v", err)
	}
	return re.RetryAfter
}

// H1：身份确认成功时换发会话。确认之前被复制走的令牌当场作废（以前同一行记上确认时间，偷走的副本跟着获得 10 分钟的
// 高危权限）；凭旧令牌已经在路上的请求在事务里也找不到会话；同一个浏览器用新令牌接着做；同一个账号别的设备的会话
// 不受影响、也没有获得确认；绝对过期时间沿用；在这个会话里开始的更换身份验证器接着能确认。
func TestStepUpRotatesTheSession(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	carol := e.makeUser("carol", userOpts{roles: []string{"member"}})
	res, p := e.mustLogin(boss)
	stolen := res.Session.Token
	laptop := e.session(boss)
	e.clock.Advance(30 * time.Second)
	setup, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 0)})
	must(t, err)
	e.clock.Advance(30 * time.Second)

	up, err := e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 0)})
	must(t, err)
	now := e.clock.Now().Unix()
	if up.Session == nil || up.Session.Token == stolen || up.Session.CSRFToken == p.CSRFToken || up.PreviousSessionID != p.SessionID ||
		up.Session.ExpiresAt != res.Session.ExpiresAt || up.ReauthUntil != now+600 {
		t.Fatalf("换发的会话：%+v", up)
	}
	_, err = e.authenticate(stolen)
	wantErr(t, err, 401, "not_authenticated")
	// 凭旧令牌已经加载好的请求（Principal 还是旧会话）：事务里找不到会话，401，什么都不改。
	_, err = e.svc.ResetPassword(e.ctx, p, carol.ID)
	wantErr(t, err, 401, "not_authenticated")
	if n := len(e.audits("admin.password_reset")); n != 0 {
		t.Fatalf("旧令牌不该做成：%d", n)
	}
	np := e.reload(up.Session.Token)
	if np.ReauthAt != now || np.SessionExpiresAt != res.Session.ExpiresAt || np.CSRFToken != up.Session.CSRFToken {
		t.Fatalf("新会话：%+v", np)
	}
	_, err = e.svc.ResetPassword(e.ctx, np, carol.ID)
	must(t, err)
	// 另一台设备：还能用，没有获得确认。
	lp := e.reload(laptop.Token)
	if lp.ReauthAt != 0 {
		t.Fatal("别的会话不该获得确认")
	}
	_, err = e.svc.ResetPassword(e.ctx, lp, carol.ID)
	wantErr(t, err, 403, "reauth_required")
	if n := e.count(`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, boss.ID); n != 2 {
		t.Fatalf("会话个数不变：%d", n)
	}
	e.expectAudit("auth.reauth", boss, "", "")
	// 在旧会话里开始的更换身份验证器，换发之后在同一个浏览器里接着确认。
	e.clock.Advance(30 * time.Second)
	_, err = e.svc.TOTPEnable(e.ctx, np, e.totp(setup.Secret, 0))
	must(t, err)
}

// 评审的实验（review_recovery_test）：用恢复码确认身份，用掉一个，确认的有效期 600 秒，会话换发。
func TestStepUpWithARecoveryCode(t *testing.T) {
	e := newEnv(t)
	user := e.makeUser("recoveryreview", userOpts{roles: []string{"admin"}, totp: true})
	token, p := e.sessionP(user)
	codes := e.insertRecoveryCodes(user.ID)
	res, err := e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: testPassword, Code: codes[0]})
	must(t, err)
	if used := e.count(`SELECT COUNT(*) FROM user_recovery_codes WHERE user_id = ? AND used_at IS NOT NULL`, user.ID); used != 1 {
		t.Fatalf("用掉的恢复码：%d", used)
	}
	if res.ReauthUntil-e.clock.Now().Unix() != 600 || res.Session.Token == token {
		t.Fatalf("结果：%+v", res)
	}
}

// H2：解锁不能对自己（和另外三个管理操作同一种拒绝），要先完成身份确认；别人解锁之后，目标身份确认的密码失败和
// 第二因素失败清零，成功登录的限速不变。以前一枚管理员会话就能一直清自己身份确认的失败、无限次地试密码和动态验证码。
func TestUnlockIsNotForYourselfAndKeepsTheSuccessBudget(t *testing.T) {
	e := newEnv(t)
	e.svc.Throttle.MaxSuccessPerUser = 2
	boss, admin := e.admin()
	root := e.makeUser("root", userOpts{roles: []string{"admin"}, totp: true})
	// boss 自己：两次成功登录（成功的限速满了），3 次动态验证码输错，5 次密码输错（身份确认锁了）。
	e.mustLogin(boss)
	e.clock.Advance(30 * time.Second)
	e.mustLogin(boss)
	_, bp := e.sessionP(boss)
	for i := 0; i < 3; i++ {
		_, err := e.svc.StepUp(e.ctx, bp, SecondFactorInput{Password: testPassword, Code: e.wrongTOTP(boss.TOTPSecret)})
		wantErr(t, err, 400, "invalid_totp")
	}
	for i := 0; i < 5; i++ {
		_, err := e.svc.StepUp(e.ctx, bp, SecondFactorInput{Password: "nope", Code: "123456"})
		wantErr(t, err, 400, "invalid_password")
	}
	failures := func() int { return e.reauthFailures("boss") }
	view := func() *UserView {
		v, err := e.svc.userView(e.ctx, e.conn, boss.ID)
		must(t, err)
		return v
	}
	throttled := view().ThrottledUntil
	if failures() != 8 || view().ReauthLockedUntil == nil || throttled == nil {
		t.Fatalf("准备：%d %+v", failures(), view())
	}

	// 本人：拒绝，什么都不清。
	wantErrMsg(t, e.svc.UnlockUser(e.ctx, admin, boss.ID), 400, "self_change", "不能对自己解除登录锁定")
	// 别人：没确认身份时 403 reauth_required，什么都不清。
	_, rp := e.sessionP(root)
	wantErr(t, e.svc.UnlockUser(e.ctx, rp, boss.ID), 403, "reauth_required")
	if failures() != 8 || len(e.audits("admin.user_unlocked")) != 0 {
		t.Fatal("被拒的解锁不该清")
	}
	must(t, e.svc.UnlockUser(e.ctx, e.confirm(rp), boss.ID))
	e.expectAudit("admin.user_unlocked", root, "boss", `{"cleared":8}`)
	if failures() != 0 || view().ReauthLockedUntil != nil {
		t.Fatalf("身份确认和第二因素的失败应清零：%d %+v", failures(), view())
	}
	if v := view(); v.ThrottledUntil == nil || *v.ThrottledUntil != *throttled {
		t.Fatalf("成功登录的限速不变：%+v", v.ThrottledUntil)
	}
	e.clock.Advance(30 * time.Second)
	_, err := e.svc.StepUp(e.ctx, bp, SecondFactorInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 0)})
	must(t, err)
}

// H2：解锁的时候正好有一次登录在算哈希（已经占了名额）：它照常结算成成功、记进成功登录的限速。以前解锁按账号把
// 进行中的也删了，迟到的结算什么都不做，这次成功漏记。
func TestUnlockDuringALoginStillSettlesIt(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	alice := e.makeUser("alice", userOpts{roles: []string{"member"}})
	for i := 0; i < 4; i++ {
		e.loginFrom("203.0.113.9", "alice", "nope")
	}
	var unlockErr error
	e.onceHook(func() { unlockErr = e.svc.UnlockUser(e.ctx, admin, alice.ID) })
	res, err := e.login("alice", testPassword, "")
	must(t, err)
	must(t, unlockErr)
	if res.Session == nil {
		t.Fatal("应登录成功")
	}
	e.expectAudit("admin.user_unlocked", boss, "alice", `{"cleared":4}`)
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_id = ? AND outcome = 1`, alice.ID); n != 1 {
		t.Fatalf("在途的那一次应记成成功：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE outcome = 2`); n != 0 {
		t.Fatalf("不该留下进行中的：%d", n)
	}
	// 按来访地址的计数不动：那 4 次失败还算在 203.0.113.9 头上。
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE scope = 'login' AND ip = '203.0.113.9' AND outcome = 0`); n != 4 {
		t.Fatalf("按来访地址的计数：%d", n)
	}
}

// M2：成功登录的限速满了以后，密码正确的请求照样算一次哈希：以前不占任何预算（只回答 429），现在计进"等动态验证码"
// 那一路的上限，那一路也满了就按普通失败计（审计的原因 too_frequent），等待时间取仍然适用的窗口里最长的。
func TestThrottledCorrectPasswordsSpendTheAwaitingBudget(t *testing.T) {
	e := newEnv(t)
	e.svc.Throttle.MaxSuccessPerUser, e.svc.Throttle.MaxAwaitingPerUser = 2, 3
	alice := e.makeUser("alice", userOpts{roles: []string{"member"}})
	e.mustLogin(alice)
	e.mustLogin(alice)
	awaiting := func() int {
		return e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_id = ? AND outcome = 3`, alice.ID)
	}
	for i := 0; i < 3; i++ {
		_, err := e.login("alice", testPassword, "")
		if d := retryAfter(t, err); d != auth.DefaultSuccessWindow {
			t.Fatalf("第 %d 次的等待：%v", i+1, d)
		}
		if awaiting() != i+1 || e.loginFailures("alice") != 0 {
			t.Fatalf("第 %d 次：等动态验证码 %d、失败 %d", i+1, awaiting(), e.loginFailures("alice"))
		}
	}
	_, err := e.login("alice", testPassword, "")
	retryAfter(t, err)
	if awaiting() != 3 || e.loginFailures("alice") != 1 {
		t.Fatalf("超了按失败计：等动态验证码 %d、失败 %d", awaiting(), e.loginFailures("alice"))
	}
	if r := e.lastAudit("auth.login_failed"); r.Target.String != "alice" ||
		r.Detail.String != `{"reason":"too_frequent","user_id":"`+strconv.FormatInt(alice.ID, 10)+`"}` {
		t.Fatalf("审计：%+v", r)
	}
	// 密码错的照常是失败（不看成功的限速）。
	_, err = e.login("alice", "nope", "")
	wantErr(t, err, 401, "invalid_credentials")
}

// M2：新建账号、重置密码时算哈希按操作人限并发（和登录、重新验证同一格闸门）：操作人那一格满了回答 503 busy，
// 什么都不建、不改；别的管理员不受影响。
func TestAdminPasswordHashingIsLimitedPerOperator(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	root := e.makeUser("root", userOpts{roles: []string{"admin"}, totp: true})
	carol := e.makeUser("carol", userOpts{roles: []string{"member"}})
	var leaves []func()
	for i := 0; i < auth.MaxHashesPerAccount; i++ {
		leave, ok := e.svc.HashGate.Enter(accountGate(boss.ID))
		if !ok {
			t.Fatal("占位")
		}
		leaves = append(leaves, leave)
	}
	_, err := e.svc.CreateUser(e.ctx, admin, CreateUserInput{Username: "blank", DisplayName: "blank"})
	wantErr(t, err, 503, "busy")
	_, err = e.svc.ResetPassword(e.ctx, admin, carol.ID)
	wantErr(t, err, 503, "busy")
	if e.userCount("blank") != 0 || len(e.audits("admin.password_reset")) != 0 {
		t.Fatal("正忙时什么都不该做")
	}
	_, err = e.svc.CreateUser(e.ctx, e.principal(root), CreateUserInput{Username: "other", DisplayName: "other"})
	must(t, err)
	for _, leave := range leaves {
		leave()
	}
	_, err = e.svc.CreateUser(e.ctx, admin, CreateUserInput{Username: "blank", DisplayName: "blank"})
	must(t, err)
}

// M3：身份确认的有效期不超过会话的剩余时间（reauth_until 跟着变）；会话在请求处理期间到了绝对过期时间，事务里复查
// 会话时一并看过期：高危操作 401、什么都不改，改密码也换不出一个已经过期的新会话。
func TestStepUpWindowNeverOutlivesTheSession(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	carol := e.makeUser("carol", userOpts{roles: []string{"member"}})
	sess, err := e.svc.Sessions.CreateUntil(e.ctx, e.conn, boss.ID, testIP, "ua", e.clock.Now().Add(5*time.Minute).Unix())
	must(t, err)
	up, err := e.svc.StepUp(e.ctx, e.reload(sess.Token), SecondFactorInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 0)})
	must(t, err)
	if up.ReauthUntil != sess.ExpiresAt {
		t.Fatalf("reauth_until = %d, want 会话的过期时间 %d", up.ReauthUntil, sess.ExpiresAt)
	}
	p := e.reload(up.Session.Token)
	e.clock.Advance(5 * time.Minute)
	_, err = e.svc.ResetPassword(e.ctx, p, carol.ID)
	wantErr(t, err, 401, "not_authenticated")
	_, err = e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword,
		Code: e.totp(boss.TOTPSecret, 0)})
	wantErr(t, err, 401, "not_authenticated")
	if n := e.count(`SELECT COUNT(*) FROM sessions WHERE user_id = ? AND expires_at > ?`, boss.ID, e.clock.Now().Unix()); n != 0 {
		t.Fatalf("不该换出新会话：%d", n)
	}
	if len(e.audits("admin.password_reset")) != 0 || len(e.audits("auth.password_changed")) != 0 {
		t.Fatal("什么都不该改")
	}
}

// M3：请求已经加载了操作人（全部权限），处理期间别的管理员撤掉了他的权限：事务里按库里现在的权限复查，403，
// 什么都不改（以前按请求开始时的权限照做）。
func TestHighRiskOperationsRereadTheOperatorsPermissions(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	e.makeUser("root", userOpts{roles: []string{"admin"}, totp: true})
	carol := e.makeUser("carol", userOpts{roles: []string{"member"}})
	role := e.makeRole("ops", "members.view")
	_, err := e.conn.Exec(`DELETE FROM user_roles WHERE user_id = ?`, boss.ID)
	must(t, err)
	for name, do := range map[string]func() error{
		"新建账号": func() error {
			_, err := e.svc.CreateUser(e.ctx, admin, CreateUserInput{Username: "eve", DisplayName: "eve", RoleIDs: []int64{e.roleID("admin")}})
			return err
		},
		"改账号": func() error {
			_, err := e.svc.UpdateUser(e.ctx, admin, carol.ID, UpdateUserInput{RoleIDs: &[]int64{e.roleID("admin")}})
			return err
		},
		"重置密码":      func() error { _, err := e.svc.ResetPassword(e.ctx, admin, carol.ID); return err },
		"重置双因素身份认证": func() error { return e.svc.ResetTOTP(e.ctx, admin, carol.ID) },
		"强制退出":      func() error { return e.svc.RevokeUserSessions(e.ctx, admin, carol.ID) },
		"解除登录锁定":    func() error { return e.svc.UnlockUser(e.ctx, admin, carol.ID) },
		"新建角色": func() error {
			_, err := e.svc.CreateRole(e.ctx, admin, CreateRoleInput{Name: "helper", DisplayName: "x"})
			return err
		},
		"改角色的权限": func() error {
			_, err := e.svc.UpdateRole(e.ctx, admin, role, UpdateRoleInput{Nodes: &[]string{"*"}})
			return err
		},
		"删角色": func() error { return e.svc.DeleteRole(e.ctx, admin, role) },
	} {
		wantErrMsg(t, do(), 403, "forbidden", "没有权限")
		if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action LIKE 'admin.%'`); n != 0 {
			t.Fatalf("%s：不该写审计", name)
		}
	}
	if e.userCount("eve") != 0 || e.count(`SELECT COUNT(*) FROM role_permissions WHERE role_id = ? AND node = '*'`, role) != 0 {
		t.Fatal("什么都不该改")
	}
}

// L1：刚用过的那一组动态验证码再交一次（刚登录完马上做身份确认、改密码、更换身份验证器、停用、重新生成恢复码）：
// 不接受（防重放不变），回答 400 totp_code_reused，不计失败、不写输错的审计，也不为它算哈希；别的错码照常计失败；
// 下一组可以。评审的实验（review_timing_test 第一段）以前回答 invalid_totp、记一次失败。
func TestJustUsedCodeIsNotCountedAsAFailure(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	alice := e.makeUser("alice", userOpts{roles: []string{"member"}, totp: true})
	type op struct {
		name string
		do   func(code string) error
	}
	check := func(u *testUser, ops func(p *Principal) []op) {
		t.Helper()
		code := e.totp(u.TOTPSecret, 0)
		res, err := e.login(u.Username, testPassword, code)
		must(t, err)
		p := e.reload(res.Session.Token)
		v0, _, h0 := e.hasher.counts()
		for _, o := range ops(p) {
			wantErrMsg(t, o.do(code), 400, "totp_code_reused", "此动态验证码已使用过")
			if e.reauthFailures(u.Username) != 0 || len(e.audits("auth.reauth_failed")) != 0 {
				t.Fatalf("%s：不该计失败", o.name)
			}
		}
		if v, _, h := e.hasher.counts(); v != v0 || h != h0 {
			t.Fatalf("不该为刚用过的那一组算哈希：%d %d", v-v0, h-h0)
		}
		if e.count(`SELECT COUNT(*) FROM login_attempts WHERE outcome = 2`) != 0 {
			t.Fatal("不该留下进行中的")
		}
		// 再登录一次也是同一个回答，不计失败（同没带动态验证码一样占"等动态验证码"的上限）。
		_, err = e.login(u.Username, testPassword, code)
		wantErr(t, err, 400, "totp_code_reused")
		if e.loginFailures(u.Username) != 0 ||
			e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_id = ? AND outcome = 3`, u.ID) != 1 {
			t.Fatal("登录时：不计失败，占一次等动态验证码")
		}
	}
	check(boss, func(p *Principal) []op {
		return []op{
			{"身份确认", func(c string) error {
				_, err := e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: testPassword, Code: c})
				return err
			}},
			{"改密码", func(c string) error {
				_, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword, Code: c})
				return err
			}},
			{"更换身份验证器", func(c string) error {
				_, err := e.svc.TOTPSetup(e.ctx, p, TOTPSetupInput{Password: testPassword, Code: c})
				return err
			}},
		}
	})
	check(alice, func(p *Principal) []op {
		return []op{
			{"停用", func(c string) error {
				return e.svc.TOTPDisable(e.ctx, p, SecondFactorInput{Password: testPassword, Code: c})
			}},
			{"重新生成恢复码", func(c string) error {
				_, err := e.svc.RegenerateRecoveryCodes(e.ctx, p, SecondFactorInput{Password: testPassword, Code: c})
				return err
			}},
		}
	})
	// 别的错码照常计失败；下一组可以。
	_, p := e.sessionP(boss)
	_, err := e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.wrongTOTP(boss.TOTPSecret)})
	wantErr(t, err, 400, "invalid_totp")
	if e.reauthFailures("boss") != 1 {
		t.Fatal("错码计失败")
	}
	e.clock.Advance(30 * time.Second)
	_, err = e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 0)})
	must(t, err)
}

// L1：身份确认正在算密码哈希时，同一组动态验证码在别处被接受了（两个标签页同时确认）：事务里认出来，回答
// totp_code_reused，密码和第二因素的名额都撤销，不计失败。
func TestCodeAcceptedElsewhereWhileConfirming(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, p := e.sessionP(boss)
	code := e.totp(boss.TOTPSecret, 0)
	var other error
	e.onceHook(func() { _, other = e.login("boss", testPassword, code) })
	_, err := e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: testPassword, Code: code})
	must(t, other)
	wantErr(t, err, 400, "totp_code_reused")
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE scope IN ('reauth', 'factor')`); n != 0 {
		t.Fatalf("名额都应撤销：%d", n)
	}
}

// L2：两个窗口重叠时回答真的能重试的时刻。评审的实验（review_timing_test 第二段）：缺码的上限 10 秒后恢复、已有 4 次
// 失败，提交正确密码不带码，超额的这一次计第 5 次失败。以前先回 10 秒，10 秒后还要等 890 秒；现在回 900 秒，
// 到点就能接着登录。
func TestLoginRetryAfterCoversEveryWindow(t *testing.T) {
	e := newEnv(t)
	u := e.makeUser("timecheck", userOpts{totp: true})
	e.seedAttempts(u, "login", 3, 30, 590*time.Second)
	e.seedAttempts(u, "login", 0, 4, 0)
	_, err := e.login("timecheck", testPassword, "")
	if d := retryAfter(t, err); d != 15*time.Minute {
		t.Fatalf("等待 %v, want 15m", d)
	}
	e.clock.Advance(10 * time.Second)
	_, err = e.login("timecheck", testPassword, "")
	if d := retryAfter(t, err); d != 15*time.Minute-10*time.Second {
		t.Fatalf("10 秒后还要等 %v", d)
	}
	e.clock.Advance(15*time.Minute - 10*time.Second)
	_, err = e.login("timecheck", testPassword, "")
	wantErr(t, err, 401, "totp_required")
}

// L2：身份确认的密码和第二因素都锁着时，回答要等更久的那个（以前只看先查到的密码那一路）。
func TestStepUpRetryAfterIsTheLongerOfBothLocks(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, p := e.sessionP(boss)
	e.seedAttempts(boss, "reauth", 0, 5, 14*time.Minute)
	e.seedAttempts(boss, "factor", 0, 5, 0)
	_, err := e.svc.StepUp(e.ctx, p, SecondFactorInput{Password: testPassword, Code: e.totp(boss.TOTPSecret, 0)})
	if d := retryAfter(t, err); d != 15*time.Minute {
		t.Fatalf("等待 %v, want 15m", d)
	}
}
