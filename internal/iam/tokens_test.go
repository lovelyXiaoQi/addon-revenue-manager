package iam

import (
	"database/sql"
	"errors"
	"net/http"
	"reflect"
	"strings"
	"testing"

	"arris/internal/auth"
	"arris/internal/perm"
)

// 令牌的写法：arris_pat_ + 52 个小写 base32 字符；显示用的是随机部分的前 8 位。写法检查只认这个形状。
func TestAccessTokenFormat(t *testing.T) {
	seen := map[string]bool{}
	for range 50 {
		tok, shown := auth.NewAccessToken()
		if len(tok) != 62 || !strings.HasPrefix(tok, "arris_pat_") || shown != tok[10:18] || !auth.WellFormedAccessToken(tok) {
			t.Fatalf("令牌 %q（%q）", tok, shown)
		}
		if strings.ToLower(tok) != tok || strings.ContainsAny(tok[10:], "0189=") {
			t.Fatalf("应只有小写字母和 2–7：%q", tok)
		}
		if seen[tok] {
			t.Fatal("重复了")
		}
		seen[tok] = true
	}
	good, _ := auth.NewAccessToken()
	for _, bad := range []string{"", "arris_pat_", good[:61], good + "a", strings.ToUpper(good), "arris_pak_" + good[10:],
		good[:61] + "1", good[:61] + "=", " " + good[1:]} {
		if auth.WellFormedAccessToken(bad) {
			t.Errorf("%q 不该算令牌的写法", bad)
		}
	}
}

// 范围：规整（去重、去掉被包含的、按展示顺序）、包含关系、此刻有效的、借得到的权限、名字。
func TestTokenScopeRules(t *testing.T) {
	for _, c := range []struct {
		in   []string
		want []string
	}{
		{[]string{"uploads.read"}, []string{"uploads.read"}},
		{[]string{"uploads.write"}, []string{"uploads.write"}},
		{[]string{"uploads.read", "uploads.write"}, []string{"uploads.write"}},
		{[]string{"uploads.write", "uploads.read", "uploads.write"}, []string{"uploads.write"}},
		{[]string{"income.read", "uploads.write"}, []string{"uploads.write", "income.read"}}, // b121：按展示顺序
		{[]string{"income.read"}, []string{"income.read"}},
	} {
		got, err := normalizeScopes(c.in)
		if err != nil || !reflect.DeepEqual(got, c.want) {
			t.Errorf("normalizeScopes(%v) = %v, %v", c.in, got, err)
		}
	}
	for _, bad := range [][]string{nil, {}, {"income.write"}, {"uploads.read", "uploads.*"}, {"UPLOADS.READ"}, {"INCOME.READ"},
		{"uploads.read", "uploads.read", "uploads.read", "uploads.read", "uploads.read", "uploads.read", "uploads.read", "uploads.read", "uploads.read"}} {
		_, err := normalizeScopes(bad)
		wantErr(t, err, http.StatusBadRequest, "bad_scopes")
	}
	if !ScopeCovered([]string{"uploads.write"}, "uploads.read") || ScopeCovered([]string{"uploads.read"}, "uploads.write") ||
		ScopeCovered(nil, "uploads.read") || !ScopeCovered([]string{"uploads.read"}, "uploads.read") {
		t.Fatal("ScopeCovered 判断有误")
	}
	member := perm.Resolve([]string{"uploads.submit", "uploads.view.own", "income.view.own", "balance.view.own"})
	viewOnly := perm.Resolve([]string{"uploads.view.own"})
	reviewOnly := perm.Resolve([]string{"uploads.review"})
	for _, c := range []struct {
		declared []string
		perms    perm.Set
		want     []string
	}{
		{[]string{"uploads.write"}, member, []string{"uploads.read", "uploads.write"}},
		{[]string{"uploads.write"}, viewOnly, []string{"uploads.read"}},
		{[]string{"uploads.read"}, member, []string{"uploads.read"}},
		{[]string{"uploads.write"}, perm.Set{}, []string{}},
		{[]string{"uploads.read"}, reviewOnly, []string{}}, // 只有审批权的：令牌借不到它，什么都做不了
		{[]string{"income.write"}, perm.All(), []string{}}, // 不认识的范围不放行任何东西
		// b121：查询流水要 income.view.own、income.view.all 之一；不包含别的范围，也不被别的范围包含。
		{[]string{"income.read"}, member, []string{"income.read"}},
		{[]string{"income.read"}, perm.Resolve([]string{"income.view.all"}), []string{"income.read"}},
		{[]string{"income.read"}, viewOnly, []string{}},
		{[]string{"uploads.write"}, perm.All(), []string{"uploads.read", "uploads.write"}},
		{[]string{"income.read", "uploads.read"}, member, []string{"uploads.read", "income.read"}},
	} {
		if got := effectiveScopes(c.declared, c.perms); !reflect.DeepEqual(got, c.want) {
			t.Errorf("effectiveScopes(%v, %v) = %v", c.declared, c.perms, got)
		}
	}
	// 借得到的只有准备自己的上传、看自己的提交，和"能更新哪些组件"要的流水范围；看全部提交、审批、账务、管理一个都借不到。
	lent := lentPerms([]string{"uploads.write"}, perm.All())
	if want := []string{"income.view.all", "income.view.own", "uploads.submit", "uploads.view.own"}; !reflect.DeepEqual(lent.Keys(), want) {
		t.Fatalf("借得到的：%v", lent.Keys())
	}
	if got := lentPerms([]string{"uploads.read"}, member).Keys(); !reflect.DeepEqual(got, []string{"income.view.own", "uploads.submit", "uploads.view.own"}) {
		t.Fatalf("成员借得到的：%v", got)
	}
	if !lentPerms(nil, perm.All()).IsEmpty() || !lentPerms([]string{"income.write"}, perm.All()).IsEmpty() {
		t.Fatal("没有范围就什么都借不到")
	}
	// b121：查询流水只借看流水的两个节点（只有 .own 的人只借到 .own）。
	if got := lentPerms([]string{"income.read"}, perm.All()).Keys(); !reflect.DeepEqual(got, []string{"income.view.all", "income.view.own"}) {
		t.Fatalf("查询流水借得到的：%v", got)
	}
	if got := lentPerms([]string{"income.read"}, member).Keys(); !reflect.DeepEqual(got, []string{"income.view.own"}) {
		t.Fatalf("成员的查询流水借得到的：%v", got)
	}
	if ScopeCovered([]string{"uploads.write"}, "income.read") || ScopeCovered([]string{"income.read"}, "uploads.read") {
		t.Fatal("查询流水和上传的范围互不包含")
	}
	for raw, want := range map[string]string{" 命令行 ": "命令行", "a": "a", strings.Repeat("名", 60): strings.Repeat("名", 60)} {
		if got, err := cleanTokenName(raw); err != nil || got != want {
			t.Errorf("cleanTokenName(%q) = %q, %v", raw, got, err)
		}
	}
	// 首尾的空白（含 U+0085）去掉；中间的控制字符不行。
	for _, bad := range []string{"", "  ", strings.Repeat("名", 61), "a\nb", "a\x00", "a\u0085b", string([]byte{0xff})} {
		_, err := cleanTokenName(bad)
		wantErr(t, err, http.StatusBadRequest, "bad_token_name")
	}
}

