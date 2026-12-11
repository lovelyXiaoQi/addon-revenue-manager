package iam

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"arris/internal/audit"
	"arris/internal/perm"
)

// roleAdmin 是只能管理角色、另外只有 extra 这些节点的账号。
func (e *env) roleAdmin(extra ...string) (*testUser, *Principal) {
	e.t.Helper()
	e.makeRole("roleadmin", append([]string{"admin.roles"}, extra...)...)
	u := e.makeUser("roleadmin", userOpts{roles: []string{"roleadmin"}, totp: true})
	return u, e.principal(u)
}

// 移植自 test_last_full_admin_cannot_be_removed；删角色这条路径同理。
func TestLastFullAdminCannotBeRemoved(t *testing.T) {
	e := newEnv(t)
	roleID := e.makeRole("ops", "*")
	ops := e.makeUser("ops", userOpts{roles: []string{"ops"}, totp: true})
	c := e.principal(ops)
	// ops 是唯一的完整管理员；把自己这个角色削成只剩 admin.roles 必须失败。
	_, err := e.svc.UpdateRole(e.ctx, c, roleID, UpdateRoleInput{Nodes: &[]string{"admin.roles"}})
	wantErrMsg(t, err, 400, "last_admin", "至少要保留一个拥有全部权限的启用账号")
	nodes, err := queryStrings(e.ctx, e.conn, `SELECT node FROM role_permissions WHERE role_id = ?`, roleID)
	must(t, err)
	if fmt.Sprint(nodes) != "[*]" {
		t.Fatalf("被拒的修改应回滚: %v", nodes)
	}
	// 加一条否定写法也会让它不再是"全部权限"。
	_, err = e.svc.UpdateRole(e.ctx, c, roleID, UpdateRoleInput{Nodes: &[]string{"*", "-admin.audit"}})
	wantErr(t, err, 400, "last_admin")

	err = e.svc.DeleteRole(e.ctx, c, roleID)
	wantErr(t, err, 400, "last_admin")
	if e.count(`SELECT COUNT(*) FROM roles WHERE id = ?`, roleID) != 1 || e.count(`SELECT COUNT(*) FROM user_roles WHERE role_id = ?`, roleID) != 1 {
		t.Fatal("被拒的删除应回滚")
	}
	if len(e.audits("admin.role_updated"))+len(e.audits("admin.role_deleted")) != 0 {
		t.Fatal("不应写审计")
	}

	// 还有别的完整管理员时就可以。
	e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, err = e.svc.UpdateRole(e.ctx, c, roleID, UpdateRoleInput{Nodes: &[]string{"admin.roles"}})
	must(t, err)
}

// 停用的完整管理员不算。
func TestDisabledFullAdminsDoNotCount(t *testing.T) {
	e := newEnv(t)
	roleID := e.makeRole("ops", "*")
	c := e.principal(e.makeUser("ops", userOpts{roles: []string{"ops"}, totp: true}))
	e.makeUser("sleeping", userOpts{roles: []string{"admin"}, inactive: true})
	e.makeUser("almost", userOpts{roles: []string{"admin"}, nodes: []string{"-admin.audit"}})
	err := e.svc.DeleteRole(e.ctx, c, roleID)
	wantErr(t, err, 400, "last_admin")
}

// 移植自 test_system_role_is_read_only。
func TestSystemRoleIsReadOnly(t *testing.T) {
	e := newEnv(t)
	_, c := e.admin()
	adminRole := e.roleID("admin")
	_, err := e.svc.UpdateRole(e.ctx, c, adminRole, UpdateRoleInput{Nodes: &[]string{}})
	wantErrMsg(t, err, 400, "system_role", "系统角色不能修改")
	_, err = e.svc.UpdateRole(e.ctx, c, adminRole, UpdateRoleInput{DisplayName: ptr("老大")})
	wantErr(t, err, 400, "system_role")
	wantErrMsg(t, e.svc.DeleteRole(e.ctx, c, adminRole), 400, "system_role", "系统角色不能删除")
}

