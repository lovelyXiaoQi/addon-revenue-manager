package api

import (
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
)

// 本文件是认证在 HTTP 层的用例（会话 Cookie、CSRF、来源检查、登录与退出），每个测试上面的注释是这条用例的代号。
// 测试请求的 Host 是 arris.test。

// test_login_sets_hardened_session_cookie
func TestLoginSetsHardenedSessionCookie(t *testing.T) {
	h := newHarness(t)
	h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	r := h.client().post("/api/auth/login", map[string]string{"username": "alice", "password": testPassword})
	r.wantStatus(http.StatusOK)

	// 会话 Cookie 之外，还有"已识别设备"的 Cookie（同样的属性，有效期 60 天）。
	raw := r.header.Values("Set-Cookie")
	if len(raw) != 2 {
		t.Fatalf("Set-Cookie = %q", raw)
	}
	for i, c := range []struct{ prefix, maxAge string }{
		{"__Host-arris_session=", "max-age=43200"}, {"__Host-arris_device=", "max-age=5184000"},
	} {
		cookie := raw[i]
		if !strings.HasPrefix(cookie, c.prefix) {
			t.Fatalf("Cookie 名字应带 __Host- 前缀：%s", cookie)
		}
		lower := strings.ToLower(cookie)
		for _, flag := range []string{"httponly", "secure", "samesite=strict", "path=/", c.maxAge} {
			if !strings.Contains(lower, flag) {
				t.Fatalf("Cookie 缺少 %s：%s", flag, cookie)
			}
		}
		if strings.Contains(lower, "domain") {
			t.Fatalf("__Host- Cookie 不能设 Domain：%s", cookie)
		}
	}
	if cc := r.header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	var me struct {
		User struct {
			Username string `json:"username"`
		} `json:"user"`
		CSRFToken string `json:"csrf_token"`
	}
	r.decode(&me)
	if me.User.Username != "alice" || me.CSRFToken == "" {
		t.Fatalf("响应：%s", r.body)
	}
}

// test_wrong_password_and_unknown_user_look_the_same
func TestWrongPasswordAndUnknownUserLookTheSame(t *testing.T) {
	h := newHarness(t)
	h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	c := h.client()
	wrong := c.post("/api/auth/login", map[string]string{"username": "alice", "password": "nope"})
	unknown := c.post("/api/auth/login", map[string]string{"username": "mallory", "password": "nope"})
	wrong.wantError(http.StatusUnauthorized, "invalid_credentials")
	unknown.wantError(http.StatusUnauthorized, "invalid_credentials")
	if string(wrong.body) != string(unknown.body) {
		t.Fatalf("两种失败的响应不同：%s / %s", wrong.body, unknown.body)
	}
}

// test_logout_ends_the_session
func TestLogoutEndsTheSession(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	token := c.token
	c.post("/api/auth/logout", nil).wantStatus(http.StatusOK)
	if c.token != "" {
		t.Fatal("退出后浏览器应删掉会话 Cookie")
	}
	c.token = token // 即使留着旧令牌也没用
	c.get("/api/auth/me").wantError(http.StatusUnauthorized, "not_authenticated")
}

// test_unsafe_requests_need_the_csrf_token
func TestUnsafeRequestsNeedTheCSRFToken(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	token := c.csrf
	c.csrf = ""
	c.post("/api/auth/logout", nil).wantError(http.StatusForbidden, "csrf_failed")
	c.csrf = token + "x"
	c.post("/api/auth/logout", nil).wantError(http.StatusForbidden, "csrf_failed")
	c.csrf = token
	c.post("/api/auth/logout", nil).wantStatus(http.StatusOK)
}

// test_cross_origin_requests_are_rejected
func TestCrossOriginRequestsAreRejected(t *testing.T) {
	h := newHarness(t)
	h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	body := map[string]string{"username": "alice", "password": testPassword}
	withOrigin := func(origin string) func(*http.Request) {
		return func(r *http.Request) { r.Header.Set("Origin", origin) }
	}
	e := h.client().post("/api/auth/login", body, withOrigin("https://evil.example")).wantError(http.StatusForbidden, "bad_origin")
	if e.Detail != "跨站请求被拒绝" {
		t.Fatalf("文案：%s", e.Detail)
	}
	h.client().post("/api/auth/login", body, withOrigin("https://"+testHost)).wantStatus(http.StatusOK)
	// 只有主机名对、端口不对也不行；Origin: null（沙箱 iframe、file://）不行。
	h.client().post("/api/auth/login", body, withOrigin("https://"+testHost+":8443")).wantError(http.StatusForbidden, "bad_origin")
	h.client().post("/api/auth/login", body, withOrigin("null")).wantError(http.StatusForbidden, "bad_origin")
	// 读请求不查来源。
	h.client().get("/api/health", withOrigin("https://evil.example")).wantStatus(http.StatusOK)
}

