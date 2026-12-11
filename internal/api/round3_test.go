package api

import (
	"net/http"
	"testing"
	"time"
)

// 本文件是身份确认与第二因素限次独立评审（4519a0f）在 HTTP 这一层的回归测试：H1、H2、M1、L1、L2、L5。
// 评审的实验 review_round_test、review_timing_test 搬到了这里，改成断言正确的行为。

// reauthResponse 是身份确认的响应体。
type reauthResponse struct {
	ReauthUntil int64  `json:"reauth_until"`
	CSRFToken   string `json:"csrf_token"`
}

// H1（评审的 TestReviewLocalMorning）：没确认时高危操作 403 reauth_required、什么都不改；确认换发会话（新 Cookie、
// 新 CSRF），确认之前复制走的令牌之后是 401；同一个浏览器用新令牌、新 CSRF 重发原请求成功；另一台设备照常能用、
// 没有获得确认；10 分钟后再要确认。
func TestReauthRotatesTheSessionCookie(t *testing.T) {
	h := newHarness(t, withDeps(formalLimits))
	owner := h.makeUser("reviewboss", userOpts{roles: []string{"admin"}, totp: true})
	subject := h.makeUser("reviewmember", userOpts{roles: []string{"member"}})
	c := h.loggedIn(owner)
	laptop := h.client()
	laptop.remoteAddr = "192.0.2.30:40000"
	laptop.login(owner)
	thief := h.client()
	thief.token, thief.csrf, thief.remoteAddr = c.token, c.csrf, "203.0.113.66:5000"

	uri := "/api/admin/users/" + itoa(subject.ID)
	body := map[string]any{"display_name": "Reviewed member", "member_id": 2}
	c.patch(uri, body).wantError(http.StatusForbidden, "reauth_required")
	if h.count(`SELECT COUNT(*) FROM users WHERE id = ? AND (display_name = ? OR member_id IS NOT NULL)`, subject.ID, "Reviewed member") != 0 ||
		h.auditCount("admin.user_updated") != 0 {
		t.Fatal("被要求确认时什么都不该改")
	}
	before, oldCSRF := c.token, c.csrf
	r := c.post("/api/auth/reauth", map[string]string{"password": owner.Password, "code": h.totp(owner.TOTPSecret)}).wantStatus(http.StatusOK)
	var res reauthResponse
	r.decode(&res)
	ck := r.sessionCookie(h.cfg.SessionCookieName())
	if ck == nil || ck.Value == before || ck.Value != c.token || !ck.HttpOnly || !ck.Secure || ck.SameSite != http.SameSiteStrictMode ||
		res.CSRFToken == "" || res.CSRFToken == oldCSRF || res.ReauthUntil != h.clock.Now().Add(10*time.Minute).Unix() {
		t.Fatalf("确认应换发会话：%+v %+v", ck, res)
	}
	// 确认之前复制走的令牌：401。
	thief.get("/api/auth/me").wantError(http.StatusUnauthorized, "not_authenticated")
	thief.patch(uri, body).wantError(http.StatusUnauthorized, "not_authenticated")
	// 新令牌配旧 CSRF 不行：前端要换上响应里的 csrf_token 再重发。
	c.patch(uri, body).wantError(http.StatusForbidden, "csrf_failed")
	c.csrf = res.CSRFToken
	c.patch(uri, body).wantStatus(http.StatusOK)
	if h.count(`SELECT COUNT(*) FROM users WHERE id = ? AND display_name = ? AND member_id = 2`, subject.ID, "Reviewed member") != 1 ||
		h.auditCount("admin.user_updated") != 1 {
		t.Fatal("重发应做成，审计一行")
	}
	// 另一台设备：照常能用，没有获得确认。
	laptop.get("/api/auth/me").wantStatus(http.StatusOK)
	laptop.patch(uri, map[string]any{"member_id": 3}).wantError(http.StatusForbidden, "reauth_required")
	// 10 分钟后再要确认。
	h.clock.Advance(10 * time.Minute)
	c.patch(uri, map[string]any{"member_id": 1}).wantError(http.StatusForbidden, "reauth_required")
}

