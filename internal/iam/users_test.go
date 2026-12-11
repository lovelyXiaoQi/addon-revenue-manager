package iam

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
)

// admin 建一个开了两步验证的管理员 boss，返回账号和它的 Principal。
func (e *env) admin() (*testUser, *Principal) {
	e.t.Helper()
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	return boss, e.principal(boss)
}

// userManager 是能管理账号、但数据权限只有 .own 的账号，绑定小明。
func (e *env) userManager() (*testUser, *Principal) {
	e.t.Helper()
	e.makeRole("helpdesk", "admin.users", "balance.view.own", "payments.view.own")
	u := e.makeUser("helpdesk", userOpts{roles: []string{"helpdesk"}, totp: true, member: memberWalter})
	return u, e.principal(u)
}

func (e *env) userCount(username string) int {
	return e.count(`SELECT COUNT(*) FROM users WHERE username = ?`, username)
}

// 移植自 test_create_user_returns_a_one_time_password。
func TestCreateUserReturnsAOneTimePassword(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	memberRole := e.roleID("member")
	res, err := e.svc.CreateUser(e.ctx, admin, CreateUserInput{
		Username: " walter ", DisplayName: " 小明 ", MemberID: ptr(memberWalter), RoleIDs: []int64{memberRole, memberRole},
	})
	must(t, err)
	if len(res.TempPassword) < 16 {
		t.Fatalf("临时密码太短: %d", len(res.TempPassword))
	}
	u := res.User
	if u.Username != "walter" || u.DisplayName != "小明" || !u.MustChangePassword || u.MemberName == nil ||
		*u.MemberName != "小明" || len(u.Roles) != 1 || u.Roles[0].Name != "member" || !u.IsActive || u.TOTPEnabled {
		t.Fatalf("新账号: %+v", u)
	}
	e.expectAudit("admin.user_created", boss, "walter",
		fmt.Sprintf(`{"role_ids":[%d],"nodes":[],"member_id":2,"component_ids":[]}`, memberRole))

	login, err := e.login("walter", res.TempPassword, "")
	must(t, err)
	if !login.Me.User.MustChangePassword {
		t.Fatal("首次登录必须改密码")
	}
	p := e.reload(login.Session.Token)
	wantErr(t, p.RequireScope("payments.view"), 403, "password_change_required")

	var changedAt, createdAt int64
	must(t, e.conn.QueryRow(`SELECT password_changed_at, created_at FROM users WHERE id = ?`, u.ID).Scan(&changedAt, &createdAt))
	if changedAt != e.clock.Now().Unix() || createdAt != changedAt {
		t.Fatal("时间戳")
	}
}

// 移植自 test_bad_input_is_rejected，并补上格式上限。都不应留下账号或审计。
func TestCreateUserRejectsBadInput(t *testing.T) {
	e := newEnv(t)
	_, admin := e.admin()
	long := func(n int) string { return strings.Repeat("x", n) }
	cases := []struct {
		name   string
		in     CreateUserInput
		status int
		code   string
		msg    string
	}{
		{"用户名有空格", CreateUserInput{Username: "a b", DisplayName: "x"}, 400, "bad_username", "2-32 位"},
		{"用户名太短", CreateUserInput{Username: "a", DisplayName: "x"}, 400, "bad_username", ""},
		{"用户名太长", CreateUserInput{Username: long(33), DisplayName: "x"}, 400, "bad_username", ""},
		{"用户名有中文", CreateUserInput{Username: "小明", DisplayName: "x"}, 400, "bad_username", ""},
		{"重名", CreateUserInput{Username: "boss", DisplayName: "x"}, 400, "username_taken", "用户名已存在"},
		{"重名不分大小写", CreateUserInput{Username: "BOSS", DisplayName: "x"}, 400, "username_taken", ""},
		{"写法不认识", CreateUserInput{Username: "newbie", DisplayName: "x", Nodes: []string{"nope.nope"}}, 400, "bad_node", "没有匹配任何已知权限的节点：nope.nope"},
		{"写法格式不对", CreateUserInput{Username: "newbie", DisplayName: "x", Nodes: []string{"Bad Node"}}, 400, "bad_node", "权限节点格式不对"},
		{"角色不存在", CreateUserInput{Username: "newbie", DisplayName: "x", RoleIDs: []int64{999}}, 400, "bad_role", "角色不存在"},
		{"成员不存在", CreateUserInput{Username: "newbie", DisplayName: "x", MemberID: ptr(int64(99))}, 400, "bad_member", "成员不存在"},
		{"组件不存在", CreateUserInput{Username: "newbie", DisplayName: "x", ComponentIDs: []int64{1, 99}}, 400, "bad_component", "组件不存在"},
		{"显示名为空", CreateUserInput{Username: "newbie", DisplayName: "  "}, 400, "invalid_input", "显示名应为 1–32 个字符"},
		{"显示名太长", CreateUserInput{Username: "newbie", DisplayName: strings.Repeat("名", 33)}, 400, "invalid_input", "显示名"},
		{"写法太多", CreateUserInput{Username: "newbie", DisplayName: "x", Nodes: make([]string, 65)}, 400, "invalid_input", "权限节点最多 64 条"},
		{"写法太长", CreateUserInput{Username: "newbie", DisplayName: "x", Nodes: []string{long(65)}}, 400, "invalid_input", "单条权限节点不能超过 64 个字符"},
		{"角色太多", CreateUserInput{Username: "newbie", DisplayName: "x", RoleIDs: make([]int64, 33)}, 400, "invalid_input", "角色最多 32 个"},
		{"组件太多", CreateUserInput{Username: "newbie", DisplayName: "x", ComponentIDs: make([]int64, 201)}, 400, "invalid_input", "授权组件最多 200 个"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, err := e.svc.CreateUser(e.ctx, admin, c.in)
			wantErrMsg(t, err, c.status, c.code, c.msg)
		})
	}
	if n := e.count(`SELECT COUNT(*) FROM users`); n != 1 {
		t.Fatalf("不应创建账号, got %d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log`); n != 0 {
		t.Fatalf("不应写审计, got %d", n)
	}
	// 边界值接受。
	_, err := e.svc.CreateUser(e.ctx, admin, CreateUserInput{
		Username: "a." + long(30), DisplayName: strings.Repeat("名", 32), Nodes: []string{" items.view "},
	})
	must(t, err)
}