// 移植自 test_role_crud_and_audit。
func TestRoleCRUDAndAudit(t *testing.T) {
	e := newEnv(t)
	boss, c := e.admin()
	created, err := e.svc.CreateRole(e.ctx, c, CreateRoleInput{
		Name: " Artist ", DisplayName: " 美术 ", Description: " 画图的 ", Nodes: []string{"balance.view.own"},
	})
	must(t, err)
	if created.Name != "artist" || created.DisplayName != "美术" || created.Description != "画图的" || created.IsSystem ||
		fmt.Sprint(created.Nodes) != "[balance.view.own]" || created.UserCount != 0 {
		t.Fatalf("新角色: %+v", created)
	}
	e.expectAudit("admin.role_created", boss, "artist", `{"nodes":["balance.view.own"]}`)

	updated, err := e.svc.UpdateRole(e.ctx, c, created.ID, UpdateRoleInput{Nodes: &[]string{"income.view.own", "balance.view.own"}})
	must(t, err)
	if fmt.Sprint(updated.Permissions) != "[balance.view.own income.view.own]" {
		t.Fatalf("permissions = %v", updated.Permissions)
	}
	e.expectAudit("admin.role_updated", boss, "artist", `{"nodes":["balance.view.own","income.view.own"]}`)

	must(t, e.svc.DeleteRole(e.ctx, c, created.ID))
	e.expectAudit("admin.role_deleted", boss, "artist", "")
	if e.count(`SELECT COUNT(*) FROM roles WHERE id = ?`, created.ID) != 0 {
		t.Fatal("应已删除")
	}
	wantErrMsg(t, e.svc.DeleteRole(e.ctx, c, created.ID), 404, "not_found", "角色不存在")
	_, err = e.svc.UpdateRole(e.ctx, c, created.ID, UpdateRoleInput{DisplayName: ptr("x")})
	wantErr(t, err, 404, "not_found")

	page, err := e.svc.ListAudit(e.ctx, c, audit.Filter{Action: "admin.role_"})
	must(t, err)
	var actions []string
	for _, it := range page.Items {
		actions = append(actions, it.Action)
	}
	if strings.Join(actions, ",") != "admin.role_deleted,admin.role_updated,admin.role_created" {
		t.Fatalf("审计: %v", actions)
	}
	page, err = e.svc.ListAudit(e.ctx, c, audit.Filter{Action: "admin_role"})
	must(t, err)
	if len(page.Items) != 0 {
		t.Fatal("下划线按字面匹配")
	}
	_, err = e.svc.ListAudit(e.ctx, c, audit.Filter{Limit: 201})
	wantErr(t, err, 400, "invalid_input")

	// 看审计需要 admin.audit。
	_, roles := e.roleAdmin()
	_, err = e.svc.ListAudit(e.ctx, roles, audit.Filter{})
	wantErr(t, err, 403, "forbidden")
}

// 改显示名记审计，改描述不记。
func TestUpdateRoleAuditDetail(t *testing.T) {
	e := newEnv(t)
	boss, c := e.admin()
	roleID := e.roleID("finance")
	v, err := e.svc.UpdateRole(e.ctx, c, roleID, UpdateRoleInput{DisplayName: ptr("会计"), Description: ptr("  记账  ")})
	must(t, err)
	if v.DisplayName != "会计" || v.Description != "记账" {
		t.Fatalf("角色: %+v", v)
	}
	e.expectAudit("admin.role_updated", boss, "finance", `{"display_name":"会计"}`)
	_, err = e.svc.UpdateRole(e.ctx, c, roleID, UpdateRoleInput{Description: ptr("")})
	must(t, err)
	e.expectAudit("admin.role_updated", boss, "finance", "")
}

