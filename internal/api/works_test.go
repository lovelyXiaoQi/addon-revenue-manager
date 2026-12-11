package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"arris/internal/catalog"
	"arris/internal/flow"
	"arris/internal/iam"
	"arris/internal/netease"
	"arris/internal/works"
)

// workWriter 是接口层测试用的"网易"：作品列表里有这一件（提审之后它进审核中）和 extra 里的；详情按 details 给，挂到主包的
// 整份更新接受之后这件变副包、主包的名单换成正文里的。
type workWriter struct {
	mu      sync.Mutex
	itemID  string
	status  string
	writes  int
	extra   []catalog.RemoteItem
	details map[string]string
	master  string
	written []byte
	deleted bool // 删掉了：列表里没有它
}

func (w *workWriter) OperateWork(_ context.Context, _ int64, itemID, op string, _ []byte) (*netease.WriteResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes++
	switch op {
	case netease.WorkApplyReview:
		w.status = netease.ItemStatusReviewing
	case netease.WorkDelete:
		w.deleted = true
	}
	return &netease.WriteResult{Outcome: netease.WriteOK, HTTPStatus: 200, Status: "ok", Data: json.RawMessage(`{}`)}, nil
}

func (w *workWriter) ListItems(context.Context, int64, string) (flow.ItemList, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	rt := ""
	if w.status == netease.ItemStatusReviewing {
		rt = "2026-12-09T09:00:00.000000+00:00"
	}
	items := append([]catalog.RemoteItem{}, w.extra...)
	if !w.deleted {
		items = append([]catalog.RemoteItem{{ItemID: w.itemID, Name: "齿轮工坊", Status: w.status, ApplyReviewTime: rt}}, items...)
	}
	return flow.ItemList{Items: items, Complete: true, Want: int64(len(items))}, nil
}

func (w *workWriter) ReadItemDetail(_ context.Context, _ int64, _, itemID string) (json.RawMessage, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	d, ok := w.details[itemID]
	if !ok {
		return nil, errors.New("没有这件")
	}
	return json.RawMessage(d), nil
}

func (w *workWriter) WriteItem(_ context.Context, _ int64, itemID string, body []byte) (*netease.WriteResult, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.writes++
	w.written = body
	var m struct {
		DLCRaw json.RawMessage `json:"dlc_info"`
	}
	var dlc struct {
		SlaveList json.RawMessage `json:"slave_list"`
	}
	if err := json.Unmarshal(body, &m); err != nil {
		return nil, err
	}
	if err := json.Unmarshal(m.DLCRaw, &dlc); err != nil {
		return nil, err
	}
	w.details[itemID] = `{"item_id":"` + itemID + `","item_name":"齿轮工坊","dlc_info":` + string(m.DLCRaw) + `}`
	w.details[w.master] = workMasterDetail(w.master, string(dlc.SlaveList))
	return &netease.WriteResult{Outcome: netease.WriteOK, HTTPStatus: 200, Status: "ok", Data: json.RawMessage(`{}`)}, nil
}

func workMasterDetail(id, list string) string {
	return `{"item_id":"` + id + `","item_name":"别人的","status":"online","dlc_info":{"dlc_switch":true,"dlc_type":"master","master":{"item_id":"` + id +
		`","item_name":"别人的"},` +
		`"slave_list":` + list + `}}`
}

