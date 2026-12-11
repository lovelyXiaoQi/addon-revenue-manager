package api

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"arris/internal/iam"
	"arris/internal/netease"
	"arris/internal/reviews"
)

// reviewFeedback 是假的审核反馈（works.FeedbackReader）。
type reviewFeedback struct{ notes []netease.ReviewNote }

func (f *reviewFeedback) ReviewFeedback(context.Context, int64, string, string) ([]netease.ReviewNote, error) {
	return f.notes, nil
}

// b106：GET /api/works/{listing_id}/review 只查库——works.operate、组件的负责人看得到意见原文；只有 items.view 的看到"有审核意见、
// 无权查看原文"；都没有的 403；令牌打不了。刷新要 works.operate（不要身份确认），每件每分钟最多 2 次。
func TestWorkReviewRoutes(t *testing.T) {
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
		ApplyReviewTime: "2026-12-08T18:12:47.203000+00:00", Notes: []netease.ReviewNote{{HTML: "<p>图标不清晰</p>", PackErrorCode: 41}},
		Source: reviews.SourceNotify, Now: 100}); err != nil {
		t.Fatal(err)
	}
	h.makeRole("operator", "works.operate")
	h.makeRole("viewer-items", "items.view")
	op := h.makeUser("op", userOpts{roles: []string{"operator"}, totp: true})
	owner := h.makeUser("owner", userOpts{member: 71, totp: true})
	other := h.makeUser("other", userOpts{member: 72, totp: true})
	viewer := h.makeUser("viewer", userOpts{roles: []string{"viewer-items"}, totp: true})
	const path = "/api/works/82/review"
	var v reviews.View
	h.loggedIn(op).get(path).wantStatus(http.StatusOK).decode(&v)
	if v.Latest == nil || v.Latest.Feedback == nil || *v.Latest.Feedback != "图标不清晰" || !v.CanViewFeedback || v.StatusLabel == "" {
		t.Fatalf("works.operate：%+v", v)
	}
	v = reviews.View{}
	h.loggedIn(owner).get(path).wantStatus(http.StatusOK).decode(&v)
	if v.Latest == nil || v.Latest.Feedback == nil || !v.CanViewFeedback {
		t.Fatalf("负责人：%+v", v)
	}
	var raw map[string]json.RawMessage
	r := h.loggedIn(viewer).get(path).wantStatus(http.StatusOK)
	r.decode(&raw)
	if !strings.Contains(string(raw["latest"]), `"feedback":null`) || !strings.Contains(string(raw["latest"]), `"feedback_hidden":true`) ||
		strings.Contains(string(r.body), "图标") {
		t.Fatalf("只有 items.view：%s", r.body)
	}
	h.loggedIn(other).get(path).wantError(http.StatusForbidden, "forbidden")
	h.loggedIn(op).get("/api/works/999/review").wantError(http.StatusNotFound, "not_found")
	h.loggedIn(viewer).get("/api/works/999/review").wantError(http.StatusNotFound, "not_found")
	// r20 R2：绑定了成员、没有查看权限的：不存在和不是负责人一样回 403。
	h.loggedIn(other).get("/api/works/999/review").wantError(http.StatusForbidden, "forbidden")
	h.loggedIn(owner).get("/api/works/999/review").wantError(http.StatusForbidden, "forbidden")
	secret, _ := h.issueToken(op, "命令行", iam.ScopeUploadsWrite)
	h.bearer(secret).get(path).wantError(http.StatusForbidden, "token_not_allowed")

	// 刷新：works.operate、不要身份确认；读网易（假的），存进历史；每件每分钟 2 次。
	h.loggedIn(viewer).post(path+"/refresh", map[string]any{}).wantError(http.StatusForbidden, "forbidden")
	h.srv.deps.Works.Writer = &b102Writer{itemID: "4600000000000000081", status: "reject"}
	h.srv.deps.Works.Feedback = &reviewFeedback{notes: []netease.ReviewNote{{Text: "请修改后重新提交", OpTime: time.Unix(1_800_000_000, 0), OpTimeOK: true}}}
	oc := h.loggedIn(op)
	for i := range 2 {
		v = reviews.View{}
		oc.post(path+"/refresh", map[string]any{}).wantStatus(http.StatusOK).decode(&v)
		if v.Latest == nil || v.Latest.Source != reviews.SourceRefresh || v.FetchOutcome != reviews.OutcomeOK {
			t.Fatalf("第 %d 次刷新：%+v", i+1, v)
		}
	}
	oc.post(path+"/refresh", map[string]any{}).wantError(http.StatusTooManyRequests, "review_refresh_too_often")
}
