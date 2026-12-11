package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/auth"
	"arris/internal/formconfig"
	"arris/internal/iam"
)

// 个人访问令牌的测试：白名单（遍历全部已登记的接口）、认令牌（同时带 Cookie、写法、失败限次）、CSRF、限速、本人的权限和
// 账号状态、吊销与自动吊销、明文不外泄、每人 5 个与有效期、表单配置和详情一致、撤销的各支、审计带 token_id。
// 令牌的规则本身（范围、写法）另在 internal/iam 里测。

// issueToken 直接往库里放一个 u 的令牌（不经过接口：不占写请求的额度、不要身份确认），返回明文和编号。
func (h *harness) issueToken(u *testUser, name string, scopes ...string) (string, int64) {
	h.t.Helper()
	secret, shown := auth.NewAccessToken()
	raw, _ := json.Marshal(scopes)
	now := h.clock.Now().Unix()
	res, err := h.conn.Exec(`INSERT INTO access_tokens (user_id, name, token_hash, prefix, scopes, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?)`, u.ID, name, auth.HashToken(secret), shown, string(raw), now, now+30*86400)
	if err != nil {
		h.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return secret, id
}

// bearer 是只带令牌的客户端：不带会话 Cookie，也没有 CSRF 令牌。
func (h *harness) bearer(secret string) *client {
	c := h.client()
	c.header.Set("Authorization", "Bearer "+secret)
	return c
}

func codeOf(r *response) string {
	var e errBody
	_ = json.Unmarshal(r.body, &e)
	return e.Code
}

// revokeReason 是令牌在库里的吊销原因（没吊销是空串）。
func (h *harness) revokeReason(id int64) string {
	h.t.Helper()
	var reason *string
	if err := h.conn.QueryRow(`SELECT revoke_reason FROM access_tokens WHERE id = ?`, id).Scan(&reason); err != nil {
		h.t.Fatal(err)
	}
	if reason == nil {
		return ""
	}
	return *reason
}

// 遍历全部已登记的接口（OpenAPI 里的，加上隐藏的健康检查）：不在白名单里的，带令牌一律 403 token_not_allowed（公开接口也
// 一样）；在白名单里的，范围不够也 403 token_not_allowed，够的不会被这一关挡（不是 401、不是 token_not_allowed、不要 CSRF）。
// 白名单里的每一项都要真的登记了；登记处的标记和表对不上时 New 起不来。
func TestTokensReachOnlyWhitelistedRoutes(t *testing.T) {
	h := newHarness(t)
	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	write, _ := h.issueToken(admin, "写", iam.ScopeUploadsWrite)
	read, _ := h.issueToken(admin, "读", iam.ScopeUploadsRead)
	income, _ := h.issueToken(admin, "流水", iam.ScopeIncomeRead)
	listed := map[string]string{}
	for scope, routes := range tokenWhitelist {
		for _, r := range routes {
			listed[r] = scope
		}
	}
	registered := map[string]bool{}
	allowedCount := 0
	for _, r := range append(apiRoutes(h.srv.api), route{http.MethodGet, "/api/health"}) {
		key := r.method + " " + r.path
		registered[key] = true
		scope, inList := listed[key]
		for _, tk := range []struct {
			secret string
			scopes []string
		}{{write, []string{iam.ScopeUploadsWrite}}, {read, []string{iam.ScopeUploadsRead}}, {income, []string{iam.ScopeIncomeRead}}} {
			res := h.bearer(tk.secret).do(r.method, concrete(r.path), "{}")
			allowed := inList && (scope == "" || iam.ScopeCovered(tk.scopes, scope))
			switch code := codeOf(res); {
			case !allowed && (res.status != http.StatusForbidden || code != "token_not_allowed"):
				t.Errorf("%s 不该让 %v 的令牌打：%d %s", key, tk.scopes, res.status, res.body)
			case allowed && (res.status == http.StatusUnauthorized || code == "token_not_allowed" || code == "csrf_failed"):
				t.Errorf("%s 应让 %v 的令牌打：%d %s", key, tk.scopes, res.status, res.body)
			case allowed:
				allowedCount++
			}
		}
	}
	for key := range listed {
		if !registered[key] {
			t.Errorf("白名单里的 %s 没有登记", key)
		}
	}
	// 写令牌能打上传的全部（含读）和不分范围的那几个，读令牌能打读的和不分范围的，查询流水的令牌只能打流水的两个和不分范围的。
	any := len(tokenWhitelist[""])
	want := len(tokenWhitelist[iam.ScopeUploadsWrite]) + len(tokenWhitelist[iam.ScopeUploadsRead]) + any +
		len(tokenWhitelist[iam.ScopeUploadsRead]) + any + len(tokenWhitelist[iam.ScopeIncomeRead]) + any
	if allowedCount != want || len(tokenWhitelist[iam.ScopeIncomeRead]) != 2 {
		t.Fatalf("能打的有 %d 次，应是 %d 次", allowedCount, want)
	}

	// 登记处少标一个、多标一个、标的范围不同：核对不过（New 返回这个错误）。
	orig := h.srv.tokenRoutes
	for name, mutate := range map[string]func(m map[string]string){
		"少一个":   func(m map[string]string) { delete(m, "POST /api/submissions") },
		"多一个":   func(m map[string]string) { m["POST /api/auth/password"] = iam.ScopeUploadsWrite },
		"范围不一样": func(m map[string]string) { m["GET /api/submissions"] = iam.ScopeUploadsWrite },
	} {
		m := map[string]string{}
		for k, v := range orig {
			m[k] = v
		}
		mutate(m)
		h.srv.tokenRoutes = m
		if err := h.srv.checkTokenWhitelist(); err == nil {
			t.Errorf("%s：应核对不过", name)
		}
	}
	h.srv.tokenRoutes = orig
	if err := h.srv.checkTokenWhitelist(); err != nil {
		t.Fatal(err)
	}
}

// 新建、列表、吊销；输入检查、身份确认、每人 5 个、有效期只能 7 / 30 / 90；明文只在新建的回答里出现一次；令牌不能管令牌；
// token-info 只接令牌。
func TestTokenLifecycle(t *testing.T) {
	e := newUploadsEnv(t)
	tom := e.makeUser("tom", userOpts{roles: []string{"member"}, member: memberWalter, totp: true})
	c := e.loggedIn(tom)
	create := func(body map[string]any) *response { return c.post("/api/auth/tokens", body) }

	// 先回答不用身份确认就能判定的。
	create(map[string]any{"name": " ", "scopes": []string{"uploads.read"}}).wantError(http.StatusBadRequest, "bad_token_name")
	create(map[string]any{"name": strings.Repeat("名", 61), "scopes": []string{"uploads.read"}}).wantError(http.StatusBadRequest, "bad_token_name")
	create(map[string]any{"name": "a\x07", "scopes": []string{"uploads.read"}}).wantError(http.StatusBadRequest, "bad_token_name")
	create(map[string]any{"name": "命令行", "scopes": []string{}}).wantError(http.StatusBadRequest, "bad_scopes")
	create(map[string]any{"name": "命令行", "scopes": []string{"income.write"}}).wantError(http.StatusBadRequest, "bad_scopes")
	for _, days := range []int{1, 14, 60, 365, -7} {
		create(map[string]any{"name": "命令行", "scopes": []string{"uploads.read"}, "expires_in_days": days}).
			wantError(http.StatusBadRequest, "bad_expiry")
	}
	create(map[string]any{"name": "命令行", "scopes": []string{"uploads.write"}}).wantError(http.StatusForbidden, "reauth_required")
	if n := e.count(`SELECT COUNT(*) FROM access_tokens`); n != 0 {
		t.Fatalf("没确认身份就写了：%d", n)
	}
	// 没启用双因素身份认证的成员（身份确认要动态验证码）：先说清楚。没有上传权限的：哪个范围都建不了。
	e.m.post("/api/auth/tokens", map[string]any{"name": "x", "scopes": []string{"uploads.write"}}).
		wantError(http.StatusBadRequest, "totp_not_enabled")
	viewer := e.makeUser("vw", userOpts{roles: []string{"viewer"}, totp: true})
	vc := e.loggedIn(viewer)
	vc.reauth(viewer)
	vc.post("/api/auth/tokens", map[string]any{"name": "x", "scopes": []string{"uploads.read"}}).wantError(http.StatusForbidden, "forbidden")

	c.reauth(tom)
	r := create(map[string]any{"name": " 命令行 ", "scopes": []string{"uploads.read", "uploads.write", "uploads.write"}}).wantStatus(http.StatusOK)
	var made createdTokenBody
	r.decode(&made)
	tk := made.Token
	if !auth.WellFormedAccessToken(made.Secret) || len(made.Secret) != 62 || tk.Prefix != made.Secret[:18] || tk.Name != "命令行" ||
		!reflect.DeepEqual(tk.Scopes, []string{"uploads.write"}) ||
		!reflect.DeepEqual(tk.EffectiveScopes, []string{"uploads.read", "uploads.write"}) || tk.Status != "active" ||
		tk.ExpiresAt-tk.CreatedAt != 30*86400 || tk.LastUsedAt != nil || tk.RevokedAt != nil {
		t.Fatalf("新建：%s", r.body)
	}
	if cc := r.header.Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("Cache-Control = %q", cc)
	}
	audits := e.auditOf("tom", iam.ActionTokenCreated)
	if len(audits) != 1 || audits[0].Target != itoa(tk.ID) ||
		audits[0].Detail != fmt.Sprintf(`{"name":"命令行","prefix":"%s","scopes":["uploads.write"],"expires_at":%d}`, tk.Prefix, tk.ExpiresAt) {
		t.Fatalf("审计：%+v", audits)
	}
	// 列表、token-info 都没有明文。
	list := c.get("/api/auth/tokens").wantStatus(http.StatusOK)
	var views []iam.TokenView
	list.decode(&views)
	if len(views) != 1 || views[0].ID != tk.ID || strings.Contains(string(list.body), made.Secret) {
		t.Fatalf("列表：%s", list.body)
	}
	b := e.bearer(made.Secret)
	info := b.get("/api/auth/token-info").wantStatus(http.StatusOK)
	var iv tokenInfoView
	info.decode(&iv)
	if iv.ID != tk.ID || iv.Name != "命令行" || iv.Prefix != tk.Prefix || iv.UserID != tom.ID || iv.Username != "tom" ||
		iv.DisplayName != "tom" || iv.ServerVersion != "test" || iv.ServerTime != e.clock.Now().Unix() || iv.ExpiresAt != tk.ExpiresAt ||
		!reflect.DeepEqual(iv.EffectiveScopes, []string{"uploads.read", "uploads.write"}) || strings.Contains(string(info.body), made.Secret) {
		t.Fatalf("token-info：%s", info.body)
	}
	c.get("/api/auth/token-info").wantError(http.StatusForbidden, "token_required")
	// 令牌不能管令牌，也不能改密码、确认身份。
	b.get("/api/auth/tokens").wantError(http.StatusForbidden, "token_not_allowed")
	b.post("/api/auth/tokens", map[string]any{"name": "x", "scopes": []string{"uploads.read"}}).wantError(http.StatusForbidden, "token_not_allowed")
	b.post(fmt.Sprintf("/api/auth/tokens/%d/revoke", tk.ID), nil).wantError(http.StatusForbidden, "token_not_allowed")
	b.post("/api/auth/reauth", map[string]string{"password": testPassword, "code": "000000"}).wantError(http.StatusForbidden, "token_not_allowed")
	b.post("/api/auth/password", map[string]string{"current_password": testPassword, "new_password": goodNewPassword}).
		wantError(http.StatusForbidden, "token_not_allowed")

	// 每人最多 5 个能用的；有效期 7、90 天可选；吊销一个就能再建。
	ids := []int64{tk.ID}
	for i, days := range []int{7, 90, 30, 30} {
		var m createdTokenBody
		create(map[string]any{"name": fmt.Sprintf("t%d", i), "scopes": []string{"uploads.read"}, "expires_in_days": days}).
			wantStatus(http.StatusOK).decode(&m)
		if m.Token.ExpiresAt-m.Token.CreatedAt != int64(days)*86400 {
			t.Fatalf("有效期：%+v", m.Token)
		}
		ids = append(ids, m.Token.ID)
	}
	create(map[string]any{"name": "多一个", "scopes": []string{"uploads.read"}}).wantError(http.StatusConflict, "token_limit")
	var revoked iam.TokenView
	c.post(fmt.Sprintf("/api/auth/tokens/%d/revoke", tk.ID), nil).wantStatus(http.StatusOK).decode(&revoked)
	if revoked.Status != "revoked" || revoked.RevokeReason == nil || *revoked.RevokeReason != "self" || len(revoked.EffectiveScopes) != 0 {
		t.Fatalf("吊销：%+v", revoked)
	}
	e.wantAudit(tom, iam.ActionTokenRevoked, itoa(tk.ID), fmt.Sprintf(`{"name":"命令行","prefix":"%s"}`, tk.Prefix))
	b.get("/api/auth/token-info").wantError(http.StatusUnauthorized, "token_invalid")
	// 再吊销一次原样回答、不再写审计；别人的、不存在的 404。
	c.post(fmt.Sprintf("/api/auth/tokens/%d/revoke", tk.ID), nil).wantStatus(http.StatusOK)
	if n := len(e.auditOf("tom", iam.ActionTokenRevoked)); n != 1 {
		t.Fatalf("重复吊销写了审计：%d", n)
	}
	other, otherID := e.issueToken(e.member, "别人的", iam.ScopeUploadsRead)
	c.post(fmt.Sprintf("/api/auth/tokens/%d/revoke", otherID), nil).wantError(http.StatusNotFound, "not_found")
	c.post("/api/auth/tokens/99999/revoke", nil).wantError(http.StatusNotFound, "not_found")
	e.bearer(other).get("/api/auth/token-info").wantStatus(http.StatusOK)
	create(map[string]any{"name": "又一个", "scopes": []string{"uploads.read"}}).wantStatus(http.StatusOK)
	// 列表：能用的在前。
	c.get("/api/auth/tokens").wantStatus(http.StatusOK).decode(&views)
	if len(views) != 6 || views[5].ID != tk.ID || views[0].Status != "active" {
		t.Fatalf("列表顺序：%+v", views)
	}
}

