package iam

import (
	"strings"
	"testing"
)

// b137：对自己只放开绑定的成员（member_id）——解绑总是可以；绑定、换绑要不因此多出权限（自己的每个 .own 节点都有对应的
// .all，或者带 *）。别的不能对自己改的字段照旧 400 self_change。

func (e *env) memberOf(id int64) *int64 {
	e.t.Helper()
	u, err := loadUser(e.ctx, e.conn, id)
	if err != nil || u == nil {
		e.t.Fatalf("读账号 %d：%v", id, err)
	}
	return u.MemberID
}

func sameMemberID(got *int64, want int64) bool {
	if want == 0 {
		return got == nil
	}
	return got != nil && *got == want
}

// 带 * 的管理员给自己绑定、换绑、解绑都可以；身份确认照旧要；审计带 self: true；之后的会话按新的成员。
func TestSelfMemberStarAdmin(t *testing.T) {
	e := newEnv(t)
	boss, c := e.admin() // 角色 admin（*），没绑成员
	v, err := e.svc.UpdateUser(e.ctx, c, boss.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberWalter)})
	must(t, err)
	if !sameMemberID(v.MemberID, memberWalter) || v.SelfMember == nil || *v.SelfMember != SelfMemberAny {
		t.Fatalf("绑定：%+v", v)
	}
	e.expectAudit("admin.user_updated", boss, "boss", `{"member_id":2,"self":true}`)
	if p, err := e.authenticate(e.session(boss).Token); err != nil || !sameMemberID(p.MemberID, memberWalter) {
		t.Fatalf("之后的会话按新的成员：%+v %v", p, err)
	}
	_, err = e.svc.UpdateUser(e.ctx, c, boss.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberFrank), DisplayName: ptr("老板")})
	must(t, err)
	if !sameMemberID(e.memberOf(boss.ID), memberFrank) {
		t.Fatal("换绑")
	}
	e.expectAudit("admin.user_updated", boss, "boss", `{"display_name":"老板","member_id":1,"self":true}`)
	_, err = e.svc.UpdateUser(e.ctx, c, boss.ID, UpdateUserInput{MemberIDSet: true})
	must(t, err)
	if e.memberOf(boss.ID) != nil {
		t.Fatal("解绑")
	}
	e.expectAudit("admin.user_updated", boss, "boss", `{"member_id":null,"self":true}`)
	// 绑到已停用的成员：规则同在用的（* 覆盖得了，不多看到东西）。
	if _, err := e.conn.Exec(`UPDATE members SET is_active = 0 WHERE id = ?`, memberSM); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.UpdateUser(e.ctx, c, boss.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberSM)})
	must(t, err)
	// 成员不存在：400 bad_member，什么都不改。
	_, err = e.svc.UpdateUser(e.ctx, c, boss.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(int64(9999))})
	wantErr(t, err, 400, "bad_member")
	if !sameMemberID(e.memberOf(boss.ID), memberSM) {
		t.Fatal("bad_member 不改")
	}
}

// 只有 admin.users + income.view.own（没有 .all）的人：给自己绑别的成员 403、文案列出节点；解绑可以；解绑之后再绑也 403
// （先解绑再绑绕不过去）；绑到已停用的成员同样 403。self_member 是 unbind_only。
func TestSelfMemberOwnOnly(t *testing.T) {
	e := newEnv(t)
	e.makeRole("selfbind", "admin.users", "income.view.own")
	u := e.makeUser("lead", userOpts{roles: []string{"selfbind"}, totp: true, member: memberWalter})
	p := e.principal(u)
	const msg = "不能把自己绑定到这位成员（会多看到这位成员的数据）：income.view.own（指向的不是你绑定的成员）"
	_, err := e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberFrank)})
	wantErrMsg(t, err, 403, "forbidden", msg)
	if !sameMemberID(e.memberOf(u.ID), memberWalter) || e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'admin.user_updated'`) != 0 {
		t.Fatal("被拒的不改、不写审计")
	}
	// 绑到自己现在绑定的那位：没有变化，不查、不写审计。
	v, err := e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberWalter)})
	must(t, err)
	if v.SelfMember == nil || *v.SelfMember != SelfMemberUnbindOnly || e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'admin.user_updated'`) != 0 {
		t.Fatalf("self_member：%+v", v.SelfMember)
	}
	// 解绑可以。
	_, err = e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true})
	must(t, err)
	e.expectAudit("admin.user_updated", u, "lead", `{"member_id":null,"self":true}`)
	// 解绑之后再绑（哪怕是原来那位）：.own 没有对应的 .all，照样 403。
	for _, m := range []int64{memberWalter, memberFrank} {
		_, err = e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(m)})
		wantErrMsg(t, err, 403, "forbidden", "不能把自己绑定到这位成员")
	}
	if _, err := e.conn.Exec(`UPDATE members SET is_active = 0 WHERE id = ?`, memberSM); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberSM)})
	wantErrMsg(t, err, 403, "forbidden", "不能把自己绑定到这位成员")
	if e.memberOf(u.ID) != nil {
		t.Fatal("没绑上")
	}
	// 没有 .own 节点的管理员：绑到谁都不多看到东西，可以（self_member 是 any）。
	plain := e.makeUser("plain", userOpts{nodes: []string{"admin.users"}, totp: true})
	pp := e.principal(plain)
	v, err = e.svc.UpdateUser(e.ctx, pp, plain.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberFrank)})
	must(t, err)
	if !sameMemberID(v.MemberID, memberFrank) || v.SelfMember == nil || *v.SelfMember != SelfMemberAny {
		t.Fatalf("没有 .own 的：%+v", v)
	}
}

