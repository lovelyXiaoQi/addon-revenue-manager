package api

// 评审 r9 第一部分的复现，断言改成了应有的行为：删账号之后他凭令牌做过的事，审计里照样认得出是哪个令牌；两个全权管理员同时删
// 对方只成功一个；只剩一个启用的全权管理员时，删停用的全权账号照样可以。

import (
	"encoding/json"
	"net/http"
	"sync"
	"testing"

	"arris/internal/iam"
)

// 删账号连带删掉他的访问令牌（token_id 被外键置空），审计里存着的令牌名字和前缀还在：审计列表照样显示"经令牌 名称（前缀）"。
func TestTokenAttributionSurvivesUserDelete(t *testing.T) {
	e := newUploadsEnv(t)
	tok, tokID := e.issueToken(e.member, "AI 工具", iam.ScopeUploadsWrite)
	var v submissionView
	e.bearer(tok).post("/api/submissions", map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}).wantStatus(http.StatusOK).decode(&v)
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE token_id = ?`, tokID); n != 1 {
		t.Fatalf("删之前凭令牌的审计：%d", n)
	}
	e.b.reauth(e.boss)
	e.b.delete("/api/admin/users/" + itoa(e.member.ID)).wantStatus(http.StatusOK)
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE username = 'walter' AND token_id IS NULL AND token_name = 'AI 工具'
		AND token_prefix = ?`, tok[10:18]); n != 1 {
		t.Fatalf("删之后凭令牌的审计：%d", n)
	}
	var page struct {
		Items []struct {
			UserID      *int64  `json:"user_id"`
			Username    *string `json:"username"`
			Target      *string `json:"target"`
			TokenID     *int64  `json:"token_id"`
			TokenName   *string `json:"token_name"`
			TokenPrefix *string `json:"token_prefix"`
		} `json:"items"`
	}
	e.b.get("/api/admin/audit?exact_action=uploads.submission_created").wantStatus(http.StatusOK).decode(&page)
	if len(page.Items) != 1 {
		t.Fatalf("审计列表：%+v", page)
	}
	it := page.Items[0]
	if it.UserID != nil || *it.Username != "walter" || *it.Target != itoa(v.ID) || it.TokenID != nil || it.TokenName == nil ||
		*it.TokenName != "AI 工具" || *it.TokenPrefix != tok[:18] {
		t.Fatalf("经令牌：%+v", it)
	}
	// 删账号这一条带着他的编号（用户名之后可以给新账号用）。
	var d struct {
		UserID int64 `json:"user_id"`
	}
	if rows := e.auditOf("frank", "admin.user_deleted"); len(rows) != 1 || json.Unmarshal([]byte(rows[0].Detail), &d) != nil ||
		d.UserID != e.member.ID {
		t.Fatalf("删账号的审计：%+v", rows)
	}
}

// 两个拥有全部权限的管理员同时删对方：只有一个成功，至少留下一个。删账号的事务一个一个来，先提交的那个删掉了对方的账号
// （会话、角色跟着没了）；后到的那个被拒，按它和这次提交的先后有三种回答：
//   - 登录检查（requireLogin 里的 Authenticate）在提交之后：会话已经没了，401 not_authenticated「请先登录」；
//   - 登录检查在提交之前、进删账号的事务在提交之后：事务里的 liveActor 发现会话已经没了，401 not_authenticated
//     「登录已过期，请重新登录」；
//   - 提交正好落在登录检查当中：Authenticate 读会话、读账号、读权限是三次分开的读，不在同一个快照里，读账号时还在、读权限时
//     角色已经跟着删了，得到一个没有任何权限的操作人，路由上的 need("admin.users") 回 403 forbidden「没有权限执行此操作」。
//     这是已知、可以接受的行为：权限只会读少不会读多，被删的人只有这一个在途请求看到 403（之后的请求都是 401），敏感操作在
//     事务里还有 liveActor 再查一遍。
//
// 别的拒绝都不放过：没确认身份的 403 reauth_required、别的原因的 403 forbidden（如「不能管理权限比你多的账号」）等。
func TestMutualDeleteLeavesOne(t *testing.T) {
	for round := 0; round < 10; round++ {
		h := newHarness(t)
		a := h.makeUser("a", userOpts{roles: []string{"admin"}, totp: true})
		b := h.makeUser("b", userOpts{roles: []string{"admin"}, totp: true})
		ca, cb := h.loggedIn(a), h.loggedIn(b)
		ca.reauth(a)
		cb.reauth(b)
		var wg sync.WaitGroup
		res := make([]*response, 2)
		for i, pair := range []struct {
			c      *client
			target int64
		}{{ca, b.ID}, {cb, a.ID}} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				res[i] = pair.c.do(http.MethodDelete, "/api/admin/users/"+itoa(pair.target), nil)
			}()
		}
		wg.Wait()
		won := 0
		for _, r := range res {
			if r.status == http.StatusOK {
				won++
			} else if !lostMutualDelete(r) {
				t.Fatalf("第 %d 轮：输的一方回的是 %d %s", round, r.status, r.body)
			}
		}
		if n := h.count(`SELECT COUNT(*) FROM users`); won != 1 || n != 1 {
			t.Fatalf("第 %d 轮：成功 %d 个（%d %s；%d %s），剩 %d 个账号", round, won, res[0].status, res[0].body,
				res[1].status, res[1].body, n)
		}
	}
}

// lostMutualDelete 判断 r 是不是同时互删里输的一方该有的回答（三种先后见 TestMutualDeleteLeavesOne）。
func lostMutualDelete(r *response) bool {
	var e errBody
	if json.Unmarshal(r.body, &e) != nil {
		return false
	}
	switch r.status {
	case http.StatusUnauthorized:
		return e.Code == "not_authenticated" && (e.Detail == "请先登录" || e.Detail == "登录已过期，请重新登录")
	case http.StatusForbidden:
		return e.Code == "forbidden" && e.Detail == "没有权限执行此操作"
	}
	return false
}

// 只剩一个启用的全权管理员（自己）时，删停用的全权账号照样可以：停用的不算"拥有全部权限的启用账号"，删完还剩自己。
func TestDeleteInactiveFullAdmin(t *testing.T) {
	h := newHarness(t)
	a := h.makeUser("a", userOpts{roles: []string{"admin"}, totp: true})
	c := h.makeUser("c", userOpts{roles: []string{"admin"}, totp: true, inactive: true})
	ca := h.loggedIn(a)
	ca.reauth(a)
	ca.delete("/api/admin/users/" + itoa(c.ID)).wantStatus(http.StatusOK)
	if h.count(`SELECT COUNT(*) FROM users`) != 1 {
		t.Fatal("应只剩自己")
	}
}