// H1：换发会话不重置按会话的写请求限速（余量接到新会话上），账号的那一份也照旧。
func TestReauthKeepsTheSessionWriteBudget(t *testing.T) {
	h := newHarness(t, withDeps(formalLimits))
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	c := h.loggedIn(admin)
	for i := 0; i < writeBurst-2; i++ {
		c.delete("/api/auth/sessions/999999").wantError(http.StatusNotFound, "not_found")
	}
	var res reauthResponse
	c.post("/api/auth/reauth", map[string]string{"password": testPassword, "code": h.totp(admin.TOTPSecret)}).
		wantStatus(http.StatusOK).decode(&res)
	c.csrf = res.CSRFToken
	c.delete("/api/auth/sessions/999999").wantError(http.StatusNotFound, "not_found")
	c.delete("/api/auth/sessions/999999").wantError(http.StatusTooManyRequests, "rate_limited")
}

// H2：解锁不能对自己；别人解锁要先完成身份确认；解锁之后本人的身份确认能接着做。
func TestUnlockEndpoint(t *testing.T) {
	h := newHarness(t)
	boss := h.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	root := h.makeUser("root", userOpts{roles: []string{"admin"}, totp: true})
	cb := h.loggedIn(boss)
	for i := 0; i < 5; i++ {
		cb.post("/api/auth/reauth", map[string]string{"password": "nope-" + itoa(int64(i)), "code": "123456"}).
			wantError(http.StatusBadRequest, "invalid_password")
	}
	cb.post("/api/auth/reauth", map[string]string{"password": testPassword, "code": h.totp(boss.TOTPSecret)}).
		wantError(http.StatusTooManyRequests, "too_many_attempts")
	self := "/api/admin/users/" + itoa(boss.ID) + "/unlock"
	e := cb.post(self, nil).wantError(http.StatusBadRequest, "self_change")
	if e.Detail != "不能对自己解除登录锁定" {
		t.Fatalf("文案：%s", e.Detail)
	}
	cr := h.loggedIn(root)
	cr.post(self, nil).wantError(http.StatusForbidden, "reauth_required")
	if h.count(`SELECT COUNT(*) FROM login_attempts WHERE scope = 'reauth' AND user_id = ? AND outcome = 0`, boss.ID) != 5 {
		t.Fatal("被拒的解锁不该清")
	}
	cr.reauth(root)
	cr.post(self, nil).wantStatus(http.StatusOK)
	if n := h.count(`SELECT COUNT(*) FROM login_attempts WHERE scope IN ('reauth', 'factor') AND user_id = ?`, boss.ID); n != 0 {
		t.Fatalf("身份确认的失败应清掉：%d", n)
	}
	cb.reauth(boss)
}

