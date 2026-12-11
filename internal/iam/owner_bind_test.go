package iam

import (
	"testing"
)

// b139（r27 R27-1）：组件的负责人能看审核意见原文，这一项不走权限节点、只看账号绑的成员。给账号绑定成员（对自己、对别人、
// 新建时）时它也算进覆盖判断：新的成员名下有负责的组件，操作人没有 works.operate、也不是绑着同一位，就差「组件负责人」。

const (
	msgOwnerSelf  = "不能把自己绑定到这位成员（会多看到这位成员的数据）：组件负责人（看审核意见，需要 works.operate）"
	msgOwnerGrant = "不能授予你自己没有的权限：组件负责人（看审核意见，需要 works.operate）"
)

func (e *env) setOwner(component, member int64) {
	e.t.Helper()
	var m any
	if member != 0 {
		m = member
	}
	if _, err := e.conn.Exec(`UPDATE components SET owner_member_id = ? WHERE id = ?`, m, component); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) selfFlag(p *Principal) string {
	e.t.Helper()
	users, err := e.svc.ListUsers(e.ctx, p)
	must(e.t, err)
	for _, v := range users {
		if v.ID == p.UserID {
			if v.SelfMember == nil {
				e.t.Fatal("自己那一行没有 self_member")
			}
			return *v.SelfMember
		}
	}
	e.t.Fatal("列表里没有自己")
	return ""
}

