package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

// 成员的 JSON 与 web/src/types/members.ts 的 Member 一致：恰好这四个字段。
func wantMemberShape(t *testing.T, raw json.RawMessage) {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "name", "is_active", "payout_cycle_days"} {
		if _, ok := m[k]; !ok {
			t.Fatalf("成员缺少 %s：%s", k, raw)
		}
	}
	if len(m) != 4 {
		t.Fatalf("成员的字段：%s", raw)
	}
}

func TestMemberEndpoints(t *testing.T) {
	e := newAdminEnv(t)

	// 列表：全部成员，按 id。
	var raw []json.RawMessage
	e.c.get("/api/members").wantStatus(http.StatusOK).decode(&raw)
	if len(raw) != 3 {
		t.Fatalf("成员列表：%s", raw)
	}
	// 管理员（有 admin.users）另有绑定到这位成员的平台账号。
	var first map[string]json.RawMessage
	_ = json.Unmarshal(raw[0], &first)
	if string(first["accounts"]) != `[{"id":1,"username":"frank","display_name":"frank","is_active":true}]` {
		t.Fatalf("绑定的平台账号：%s", raw[0])
	}
	// 有 members.manage 的人另有 can_delete、delete_blockers（见 members_delete_test.go）。
	if string(first["can_delete"]) != "true" || string(first["delete_blockers"]) != "[]" {
		t.Fatalf("删除用的字段：%s", raw[0])
	}
	delete(first, "accounts")
	delete(first, "can_delete")
	delete(first, "delete_blockers")
	wantMemberShape(t, mustRaw(first))
	var list []memberView
	e.c.get("/api/members").decode(&list)
	if list[0].ID != memberFrank || list[1].Name != "小明" || !list[2].IsActive || list[0].PayoutCycleDays != nil {
		t.Fatalf("成员列表：%+v", list)
	}

	// 新建：不传打款周期默认 15 天，传 null 是不提醒。
	var created memberView
	e.c.post("/api/members", map[string]any{"name": " 新人 "}).wantStatus(http.StatusOK).decode(&created)
	if created.Name != "新人" || !created.IsActive || created.PayoutCycleDays == nil || *created.PayoutCycleDays != 15 {
		t.Fatalf("新建：%+v", created)
	}
	e.wantAudit(e.admin, "members.created", "新人", `{"name":"新人","payout_cycle_days":15}`)
	var noReminder memberView
	e.c.post("/api/members", map[string]any{"name": "外援", "payout_cycle_days": nil}).wantStatus(http.StatusOK).decode(&noReminder)
	if noReminder.PayoutCycleDays != nil {
		t.Fatalf("传 null 应不提醒：%+v", noReminder)
	}
	e.wantAudit(e.admin, "members.created", "外援", `{"name":"外援","payout_cycle_days":null}`)

	// 修改：只改带了的字段；审计的对象是改名前的名字。
	path := "/api/members/" + itoa(created.ID)
	var updated memberView
	e.c.patch(path, map[string]any{"payout_cycle_days": 30}).wantStatus(http.StatusOK).decode(&updated)
	if updated.Name != "新人" || *updated.PayoutCycleDays != 30 || !updated.IsActive {
		t.Fatalf("只改周期：%+v", updated)
	}
	e.c.patch(path, map[string]any{"name": "老人", "is_active": false, "payout_cycle_days": nil}).wantStatus(http.StatusOK).decode(&updated)
	if updated.Name != "老人" || updated.IsActive || updated.PayoutCycleDays != nil {
		t.Fatalf("改名、停用、不提醒：%+v", updated)
	}
	e.wantAudit(e.admin, "members.updated", "新人", `{"is_active":false,"name":"老人","payout_cycle_days":null}`)
	// name、is_active 传 null 当没传：什么都没改，不记审计。
	e.c.patch(path, map[string]any{"name": nil, "is_active": nil}).wantStatus(http.StatusOK).decode(&updated)
	if updated.Name != "老人" || updated.IsActive {
		t.Fatalf("null 应当没传：%+v", updated)
	}
	// 提交的和现在的完全一样：照常回答，不记审计。
	var same memberView
	e.c.patch(path, map[string]any{"name": " 老人 ", "is_active": false, "payout_cycle_days": nil}).wantStatus(http.StatusOK).decode(&same)
	if same != updated {
		t.Fatalf("没变的修改照常回答：%+v", same)
	}
	if n := len(e.auditOf("frank", "members.updated")); n != 2 {
		t.Fatalf("每次真的改了东西的修改各记一行：%d", n)
	}
	// 带了的字段里有一个变了：照旧记这次提交了的全部字段。
	e.c.patch(path, map[string]any{"name": "老人", "payout_cycle_days": 7}).wantStatus(http.StatusOK)
	e.wantAudit(e.admin, "members.updated", "老人", `{"name":"老人","payout_cycle_days":7}`)
}

