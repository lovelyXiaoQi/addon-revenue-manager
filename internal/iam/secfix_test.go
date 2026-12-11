package iam

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/auth"
)

// 本文件是安全复查第二轮（F1、F3）在 iam 这一层的回归测试。

// loginVia 从 ip 登录 username，带着已识别设备的标记 tokens（可以为空）。
func (e *env) loginVia(ip, username, password, code string, tokens []string) (*LoginResult, error) {
	return e.svc.Login(e.ctx, LoginInput{Username: username, Password: password, Code: code, DeviceTokens: tokens,
		Client: Client{IP: ip, UserAgent: "test-agent"}})
}

func codeOf(err error) string {
	if ae, ok := apperr.As(err); ok {
		return ae.Code
	}
	if err != nil {
		return "error: " + err.Error()
	}
	return "ok"
}

// F1：一个账号同时在算（含排队）的密码哈希最多 2 个，多出来的直接回答正忙，不去占别人的队。
// 修之前：4 个已识别设备的标记 × 5 个并发，20 个全都走到了算哈希那一步（复查时别人用陌生设备登录全是 503）。
func TestOneAccountHasAtMostTwoPasswordChecksInFlight(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	var tokens [][]string
	for i := 0; i < 4; i++ {
		res, err := e.loginVia("198.51.100.1", "alice", alice.Password, "", nil)
		must(t, err)
		tokens = append(tokens, res.DeviceTokens)
	}
	const n = 20
	g := newGate(n)
	e.hasher.onVerify = g.hook
	errs, hashed := runConcurrently(t, g, n, func(i int) error {
		_, err := e.loginVia("198.51.100.1", "alice", alice.Password, "", tokens[i%4])
		return err
	})
	if hashed != 2 {
		t.Fatalf("同一个账号同时在算的哈希 = %d, want 2", hashed)
	}
	counts := map[string]int{}
	for _, err := range errs {
		counts[codeOf(err)]++
	}
	if counts["busy"] != n-2 || counts["ok"] != 2 {
		t.Fatalf("回答：%v", counts)
	}
}

// F1 / M4 / L2：成功的登录按账号限速：同一个账号 10 分钟内最多 20 次（陌生设备、已识别设备合计）；被拒的不计失败、
// 不发会话。陌生设备的那次在密码证明之后才拒（算了哈希），密码不对的照常回答 invalid_credentials（看不出账号最近登录多不多、
// 存不存在）；带着这个账号的已识别设备标记的，算哈希之前就拒。不按来访地址：同一个地址后面的别的账号不受影响。
// 修之前：用正确的密码连刷，一分钟成功三千多次（7fb6b4a 之后算哈希之前就拒，陌生设备的 429 能用来认出账号存在）。
func TestSuccessfulLoginsAreRateLimited(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	var tokens []string
	for i := 0; i < 20; i++ {
		res, err := e.loginVia("198.51.100.1", "alice", alice.Password, "", nil)
		if err != nil {
			t.Fatalf("第 %d 次登录：%v", i+1, err)
		}
		tokens = res.DeviceTokens
		e.clock.Advance(10 * time.Second)
	}
	sessions := e.count(`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, alice.ID)
	v0, _, _ := e.hasher.counts()
	_, err := e.loginVia("198.51.100.1", "alice", alice.Password, "", nil)
	// 代号同输错太多被锁，说明分开写（以前一样，人分不清）。
	wantErrMsg(t, err, 429, "too_many_attempts", "登录过于频繁，请 ")
	if v, _, _ := e.hasher.counts(); v != v0+1 {
		t.Fatal("陌生设备的那次要先证明密码才回答成功太多")
	}
	_, err = e.loginVia("198.51.100.1", "alice", alice.Password, "", tokens)
	wantErrMsg(t, err, 429, "too_many_attempts", "登录过于频繁")
	if v, _, _ := e.hasher.counts(); v != v0+1 {
		t.Fatal("带着这个账号的标记：算哈希之前就拒")
	}
	if e.loginFailures("alice") != 0 || e.count(`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, alice.ID) != sessions {
		t.Fatal("被限速不算失败、不发会话")
	}
	// 密码不对：和不存在的账号一样回答（看不出这个账号最近登录多不多）。
	_, err = e.loginVia("198.51.100.1", "alice", "nope", "", nil)
	wantErr(t, err, 401, "invalid_credentials")
	_, err = e.loginVia("198.51.100.1", "nobody", "nope", "", nil)
	wantErr(t, err, 401, "invalid_credentials")
	// 换个地方也一样（按账号）；同一个地址的别的账号不受影响。
	_, err = e.loginVia("203.0.113.9", "alice", alice.Password, "", nil)
	wantErr(t, err, 429, "too_many_attempts")
	bob := e.makeUser("bob", userOpts{roles: []string{"viewer"}})
	if _, err := e.loginVia("198.51.100.1", "bob", bob.Password, "", nil); err != nil {
		t.Fatalf("别的账号不受影响：%v", err)
	}
	if r := e.lastAudit("auth.user_throttled"); r.Target.String != "alice" {
		t.Fatalf("开始限速写审计：%+v", r)
	}
	// 窗口过了恢复。
	e.clock.Advance(10 * time.Minute)
	if _, err := e.loginVia("198.51.100.1", "alice", alice.Password, "", nil); err != nil {
		t.Fatalf("10 分钟后应能再登录：%v", err)
	}
}