// 认令牌：调用者没有会话、只借得到范围里的权限；过不了身份确认、做不了要会话的事、管不了令牌（403 token_not_allowed，
// 不是 401）；认不出来的原因不进错误信息。
func TestAuthenticateToken(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	p := e.principal(boss)
	created, err := e.svc.CreateToken(e.ctx, p, CreateTokenInput{Name: "命令行", Scopes: []string{"uploads.write"}, ExpiresInDays: 7})
	must(t, err)
	tp, err := e.svc.AuthenticateToken(e.ctx, created.Secret, Client{IP: testIP})
	must(t, err)
	if tp.TokenID != created.Token.ID || tp.SessionID != 0 || tp.CSRFToken != "" || tp.ReauthAt != 0 || tp.UserID != boss.ID ||
		!reflect.DeepEqual(tp.TokenScopes, []string{"uploads.write"}) || tp.Has("admin.users") || tp.Has("income.manage") ||
		tp.Has("uploads.review") || tp.Has("uploads.view.all") || !tp.Has("uploads.view.own") || !tp.Has("income.view.all") ||
		!tp.TokenEffective("uploads.read") || !tp.TokenEffective("uploads.write") {
		t.Fatalf("令牌身份：%+v", tp)
	}
	if p.TokenEffective("uploads.read") {
		t.Fatal("会话身份不算令牌")
	}
	wantErr(t, e.svc.RequireStepUp(e.ctx, tp), http.StatusForbidden, "token_not_allowed")
	_, err = e.svc.ChangePassword(e.ctx, tp, ChangePasswordInput{CurrentPassword: testPassword, NewPassword: "violet-harbor-lantern-82",
		Code: e.totp(boss.TOTPSecret, 0)})
	wantErr(t, err, http.StatusForbidden, "token_not_allowed")
	_, err = e.svc.ListTokens(e.ctx, tp)
	wantErr(t, err, http.StatusForbidden, "token_not_allowed")
	_, err = e.svc.CreateToken(e.ctx, tp, CreateTokenInput{Name: "x", Scopes: []string{"uploads.read"}})
	wantErr(t, err, http.StatusForbidden, "token_not_allowed")
	_, err = e.svc.RevokeToken(e.ctx, tp, created.Token.ID)
	wantErr(t, err, http.StatusForbidden, "token_not_allowed")
	// 会话的事：令牌没有"当前会话"，放过去就成了退出全部会话。
	wantErr(t, e.svc.RevokeOtherSessions(e.ctx, tp), http.StatusForbidden, "token_not_allowed")
	wantErr(t, e.svc.RevokeSession(e.ctx, tp, p.SessionID), http.StatusForbidden, "token_not_allowed")
	wantErr(t, e.svc.Logout(e.ctx, tp), http.StatusForbidden, "token_not_allowed")
	_, err = e.svc.ListSessions(e.ctx, tp)
	wantErr(t, err, http.StatusForbidden, "token_not_allowed")
	if _, err := e.authenticate(e.session(boss).Token); err != nil {
		t.Fatalf("会话还在：%v", err)
	}
	// 管理操作：令牌借不到 admin.users；就算借得到，请求开始时的预检（新建账号、重置密码）和事务里的会话复查都回
	// token_not_allowed（同 requireStepUp 的口径，不是 reauth_required）。
	_, err = e.svc.ResetPassword(e.ctx, tp, boss.ID)
	wantErr(t, err, http.StatusForbidden, "forbidden")
	tp.Perms = perm.All()
	x := e.makeUser("x", userOpts{})
	_, err = e.svc.ResetPassword(e.ctx, tp, x.ID)
	wantErr(t, err, http.StatusForbidden, "token_not_allowed")
	_, err = e.svc.CreateUser(e.ctx, tp, CreateUserInput{Username: "newbie", DisplayName: "新人"})
	wantErr(t, err, http.StatusForbidden, "token_not_allowed")
	tp.ReauthAt, tp.SessionExpiresAt = e.clock.Now().Unix(), e.clock.Now().Unix()+3600 // 伪造"刚确认过"也没用
	_, err = e.svc.CreateUser(e.ctx, tp, CreateUserInput{Username: "newbie", DisplayName: "新人", RoleIDs: []int64{e.roleID("member")}})
	wantErr(t, err, http.StatusForbidden, "token_not_allowed")
	_, err = e.svc.ResetPassword(e.ctx, tp, x.ID)
	wantErr(t, err, http.StatusForbidden, "token_not_allowed")
	if n := e.count(`SELECT COUNT(*) FROM users WHERE username = 'newbie'`); n != 0 {
		t.Fatal("令牌建出了账号")
	}

	_, err = e.svc.TokenInfo(e.ctx, p)
	wantErr(t, err, http.StatusForbidden, "token_required")
	for reason, secret := range map[string]string{"malformed": "arris_pat_abc", "unknown": "arris_pat_" + strings.Repeat("a", 52)} {
		_, err := e.svc.AuthenticateToken(e.ctx, secret, Client{IP: testIP})
		var rej *TokenRejected
		if !errors.As(err, &rej) || rej.Reason != reason || strings.Contains(err.Error(), secret) {
			t.Fatalf("%s：%v", reason, err)
		}
		wantErr(t, err, http.StatusUnauthorized, "token_invalid")
	}
}

