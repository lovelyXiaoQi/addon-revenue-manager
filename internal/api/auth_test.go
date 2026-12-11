package api

import (
	"encoding/base64"
	"image/png"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/auth"
	"arris/internal/iam"
)

func TestLoginSuccessReturnsMeAndSession(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("alice", userOpts{roles: []string{"member"}, member: memberWalter})
	c := h.client()
	r := c.post("/api/auth/login", map[string]string{"username": "alice", "password": testPassword})
	r.wantStatus(http.StatusOK)

	var raw map[string]any
	r.decode(&raw)
	if len(raw) != 4 || raw["user"] == nil || raw["permissions"] == nil || raw["csrf_token"] == nil || raw["password_policy"] == nil {
		t.Fatalf("响应应恰好是 user、permissions、csrf_token、password_policy（不能有 $schema 之类的字段）：%s", r.body)
	}
	if pp := raw["password_policy"].(map[string]any); pp["min_length"] != float64(12) || pp["max_length"] != float64(128) ||
		pp["min_score"] != float64(3) {
		t.Fatalf("密码规则：%v", pp)
	}
	var me iam.Me
	r.decode(&me)
	if me.User.ID != u.ID || me.User.Username != "alice" || me.User.MemberName == nil || *me.User.MemberName != "小明" ||
		me.User.MustChangePassword || me.User.TOTPEnabled || me.User.TOTPRequired {
		t.Fatalf("user：%+v", me.User)
	}
	// 默认的「成员」角色（0015 起多了准备、提交和看自己的提交）。
	if !slices.Equal(me.Permissions, []string{"balance.view.own", "income.view.own", "payments.view.own", "uploads.submit",
		"uploads.view.own"}) {
		t.Fatalf("permissions：%v", me.Permissions)
	}
	if c.token == "" || len(me.CSRFToken) != 43 || me.CSRFToken == c.token {
		t.Fatal("应写入会话 Cookie 并给出单独的 CSRF 令牌")
	}
	// 会话记下了来访 IP 和浏览器标识；库里只有令牌的哈希。
	if h.count(`SELECT COUNT(*) FROM sessions WHERE user_id = ? AND ip = '192.0.2.10' AND token_hash = ?`,
		u.ID, auth.HashToken(c.token)) != 1 {
		t.Fatal("会话记录不对")
	}
	// 用这个 Cookie 取当前用户，CSRF 令牌不变。
	var again iam.Me
	c.get("/api/auth/me").wantStatus(http.StatusOK).decode(&again)
	if again.CSRFToken != me.CSRFToken || again.User.ID != u.ID {
		t.Fatalf("me：%+v", again)
	}
}

func TestLoginFailures(t *testing.T) {
	h := newHarness(t)
	h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	c := h.client()
	login := func(password string) *response {
		return c.post("/api/auth/login", map[string]string{"username": "alice", "password": password})
	}
	login("nope").wantError(http.StatusUnauthorized, "invalid_credentials")
	if c.token != "" {
		t.Fatal("失败的登录不该写 Cookie")
	}
	// 空的、太长的输入由 iam 检查：400 invalid_input。
	c.post("/api/auth/login", map[string]string{"username": "", "password": "x"}).wantError(http.StatusBadRequest, "invalid_input")
	c.post("/api/auth/login", map[string]string{"username": strings.Repeat("a", 65), "password": "x"}).
		wantError(http.StatusBadRequest, "invalid_input")
	// test_account_locks_after_five_failures：再错 4 次（共 5 次）后连正确的密码也是 429。
	for range 4 {
		login("nope").wantError(http.StatusUnauthorized, "invalid_credentials")
	}
	e := login(testPassword).wantError(http.StatusTooManyRequests, "too_many_attempts")
	if e.Detail != "尝试次数过多，请 15 分钟后再试" {
		t.Fatalf("文案：%s", e.Detail)
	}
	// 15 分钟后恢复。
	h.clock.Advance(16 * time.Minute)
	login(testPassword).wantStatus(http.StatusOK)
}

// test_ip_is_throttled_across_usernames：按来访 IP 计数，经过 HTTP 层算出的 IP。
func TestIPIsThrottledAcrossUsernames(t *testing.T) {
	h := newHarness(t)
	h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	attacker := h.client()
	for i := range 20 {
		attacker.post("/api/auth/login", map[string]string{"username": "guess" + string(rune('a'+i)), "password": "nope"})
	}
	attacker.post("/api/auth/login", map[string]string{"username": "alice", "password": testPassword}).
		wantError(http.StatusTooManyRequests, "too_many_attempts")
	// 别的 IP 不受影响。
	other := h.client()
	other.remoteAddr = "198.51.100.7:5000"
	other.post("/api/auth/login", map[string]string{"username": "alice", "password": testPassword}).wantStatus(http.StatusOK)
}

