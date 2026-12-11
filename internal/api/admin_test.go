package api

import (
	"net/http"
	"slices"
	"strings"
	"testing"

	"arris/internal/audit"
	"arris/internal/auth"
	"arris/internal/iam"
	"arris/internal/perm"
)

// adminEnv 是有一个已登录的完整管理员（frank，开了两步验证）的测试环境。
type adminEnv struct {
	*harness
	admin *testUser
	c     *client
}

func newAdminEnv(t *testing.T) *adminEnv {
	h := newHarness(t)
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true, member: memberFrank})
	c := h.loggedIn(admin)
	c.reauth(admin) // 高危的管理操作要身份确认
	return &adminEnv{harness: h, admin: admin, c: c}
}

func (e *adminEnv) userView(id int64) iam.UserView {
	e.t.Helper()
	var list []iam.UserView
	e.c.get("/api/admin/users").wantStatus(http.StatusOK).decode(&list)
	for _, u := range list {
		if u.ID == id {
			return u
		}
	}
	e.t.Fatalf("账号 %d 不在列表里", id)
	return iam.UserView{}
}

func (e *adminEnv) lastAuditDetail(action string) string {
	e.t.Helper()
	var detail *string
	err := e.conn.QueryRow(`SELECT detail FROM audit_log WHERE action = ? ORDER BY id DESC LIMIT 1`, action).Scan(&detail)
	if err != nil {
		e.t.Fatalf("%s：%v", action, err)
	}
	if detail == nil {
		return ""
	}
	return *detail
}

