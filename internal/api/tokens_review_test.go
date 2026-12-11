package api

// 评审 r7 的复现（个人访问令牌），断言改成了应有的行为：白名单的各种写法、强制退出吊销令牌、令牌只看得到本人的提交、来访地址
// 相同时乱写的令牌挡不住好令牌、停用再启用令牌不复活、凭令牌拿到的 can 照着做不会撞墙、限次表的键数封顶。

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"arris/internal/auth"
	"arris/internal/iam"
	"arris/internal/submissions"
)

// 白名单的各种写法：HEAD 落在 GET 上照读请求放行；OPTIONS、尾斜杠、//、/./、..、%2e%2e、方法不对、取文件内容、文档、健康检查、
// 登录、退出、批准、管理接口、/api 本身一律 403 token_not_allowed；参数里带 %2F 的落在同一个模板上，由处理函数回 400；
// /API/... 不是接口路径。
func TestTokenWhitelistShapes(t *testing.T) {
	e := newUploadsEnv(t, withConfig(func(c *configT) { c.EnableDocs = true }))
	w, _ := e.issueToken(e.member, "写", iam.ScopeUploadsWrite)
	b := e.bearer(w)
	var v submissionView
	b.post("/api/submissions", map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}).wantStatus(http.StatusOK).decode(&v)
	id := itoa(v.ID)
	const denied = "token_not_allowed"
	for _, c := range []struct {
		method, path string
		status       int
		code         string
	}{
		{http.MethodHead, "/api/submissions", http.StatusOK, ""},
		{http.MethodGet, "/api/submissions?mine=true&x=" + strings.Repeat("a", 10), http.StatusOK, ""},
		{http.MethodGet, "/api/submissions/%" + fmt.Sprintf("%X", id[0]) + id[1:], http.StatusOK, ""}, // 编码过的编号：同一个模板
		{http.MethodGet, "/api/submissions/" + id + "%2Ffiles", http.StatusBadRequest, "invalid_input"},
		{http.MethodOptions, "/api/submissions", http.StatusForbidden, denied},
		{http.MethodGet, "/api/submissions/", http.StatusForbidden, denied},
		{http.MethodGet, "/api//submissions", http.StatusForbidden, denied},
		{http.MethodGet, "/api/./submissions", http.StatusForbidden, denied},
		{http.MethodGet, "/api/submissions/" + id + "/../" + id, http.StatusForbidden, denied},
		{http.MethodGet, "/api/submissions/%2e%2e/admin/users", http.StatusForbidden, denied},
		{http.MethodPut, "/api/submissions/" + id, http.StatusForbidden, denied},
		{http.MethodGet, "/api/submissions/" + id + "/files/1/content", http.StatusForbidden, denied},
		{http.MethodGet, "/api/openapi.json", http.StatusForbidden, denied},
		{http.MethodGet, "/api/health", http.StatusForbidden, denied},
		{http.MethodPost, "/api/auth/login", http.StatusForbidden, denied},
		{http.MethodPost, "/api/auth/logout", http.StatusForbidden, denied},
		{http.MethodPost, "/api/submissions/" + id + "/approve", http.StatusForbidden, denied},
		{http.MethodGet, "/api/admin/users", http.StatusForbidden, denied},
		{http.MethodGet, "/api", http.StatusForbidden, denied},
		{http.MethodGet, "/api/", http.StatusForbidden, denied},
		{http.MethodGet, "/API/submissions", http.StatusNotFound, ""},
	} {
		r := b.do(c.method, c.path, nil)
		if r.status != c.status || (c.code != "" && codeOf(r) != c.code) {
			t.Errorf("%s %s → %d %s，want %d %s", c.method, c.path, r.status, codeOf(r), c.status, c.code)
		}
	}
}