// 移植自 test_reset_password_signs_the_user_out；另外重置会解除登录锁定。
func TestResetPasswordSignsTheUserOut(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	target := e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter})
	victim := e.session(target)
	for i := 0; i < 5; i++ {
		e.login("walter", "nope", "")
	}
	res, err := e.svc.ResetPassword(e.ctx, admin, target.ID)
	must(t, err)
	_, err = e.authenticate(victim.Token)
	wantErr(t, err, 401, "not_authenticated")
	login, err := e.login("walter", res.TempPassword, "")
	must(t, err)
	if !login.Me.User.MustChangePassword {
		t.Fatal("重置后必须改密码")
	}
	e.expectAudit("admin.password_reset", boss, "walter", "")
	if raw := string(mustJSON(t, res)); !strings.HasPrefix(raw, `{"temp_password":"`) {
		t.Fatalf("JSON: %s", raw)
	}
}

// 移植自 test_disable_ends_sessions。
func TestDisableEndsSessions(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	target := e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter})
	sess := e.session(target)
	v, err := e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{IsActive: ptr(false)})
	must(t, err)
	if v.IsActive || v.ActiveSessions != 0 {
		t.Fatalf("停用后: %+v", v)
	}
	_, err = e.authenticate(sess.Token)
	wantErr(t, err, 401, "not_authenticated")
	e.expectAudit("admin.user_updated", boss, "walter", `{"is_active":false}`)
	_, err = e.login("walter", testPassword, "")
	wantErr(t, err, 401, "invalid_credentials")

	// 重新启用不吊销什么，也能照常登录。
	_, err = e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{IsActive: ptr(true)})
	must(t, err)
	if _, err := e.login("walter", testPassword, ""); err != nil {
		t.Fatal(err)
	}
}

// 移植自 test_member_binding_changes_only_when_sent。
func TestMemberBindingChangesOnlyWhenSent(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	target := e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter})
	v, err := e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{DisplayName: ptr("七")})
	must(t, err)
	if v.MemberName == nil || *v.MemberName != "小明" || v.DisplayName != "七" {
		t.Fatalf("没带 member_id 时不改绑定: %+v", v)
	}
	e.expectAudit("admin.user_updated", boss, "walter", `{"display_name":"七"}`)

	v, err = e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{DisplayName: ptr("七"), MemberIDSet: true})
	must(t, err)
	if v.MemberID != nil || v.MemberName != nil {
		t.Fatalf("显式传 null 应解绑: %+v", v)
	}
	if raw := string(mustJSON(t, v)); !strings.Contains(raw, `"member_id":null,"member_name":null`) {
		t.Fatalf("JSON: %s", raw)
	}
	// 显示名没变（还是"七"），只记真的变了的 member_id。
	e.expectAudit("admin.user_updated", boss, "walter", `{"member_id":null}`)
	if n := e.count(`SELECT COUNT(*) FROM users WHERE id = ? AND member_id IS NULL`, target.ID); n != 1 {
		t.Fatal("库里应已解绑")
	}

	v, err = e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberSM)})
	must(t, err)
	if *v.MemberName != "司马某" {
		t.Fatal("改绑")
	}
	_, err = e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(int64(99))})
	wantErr(t, err, 400, "bad_member")
}

