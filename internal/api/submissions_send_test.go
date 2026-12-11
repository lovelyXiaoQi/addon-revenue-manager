package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"arris/internal/catalog"
	"arris/internal/flow"
	"arris/internal/iam"
	"arris/internal/netease"
	"arris/internal/submissions"
)

// noSender 是接口层测试用的"网易"：这一层只测权限、身份确认、先后和回答的形状，后台不跑（发送的规则在 internal/submissions
// 里对着假网易测）。
type noSender struct{}

func (noSender) GetFileToken(context.Context, int64, string, bool) (*netease.FileToken, error) {
	return nil, errors.New("不该调")
}

func (noSender) UploadFile(context.Context, int64, *netease.FileToken, netease.UploadFile) (*netease.UploadResult, error) {
	return nil, errors.New("不该调")
}

func (noSender) WriteItem(context.Context, int64, string, []byte) (*netease.WriteResult, error) {
	return nil, errors.New("不该调")
}

func (noSender) ListItems(context.Context, int64, string) (flow.ItemList, error) {
	return flow.ItemList{}, errors.New("不该调")
}

// 发往网易的接口：要 works.operate（没有的 403，令牌 403 token_not_allowed）；先回答不用确认身份就能判定的（状态不对、发送前
// 检查 409 send_blocked 带 reasons），再要身份确认；发送之后详情里有 send（令牌也读得到），can 里的发送动作对令牌恒为假；
// 预览不发请求。
func TestSubmissionSendRoutes(t *testing.T) {
	e := newUploadsEnv(t)
	op := e.makeUser("operator", userOpts{nodes: []string{"works.operate", "uploads.view.all"}, totp: true})
	oc := e.loggedIn(op)
	res, err := e.conn.Exec(`INSERT INTO submissions (kind, account_id, platform, title, form, initial_form_digest, state, revision, created_by,
		created_at, updated_at) VALUES ('new', 1, 'pe', '齿轮工坊', '{"pri_type":2,"item_name":"齿轮工坊","info":"<p>x</p>","price_type":"free","price":0}',
		?, 'approved', 3, ?, 0, 0)`, strings.Repeat("0", 64), e.member.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	base := fmt.Sprintf("/api/submissions/%d/send", id)
	e.m.get(base+"/preview").wantError(http.StatusForbidden, "forbidden")
	e.m.post(base, map[string]any{"revision": 3}).wantError(http.StatusForbidden, "forbidden")
	var p submissions.SendPreview
	oc.get(base + "/preview").wantStatus(http.StatusOK).decode(&p)
	if p.Kind != "new" || p.Path != "items/categories/pe/upload" || !slices.Contains(p.Blockers, "sender_unavailable") ||
		!slices.Contains(p.Blockers, "is_original") {
		t.Fatalf("预览：%+v", p)
	}
	// 发送前检查没过：先回答它（不要身份确认）。
	body := oc.post(base, map[string]any{"revision": 3}).wantError(http.StatusConflict, "send_blocked")
	if !strings.Contains(body.Detail, "是否原创") {
		t.Fatalf("%+v", body)
	}
	e.subs.Sender = noSender{}
	if _, err := e.conn.Exec(`UPDATE submissions SET form = json_set(form, '$.is_original', json('true')) WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	// 状态不对、revision 不对也先回答。
	oc.post(base+"/commit", map[string]any{"revision": 3}).wantError(http.StatusConflict, "bad_state")
	oc.post(base, map[string]any{"revision": 2}).wantError(http.StatusConflict, "revision_conflict")
	// 都过了才要身份确认；确认之后发送（后台不跑，停在传文件中）。
	oc.post(base, map[string]any{"revision": 3}).wantError(http.StatusForbidden, "reauth_required")
	oc.reauth(op)
	var v submissionView
	oc.post(base, map[string]any{"revision": 3, "pause_before_commit": true}).wantStatus(http.StatusOK).decode(&v)
	if v.State != "sending" || v.Send == nil || v.Send.Phase != "uploading" || !v.Send.PauseBeforeCommit || !v.Can.SendCancel || v.Can.Send {
		t.Fatalf("发送：%+v %+v", v.Send, v.Can)
	}
	if n := len(e.auditOf("operator", submissions.ActionSendStarted)); n != 1 {
		t.Fatalf("审计：%d", n)
	}
	// 令牌读得到发送的状态，发送的动作都是假的；打发送的接口 403。
	secret, _ := e.issueToken(e.member, "命令行", iam.ScopeUploadsWrite)
	tok := e.bearer(secret)
	var tv submissionView
	tok.get(fmt.Sprintf("/api/submissions/%d", id)).wantStatus(http.StatusOK).decode(&tv)
	if tv.Send == nil || tv.Send.Phase != "uploading" || tv.Can.SendCancel || tv.Can.SendPreview {
		t.Fatalf("令牌：%+v %+v", tv.Send, tv.Can)
	}
	tok.post(base+"/cancel", map[string]any{"revision": v.Revision}).wantError(http.StatusForbidden, "token_not_allowed")
	// 取消不要身份确认。
	var raw map[string]json.RawMessage
	oc.post(base+"/cancel", map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&raw)
	if string(raw["state"]) != `"approved"` {
		t.Fatalf("取消：%s", raw["state"])
	}
}

// 结果不明、等确认排队（b78）：确认排队一律 409 queue_confirm_unverified、定结论的拒绝（没核对、没带确认字段……）都先回答，不先要
// 身份确认；详情里 send 的字段齐全（started_by_deleted：发起人的账号删了时为真；retry 在这两个状态里有）、can.send_confirm_queue
// 恒为假。
func TestSubmissionSendQueueAndResolveShape(t *testing.T) {
	e := newUploadsEnv(t)
	op := e.makeUser("operator", userOpts{nodes: []string{"works.operate", "uploads.view.all"}, totp: true})
	oc := e.loggedIn(op)
	e.subs.Sender = noSender{}
	res, err := e.conn.Exec(`INSERT INTO submissions (kind, account_id, platform, title, form, initial_form_digest, state, revision, created_by,
		created_at, updated_at) VALUES ('new', 1, 'pe', '齿轮工坊', '{"pri_type":2,"item_name":"齿轮工坊","is_original":true}', ?, 'confirm_queue', 3, ?, 0, 0)`,
		strings.Repeat("0", 64), e.member.ID)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	if _, err := e.conn.Exec(`INSERT INTO submission_sends (submission_id, started_by, started_at, updated_at, writes, result, error_code,
		items_before, first_write_at, last_write_at, uncertain_at) VALUES (?, NULL, 0, 0, 1, 'queued', 'need_check_apply', '[]', 0, 0, 0)`, id); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/api/submissions/%d/send", id)
	oc.post(base+"/confirm-queue", map[string]any{"revision": 3}).wantError(http.StatusConflict, "queue_confirm_unverified")
	oc.post(base+"/resolve", map[string]any{"revision": 3, "decision": "retry", "confirmed_not_on_netease": true}).
		wantError(http.StatusConflict, "check_required")
	var raw map[string]json.RawMessage
	oc.get(fmt.Sprintf("/api/submissions/%d", id)).wantStatus(http.StatusOK).decode(&raw)
	var send map[string]json.RawMessage
	_ = json.Unmarshal(raw["send"], &send)
	var keys []string
	for k := range send {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	want := []string{"abandoned", "abandoned_at", "check", "current", "dlc_not_sent", "error_code", "files_done", "files_total", "finished_at",
		"http_status", "item_id", "item_status",
		"item_version", "listing_id", "netease_errors", "netease_msg", "netease_status", "pause_before_commit", "phase", "queue_length",
		"reason", "receipts_oldest_at", "receipts_valid_until", "result", "retry", "started_at", "started_by", "started_by_deleted", "started_by_name",
		"uncertain_create_id", "updated_at", "writes"}
	if !slices.Equal(keys, want) || string(send["started_by"]) != "null" || string(send["started_by_deleted"]) != "true" ||
		string(send["started_by_name"]) != "null" || string(send["uncertain_create_id"]) != "null" {
		t.Fatalf("send 的字段：%v\n%s", keys, raw["send"])
	}
	var retry map[string]any
	_ = json.Unmarshal(send["retry"], &retry)
	if retry["allowed"] != false || retry["blocked"] != "baseline_missing" && retry["blocked"] != "retry_too_soon" && retry["blocked"] != "checks_required" {
		t.Fatalf("retry：%s", send["retry"])
	}
	var can map[string]any
	_ = json.Unmarshal(raw["can"], &can)
	if can["send_confirm_queue"] != false || can["send_check"] != true || can["send_cancel"] != false {
		t.Fatalf("can：%s", raw["can"])
	}
	// 等确认排队不能取消（b83）；放弃要先核对、带 confirmed_abandon，都在身份确认之前回答。
	oc.post(base+"/cancel", map[string]any{"revision": 3}).wantError(http.StatusConflict, "bad_state")
	oc.post(base+"/resolve", map[string]any{"revision": 3, "decision": "abandon", "confirmed_abandon": true}).wantError(http.StatusConflict, "check_required")
	if _, err := e.conn.Exec(`UPDATE submission_sends SET check_result = '{"kind":"new","checked_at":0,"outcome":"none","found":[],"diffs":[]}' WHERE submission_id = ?`, id); err != nil {
		t.Fatal(err)
	}
	oc.post(base+"/resolve", map[string]any{"revision": 3, "decision": "abandon"}).wantError(http.StatusBadRequest, "confirmation_required")
	oc.post(base+"/resolve", map[string]any{"revision": 3, "decision": "abandon", "confirmed_abandon": true}).wantError(http.StatusForbidden, "reauth_required")
	oc.reauth(op)
	var v submissionView
	oc.post(base+"/resolve", map[string]any{"revision": 3, "decision": "abandon", "confirmed_abandon": true}).wantStatus(http.StatusOK).decode(&v)
	if v.State != "cancelled" || v.Send == nil || !v.Send.Abandoned {
		t.Fatalf("放弃：%s %+v", v.State, v.Send)
	}
}

// listSender 的作品列表里只有 items（完整）；别的同 noSender。
type listSender struct {
	noSender
	items []catalog.RemoteItem
}

func (l listSender) ListItems(context.Context, int64, string) (flow.ItemList, error) {
	return flow.ItemList{Items: l.items, Complete: true, Want: int64(len(l.items))}, nil
}

// 账号名下未了结的新建（r11 P3）：列出、手动了结都要 works.operate（令牌 403 token_not_allowed）；了结先回答不用确认身份就能判定
// 的（没带确认字段 400、不到 24 小时 409 resolve_too_soon 带 Retry-After），再要身份确认；了结之后不再列出。
func TestUncertainCreateRoutes(t *testing.T) {
	e := newUploadsEnv(t)
	op := e.makeUser("operator", userOpts{nodes: []string{"works.operate", "uploads.view.all"}, totp: true})
	oc := e.loggedIn(op)
	other := "4600000000000000777"
	e.subs.Sender = listSender{items: []catalog.RemoteItem{{ItemID: other, Name: "网页上建的", Status: "init"}}}
	res, err := e.conn.Exec(`INSERT INTO uncertain_creates (account_id, item_name, items_before, first_write_at, uncertain_at, marks, created_at)
		VALUES (1, '齿轮工坊', '[]', 4102444800, 4102444800, '{"package_md5":[],"urls":[]}', 0)`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	base := "/api/netease/accounts/1/uncertain-creates"
	// 个数（只查库）：汇总接口要 works.operate；网易账号的列表里每个账号带 uncertain_creates_open。
	e.m.get("/api/netease/uncertain-creates/summary").wantError(http.StatusForbidden, "forbidden")
	var sum submissions.UncertainSummary
	oc.get("/api/netease/uncertain-creates/summary").wantStatus(http.StatusOK).decode(&sum)
	if sum.Total != 1 || len(sum.Accounts) != 1 || sum.Accounts[0].AccountID != 1 || sum.Accounts[0].Open != 1 {
		t.Fatalf("汇总：%+v", sum)
	}
	var accs []map[string]json.RawMessage
	e.b.get("/api/netease/accounts").wantStatus(http.StatusOK).decode(&accs)
	if len(accs) == 0 || string(accs[0]["uncertain_creates_open"]) != "1" {
		t.Fatalf("账号列表：%v", accs)
	}
	e.m.get(base).wantError(http.StatusForbidden, "forbidden")
	secret, _ := e.issueToken(e.member, "命令行", iam.ScopeUploadsWrite)
	e.bearer(secret).get(base).wantError(http.StatusForbidden, "token_not_allowed")
	oc.get("/api/netease/accounts/99/uncertain-creates").wantError(http.StatusNotFound, "not_found")
	var list submissions.UncertainList
	oc.get(base).wantStatus(http.StatusOK).decode(&list)
	if len(list.Items) != 1 || list.Items[0].ID != id || len(list.Items[0].Found) != 1 || list.Items[0].Found[0].ItemID != other ||
		list.Items[0].Found[0].Match != submissions.MatchUnknown || list.Items[0].Can.NotCreated || !list.Items[0].Can.Matched ||
		list.Items[0].Blockers.NotCreated[0].Code != "resolve_too_soon" {
		t.Fatalf("列出：%+v", list)
	}
	path := fmt.Sprintf("%s/%d/resolve", base, id)
	oc.post(path, map[string]any{"decision": "not_created"}).wantError(http.StatusBadRequest, "confirmation_required")
	r := oc.post(path, map[string]any{"decision": "not_created", "confirmed_not_on_netease": true})
	r.wantError(http.StatusConflict, "resolve_too_soon")
	if r.header.Get("Retry-After") == "" {
		t.Fatal("没有 Retry-After")
	}
	if _, err := e.conn.Exec(`UPDATE uncertain_creates SET first_write_at = 1, uncertain_at = 1 WHERE id = ?`, id); err != nil {
		t.Fatal(err)
	}
	oc.post(path, map[string]any{"decision": "not_created", "confirmed_not_on_netease": true}).wantError(http.StatusForbidden, "reauth_required")
	oc.reauth(op)
	var got submissions.UncertainCreate
	oc.post(path, map[string]any{"decision": "not_created", "confirmed_not_on_netease": true}).wantStatus(http.StatusOK).decode(&got)
	if got.Resolution != "not_created" || got.ResolvedAt == nil {
		t.Fatalf("了结：%+v", got)
	}
	oc.post(path, map[string]any{"decision": "not_created", "confirmed_not_on_netease": true}).wantError(http.StatusConflict, "already_resolved")
	list = submissions.UncertainList{}
	oc.get(base).wantStatus(http.StatusOK).decode(&list)
	if len(list.Items) != 0 {
		t.Fatalf("了结之后：%+v", list)
	}
}