func TestMemberErrorsComeBackUnchanged(t *testing.T) {
	e := newAdminEnv(t)
	for _, tc := range []struct {
		method, path string
		body         any
		status       int
		code         string
	}{
		{"POST", "/api/members", map[string]any{"name": "小明"}, 400, "member_exists"},
		{"POST", "/api/members", map[string]any{"name": "   "}, 400, "bad_name"},
		{"POST", "/api/members", map[string]any{"name": strings.Repeat("长", 65)}, 400, "bad_name"},
		{"POST", "/api/members", map[string]any{"name": "甲", "payout_cycle_days": 0}, 400, "bad_cycle"},
		{"POST", "/api/members", map[string]any{"name": "甲", "payout_cycle_days": 366}, 400, "bad_cycle"},
		{"PATCH", "/api/members/2", map[string]any{"name": "Frank"}, 400, "member_exists"},
		{"PATCH", "/api/members/2", map[string]any{"payout_cycle_days": -1}, 400, "bad_cycle"},
		{"PATCH", "/api/members/999", map[string]any{"name": "甲"}, 404, "not_found"},
		// 以下是 HTTP 层的校验。
		{"POST", "/api/members", map[string]any{}, 400, "invalid_input"},
		{"POST", "/api/members", map[string]any{"name": "甲", "payout_cycle_days": "15"}, 400, "invalid_input"},
		{"POST", "/api/members", map[string]any{"name": "甲", "is_admin": true}, 400, "invalid_input"},
		{"PATCH", "/api/members/abc", map[string]any{"name": "甲"}, 400, "invalid_input"},
		{"PATCH", "/api/members/2", map[string]any{"is_active": "no"}, 400, "invalid_input"},
	} {
		r := e.c.do(tc.method, tc.path, tc.body)
		if r.status != tc.status {
			t.Fatalf("%s %s %v：%d %s", tc.method, tc.path, tc.body, r.status, r.body)
		}
		errBody := r.wantError(tc.status, tc.code)
		if tc.code == "not_found" && errBody.Detail != "成员不存在" {
			t.Fatalf("文案：%s", errBody.Detail)
		}
	}
	// 失败的写操作没有留下审计行，也没有改动数据。
	if n := e.auditCount("members.created") + e.auditCount("members.updated"); n != 0 {
		t.Fatalf("失败的写操作不该留下审计：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM members`); n != 3 {
		t.Fatalf("成员数：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM members WHERE id = 2 AND name = '小明' AND payout_cycle_days IS NULL`); n != 1 {
		t.Fatal("小明不该被改动")
	}
}

func TestMemberPermissions(t *testing.T) {
	h := newHarness(t)
	// 只读：能看不能改。
	viewer := h.loggedIn(h.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	viewer.get("/api/members").wantStatus(http.StatusOK)
	viewer.post("/api/members", map[string]any{"name": "甲"}).wantError(http.StatusForbidden, "forbidden")
	viewer.patch("/api/members/1", map[string]any{"name": "甲"}).wantError(http.StatusForbidden, "forbidden")
	// 成员角色只看自己的账，没有成员列表。
	member := h.loggedIn(h.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter}))
	member.get("/api/members").wantError(http.StatusForbidden, "forbidden")
	// 只有 members.manage 的（特权节点，要两步验证）能改。
	h.makeRole("hr", "members.manage")
	hr := h.makeUser("hr", userOpts{roles: []string{"hr"}, totp: true})
	h.loggedIn(hr).post("/api/members", map[string]any{"name": "甲"}).wantStatus(http.StatusOK)
	h.wantAudit(hr, "members.created", "甲", `{"name":"甲","payout_cycle_days":15}`)
}

// 成员名单还给打款表单、分成比例编辑、给组件选负责人、绑定账号用：members.view、payments.manage、items.manage、
// admin.users 任一即可读；只有其中一个的也只能读，不能改。
func TestMemberListIsOpenToThoseWhoPickMembers(t *testing.T) {
	h := newHarness(t)
	for _, node := range []string{"members.view", "payments.manage", "items.manage", "admin.users"} {
		h.makeRole("only-"+node, node)
		c := h.loggedIn(h.makeUser("u-"+strings.ReplaceAll(node, ".", "-"), userOpts{roles: []string{"only-" + node}, totp: true}))
		var list []memberView
		c.get("/api/members").wantStatus(http.StatusOK).decode(&list)
		if len(list) != 3 {
			t.Fatalf("%s：%+v", node, list)
		}
		c.post("/api/members", map[string]any{"name": "甲"}).wantError(http.StatusForbidden, "forbidden")
	}
	// 别的权限（例如只看流水、只管拉取）不行。
	h.makeRole("syncer", "sync.manage", "income.view.all")
	h.loggedIn(h.makeUser("syncer", userOpts{roles: []string{"syncer"}, totp: true})).get("/api/members").
		wantError(http.StatusForbidden, "forbidden")
}