// 移植自 test_unlock。解锁不能对自己（评审 H2）。
func TestUnlock(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	target := e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter})
	for i := 0; i < 5; i++ {
		e.login("walter", "nope", "")
	}
	users, err := e.svc.ListUsers(e.ctx, admin)
	must(t, err)
	if len(users) != 2 || users[0].Locked || !users[1].Locked {
		t.Fatalf("锁定状态: %v %v", users[0].Locked, users[1].Locked)
	}
	must(t, e.svc.UnlockUser(e.ctx, admin, target.ID))
	e.expectAudit("admin.user_unlocked", boss, "walter", `{"cleared":5}`)
	e.mustLogin(target)

	// 本来就没有失败记录：什么都没变，不写审计（以前照样写一行）。
	plain := e.makeUser("plain", userOpts{roles: []string{"member"}})
	must(t, e.svc.UnlockUser(e.ctx, admin, plain.ID))
	if n := len(e.audits("admin.user_unlocked")); n != 1 {
		t.Fatalf("没有可解的锁也写了审计: %d", n)
	}
	// 对自己：和另外三个管理操作一样拒绝。
	wantErrMsg(t, e.svc.UnlockUser(e.ctx, admin, boss.ID), 400, "self_change", "解除登录锁定")
}

// 移植自 test_reset_totp_forces_rebinding。
func TestResetTOTPForcesRebinding(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	target := e.makeUser("cashier", userOpts{roles: []string{"finance"}, totp: true})
	codes := e.insertRecoveryCodes(target.ID)
	sess := e.session(target)
	must(t, e.svc.ResetTOTP(e.ctx, admin, target.ID))
	e.expectAudit("admin.totp_reset", boss, "cashier", "")
	_, err := e.authenticate(sess.Token)
	wantErr(t, err, 401, "not_authenticated")
	if n := e.count(`SELECT COUNT(*) FROM user_recovery_codes WHERE user_id = ?`, target.ID); n != 0 || len(codes) == 0 {
		t.Fatal("恢复码应删除")
	}
	res, err := e.login("cashier", testPassword, "")
	must(t, err)
	p := e.reload(res.Session.Token)
	wantErr(t, p.RequireScope("payments.view"), 403, "totp_setup_required")
}

// 移植自 test_granting_a_privileged_role_turns_on_mandatory_2fa。
func TestGrantingAPrivilegedRoleTurnsOnMandatory2FA(t *testing.T) {
	e := newEnv(t)
	_, admin := e.admin()
	target := e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter})
	token, p := e.sessionP(target)
	must(t, p.RequireFullSession())
	v, err := e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{RoleIDs: &[]int64{e.roleID("finance")}})
	must(t, err)
	if !v.TOTPRequired {
		t.Fatal("拿到特权角色后应要求两步验证")
	}
	wantErr(t, e.reload(token).RequireFullSession(), 403, "totp_setup_required")
}

// ---- 防提权 ----