// 作品操作的接口：要 works.operate（没有的 403），令牌 403 token_not_allowed；发起先回答不用确认身份就能判定的（备注不合规、
// 状态不允许 409 work_blocked 带 reasons），再要身份确认；发起之后后台发；提交详情里已传到网易的提交带 work（只给有
// works.operate 的人）。
func TestWorkOperationRoutes(t *testing.T) {
	e := newUploadsEnv(t)
	op := e.makeUser("operator", userOpts{nodes: []string{"works.operate", "uploads.view.all"}, totp: true})
	oc := e.loggedIn(op)
	listing := e.listingID(e.comp, catalog.PlatformPE)
	var item string
	if err := e.conn.QueryRow(`SELECT item_id FROM listings WHERE id = ?`, listing).Scan(&item); err != nil {
		t.Fatal(err)
	}
	ww := &workWriter{itemID: item, status: netease.ItemStatusInit, details: map[string]string{}}
	e.srv.deps.Works.Writer = ww
	if _, err := e.conn.Exec(`UPDATE listings SET status = 'online' WHERE id = ?`, listing); err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/api/works/%d/operations", listing)
	e.m.get(base).wantError(http.StatusForbidden, "forbidden")
	var w works.WorkView
	oc.get(base).wantStatus(http.StatusOK).decode(&w)
	if w.Can.ApplyReview || len(w.Can.Blockers[works.KindApplyReview]) != 1 || w.Can.Blockers[works.KindApplyReview][0].Code != "status_not_allowed" ||
		w.Status != "online" || len(w.Operations) != 0 {
		t.Fatalf("作品：%+v", w)
	}
	oc.post(base+"/preview", map[string]any{"kind": "apply_review", "note": "<b>x</b>"}).wantError(http.StatusBadRequest, "bad_note")
	body := oc.post(base, map[string]any{"kind": "apply_review"}).wantError(http.StatusConflict, "work_blocked")
	if !strings.Contains(body.Detail, "已上架") {
		t.Fatalf("%+v", body)
	}
	if _, err := e.conn.Exec(`UPDATE listings SET status = 'init' WHERE id = ?`, listing); err != nil {
		t.Fatal(err)
	}
	var p works.Preview
	oc.post(base+"/preview", map[string]any{"kind": "apply_review", "note": "测试"}).wantStatus(http.StatusOK).decode(&p)
	if len(p.Blockers) != 0 || p.Method != "PUT" || string(p.Body) != `{"apply_review_text":"测试","is_check_apply":false}` || len(p.Unverified) == 0 {
		t.Fatalf("预览：%+v", p)
	}
	oc.post(base, map[string]any{"kind": "apply_review", "note": "测试"}).wantError(http.StatusForbidden, "reauth_required")
	if ww.writes != 0 {
		t.Fatal("没确认身份就发了")
	}
	oc.reauth(op)
	var v works.OperationView
	oc.post(base, map[string]any{"kind": "apply_review", "note": "测试"}).wantStatus(http.StatusOK).decode(&v)
	if v.State != works.StatePending || v.StartedByName != "operator" {
		t.Fatalf("发起：%+v", v)
	}
	if _, err := e.srv.deps.Works.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	oc.get(fmt.Sprintf("%s/%d", base, v.ID)).wantStatus(http.StatusOK).decode(&v)
	if v.State != works.StateDone || ww.writes != 1 {
		t.Fatalf("后台：%+v", v)
	}
	oc.post(fmt.Sprintf("%s/%d/check", base, v.ID), map[string]any{}).wantError(http.StatusConflict, "bad_state")
	oc.post(fmt.Sprintf("%s/%d/resolve", base, v.ID), map[string]any{"decision": "done"}).wantError(http.StatusConflict, "bad_state")
	oc.post(fmt.Sprintf("%s/%d/confirm-queue", base, v.ID), map[string]any{}).wantError(http.StatusConflict, "bad_state")
	oc.get(fmt.Sprintf("/api/works/%d/operations/%d", listing+1000, v.ID)).wantError(http.StatusNotFound, "not_found")

	// 令牌打不了。
	secret, _ := e.issueToken(e.member, "命令行", iam.ScopeUploadsWrite)
	e.bearer(secret).get(base).wantError(http.StatusForbidden, "token_not_allowed")

	// 提交详情里的 work：已传到网易的、看的人有 works.operate。
	res, err := e.conn.Exec(`INSERT INTO submissions (kind, account_id, platform, listing_id, title, form, initial_form_digest, state, revision,
		created_by, created_at, updated_at, ended_at) VALUES ('update', 1, 'pe', ?, '齿轮工坊', '{}', ?, 'sent', 3, ?, 0, 0, 1)`,
		listing, strings.Repeat("0", 64), e.member.ID)
	if err != nil {
		t.Fatal(err)
	}
	sid, _ := res.LastInsertId()
	var raw map[string]json.RawMessage
	oc.get(fmt.Sprintf("/api/submissions/%d", sid)).wantStatus(http.StatusOK).decode(&raw)
	var sum works.Summary
	if err := json.Unmarshal(raw["work"], &sum); err != nil || sum.ListingID != listing || sum.Status != "reviewing" || sum.LastOperation == nil ||
		sum.LastOperation.State != works.StateDone || !sum.Can.CancelReview || sum.Can.ApplyReview {
		t.Fatalf("work：%s %v", raw["work"], err)
	}
	raw = nil
	e.m.get(fmt.Sprintf("/api/submissions/%d", sid)).wantStatus(http.StatusOK).decode(&raw)
	if _, ok := raw["work"]; ok {
		t.Fatalf("没有 works.operate 也给了 work：%s", raw["work"])
	}
}