// M1：替换、清除网易账号的凭据要身份确认。没确认时 403 reauth_required，账号管理器一次都没被调用（没找网易）、
// 什么都没写；新建、改名、检查登录状态不要。提交安全验证：登录那一步确认过之后照常提交；恰好过了确认的有效期时被要求
// 确认，挑战还在、没交给网易，确认之后用同一个挑战编号重发，登录完成。
func TestNeteaseCredentialChangesNeedStepUp(t *testing.T) {
	e := newAdminEnv(t)
	id := e.newNeteaseAccount("账号 1")
	e.clock.Advance(10 * time.Minute)
	e.accts.takeCalls()
	audits := func() int {
		return e.count(`SELECT COUNT(*) FROM audit_log WHERE action LIKE 'settings.netease_%' AND action != 'settings.netease_account_created'`)
	}
	for _, req := range []struct {
		method, path string
		body         any
	}{
		{"POST", neteasePath(id, "/login"), loginBody(true)},
		{"POST", neteasePath(id, "/relogin"), nil},
		{"PUT", neteasePath(id, "/cookie"), map[string]any{"cookie": neteaseCookie}},
		{"DELETE", neteasePath(id, "/credentials"), nil},
	} {
		e.c.do(req.method, req.path, req.body).wantError(http.StatusForbidden, "reauth_required")
	}
	if calls := e.accts.takeCalls(); len(calls) != 0 || audits() != 0 {
		t.Fatalf("被要求确认时不该找网易、不该写：%+v", calls)
	}
	e.c.patch(neteasePath(id), map[string]any{"label": "主账号"}).wantStatus(http.StatusOK)
	e.c.post(neteasePath(id, "/check"), nil).wantStatus(http.StatusOK)
	e.c.post("/api/netease/accounts", map[string]any{"label": "账号 2"}).wantStatus(http.StatusOK)

	// 确认之后：要安全验证的登录，接着提交，不再被要求确认。
	e.c.reauth(e.admin)
	e.accts.script(loginStep{captcha: "slide"})
	ch := decodeLogin(t, e.c.post(neteasePath(id, "/login"), loginBody(true))).Challenge
	if v := decodeLogin(t, e.c.post("/api/netease/challenges/"+ch.ID, map[string]any{"validate": neteaseValidate})); v.Result != "logged_in" {
		t.Fatalf("提交安全验证：%+v", v)
	}
	// 登录那一步在确认的最后一分钟，提交时确认刚好过期：被要求确认，挑战还在。
	e.clock.Advance(8*time.Minute + 30*time.Second)
	e.accts.script(loginStep{captcha: "click"})
	ch = decodeLogin(t, e.c.post(neteasePath(id, "/relogin"), nil)).Challenge
	e.clock.Advance(90 * time.Second)
	e.accts.takeCalls()
	answer := "/api/netease/challenges/" + ch.ID
	e.c.post(answer, map[string]any{"validate": neteaseValidate}).wantError(http.StatusForbidden, "reauth_required")
	if calls := e.accts.takeCalls(); len(calls) != 0 {
		t.Fatalf("挑战不该交给账号管理器：%+v", calls)
	}
	e.c.get(answer + "/frame").wantStatus(http.StatusOK)
	e.c.reauth(e.admin)
	if v := decodeLogin(t, e.c.post(answer, map[string]any{"validate": neteaseValidate})); v.Result != "logged_in" {
		t.Fatalf("确认之后重发：%+v", v)
	}
	if calls := e.accts.takeCalls(); len(calls) != 1 || calls[0].method != "AnswerChallenge" || calls[0].challenge != ch.ID {
		t.Fatalf("只提交一次：%+v", calls)
	}
	e.c.do(http.MethodPut, neteasePath(id, "/cookie"), map[string]any{"cookie": neteaseCookie}).wantStatus(http.StatusOK)
	e.c.delete(neteasePath(id, "/credentials")).wantStatus(http.StatusOK)
}

// M1：通知渠道的新建、删除，以及真的改了接收地址、签名密钥、类别、启停的修改要身份确认；只改名称、带着和现在一样的
// 启停和类别、修改设置、测试消息不要。被要求确认时什么都没改。
func TestNotifyChannelChangesNeedStepUp(t *testing.T) {
	e := newAdminEnv(t)
	ch := e.createChannel("团队群")
	e.clock.Advance(10 * time.Minute)
	e.c.post("/api/notify/channels", newChannelBody("新群")).wantError(http.StatusForbidden, "reauth_required")
	for _, body := range []map[string]any{
		{"is_active": false},
		{"categories": []string{"account"}},
		{"webhook_url": notifyHook},
		{"secret": notifySecret2},
		{"remove_secret": true},
		{"name": "改名", "is_active": false},
	} {
		e.c.patch(channelPath(ch.ID), body).wantError(http.StatusForbidden, "reauth_required")
	}
	e.c.delete(channelPath(ch.ID)).wantError(http.StatusForbidden, "reauth_required")
	var list []notifyChannelView
	e.c.get("/api/notify/channels").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 1 || list[0].Name != "团队群" || !list[0].IsActive || !list[0].SecretSet || e.auditCount("settings.notify_channel_updated") != 0 {
		t.Fatalf("被要求确认时什么都不该改：%+v", list)
	}

	e.c.patch(channelPath(ch.ID), map[string]any{"name": "飞书群"}).wantStatus(http.StatusOK)
	e.c.patch(channelPath(ch.ID), map[string]any{"is_active": true, "categories": ch.Categories}).wantStatus(http.StatusOK)
	e.c.patch(channelPath(9999), map[string]any{"is_active": false}).wantError(http.StatusNotFound, "not_found")
	e.c.do(http.MethodPut, "/api/notify/settings", map[string]any{"quiet_enabled": true, "quiet_from_hour": 22, "quiet_to_hour": 7,
		"digest_enabled": false, "digest_hour": 9}).wantStatus(http.StatusOK)
	e.c.post(channelPath(ch.ID, "/test"), nil).wantStatus(http.StatusOK)

	e.c.reauth(e.admin)
	e.c.patch(channelPath(ch.ID), map[string]any{"is_active": false}).wantStatus(http.StatusOK)
	e.c.post("/api/notify/channels", newChannelBody("新群")).wantStatus(http.StatusOK)
	e.c.delete(channelPath(ch.ID)).wantStatus(http.StatusNoContent)
}