func TestLoginWithTwoFactor(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	c := h.client()
	body := map[string]string{"username": "frank", "password": testPassword}
	e := c.post("/api/auth/login", body).wantError(http.StatusUnauthorized, "totp_required")
	if e.Detail != "请输入动态验证码" || c.token != "" {
		t.Fatalf("没带验证码：%+v", e)
	}
	body["code"] = "000000"
	if h.totp(u.TOTPSecret) == "000000" {
		body["code"] = "111111"
	}
	c.post("/api/auth/login", body).wantError(http.StatusUnauthorized, "invalid_totp")
	if c.token != "" {
		t.Fatal("验证码错误不该写 Cookie")
	}
	me := c.login(u)
	if !me.User.TOTPEnabled || !me.User.TOTPRequired {
		t.Fatalf("me：%+v", me.User)
	}
	c.get("/api/admin/users").wantStatus(http.StatusOK)
}

// test_password_change_signs_out_everywhere_else：改密码后旧 Cookie 失效、新 Cookie 可用，CSRF 令牌也换了。
func TestPasswordChangeReplacesTheSession(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	other := h.loggedIn(u)
	c := h.loggedIn(u)
	oldToken, oldCSRF := c.token, c.csrf

	r := c.post("/api/auth/password", map[string]string{"current_password": testPassword, "new_password": goodNewPassword})
	r.wantStatus(http.StatusOK)
	var me iam.Me
	r.decode(&me)
	ck := r.sessionCookie(h.cfg.SessionCookieName())
	if ck == nil || ck.Value == oldToken || ck.MaxAge != 43200 || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode {
		t.Fatalf("应换上新的会话 Cookie：%v", r.header.Values("Set-Cookie"))
	}
	if me.CSRFToken == oldCSRF || me.User.MustChangePassword {
		t.Fatalf("me：%+v", me)
	}
	// 旧 Cookie（包括另一处登录）都失效。
	stale := h.client()
	stale.token = oldToken
	stale.get("/api/auth/me").wantError(http.StatusUnauthorized, "not_authenticated")
	other.get("/api/auth/me").wantError(http.StatusUnauthorized, "not_authenticated")
	// 新 Cookie 可用；写请求要用新的 CSRF 令牌。
	c.get("/api/auth/me").wantStatus(http.StatusOK)
	c.csrf = oldCSRF
	c.post("/api/auth/sessions/revoke-others", nil).wantError(http.StatusForbidden, "csrf_failed")
	c.csrf = me.CSRFToken
	c.post("/api/auth/sessions/revoke-others", nil).wantStatus(http.StatusOK)
	// 新密码能登录，旧的不能。
	h.client().post("/api/auth/login", map[string]string{"username": "alice", "password": testPassword}).
		wantError(http.StatusUnauthorized, "invalid_credentials")
	u.Password = goodNewPassword
	h.loggedIn(u)
}

// test_password_policy / test_wrong_current_password_is_rejected_and_counted：iam 的错误原样返回。
func TestPasswordChangeErrors(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	for weak, reason := range map[string]string{
		"short": "至少", "alice-is-great-2026": "用户名", "password1234": "容易被猜到", testPassword: "相同",
	} {
		e := c.post("/api/auth/password", map[string]string{"current_password": testPassword, "new_password": weak}).
			wantError(http.StatusBadRequest, "weak_password")
		if !strings.Contains(e.Detail, reason) {
			t.Fatalf("%s：%s", weak, e.Detail)
		}
	}
	for range 5 {
		c.post("/api/auth/password", map[string]string{"current_password": "nope", "new_password": goodNewPassword}).
			wantError(http.StatusBadRequest, "invalid_password")
	}
	c.post("/api/auth/password", map[string]string{"current_password": testPassword, "new_password": goodNewPassword}).
		wantError(http.StatusTooManyRequests, "too_many_attempts")
}

