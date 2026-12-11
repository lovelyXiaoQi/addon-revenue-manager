package iam

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/auth"
	"arris/internal/secret"
)

func (e *env) login(username, password, code string) (*LoginResult, error) {
	return e.svc.Login(e.ctx, LoginInput{
		Username: username, Password: password, Code: code,
		Client: Client{IP: testIP, UserAgent: "Mozilla/5.0 test"},
	})
}

func (e *env) loginFrom(ip, username, password string) error {
	_, err := e.svc.Login(e.ctx, LoginInput{Username: username, Password: password, Client: Client{IP: ip}})
	return err
}

// mustLogin 登录（开了两步验证时自动带上当前验证码）并返回 Principal。
func (e *env) mustLogin(u *testUser) (*LoginResult, *Principal) {
	e.t.Helper()
	code := ""
	if u.TOTPSecret != "" {
		code = e.totp(u.TOTPSecret, 0)
	}
	res, err := e.login(u.Username, u.Password, code)
	if err != nil {
		e.t.Fatalf("登录 %s: %v", u.Username, err)
	}
	p, err := e.authenticate(res.Session.Token)
	if err != nil {
		e.t.Fatal(err)
	}
	return res, p
}

// 移植自 test_login_sets_hardened_session_cookie（Cookie 属性属于 HTTP 层）和 test_session_token_is_stored_hashed。
func TestLoginReturnsSessionAndMe(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	res, err := e.login("alice", testPassword, "")
	must(t, err)
	if res.Me.User.Username != "alice" || res.Me.CSRFToken == "" || res.Me.CSRFToken != res.Session.CSRFToken {
		t.Fatalf("登录结果不对: %+v", res.Me)
	}
	if res.Session.ExpiresAt != e.clock.Now().Add(12*time.Hour).Unix() || len(res.Session.Token) != 43 {
		t.Fatalf("会话不对: %+v", res.Session)
	}
	var stored, ip, ua string
	must(t, e.conn.QueryRow(`SELECT token_hash, ip, user_agent FROM sessions WHERE id = ?`, res.Session.ID).Scan(&stored, &ip, &ua))
	if stored == res.Session.Token || stored != auth.HashToken(res.Session.Token) {
		t.Fatal("库里只应有令牌的摘要")
	}
	if ip != testIP || ua != "Mozilla/5.0 test" {
		t.Fatalf("会话的来源: %s %s", ip, ua)
	}
	p, err := e.authenticate(res.Session.Token)
	must(t, err)
	if p.UserID != alice.ID || p.CSRFToken != res.Me.CSRFToken {
		t.Fatal("用登录拿到的令牌应能加载 Principal")
	}
	var lastLogin int64
	must(t, e.conn.QueryRow(`SELECT last_login_at FROM users WHERE id = ?`, alice.ID).Scan(&lastLogin))
	if lastLogin != e.clock.Now().Unix() {
		t.Fatal("应记下最近登录时间")
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_id = ? AND outcome = 1`, alice.ID); n != 1 {
		t.Fatal("应记一次成功")
	}
	var lastIP string
	must(t, e.conn.QueryRow(`SELECT last_login_ip FROM users WHERE id = ?`, alice.ID).Scan(&lastIP))
	if lastIP != testIP {
		t.Fatalf("应记下最近登录的 IP: %q", lastIP)
	}
	if len(res.DeviceTokens) != 1 || len(res.DeviceTokens[0]) != 43 {
		t.Fatalf("登录成功应给这个浏览器发一个已识别设备的标记: %v", res.DeviceTokens)
	}
	e.expectAudit("auth.login", alice, "", "")
	if r := e.lastAudit("auth.login"); r.IP.String != testIP {
		t.Fatalf("审计的 IP: %v", r.IP)
	}
}

// 移植自 test_password_hash_is_argon2id。
func TestPasswordHashIsArgon2id(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{})
	var stored string
	must(t, e.conn.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, alice.ID).Scan(&stored))
	if !strings.HasPrefix(stored, "$argon2id$v=19$") {
		t.Fatalf("哈希格式: %s", stored)
	}
	box, _ := secret.New("iam-test-secret-key-0123456789")
	prod := New(e.conn, box, testConfig())
	if got := prod.Passwords.(*auth.Passwords).Params(); got != auth.DefaultArgon2Params() || got.Memory < 65536 || got.Time < 3 {
		t.Fatalf("默认应使用正式参数: %+v", got)
	}
}

// 移植自 test_wrong_password_and_unknown_user_look_the_same：
// 两者的状态码、代号、文案相同，都计一次失败、都写审计，并且都做了一次完整成本的密码校验。
func TestWrongPasswordAndUnknownUserLookTheSame(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})

	v0, d0, _ := e.hasher.counts()
	_, wrong := e.login("alice", "nope", "")
	v1, d1, _ := e.hasher.counts()
	_, unknown := e.login("mallory", "nope", "")
	v2, d2, _ := e.hasher.counts()

	wantErrMsg(t, wrong, 401, "invalid_credentials", "用户名或密码错误")
	wantErrMsg(t, unknown, 401, "invalid_credentials", "用户名或密码错误")
	if wrong.Error() != unknown.Error() {
		t.Fatal("两种失败的文案应完全相同")
	}
	if v1-v0 != 1 || d1-d0 != 0 {
		t.Fatalf("密码错误应做一次真实校验: verify %d dummy %d", v1-v0, d1-d0)
	}
	if v2-v1 != 0 || d2-d1 != 1 {
		t.Fatalf("用户名不存在应做一次同等成本的占位校验: verify %d dummy %d", v2-v1, d2-d1)
	}
	if e.loginFailures("alice") != 1 || e.loginFailures("mallory") != 1 {
		t.Fatal("两种失败都应计数")
	}
	rows := e.audits("auth.login_failed")
	if len(rows) != 2 {
		t.Fatalf("应有两条失败审计, got %d", len(rows))
	}
	// 操作人留空（试的人不一定是本人），被试的账号是对象；对上了账号的，详情里带它的 id。
	if rows[0].UserID.Valid || rows[0].Username.Valid || rows[0].Target.String != "alice" ||
		rows[0].Detail.String != `{"user_id":"`+strconv.FormatInt(alice.ID, 10)+`"}` {
		t.Fatalf("密码错误的审计: %+v", rows[0])
	}
	if rows[1].UserID.Valid || rows[1].Username.Valid || !strings.HasPrefix(rows[1].Target.String, "~") || rows[1].IP.String != testIP ||
		rows[1].Detail.Valid {
		t.Fatalf("用户名不存在的审计: %+v", rows[1])
	}
}

// 移植自 test_disabled_account_cannot_log_in。
func TestDisabledAccountCannotLogIn(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}, inactive: true})
	_, err := e.login("alice", testPassword, "")
	wantErrMsg(t, err, 401, "invalid_credentials", "用户名或密码错误")
	if e.loginFailures("alice") != 1 || e.count(`SELECT COUNT(*) FROM sessions`) != 0 {
		t.Fatal("停用账号登录应计失败、不发会话")
	}
	if r := e.lastAudit("auth.login_failed"); r.UserID.Valid || r.Detail.String != `{"user_id":"`+strconv.FormatInt(alice.ID, 10)+`"}` {
		t.Fatalf("审计的详情应带上账号 id、操作人留空: %+v", r)
	}
}

// 移植自 test_username_is_case_insensitive；另外用户名首尾的空白会去掉。
func TestUsernameIsCaseInsensitiveAndTrimmed(t *testing.T) {
	e := newEnv(t)
	e.makeUser("Alice", userOpts{roles: []string{"viewer"}})
	res, err := e.login("alice", testPassword, "")
	must(t, err)
	if res.Me.User.Username != "Alice" {
		t.Fatalf("应返回库里的写法: %s", res.Me.User.Username)
	}
	if _, err := e.login("  ALICE \t", testPassword, ""); err != nil {
		t.Fatal(err)
	}
	if r := e.lastAudit("auth.login"); r.Username.String != "Alice" {
		t.Fatalf("成功登录的审计记库里的用户名: %v", r.Username)
	}
}

// 移植自 test_account_locks_after_five_failures。
func TestAccountLocksAfterFiveFailures(t *testing.T) {
	e := newEnv(t)
	e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	for i := 0; i < 5; i++ {
		_, err := e.login("alice", "nope", "")
		wantErr(t, err, 401, "invalid_credentials")
	}
	_, err := e.login("alice", testPassword, "")
	wantErrMsg(t, err, 429, "too_many_attempts", "尝试次数过多，请 15 分钟后再试")
	// 被拒的这次不再计数，也不做密码校验。
	if e.loginFailures("alice") != 5 {
		t.Fatalf("失败次数 = %d", e.loginFailures("alice"))
	}
	e.clock.Advance(15 * time.Minute)
	if _, err := e.login("alice", testPassword, ""); err != nil {
		t.Fatalf("窗口过后应能登录: %v", err)
	}
}

// 移植自 test_unknown_usernames_lock_the_same_way。
func TestUnknownUsernamesLockTheSameWay(t *testing.T) {
	e := newEnv(t)
	for i := 0; i < 5; i++ {
		_, err := e.login("ghost", "nope", "")
		wantErr(t, err, 401, "invalid_credentials")
	}
	_, err := e.login("ghost", "nope", "")
	wantErr(t, err, 429, "too_many_attempts")
}

// 移植自 test_success_resets_the_per_account_counter。
func TestSuccessResetsThePerAccountCounter(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	for i := 0; i < 4; i++ {
		e.login("alice", "nope", "")
	}
	e.mustLogin(alice)
	for i := 0; i < 4; i++ {
		e.login("alice", "nope", "")
	}
	if _, err := e.login("alice", testPassword, ""); err != nil {
		t.Fatal(err)
	}
}

// 移植自 test_ip_is_throttled_across_usernames。
func TestIPIsThrottledAcrossUsernames(t *testing.T) {
	e := newEnv(t)
	e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	for i := 0; i < 20; i++ {
		e.loginFrom("6.6.6.6", "guess"+string(rune('a'+i)), "nope")
	}
	wantErr(t, e.loginFrom("6.6.6.6", "alice", testPassword), 429, "too_many_attempts")
	// 别的 IP 不受影响。
	must(t, e.loginFrom("7.7.7.7", "alice", testPassword))
}

// 格式上限：不计失败、不做密码校验。
func TestLoginInputLimits(t *testing.T) {
	e := newEnv(t)
	e.makeUser("alice", userOpts{})
	cases := []struct {
		username, password, code, msg string
	}{
		{"", testPassword, "", "请输入用户名"},
		{"alice", "", "", "请输入密码"},
		{strings.Repeat("a", 65), testPassword, "", "用户名不能超过 64 个字符"},
		{"alice", strings.Repeat("p", 257), "", "密码不能超过 256 个字符"},
		{"alice", testPassword, strings.Repeat("1", 33), "动态验证码或恢复码不能超过 32 个字符"},
	}
	v0, d0, _ := e.hasher.counts()
	for _, c := range cases {
		_, err := e.login(c.username, c.password, c.code)
		wantErrMsg(t, err, 400, "invalid_input", c.msg)
	}
	if v, d, _ := e.hasher.counts(); v != v0 || d != d0 {
		t.Fatal("格式不对的请求不应做密码校验")
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts`); n != 0 {
		t.Fatal("格式不对的请求不计失败")
	}
	// 边界值接受（中文按字符计）。
	_, err := e.login(strings.Repeat("名", 64), strings.Repeat("密", 256), strings.Repeat("1", 32))
	wantErr(t, err, 401, "invalid_credentials")
}