// 命令行重置密码、重置双因素身份认证也吊销令牌（审计的操作人是 cli）。
func TestCLIResetsRevokeTokens(t *testing.T) {
	e := newEnv(t)
	boss := e.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	p := e.principal(boss)
	for _, c := range []struct {
		reason string
		reset  func() error
	}{
		{RevokePasswordReset, func() error { _, err := e.svc.CLIResetPassword(e.ctx, "frank"); return err }},
		{RevokeTOTPReset, func() error { return e.svc.CLIResetTOTP(e.ctx, "frank") }},
	} {
		created, err := e.svc.CreateToken(e.ctx, p, CreateTokenInput{Name: "命令行", Scopes: []string{"uploads.read"}})
		must(t, err)
		must(t, c.reset())
		_, err = e.svc.AuthenticateToken(e.ctx, created.Secret, Client{IP: testIP})
		wantErr(t, err, http.StatusUnauthorized, "token_invalid")
		r := e.lastAudit(ActionTokensRevokedAll)
		if r.Username.String != "cli" || r.UserID.Valid || r.Target.String != "frank" || r.Detail.String != `{"count":1,"reason":"`+c.reason+`"}` {
			t.Fatalf("%s：审计 %+v", c.reason, r)
		}
		// 重置密码之后会话没了、要先改初始密码：给下一轮准备一个能用的会话（双因素身份认证还在）。
		must(t, func() error {
			_, err := e.conn.Exec(`UPDATE users SET must_change_password = 0 WHERE id = ?`, boss.ID)
			return err
		}())
		p = e.principal(boss)
	}
}