// 挂到主包的接口：预览带 master_item_id（读作品列表、主包、这件，给出 dlc_info 与主包名单），别的种类带了 400 bad_master，
// 主包不在候选里 409 work_blocked（master_not_candidate）；发起要身份确认；后台发一次整份更新，成了之后作品的 dlc 记着主包；
// 提交详情在主包 / 副包没随发送写出时给资料里要挂的主包（suggested_master），can.attach_master 跟着作品走。
func TestWorkAttachMasterRoutes(t *testing.T) {
	e := newUploadsEnv(t)
	op := e.makeUser("operator", userOpts{nodes: []string{"works.operate", "uploads.view.all"}, totp: true})
	oc := e.loggedIn(op)
	listing := e.listingID(e.comp, catalog.PlatformPE)
	masterListing := e.listingID(e.other, catalog.PlatformPE)
	var item, master string
	if err := e.conn.QueryRow(`SELECT item_id FROM listings WHERE id = ?`, listing).Scan(&item); err != nil {
		t.Fatal(err)
	}
	if err := e.conn.QueryRow(`SELECT item_id FROM listings WHERE id = ?`, masterListing).Scan(&master); err != nil {
		t.Fatal(err)
	}
	if _, err := e.conn.Exec(`UPDATE listings SET status = CASE id WHEN ? THEN 'online' ELSE 'init' END, pri_type = 2 WHERE id IN (?, ?)`,
		masterListing, masterListing, listing); err != nil {
		t.Fatal(err)
	}
	slave := "4600000000000000009"
	ww := &workWriter{itemID: item, status: netease.ItemStatusInit, master: master,
		extra: []catalog.RemoteItem{{ItemID: master, Name: "别人的", Status: netease.ItemStatusOnline}},
		details: map[string]string{
			master: workMasterDetail(master, `[{"item_id":"`+slave+`","item_name":"旧的副包"}]`),
			item:   `{"item_id":"` + item + `","item_name":"齿轮工坊","info":"<p>x</p>","status":"init","dlc_info":{"dlc_switch":false,"dlc_type":"off"}}`,
		}}
	e.srv.deps.Works.Writer = ww
	base := fmt.Sprintf("/api/works/%d/operations", listing)

	var w works.WorkView
	oc.get(base).wantStatus(http.StatusOK).decode(&w)
	if !w.Can.AttachMaster || len(w.MasterCandidates) != 1 || w.MasterCandidates[0].ItemID != master || w.Dlc != nil {
		t.Fatalf("作品：%+v", w)
	}
	oc.post(base+"/preview", map[string]any{"kind": "apply_review", "master_item_id": master}).wantError(http.StatusBadRequest, "bad_master")
	oc.post(base+"/preview", map[string]any{"kind": "attach_master", "master_item_id": item}).wantError(http.StatusBadRequest, "bad_master")
	oc.post(base+"/preview", map[string]any{"kind": "attach_master"}).wantError(http.StatusBadRequest, "bad_master")
	var p works.Preview
	oc.post(base+"/preview", map[string]any{"kind": "attach_master", "master_item_id": master}).wantStatus(http.StatusOK).decode(&p)
	want := `{"dlc_switch":true,"dlc_type":"slave","master":{"item_id":"` + master + `","item_name":"别人的"},"slave_list":[{"item_id":"` + slave +
		`","item_name":"旧的副包"},{"item_id":"` + item + `","item_name":"齿轮工坊"}]}`
	if len(p.Blockers) != 0 || p.Method != "POST" || p.Body != nil && string(p.Body) != "null" || string(p.DLCInfo) != want || len(p.Reads) != 3 ||
		p.Master == nil || p.Master.Count != 1 || ww.writes != 0 {
		t.Fatalf("预览：%+v %s", p, p.DLCInfo)
	}
	oc.post(base, map[string]any{"kind": "attach_master", "master_item_id": master}).wantError(http.StatusBadRequest, "bad_list_digest")
	body := oc.post(base, map[string]any{"kind": "attach_master", "master_item_id": "4600000000000000008", "list_digest": p.ListDigest}).
		wantError(http.StatusConflict, "work_blocked")
	if !strings.Contains(body.Detail, "主包") {
		t.Fatalf("%+v", body)
	}
	oc.post(base, map[string]any{"kind": "attach_master", "master_item_id": master, "list_digest": p.ListDigest}).wantError(http.StatusForbidden, "reauth_required")
	oc.reauth(op)
	var v works.OperationView
	oc.post(base, map[string]any{"kind": "attach_master", "master_item_id": master, "list_digest": p.ListDigest}).wantStatus(http.StatusOK).decode(&v)
	if v.State != works.StatePending || v.Kind != works.KindAttachMaster || v.MasterItemID != master {
		t.Fatalf("发起：%+v", v)
	}
	if _, err := e.srv.deps.Works.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	oc.get(fmt.Sprintf("%s/%d", base, v.ID)).wantStatus(http.StatusOK).decode(&v)
	if v.State != works.StateDone || ww.writes != 1 || v.MasterName != "别人的" || len(v.ListBefore) != 1 || v.ListBefore[0].ItemID != slave ||
		len(v.Missing) != 0 || !strings.Contains(string(ww.written), `"dlc_type":"slave"`) {
		t.Fatalf("后台：%+v %s", v, ww.written)
	}
	oc.get(base).wantStatus(http.StatusOK).decode(&w)
	if w.Can.AttachMaster || w.Dlc == nil || w.Dlc.MasterItemID != master || w.Dlc.OperationID != v.ID ||
		len(w.Can.Blockers[works.KindAttachMaster]) != 1 || w.Can.Blockers[works.KindAttachMaster][0].Code != "already_attached" {
		t.Fatalf("挂好之后：%+v", w)
	}

	// 提交详情：设成副包的新建发出去了、主包 / 副包没随发送写出。
	res, err := e.conn.Exec(`INSERT INTO submissions (kind, account_id, platform, listing_id, title, form, initial_form_digest, state, revision,
		created_by, created_at, updated_at, ended_at) VALUES ('update', 1, 'pe', ?, '齿轮工坊', json_object('dlc_type', 'slave', 'dlc_master', ?), ?,
		'sent', 3, ?, 0, 0, 1)`, listing, master, strings.Repeat("0", 64), e.member.ID)
	if err != nil {
		t.Fatal(err)
	}
	sid, _ := res.LastInsertId()
	if _, err := e.conn.Exec(`INSERT INTO submission_sends (submission_id, started_at, updated_at, result, item_id, listing_id)
		VALUES (?, 0, 0, 'ok', ?, ?)`, sid, item, listing); err != nil {
		t.Fatal(err)
	}
	var raw map[string]json.RawMessage
	oc.get(fmt.Sprintf("/api/submissions/%d", sid)).wantStatus(http.StatusOK).decode(&raw)
	var sum works.Summary
	var send struct {
		DLCNotSent bool `json:"dlc_not_sent"`
	}
	if err := json.Unmarshal(raw["work"], &sum); err != nil || sum.Dlc == nil || sum.Dlc.MasterItemID != master || sum.Can.AttachMaster ||
		sum.SuggestedMaster == nil || *sum.SuggestedMaster != (works.SlaveRef{ItemID: master, ItemName: "别人的"}) {
		t.Fatalf("work：%s %v", raw["work"], err)
	}
	if err := json.Unmarshal(raw["send"], &send); err != nil || !send.DLCNotSent {
		t.Fatalf("send：%s %v", raw["send"], err)
	}
}

