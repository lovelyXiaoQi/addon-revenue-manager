package api

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"arris/internal/iam"
)

// 本文件是安全修复轮（F1 剩下的、F2、H5）在 HTTP 这一层的回归测试。

// formalLimits 用正式的写请求限速（按会话 30 / 每秒 1，按账号 60 / 每秒 1）。
func formalLimits(d *Deps) { d.WriteBurst, d.AccountWriteBurst = -1, -1 }

// F1：写请求除了按会话，还按账号限速：一个账号开五个会话各连发 40 个写请求，合起来只放行 60 个（账号的桶），
// 单个会话照旧最多 30 个。修之前只按会话：5 × 30 = 150 个。写请求用"退出一个不存在的会话"（404，不影响别的会话）。
func TestWriteRequestsAreRateLimitedPerAccount(t *testing.T) {
	h := newHarness(t, withDeps(formalLimits))
	u := h.makeUser("member1", userOpts{roles: []string{"member"}})
	var clients []*client
	for i := 0; i < 5; i++ {
		clients = append(clients, h.loggedIn(u))
	}
	passed, limited := map[int]int{}, 0
	for i, c := range clients {
		for k := 0; k < 40; k++ {
			r := c.delete("/api/auth/sessions/999999")
			if r.status == http.StatusTooManyRequests {
				r.wantError(http.StatusTooManyRequests, "rate_limited")
				limited++
				continue
			}
			r.wantError(http.StatusNotFound, "not_found")
			passed[i]++
		}
	}
	total := 0
	for _, n := range passed {
		total += n
	}
	if total != accountWriteBurst || limited != 200-accountWriteBurst || passed[0] != writeBurst {
		t.Fatalf("放行 %v（共 %d）、拒绝 %d", passed, total, limited)
	}
	// 别的账号不受影响；过一会儿补回来。
	other := h.loggedIn(h.makeUser("member2", userOpts{roles: []string{"member"}}))
	other.delete("/api/auth/sessions/999999").wantError(http.StatusNotFound, "not_found")
	h.clock.Advance(2 * time.Second)
	clients[4].delete("/api/auth/sessions/999999").wantError(http.StatusNotFound, "not_found")
}

// H5：偷到管理员会话 Cookie 和 CSRF 令牌的人（不知道密码和动态验证码）建不出管理员：403 reauth_required；
// 去身份确认只能猜密码，5 次之后锁住。管理员本人确认之后同样的请求能做。修之前 200。
func TestStolenAdminSessionCannotCreateAnAdmin(t *testing.T) {
	h := newHarness(t)
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	owner := h.loggedIn(admin)
	thief := h.client()
	thief.token, thief.csrf, thief.remoteAddr = owner.token, owner.csrf, "203.0.113.66:5000"
	body := map[string]any{"username": "eve", "display_name": "eve", "role_ids": []int64{h.roleID("admin")}}
	e := thief.post("/api/admin/users", body).wantError(http.StatusForbidden, "reauth_required")
	if e.Detail != "请先完成身份确认" {
		t.Fatalf("文案：%s", e.Detail)
	}
	for i := 0; i < 5; i++ {
		thief.post("/api/auth/reauth", map[string]string{"password": "guess-" + strconv.Itoa(i), "code": "123456"}).
			wantError(http.StatusBadRequest, "invalid_password")
	}
	thief.post("/api/auth/reauth", map[string]string{"password": testPassword, "code": h.totp(admin.TOTPSecret)}).
		wantError(http.StatusTooManyRequests, "too_many_attempts")
	thief.post("/api/admin/users", body).wantError(http.StatusForbidden, "reauth_required")
	if h.count(`SELECT COUNT(*) FROM users WHERE username = 'eve'`) != 0 {
		t.Fatal("不该建出账号")
	}
	// 管理员本人：等锁过了确认身份，就能建。
	h.clock.Advance(15 * time.Minute)
	owner.reauth(admin)
	owner.post("/api/admin/users", body).wantStatus(http.StatusOK)
}

// 身份确认接口：成功回答 reauth_until（Unix 秒，10 分钟后）；没带动态验证码 400 second_factor_required；
// 动态验证码错 400 invalid_totp；没启用双因素身份认证的账号 400 totp_not_enabled。
func TestReauthEndpoint(t *testing.T) {
	h := newHarness(t)
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	c := h.loggedIn(admin)
	c.post("/api/auth/reauth", map[string]string{"password": testPassword}).wantError(http.StatusBadRequest, "second_factor_required")
	wrong := "000000"
	if h.totp(admin.TOTPSecret) == wrong {
		wrong = "111111"
	}
	c.post("/api/auth/reauth", map[string]string{"password": testPassword, "code": wrong}).wantError(http.StatusBadRequest, "invalid_totp")
	var raw map[string]any
	before := c.token
	c.post("/api/auth/reauth", map[string]string{"password": testPassword, "code": h.totp(admin.TOTPSecret)}).
		wantStatus(http.StatusOK).decode(&raw)
	if len(raw) != 2 || raw["reauth_until"] != float64(h.clock.Now().Add(iam.DefaultStepUpTTL).Unix()) ||
		raw["csrf_token"] == "" || raw["csrf_token"] == c.csrf || c.token == before || c.token == "" {
		t.Fatalf("响应：%v；会话 Cookie 换了：%v", raw, c.token != before)
	}
	plain := h.loggedIn(h.makeUser("member1", userOpts{roles: []string{"member"}}))
	plain.post("/api/auth/reauth", map[string]string{"password": testPassword, "code": "123456"}).
		wantError(http.StatusBadRequest, "totp_not_enabled")
}

// F2：启用了双因素身份认证的账号改密码要带 code。
func TestPasswordChangeWithTwoFactorNeedsTheCode(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("alice", userOpts{roles: []string{"member"}, totp: true})
	c := h.loggedIn(u)
	c.post("/api/auth/password", map[string]string{"current_password": testPassword, "new_password": goodNewPassword}).
		wantError(http.StatusBadRequest, "second_factor_required")
	c.post("/api/auth/password", map[string]string{"current_password": testPassword, "new_password": testPassword,
		"code": h.totp(u.TOTPSecret)}).wantError(http.StatusBadRequest, "weak_password")
	r := c.post("/api/auth/password", map[string]string{"current_password": testPassword, "new_password": goodNewPassword,
		"code": h.totp(u.TOTPSecret)})
	r.wantStatus(http.StatusOK)
	var me iam.Me
	r.decode(&me)
	c.csrf = me.CSRFToken
	c.get("/api/auth/me").wantStatus(http.StatusOK)
}
