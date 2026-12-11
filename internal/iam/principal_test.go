package iam

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"arris/internal/perm"
)

func TestAuthenticateWithoutToken(t *testing.T) {
	e := newEnv(t)
	_, err := e.authenticate("")
	wantErrMsg(t, err, 401, "not_authenticated", "请先登录")
}

func TestAuthenticateWithUnknownToken(t *testing.T) {
	e := newEnv(t)
	_, err := e.authenticate("not-a-real-token")
	wantErrMsg(t, err, 401, "not_authenticated", "登录已过期，请重新登录")
}

// 移植自 test_idle_and_absolute_session_expiry。
func TestAuthenticateSessionExpiry(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	idle := e.session(alice)
	e.clock.Advance(2*time.Hour + time.Second)
	_, err := e.authenticate(idle.Token)
	wantErrMsg(t, err, 401, "not_authenticated", "登录已过期")

	// 一直在用的会话也有绝对上限（12 小时）。
	busy := e.session(alice)
	for i := 0; i < 12; i++ {
		e.clock.Advance(time.Hour)
		if i < 11 {
			if _, err := e.authenticate(busy.Token); err != nil {
				t.Fatalf("第 %d 小时: %v", i+1, err)
			}
		}
	}
	_, err = e.authenticate(busy.Token)
	wantErr(t, err, 401, "not_authenticated")
}

// 账号停用（或被删）后，它的会话在下一次请求时作废并被删掉。
func TestAuthenticateDisabledAccount(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}})
	sess := e.session(alice)
	if _, err := e.conn.Exec(`UPDATE users SET is_active = 0 WHERE id = ?`, alice.ID); err != nil {
		t.Fatal(err)
	}
	_, err := e.authenticate(sess.Token)
	wantErrMsg(t, err, 401, "not_authenticated", "请先登录")
	if n := e.count(`SELECT COUNT(*) FROM sessions WHERE id = ?`, sess.ID); n != 0 {
		t.Fatal("停用账号的会话应被删除")
	}
}

func TestPrincipalFields(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("Alice", userOpts{
		roles: []string{"member"}, nodes: []string{"items.view", "-income.view.own"},
		member: memberWalter, totp: true,
	})
	sess := e.session(alice)
	p, err := e.svc.Authenticate(e.ctx, sess.Token, Client{IP: "1.2.3.4", UserAgent: "UA"})
	must(t, err)
	// 「成员」角色从 0015 起还有 uploads.submit、uploads.view.own。
	want := perm.Resolve([]string{"balance.view.own", "payments.view.own", "items.view", "uploads.submit", "uploads.view.own"})
	if p.UserID != alice.ID || p.Username != "Alice" || p.DisplayName != "Alice" || p.Perms != want ||
		p.MemberID == nil || *p.MemberID != memberWalter || p.SessionID != sess.ID ||
		p.CSRFToken != sess.CSRFToken || !p.TOTPEnabled || p.MustChangePassword ||
		p.Client != (Client{IP: "1.2.3.4", UserAgent: "UA"}) {
		t.Fatalf("Principal 不对: %+v", p)
	}
	if p.TOTPRequired() || p.NeedsTOTPSetup() {
		t.Fatal("成员角色不需要两步验证")
	}
	if p.Scope("balance.view") != perm.ScopeOwn || p.Scope("income.view") != perm.ScopeNone || !p.Has("items.view") {
		t.Fatal("权限判断不对")
	}
}

// 移植自 test_unsafe_requests_need_the_csrf_token。
func TestCheckCSRF(t *testing.T) {
	e := newEnv(t)
	p := e.principal(e.makeUser("alice", userOpts{roles: []string{"viewer"}}))
	wantErrMsg(t, p.CheckCSRF(""), 403, "csrf_failed", "请刷新页面后重试")
	wantErr(t, p.CheckCSRF(p.CSRFToken+"x"), 403, "csrf_failed")
	must(t, p.CheckCSRF(p.CSRFToken))
	// 别的会话的令牌不行。
	other := e.principal(e.makeUser("bob", userOpts{roles: []string{"viewer"}}))
	wantErr(t, p.CheckCSRF(other.CSRFToken), 403, "csrf_failed")
}

func TestRequireFullSession(t *testing.T) {
	e := newEnv(t)
	// 初始密码没改：除了改密码、两步验证绑定之外什么都不能做。
	fresh := e.principal(e.makeUser("fresh", userOpts{roles: []string{"viewer"}, mustChange: true}))
	wantErrMsg(t, fresh.RequireFullSession(), 403, "password_change_required", "请先修改初始密码")
	wantErr(t, fresh.Require("members.view"), 403, "password_change_required")

	// 移植自 test_privileged_account_must_bind_before_doing_anything：特权账号没绑定两步验证。
	boss := e.principal(e.makeUser("boss", userOpts{roles: []string{"admin"}}))
	if !boss.TOTPRequired() || boss.TOTPEnabled || !boss.NeedsTOTPSetup() {
		t.Fatalf("管理员应被要求绑定两步验证: %+v", boss)
	}
	wantErrMsg(t, boss.RequireFullSession(), 403, "totp_setup_required", "请先设置双因素身份认证")
	wantErr(t, boss.Require("admin.users"), 403, "totp_setup_required")
	wantErr(t, boss.RequireAny("admin.users"), 403, "totp_setup_required")
	wantErr(t, boss.RequireScope("income.view"), 403, "totp_setup_required")

	// 两步验证可选的账号（没有特权节点）不受影响。
	member := e.principal(e.makeUser("member1", userOpts{roles: []string{"member"}, member: memberSM}))
	must(t, member.RequireFullSession())

	// 绑定之后就是完整会话。
	bound := e.principal(e.makeUser("bound", userOpts{roles: []string{"admin"}, totp: true}))
	must(t, bound.Require("admin.users", "admin.roles"))
}