// 移植自 test_bad_input_is_rejected 的角色部分，并补上其余格式错误。
func TestCreateRoleRejectsBadInput(t *testing.T) {
	e := newEnv(t)
	_, c := e.admin()
	cases := []struct {
		name string
		in   CreateRoleInput
		code string
		msg  string
	}{
		{"标识太短", CreateRoleInput{Name: "x", DisplayName: "x", Nodes: []string{"foo"}}, "bad_role_name", "小写字母开头的 2-32 位"},
		{"数字开头", CreateRoleInput{Name: "1abc", DisplayName: "x"}, "bad_role_name", ""},
		{"有空格", CreateRoleInput{Name: "a b", DisplayName: "x"}, "bad_role_name", ""},
		{"太长", CreateRoleInput{Name: "a" + strings.Repeat("b", 32), DisplayName: "x"}, "bad_role_name", ""},
		{"重复", CreateRoleInput{Name: "finance", DisplayName: "x"}, "role_exists", "角色标识已存在"},
		{"重复（大小写）", CreateRoleInput{Name: "FINANCE", DisplayName: "x"}, "role_exists", ""},
		{"写法不认识", CreateRoleInput{Name: "team", DisplayName: "x", Nodes: []string{"foo"}}, "bad_node", "没有匹配任何已知权限的节点：foo"},
		{"显示名为空", CreateRoleInput{Name: "team", DisplayName: ""}, "invalid_input", "显示名"},
		{"描述太长", CreateRoleInput{Name: "team", DisplayName: "x", Description: strings.Repeat("述", 201)}, "invalid_input", "描述不能超过 200 个字符"},
		{"写法太多", CreateRoleInput{Name: "team", DisplayName: "x", Nodes: make([]string, 65)}, "invalid_input", "权限节点最多 64 条"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.svc.CreateRole(e.ctx, c, tc.in)
			wantErrMsg(t, err, 400, tc.code, tc.msg)
		})
	}
	if e.count(`SELECT COUNT(*) FROM roles`) != 5 || e.count(`SELECT COUNT(*) FROM audit_log`) != 0 {
		t.Fatal("不应留下角色或审计")
	}
	_, err := e.svc.UpdateRole(e.ctx, c, e.roleID("finance"), UpdateRoleInput{Nodes: &[]string{"nope"}})
	wantErr(t, err, 400, "bad_node")
	_, err = e.svc.UpdateRole(e.ctx, c, e.roleID("finance"), UpdateRoleInput{Description: ptr(strings.Repeat("述", 201))})
	wantErr(t, err, 400, "invalid_input")
	_, err = e.svc.UpdateRole(e.ctx, c, e.roleID("finance"), UpdateRoleInput{DisplayName: ptr(" ")})
	wantErr(t, err, 400, "invalid_input")
}

func TestCannotCreateARoleWithMoreThanYouHave(t *testing.T) {
	e := newEnv(t)
	_, c := e.roleAdmin("members.view")
	_, err := e.svc.CreateRole(e.ctx, c, CreateRoleInput{Name: "team", DisplayName: "x", Nodes: []string{"members.*"}})
	wantErrMsg(t, err, 403, "forbidden", "不能授予你自己没有的权限")
	_, err = e.svc.CreateRole(e.ctx, c, CreateRoleInput{Name: "team", DisplayName: "x", Nodes: []string{"*", "-members.manage"}})
	wantErr(t, err, 403, "forbidden")
	// 自己有的、以及纯否定写法都可以。
	_, err = e.svc.CreateRole(e.ctx, c, CreateRoleInput{Name: "team", DisplayName: "x", Nodes: []string{"members.view", "-items.manage"}})
	must(t, err)
}

// 角色分配给了权限比操作人多的账号：不能改、不能删。
func TestRoleHeldByAMorePrivilegedAccount(t *testing.T) {
	e := newEnv(t)
	_, c := e.roleAdmin("members.view")
	teamID := e.makeRole("team", "members.view")
	e.makeUser("bigshot", userOpts{roles: []string{"team", "finance"}})
	_, err := e.svc.UpdateRole(e.ctx, c, teamID, UpdateRoleInput{DisplayName: ptr("组")})
	wantErrMsg(t, err, 403, "forbidden", "这个角色分配给了权限比你多的账号，不能修改")
	wantErrMsg(t, e.svc.DeleteRole(e.ctx, c, teamID), 403, "forbidden", "这个角色分配给了权限比你多的账号，不能删除")

	// 持有者有授权组件、操作人不能看全部流水：同样算权限比他多。
	guestRole := e.makeRole("guestrole", "members.view")
	e.makeUser("guest", userOpts{roles: []string{"guestrole"}, components: []int64{componentMech}})
	_, err = e.svc.UpdateRole(e.ctx, c, guestRole, UpdateRoleInput{DisplayName: ptr("访客")})
	wantErrMsg(t, err, 403, "forbidden", "不能修改")
	wantErrMsg(t, e.svc.DeleteRole(e.ctx, c, guestRole), 403, "forbidden", "不能删除")
}