// 管理员"强制退出"某人：会话、令牌一起没了（吊销原因 forced_logout），个数写进同一条 admin.sessions_revoked。本人"退出其他
// 地方的登录"不吊销令牌。
func TestForceLogoutRevokesTokens(t *testing.T) {
	e := newUploadsEnv(t)
	tok, id := e.issueToken(e.member, "命令行", iam.ScopeUploadsWrite)
	e.b.reauth(e.boss)
	e.b.post("/api/admin/users/"+itoa(e.member.ID)+"/revoke-sessions", nil).wantStatus(http.StatusOK)
	e.m.get("/api/auth/me").wantError(http.StatusUnauthorized, "not_authenticated")
	e.bearer(tok).post("/api/submissions", map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}).
		wantError(http.StatusUnauthorized, "token_invalid")
	if r := e.revokeReason(id); r != iam.RevokeForcedLogout {
		t.Fatalf("吊销原因 %q", r)
	}
	rows := e.auditOf("frank", "admin.sessions_revoked")
	var detail map[string]int64
	if len(rows) != 1 || rows[0].Target != "walter" || json.Unmarshal([]byte(rows[0].Detail), &detail) != nil ||
		detail["tokens"] != 1 || detail["count"] != 1 {
		t.Fatalf("审计：%+v", rows)
	}
	if n := e.auditCount(iam.ActionTokensRevokedAll); n != 0 {
		t.Fatalf("不另写 auth.tokens_revoked_all：%d", n)
	}

	other, otherID := e.issueToken(e.member2, "命令行", iam.ScopeUploadsRead)
	e.loggedIn(e.member2) // 再开一个会话
	e.m2.post("/api/auth/sessions/revoke-others", nil).wantStatus(http.StatusOK)
	e.bearer(other).get("/api/submissions").wantStatus(http.StatusOK)
	if r := e.revokeReason(otherID); r != "" {
		t.Fatalf("退出其他会话吊销了令牌：%q", r)
	}
}

// 令牌只看得到、打得开本人的提交：审批人（admin 角色）的令牌也一样，别人的列表里没有、详情 404；自己的照常。
func TestTokenSeesOnlyOwnSubmissions(t *testing.T) {
	e := newUploadsEnv(t)
	var v submissionView
	e.m.post("/api/submissions", map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}).wantStatus(http.StatusOK).decode(&v)
	e.m.patch("/api/submissions/"+itoa(v.ID), map[string]any{"revision": v.Revision, "form": map[string]any{"item_name": "小明的新作品",
		"info": "<p>没公开的介绍</p>"}}).wantStatus(http.StatusOK)
	bossOwn := e.create(e.b, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	for _, scope := range []string{iam.ScopeUploadsRead, iam.ScopeUploadsWrite} {
		tok, _ := e.issueToken(e.boss, scope, scope)
		b := e.bearer(tok)
		list := b.get("/api/submissions").wantStatus(http.StatusOK)
		var page submissionPageView
		list.decode(&page)
		if len(page.Items) != 1 || page.Items[0].ID != bossOwn.ID || strings.Contains(string(list.body), "小明的新作品") {
			t.Fatalf("%s：列表 %s", scope, list.body)
		}
		r := b.get("/api/submissions/" + itoa(v.ID))
		r.wantError(http.StatusNotFound, "not_found")
		if strings.Contains(string(r.body), "没公开的介绍") {
			t.Fatal("别人的资料漏出来了")
		}
		b.get("/api/submissions?state=draft").wantStatus(http.StatusOK)
		b.get("/api/submissions/" + itoa(bossOwn.ID)).wantStatus(http.StatusOK)
	}
	// 网页的会话照旧看全部。
	var page submissionPageView
	e.b.get("/api/submissions").wantStatus(http.StatusOK).decode(&page)
	if len(page.Items) != 2 {
		t.Fatalf("审批人的网页会话：%+v", page.Items)
	}
	memberRead, _ := e.issueToken(e.member2, "只读", iam.ScopeUploadsRead)
	e.bearer(memberRead).get("/api/submissions/"+itoa(v.ID)).wantError(http.StatusNotFound, "not_found")
}