func TestRequireNodes(t *testing.T) {
	e := newEnv(t)
	viewer := e.principal(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	must(t, viewer.Require())
	must(t, viewer.Require("members.view", "items.view"))
	wantErrMsg(t, viewer.Require("members.view", "members.manage"), 403, "forbidden", "没有权限执行此操作")
	wantErr(t, viewer.Require("no.such.node"), 403, "forbidden")
	must(t, viewer.RequireAny("members.manage", "items.view"))
	wantErr(t, viewer.RequireAny("members.manage", "admin.users"), 403, "forbidden")
	wantErr(t, viewer.RequireAny(), 403, "forbidden")
	must(t, viewer.RequireScope("payments.view"))

	visitor := e.principal(e.makeUser("visitor", userOpts{roles: []string{"visitor"}}))
	must(t, visitor.RequireScope("balance.view", "income.view"))
	wantErr(t, visitor.RequireScope("balance.view", "payments.view"), 403, "forbidden")
}

func TestMe(t *testing.T) {
	e := newEnv(t)
	u := e.makeUser("walter", userOpts{roles: []string{"finance"}, member: memberWalter, mustChange: true})
	p := e.principal(u)
	me, err := e.svc.Me(e.ctx, p)
	must(t, err)
	if me.User.ID != u.ID || me.User.Username != "walter" || *me.User.MemberID != memberWalter ||
		*me.User.MemberName != "小明" || !me.User.MustChangePassword || me.User.TOTPEnabled ||
		!me.User.TOTPRequired || me.CSRFToken != p.CSRFToken || strings.Join(me.User.Roles, ",") != "财务" {
		t.Fatalf("me 不对: %+v", me.User)
	}
	if strings.Join(me.Permissions, " ") != strings.Join(p.Perms.Keys(), " ") {
		t.Fatalf("permissions = %v", me.Permissions)
	}
	// JSON 形状是对前端的约定。
	raw, _ := json.Marshal(me)
	var shape map[string]map[string]any
	var top map[string]any
	_ = json.Unmarshal(raw, &top)
	for _, k := range []string{"user", "permissions", "csrf_token"} {
		if _, ok := top[k]; !ok {
			t.Fatalf("缺少 %s: %s", k, raw)
		}
	}
	_ = json.Unmarshal([]byte(`{"user":`+string(mustJSON(t, me.User))+`}`), &shape)
	for _, k := range []string{"id", "username", "display_name", "member_id", "member_name",
		"must_change_password", "totp_enabled", "totp_required", "roles"} {
		if _, ok := shape["user"][k]; !ok {
			t.Fatalf("user 缺少 %s: %s", k, raw)
		}
	}
	if len(shape["user"]) != 9 {
		t.Fatalf("user 里不应有多余字段: %s", raw)
	}

	// 没绑定成员时是 null，没有权限时是 []。
	nobody := e.principal(e.makeUser("nobody", userOpts{}))
	me, err = e.svc.Me(e.ctx, nobody)
	must(t, err)
	raw = mustJSON(t, me)
	if !strings.Contains(string(raw), `"member_id":null,"member_name":null`) || !strings.Contains(string(raw), `"permissions":[]`) ||
		!strings.Contains(string(raw), `"roles":[]`) {
		t.Fatalf("空值的 JSON: %s", raw)
	}
}

func mustJSON(t *testing.T, v any) []byte {
	t.Helper()
	raw, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestSessionValid(t *testing.T) {
	e := newEnv(t)
	alice := e.makeUser("alice", userOpts{roles: []string{"viewer"}, mustChange: true})
	sess := e.session(alice)
	if ok, err := e.svc.SessionValid(e.ctx, sess.Token); err != nil || !ok {
		t.Fatalf("受限会话也算有效会话: %v %v", ok, err)
	}
	if ok, _ := e.svc.SessionValid(e.ctx, "nope"); ok {
		t.Fatal("无效令牌")
	}
	if ok, _ := e.svc.SessionValid(e.ctx, ""); ok {
		t.Fatal("空令牌")
	}
	e.conn.Exec(`UPDATE users SET is_active = 0 WHERE id = ?`, alice.ID)
	if ok, _ := e.svc.SessionValid(e.ctx, sess.Token); ok {
		t.Fatal("停用账号的会话不算有效")
	}
}

func TestPermissionNodes(t *testing.T) {
	e := newEnv(t)
	viewer := e.principal(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	_, err := PermissionNodes(viewer)
	wantErr(t, err, 403, "forbidden")

	e.makeRole("rolesonly", "admin.roles")
	p := e.principal(e.makeUser("roles", userOpts{roles: []string{"rolesonly"}, totp: true}))
	nodes, err := PermissionNodes(p)
	must(t, err)
	if len(nodes) != len(perm.Nodes()) || nodes[0].Key != "balance.view.own" {
		t.Fatalf("节点列表: %+v", nodes)
	}
	raw := string(mustJSON(t, nodes[4]))
	if raw != `{"key":"payments.manage","label":"新增、删除打款记录","group":"打款","privileged":true}` {
		t.Fatalf("JSON: %s", raw)
	}
}