// 别的不能对自己改的字段照旧 400 self_change（文案里不再有绑定的成员）；member_id 和它们一起带也 self_change，什么都不改。
func TestSelfMemberOtherFieldsStillBlocked(t *testing.T) {
	e := newEnv(t)
	boss, c := e.admin()
	for name, in := range map[string]UpdateUserInput{
		"角色":   {RoleIDs: &[]int64{}},
		"节点":   {Nodes: &[]string{}},
		"授权组件": {ComponentIDs: &[]int64{}},
		"启用状态": {IsActive: ptr(true)},
		"连带成员": {MemberIDSet: true, MemberID: ptr(memberWalter), RoleIDs: &[]int64{}},
	} {
		_, err := e.svc.UpdateUser(e.ctx, c, boss.ID, in)
		if ae := wantErr(t, err, 400, "self_change"); strings.Contains(ae.Message, "member_id") || strings.Contains(ae.Message, "绑定的成员") {
			t.Fatalf("%s：文案不该再提绑定的成员：%s", name, ae.Message)
		}
	}
	wantErrMsg(t, func() error {
		_, err := e.svc.UpdateUser(e.ctx, c, boss.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberWalter), RoleIDs: &[]int64{}})
		return err
	}(), 400, "self_change", "不能对自己修改角色（role_ids）")
	if e.memberOf(boss.ID) != nil || e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'admin.user_updated'`) != 0 {
		t.Fatal("self_change 时什么都不改")
	}
}

// 没做身份确认：403 reauth_required，什么都不改。
func TestSelfMemberNeedsReauth(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true})
	p, err := e.authenticate(e.session(boss).Token) // 不带身份确认
	must(t, err)
	_, err = e.svc.UpdateUser(e.ctx, p, boss.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberWalter)})
	wantErr(t, err, 403, "reauth_required")
	if e.memberOf(boss.ID) != nil {
		t.Fatal("没确认身份不改")
	}
}

// 两位只有 .own 的管理员绑着不同的成员：谁也管不了谁（manageableUser 按对方现在绑定的成员判覆盖），也不能借对自己的这条路
// 换到对方的成员上。
func TestSelfMemberNoMutualEscalation(t *testing.T) {
	e := newEnv(t)
	e.makeRole("selfbind", "admin.users", "income.view.own")
	a := e.makeUser("a", userOpts{roles: []string{"selfbind"}, totp: true, member: memberWalter})
	b := e.makeUser("b", userOpts{roles: []string{"selfbind"}, totp: true, member: memberFrank})
	pa, pb := e.principal(a), e.principal(b)
	_, err := e.svc.UpdateUser(e.ctx, pa, b.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberWalter)})
	wantErrMsg(t, err, 403, "forbidden", "不能管理权限比你多的账号")
	_, err = e.svc.UpdateUser(e.ctx, pb, a.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberFrank)})
	wantErrMsg(t, err, 403, "forbidden", "不能管理权限比你多的账号")
	_, err = e.svc.UpdateUser(e.ctx, pa, a.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberFrank)})
	wantErrMsg(t, err, 403, "forbidden", "不能把自己绑定到这位成员")
	if !sameMemberID(e.memberOf(a.ID), memberWalter) || !sameMemberID(e.memberOf(b.ID), memberFrank) {
		t.Fatal("谁都没换成")
	}
}

// 账号列表里 self_member 只在看的人自己那一行有。
func TestSelfMemberFlagOnlyOnOwnRow(t *testing.T) {
	e := newEnv(t)
	boss, c := e.admin()
	e.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter})
	users, err := e.svc.ListUsers(e.ctx, c)
	must(t, err)
	for _, v := range users {
		switch {
		case v.ID == boss.ID && (v.SelfMember == nil || *v.SelfMember != SelfMemberAny):
			t.Fatalf("自己那一行：%+v", v.SelfMember)
		case v.ID != boss.ID && v.SelfMember != nil:
			t.Fatalf("别人的行：%+v", v.SelfMember)
		}
	}
}