// L1（评审 review_timing_test 第一段）：刚登录完马上做身份确认，用的还是登录时那一组：以前 400 invalid_totp、记一次
// 失败；现在 400 totp_code_reused（"此动态验证码已使用过"），不计失败，下一组可以。
func TestJustUsedCodeAtReauth(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("otpreview", userOpts{roles: []string{"admin"}, totp: true})
	c := h.client()
	c.twoStepLogin(u)
	input := map[string]string{"password": u.Password, "code": h.totp(u.TOTPSecret)}
	if e := c.post("/api/auth/reauth", input).wantError(http.StatusBadRequest, "totp_code_reused"); e.Detail != "此动态验证码已使用过" {
		t.Fatalf("文案：%s", e.Detail)
	}
	if n := h.count(`SELECT COUNT(*) FROM login_attempts WHERE scope IN ('reauth', 'factor') AND user_id = ?`, u.ID); n != 0 {
		t.Fatalf("不计失败：%d", n)
	}
	h.clock.Advance(30 * time.Second)
	input["code"] = h.totp(u.TOTPSecret)
	c.post("/api/auth/reauth", input).wantStatus(http.StatusOK)
}

// L2（评审 review_timing_test 第二段）：缺码的上限 10 秒后恢复、已有 4 次失败，提交正确密码不带码。以前先回 10 秒，
// 10 秒后还要等 890 秒；现在一开始就回 900 秒，到点能接着登录。
func TestLoginRetryAfterAcrossOverlappingWindows(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("timecheck", userOpts{totp: true})
	for _, seed := range []struct{ outcome, count, age int }{{3, 30, 590}, {0, 4, 0}} {
		for range seed.count {
			if _, err := h.conn.Exec(`INSERT INTO login_attempts (scope, user_key, user_id, ip, outcome, created_at)
				VALUES ('login', '~test', ?, '192.0.2.10', ?, ?)`, u.ID, seed.outcome, h.clock.Now().Unix()-int64(seed.age)); err != nil {
				t.Fatal(err)
			}
		}
	}
	c := h.client()
	input := map[string]string{"username": u.Username, "password": u.Password}
	first := c.post("/api/auth/login", input)
	first.wantError(http.StatusTooManyRequests, "too_many_attempts")
	h.clock.Advance(10 * time.Second)
	second := c.post("/api/auth/login", input)
	second.wantError(http.StatusTooManyRequests, "too_many_attempts")
	if first.header.Get("Retry-After") != "900" || second.header.Get("Retry-After") != "890" {
		t.Fatalf("Retry-After：%s、%s", first.header.Get("Retry-After"), second.header.Get("Retry-After"))
	}
	h.clock.Advance(890 * time.Second)
	c.post("/api/auth/login", input).wantError(http.StatusUnauthorized, "totp_required")
}

// L5：写请求的余量用光了（按会话的和按账号的都光了），退出登录照样能退。
func TestLogoutIsNotRateLimited(t *testing.T) {
	h := newHarness(t, withDeps(formalLimits))
	u := h.makeUser("member1", userOpts{roles: []string{"member"}})
	c, other := h.loggedIn(u), h.loggedIn(u)
	for _, cl := range []*client{c, other} {
		for i := 0; i < writeBurst; i++ {
			cl.delete("/api/auth/sessions/999999").wantError(http.StatusNotFound, "not_found")
		}
	}
	c.delete("/api/auth/sessions/999999").wantError(http.StatusTooManyRequests, "rate_limited")
	third := h.loggedIn(u)
	third.delete("/api/auth/sessions/999999").wantError(http.StatusTooManyRequests, "rate_limited") // 账号的余量也光了
	c.post("/api/auth/logout", nil).wantStatus(http.StatusOK)
	if c.token != "" {
		t.Fatal("应清掉会话 Cookie")
	}
	third.post("/api/auth/logout", nil).wantStatus(http.StatusOK)
	other.get("/api/auth/me").wantStatus(http.StatusOK)
	if n := h.count(`SELECT COUNT(*) FROM sessions WHERE user_id = ?`, u.ID); n != 1 {
		t.Fatalf("退出的两个会话应已删掉：%d", n)
	}
}