// 管理员看、吊销别人的令牌（吊销要身份确认、要能管理这个账号）；没有 admin.users 的 403。
func TestAdminRevokesTokens(t *testing.T) {
	e := newUploadsEnv(t)
	secret, id := e.issueToken(e.member, "命令行", iam.ScopeUploadsWrite)
	_, otherID := e.issueToken(e.member2, "别人的", iam.ScopeUploadsRead)
	path := fmt.Sprintf("/api/admin/users/%d/tokens", e.member.ID)
	var views []iam.TokenView
	e.b.get(path).wantStatus(http.StatusOK).decode(&views)
	if len(views) != 1 || views[0].ID != id || !reflect.DeepEqual(views[0].EffectiveScopes, []string{"uploads.read", "uploads.write"}) {
		t.Fatalf("列表：%+v", views)
	}
	e.b.get("/api/admin/users/99999/tokens").wantError(http.StatusNotFound, "not_found")
	e.m.get(path).wantError(http.StatusForbidden, "forbidden")
	e.b.post(fmt.Sprintf("%s/%d/revoke", path, otherID), nil).wantError(http.StatusNotFound, "not_found")
	e.b.post(fmt.Sprintf("%s/%d/revoke", path, id), nil).wantError(http.StatusForbidden, "reauth_required")
	e.bearer(secret).get("/api/submissions").wantStatus(http.StatusOK)
	e.b.reauth(e.boss)
	var v iam.TokenView
	e.b.post(fmt.Sprintf("%s/%d/revoke", path, id), nil).wantStatus(http.StatusOK).decode(&v)
	if v.Status != "revoked" || *v.RevokeReason != "admin" {
		t.Fatalf("吊销：%+v", v)
	}
	e.wantAudit(e.boss, iam.ActionAdminTokenRevoked, "walter", fmt.Sprintf(`{"token_id":%d,"name":"命令行","prefix":"%s"}`, id, v.Prefix))
	e.bearer(secret).get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	var by int64
	if err := e.conn.QueryRow(`SELECT revoked_by FROM access_tokens WHERE id = ?`, id).Scan(&by); err != nil || by != e.boss.ID {
		t.Fatalf("吊销人：%d %v", by, err)
	}
}