// 所有人经同一个来访地址进来时（中转只转 TCP），没有任何凭据的人乱发令牌挡不住别人的好令牌：好令牌一律放行；认错的过了 20 次
// 之后再认错 429，约 45 秒放一次。来访地址认不出来（受信代理没带来访地址）时不按地址挡、只记日志；IPv6 按 /64 合并计数。
func TestSharedAddressCannotLockOutGoodTokens(t *testing.T) {
	e := newUploadsEnv(t)
	good, _ := e.issueToken(e.member, "好的", iam.ScopeUploadsRead)
	via := func(tok, addr string, header ...string) *client {
		c := e.bearer(tok)
		c.remoteAddr = addr
		for i := 0; i+1 < len(header); i += 2 {
			c.header.Set(header[i], header[i+1])
		}
		return c
	}
	const relay = "203.0.113.9:443"
	for range 20 {
		junk, _ := auth.NewAccessToken()
		via(junk, relay).get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	}
	junk, _ := auth.NewAccessToken()
	via(junk, relay).get("/api/submissions").wantError(http.StatusTooManyRequests, "too_many_attempts")
	via(good, relay).get("/api/submissions").wantStatus(http.StatusOK)
	for range 3 {
		e.clock.Advance(46 * time.Second)
		junk, _ := auth.NewAccessToken()
		via(junk, relay).get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
		via(junk, relay).get("/api/submissions").wantError(http.StatusTooManyRequests, "too_many_attempts")
		via(good, relay).get("/api/submissions").wantStatus(http.StatusOK)
	}

	// 受信代理转来、没带来访地址：认不出是谁，不挡（只记日志）。
	for range 25 {
		junk, _ := auth.NewAccessToken()
		via(junk, "127.0.0.1:5000", "X-Forwarded-Proto", "https").get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	}
	if !strings.Contains(e.logs.String(), "token_fail_untracked=true") {
		t.Fatal("日志里应记下没按地址计数")
	}

	// IPv6：同一个 /64 里换地址也算一个。
	for i := range 20 {
		junk, _ := auth.NewAccessToken()
		via(junk, fmt.Sprintf("[2001:db8::%x]:1", i+1)).get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	}
	via("arris_pat_x", "[2001:db8::ffff]:1").get("/api/submissions").wantError(http.StatusTooManyRequests, "too_many_attempts")
	via("arris_pat_x", "[2001:db8:0:1::1]:1").get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	via(good, "[2001:db8::ffff]:1").get("/api/submissions").wantStatus(http.StatusOK)
}

// 停用再启用：令牌不复活（吊销原因 user_disabled）。
func TestDisableEnableKeepsTokensRevoked(t *testing.T) {
	e := newUploadsEnv(t)
	tok, id := e.issueToken(e.member, "命令行", iam.ScopeUploadsWrite)
	e.b.reauth(e.boss)
	e.b.patch("/api/admin/users/"+itoa(e.member.ID), map[string]any{"is_active": false}).wantStatus(http.StatusOK)
	e.b.patch("/api/admin/users/"+itoa(e.member.ID), map[string]any{"is_active": true}).wantStatus(http.StatusOK)
	e.bearer(tok).get("/api/submissions").wantError(http.StatusUnauthorized, "token_invalid")
	if r := e.revokeReason(id); r != iam.RevokeUserDisabled {
		t.Fatalf("吊销原因 %q", r)
	}
}