// test_public_origin_must_match_exactly
func TestPublicOriginMustMatchExactly(t *testing.T) {
	h := newHarness(t, withConfig(func(c *configT) { c.PublicOrigin = "https://arris.example.com" }))
	h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	body := map[string]string{"username": "alice", "password": testPassword}
	for _, origin := range []string{"https://" + testHost, "http://arris.example.com", "https://arris.example.com:443", "https://arris.example.com/"} {
		h.client().post("/api/auth/login", body, func(r *http.Request) { r.Header.Set("Origin", origin) }).
			wantError(http.StatusForbidden, "bad_origin")
	}
	h.client().post("/api/auth/login", body, func(r *http.Request) { r.Header.Set("Origin", "https://arris.example.com") }).
		wantStatus(http.StatusOK)
}

// test_there_is_no_sign_up
func TestThereIsNoSignUp(t *testing.T) {
	h := newHarness(t)
	h.client().post("/api/admin/users", map[string]string{"username": "x", "display_name": "x"}).
		wantError(http.StatusUnauthorized, "not_authenticated")
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	r := c.post("/api/auth/register", map[string]string{"username": "x", "password": "y"})
	if r.status != http.StatusNotFound && r.status != http.StatusMethodNotAllowed {
		t.Fatalf("注册接口不该存在：%d %s", r.status, r.body)
	}
}

// test_security_headers（另外核对前端页面、错误响应也带着这些头）
func TestSecurityHeaders(t *testing.T) {
	h := newHarness(t, withFrontend(testDist()))
	c := h.client()
	for _, r := range []*response{c.get("/api/health"), c.get("/api/nope"), c.get("/"), c.get("/assets/app.js")} {
		csp := r.header.Get("Content-Security-Policy")
		for _, want := range []string{"frame-ancestors 'none'", "script-src 'self'", "img-src 'self' data:", "object-src 'none'"} {
			if !strings.Contains(csp, want) {
				t.Fatalf("CSP 缺少 %s：%s", want, csp)
			}
		}
		wantHeader(t, r, "X-Content-Type-Options", "nosniff")
		wantHeader(t, r, "X-Frame-Options", "DENY")
		wantHeader(t, r, "Referrer-Policy", "no-referrer")
		wantHeader(t, r, "Cross-Origin-Opener-Policy", "same-origin")
		wantHeader(t, r, "Cross-Origin-Resource-Policy", "same-origin")
		if !strings.HasPrefix(r.header.Get("Strict-Transport-Security"), "max-age=") {
			t.Fatalf("缺少 HSTS：%v", r.header)
		}
		if r.header.Get("Permissions-Policy") == "" {
			t.Fatal("缺少 Permissions-Policy")
		}
	}
	// 本地 HTTP 调试（ARRIS_COOKIE_SECURE=0）时不发 HSTS。
	plain := newHarness(t, withConfig(func(c *configT) { c.CookieSecure = false }))
	if v := plain.client().get("/api/health").header.Get("Strict-Transport-Security"); v != "" {
		t.Fatalf("HTTP 下不该发 HSTS：%s", v)
	}
}