// 移植自 test_cannot_grant_what_you_do_not_have：角色和单独写法都算；失败时整个回滚。
func TestCannotGrantWhatYouDoNotHave(t *testing.T) {
	e := newEnv(t)
	_, c := e.userManager()
	_, err := e.svc.CreateUser(e.ctx, c, CreateUserInput{Username: "evil", DisplayName: "x", RoleIDs: []int64{e.roleID("admin")}})
	wantErrMsg(t, err, 403, "forbidden", "不能授予你自己没有的权限")
	_, err = e.svc.CreateUser(e.ctx, c, CreateUserInput{Username: "evil", DisplayName: "x", Nodes: []string{"payments.manage"}})
	wantErrMsg(t, err, 403, "forbidden", "不能授予你自己没有的权限")
	// 通配也一样按结果判断。
	_, err = e.svc.CreateUser(e.ctx, c, CreateUserInput{Username: "evil", DisplayName: "x", Nodes: []string{"payments.*"}})
	wantErr(t, err, 403, "forbidden")
	if e.userCount("evil") != 0 || e.count(`SELECT COUNT(*) FROM user_roles ur LEFT JOIN users u ON u.id = ur.user_id WHERE u.id IS NULL`) != 0 {
		t.Fatal("被拒的创建应整个回滚")
	}
	if len(e.audits("admin.user_created")) != 0 {
		t.Fatal("不应写审计")
	}
	// 自己有的可以给（含否定写法）。
	v, err := e.svc.CreateUser(e.ctx, c, CreateUserInput{Username: "ok", DisplayName: "x", Nodes: []string{"payments.view.own", "-balance.view.own"}})
	must(t, err)
	if strings.Join(v.User.Permissions, ",") != "payments.view.own" || strings.Join(v.User.Nodes, ",") != "-balance.view.own,payments.view.own" {
		t.Fatalf("权限: %+v", v.User)
	}

	// 修改账号时同样不能授予。
	target := e.makeUser("plain", userOpts{nodes: []string{"balance.view.own"}, member: memberWalter})
	_, err = e.svc.UpdateUser(e.ctx, c, target.ID, UpdateUserInput{Nodes: &[]string{"balance.view.own", "members.view"}})
	wantErrMsg(t, err, 403, "forbidden", "不能授予你自己没有的权限")
	_, err = e.svc.UpdateUser(e.ctx, c, target.ID, UpdateUserInput{RoleIDs: &[]int64{e.roleID("viewer")}})
	wantErr(t, err, 403, "forbidden")
	if n := e.count(`SELECT COUNT(*) FROM user_permissions WHERE user_id = ?`, target.ID); n != 1 {
		t.Fatal("被拒的修改应回滚")
	}
}

// 移植自 test_own_nodes_cannot_be_pointed_at_another_member：只有 .own 的人，只能把 .own 给绑定同一个成员的账号。
func TestOwnNodesCannotBePointedAtAnotherMember(t *testing.T) {
	e := newEnv(t)
	_, c := e.userManager()
	in := CreateUserInput{Username: "spy", DisplayName: "x", MemberID: ptr(memberFrank), Nodes: []string{"balance.view.own"}}
	_, err := e.svc.CreateUser(e.ctx, c, in)
	wantErrMsg(t, err, 403, "forbidden", "不能授予你自己没有的权限")
	in.MemberID = ptr(memberWalter)
	created, err := e.svc.CreateUser(e.ctx, c, in)
	must(t, err)

	// 改绑到别的成员也不行；解绑可以（没绑定成员的 .own 看不到任何数据）。
	_, err = e.svc.UpdateUser(e.ctx, c, created.User.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberFrank)})
	wantErrMsg(t, err, 403, "forbidden", "不能授予你自己没有的权限")
	_, err = e.svc.UpdateUser(e.ctx, c, created.User.ID, UpdateUserInput{MemberIDSet: true})
	must(t, err)

	// 绑定别的成员、持有 .own 的账号，在这个操作人看来"权限比他多"。
	other := e.makeUser("frank", userOpts{roles: []string{"member"}, member: memberFrank})
	err = e.svc.UnlockUser(e.ctx, c, other.ID)
	wantErrMsg(t, err, 403, "forbidden", "不能管理权限比你多的账号")
}

// 移植自 test_cannot_touch_a_more_privileged_account。
func TestCannotTouchAMorePrivilegedAccount(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	_, c := e.userManager()
	const msg = "不能管理权限比你多的账号"
	_, err := e.svc.ResetPassword(e.ctx, c, boss.ID)
	wantErrMsg(t, err, 403, "forbidden", msg)
	wantErrMsg(t, e.svc.ResetTOTP(e.ctx, c, boss.ID), 403, "forbidden", msg)
	wantErrMsg(t, e.svc.RevokeUserSessions(e.ctx, c, boss.ID), 403, "forbidden", msg)
	wantErrMsg(t, e.svc.UnlockUser(e.ctx, c, boss.ID), 403, "forbidden", msg)
	_, err = e.svc.UpdateUser(e.ctx, c, boss.ID, UpdateUserInput{DisplayName: ptr("pwned")})
	wantErrMsg(t, err, 403, "forbidden", msg)
	if n := e.count(`SELECT COUNT(*) FROM audit_log`); n != 0 {
		t.Fatal("被拒的操作不写审计")
	}
	_, err = e.svc.UpdateUser(e.ctx, c, 9999, UpdateUserInput{DisplayName: ptr("x")})
	wantErrMsg(t, err, 404, "not_found", "账号不存在")
}