// M4：不按来访地址限成功的登录：十个人在同一个出口后面，每人 10 分钟里登录七次（共 70 次）都成功。
// 修之前（7fb6b4a）同一个地址 10 分钟 60 次，第 61 次起谁都登录不了。
func TestManyPeopleBehindOneAddressCanAllLogIn(t *testing.T) {
	e := newEnv(t)
	var users []*testUser
	for i := 0; i < 10; i++ {
		users = append(users, e.makeUser("u"+strconv.Itoa(i), userOpts{roles: []string{"viewer"}}))
	}
	for round := 0; round < 7; round++ {
		for _, u := range users {
			if _, err := e.loginVia("192.0.2.7", u.Username, u.Password, "", nil); err != nil {
				t.Fatalf("第 %d 轮 %s：%v", round+1, u.Username, err)
			}
		}
		e.clock.Advance(time.Minute)
	}
}

// M3：成功的限速在发会话的事务里按完成时刻裁决：两个在第 20 次上重叠的登录只有一个成功（以前检查在占名额时，
// 两个都过了，都发了会话）。被拒的那个不用掉它带的恢复码。
func TestOverlappingLoginsCannotOverrunTheSuccessLimit(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}, totp: true})
	codes := e.insertRecoveryCodes(alice.ID)
	// 先成功 19 次（用动态验证码，每次换一个时间步，不重放）。
	for i := 0; i < 19; i++ {
		if _, err := e.loginVia("198.51.100.1", "alice", alice.Password, e.totp(alice.TOTPSecret, 0), nil); err != nil {
			t.Fatalf("第 %d 次：%v", i+1, err)
		}
		e.clock.Advance(30 * time.Second)
	}
	g := newGate(2)
	e.hasher.onVerify = g.hook
	errs, hashed := runConcurrently(t, g, 2, func(i int) error {
		_, err := e.loginVia("198.51.100.1", "alice", alice.Password, codes[i], nil)
		return err
	})
	if hashed != 2 {
		t.Fatalf("两个都该走到算哈希：%d", hashed)
	}
	got := map[string]int{}
	for _, err := range errs {
		got[codeOf(err)]++
	}
	if got["ok"] != 1 || got["too_many_attempts"] != 1 {
		t.Fatalf("回答：%v", got)
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_id = ? AND outcome = 1`, alice.ID); n != 20 {
		t.Fatalf("成功 %d 次, want 20", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM user_recovery_codes WHERE user_id = ? AND used_at IS NOT NULL`, alice.ID); n != 1 {
		t.Fatalf("用掉了 %d 个恢复码, want 1（被拒的那次不用掉）", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE outcome = 2`); n != 0 {
		t.Fatalf("还有 %d 个进行中", n)
	}
}

// M2："密码对了、没带动态验证码"按账号另有上限（这一步每次都算哈希、以前不计数）：10 分钟 30 次，超了这一次按失败计、
// 回答 429，再撞就锁。正常的两步登录（先密码、再带动态验证码）连着 20 次不受影响（到成功的限速为止）。
func TestPasswordOnlyStepsOfTwoFactorLoginsAreBudgeted(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}, totp: true})
	for i := 0; i < 20; i++ {
		_, err := e.loginVia("198.51.100.1", "alice", alice.Password, "", nil)
		wantErr(t, err, 401, "totp_required")
		e.clock.Advance(30 * time.Second)
		if _, err := e.loginVia("198.51.100.1", "alice", alice.Password, e.totp(alice.TOTPSecret, 0), nil); err != nil {
			t.Fatalf("第 %d 次两步登录：%v", i+1, err)
		}
	}
	e.clock.Advance(10 * time.Minute)
	for i := 0; i < auth.DefaultMaxAwaitingPerUser; i++ {
		_, err := e.loginVia("198.51.100.1", "alice", alice.Password, "", nil)
		wantErr(t, err, 401, "totp_required")
	}
	if e.loginFailures("alice") != 0 {
		t.Fatal("上限以内不算失败")
	}
	v0, _, _ := e.hasher.counts()
	_, err := e.loginVia("198.51.100.1", "alice", alice.Password, "", nil)
	wantErr(t, err, 429, "too_many_attempts")
	if e.loginFailures("alice") != 1 {
		t.Fatal("超了这一次按失败计")
	}
	for i := 0; i < 4; i++ {
		_, _ = e.loginVia("198.51.100.1", "alice", alice.Password, "", nil)
	}
	v1, _, _ := e.hasher.counts()
	_, err = e.loginVia("198.51.100.1", "alice", alice.Password, "", nil)
	wantErr(t, err, 429, "too_many_attempts")
	if v, _, _ := e.hasher.counts(); v != v1 || v1-v0 != 5 {
		t.Fatalf("锁住之后不再算哈希：%d %d %d", v0, v1, v)
	}
}

// L1：占下的名额在任何退出路径上都收掉：请求在算哈希时被取消、算哈希时 panic。以前 Reserve 已经提交、后面没有收尾，
// 留下的"进行中"在窗口里白占一个失败的名额。
func TestReservationsAreReleasedOnEveryExitPath(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	_, p := e.sessionP(alice)
	pending := func() int { return e.count(`SELECT COUNT(*) FROM login_attempts WHERE outcome = 2`) }

	ctx, cancel := context.WithCancel(e.ctx)
	e.hasher.onVerify = cancel
	_, err := e.svc.Login(ctx, LoginInput{Username: "alice", Password: alice.Password, Client: Client{IP: testIP}})
	if err == nil || pending() != 0 {
		t.Fatalf("登录时请求被取消：%v，进行中 %d", err, pending())
	}

	ctx, cancel = context.WithCancel(e.ctx)
	e.hasher.onVerify = cancel
	_, err = e.svc.ChangePassword(ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword})
	if err == nil || pending() != 0 {
		t.Fatalf("改密码时请求被取消：%v，进行中 %d", err, pending())
	}

	// 密码错了、请求随即被取消：失败照样记下（用不随请求取消的上下文）。
	ctx, cancel = context.WithCancel(e.ctx)
	e.hasher.onVerify = cancel
	_, err = e.svc.ChangePassword(ctx, p, ChangePasswordInput{CurrentPassword: "nope", NewPassword: goodNewPassword})
	wantErr(t, err, 400, "invalid_password")
	if e.reauthFailures("alice") != 1 || pending() != 0 {
		t.Fatalf("失败 %d 次，进行中 %d", e.reauthFailures("alice"), pending())
	}

	e.hasher.onVerify = func() { panic("boom") }
	func() {
		defer func() { _ = recover() }()
		_, _ = e.svc.Login(e.ctx, LoginInput{Username: "alice", Password: alice.Password, Client: Client{IP: testIP}})
	}()
	if pending() != 0 {
		t.Fatalf("panic 之后还有 %d 个进行中", pending())
	}
	if leave, ok := e.svc.HashGate.Enter(accountGate(alice.ID)); !ok {
		t.Fatal("panic 之后账号闸门里的位置没让出来")
	} else {
		leave()
	}
}

// F1：反复登录不会让会话、已识别设备的标记越积越多（各最多 10 个，淘汰最久没用的）。
func TestRepeatedLoginsDoNotPileUpSessionsAndDevices(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	for i := 0; i < 14; i++ {
		_, err := e.loginVia("198.51.100.1", "alice", alice.Password, "", nil)
		must(t, err)
		e.clock.Advance(time.Minute)
	}
	if n := e.count(`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, alice.ID); n != 10 {
		t.Fatalf("会话 %d 个, want 10", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM login_devices WHERE user_id = ?`, alice.ID); n != 10 {
		t.Fatalf("已识别设备的标记 %d 个, want 10", n)
	}
}

// M8：每次成功的登录各记一行审计（不合并：同一个出口后面的手机、电脑各有各的时间）。7fb6b4a 把 10 分钟内的合成一行，
// 期望从"1 行、times=3"改回"3 行"。
func TestEachLoginHasItsOwnAuditRow(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	var times []int64
	for i := 0; i < 3; i++ {
		times = append(times, e.clock.Now().Unix())
		_, err := e.loginVia("198.51.100.1", "alice", alice.Password, "", nil)
		must(t, err)
		e.clock.Advance(2 * time.Minute)
	}
	rows := e.audits("auth.login")
	if len(rows) != 3 {
		t.Fatalf("3 次登录写了 %d 行审计, want 3", len(rows))
	}
	for i, r := range rows {
		if r.At != times[i] || r.Detail.Valid || r.Target.Valid || r.Username.String != "alice" {
			t.Fatalf("第 %d 行：%+v", i+1, r)
		}
	}
}

// F3：没对上任何账号的输入不存原文：审计里只有认不出原文的摘要（同一个输入每次一样，管理员看得出被试了很多次），
// 登录记录的用户名键也是摘要。对上了账号的照旧记账号名。回答完全相同。
func TestUnknownUsernamesAreNotStoredVerbatim(t *testing.T) {
	e := newEnv(t)
	e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	const typed = "Correct-Horse-Battery-Staple"
	_, err1 := e.loginVia("198.51.100.5", typed, "alice", "", nil)
	_, err2 := e.loginVia("198.51.100.5", typed, "alice", "", nil)
	_, err3 := e.loginVia("198.51.100.5", "alice", "nope", "", nil)
	_, err4 := e.loginVia("198.51.100.5", "another-guess", "x", "", nil)
	for _, err := range []error{err1, err2, err3, err4} {
		wantErrMsg(t, err, 401, "invalid_credentials", "")
		if err.Error() != err3.Error() {
			t.Fatal("对上、没对上的回答应完全相同")
		}
	}
	lower := strings.ToLower(typed)
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE instr(lower(COALESCE(target, '') || COALESCE(username, '') ||
		COALESCE(detail, '')), ?) > 0`, lower); n != 0 {
		t.Fatalf("审计里有 %d 行带着输入的原文", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE instr(lower(user_key), ?) > 0`, lower); n != 0 {
		t.Fatalf("登录记录里有 %d 行带着输入的原文", n)
	}
	rows := e.audits("auth.login_failed")
	if len(rows) != 4 {
		t.Fatalf("登录失败的审计 %d 行", len(rows))
	}
	if !rows[0].Target.Valid || rows[0].Target.String != rows[1].Target.String || rows[0].Target.String == rows[3].Target.String ||
		!strings.HasPrefix(rows[0].Target.String, "~") {
		t.Fatalf("同一个输入应记成同一个摘要、不同的输入不同：%q %q %q", rows[0].Target.String, rows[1].Target.String, rows[3].Target.String)
	}
	if rows[2].Target.String != "alice" {
		t.Fatalf("对上了账号的照旧记账号名：%+v", rows[2])
	}
	// 按用户名的限次照样起作用（按摘要计数）：同一个输入 5 次之后被锁。
	for i := 0; i < 3; i++ {
		_, _ = e.loginVia("198.51.100.6", typed, "x", "", nil)
	}
	_, err := e.loginVia("198.51.100.7", strings.ToUpper(typed), "x", "", nil)
	wantErr(t, err, 429, "too_many_attempts")
}
