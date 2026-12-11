package api

import (
	"net/http"
	"strconv"
	"testing"
	"time"

	"arris/internal/iam"
)

// 正常使用不被新的限次、限速、身份确认误伤（这几条不过，新程序就不能换给负责人用）。全部用正式的数字
// （登录限次、成功的限速、写请求按会话和按账号的限速都是默认值），时钟按真实的节奏拨。
// 重跑：go test -count=1 -run TestNormalUse -v ./internal/api

// twoStepLogin 照前端的样子登录：先只带密码，启用了双因素身份认证的回答 401 totp_required，再带上动态验证码。
func (c *client) twoStepLogin(u *testUser) {
	c.h.t.Helper()
	body := map[string]string{"username": u.Username, "password": u.Password}
	r := c.post("/api/auth/login", body)
	if u.TOTPSecret != "" {
		r.wantError(http.StatusUnauthorized, "totp_required")
		body["code"] = c.h.totp(u.TOTPSecret)
		r = c.post("/api/auth/login", body)
	}
	r.wantStatus(http.StatusOK)
	var me iam.Me
	r.decode(&me)
	c.csrf = me.CSRFToken
}

// 同一个人连着登录、退出十五次（每次十几秒）：普通成员、启用了双因素身份认证的管理员（两步登录）都一次不被拒。
func TestNormalUseLoginLogoutFifteenTimes(t *testing.T) {
	h := newHarness(t, withDeps(formalLimits))
	for _, u := range []*testUser{
		h.makeUser("member1", userOpts{roles: []string{"member"}, member: memberWalter}),
		h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true}),
	} {
		c := h.client()
		for i := 0; i < 15; i++ {
			c.twoStepLogin(u)
			c.get("/api/auth/me").wantStatus(http.StatusOK)
			h.clock.Advance(10 * time.Second)
			c.post("/api/auth/logout", nil).wantStatus(http.StatusOK)
			h.clock.Advance(20 * time.Second) // 动态验证码每 30 秒一个，不重放
		}
		t.Logf("%s：连着登录、退出 15 次，全部成功", u.Username)
	}
}

// 同一个人开四个浏览器（四个会话）同时在线、各自操作：每个浏览器交替着读、写，全部成功，四个会话都还在。
func TestNormalUseFourBrowsersAtOnce(t *testing.T) {
	h := newHarness(t, withDeps(formalLimits))
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	var browsers []*client
	for i := 0; i < 4; i++ {
		c := h.client()
		c.remoteAddr = "192.0.2." + strconv.Itoa(20+i) + ":40000"
		c.twoStepLogin(admin)
		h.clock.Advance(30 * time.Second)
		browsers = append(browsers, c)
	}
	writes := 0
	for round := 0; round < 10; round++ {
		for i, c := range browsers {
			c.get("/api/admin/users").wantStatus(http.StatusOK)
			c.patch("/api/admin/users/"+itoa(admin.ID), map[string]any{"display_name": "老大" + strconv.Itoa(i)}).wantStatus(http.StatusOK)
			c.get("/api/admin/roles").wantStatus(http.StatusOK)
			writes++
		}
		h.clock.Advance(2 * time.Second)
	}
	for _, c := range browsers {
		c.get("/api/auth/me").wantStatus(http.StatusOK)
	}
	t.Logf("四个会话交替操作：%d 个写请求、%d 个读请求，全部成功，四个会话都还在", writes, writes*2)
}

// 十个人从同一个来访地址登录，每人 10 分钟内六次（共 60 次），全部成功；再多一次（第 61 次）也成功。
// 7fb6b4a 按地址限成功的登录（10 分钟 60 次），第 61 次起谁都登录不了。
func TestNormalUseTenPeopleBehindOneAddress(t *testing.T) {
	h := newHarness(t, withDeps(formalLimits))
	var users []*testUser
	for i := 0; i < 10; i++ {
		users = append(users, h.makeUser("staff"+strconv.Itoa(i), userOpts{roles: []string{"member"}}))
	}
	n := 0
	for round := 0; round < 6; round++ {
		for _, u := range users {
			c := h.client() // 同一个来访地址 192.0.2.10
			c.twoStepLogin(u)
			n++
			h.clock.Advance(5 * time.Second)
		}
		h.clock.Advance(40 * time.Second)
	}
	h.client().twoStepLogin(users[0])
	n++
	t.Logf("同一个来访地址、10 个人、每人 6 次（再加 1 次）：%d 次登录全部成功", n)
}

// 一个管理员连着做六个高危操作：只被要求确认一次身份。
func TestNormalUseSixHighRiskOperationsOneConfirmation(t *testing.T) {
	h := newHarness(t, withDeps(formalLimits))
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	carol := h.makeUser("carol", userOpts{roles: []string{"member"}, totp: true})
	dave := h.makeUser("dave", userOpts{roles: []string{"member"}})
	h.loggedIn(dave)
	role := h.makeRole("helper", "members.view")
	c := h.client()
	c.twoStepLogin(admin)
	h.clock.Advance(30 * time.Second)
	ops := []struct {
		name string
		do   func() *response
	}{
		{"新建管理员", func() *response {
			return c.post("/api/admin/users", map[string]any{"username": "eve", "display_name": "Eve", "role_ids": []int64{h.roleID("admin")}})
		}},
		{"改账号的角色", func() *response {
			return c.patch("/api/admin/users/"+itoa(dave.ID), map[string]any{"role_ids": []int64{h.roleID("viewer")}})
		}},
		{"重置密码", func() *response { return c.post("/api/admin/users/"+itoa(dave.ID)+"/reset-password", nil) }},
		{"重置双因素身份认证", func() *response { return c.post("/api/admin/users/"+itoa(carol.ID)+"/reset-totp", nil) }},
		{"强制退出", func() *response { return c.post("/api/admin/users/"+itoa(dave.ID)+"/revoke-sessions", nil) }},
		{"改角色的权限", func() *response {
			return c.patch("/api/admin/roles/"+itoa(role), map[string]any{"nodes": []string{"members.view", "items.view"}})
		}},
	}
	asked := 0
	for _, op := range ops {
		r := op.do()
		if r.status == http.StatusForbidden {
			r.wantError(http.StatusForbidden, "reauth_required")
			asked++
			c.reauth(admin)
			r = op.do()
		}
		r.wantStatus(http.StatusOK)
		h.clock.Advance(time.Minute) // 每个操作填表、确认要一会儿
	}
	if asked != 1 {
		t.Fatalf("六个高危操作被要求确认身份 %d 次, want 1", asked)
	}
	t.Logf("六个高危操作：确认身份 %d 次，全部成功", asked)
}