// 改完后的写法、以及持有者改完后的权限都要被覆盖。
func TestRoleUpdateCannotGrantMore(t *testing.T) {
	e := newEnv(t)
	_, c := e.roleAdmin("members.view", "items.view")
	teamID := e.makeRole("team", "members.view")
	small := e.makeUser("small", userOpts{roles: []string{"team"}})
	_, err := e.svc.UpdateRole(e.ctx, c, teamID, UpdateRoleInput{Nodes: &[]string{"members.view", "payments.view.all"}})
	wantErrMsg(t, err, 403, "forbidden", "不能授予你自己没有的权限")

	// 去掉角色里的否定写法会让持有者多出权限：small 另有单独的 balance.view.all，被 limits 角色否定掉了。
	limitsID := e.makeRole("limits", "-balance.view.all")
	_, err = e.conn.Exec(`INSERT INTO user_roles (user_id, role_id) VALUES (?, ?)`, small.ID, limitsID)
	must(t, err)
	_, err = e.conn.Exec(`INSERT INTO user_permissions (user_id, node) VALUES (?, 'balance.view.all')`, small.ID)
	must(t, err)
	_, err = e.svc.UpdateRole(e.ctx, c, limitsID, UpdateRoleInput{Nodes: &[]string{}})
	wantErrMsg(t, err, 403, "forbidden", "不能授予你自己没有的权限")
	// 删除这个角色同理。
	wantErrMsg(t, e.svc.DeleteRole(e.ctx, c, limitsID), 403, "forbidden", "不能授予你自己没有的权限")
	if e.count(`SELECT COUNT(*) FROM role_permissions WHERE role_id = ?`, limitsID) != 1 || e.count(`SELECT COUNT(*) FROM roles WHERE id = ?`, limitsID) != 1 {
		t.Fatal("被拒的修改和删除应回滚")
	}
	// 改成操作人有的节点可以。
	v, err := e.svc.UpdateRole(e.ctx, c, teamID, UpdateRoleInput{Nodes: &[]string{"members.view", "items.view"}})
	must(t, err)
	if v.UserCount != 1 {
		t.Fatalf("user_count = %d", v.UserCount)
	}
}

func TestDeleteRoleRemovesItFromHolders(t *testing.T) {
	e := newEnv(t)
	_, c := e.admin()
	teamID := e.makeRole("team", "members.view")
	u := e.makeUser("member1", userOpts{roles: []string{"team", "member"}})
	must(t, e.svc.DeleteRole(e.ctx, c, teamID))
	p := e.principal(u)
	if p.Has("members.view") || !p.Has("balance.view.own") {
		t.Fatalf("删除角色后持有者的权限: %v", p.Perms)
	}
}

func TestListRoles(t *testing.T) {
	e := newEnv(t)
	_, c := e.admin()
	e.makeRole("zeta", "members.view")
	e.makeUser("f1", userOpts{roles: []string{"finance"}})
	e.makeUser("f2", userOpts{roles: []string{"finance"}, inactive: true})
	roles, err := e.svc.ListRoles(e.ctx, c)
	must(t, err)
	var names []string
	for _, r := range roles {
		names = append(names, r.Name)
	}
	if strings.Join(names, ",") != "admin,finance,member,viewer,visitor,zeta" {
		t.Fatalf("顺序: %v", names)
	}
	admin, finance := roles[0], roles[1]
	if !admin.IsSystem || fmt.Sprint(admin.Nodes) != "[*]" || len(admin.Permissions) != len(perm.Keys()) || admin.UserCount != 1 {
		t.Fatalf("admin: %+v", admin)
	}
	if finance.IsSystem || finance.UserCount != 2 || finance.DisplayName != "财务" || finance.Description == "" {
		t.Fatalf("finance: %+v", finance)
	}
	var keys map[string]any
	must(t, json.Unmarshal(mustJSON(t, finance), &keys))
	for _, k := range []string{"id", "name", "display_name", "description", "is_system", "nodes", "permissions", "user_count"} {
		if _, ok := keys[k]; !ok {
			t.Fatalf("缺少 %s", k)
		}
	}

	// 只有 admin.users 的人也能看（给账号分配角色要用），但不能改。
	e.makeRole("usersonly", "admin.users")
	p := e.principal(e.makeUser("hr", userOpts{roles: []string{"usersonly"}, totp: true}))
	if _, err := e.svc.ListRoles(e.ctx, p); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.CreateRole(e.ctx, p, CreateRoleInput{Name: "team", DisplayName: "x"})
	wantErr(t, err, 403, "forbidden")
	_, err = e.svc.UpdateRole(e.ctx, p, e.roleID("zeta"), UpdateRoleInput{DisplayName: ptr("x")})
	wantErr(t, err, 403, "forbidden")
	wantErr(t, e.svc.DeleteRole(e.ctx, p, e.roleID("zeta")), 403, "forbidden")

	viewer := e.principal(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	_, err = e.svc.ListRoles(e.ctx, viewer)
	wantErr(t, err, 403, "forbidden")
}
