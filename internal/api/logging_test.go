package api

import (
	"net/http"
	"strings"
	"testing"

	"arris/internal/auth"
	"arris/internal/iam"
)

// 密码、会话令牌、CSRF 令牌、两步验证密钥、恢复码、临时密码不得出现在日志里；
// 它们只出现在给调用者的那一次响应里。
func TestSecretsNeverReachTheLog(t *testing.T) {
	h := newHarness(t)
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	alice := h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	var secrets []string
	keep := func(s ...string) { secrets = append(secrets, s...) }
	keep(testPassword, goodNewPassword, admin.TOTPSecret)

	ca := h.client()
	ca.login(admin)
	keep(ca.token, ca.csrf)
	ca.reauth(admin)
	var created iam.CreatedUser
	ca.post("/api/admin/users", map[string]any{"username": "bob", "display_name": "Bob"}).wantStatus(http.StatusOK).decode(&created)
	var temp iam.TempPassword
	ca.post("/api/admin/users/"+itoa(alice.ID)+"/reset-password", nil).wantStatus(http.StatusOK).decode(&temp)
	keep(created.TempPassword, temp.TempPassword)

	c := h.client()
	c.post("/api/auth/login", map[string]string{"username": "alice", "password": temp.TempPassword}).wantStatus(http.StatusOK)
	var me iam.Me
	c.get("/api/auth/me").decode(&me)
	c.csrf = me.CSRFToken
	keep(c.token, c.csrf)
	c.post("/api/auth/password", map[string]string{"current_password": temp.TempPassword, "new_password": goodNewPassword}).
		wantStatus(http.StatusOK).decode(&me)
	c.csrf = me.CSRFToken
	keep(c.token, c.csrf)
	var setup totpSetupBody
	c.post("/api/auth/totp/setup", map[string]string{"password": goodNewPassword}).wantStatus(http.StatusOK).decode(&setup)
	code, _ := auth.TOTPCode(setup.Secret, auth.TOTPStep(h.clock.Now()))
	var codes iam.RecoveryCodes
	c.post("/api/auth/totp/enable", map[string]string{"code": code}).wantStatus(http.StatusOK).decode(&codes)
	keep(setup.Secret, setup.QRCode[len(setup.QRCode)-40:])
	keep(codes.Codes...)
	// 失败的登录和格式错误的请求体也不能把密码带进日志。
	h.client().post("/api/auth/login", map[string]string{"username": "alice", "password": "wrong-" + goodNewPassword})
	h.client().post("/api/auth/login", `{"username": "alice", "password": "`+goodNewPassword+`"`)
	keep("wrong-" + goodNewPassword)

	logs := h.logs.String()
	if !strings.Contains(logs, "path=/api/auth/login") || !strings.Contains(logs, "status=200") || !strings.Contains(logs, "ip=192.0.2.10") {
		t.Fatalf("应有请求日志：%s", logs)
	}
	for _, s := range secrets {
		if s != "" && strings.Contains(logs, s) {
			t.Fatalf("日志里出现了不该出现的值 %q：\n%s", s, logs)
		}
	}
	for _, s := range []string{"Cookie", "X-Csrf-Token", "X-CSRF-Token", "__Host-arris_session"} {
		if strings.Contains(logs, s) {
			t.Fatalf("日志里不该有 %s：\n%s", s, logs)
		}
	}
}