// 强制退出、本人停用双因素身份认证：同一个事务里吊销全部令牌，个数写进那一条审计（不另写 auth.tokens_revoked_all）；本人"退出
// 其他地方的登录"不吊销。重置双因素身份认证不论有没有东西可清都写 admin.totp_reset，有令牌时排在 auth.tokens_revoked_all 之后。
func TestMoreAutoRevocations(t *testing.T) {
	e := newEnv(t)
	boss, admin := e.admin()
	issue := func(u *testUser) string {
		t.Helper()
		secret, shown := auth.NewAccessToken()
		now := e.clock.Now().Unix()
		_, err := e.conn.Exec(`INSERT INTO access_tokens (user_id, name, token_hash, prefix, scopes, created_at, expires_at)
			VALUES (?, 'x', ?, ?, '["uploads.read"]', ?, ?)`, u.ID, auth.HashToken(secret), shown, now, now+86400)
		must(t, err)
		return secret
	}
	alive := func(secret string) bool {
		_, err := e.svc.AuthenticateToken(e.ctx, secret, Client{IP: testIP})
		return err == nil
	}
	reason := func(secret string) string {
		var r sql.NullString
		must(t, e.conn.QueryRow(`SELECT revoke_reason FROM access_tokens WHERE token_hash = ?`, auth.HashToken(secret)).Scan(&r))
		return r.String
	}

	alice := e.makeUser("alice", userOpts{roles: []string{"member"}, totp: true})
	a1 := issue(alice)
	_, pa := e.sessionP(alice)
	e.session(alice)
	must(t, e.svc.RevokeOtherSessions(e.ctx, pa))
	if !alive(a1) {
		t.Fatal("本人退出其他会话不该吊销令牌")
	}
	a2 := issue(alice)
	must(t, e.svc.RevokeUserSessions(e.ctx, admin, alice.ID))
	if alive(a1) || alive(a2) || reason(a1) != RevokeForcedLogout || reason(a2) != RevokeForcedLogout {
		t.Fatalf("强制退出：%q %q", reason(a1), reason(a2))
	}
	e.expectAudit("admin.sessions_revoked", boss, "alice", `{"count":1,"tokens":2}`)
	var by int64
	must(t, e.conn.QueryRow(`SELECT revoked_by FROM access_tokens WHERE token_hash = ?`, auth.HashToken(a1)).Scan(&by))
	if by != boss.ID {
		t.Fatalf("吊销人：%d", by)
	}
	// 只剩令牌的账号也写；什么都没有的照旧不写。
	bob := e.makeUser("bob", userOpts{roles: []string{"member"}})
	issue(bob)
	must(t, e.svc.RevokeUserSessions(e.ctx, admin, bob.ID))
	e.expectAudit("admin.sessions_revoked", boss, "bob", `{"count":0,"tokens":1}`)
	before := len(e.audits("admin.sessions_revoked"))
	must(t, e.svc.RevokeUserSessions(e.ctx, admin, e.makeUser("carl", userOpts{}).ID))
	if len(e.audits("admin.sessions_revoked")) != before {
		t.Fatal("什么都没有时不该写")
	}

	dora := e.makeUser("dora", userOpts{roles: []string{"member"}, totp: true})
	d1 := issue(dora)
	_, pd := e.sessionP(dora)
	must(t, e.svc.TOTPDisable(e.ctx, pd, SecondFactorInput{Password: testPassword, Code: e.totp(dora.TOTPSecret, 0)}))
	if alive(d1) || reason(d1) != RevokeTOTPDisabled {
		t.Fatalf("停用双因素身份认证：%q", reason(d1))
	}
	e.expectAudit("auth.totp_disabled", dora, "", `{"tokens":1}`)
	if n := len(e.audits(ActionTokensRevokedAll)); n != 0 {
		t.Fatalf("强制退出、停用双因素身份认证不另写 auth.tokens_revoked_all：%d", n)
	}

	erin := e.makeUser("erin", userOpts{roles: []string{"member"}})
	must(t, e.svc.ResetTOTP(e.ctx, admin, erin.ID))
	e.expectAudit("admin.totp_reset", boss, "erin", "")
	e1 := issue(erin)
	must(t, e.svc.ResetTOTP(e.ctx, admin, erin.ID))
	if alive(e1) || reason(e1) != RevokeTOTPReset {
		t.Fatalf("重置双因素身份认证：%q", reason(e1))
	}
	rows, err := e.conn.Query(`SELECT action FROM audit_log WHERE target = 'erin' ORDER BY id`)
	must(t, err)
	var order []string
	for rows.Next() {
		var a string
		must(t, rows.Scan(&a))
		order = append(order, a)
	}
	rows.Close()
	if want := []string{"admin.totp_reset", ActionTokensRevokedAll, "admin.totp_reset"}; !reflect.DeepEqual(order, want) {
		t.Fatalf("审计的先后：%v", order)
	}
}