// gate 让校验密码停在半路：每次校验先报到（entered），再等 release 关上才继续。
// 测试据此知道"有多少个请求走到了算哈希那一步"，不靠睡觉等时间。
type gate struct {
	entered chan struct{}
	release chan struct{}
}

func newGate(n int) *gate {
	return &gate{entered: make(chan struct{}, n), release: make(chan struct{})}
}

func (g *gate) hook() {
	g.entered <- struct{}{}
	<-g.release
}

// runConcurrently 并发调 n 次 f：等每个调用都"要么已经返回、要么停在 gate 上"之后才放行 gate，
// 返回各次的错误和走到算哈希那一步的次数。
func runConcurrently(t *testing.T, g *gate, n int, f func(i int) error) ([]error, int) {
	t.Helper()
	errs := make([]error, n)
	returned := make(chan int, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			errs[i] = f(i)
			returned <- i
		}(i)
	}
	entered, done := 0, 0
	for entered+done < n {
		select {
		case <-g.entered:
			entered++
		case <-returned:
			done++
		}
	}
	close(g.release)
	for done < n {
		<-returned
		done++
	}
	return errs, entered
}

// F2：一批并发的登录里，能走到算密码哈希那一步的不超过限次（按用户名 5 次）；其余直接 429、不算哈希。
// 正确的密码混在其中也一样回答 429，429 不会成为"猜对了"的信号。
func TestConcurrentLoginsNeverExceedTheLimit(t *testing.T) {
	e := newEnv(t)
	e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	const n = 39
	g := newGate(n)
	e.hasher.onVerify = g.hook
	login := func(i int, pw string) error {
		_, err := e.svc.Login(e.ctx, LoginInput{Username: "alice", Password: pw, Client: Client{IP: "198.51.100." + strconv.Itoa(i+1)}})
		return err
	}
	errs := make([]error, n+1)
	returned := make(chan struct{}, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			errs[i] = login(i, "wrong-guess")
			returned <- struct{}{}
		}(i)
	}
	// 等每个请求"要么已经回答、要么停在算哈希那一步"。
	hashed, done := 0, 0
	for hashed+done < n {
		select {
		case <-g.entered:
			hashed++
		case <-returned:
			done++
		}
	}
	// 五个名额还占着（哈希还没算完）的时候，正确的密码也只能得到 429：429 不是"猜对了"的信号。
	// （以前这一个混在并发的请求里，偶尔会抢到名额、真的登录成功，测试就不稳定。）
	errs[n] = login(n, testPassword)
	close(g.release)
	for done < n {
		<-returned
		done++
	}
	// 同一个账号同时在算的最多 2 个（HashGate），其余直接 503 busy（以前是按用户名的限次 5 个、其余 429）。
	if hashed != 2 {
		t.Fatalf("算了 %d 次哈希, want 2（同一个账号同时在算的上限）", hashed)
	}
	counts := map[string]int{}
	for _, err := range errs {
		ae, ok := apperr.As(err)
		if !ok {
			t.Fatalf("应都失败: %v", err)
		}
		counts[ae.Code]++
	}
	if counts["busy"] != n+1-2 || counts["invalid_credentials"] != 2 || e.count(`SELECT COUNT(*) FROM sessions`) != 0 {
		t.Fatalf("结果 %v，会话 %d", counts, e.count(`SELECT COUNT(*) FROM sessions`))
	}
	if ae, _ := apperr.As(errs[n]); ae.Code != "busy" {
		t.Fatalf("正确的密码：%v", errs[n])
	}
}