// 删除作品的接口（b92）：要 works.operate；confirm_name 不对 400（在身份确认之前回答）；身份确认之后落库、后台发 DELETE；删完列表里
// 没有它 → done；提交详情、作品操作列表标出已在网易删除，之后什么都发起不了。
func TestWorkDeleteRoutes(t *testing.T) {
	e := newUploadsEnv(t)
	op := e.makeUser("operator", userOpts{nodes: []string{"works.operate", "uploads.view.all"}, totp: true})
	oc := e.loggedIn(op)
	listing := e.listingID(e.comp, catalog.PlatformPE)
	var item string
	if err := e.conn.QueryRow(`SELECT item_id FROM listings WHERE id = ?`, listing).Scan(&item); err != nil {
		t.Fatal(err)
	}
	if _, err := e.conn.Exec(`UPDATE listings SET status = 'init' WHERE id = ?`, listing); err != nil {
		t.Fatal(err)
	}
	ww := &workWriter{itemID: item, status: netease.ItemStatusInit, details: map[string]string{
		item: `{"item_id":"` + item + `","item_name":"齿轮工坊","status":"init","item_real_status":99,"dlc_info":{"dlc_type":"off"}}`}}
	e.srv.deps.Works.Writer = ww
	base := fmt.Sprintf("/api/works/%d/operations", listing)
	var p works.Preview
	oc.post(base+"/preview", map[string]any{"kind": "delete"}).wantStatus(http.StatusOK).decode(&p)
	if p.Method != "DELETE" || p.Work == nil || p.Work.Name != "齿轮工坊" || len(p.Blockers) != 0 {
		t.Fatalf("预览：%+v", p)
	}
	oc.post(base, map[string]any{"kind": "delete", "confirm_name": "   "}).wantError(http.StatusBadRequest, "bad_confirm_name")
	oc.post(base, map[string]any{"kind": "online", "confirm_name": "齿轮工坊"}).wantError(http.StatusBadRequest, "bad_confirm_name")
	oc.post(base, map[string]any{"kind": "delete", "confirm_name": "齿轮工坊"}).wantError(http.StatusForbidden, "reauth_required")
	oc.reauth(op)
	var v works.OperationView
	oc.post(base, map[string]any{"kind": "delete", "confirm_name": "齿轮工坊"}).wantStatus(http.StatusOK).decode(&v)
	if _, err := e.srv.deps.Works.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	oc.get(fmt.Sprintf("%s/%d", base, v.ID)).wantStatus(http.StatusOK).decode(&v)
	if v.State != works.StateDone || ww.writes != 1 || !ww.deleted {
		t.Fatalf("删除：%+v", v)
	}
	var w works.WorkView
	oc.get(base).wantStatus(http.StatusOK).decode(&w)
	if w.DeletedOnNetease == nil || w.Can.ApplyReview || w.Can.Delete {
		t.Fatalf("删除之后：%+v", w)
	}
	// b103：组件详情的 platforms[] 标出平台删掉了它（那次删除操作的编号）。
	var comp componentView
	e.b.get(fmt.Sprintf("/api/components/%d", e.comp)).wantStatus(http.StatusOK).decode(&comp)
	if len(comp.Platforms) == 0 || comp.Platforms[0].DeletedOnNetease == nil || *comp.Platforms[0].DeletedOnNetease != v.ID {
		t.Fatalf("组件详情：%+v", comp.Platforms)
	}
}