// 没权限：403，而且在校验参数之前（乱写的请求体也是 403）。
func TestAdminEndpointsNeedPermissions(t *testing.T) {
	h := newHarness(t)
	viewer := h.loggedIn(h.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	all := []struct{ method, path string }{
		{"GET", "/api/admin/users"}, {"POST", "/api/admin/users"}, {"PATCH", "/api/admin/users/1"},
		{"POST", "/api/admin/users/1/reset-password"}, {"POST", "/api/admin/users/1/reset-totp"},
		{"POST", "/api/admin/users/1/unlock"}, {"POST", "/api/admin/users/1/revoke-sessions"},
		{"GET", "/api/admin/roles"}, {"POST", "/api/admin/roles"}, {"PATCH", "/api/admin/roles/1"},
		{"DELETE", "/api/admin/roles/1"}, {"GET", "/api/admin/audit"}, {"GET", "/api/auth/permission-nodes"},
	}
	for _, req := range all {
		e := viewer.do(req.method, req.path, `{"nonsense": [1, 2, 3]}`).wantError(http.StatusForbidden, "forbidden")
		if e.Detail != "没有权限执行此操作" {
			t.Fatalf("%s %s：%s", req.method, req.path, e.Detail)
		}
	}

	// 只有 admin.roles：能看角色和节点登记表，不能管账号。
	h.makeRole("roleadmin", "admin.roles")
	ra := h.makeUser("roleadmin", userOpts{roles: []string{"roleadmin"}, totp: true})
	c := h.loggedIn(ra)
	c.get("/api/admin/roles").wantStatus(http.StatusOK)
	c.get("/api/auth/permission-nodes").wantStatus(http.StatusOK)
	c.get("/api/admin/users").wantError(http.StatusForbidden, "forbidden")
	c.get("/api/admin/audit").wantError(http.StatusForbidden, "forbidden")
}

func TestCreateUser(t *testing.T) {
	e := newAdminEnv(t)
	viewerRole := e.roleID("viewer")
	r := e.c.post("/api/admin/users", map[string]any{
		"username": " bob ", "display_name": " 小明的号 ", "member_id": memberWalter,
		"role_ids": []int64{viewerRole, viewerRole}, "nodes": []string{"members.view"},
	})
	r.wantStatus(http.StatusOK)
	var created iam.CreatedUser
	r.decode(&created)
	u := created.User
	if u.Username != "bob" || u.DisplayName != "小明的号" || u.MemberID == nil || *u.MemberID != memberWalter ||
		len(u.Roles) != 1 || u.Roles[0].Name != "viewer" || !slices.Equal(u.Nodes, []string{"members.view"}) ||
		!u.MustChangePassword || len(u.ComponentIDs) != 0 || u.ComponentIDs == nil {
		t.Fatalf("新账号：%+v", u)
	}
	if len(created.TempPassword) != auth.TempPasswordLength {
		t.Fatalf("临时密码：%q", created.TempPassword)
	}
	if got := e.lastAuditDetail("admin.user_created"); got != `{"role_ids":[`+itoa(viewerRole)+`],"nodes":["members.view"],"member_id":2,"component_ids":[]}` {
		t.Fatalf("审计详情：%s", got)
	}
	// 临时密码能登录，首次登录必须改密码。
	me := e.client().login(&testUser{Username: "bob", Password: created.TempPassword})
	if !me.User.MustChangePassword {
		t.Fatal("临时密码的账号首次登录必须改密码")
	}

	// 只给必填的两项：不绑成员，没有角色。member_id 传 null 也一样。
	var minimal iam.CreatedUser
	e.c.post("/api/admin/users", map[string]any{"username": "carol", "display_name": "Carol", "member_id": nil}).
		wantStatus(http.StatusOK).decode(&minimal)
	if minimal.User.MemberID != nil || len(minimal.User.Roles) != 0 {
		t.Fatalf("账号：%+v", minimal.User)
	}
}

// iam 的错误代号原样返回；HTTP 层自己的参数校验是 400 invalid_input。
func TestCreateUserErrors(t *testing.T) {
	e := newAdminEnv(t)
	for _, tc := range []struct {
		body   map[string]any
		status int
		code   string
	}{
		{map[string]any{"username": "a", "display_name": "x"}, 400, "bad_username"},
		{map[string]any{"username": "frank", "display_name": "x"}, 400, "username_taken"},
		{map[string]any{"username": "FRANK", "display_name": "x"}, 400, "username_taken"},
		{map[string]any{"username": "eve", "display_name": "x", "role_ids": []int64{999}}, 400, "bad_role"},
		{map[string]any{"username": "eve", "display_name": "x", "member_id": 999}, 400, "bad_member"},
		{map[string]any{"username": "eve", "display_name": "x", "component_ids": []int64{999}}, 400, "bad_component"},
		{map[string]any{"username": "eve", "display_name": "x", "nodes": []string{"no.such.node"}}, 400, "bad_node"},
		{map[string]any{"username": "eve", "display_name": "   "}, 400, "invalid_input"},
		{map[string]any{"username": "eve", "display_name": strings.Repeat("长", 33)}, 400, "invalid_input"},
		// 以下是 HTTP 层的校验。
		{map[string]any{"username": "eve"}, 400, "invalid_input"},
		{map[string]any{"username": "eve", "display_name": "x", "role_ids": "1"}, 400, "invalid_input"},
		{map[string]any{"username": "eve", "display_name": "x", "member_id": "1"}, 400, "invalid_input"},
		// item_ids 不是这个接口的字段（授权组件叫 component_ids）：会被当成未知字段拒绝，而不是悄悄忽略。
		{map[string]any{"username": "eve", "display_name": "x", "item_ids": []int64{1}}, 400, "invalid_input"},
	} {
		r := e.c.post("/api/admin/users", tc.body)
		if r.status != tc.status {
			t.Fatalf("%v：%d %s", tc.body, r.status, r.body)
		}
		r.wantError(tc.status, tc.code)
	}
	if e.count(`SELECT COUNT(*) FROM users WHERE username = 'eve'`) != 0 {
		t.Fatal("出错的请求不该建出账号")
	}
	e.c.post("/api/admin/users", "not json").wantError(http.StatusBadRequest, "invalid_input")
}

// member_id：没传 / 传了 null / 传了值，三种情况分别是不改、解绑、改绑。
func TestUpdateUserMemberIDIsTriState(t *testing.T) {
	e := newAdminEnv(t)
	carol := e.makeUser("carol", userOpts{roles: []string{"member"}, member: memberFrank})
	path := "/api/admin/users/" + itoa(carol.ID)
	member := func() *int64 { return e.userView(carol.ID).MemberID }

	var v iam.UserView
	e.c.patch(path, map[string]any{}).wantStatus(http.StatusOK).decode(&v)
	if v.MemberID == nil || *v.MemberID != memberFrank {
		t.Fatalf("没传 member_id 不该改：%v", v.MemberID)
	}
	e.c.patch(path, map[string]any{"display_name": "Carol"}).wantStatus(http.StatusOK)
	if m := member(); m == nil || *m != memberFrank {
		t.Fatalf("只改显示名不该动成员：%v", m)
	}
	e.c.patch(path, map[string]any{"member_id": nil}).wantStatus(http.StatusOK)
	if m := member(); m != nil {
		t.Fatalf("传 null 应解绑：%v", *m)
	}
	if got := e.lastAuditDetail("admin.user_updated"); got != `{"member_id":null}` {
		t.Fatalf("审计详情：%s", got)
	}
	e.c.patch(path, map[string]any{"member_id": memberSM}).wantStatus(http.StatusOK)
	if m := member(); m == nil || *m != memberSM {
		t.Fatalf("应改绑：%v", m)
	}
	e.c.patch(path, map[string]any{"member_id": 999}).wantError(http.StatusBadRequest, "bad_member")
	e.c.patch(path, map[string]any{"member_id": "3"}).wantError(http.StatusBadRequest, "invalid_input")
	if m := member(); m == nil || *m != memberSM {
		t.Fatalf("出错时不该改：%v", m)
	}
}

// role_ids、nodes、component_ids：没传是不改，空数组是清空（null 与没传相同）。
func TestUpdateUserArraysAbsentVersusEmpty(t *testing.T) {
	e := newAdminEnv(t)
	carol := e.makeUser("carol", userOpts{roles: []string{"member"}, nodes: []string{"members.view"}, member: memberFrank})
	path := "/api/admin/users/" + itoa(carol.ID)

	e.c.patch(path, map[string]any{"display_name": "Carol", "role_ids": nil, "nodes": nil}).wantStatus(http.StatusOK)
	v := e.userView(carol.ID)
	if len(v.Roles) != 1 || !slices.Equal(v.Nodes, []string{"members.view"}) {
		t.Fatalf("没传（或 null）不该改：%+v", v)
	}
	e.c.patch(path, map[string]any{"nodes": []string{}}).wantStatus(http.StatusOK)
	v = e.userView(carol.ID)
	if len(v.Nodes) != 0 || len(v.Roles) != 1 {
		t.Fatalf("nodes 传空数组应清空写法、不动角色：%+v", v)
	}
	e.c.patch(path, map[string]any{"role_ids": []int64{}}).wantStatus(http.StatusOK)
	if v = e.userView(carol.ID); len(v.Roles) != 0 {
		t.Fatalf("role_ids 传空数组应去掉全部角色：%+v", v.Roles)
	}
	if got := e.lastAuditDetail("admin.user_updated"); got != `{"role_ids":[]}` {
		t.Fatalf("审计详情：%s", got)
	}
	e.c.patch(path, map[string]any{"role_ids": []int64{e.roleID("viewer")}, "nodes": []string{"-income.view.all"}}).
		wantStatus(http.StatusOK)
	v = e.userView(carol.ID)
	if len(v.Roles) != 1 || v.Roles[0].Name != "viewer" || !slices.Equal(v.Nodes, []string{"-income.view.all"}) ||
		slices.Contains(v.Permissions, "income.view.all") {
		t.Fatalf("改角色和写法：%+v", v)
	}
	// component_ids：完整管理员能改；不存在的组件 400。
	e.c.patch(path, map[string]any{"component_ids": []int64{}}).wantStatus(http.StatusOK)
	e.c.patch(path, map[string]any{"component_ids": []int64{999}}).wantError(http.StatusBadRequest, "bad_component")

	// 没有 income.view.all 的账号管理员：不传 component_ids 可以改别的；传了（哪怕是空数组）就 403。
	e.makeRole("useradmin", "admin.users")
	ua := e.makeUser("ua", userOpts{roles: []string{"useradmin"}, totp: true})
	plain := e.makeUser("plain", userOpts{})
	cu := e.loggedIn(ua)
	plainPath := "/api/admin/users/" + itoa(plain.ID)
	cu.patch(plainPath, map[string]any{"display_name": "Plain"}).wantStatus(http.StatusOK)
	errBody := cu.patch(plainPath, map[string]any{"component_ids": []int64{}}).wantError(http.StatusForbidden, "forbidden")
	if errBody.Detail != "授权组件需要「查看全部流水」权限" {
		t.Fatalf("文案：%s", errBody.Detail)
	}
	cu.post("/api/admin/users", map[string]any{"username": "eve", "display_name": "Eve", "component_ids": []int64{}}).
		wantStatus(http.StatusOK)
}

func TestAdminRulesComeBackUnchanged(t *testing.T) {
	e := newAdminEnv(t)
	self := "/api/admin/users/" + itoa(e.admin.ID)
	e.c.patch(self, map[string]any{"role_ids": []int64{}}).wantError(http.StatusBadRequest, "self_change")
	e.c.patch(self, map[string]any{"display_name": "老大"}).wantStatus(http.StatusOK) // 只改显示名可以对自己
	// 绑定的成员也可以对自己改（带 * 的绑到谁都不多看到东西）；连带不能对自己改的字段仍是 self_change、什么都不改。
	var v struct {
		MemberID   *int64  `json:"member_id"`
		SelfMember *string `json:"self_member"`
	}
	e.c.patch(self, map[string]any{"member_id": memberWalter}).wantStatus(http.StatusOK).decode(&v)
	if v.MemberID == nil || *v.MemberID != memberWalter || v.SelfMember == nil || *v.SelfMember != "any" {
		t.Fatalf("对自己绑定成员：%+v", v)
	}
	e.c.patch(self, map[string]any{"member_id": nil, "role_ids": []int64{}}).wantError(http.StatusBadRequest, "self_change")
	e.c.patch(self, map[string]any{"member_id": nil}).wantStatus(http.StatusOK).decode(&v)
	if v.MemberID != nil {
		t.Fatalf("对自己解绑：%+v", v)
	}
	e.c.post(self+"/reset-password", nil).wantError(http.StatusBadRequest, "self_change")
	e.c.patch("/api/admin/users/9999", map[string]any{"display_name": "x"}).wantError(http.StatusNotFound, "not_found")
	e.c.post("/api/admin/users/9999/unlock", nil).wantError(http.StatusNotFound, "not_found")
	e.c.patch("/api/admin/users/abc", map[string]any{}).wantError(http.StatusBadRequest, "invalid_input")

	// 权限比自己多的账号不能管。
	e.makeRole("useradmin", "admin.users")
	cu := e.loggedIn(e.makeUser("ua", userOpts{roles: []string{"useradmin"}, totp: true}))
	errBody := cu.post("/api/admin/users/"+itoa(e.admin.ID)+"/reset-password", nil).wantError(http.StatusForbidden, "forbidden")
	// 文案说出差在哪些节点上。
	if !strings.HasPrefix(errBody.Detail, "不能管理权限比你多的账号：admin.audit、admin.roles、") {
		t.Fatalf("文案：%s", errBody.Detail)
	}
	errBody = cu.post("/api/admin/users", map[string]any{"username": "eve", "display_name": "Eve", "role_ids": []int64{e.roleID("admin")}}).
		wantError(http.StatusForbidden, "forbidden")
	if !strings.HasPrefix(errBody.Detail, "不能授予你自己没有的权限：admin.audit、admin.roles、") ||
		strings.Contains(errBody.Detail, "admin.users") {
		t.Fatalf("文案：%s", errBody.Detail)
	}

	// 角色：标识格式、重复、系统角色。
	e.c.post("/api/admin/roles", map[string]any{"name": "9x", "display_name": "x"}).wantError(http.StatusBadRequest, "bad_role_name")
	e.c.post("/api/admin/roles", map[string]any{"name": "Viewer", "display_name": "x"}).wantError(http.StatusBadRequest, "role_exists")
	adminRole := "/api/admin/roles/" + itoa(e.roleID("admin"))
	e.c.patch(adminRole, map[string]any{"display_name": "x"}).wantError(http.StatusBadRequest, "system_role")
	e.c.delete(adminRole).wantError(http.StatusBadRequest, "system_role")
	e.c.delete("/api/admin/roles/9999").wantError(http.StatusNotFound, "not_found")

	// 最后一个完整管理员：拥有全部权限的人都靠一个自建角色，把它改掉就一个都不剩了。
	super := e.makeRole("super", "*")
	boss := e.makeUser("boss", userOpts{roles: []string{"super"}, totp: true})
	if _, err := e.conn.Exec(`DELETE FROM user_roles WHERE user_id = ?`, e.admin.ID); err != nil {
		t.Fatal(err)
	}
	cb := e.loggedIn(boss)
	cb.patch("/api/admin/roles/"+itoa(super), map[string]any{"nodes": []string{"members.view"}}).
		wantError(http.StatusBadRequest, "last_admin")
	cb.delete("/api/admin/roles/"+itoa(super)).wantError(http.StatusBadRequest, "last_admin")
}

func TestAdminAccountActions(t *testing.T) {
	e := newAdminEnv(t)
	carol := e.makeUser("carol", userOpts{roles: []string{"viewer"}, totp: true})
	cc := e.loggedIn(carol)
	path := "/api/admin/users/" + itoa(carol.ID)

	// 吊销会话。
	var ok okBody
	e.c.post(path+"/revoke-sessions", nil).wantStatus(http.StatusOK).decode(&ok)
	if !ok.OK {
		t.Fatal("应返回 {ok: true}")
	}
	cc.get("/api/auth/me").wantError(http.StatusUnauthorized, "not_authenticated")

	// 重置两步验证：能只用密码登录了。
	e.c.post(path+"/reset-totp", nil).wantStatus(http.StatusOK)
	if v := e.userView(carol.ID); v.TOTPEnabled {
		t.Fatal("两步验证应已清除")
	}
	carol.TOTPSecret = ""
	e.loggedIn(carol)

	// 锁定后解锁。
	for range 5 {
		e.client().post("/api/auth/login", map[string]string{"username": "carol", "password": "nope"})
	}
	if v := e.userView(carol.ID); !v.Locked {
		t.Fatal("应已锁定")
	}
	e.c.post(path+"/unlock", nil).wantStatus(http.StatusOK)
	if v := e.userView(carol.ID); v.Locked {
		t.Fatal("应已解锁")
	}

	// 重置密码：拿到临时密码，旧密码失效，首次登录必须改。
	var temp iam.TempPassword
	e.c.post(path+"/reset-password", nil).wantStatus(http.StatusOK).decode(&temp)
	if len(temp.TempPassword) != auth.TempPasswordLength {
		t.Fatalf("临时密码：%q", temp.TempPassword)
	}
	e.client().post("/api/auth/login", map[string]string{"username": "carol", "password": testPassword}).
		wantError(http.StatusUnauthorized, "invalid_credentials")
	me := e.client().login(&testUser{Username: "carol", Password: temp.TempPassword})
	if !me.User.MustChangePassword {
		t.Fatal("重置后首次登录必须改密码")
	}

	// 停用：会话全部失效。
	cc = e.loggedIn(&testUser{Username: "carol", Password: temp.TempPassword})
	e.c.patch(path, map[string]any{"is_active": false}).wantStatus(http.StatusOK)
	cc.get("/api/auth/me").wantError(http.StatusUnauthorized, "not_authenticated")
}

func TestRoleManagement(t *testing.T) {
	e := newAdminEnv(t)
	var created iam.RoleView
	e.c.post("/api/admin/roles", map[string]any{
		"name": " Auditor ", "display_name": "审计员", "description": "只看审计", "nodes": []string{"admin.audit", "members.*"},
	}).wantStatus(http.StatusOK).decode(&created)
	if created.Name != "auditor" || created.Description != "只看审计" || created.IsSystem ||
		!slices.Equal(created.Nodes, []string{"admin.audit", "members.*"}) ||
		!slices.Equal(created.Permissions, []string{"admin.audit", "members.manage", "members.view"}) {
		t.Fatalf("新角色：%+v", created)
	}
	path := "/api/admin/roles/" + itoa(created.ID)
	var updated iam.RoleView
	e.c.patch(path, map[string]any{"description": "改过了"}).wantStatus(http.StatusOK).decode(&updated)
	if updated.Description != "改过了" || len(updated.Nodes) != 2 {
		t.Fatalf("只改描述：%+v", updated)
	}
	e.c.patch(path, map[string]any{"nodes": []string{}}).wantStatus(http.StatusOK).decode(&updated)
	if len(updated.Nodes) != 0 || updated.Nodes == nil {
		t.Fatalf("nodes 传空数组应清空：%+v", updated)
	}
	var list []iam.RoleView
	e.c.get("/api/admin/roles").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 6 || list[0].Name != "admin" || !list[0].IsSystem || list[5].Name != "auditor" {
		t.Fatalf("角色列表：%+v", list)
	}
	e.c.delete(path).wantStatus(http.StatusOK)
	e.c.delete(path).wantError(http.StatusNotFound, "not_found")
}

func TestPermissionNodesAndAudit(t *testing.T) {
	e := newAdminEnv(t)
	var nodes []iam.NodeView
	e.c.get("/api/auth/permission-nodes").wantStatus(http.StatusOK).decode(&nodes)
	if len(nodes) != len(perm.Nodes()) || nodes[0].Key != perm.Nodes()[0].Key || nodes[0].Label == "" || nodes[0].Group == "" {
		t.Fatalf("节点登记表：%+v", nodes)
	}

	for _, name := range []string{"r1", "r2", "r3"} {
		e.c.post("/api/admin/roles", map[string]any{"name": name, "display_name": name}).wantStatus(http.StatusOK)
	}
	var page audit.Page
	e.c.get("/api/admin/audit?limit=2&action=admin.role_").wantStatus(http.StatusOK).decode(&page)
	if len(page.Items) != 2 || page.NextBeforeID == nil || *page.Items[0].Target != "r3" || page.Items[0].Action != "admin.role_created" {
		t.Fatalf("第一页：%+v", page)
	}
	if *page.Items[0].Username != "frank" || *page.Items[0].IP != "192.0.2.10" {
		t.Fatalf("审计的操作人和来源：%+v", page.Items[0])
	}
	var next audit.Page
	e.c.get("/api/admin/audit?limit=2&action=admin.role_&before_id=" + itoa(*page.NextBeforeID)).
		wantStatus(http.StatusOK).decode(&next)
	if len(next.Items) != 1 || *next.Items[0].Target != "r1" || next.NextBeforeID != nil {
		t.Fatalf("第二页：%+v", next)
	}
	e.c.get("/api/admin/audit?username=FRANK&action=auth.login").wantStatus(http.StatusOK).decode(&page)
	if len(page.Items) != 1 {
		t.Fatalf("按操作人筛：%+v", page)
	}
	e.c.get("/api/admin/audit?limit=201").wantError(http.StatusBadRequest, "invalid_input")
	e.c.get("/api/admin/audit?limit=abc").wantError(http.StatusBadRequest, "invalid_input")
	e.c.get("/api/admin/audit?action="+strings.Repeat("a", 65)).wantError(http.StatusBadRequest, "invalid_input")
}
