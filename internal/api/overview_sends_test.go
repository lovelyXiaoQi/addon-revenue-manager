package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"
)

// b97：发往网易、作品操作里停下来等人的几类进总览的待处理。works.operate 看全部；没有它的提交人、审批人只看到自己提交的、自己批准
// 的"已批准没发"；别人什么都看不到。每类一条：count、since、urgent、entries（字段齐全）。
func TestTodosSendsAndWorks(t *testing.T) {
	h := newHarness(t)
	h.makeRole("operator", "works.operate")
	h.makeRole("submitter", "uploads.submit")
	h.makeRole("reviewer", "uploads.review")
	opUser := h.makeUser("op", userOpts{roles: []string{"operator"}, totp: true})
	op := h.loggedIn(opUser)
	sub := h.makeUser("sub", userOpts{roles: []string{"submitter"}, totp: true})
	other := h.makeUser("other", userOpts{roles: []string{"submitter"}, totp: true})
	rev := h.makeUser("rev", userOpts{roles: []string{"reviewer"}, totp: true})
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	now := h.clock.Now()
	ago := func(d time.Duration) int64 { return now.Add(-d).Unix() }
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (91, '账号 9', 0, 0)`)
	newSub := func(id int64, state string, by, reviewer, updated int64) {
		t.Helper()
		exec(`INSERT INTO submissions (id, kind, account_id, platform, title, form, initial_form_digest, state, created_by, reviewed_by,
			created_at, updated_at) VALUES (?, 'new', 91, 'pe', ?, '{}', ?, ?, ?, ?, 0, ?)`, id, "作品"+string(rune('0'+id)),
			strings.Repeat("0", 64), state, by, reviewer, updated)
	}
	newSub(1, "approved", sub.ID, rev.ID, ago(25*time.Hour))
	newSub(2, "approved", other.ID, opUser.ID, ago(26*time.Hour))
	newSub(3, "unknown", sub.ID, rev.ID, ago(time.Hour))
	exec(`INSERT INTO submission_sends (submission_id, started_at, updated_at, result, error_code) VALUES (3, 0, 0, 'unknown', 'netease_unknown')`)
	exec(`INSERT INTO uncertain_creates (account_id, item_name, items_before, uncertain_at, marks, created_at)
		VALUES (91, '新建', '[]', ?, '{}', 0), (91, '又一件', '[]', ?, '{}', 0)`, ago(2*time.Hour), ago(time.Hour))

	r := op.get("/api/overview/todos").wantStatus(http.StatusOK)
	var raw []json.RawMessage
	r.decode(&raw)
	var todos []todoView
	r.decode(&todos)
	if kindsOf(todos) != "send_unknown uncertain_creates send_approved_idle" {
		t.Fatalf("works.operate：%s", r.body)
	}
	unknown, creates, idle := todos[0], todos[1], todos[2]
	if unknown.Count != 1 || !unknown.Urgent || unknown.Since != ago(time.Hour) || len(unknown.Entries) != 1 ||
		*unknown.Entries[0].SubmissionID != 3 || unknown.Entries[0].Code != "netease_unknown" || unknown.Entries[0].AccountLabel != "账号 9" {
		t.Fatalf("结果不明：%+v", unknown)
	}
	wantKeys(t, "send_unknown", raw[0], "kind", "count", "since", "urgent", "entries")
	var entries []json.RawMessage
	_ = json.Unmarshal(jsonField(t, raw[0], "entries"), &entries)
	wantKeys(t, "entry", entries[0], "submission_id", "submission_kind", "operation_id", "op_kind", "listing_id", "component_id",
		"component_name", "account_id", "account_label", "title", "platform", "at", "urgent", "code", "fields", "valid_until", "count",
		"master_name", "master_not_attached", "uncertain_create_ids", "related_changed_version_only",
		"promotion_id", "item_id", "start_time", "release_at", "application_id")
	if !strings.Contains(string(entries[0]), `"fields":[]`) || !strings.Contains(string(entries[0]), `"listing_id":null`) {
		t.Fatalf("空的字段：%s", entries[0])
	}
	if creates.Count != 2 || !creates.Urgent || creates.Since != ago(2*time.Hour) || creates.Entries[0].Count != 2 ||
		creates.Entries[0].SubmissionID != nil || len(creates.Entries[0].UncertainCreateIDs) != 2 {
		t.Fatalf("未了结的新建：%+v", creates)
	}
	if idle.Count != 2 || idle.Urgent || idle.Since != ago(26*time.Hour) {
		t.Fatalf("已批准没发：%+v", idle)
	}

	// 提交人只看到自己提交的、审批人只看到自己批准的"已批准没发"；别的几类不给。
	for u, want := range map[*testUser]int64{sub: 1, rev: 1, other: 2} {
		todos := todosOf(t, h.loggedIn(u))
		if kindsOf(todos) != "send_approved_idle" || len(todos[0].Entries) != 1 || *todos[0].Entries[0].SubmissionID != want {
			t.Errorf("%s：%+v", u.Username, todos)
		}
	}
	// 处理完了（发出去了、了结了）：对应的那一类就没有了。
	exec(`UPDATE submissions SET state = 'cancelled', ended_at = 1 WHERE id IN (1, 2)`)
	exec(`UPDATE uncertain_creates SET resolved_at = 1, resolution = 'not_created'`)
	if got := kindsOf(todosOf(t, op)); got != "send_unknown" {
		t.Fatalf("处理完以后：%s", got)
	}
	if r := h.loggedIn(sub).get("/api/overview/todos").wantStatus(http.StatusOK); string(r.body) != "[]\n" {
		t.Fatalf("提交人：%s", r.body)
	}
}

func jsonField(t *testing.T, raw json.RawMessage, key string) json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m[key]
}

// b106：审核驳回未处理给 works.operate 和组件的负责人（只列自己负责的；b117：负责人要打得开组件页，有 items.view）；别人看不到。
func TestTodosReviewRejectedIdle(t *testing.T) {
	h := newHarness(t)
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := h.conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	h.makeRole("operator", "works.operate")
	at := h.clock.Now().Add(-25 * time.Hour).Unix()
	exec(`INSERT INTO members (id, name, created_at, updated_at) VALUES (71, '负责人', 0, 0), (72, '别人', 0, 0)`)
	exec(`INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (91, '账号 9', 0, 0)`)
	exec(`INSERT INTO components (id, account_id, item_id, name, owner_member_id, created_at, updated_at) VALUES
		(81, 91, '4600000000000000081', '齿轮工坊', 71, 0, 0), (82, 91, '4600000000000000082', '旅行背包', 72, 0, 0)`)
	exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, status_at, first_seen_at, last_seen_at) VALUES
		(181, 81, 91, 'pe', '4600000000000000081', 'reject', ?, 0, 0), (182, 82, 91, 'pe', '4600000000000000082', 'reject', ?, 0, 0)`, at, at)
	op := h.loggedIn(h.makeUser("op", userOpts{roles: []string{"operator"}, totp: true}))
	if todos := todosOf(t, op); kindsOf(todos) != "review_rejected_idle" || todos[0].Count != 2 {
		t.Fatalf("works.operate：%+v", todos)
	}
	owner := h.loggedIn(h.makeUser("owner", userOpts{nodes: []string{"items.view"}, member: 71, totp: true}))
	if todos := todosOf(t, owner); kindsOf(todos) != "review_rejected_idle" || todos[0].Count != 1 || *todos[0].Entries[0].ListingID != 181 {
		t.Fatalf("负责人：%+v", todos)
	}
	// b117：打不开组件页（没有 items.view）的负责人不给这一类（它链去组件页）。
	if r := h.loggedIn(h.makeUser("owner2", userOpts{member: 71, totp: true})).get("/api/overview/todos").wantStatus(http.StatusOK); string(r.body) != "[]\n" {
		t.Fatalf("没有 items.view 的负责人：%s", r.body)
	}
	if r := h.loggedIn(h.makeUser("nobody", userOpts{totp: true})).get("/api/overview/todos").wantStatus(http.StatusOK); string(r.body) != "[]\n" {
		t.Fatalf("别人：%s", r.body)
	}
}