// 移植自 test_cannot_change_own_access：只改显示名（和解锁）、绑定的成员（见 self_member_test.go）可以对自己。
func TestCannotChangeOwnAccess(t *testing.T) {
	e := newEnv(t)
	boss, c := e.admin()
	// 文案说出是哪个字段、哪个操作（以前一律是"不能对自己执行此操作"）。
	for name, c2 := range map[string]struct {
		in   UpdateUserInput
		what string
	}{
		"停用":    {UpdateUserInput{IsActive: ptr(false)}, "不能对自己修改启用状态（is_active）"},
		"启用":    {UpdateUserInput{IsActive: ptr(true)}, "启用状态（is_active）"},
		"改角色":   {UpdateUserInput{RoleIDs: &[]int64{}}, "不能对自己修改角色（role_ids）"},
		"改写法":   {UpdateUserInput{Nodes: &[]string{}}, "单独的权限节点（nodes）"},
		"改组件":   {UpdateUserInput{ComponentIDs: &[]int64{}}, "授权组件（component_ids）"},
		"连带显示名": {UpdateUserInput{DisplayName: ptr("老板"), IsActive: ptr(true), RoleIDs: &[]int64{}}, "角色（role_ids）、启用状态（is_active）"},
	} {
		_, err := e.svc.UpdateUser(e.ctx, c, boss.ID, c2.in)
		if err == nil {
			t.Fatalf("%s: 应拒绝", name)
		}
		wantErrMsg(t, err, 400, "self_change", c2.what)
	}
	_, err := e.svc.ResetPassword(e.ctx, c, boss.ID)
	wantErrMsg(t, err, 400, "self_change", "不能对自己重置密码")
	wantErrMsg(t, e.svc.ResetTOTP(e.ctx, c, boss.ID), 400, "self_change", "不能对自己重置双因素身份认证")
	wantErrMsg(t, e.svc.RevokeUserSessions(e.ctx, c, boss.ID), 400, "self_change", "不能对自己强制退出")

	v, err := e.svc.UpdateUser(e.ctx, c, boss.ID, UpdateUserInput{DisplayName: ptr("老板")})
	must(t, err)
	if v.DisplayName != "老板" {
		t.Fatal("改显示名")
	}
	e.expectAudit("admin.user_updated", boss, "boss", `{"display_name":"老板","self":true}`)
}

// 授权组件：需要 income.view.all 才能给（含清空）；目标有授权组件时，没有 income.view.all 的人不能管理它。
func TestComponentGrantsNeedIncomeViewAll(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	_, c := e.userManager()
	const msg = "授权组件需要「查看全部流水」权限"

	_, err := e.svc.CreateUser(e.ctx, c, CreateUserInput{Username: "guest", DisplayName: "x", ComponentIDs: []int64{componentMech}})
	wantErrMsg(t, err, 403, "forbidden", msg)
	plain := e.makeUser("plain", userOpts{nodes: []string{"balance.view.own"}, member: memberWalter})
	_, err = e.svc.UpdateUser(e.ctx, c, plain.ID, UpdateUserInput{ComponentIDs: &[]int64{componentMech}})
	wantErrMsg(t, err, 403, "forbidden", msg)
	_, err = e.svc.UpdateUser(e.ctx, c, plain.ID, UpdateUserInput{ComponentIDs: &[]int64{}})
	wantErrMsg(t, err, 403, "forbidden", msg)

	// 管理员可以授权；授权后，没有 income.view.all 的人不能再管理这个账号。
	created, err := e.svc.CreateUser(e.ctx, admin, CreateUserInput{
		Username: "guest", DisplayName: "访客", RoleIDs: []int64{e.roleID("visitor")}, ComponentIDs: []int64{componentLand, componentMech, componentLand},
	})
	must(t, err)
	if fmt.Sprint(created.User.ComponentIDs) != "[1 2]" {
		t.Fatalf("组件: %v", created.User.ComponentIDs)
	}
	e.expectAudit("admin.user_created", boss, "guest",
		fmt.Sprintf(`{"role_ids":[%d],"nodes":[],"member_id":null,"component_ids":[1,2]}`, e.roleID("visitor")))
	_, err = e.svc.UpdateUser(e.ctx, admin, plain.ID, UpdateUserInput{ComponentIDs: &[]int64{componentMech}})
	must(t, err)
	e.expectAudit("admin.user_updated", boss, "plain", `{"component_ids":[1]}`)
	wantErrMsg(t, e.svc.UnlockUser(e.ctx, c, plain.ID), 403, "forbidden", "不能管理权限比你多的账号")
	_, err = e.svc.UpdateUser(e.ctx, admin, plain.ID, UpdateUserInput{ComponentIDs: &[]int64{99}})
	wantErr(t, err, 400, "bad_component")
}