// 退出后 Cookie 被清除（属性与写入时一致，__Host- Cookie 才删得掉），会话不可再用。
func TestLogoutClearsTheCookie(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	token := c.token
	r := c.post("/api/auth/logout", nil)
	r.wantStatus(http.StatusOK)
	var ok okBody
	r.decode(&ok)
	ck := r.sessionCookie("__Host-arris_session")
	if !ok.OK || ck == nil || ck.Value != "" || ck.MaxAge >= 0 || !ck.Secure || !ck.HttpOnly || ck.Path != "/" ||
		ck.SameSite != http.SameSiteStrictMode || ck.Domain != "" {
		t.Fatalf("Set-Cookie：%v", r.header.Values("Set-Cookie"))
	}
	if raw := r.header.Get("Set-Cookie"); !strings.Contains(raw, "Max-Age=0") || !strings.Contains(raw, "Expires=Thu, 01 Jan 1970") {
		t.Fatalf("Set-Cookie：%s", raw)
	}
	if h.count(`SELECT COUNT(*) FROM sessions WHERE token_hash = ?`, auth.HashToken(token)) != 0 {
		t.Fatal("会话应已删除")
	}
}

// test_initial_password_must_be_changed_first 等：受限会话只能用登录、退出、当前用户、改密码、两步验证的 setup 和 enable。
func TestRestrictedSessionsReachOnlyTheSetupEndpoints(t *testing.T) {
	h := newHarness(t)
	// 还没改初始密码的管理员。
	fresh := h.loggedIn(h.makeUser("fresh", userOpts{roles: []string{"admin"}, mustChange: true}))
	for _, req := range []struct{ method, path, body string }{
		{"GET", "/api/auth/sessions", ""}, {"POST", "/api/auth/sessions/revoke-others", ""},
		{"DELETE", "/api/auth/sessions/1", ""}, {"POST", "/api/auth/totp/disable", `{"password": "x", "code": "123456"}`},
		{"POST", "/api/auth/totp/recovery-codes", `{"password": "x", "code": "123456"}`}, {"GET", "/api/admin/users", ""},
		{"GET", "/api/admin/roles", ""}, {"GET", "/api/admin/audit", ""}, {"GET", "/api/auth/permission-nodes", ""},
		{"POST", "/api/admin/users/1/unlock", ""},
		// 绑定两步验证的两个接口允许受限会话进来，但 iam 要求先改初始密码。
		{"POST", "/api/auth/totp/setup", `{"password": "` + testPassword + `"}`}, {"POST", "/api/auth/totp/enable", `{"code": "123456"}`},
	} {
		var body any
		if req.body != "" {
			body = req.body
		}
		fresh.do(req.method, req.path, body).wantError(http.StatusForbidden, "password_change_required")
	}
	// 没权限的接口在校验参数之前就拒绝：乱写的请求体也是 403，不是 400。
	fresh.do(http.MethodPost, "/api/auth/totp/disable", `{"nonsense": true}`).wantError(http.StatusForbidden, "password_change_required")
	fresh.get("/api/auth/me").wantStatus(http.StatusOK)

	// 改过密码、还没绑定两步验证的管理员：能绑定，其余仍然不行。
	setup := h.makeUser("setup", userOpts{roles: []string{"admin"}})
	c := h.loggedIn(setup)
	for _, req := range []struct{ method, path string }{
		{"GET", "/api/auth/sessions"}, {"POST", "/api/auth/totp/disable"}, {"GET", "/api/admin/users"},
		{"GET", "/api/auth/permission-nodes"}, {"GET", "/api/admin/audit"},
	} {
		c.do(req.method, req.path, nil).wantError(http.StatusForbidden, "totp_setup_required")
	}
	var me iam.Me
	c.get("/api/auth/me").wantStatus(http.StatusOK).decode(&me)
	if !me.User.TOTPRequired || me.User.TOTPEnabled {
		t.Fatalf("me：%+v", me.User)
	}

	var started totpSetupBody
	c.post("/api/auth/totp/setup", map[string]string{"password": testPassword}).wantStatus(http.StatusOK).decode(&started)
	var codes iam.RecoveryCodes
	code, err := auth.TOTPCode(started.Secret, auth.TOTPStep(h.clock.Now()))
	if err != nil {
		t.Fatal(err)
	}
	c.post("/api/auth/totp/enable", map[string]string{"code": code}).wantStatus(http.StatusOK).decode(&codes)
	if len(codes.Codes) != auth.RecoveryCodeCount {
		t.Fatalf("恢复码：%v", codes.Codes)
	}
	// 绑定之后是完整会话。
	c.get("/api/admin/users").wantStatus(http.StatusOK)

	// 退出对受限会话也可用。
	fresh.post("/api/auth/logout", nil).wantStatus(http.StatusOK)
}