// 认令牌：同时带会话 Cookie 400；Bearer 后面不是 arris_pat_ 开头的不当令牌；认不出来一律 401 token_invalid，原因只进日志；
// 令牌的写请求不要 CSRF 令牌，会话照旧要；last_used_at 每分钟最多写一次。
func TestTokenAuthentication(t *testing.T) {
	e := newUploadsEnv(t)
	secret, id := e.issueToken(e.member, "命令行", iam.ScopeUploadsWrite)

	both := e.loggedIn(e.member)
	both.header.Set("Authorization", "Bearer "+secret)
	both.get("/api/auth/me").wantError(http.StatusBadRequest, "ambiguous_credentials")
	both.get("/api/submissions").wantError(http.StatusBadRequest, "ambiguous_credentials")
	notOurs := e.loggedIn(e.member)
	notOurs.header.Set("Authorization", "Bearer some-other-token")
	notOurs.get("/api/auth/me").wantStatus(http.StatusOK)
	anon := e.client()
	anon.header.Set("Authorization", "Bearer some-other-token")
	anon.get("/api/submissions").wantError(http.StatusUnauthorized, "not_authenticated")
	lower := e.client()
	lower.header.Set("Authorization", "bearer "+secret)
	lower.get("/api/submissions").wantStatus(http.StatusOK)

	unknown, _ := auth.NewAccessToken()
	for reason, tok := range map[string]string{"malformed": "arris_pat_short", "unknown": unknown} {
		e.bearer(tok).get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
		if !strings.Contains(e.logs.String(), "token_reject="+reason) {
			t.Fatalf("日志里没有原因 %s", reason)
		}
	}

	// 令牌建草稿不带 CSRF 令牌；会话不带照旧 403。
	b := e.bearer(secret)
	var v submissionView
	b.post("/api/submissions", map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}).wantStatus(http.StatusOK).decode(&v)
	noCSRF := e.loggedIn(e.member)
	noCSRF.csrf = ""
	noCSRF.post("/api/submissions", map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}).wantError(http.StatusForbidden, "csrf_failed")
	if !strings.Contains(e.logs.String(), "token_id="+itoa(id)) {
		t.Fatal("请求日志应记 token_id")
	}

	lastUsed := func() (int64, string) {
		var at int64
		var ip string
		if err := e.conn.QueryRow(`SELECT last_used_at, last_used_ip FROM access_tokens WHERE id = ?`, id).Scan(&at, &ip); err != nil {
			t.Fatal(err)
		}
		return at, ip
	}
	first, ip := lastUsed()
	if first != e.clock.Now().Unix() || ip != "192.0.2.10" {
		t.Fatalf("最近使用：%d %s", first, ip)
	}
	e.clock.Advance(59 * time.Second)
	b.remoteAddr = "192.0.2.77:1"
	b.get("/api/submissions").wantStatus(http.StatusOK)
	if at, _ := lastUsed(); at != first {
		t.Fatal("一分钟之内不该再写")
	}
	e.clock.Advance(time.Second)
	b.get("/api/submissions").wantStatus(http.StatusOK)
	if at, ip := lastUsed(); at != first+60 || ip != "192.0.2.77" {
		t.Fatalf("满一分钟应写：%d %s", at, ip)
	}
}

// 限速：令牌的写请求按令牌分桶（两个令牌互不影响），按账号的桶和网页共用；读请求另有按令牌的桶；认令牌失败按来访地址限次。
func TestTokenRateLimits(t *testing.T) {
	e := newUploadsEnv(t, withDeps(func(d *Deps) {
		d.WriteBurst, d.WriteRefill, d.AccountWriteBurst, d.AccountWriteRefill = 4, 0.001, 6, 0.001
	}))
	a, _ := e.issueToken(e.member, "a", iam.ScopeUploadsWrite)
	bb, _ := e.issueToken(e.member, "b", iam.ScopeUploadsWrite)
	write := func(c *client) *response {
		return c.post("/api/submissions/99999/withdraw", map[string]any{"revision": 1})
	}
	ca, cb := e.bearer(a), e.bearer(bb)
	for range 4 {
		write(ca).wantError(http.StatusNotFound, "not_found")
	}
	write(ca).wantError(http.StatusTooManyRequests, "rate_limited")  // 令牌 a 的桶空了
	write(cb).wantError(http.StatusNotFound, "not_found")            // 令牌 b 不受影响
	write(cb).wantError(http.StatusNotFound, "not_found")            // 账号的桶用到 6
	write(cb).wantError(http.StatusTooManyRequests, "rate_limited")  // 账号的桶空了
	write(e.m).wantError(http.StatusTooManyRequests, "rate_limited") // 网页的会话和令牌共用账号的桶
	write(e.m2).wantError(http.StatusNotFound, "not_found")          // 别人不受影响

	// 读：每个令牌每分钟 120 次。
	r1, _ := e.issueToken(e.member2, "r1", iam.ScopeUploadsRead)
	r2, _ := e.issueToken(e.member2, "r2", iam.ScopeUploadsRead)
	c1 := e.bearer(r1)
	for range 120 {
		c1.get("/api/uploads/nope").wantError(http.StatusNotFound, "not_found")
	}
	c1.get("/api/uploads/nope").wantError(http.StatusTooManyRequests, "rate_limited")
	e.bearer(r2).get("/api/uploads/nope").wantError(http.StatusNotFound, "not_found")
	e.m2.get("/api/uploads/nope").wantError(http.StatusNotFound, "not_found") // 网页的读不限
	e.clock.Advance(time.Second)
	c1.get("/api/uploads/nope").wantError(http.StatusNotFound, "not_found") // 每秒补 2 个

	// 认令牌失败：同一来访地址认错 20 次之后，再认错的 429（代替 401）；好的令牌一律放行，别的地址不受影响；约 45 秒补一次。
	at := func(tok, addr string) *client {
		c := e.bearer(tok)
		c.remoteAddr = addr
		return c
	}
	good, _ := e.issueToken(e.member2, "good", iam.ScopeUploadsRead)
	for range 20 {
		bad, _ := auth.NewAccessToken()
		at(bad, "198.51.100.7:1").get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	}
	at("arris_pat_x", "198.51.100.7:1").get("/api/submissions").wantError(http.StatusTooManyRequests, "too_many_attempts")
	at(good, "198.51.100.7:1").get("/api/submissions").wantStatus(http.StatusOK)
	at("arris_pat_x", "198.51.100.8:1").get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	e.clock.Advance(46 * time.Second)
	at("arris_pat_x", "198.51.100.7:1").get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	at("arris_pat_x", "198.51.100.7:1").get("/api/submissions").wantError(http.StatusTooManyRequests, "too_many_attempts")
	at(good, "198.51.100.7:1").get("/api/submissions").wantStatus(http.StatusOK)
}

// 有效权限 = 令牌的范围 ∩ 本人此刻的权限：本人被撤了权限当场生效；停用、改密码、被重置密码或双因素身份认证、过期、还没改初始
// 密码、该设置双因素身份认证而没设置，令牌都认不出来（401）；停用、改密码、重置时令牌被吊销（重新启用不会复活），写审计。
func TestTokenFollowsTheAccount(t *testing.T) {
	e := newUploadsEnv(t)
	u := e.makeUser("tk", userOpts{nodes: []string{"uploads.submit", "uploads.view.own"}})
	secret, _ := e.issueToken(u, "命令行", iam.ScopeUploadsWrite)
	b := e.bearer(secret)
	b.post("/api/submissions", map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}).wantStatus(http.StatusOK)
	// 撤掉 uploads.submit：写的 403（范围有、本人没权限），读的照常；token-info 里只剩 uploads.read。
	e.exec(`DELETE FROM user_permissions WHERE user_id = ? AND node = 'uploads.submit'`, u.ID)
	b.post("/api/submissions", map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}).wantError(http.StatusForbidden, "forbidden")
	b.get("/api/submissions/options").wantError(http.StatusForbidden, "forbidden")
	b.get("/api/submissions").wantStatus(http.StatusOK)
	var iv tokenInfoView
	b.get("/api/auth/token-info").wantStatus(http.StatusOK).decode(&iv)
	if !reflect.DeepEqual(iv.EffectiveScopes, []string{"uploads.read"}) || !reflect.DeepEqual(iv.Scopes, []string{"uploads.write"}) {
		t.Fatalf("token-info：%+v", iv)
	}
	e.exec(`DELETE FROM user_permissions WHERE user_id = ?`, u.ID)
	b.get("/api/submissions").wantError(http.StatusForbidden, "forbidden")
	b.get("/api/auth/token-info").wantStatus(http.StatusOK).decode(&iv)
	if len(iv.EffectiveScopes) != 0 {
		t.Fatalf("没有权限了：%+v", iv)
	}
	// 只读的令牌，本人有 uploads.review（特权）也只借得到看：批准、退回不在白名单里。
	rv := e.makeUser("rv", userOpts{nodes: []string{"uploads.review", "uploads.submit"}, totp: true})
	rs, _ := e.issueToken(rv, "r", iam.ScopeUploadsRead)
	e.bearer(rs).post("/api/submissions/1/approve", map[string]any{"revision": 1}).wantError(http.StatusForbidden, "token_not_allowed")

	ca := e.b
	ca.reauth(e.boss)
	for _, c := range []struct {
		name, reason string
		act          func(user *testUser)
	}{
		{"停用", iam.RevokeUserDisabled, func(user *testUser) {
			ca.patch(fmt.Sprintf("/api/admin/users/%d", user.ID), map[string]any{"is_active": false}).wantStatus(http.StatusOK)
		}},
		{"重置密码", iam.RevokePasswordReset, func(user *testUser) {
			ca.post(fmt.Sprintf("/api/admin/users/%d/reset-password", user.ID), nil).wantStatus(http.StatusOK)
		}},
		{"重置双因素身份认证", iam.RevokeTOTPReset, func(user *testUser) {
			ca.post(fmt.Sprintf("/api/admin/users/%d/reset-totp", user.ID), nil).wantStatus(http.StatusOK)
		}},
		{"本人改密码", iam.RevokePasswordChanged, func(user *testUser) {
			e.loggedIn(user).post("/api/auth/password", map[string]string{"current_password": testPassword, "new_password": goodNewPassword}).
				wantStatus(http.StatusOK)
		}},
	} {
		user := e.makeUser("u-"+c.reason, userOpts{roles: []string{"member"}, totp: c.reason == iam.RevokeTOTPReset})
		s1, id1 := e.issueToken(user, "一", iam.ScopeUploadsRead)
		_, id2 := e.issueToken(user, "二", iam.ScopeUploadsWrite)
		_, gone := e.issueToken(user, "早就吊销了", iam.ScopeUploadsRead)
		e.exec(`UPDATE access_tokens SET revoked_at = 1, revoke_reason = 'self' WHERE id = ?`, gone)
		e.bearer(s1).get("/api/submissions").wantStatus(http.StatusOK)
		c.act(user)
		e.bearer(s1).get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
		if e.revokeReason(id1) != c.reason || e.revokeReason(id2) != c.reason || e.revokeReason(gone) != "self" {
			t.Fatalf("%s：吊销原因 %q %q %q", c.name, e.revokeReason(id1), e.revokeReason(id2), e.revokeReason(gone))
		}
		actor := "frank"
		if c.reason == iam.RevokePasswordChanged {
			actor = user.Username
		}
		rows := e.auditOf(actor, iam.ActionTokensRevokedAll)
		if len(rows) == 0 || rows[len(rows)-1].Target != user.Username ||
			rows[len(rows)-1].Detail != fmt.Sprintf(`{"count":2,"reason":"%s"}`, c.reason) {
			t.Fatalf("%s：审计 %+v", c.name, rows)
		}
	}
	// 重新启用：令牌不复活。
	disabled := e.count(`SELECT user_id FROM access_tokens WHERE revoke_reason = 'user_disabled' LIMIT 1`)
	ca.patch(fmt.Sprintf("/api/admin/users/%d", disabled), map[string]any{"is_active": true}).wantStatus(http.StatusOK)
	if n := e.count(`SELECT COUNT(*) FROM access_tokens WHERE user_id = ? AND revoked_at IS NULL`, disabled); n != 0 {
		t.Fatalf("重新启用后复活了 %d 个", n)
	}

	// 还没改初始密码的、该设置双因素身份认证而没设置的：令牌认不出来。
	fresh := e.makeUser("fresh", userOpts{roles: []string{"member"}, mustChange: true})
	fs, _ := e.issueToken(fresh, "x", iam.ScopeUploadsRead)
	e.bearer(fs).get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	no2fa := e.makeUser("no2fa", userOpts{nodes: []string{"uploads.review"}})
	ns, _ := e.issueToken(no2fa, "x", iam.ScopeUploadsRead)
	e.bearer(ns).get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	// 账号停用了、令牌却没吊销（比如直接改了库）：照样认不出来。
	off := e.makeUser("off", userOpts{roles: []string{"member"}, inactive: true})
	os, _ := e.issueToken(off, "x", iam.ScopeUploadsRead)
	e.bearer(os).get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	for _, reason := range []string{"password_change_required", "totp_setup_required", "user_inactive", "revoked"} {
		if !strings.Contains(e.logs.String(), "token_reject="+reason) {
			t.Fatalf("日志里没有原因 %s", reason)
		}
	}

	// 过期。
	ok, _ := e.issueToken(e.member2, "到期", iam.ScopeUploadsRead)
	e.bearer(ok).get("/api/submissions").wantStatus(http.StatusOK)
	e.clock.Advance(30 * 24 * time.Hour)
	e.bearer(ok).get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	if !strings.Contains(e.logs.String(), "token_reject=expired") {
		t.Fatal("日志里没有原因 expired")
	}
}