// 第 23 条：角色、成员、组件不存在时，错误里写出是哪几个编号（以前只说"不存在"，前端不知道是哪个）。
func TestBadReferencesNameTheMissingIDs(t *testing.T) {
	e := newEnv(t)
	_, admin := e.admin()
	viewer := e.roleID("viewer")
	target := e.makeUser("walter", userOpts{roles: []string{"member"}})
	_, err := e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{RoleIDs: &[]int64{999, viewer, 998, 999}})
	wantErrMsg(t, err, 400, "bad_role", "角色不存在：#998、#999")
	_, err = e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(int64(77))})
	wantErrMsg(t, err, 400, "bad_member", "成员不存在：#77")
	_, err = e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{ComponentIDs: &[]int64{99, 1, 98}})
	wantErrMsg(t, err, 400, "bad_component", "组件不存在：#98、#99")
	_, err = e.svc.CreateUser(e.ctx, admin, CreateUserInput{Username: "newbie", DisplayName: "新人", RoleIDs: []int64{viewer, 555}})
	wantErrMsg(t, err, 400, "bad_role", "角色不存在：#555")
}

// 停用、改角色这两条路径上的"至少保留一个完整管理员"。正常情况下操作人自己就是完整管理员（只有完整管理员才能覆盖完整管理员），
// 这里模拟"操作人的账号在请求处理期间被别人停用"，让数量真的会降到 0。
func TestLastFullAdminViaUserUpdate(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	root := e.makeUser("root", userOpts{roles: []string{"admin"}, totp: true})

	// 两个完整管理员时，停掉一个没问题。
	_, err := e.svc.UpdateUser(e.ctx, admin, root.ID, UpdateUserInput{IsActive: ptr(false)})
	must(t, err)
	_, err = e.svc.UpdateUser(e.ctx, admin, root.ID, UpdateUserInput{IsActive: ptr(true)})
	must(t, err)

	// 操作人在请求处理期间被停用（停用会吊销全部会话）：事务里复查操作人，直接 401，什么都不改。
	_, err = e.conn.Exec(`UPDATE users SET is_active = 0 WHERE id = ?`, boss.ID)
	must(t, err)
	_, err = e.svc.UpdateUser(e.ctx, admin, root.ID, UpdateUserInput{IsActive: ptr(false)})
	wantErr(t, err, 401, "not_authenticated")
	_, err = e.conn.Exec(`UPDATE users SET is_active = 1 WHERE id = ?`, boss.ID)
	must(t, err)
	// 操作人的权限在请求处理期间被别人撤了（会话还在，手里的 Principal 还是全部权限）：事务里按库里现在的权限复查
	// 操作人（评审 M3），403，什么都不改。以前按手里的旧权限放行，只靠"至少保留一个完整管理员"兜底回答 last_admin。
	_, err = e.conn.Exec(`DELETE FROM user_roles WHERE user_id = ?`, boss.ID)
	must(t, err)
	for _, in := range []UpdateUserInput{
		{IsActive: ptr(false)}, {RoleIDs: &[]int64{e.roleID("finance")}}, {Nodes: &[]string{"-admin.audit"}}, {DisplayName: ptr("根")},
	} {
		_, err = e.svc.UpdateUser(e.ctx, admin, root.ID, in)
		wantErr(t, err, 403, "forbidden")
	}
	if n := e.count(`SELECT COUNT(*) FROM users WHERE id = ? AND is_active = 1 AND display_name = 'root'`, root.ID); n != 1 {
		t.Fatal("被拒的修改应回滚")
	}
	if n := e.count(`SELECT COUNT(*) FROM user_roles WHERE user_id = ? AND role_id = ?`, root.ID, e.roleID("admin")); n != 1 {
		t.Fatal("被拒的修改应回滚")
	}
	// 权限还回来之后，不影响完整管理员数量的修改照常可以。
	_, err = e.conn.Exec(`INSERT INTO user_roles (user_id, role_id) VALUES (?, ?)`, boss.ID, e.roleID("admin"))
	must(t, err)
	_, err = e.svc.UpdateUser(e.ctx, admin, root.ID, UpdateUserInput{DisplayName: ptr("根")})
	must(t, err)
}

func TestUpdateUserAuditListsChangesInOrder(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	target := e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter})
	viewer, member := e.roleID("viewer"), e.roleID("member")
	_, err := e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{
		IsActive: ptr(true), ComponentIDs: &[]int64{2}, Nodes: &[]string{"items.view", " items.view"},
		RoleIDs: &[]int64{viewer, member}, MemberIDSet: true, MemberID: ptr(memberSM), DisplayName: ptr(" <七> "),
	})
	must(t, err)
	// is_active 本来就是 true，没变，不记（以前带了就记）。
	e.expectAudit("admin.user_updated", boss, "walter", fmt.Sprintf(
		`{"display_name":"<七>","member_id":3,"role_ids":[%d,%d],"nodes":["items.view"],"component_ids":[2]}`,
		member, viewer))
	// 什么都没带、或者带的都和原来一样：什么都没变，不写审计（以前照样写一行）。
	_, err = e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{})
	must(t, err)
	_, err = e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{DisplayName: ptr("<七>"), Nodes: &[]string{"items.view"},
		IsActive: ptr(true), RoleIDs: &[]int64{member, viewer}, MemberIDSet: true, MemberID: ptr(memberSM), ComponentIDs: &[]int64{2}})
	must(t, err)
	if n := len(e.audits("admin.user_updated")); n != 1 {
		t.Fatalf("没有变化的修改也写了审计: %d 行", n)
	}
}