// F2：同一个 IP 一次发几百个登录（各用不同的用户名），算哈希的次数不超过按 IP 的限次（20）。
func TestConcurrentLoginsFromOneIPHashAtMostTheIPLimit(t *testing.T) {
	e := newEnv(t)
	g := newGate(300)
	e.hasher.onVerify = g.hook
	_, hashed := runConcurrently(t, g, 300, func(i int) error {
		_, err := e.svc.Login(e.ctx, LoginInput{Username: "ghost" + strconv.Itoa(i), Password: "x", Client: Client{IP: "203.0.113.7"}})
		return err
	})
	if hashed != 20 {
		t.Fatalf("一个 IP 并发 300 个登录算了 %d 次哈希, want 20", hashed)
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts WHERE outcome = 0`); n != 20 {
		t.Fatalf("记下的失败 = %d, want 20", n)
	}
}

// 哈希排队太多时，陌生设备的登录直接回答 503 busy（带等多久），不计失败。
func TestLoginAnswersBusyWhenTheHashQueueIsFull(t *testing.T) {
	e := newEnv(t)
	e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	e.svc.Passwords = busyHasher{e.svc.Passwords}
	_, err := e.login("alice", "nope", "")
	wantErrMsg(t, err, 503, "busy", "服务器正忙")
	var re *RetryError
	if !errors.As(err, &re) || re.RetryAfterSeconds() != 2 {
		t.Fatalf("应带着等多久: %v", err)
	}
	if n := e.count(`SELECT COUNT(*) FROM login_attempts`); n != 0 {
		t.Fatalf("没校验的尝试不计数, got %d 条", n)
	}
}

// busyHasher 的 Try 系列总是回答排满了。
type busyHasher struct{ PasswordHasher }

func (busyHasher) TryVerify(context.Context, string, string) (bool, error) {
	return false, auth.ErrBusy
}
func (busyHasher) TryVerifyDummy(context.Context, string) error { return auth.ErrBusy }

// F1：陌生人把用户名锁住之后，账号的主人在登录过的浏览器上（带着已识别设备的标记）照样能登录。
func TestRecognizedDeviceIsNotLockedOutByStrangers(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	res, _ := e.mustLogin(boss)
	tokens := res.DeviceTokens
	e.clock.Advance(time.Minute)
	for i := 0; i < 5; i++ {
		e.loginFrom("203.0.113.9", "boss", "nope")
	}
	_, err := e.login("boss", boss.Password, e.totp(boss.TOTPSecret, 0))
	wantErr(t, err, 429, "too_many_attempts")
	// 带着标记：不受按用户名锁定的影响（换个 IP 也一样）。
	login := func(password, code string, toks []string) (*LoginResult, error) {
		return e.svc.Login(e.ctx, LoginInput{Username: "boss", Password: password, Code: code, DeviceTokens: toks,
			Client: Client{IP: "192.0.2.50", UserAgent: "owner"}})
	}
	again, err := login(boss.Password, e.totp(boss.TOTPSecret, 0), tokens)
	if err != nil {
		t.Fatalf("已识别设备应能登录: %v", err)
	}
	if len(again.DeviceTokens) != 1 || again.DeviceTokens[0] != tokens[0] {
		t.Fatalf("同一个浏览器再登录应沿用标记: %v", again.DeviceTokens)
	}
	e.expectAudit("auth.login", boss, "", `{"second_factor":"totp","device":"recognized"}`)
	// 别的账号的标记、编出来的标记都不算。
	other := e.makeUser("other", userOpts{roles: []string{"viewer"}})
	otherRes, _ := e.mustLogin(other)
	e.clock.Advance(time.Minute)
	_, err = login(boss.Password, e.totp(boss.TOTPSecret, 0), otherRes.DeviceTokens)
	wantErr(t, err, 429, "too_many_attempts")
	_, err = login(boss.Password, e.totp(boss.TOTPSecret, 0), []string{auth.NewToken()})
	wantErr(t, err, 429, "too_many_attempts")
	// 标记自己的失败次数也有上限：5 次之后这个标记也被锁。
	for i := 0; i < 5; i++ {
		_, err := login("nope", "", tokens)
		wantErr(t, err, 401, "invalid_credentials")
	}
	_, err = login(boss.Password, e.totp(boss.TOTPSecret, 1), tokens)
	wantErr(t, err, 429, "too_many_attempts")
	if r := e.lastAudit("auth.device_locked"); r.Target.String != "boss" {
		t.Fatalf("标记被锁应写审计: %+v", r)
	}
}

// F1：被锁的回答和"标记对这个用户名无效"时一模一样，没法借标记试探用户名。
func TestDeviceTokensDoNotRevealUsernames(t *testing.T) {
	e := newEnv(t)
	mine := e.makeUser("mine", userOpts{roles: []string{"viewer"}})
	res, _ := e.mustLogin(mine)
	e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	for _, name := range []string{"alice", "ghost"} {
		for i := 0; i < 5; i++ {
			e.loginFrom("203.0.113.9", name, "nope")
		}
	}
	var msgs []string
	for _, name := range []string{"alice", "ghost"} {
		_, err := e.svc.Login(e.ctx, LoginInput{Username: name, Password: "nope", DeviceTokens: res.DeviceTokens,
			Client: Client{IP: "192.0.2.60"}})
		ae := wantErr(t, err, 429, "too_many_attempts")
		msgs = append(msgs, ae.Message)
	}
	if msgs[0] != msgs[1] {
		t.Fatalf("存在和不存在的用户名回答不同: %q / %q", msgs[0], msgs[1])
	}
}

// F1：改密码、管理员重置密码之后，以前发出的标记全部作废。
func TestPasswordChangesRevokeDeviceTokens(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	res, p := e.mustLogin(alice)
	_, err := e.svc.ChangePassword(e.ctx, p, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: goodNewPassword})
	must(t, err)
	if d, _ := e.svc.Devices.Match(e.ctx, e.conn, alice.ID, res.DeviceTokens); d != nil {
		t.Fatal("改密码后旧标记应作废")
	}
	alice.Password = goodNewPassword
	res, _ = e.mustLogin(alice)
	admin := e.makeUser("root", userOpts{roles: []string{"admin"}, totp: true})
	_, ap := e.mustLogin(admin)
	_, err = e.svc.ResetPassword(e.ctx, e.confirm(ap), alice.ID)
	must(t, err)
	if d, _ := e.svc.Devices.Match(e.ctx, e.conn, alice.ID, res.DeviceTokens); d != nil {
		t.Fatal("管理员重置密码后旧标记应作废")
	}
}

// F1：管理员在后台看得出账号正在被撞：锁到什么时候、最近 24 小时失败了几次；锁定开始时写审计。
func TestAdminsCanSeeAnAccountUnderAttack(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	admin := e.makeUser("root", userOpts{roles: []string{"admin"}, totp: true})
	_, ap := e.mustLogin(admin)
	for i := 0; i < 5; i++ {
		e.loginFrom("203.0.113.9", "alice", "nope")
	}
	v, err := e.svc.userView(e.ctx, e.conn, alice.ID)
	must(t, err)
	if !v.Locked || v.LockedUntil == nil || *v.LockedUntil != e.clock.Now().Add(15*time.Minute).Unix() || v.FailedLogins24h != 5 {
		t.Fatalf("锁定情况: %+v", v)
	}
	if r := e.lastAudit("auth.user_locked"); r.Target.String != "alice" || r.IP.String != "203.0.113.9" ||
		r.Detail.String != `{"until":`+strconv.FormatInt(*v.LockedUntil, 10)+`}` {
		t.Fatalf("锁定的审计: %+v", r)
	}
	if n := len(e.audits("auth.user_locked")); n != 1 {
		t.Fatalf("一次锁定只写一行审计, got %d", n)
	}
	must(t, e.svc.UnlockUser(e.ctx, e.confirm(ap), alice.ID))
	if e.blocked("alice", "198.51.100.1") != nil {
		t.Fatal("解锁后应能登录")
	}
}

// 校验密码期间密码被改了（改密码会让全部会话失效）：旧密码不能再换来新会话。
func TestLoginFailsIfThePasswordChangedDuringVerification(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	e.hasher.onVerify = func() {
		e.hasher.onVerify = nil
		hash, err := e.svc.Passwords.Hash(e.ctx, goodNewPassword)
		must(t, err)
		_, err = e.conn.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, hash, alice.ID)
		must(t, err)
	}
	_, err := e.login("alice", testPassword, "")
	wantErr(t, err, 401, "invalid_credentials")
	if e.count(`SELECT COUNT(*) FROM sessions`) != 0 {
		t.Fatal("不应发会话")
	}
}

// 校验密码期间账号被停用：同样按失败处理。
func TestLoginFailsIfTheAccountWasDisabledDuringVerification(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	e.hasher.onVerify = func() {
		_, err := e.conn.Exec(`UPDATE users SET is_active = 0 WHERE id = ?`, alice.ID)
		must(t, err)
	}
	_, err := e.login("alice", testPassword, "")
	wantErr(t, err, 401, "invalid_credentials")
	if e.loginFailures("alice") != 1 {
		t.Fatal("应计一次失败")
	}
}

// 旧参数（参数调整之前生成）的哈希在登录成功时按当前参数重算。
func TestLoginRehashesOutdatedHashes(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	old := auth.NewPasswords(12, 1, auth.Argon2Params{Time: 2, Memory: 2048, Threads: 1, SaltLen: 16, KeyLen: 32})
	oldHash, err := old.Hash(e.ctx, testPassword)
	must(t, err)
	_, err = e.conn.Exec(`UPDATE users SET password_hash = ? WHERE id = ?`, oldHash, alice.ID)
	must(t, err)

	// 密码错时不重算。
	e.login("alice", "nope", "")
	var stored string
	must(t, e.conn.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, alice.ID).Scan(&stored))
	if stored != oldHash {
		t.Fatal("登录失败时不应改哈希")
	}

	e.mustLogin(alice)
	must(t, e.conn.QueryRow(`SELECT password_hash FROM users WHERE id = ?`, alice.ID).Scan(&stored))
	if stored == oldHash || e.svc.Passwords.NeedsRehash(stored) {
		t.Fatalf("应按当前参数重算: %s", stored)
	}
	e.clock.Advance(time.Minute)
	e.mustLogin(alice)
}

// ---- 两步验证登录（移植自 test_totp.py）----

// 移植自 test_login_asks_for_the_code_once_password_is_right。
func TestLoginAsksForTheCodeOncePasswordIsRight(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, err := e.login("boss", testPassword, "")
	wantErrMsg(t, err, 401, "totp_required", "请输入动态验证码")
	if e.loginFailures("boss") != 0 || e.count(`SELECT COUNT(*) FROM sessions`) != 0 || len(e.audits("auth.login_failed")) != 0 {
		t.Fatal("缺验证码不计失败、不发会话、不写失败审计")
	}

	_, err = e.login("boss", testPassword, e.wrongTOTP(boss.TOTPSecret))
	wantErrMsg(t, err, 401, "invalid_totp", "验证码不正确")
	if e.loginFailures("boss") != 1 || e.count(`SELECT COUNT(*) FROM sessions`) != 0 {
		t.Fatal("验证码错误应计失败、不发会话")
	}
	e.expectAudit("auth.login_failed", nil, "boss", `{"reason":"totp","user_id":"`+strconv.FormatInt(boss.ID, 10)+`"}`)
	if r := e.lastAudit("auth.login_failed"); r.UserID.Valid || r.Username.Valid {
		t.Fatalf("操作人应留空：%+v", r)
	}

	_, p := e.mustLogin(boss)
	must(t, p.Require("admin.users"))
	e.expectAudit("auth.login", boss, "", `{"second_factor":"totp"}`)
}

// 缺验证码的回应不计入失败次数：密码对的人反复提交不会把自己锁住。
func TestMissingCodeIsNeverCountedAsAFailure(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	for i := 0; i < 10; i++ {
		_, err := e.login("boss", testPassword, "")
		wantErr(t, err, 401, "totp_required")
	}
	if b := e.blocked("boss", testIP); b != nil || e.loginFailures("boss") != 0 {
		t.Fatal("缺验证码不应计失败")
	}
	e.mustLogin(boss)
}

// 移植自 test_wrong_password_never_reveals_totp。
func TestWrongPasswordNeverRevealsTOTP(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, err := e.login("boss", "nope", "")
	wantErr(t, err, 401, "invalid_credentials")
	_, err = e.login("boss", "nope", e.wrongTOTP(boss.TOTPSecret))
	wantErr(t, err, 401, "invalid_credentials")
	_, err = e.login("boss", "nope", e.totp(boss.TOTPSecret, 0))
	wantErr(t, err, 401, "invalid_credentials")
}

// 移植自 test_wrong_codes_count_toward_lockout。
func TestWrongCodesCountTowardLockout(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	wrong := e.wrongTOTP(boss.TOTPSecret)
	for i := 0; i < 5; i++ {
		_, err := e.login("boss", testPassword, wrong)
		wantErr(t, err, 401, "invalid_totp")
	}
	_, err := e.login("boss", testPassword, e.totp(boss.TOTPSecret, 0))
	wantErr(t, err, 429, "too_many_attempts")
}

// 移植自 test_a_code_cannot_be_replayed。
func TestACodeCannotBeReplayed(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	code := e.totp(boss.TOTPSecret, 0)
	if _, err := e.login("boss", testPassword, code); err != nil {
		t.Fatal(err)
	}
	// 同一组再交一次：不接受（防重放），回答"已使用过"、不计失败（评审 L1）。
	_, err := e.login("boss", testPassword, code)
	wantErrMsg(t, err, 400, "totp_code_reused", "此动态验证码已使用过")
	if e.loginFailures("boss") != 0 {
		t.Fatal("刚用过的那一组不算输错")
	}
	// 更早的时间步也不再接受（不是最后一次被接受的那一组，照常是输错）；下一个时间步可以。
	_, err = e.login("boss", testPassword, e.totp(boss.TOTPSecret, -1))
	wantErr(t, err, 401, "invalid_totp")
	if _, err := e.login("boss", testPassword, e.totp(boss.TOTPSecret, 1)); err != nil {
		t.Fatal(err)
	}
}

// insertRecoveryCodes 给账号发一套恢复码（与 TOTPEnable 用同一个函数），返回明文。
func (e *env) insertRecoveryCodes(userID int64) []string {
	e.t.Helper()
	tx, err := e.conn.BeginTx(e.ctx, nil)
	must(e.t, err)
	codes, err := e.svc.issueRecoveryCodes(e.ctx, tx, userID)
	must(e.t, err)
	must(e.t, tx.Commit())
	return codes
}

// 移植自 test_recovery_code_works_once：恢复码不分大小写、可以不带短横线，用过一次就作废。
func TestRecoveryCodeWorksOnce(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	codes := e.insertRecoveryCodes(boss.ID)
	if len(codes) != 10 {
		t.Fatal(len(codes))
	}
	if _, err := e.login("boss", testPassword, strings.ToUpper(codes[0])); err != nil {
		t.Fatal(err)
	}
	e.expectAudit("auth.login", boss, "", `{"second_factor":"recovery"}`)
	_, err := e.login("boss", testPassword, codes[0])
	// 恢复码不对时单说恢复码；用过的和不存在的说法一样。
	wantErrMsg(t, err, 401, "invalid_recovery_code", "恢复码不正确或已使用")
	if _, err := e.login("boss", testPassword, " "+strings.ReplaceAll(codes[1], "-", "")+" "); err != nil {
		t.Fatalf("去掉短横线、带空白的恢复码也应接受: %v", err)
	}
	if n := e.count(`SELECT COUNT(*) FROM user_recovery_codes WHERE user_id = ? AND used_at IS NOT NULL`, boss.ID); n != 2 {
		t.Fatalf("用掉的恢复码 = %d", n)
	}
	// 别人的恢复码不能用。
	other := e.makeUser("other", userOpts{roles: []string{"admin"}, totp: true})
	otherCodes := e.insertRecoveryCodes(other.ID)
	_, err = e.login("boss", testPassword, otherCodes[0])
	wantErr(t, err, 401, "invalid_recovery_code")
	e.expectAudit("auth.login_failed", nil, "boss", `{"reason":"recovery","user_id":"`+strconv.FormatInt(boss.ID, 10)+`"}`)
}