// 令牌永远过不了身份确认：明确的 403 token_not_allowed（不是 401）。撤销只走提交人撤销自己的那一支。
func TestTokenStepUpAndCancel(t *testing.T) {
	e := newUploadsEnv(t)
	err := e.iam.RequireStepUp(context.Background(), &iam.Principal{UserID: e.boss.ID, Username: "frank", TokenID: 1})
	if ae, ok := apperr.As(err); !ok || ae.Status != http.StatusForbidden || ae.Code != "token_not_allowed" {
		t.Fatalf("身份确认：%v", err)
	}
	// 对照：会话不在了是 401。
	if ae, ok := apperr.As(e.iam.RequireStepUp(context.Background(), &iam.Principal{UserID: e.boss.ID, SessionID: 99999})); !ok ||
		ae.Status != http.StatusUnauthorized {
		t.Fatalf("会话不在：%v", ae)
	}

	mine, _ := e.issueToken(e.member, "mine", iam.ScopeUploadsWrite)
	boss, _ := e.issueToken(e.boss, "boss", iam.ScopeUploadsWrite)
	other, _ := e.issueToken(e.member2, "other", iam.ScopeUploadsWrite)
	m, bt, ot := e.bearer(mine), e.bearer(boss), e.bearer(other)
	cancel := func(c *client, v submissionView, note string) *response {
		return c.post(fmt.Sprintf("/api/submissions/%d/cancel", v.ID), map[string]any{"revision": v.Revision, "note": note})
	}
	draft := e.create(m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	// 审批人的令牌借不到审批权：别人的提交看不到，写不写原因都 404（同普通成员），什么都没改。
	cancel(bt, draft, "").wantError(http.StatusNotFound, "not_found")
	cancel(bt, draft, "不要了").wantError(http.StatusNotFound, "not_found")
	// 看不到的 404，revision 对不上 409。
	cancel(ot, draft, "").wantError(http.StatusNotFound, "not_found")
	m.post(fmt.Sprintf("/api/submissions/%d/cancel", draft.ID), map[string]any{"revision": draft.Revision + 5}).
		wantError(http.StatusConflict, "revision_conflict")
	// 提交人撤销自己的草稿、待审批的：可以。
	var v submissionView
	cancel(m, draft, "").wantStatus(http.StatusOK).decode(&v)
	if v.State != "cancelled" {
		t.Fatalf("撤销草稿：%+v", v)
	}
	pending := e.create(m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	e.exec(`UPDATE submissions SET state = 'pending', content_digest = printf('%064d', 0), revision = revision + 1 WHERE id = ?`, pending.ID)
	pending.Revision++
	cancel(m, pending, "").wantStatus(http.StatusOK).decode(&v)
	if v.State != "cancelled" {
		t.Fatalf("撤销待审批：%+v", v)
	}
	// 已批准的：提交人照旧 409 bad_state；审批人凭令牌撤销自己已批准的（网页上要写原因、要身份确认）也一样：令牌身份没有审批权。
	approved := e.create(m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	own := e.create(bt, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	e.exec(`UPDATE submissions SET state = 'approved', revision = revision + 1 WHERE id IN (?, ?)`, approved.ID, own.ID)
	approved.Revision++
	own.Revision++
	cancel(m, approved, "").wantError(http.StatusConflict, "bad_state")
	cancel(bt, own, "不要了").wantError(http.StatusConflict, "bad_state")
	if n := e.count(`SELECT COUNT(*) FROM submissions WHERE state = 'approved'`); n != 2 {
		t.Fatalf("已批准的被动了：%d", n)
	}
	// 同一个审批人用网页的会话：照旧（要身份确认）。
	e.b.post(fmt.Sprintf("/api/submissions/%d/cancel", own.ID), map[string]any{"revision": own.Revision, "note": "不要了"}).
		wantError(http.StatusForbidden, "reauth_required")
}

// 明文只在新建的回答里出现一次：日志、审计、错误信息、列表、token-info 里都没有，也没有 Authorization 头。
func TestTokenSecretNeverLeaks(t *testing.T) {
	e := newUploadsEnv(t)
	e.b.reauth(e.boss)
	var made createdTokenBody
	e.b.post("/api/auth/tokens", map[string]any{"name": "命令行", "scopes": []string{"uploads.write"}}).wantStatus(http.StatusOK).decode(&made)
	secret := made.Secret
	body := strings.TrimPrefix(secret, auth.AccessTokenPrefix)
	b := e.bearer(secret)
	var bodies []string
	keep := func(r *response) { bodies = append(bodies, string(r.body)) }
	keep(b.get("/api/auth/token-info"))
	keep(b.post("/api/submissions", map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}))
	keep(b.get("/api/admin/users"))
	keep(b.post("/api/submissions/99999/approve", map[string]any{"revision": 1}))
	keep(b.post("/api/submissions", `{"kind": "new", "account_id": "`+secret+`"`))
	keep(e.b.get("/api/auth/tokens"))
	keep(e.bearer(secret + "x").get("/api/submissions"))
	// 最后一位只可能是 a 或 q（256 位的 base32 最后一个字只带 1 位）：换成另一个，写法对、却是另一个令牌。
	flipped := secret[:len(secret)-1] + map[byte]string{'a': "q", 'q': "a"}[secret[len(secret)-1]]
	wrong := e.bearer(flipped).get("/api/submissions")
	wrong.wantError(http.StatusUnauthorized, "token_invalid")
	keep(wrong)
	both := e.loggedIn(e.member)
	both.header.Set("Authorization", "Bearer "+secret)
	keep(both.get("/api/submissions"))
	e.b.post(fmt.Sprintf("/api/auth/tokens/%d/revoke", made.Token.ID), nil).wantStatus(http.StatusOK)
	keep(b.get("/api/submissions"))

	var audits strings.Builder
	rows, err := e.conn.Query(`SELECT COALESCE(username, '') || COALESCE(action, '') || COALESCE(target, '') || COALESCE(detail, '') ||
		COALESCE(ip, '') FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		rows.Scan(&s)
		audits.WriteString(s + "\n")
	}
	rows.Close()
	var stored strings.Builder
	rows, _ = e.conn.Query(`SELECT name || token_hash || prefix || scopes FROM access_tokens`)
	for rows.Next() {
		var s string
		rows.Scan(&s)
		stored.WriteString(s)
	}
	rows.Close()
	for where, text := range map[string]string{"日志": e.logs.String(), "审计": audits.String(), "回答": strings.Join(bodies, "\n"),
		"令牌表": stored.String()} {
		for _, bad := range []string{body, "Authorization", "Bearer"} {
			if strings.Contains(text, bad) {
				t.Errorf("%s里出现了 %q：\n%s", where, bad, text)
			}
		}
	}
	if !strings.Contains(audits.String(), made.Token.Prefix) {
		t.Fatal("审计里应有前缀（认得出是哪一个）")
	}
}

// 表单配置和详情里的那几块逐字段一致（新建、更新，手机版、电脑版，配置读到、没读到）；错误照建草稿。
func TestFormConfigMatchesDetail(t *testing.T) {
	e := newUploadsEnv(t)
	secret, _ := e.issueToken(e.member, "读", iam.ScopeUploadsRead)
	b := e.bearer(secret)
	compare := func(name string, draft map[string]any, query string) {
		t.Helper()
		v := e.create(e.m, draft)
		detail := e.m.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantStatus(http.StatusOK)
		cfg := b.get("/api/submissions/form-config?" + query).wantStatus(http.StatusOK)
		var want, got formConfigView
		detail.decode(&want)
		cfg.decode(&got)
		if want.Limits == nil || want.Slots == nil || want.Options == nil || want.SlotsStatus == "" {
			t.Fatalf("%s：详情不全 %s", name, detail.body)
		}
		if !reflect.DeepEqual(want, got) {
			t.Fatalf("%s：不一致\n详情 %+v\n配置 %s", name, want, cfg.body)
		}
		// 回答体里这几块的 JSON 也逐字相同。
		var rawDetail, rawCfg map[string]json.RawMessage
		detail.decode(&rawDetail)
		cfg.decode(&rawCfg)
		for _, k := range []string{"limits", "slots", "slots_status", "slots_fetched_at", "options"} {
			if string(rawDetail[k]) != string(rawCfg[k]) {
				t.Fatalf("%s：%s 不同：%s / %s", name, k, rawDetail[k], rawCfg[k])
			}
		}
		if len(rawCfg) > 5 {
			t.Fatalf("%s：form-config 多了别的键：%s", name, cfg.body)
		}
		e.m.post(fmt.Sprintf("/api/submissions/%d/cancel", v.ID), map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK)
	}
	compare("没读到配置", map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}, "account_id=1&platform=pe&kind=new")
	forms := formconfig.New(e.conn)
	e.subs.Slots, e.subs.Forms = forms, forms
	e.formConfigRow()
	compare("新建手机版", map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}, "account_id=1&platform=pe&kind=new")
	compare("新建电脑版", map[string]any{"kind": "new", "account_id": 1, "platform": "pc"}, "account_id=1&platform=pc&kind=new")
	compare("更新手机版", map[string]any{"kind": "update", "account_id": 1, "platform": "pe", "listing_id": e.listingID(e.comp, "pe")},
		"account_id=1&platform=pe&kind=update")
	var cfg formConfigView
	b.get("/api/submissions/form-config?account_id=1&platform=pe&kind=new").decode(&cfg)
	if cfg.SlotsStatus != "ready" || len(*cfg.Slots) != 1 || !cfg.Options.Supported || cfg.Options.Status != "ready" || cfg.Limits.Used != 0 {
		t.Fatalf("配置：%+v %+v", cfg, cfg.Options)
	}

	b.get("/api/submissions/form-config?account_id=1&platform=pe&kind=other").wantError(http.StatusBadRequest, "invalid_input")
	b.get("/api/submissions/form-config?account_id=1&kind=new").wantError(http.StatusBadRequest, "invalid_input")
	b.get("/api/submissions/form-config?account_id=99&platform=pe&kind=new").wantError(http.StatusNotFound, "not_found")
	e.exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = 1`)
	b.get("/api/submissions/form-config?account_id=1&platform=pe&kind=new").wantError(http.StatusConflict, "account_inactive")
	viewer := e.makeUser("vw", userOpts{roles: []string{"viewer"}})
	e.loggedIn(viewer).get("/api/submissions/form-config?account_id=1&platform=pe&kind=new").wantError(http.StatusForbidden, "forbidden")
	if n := e.count(`SELECT COUNT(*) FROM submissions WHERE state = 'draft'`); n != 0 {
		t.Fatalf("读配置不该建草稿：%d", n)
	}
}

// 凭令牌做的事：审计的操作人是本人，另记 token_id；审计列表带出令牌的名字和前缀；网页做的 token_id 为空。整个上传（建会话、
// 一片片传、结束）都能用令牌做。
func TestTokenAuditAndUpload(t *testing.T) {
	e := newUploadsEnv(t)
	secret, id := e.issueToken(e.member, "AI 工具", iam.ScopeUploadsWrite)
	b := e.bearer(secret)
	v := e.create(b, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	f := e.uploadFile(b, v.ID, "package", "组件.mcpack", zipData(t), 7000)
	web := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	var tokenRows, webRows int
	e.conn.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE user_id = ? AND token_id = ?`, e.member.ID, id).Scan(&tokenRows)
	e.conn.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'uploads.submission_created' AND target = ? AND token_id IS NULL`,
		itoa(web.ID)).Scan(&webRows)
	if tokenRows < 2 || webRows != 1 || f.SubmissionRevision == 0 {
		t.Fatalf("审计：令牌 %d 行，网页 %d 行", tokenRows, webRows)
	}
	var page struct {
		Items []struct {
			Action      string  `json:"action"`
			Username    *string `json:"username"`
			Target      *string `json:"target"`
			TokenID     *int64  `json:"token_id"`
			TokenName   *string `json:"token_name"`
			TokenPrefix *string `json:"token_prefix"`
		} `json:"items"`
	}
	e.b.get("/api/admin/audit?exact_action=uploads.submission_created").wantStatus(http.StatusOK).decode(&page)
	if len(page.Items) != 2 {
		t.Fatalf("审计列表：%+v", page)
	}
	viaToken, viaWeb := page.Items[1], page.Items[0]
	if *viaToken.Target != itoa(v.ID) || *viaToken.Username != "walter" || viaToken.TokenID == nil || *viaToken.TokenID != id ||
		*viaToken.TokenName != "AI 工具" || *viaToken.TokenPrefix != secret[:18] {
		t.Fatalf("经令牌：%+v", viaToken)
	}
	if viaWeb.TokenID != nil || viaWeb.TokenName != nil || viaWeb.TokenPrefix != nil {
		t.Fatalf("网页：%+v", viaWeb)
	}
}