func TestListUsersView(t *testing.T) {
	e := newEnv(t)
	_, admin := e.admin()
	u := e.makeUser("walter", userOpts{roles: []string{"member", "viewer"}, nodes: []string{"-income.view.all"},
		member: memberWalter, components: []int64{2}})
	e.session(u)
	e.mustLogin(u)
	users, err := e.svc.ListUsers(e.ctx, admin)
	must(t, err)
	if len(users) != 2 || users[0].Username != "boss" {
		t.Fatalf("列表: %+v", users)
	}
	v := users[1]
	if len(v.Roles) != 2 || v.Roles[0].Name != "member" || v.Roles[1].DisplayName != "只读" ||
		fmt.Sprint(v.Nodes) != "[-income.view.all]" || fmt.Sprint(v.ComponentIDs) != "[2]" ||
		v.ActiveSessions != 2 || v.LastLoginAt == nil || *v.MemberName != "小明" || v.TOTPRequired || v.Locked {
		t.Fatalf("账号视图: %+v", v)
	}
	if strings.Contains(fmt.Sprint(v.Permissions), "income.view.all") || !strings.Contains(fmt.Sprint(v.Permissions), "balance.view.all") {
		t.Fatalf("生效权限: %v", v.Permissions)
	}
	var keys map[string]any
	must(t, json.Unmarshal(mustJSON(t, v), &keys))
	for _, k := range []string{"id", "username", "display_name", "member_id", "member_name", "is_active",
		"must_change_password", "totp_enabled", "totp_required", "locked", "last_login_at", "created_at",
		"roles", "nodes", "component_ids", "permissions", "active_sessions",
		"locked_until", "failed_logins_24h", "reauth_locked_until", "throttled_until", "device_locked_until", "known_devices",
		"last_login_ip", "can_delete", "delete_blocker", "self_member"} {
		if _, ok := keys[k]; !ok {
			t.Fatalf("缺少 %s", k)
		}
	}
	if v.LastLoginIP == nil || *v.LastLoginIP != testIP || v.KnownDevices != 1 {
		t.Fatalf("上次登录的 IP、已识别设备: %+v", v)
	}
	if len(keys) != 27 {
		t.Fatalf("不应有多余字段（尤其是密码哈希、密钥）: %v", keys)
	}
	raw := string(mustJSON(t, users[0]))
	if !strings.Contains(raw, `"nodes":[],"component_ids":[]`) || !strings.Contains(raw, `"last_login_at":null`) {
		t.Fatalf("空列表应是 []: %s", raw)
	}
}

