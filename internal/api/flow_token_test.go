package api

// b121：命令行 / MCP 查流水。个人访问令牌带 income.read（查询流水）能打按天、按组件的两个只读接口，看到的组件和本人用会话看到的
// 一致（只有 income.view.own 的成员只看与自己有关的）；不带这个范围的令牌、只带它的令牌打别的接口一律 403 token_not_allowed；本人
// 此刻失去 income.view.* 之后 403 forbidden。b124：令牌身份按组件的回答里 sync.last_error（拉取出错的原文）置空，只留代号；会话照旧。

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	"arris/internal/iam"
)

func TestFlowViaIncomeToken(t *testing.T) {
	h := newHarness(t)
	acc := h.addAccount("账号 1", 0)
	mine := h.addComponent(acc, "4600000000000000001", "齿轮工坊", "pe", "pc")
	other := h.addComponent(acc, "4600000000000000002", "别人的", "pe")
	h.setOwner(mine, memberWalter)
	h.addFlow(mine, "pe", "2027-01-10", 3, 900, 300)
	h.addFlow(mine, "pc", "2027-01-11", 1, 200, 0)
	h.addFlow(other, "pe", "2027-01-11", 5, 5000, 0)
	member := h.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter})
	incomeTok, incomeID := h.issueToken(member, "查流水", iam.ScopeIncomeRead)
	uploadTok, _ := h.issueToken(member, "上传", iam.ScopeUploadsWrite)
	tok, session := h.bearer(incomeTok), h.loggedIn(member)
	const q = "?from=2027-01-09&to=2027-01-12"

	// 按天：令牌和会话看到的一样（只有自己负责的那件）。
	var viaToken, viaSession []dayPointView
	tok.get("/api/flow/daily" + q).wantStatus(http.StatusOK).decode(&viaToken)
	session.get("/api/flow/daily" + q).wantStatus(http.StatusOK).decode(&viaSession)
	var net, orders int64
	for _, d := range viaToken {
		net, orders = net+d.NetDiamonds, orders+d.OrderCount
	}
	if len(viaToken) != 4 || net != 800 || orders != 4 || !slices.Equal(viaToken, viaSession) {
		t.Fatalf("按天：令牌 %+v，会话 %+v", viaToken, viaSession)
	}
	// 按组件：组件集合一样；除 sync.last_error 外和会话的回答逐字相同（令牌没有多看到别的）。手机版上次拉取出过错（b124）：
	// 会话看得到原文，令牌的回答里原文是空的、只留代号。
	const rawErr = "网易出错：示例说明（拉取第 3 页时）"
	h.exec(`INSERT INTO sync_state (listing_id, last_attempt_at, last_error, last_error_code, failures) VALUES (?, 1, ?, 'netease_error', 2)
		ON CONFLICT (listing_id) DO UPDATE SET last_attempt_at = 1, last_error = excluded.last_error, last_error_code = 'netease_error', failures = 2`,
		h.listingID(mine, "pe"), rawErr)
	rt := tok.get("/api/flow/components" + q).wantStatus(http.StatusOK)
	rs := session.get("/api/flow/components" + q).wantStatus(http.StatusOK)
	var comps, sessComps []componentFlowView
	rt.decode(&comps)
	rs.decode(&sessComps)
	if len(comps) != 1 || comps[0].ComponentID != mine || comps[0].Totals.NetDiamonds != 800 || len(sessComps) != 1 {
		t.Fatalf("按组件：%s；会话 %s", rt.body, rs.body)
	}
	pe := func(c componentFlowView) *syncStateView {
		for _, p := range c.Platforms {
			if p.Platform == "pe" {
				return p.Sync
			}
		}
		t.Fatalf("没有手机版：%+v", c)
		return nil
	}
	if st := pe(comps[0]); st == nil || st.LastError != "" || st.LastErrorCode != "netease_error" || st.Failures != 2 || strings.Contains(string(rt.body), rawErr) {
		t.Fatalf("令牌：拉取出错的原文要置空、代号留着：%s", rt.body)
	}
	if st := pe(sessComps[0]); st == nil || st.LastError != rawErr || st.LastErrorCode != "netease_error" {
		t.Fatalf("会话：原文照旧：%s", rs.body)
	}
	pe(sessComps[0]).LastError = ""
	if a, b := mustJSON(comps), mustJSON(sessComps); a != b {
		t.Fatalf("除 sync.last_error 外应相同：令牌 %s；会话 %s", a, b)
	}
	var raw []map[string]json.RawMessage
	rt.decode(&raw)
	for k := range raw[0] {
		if !slices.Contains([]string{"component_id", "name", "item_id", "account_id", "account_label", "platforms", "totals", "has_shares"}, k) {
			t.Fatalf("多出来的字段 %s", k)
		}
	}

	// 不带这个范围的令牌（上传的）查不了流水；只带它的令牌打不了提交、导出、结算期、预估、拉取。
	for _, path := range []string{"/api/flow/daily" + q, "/api/flow/components" + q} {
		h.bearer(uploadTok).get(path).wantError(http.StatusForbidden, "token_not_allowed")
	}
	for _, r := range []struct{ method, path string }{
		{http.MethodGet, "/api/submissions"}, {http.MethodPost, "/api/submissions"}, {http.MethodGet, "/api/flow/export" + q},
		{http.MethodGet, "/api/periods"}, {http.MethodGet, "/api/estimate"}, {http.MethodGet, "/api/balances"},
		{http.MethodGet, "/api/sync/states"}, {http.MethodPost, "/api/sync/run"}, {http.MethodPost, "/api/components/1/sync"},
		{http.MethodGet, "/api/statements"},
	} {
		tok.do(r.method, r.path, "{}").wantError(http.StatusForbidden, "token_not_allowed")
	}
	if h.revokeReason(incomeID) != "" {
		t.Fatal("令牌不该被吊销")
	}

	// 本人此刻失去 income.view.*：令牌还认得出，但查不了（403 forbidden，不是 token_not_allowed）。
	h.exec(`DELETE FROM user_roles WHERE user_id = ?`, member.ID)
	h.exec(`INSERT INTO user_permissions (user_id, node) VALUES (?, 'uploads.submit')`, member.ID)
	tok.get("/api/flow/daily"+q).wantError(http.StatusForbidden, "forbidden")
}

// b121：有 income.view.all 的人凭令牌看全部组件（同会话）。
func TestFlowViaIncomeTokenAll(t *testing.T) {
	h := newHarness(t)
	acc := h.addAccount("账号 1", 0)
	a := h.addComponent(acc, "4600000000000000001", "齿轮工坊", "pe")
	b := h.addComponent(acc, "4600000000000000002", "旅行背包", "pe")
	h.addFlow(a, "pe", "2027-01-10", 1, 100, 0)
	h.addFlow(b, "pe", "2027-01-10", 2, 600, 0)
	boss := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	secret, _ := h.issueToken(boss, "查流水", iam.ScopeIncomeRead)
	var comps []componentFlowView
	h.bearer(secret).get("/api/flow/components?from=2027-01-10&to=2027-01-10").wantStatus(http.StatusOK).decode(&comps)
	if len(comps) != 2 || comps[0].ComponentID != b || comps[1].ComponentID != a {
		t.Fatalf("全部组件、按净钻石：%+v", comps)
	}
}