// 评审的探针：只有 admin.users + items.view（没有 works.operate、没有 .own 节点）的账号给自己绑负责人那位成员：403，标记不是
// any；绑到名下没有负责组件的成员可以；解绑可以。
func TestOwnerBindSelfProbe(t *testing.T) {
	e := newEnv(t)
	e.makeRole("probe", "admin.users", "items.view")
	u := e.makeUser("probe", userOpts{roles: []string{"probe"}, totp: true})
	p := e.principal(u)
	if f := e.selfFlag(p); f != SelfMemberAny {
		t.Fatalf("没有组件负责人时：%s", f)
	}
	e.setOwner(componentMech, memberSM)
	if f := e.selfFlag(p); f != SelfMemberUnbindOnly {
		t.Fatalf("有别的成员负责着组件：%s", f)
	}
	_, err := e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberSM)})
	wantErrMsg(t, err, 403, "forbidden", msgOwnerSelf)
	if e.memberOf(u.ID) != nil || e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'admin.user_updated'`) != 0 {
		t.Fatal("被拒的不改、不写审计")
	}
	// 名下没有负责组件的成员：可以。
	_, err = e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberFrank)})
	must(t, err)
	// 从这位换到负责人那位：照样 403。
	_, err = e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberSM)})
	wantErrMsg(t, err, 403, "forbidden", msgOwnerSelf)
	_, err = e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true})
	must(t, err)
	if e.memberOf(u.ID) != nil {
		t.Fatal("解绑")
	}
	// 负责人那位要是停用了：负责的组件还在，照样算。
	if _, err := e.conn.Exec(`UPDATE members SET is_active = 0 WHERE id = ?`, memberSM); err != nil {
		t.Fatal(err)
	}
	_, err = e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberSM)})
	wantErrMsg(t, err, 403, "forbidden", msgOwnerSelf)
}

// 绑着负责人那位的操作人：他自己就是这些组件的负责人，绑到同一位不算差；组件都由他现在绑定的那位负责时，标记是 any。
func TestOwnerBindSameMember(t *testing.T) {
	e := newEnv(t)
	e.makeRole("probe", "admin.users", "items.view")
	e.setOwner(componentMech, memberSM)
	u := e.makeUser("probe", userOpts{roles: []string{"probe"}, totp: true, member: memberSM})
	p := e.principal(u)
	if f := e.selfFlag(p); f != SelfMemberAny {
		t.Fatalf("负责组件的只有自己绑定的那位：%s", f)
	}
	_, err := e.svc.CreateUser(e.ctx, p, CreateUserInput{Username: "alt", DisplayName: "Alt", MemberID: ptr(memberSM)})
	must(t, err)
	_, err = e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberWalter)})
	must(t, err)
	// 换走之后再绑回负责人那位：已经不是同一位，算差。
	p = e.principal(u)
	if f := e.selfFlag(p); f != SelfMemberUnbindOnly {
		t.Fatalf("换走之后：%s", f)
	}
	_, err = e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberSM)})
	wantErrMsg(t, err, 403, "forbidden", msgOwnerSelf)
}

// 有 works.operate（或 *）的：本来就看得到全部原文，绑谁都可以，标记是 any。
func TestOwnerBindWithOperate(t *testing.T) {
	e := newEnv(t)
	e.setOwner(componentMech, memberSM)
	e.makeRole("probe-op", "admin.users", "items.view", "works.operate")
	u := e.makeUser("probeop", userOpts{roles: []string{"probe-op"}, totp: true})
	p := e.principal(u)
	if f := e.selfFlag(p); f != SelfMemberAny {
		t.Fatalf("有 works.operate：%s", f)
	}
	_, err := e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberSM)})
	must(t, err)
	_, err = e.svc.CreateUser(e.ctx, p, CreateUserInput{Username: "alt", DisplayName: "Alt", MemberID: ptr(memberSM)})
	must(t, err)
	boss, c := e.admin()
	if f := e.selfFlag(c); f != SelfMemberAny {
		t.Fatalf("带 *：%s", f)
	}
	_, err = e.svc.UpdateUser(e.ctx, c, boss.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberSM)})
	must(t, err)
}

// R27 另一条：uploads.view.own 按账号（自己建的提交），换了绑定的成员看到的不变——不再算"指向的不是你绑定的成员"。按成员的
// .own 照旧算。
func TestBindIgnoresPerAccountOwn(t *testing.T) {
	e := newEnv(t)
	e.makeRole("uploader-admin", "admin.users", "uploads.submit", "uploads.view.own")
	u := e.makeUser("ua", userOpts{roles: []string{"uploader-admin"}, totp: true, member: memberWalter})
	p := e.principal(u)
	if f := e.selfFlag(p); f != SelfMemberAny {
		t.Fatalf("只有按账号的 .own：%s", f)
	}
	_, err := e.svc.UpdateUser(e.ctx, p, u.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberFrank)})
	must(t, err)
	// 给别人：建一个带 uploads.view.own、绑别的成员的账号也可以。
	_, err = e.svc.CreateUser(e.ctx, p, CreateUserInput{Username: "alt", DisplayName: "Alt", MemberID: ptr(memberSM),
		Nodes: []string{"uploads.view.own"}})
	must(t, err)
	// 按成员的 .own：照旧差。
	e.makeRole("mixed", "admin.users", "uploads.view.own", "balance.view.own")
	m := e.makeUser("mixed", userOpts{roles: []string{"mixed"}, totp: true, member: memberWalter})
	pm := e.principal(m)
	if f := e.selfFlag(pm); f != SelfMemberUnbindOnly {
		t.Fatalf("带按成员的 .own：%s", f)
	}
	_, err = e.svc.UpdateUser(e.ctx, pm, m.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberFrank)})
	wantErrMsg(t, err, 403, "forbidden", "不能把自己绑定到这位成员（会多看到这位成员的数据）：balance.view.own（指向的不是你绑定的成员）")
}

// 新建账号、改别人的账号时同样的判断；解绑、不动成员的修改不算这一项。
func TestOwnerBindOtherAccounts(t *testing.T) {
	e := newEnv(t)
	e.setOwner(componentMech, memberSM)
	e.makeRole("probe", "admin.users", "items.view")
	p := e.principal(e.makeUser("probe", userOpts{roles: []string{"probe"}, totp: true}))
	_, err := e.svc.CreateUser(e.ctx, p, CreateUserInput{Username: "alt", DisplayName: "Alt", MemberID: ptr(memberSM)})
	wantErrMsg(t, err, 403, "forbidden", msgOwnerGrant)
	if e.count(`SELECT COUNT(*) FROM users WHERE username = 'alt'`) != 0 {
		t.Fatal("被拒的不建")
	}
	_, err = e.svc.CreateUser(e.ctx, p, CreateUserInput{Username: "alt", DisplayName: "Alt", MemberID: ptr(memberFrank)})
	must(t, err)
	plain := e.makeUser("plain", userOpts{})
	_, err = e.svc.UpdateUser(e.ctx, p, plain.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberSM)})
	wantErrMsg(t, err, 403, "forbidden", msgOwnerGrant)
	if e.memberOf(plain.ID) != nil {
		t.Fatal("被拒的不改")
	}
	_, err = e.svc.UpdateUser(e.ctx, p, plain.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberWalter)})
	must(t, err)
	// 已经绑着负责人那位的账号（之前别人绑的）：改显示名、解绑都不算这一项。
	owner := e.makeUser("owner", userOpts{member: memberSM})
	_, err = e.svc.UpdateUser(e.ctx, p, owner.ID, UpdateUserInput{DisplayName: ptr("负责人")})
	must(t, err)
	_, err = e.svc.UpdateUser(e.ctx, p, owner.ID, UpdateUserInput{MemberIDSet: true, MemberID: ptr(memberSM)}) // 没有变化
	must(t, err)
	_, err = e.svc.UpdateUser(e.ctx, p, owner.ID, UpdateUserInput{MemberIDSet: true})
	must(t, err)
	if e.memberOf(owner.ID) != nil {
		t.Fatal("解绑")
	}
}