func TestAdminUserActionsNeedPermission(t *testing.T) {
	e := newEnv(t)
	target := e.makeUser("walter", userOpts{roles: []string{"member"}})
	viewer := e.principal(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	unbound := e.principal(e.makeUser("boss", userOpts{roles: []string{"admin"}}))
	for _, c := range []struct {
		p      *Principal
		status int
		code   string
	}{{viewer, 403, "forbidden"}, {unbound, 403, "totp_setup_required"}} {
		_, err := e.svc.ListUsers(e.ctx, c.p)
		wantErr(t, err, c.status, c.code)
		_, err = e.svc.CreateUser(e.ctx, c.p, CreateUserInput{Username: "x1", DisplayName: "x"})
		wantErr(t, err, c.status, c.code)
		_, err = e.svc.UpdateUser(e.ctx, c.p, target.ID, UpdateUserInput{DisplayName: ptr("x")})
		wantErr(t, err, c.status, c.code)
		_, err = e.svc.ResetPassword(e.ctx, c.p, target.ID)
		wantErr(t, err, c.status, c.code)
		wantErr(t, e.svc.ResetTOTP(e.ctx, c.p, target.ID), c.status, c.code)
		wantErr(t, e.svc.UnlockUser(e.ctx, c.p, target.ID), c.status, c.code)
		wantErr(t, e.svc.RevokeUserSessions(e.ctx, c.p, target.ID), c.status, c.code)
	}
}

func TestRevokeUserSessions(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	target := e.makeUser("walter", userOpts{roles: []string{"member"}})
	a, b := e.session(target), e.session(target)
	must(t, e.svc.RevokeUserSessions(e.ctx, admin, target.ID))
	for _, s := range []string{a.Token, b.Token} {
		_, err := e.authenticate(s)
		wantErr(t, err, 401, "not_authenticated")
	}
	e.expectAudit("admin.sessions_revoked", boss, "walter", `{"count":2}`)
	// 已经没有会话了：再退一次什么都不变，不写审计。
	must(t, e.svc.RevokeUserSessions(e.ctx, admin, target.ID))
	if n := len(e.audits("admin.sessions_revoked")); n != 1 {
		t.Fatalf("没有会话可退也写了审计: %d", n)
	}
	if _, err := e.authenticate(e.session(boss).Token); err != nil {
		t.Fatal("操作人自己的会话不受影响")
	}
}

// 绑定到一位成员的平台账号（成员详情用）：含停用的，按 id；要 admin.users。
func TestMemberAccounts(t *testing.T) {
	e := newEnv(t)
	_, admin := e.admin()
	a := e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter})
	b := e.makeUser("walter-old", userOpts{roles: []string{"member"}, member: memberWalter, inactive: true})
	e.makeUser("frank", userOpts{roles: []string{"member"}, member: memberFrank})
	got, err := e.svc.MemberAccounts(e.ctx, admin, memberWalter)
	must(t, err)
	want := []MemberAccount{{ID: a.ID, Username: "walter", DisplayName: "walter", IsActive: true},
		{ID: b.ID, Username: "walter-old", DisplayName: "walter-old", IsActive: false}}
	if fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("绑定的账号：%+v", got)
	}
	if got, err := e.svc.MemberAccounts(e.ctx, admin, 999); err != nil || got == nil || len(got) != 0 {
		t.Fatalf("没有绑定的：%#v %v", got, err)
	}
	_, err = e.svc.MemberAccounts(e.ctx, e.principal(a), memberWalter)
	wantErr(t, err, 403, "forbidden")
}

// 管理员让某人全部退出登录、停用账号时，它的"已识别设备"标记也一并作废：被偷走的浏览器不能再凭标记绕开按用户名的锁定。
// 只有标记、没有会话时也算"有东西可退"，照样记审计（多一项 devices）。
func TestRevokeAllAndDeactivationAlsoForgetDevices(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	target := e.makeUser("walter", userOpts{roles: []string{"member"}})
	remember := func(u *testUser) {
		t.Helper()
		if _, err := e.svc.Devices.Remember(e.ctx, e.conn, u.ID, nil, nil, "", ""); err != nil {
			t.Fatal(err)
		}
	}
	devices := func(u *testUser) int {
		t.Helper()
		n, err := e.svc.Devices.Count(e.ctx, e.conn, u.ID)
		must(t, err)
		return n
	}
	remember(target)
	remember(target)
	remember(boss)
	e.session(target)
	must(t, e.svc.RevokeUserSessions(e.ctx, admin, target.ID))
	if devices(target) != 0 || devices(boss) != 1 {
		t.Fatalf("全部退出登录后：%d / %d", devices(target), devices(boss))
	}
	e.expectAudit("admin.sessions_revoked", boss, "walter", `{"count":1,"devices":2}`)

	remember(target) // 只有标记，没有会话
	must(t, e.svc.RevokeUserSessions(e.ctx, admin, target.ID))
	if devices(target) != 0 {
		t.Fatal("只有标记时也作废")
	}
	e.expectAudit("admin.sessions_revoked", boss, "walter", `{"count":0,"devices":1}`)
	must(t, e.svc.RevokeUserSessions(e.ctx, admin, target.ID)) // 什么都没有了：不写
	if n := len(e.audits("admin.sessions_revoked")); n != 2 {
		t.Fatalf("什么都没有可退时不写审计：%d", n)
	}

	// 停用：会话、标记都没了；重新启用不会让旧标记复活。
	remember(target)
	e.session(target)
	_, err := e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{IsActive: ptr(false)})
	must(t, err)
	if devices(target) != 0 || devices(boss) != 1 {
		t.Fatalf("停用后：%d / %d", devices(target), devices(boss))
	}
	e.expectAudit("admin.user_updated", boss, "walter", `{"is_active":false}`)
	_, err = e.svc.UpdateUser(e.ctx, admin, target.ID, UpdateUserInput{IsActive: ptr(true)})
	must(t, err)
	if devices(target) != 0 {
		t.Fatal("重新启用不会让旧标记复活")
	}
}