// test_visitors_cannot_tell_real_endpoints_from_made_up_ones：状态码、响应体、响应头都一样。
func TestVisitorsCannotTellRealEndpointsFromMadeUpOnes(t *testing.T) {
	h := newHarness(t)
	c := h.client()
	var first *response
	for _, req := range []struct{ method, path string }{
		{"GET", "/api/nope"}, {"GET", "/api"}, {"GET", "/api/"}, {"DELETE", "/api/dashboard"},
		{"POST", "/api/payments"}, {"GET", "/api/income/periods"}, {"PUT", "/api/admin"},
		{"GET", "/api/auth/me"}, {"DELETE", "/api/auth/me"}, {"GET", "/api/admin/users"},
		{"PATCH", "/api/admin/users/1"}, {"PATCH", "/api/admin/users/abc"}, {"DELETE", "/api/admin/roles/1"},
		{"GET", "/api/auth/login"}, {"POST", "/api/health"}, {"GET", "/api/health/"},
		{"OPTIONS", "/api/auth/me"}, {"GET", "/api/openapi.json"}, {"GET", "/api/admin/audit?limit=abc"},
		{"POST", "/api/auth/%6Cogin"}, {"GET", "/api//auth/me"}, {"GET", "/api/../api/auth/me"},
	} {
		r := c.do(req.method, req.path, "{}")
		e := r.wantError(http.StatusUnauthorized, "not_authenticated")
		if e.Detail != "请先登录" {
			t.Fatalf("%s %s：%s", req.method, req.path, r.body)
		}
		if first == nil {
			first = r
			continue
		}
		if string(r.body) != string(first.body) || !sameHeaders(r.header, first.header) {
			t.Fatalf("%s %s 的响应与其他接口不同：%v / %v", req.method, req.path, r.header, first.header)
		}
	}
	// 带着已失效的会话也一样。
	c.token = "not-a-real-session-token"
	r := c.get("/api/auth/me")
	r.wantError(http.StatusUnauthorized, "not_authenticated")
	if string(r.body) != string(first.body) {
		t.Fatalf("会话失效时的响应：%s", r.body)
	}
	// 只放行登录和健康检查（健康检查 GET、HEAD 都行）。
	h.client().get("/api/health").wantStatus(http.StatusOK)
	h.client().do(http.MethodHead, "/api/health", nil).wantStatus(http.StatusOK)
}

// test_logged_in_requests_are_routed_normally
func TestLoggedInRequestsAreRoutedNormally(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	c.get("/api/auth/me").wantStatus(http.StatusOK)
	c.get("/api/nope").wantError(http.StatusNotFound, "not_found")
	c.get("/api").wantError(http.StatusNotFound, "not_found")
	r := c.do(http.MethodDelete, "/api/auth/me", nil)
	r.wantError(http.StatusMethodNotAllowed, "method_not_allowed")
	if allow := r.header.Get("Allow"); !strings.Contains(allow, "GET") {
		t.Fatalf("405 应带 Allow：%q", allow)
	}
}

// test_every_response_asks_not_to_be_indexed
func TestEveryResponseAsksNotToBeIndexed(t *testing.T) {
	h := newHarness(t, withFrontend(testDist()))
	c := h.client()
	responses := []*response{
		c.get("/api/health"), c.get("/api/auth/me"), c.post("/api/auth/login", "{"), c.get("/"),
		c.get("/assets/login.js"), c.get("/assets/app.js"), c.do(http.MethodPost, "/", nil),
	}
	c.login(h.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	responses = append(responses, c.get("/api/nope"), c.do(http.MethodPut, "/api/auth/me", nil), c.get("/payments"))
	for i, r := range responses {
		if v := r.header.Get("X-Robots-Tag"); v != "noindex, nofollow" {
			t.Fatalf("第 %d 个响应（%d）的 X-Robots-Tag = %q", i, r.status, v)
		}
	}
}

// test_username_is_case_insensitive / test_disabled_account_cannot_log_in：经过 HTTP 层也一样。
func TestLoginPassesUsernameThrough(t *testing.T) {
	h := newHarness(t)
	h.makeUser("Alice", userOpts{roles: []string{"viewer"}})
	h.makeUser("bob", userOpts{roles: []string{"viewer"}, inactive: true})
	h.client().post("/api/auth/login", map[string]string{"username": " alice ", "password": testPassword}).wantStatus(http.StatusOK)
	h.client().post("/api/auth/login", map[string]string{"username": "bob", "password": testPassword}).
		wantError(http.StatusUnauthorized, "invalid_credentials")
}

func wantHeader(t *testing.T, r *response, key, want string) {
	t.Helper()
	if got := r.header.Get(key); got != want {
		t.Fatalf("%s = %q, want %q", key, got, want)
	}
}

// sameHeaders 比较两组响应头（Date 除外）。
func sameHeaders(a, b http.Header) bool {
	clean := func(h http.Header) map[string][]string {
		m := maps.Clone(map[string][]string(h))
		delete(m, "Date")
		return m
	}
	ca, cb := clean(a), clean(b)
	return maps.EqualFunc(ca, cb, slices.Equal[[]string])
}