// 凭令牌拿到的 can 里为真的每一项，带同一个令牌去做都不会是 token_not_allowed；只读令牌全为假（照做也确实是 token_not_allowed）；
// 审批人的令牌看自己待审批的：能撤回、能撤销，批准、退回为假（网页的会话是真的）。列表里的 can 和详情一样。
func TestTokenCanIsHonest(t *testing.T) {
	e := newUploadsEnv(t)
	write, _ := e.issueToken(e.member, "写", iam.ScopeUploadsWrite)
	read, _ := e.issueToken(e.member, "读", iam.ScopeUploadsRead)
	bossW, _ := e.issueToken(e.boss, "写", iam.ScopeUploadsWrite)
	w, r, bw := e.bearer(write), e.bearer(read), e.bearer(bossW)
	draft := e.create(w, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	update := e.create(w, map[string]any{"kind": "update", "account_id": 1, "platform": "pe", "listing_id": e.listingID(e.comp, "pe")})
	pending := e.create(w, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	bossPending := e.create(bw, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	e.exec(`UPDATE submissions SET state = 'pending', content_digest = printf('%064d', 0), revision = revision + 1 WHERE id IN (?, ?)`,
		pending.ID, bossPending.ID)

	detail := func(c *client, id int64) submissionView {
		var v submissionView
		c.get(fmt.Sprintf("/api/submissions/%d", id)).wantStatus(http.StatusOK).decode(&v)
		return v
	}
	flags := func(c submissions.Can) map[string]bool {
		return map[string]bool{"refresh_base": c.RefreshBase, "edit": c.Edit, "submit": c.Submit, "withdraw": c.Withdraw,
			"approve": c.Approve, "return": c.Return, "cancel": c.Cancel}
	}
	act := func(c *client, v submissionView, what string) *response {
		path := fmt.Sprintf("/api/submissions/%d", v.ID)
		rev := map[string]any{"revision": v.Revision}
		switch what {
		case "refresh_base":
			return c.post(path+"/base/refresh", nil)
		case "edit":
			return c.patch(path, map[string]any{"revision": v.Revision, "form": map[string]any{}})
		case "return":
			return c.post(path+"/return", map[string]any{"revision": v.Revision, "note": "改一下"})
		case "cancel":
			note := ""
			if v.Can.CancelNeedsNote {
				note = "不要了"
			}
			return c.post(path+"/cancel", map[string]any{"revision": v.Revision, "note": note})
		}
		return c.post(path+"/"+what, rev)
	}
	order := []string{"refresh_base", "edit", "submit", "withdraw", "approve", "return", "cancel"}

	// 只读令牌：全为假，照做也确实是 token_not_allowed。
	for _, id := range []int64{draft.ID, update.ID, pending.ID} {
		v := detail(r, id)
		if v.Can != (submissions.Can{}) {
			t.Fatalf("只读令牌的 can：%+v", v.Can)
		}
		act(r, v, "edit").wantError(http.StatusForbidden, "token_not_allowed")
	}
	var page submissionPageView
	r.get("/api/submissions").wantStatus(http.StatusOK).decode(&page)
	for _, it := range page.Items {
		if it.Can != (submissions.Can{}) {
			t.Fatalf("只读令牌列表里的 can：%+v", it.Can)
		}
	}

	// 审批人的令牌看自己待审批的：批准、退回为假（网页上为真）。
	bv := detail(bw, bossPending.ID)
	if bv.Can.Approve || bv.Can.Return || !bv.Can.Withdraw || !bv.Can.Cancel || bv.Can.CancelNeedsNote {
		t.Fatalf("审批人令牌的 can：%+v", bv.Can)
	}
	if web := detail(e.b, bossPending.ID); !web.Can.Approve || !web.Can.Return {
		t.Fatalf("审批人网页的 can：%+v", web.Can)
	}

	// 写令牌：为真的每一项照做都不会撞上 token_not_allowed（业务上的 409、422 不算）。
	tried := map[string]bool{}
	for _, c := range []struct {
		client *client
		id     int64
	}{{w, draft.ID}, {w, update.ID}, {w, pending.ID}, {bw, bossPending.ID}} {
		listed := map[int64]submissions.Can{}
		var page submissionPageView
		c.client.get("/api/submissions").wantStatus(http.StatusOK).decode(&page)
		for _, it := range page.Items {
			listed[it.ID] = it.Can
		}
		if v := detail(c.client, c.id); listed[c.id] != v.Can {
			t.Fatalf("列表和详情的 can 不一样：%+v / %+v", listed[c.id], v.Can)
		}
		for _, what := range order {
			v := detail(c.client, c.id)
			if !flags(v.Can)[what] {
				continue
			}
			tried[what] = true
			if res := act(c.client, v, what); codeOf(res) == "token_not_allowed" || res.status == http.StatusUnauthorized {
				t.Errorf("can.%s 为真，做起来却是 %d %s", what, res.status, res.body)
			}
		}
	}
	for _, what := range []string{"refresh_base", "edit", "submit", "withdraw", "cancel"} {
		if !tried[what] {
			t.Errorf("没试到 can.%s", what)
		}
	}
}

// 限次表的键数封顶：超了丢最久没动的；动过的挪到前面；闲置够久的整批丢掉。
func TestKeyLimiterKeepsAtMostMaxKeys(t *testing.T) {
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	l := newKeyLimiter[string](clock.Now, bucketSpec{burst: 1, refill: 0.001}, 3)
	for _, k := range []string{"a", "b", "c"} {
		if ok, _ := l.take(k); !ok {
			t.Fatalf("%s 第一次应放行", k)
		}
	}
	if ok, _ := l.take("a"); ok {
		t.Fatal("a 的桶空了")
	}
	if ok, _ := l.take("d"); !ok || l.size() != 3 { // 挤掉最久没动的 b（a 刚动过）
		t.Fatalf("d：%d", l.size())
	}
	if ok, _ := l.take("a"); ok {
		t.Fatal("a 还在、桶还空着")
	}
	if ok, _ := l.take("b"); !ok {
		t.Fatal("b 被丢过，重新开始")
	}
	if l.size() != 3 {
		t.Fatalf("键数 %d", l.size())
	}
	clock.Advance(time.Hour)
	l.take("e")
	if l.size() != 1 {
		t.Fatalf("闲置的应整批丢掉：%d", l.size())
	}
}
