package api

import (
	"context"
	"net/http"
	"strings"
	"testing"

	"arris/internal/netease"
	"arris/internal/reviews"
)

// b139（r27 R27-1）的探针：只有 admin.users + items.view 的账号（没有 works.operate、没有 .own 节点）看不到审核意见原文；
// 给自己绑组件负责人那位成员要是成了，GET /api/works/{id}/review 就能看到。现在绑不上（403，文案列出组件负责人），self_member
// 不是 any；绑到名下没有负责组件的成员可以；新建账号、改别人的账号绑那位同样 403；有 works.operate 的可以。
func TestOwnerBindingProbe(t *testing.T) {
	h := newHarness(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO members (id, name, created_at, updated_at) VALUES (71, '负责人', 0, 0), (72, '别人', 0, 0)`)
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (91, '账号 9', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, owner_member_id, created_at, updated_at)
		VALUES (81, 91, '4600000000000000081', '齿轮工坊', 71, 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, apply_review_time, first_seen_at, last_seen_at)
		VALUES (82, 81, 91, 'pe', '4600000000000000081', 'reject', '2026-12-08T18:12:47.203000+00:00', 0, 0)`)
	if err := reviews.Record(context.Background(), h.conn, reviews.Observation{ListingID: 82, Status: "reject",
		ApplyReviewTime: "2026-12-08T18:12:47.203000+00:00", Notes: []netease.ReviewNote{{HTML: "<p>图标不清晰</p>"}},
		Source: reviews.SourceNotify, Now: 100}); err != nil {
		t.Fatal(err)
	}
	h.makeRole("probe", "admin.users", "items.view")
	probe := h.makeUser("probe", userOpts{roles: []string{"probe"}, totp: true})
	c := h.loggedIn(probe)
	c.reauth(probe)
	self := "/api/admin/users/" + itoa(probe.ID)
	hidden := func() {
		t.Helper()
		r := c.get("/api/works/82/review").wantStatus(http.StatusOK)
		if !strings.Contains(string(r.body), `"feedback_hidden":true`) || strings.Contains(string(r.body), "图标") {
			t.Fatalf("应看不到原文：%s", r.body)
		}
	}
	flag := func(cl *client, id int64) string {
		t.Helper()
		var list []struct {
			ID         int64   `json:"id"`
			SelfMember *string `json:"self_member"`
		}
		cl.get("/api/admin/users").wantStatus(http.StatusOK).decode(&list)
		for _, v := range list {
			if v.ID == id && v.SelfMember != nil {
				return *v.SelfMember
			}
		}
		t.Fatalf("自己那一行没有 self_member：%+v", list)
		return ""
	}

	hidden()
	if f := flag(c, probe.ID); f != "unbind_only" {
		t.Fatalf("self_member = %s", f)
	}
	eb := c.patch(self, map[string]any{"member_id": 71}).wantError(http.StatusForbidden, "forbidden")
	if eb.Detail != "不能把自己绑定到这位成员（会多看到这位成员的数据）：组件负责人（看审核意见，需要 works.operate）" {
		t.Fatalf("文案：%s", eb.Detail)
	}
	hidden()
	c.patch(self, map[string]any{"member_id": 72}).wantStatus(http.StatusOK)
	hidden()

	const grant = "不能授予你自己没有的权限：组件负责人（看审核意见，需要 works.operate）"
	eb = c.post("/api/admin/users", map[string]any{"username": "alt", "display_name": "Alt", "member_id": 71}).
		wantError(http.StatusForbidden, "forbidden")
	if eb.Detail != grant {
		t.Fatalf("新建：%s", eb.Detail)
	}
	other := h.makeUser("other", userOpts{})
	eb = c.patch("/api/admin/users/"+itoa(other.ID), map[string]any{"member_id": 71}).wantError(http.StatusForbidden, "forbidden")
	if eb.Detail != grant {
		t.Fatalf("改别人：%s", eb.Detail)
	}

	// 有 works.operate 的：本来就看得到原文，绑谁都可以。
	h.makeRole("probe-op", "admin.users", "items.view", "works.operate")
	op := h.makeUser("probeop", userOpts{roles: []string{"probe-op"}, totp: true})
	co := h.loggedIn(op)
	co.reauth(op)
	if f := flag(co, op.ID); f != "any" {
		t.Fatalf("有 works.operate：%s", f)
	}
	co.patch("/api/admin/users/"+itoa(op.ID), map[string]any{"member_id": 71}).wantStatus(http.StatusOK)
	co.post("/api/admin/users", map[string]any{"username": "alt", "display_name": "Alt", "member_id": 71}).wantStatus(http.StatusOK)
}