func TestTOTPSetupReturnsAScannableQRCode(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	c := h.loggedIn(u)
	var s totpSetupBody
	c.post("/api/auth/totp/setup", map[string]string{"password": testPassword}).wantStatus(http.StatusOK).decode(&s)
	if len(s.Secret) != 32 || s.OTPAuthURI != auth.TOTPURIWithIssuer(s.Secret, "alice", "组件管理平台") {
		t.Fatalf("setup：%+v", s)
	}
	b64, ok := strings.CutPrefix(s.QRCode, "data:image/png;base64,")
	if !ok {
		t.Fatalf("二维码应是 PNG data URI：%.40s", s.QRCode)
	}
	raw, err := base64.StdEncoding.DecodeString(b64)
	if err != nil {
		t.Fatal(err)
	}
	img, err := png.Decode(strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	if b := img.Bounds(); b.Dx() != qrSize || b.Dy() != qrSize {
		t.Fatalf("二维码尺寸：%v", b)
	}
	// 密码错误：iam 的错误原样返回。
	c.post("/api/auth/totp/setup", map[string]string{"password": "nope"}).wantError(http.StatusBadRequest, "invalid_password")
	// 还没 setup 就 enable：另一个账号。
	c2 := h.loggedIn(h.makeUser("bob", userOpts{roles: []string{"viewer"}}))
	c2.post("/api/auth/totp/enable", map[string]string{"code": "123456"}).wantError(http.StatusBadRequest, "totp_not_started")
}

// 开始绑定时给出还剩几秒（expires_in，按服务器时钟）；确认时没有能用的待绑定密钥，代号都是 totp_not_started，
// 说明按情况给：没生成过、在别的会话里生成的、过期了。
func TestTOTPSetupExpiresInAndNotStartedReasons(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	c := h.loggedIn(u)
	other := h.loggedIn(u) // 同一个账号的另一个会话
	var s totpSetupBody
	r := c.post("/api/auth/totp/setup", map[string]string{"password": testPassword}).wantStatus(http.StatusOK)
	r.decode(&s)
	if s.ExpiresIn != int64(iam.TOTPPendingTTL/time.Second) || s.ExpiresAt != h.clock.Now().Unix()+s.ExpiresIn ||
		!strings.Contains(string(r.body), `"expires_in":`) {
		t.Fatalf("%s", r.body)
	}
	code, err := auth.TOTPCode(s.Secret, auth.TOTPStep(h.clock.Now()))
	if err != nil {
		t.Fatal(err)
	}
	if e := other.post("/api/auth/totp/enable", map[string]string{"code": code}).wantError(http.StatusBadRequest, "totp_not_started"); !strings.Contains(e.Detail, "不是在当前会话中生成的") {
		t.Fatalf("别的会话：%s", e.Detail)
	}
	h.clock.Advance(iam.TOTPPendingTTL + time.Second)
	code, _ = auth.TOTPCode(s.Secret, auth.TOTPStep(h.clock.Now()))
	if e := c.post("/api/auth/totp/enable", map[string]string{"code": code}).wantError(http.StatusBadRequest, "totp_not_started"); !strings.Contains(e.Detail, "已过期") {
		t.Fatalf("过期：%s", e.Detail)
	}
	bob := h.loggedIn(h.makeUser("bob", userOpts{roles: []string{"viewer"}}))
	if e := bob.post("/api/auth/totp/enable", map[string]string{"code": "123456"}).wantError(http.StatusBadRequest, "totp_not_started"); e.Detail != "请先生成二维码" {
		t.Fatalf("没生成过：%s", e.Detail)
	}
}

func TestTOTPDisableAndRecoveryCodes(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("alice", userOpts{roles: []string{"viewer"}, totp: true})
	c := h.loggedIn(u)

	var codes iam.RecoveryCodes
	c.post("/api/auth/totp/recovery-codes", map[string]string{"password": testPassword, "code": h.totp(u.TOTPSecret)}).
		wantStatus(http.StatusOK).decode(&codes)
	if len(codes.Codes) != auth.RecoveryCodeCount {
		t.Fatalf("恢复码：%v", codes)
	}
	h.clock.Advance(30 * time.Second)
	c.post("/api/auth/totp/disable", map[string]string{"password": testPassword, "code": "000000"}).
		wantError(http.StatusBadRequest, "invalid_totp")
	// 用恢复码关掉。
	c.post("/api/auth/totp/disable", map[string]string{"password": testPassword, "code": codes.Codes[0]}).wantStatus(http.StatusOK)
	c.post("/api/auth/totp/disable", map[string]string{"password": testPassword, "code": "123456"}).
		wantError(http.StatusBadRequest, "totp_not_enabled")

	// 管理账号不能关。
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	ca := h.loggedIn(admin)
	ca.post("/api/auth/totp/disable", map[string]string{"password": testPassword, "code": h.totp(admin.TOTPSecret)}).
		wantError(http.StatusBadRequest, "totp_mandatory")
}

// test_list_and_revoke_own_sessions / test_cannot_revoke_someone_elses_session
func TestOwnSessions(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	other := h.loggedIn(u)
	c := h.loggedIn(u)
	var list []iam.SessionView
	c.get("/api/auth/sessions").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 2 || (list[0].Current == list[1].Current) {
		t.Fatalf("会话列表：%+v", list)
	}
	c.post("/api/auth/sessions/revoke-others", nil).wantStatus(http.StatusOK)
	other.get("/api/auth/me").wantError(http.StatusUnauthorized, "not_authenticated")
	c.get("/api/auth/me").wantStatus(http.StatusOK)

	// 别人的会话：404，不透露是否存在。
	bob := h.loggedIn(h.makeUser("bob", userOpts{roles: []string{"viewer"}}))
	var bobs []iam.SessionView
	bob.get("/api/auth/sessions").decode(&bobs)
	e := c.delete("/api/auth/sessions/"+itoa(bobs[0].ID)).wantError(http.StatusNotFound, "not_found")
	if e.Detail != "会话不存在" {
		t.Fatalf("文案：%s", e.Detail)
	}
	bob.get("/api/auth/me").wantStatus(http.StatusOK)
	// 参数不是数字：400。
	c.delete("/api/auth/sessions/abc").wantError(http.StatusBadRequest, "invalid_input")

	// 吊销另一个自己的会话：不动 Cookie。
	third := h.loggedIn(u)
	c.get("/api/auth/sessions").decode(&list)
	var thirdID, currentID int64
	for _, s := range list {
		if s.Current {
			currentID = s.ID
		} else {
			thirdID = s.ID
		}
	}
	r := c.delete("/api/auth/sessions/" + itoa(thirdID))
	r.wantStatus(http.StatusOK)
	if len(r.header.Values("Set-Cookie")) != 0 {
		t.Fatal("吊销别的会话不该动当前 Cookie")
	}
	third.get("/api/auth/me").wantError(http.StatusUnauthorized, "not_authenticated")
	// 吊销当前会话：同时清除 Cookie。
	r = c.delete("/api/auth/sessions/" + itoa(currentID))
	r.wantStatus(http.StatusOK)
	if ck := r.sessionCookie(h.cfg.SessionCookieName()); ck == nil || ck.MaxAge >= 0 {
		t.Fatalf("吊销当前会话应清除 Cookie：%v", r.header.Values("Set-Cookie"))
	}
}

// 读请求不需要 CSRF 令牌；写请求不带令牌在路由之前就被拒（连 404 都不会走到）。
func TestCSRFOnlyForWrites(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	csrf := c.csrf
	c.csrf = ""
	c.get("/api/auth/me").wantStatus(http.StatusOK)
	c.get("/api/auth/sessions").wantStatus(http.StatusOK)
	c.do(http.MethodHead, "/api/auth/me", nil).wantStatus(http.StatusOK)
	for _, m := range []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete} {
		c.do(m, "/api/auth/sessions/revoke-others", nil).wantError(http.StatusForbidden, "csrf_failed")
		c.do(m, "/api/no/such/thing", nil).wantError(http.StatusForbidden, "csrf_failed")
	}
	// 令牌放在别的头或查询串里都不算。
	c.post("/api/auth/sessions/revoke-others?csrf_token="+csrf, nil, func(r *http.Request) { r.Header.Set("X-CSRF", csrf) }).
		wantError(http.StatusForbidden, "csrf_failed")
	// 登录请求没有会话，只过来源检查：带着别人的 Cookie 也不需要令牌。
	h.makeUser("bob", userOpts{roles: []string{"viewer"}})
	c.post("/api/auth/login", map[string]string{"username": "bob", "password": testPassword}).wantStatus(http.StatusOK)
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }
