package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"testing"

	"arris/internal/formconfig"
	"arris/internal/submissions"
)

// fakeItemDetails 是假的"网易上的作品详情"。
type fakeItemDetails struct {
	mu   sync.Mutex
	data map[string]string
}

func (f *fakeItemDetails) ReadItemDetail(_ context.Context, _ int64, _ string, itemID string) (json.RawMessage, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	d, ok := f.data[itemID]
	if !ok {
		return nil, fmt.Errorf("网易开发者平台请求失败（HTTP 404）")
	}
	return json.RawMessage(d), nil
}

// formConfigRow 往库里放一份读齐了的三样配置（真机的形状，删减过）。
func (e *uploadsEnv) formConfigRow() {
	e.t.Helper()
	consts := `{"channel":{"pe":[{"height":558,"id":3,"title":"迭代ICON","width":992}],"comp":[{"height":90,"id":7,"title":"好友动态","version":1,"width":160}]},
		"tag":{"comp":[{"id":88,"title":"休闲"},{"id":110,"title":"建筑"}]},
		"sub_type":{"pe":{"2":[{"id":6,"title":"玩法拓展"},{"id":19,"title":"特效粒子","vip_only":true}]},"pc":{"3":[{"id":35,"title":"农业类"}]}},
		"mod_second_type":{"2":[{"id":202,"title":"物品道具"}]},"label_type":{"1":[{"id":106,"title":"建造"}],"2":[{"id":209,"title":"原生"}]},
		"item_tag_limit":3,"mod_version":["2.7"],"price_type":[{"id":"diamond","title":"钻石"},{"id":"free","title":"免费"},{"id":"gift","title":"承接礼包"}]}`
	price := `{"setting":{"item_price_rank":"[{\"price\": 600, \"can_use_discount\": 1, \"min_discount\": 60, \"min_diamond\": 360}, {\"price\": 300, \"can_use_discount\": 0, \"min_discount\": 100, \"min_diamond\": 300}]"}}`
	tags := `{"tag_list":["生存","武器"]}`
	if _, err := e.conn.Exec(`INSERT INTO netease_form_configs (account_id, raw, price_raw, tags_raw, sha256, fetched_at, changed_at)
		VALUES (1, ?, ?, ?, ?, 1800000000, 1800000000)`, consts, price, tags, strings.Repeat("d", 64)); err != nil {
		e.t.Fatal(err)
	}
}

const detailForAPI = `{"item_id":"4600000000000000001","item_name":"网易上的名字","info":"<p><u>介绍</u><img src=\"https://x19.fp.ps.netease.com/file/a.png\"></p>",
	"pri_type":2,"sub_type":6,"mod_second_type":202,"mod_version":"2.7","label_type_list":[106,209],"tags":[{"name":"生存","source":1}],
	"price_type":"diamond","price":300,"price_rank":1,"is_original":true,"item_version":"1.2","status":"online","apply_review_time":"2026-11-19T02:00:00+00:00",
	"channel":[{"channel_id":3,"channel_url":"https://x19.fp.ps.netease.com/file/c3.png","version":1}],
	"video_info_list":[{"cover":"https://x19.fp.ps.netease.com/file/cover.png","size":10,"url":"https://evil.example/v.mp4"}],
	"res":[{"res_name":"包.zip","res_url":"res_url","cdn_url":"https://x19.gph.netease.com/x.zip","res_info":{"res_md5":"00","res_size":5}}]}`

// 详情带 options（配置读齐了：ready、手机版 add-ons 支持）和 base（只有更新类的提交；新建作品的没有这个键；列表里都没有）。
// 更新类的草稿：建好时 base 是 pending，后台读到之后 ready、资料预填成网易上的值；重读 30 秒一次，429 refresh_too_soon 带
// retry_after；新建作品的 409 bad_kind。
func TestSubmissionOptionsAndBase(t *testing.T) {
	e := newUploadsEnv(t)
	forms := formconfig.New(e.conn)
	e.subs.Slots, e.subs.Forms = forms, forms
	e.subs.Bases = &fakeItemDetails{data: map[string]string{"4600000000000000001": detailForAPI}}
	e.formConfigRow()

	nw := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	r := e.m.get(fmt.Sprintf("/api/submissions/%d", nw.ID)).wantStatus(http.StatusOK)
	var detail struct {
		Form    map[string]json.RawMessage `json:"form"`
		Options submissions.FormOptions    `json:"options"`
		Blocker []string                   `json:"blockers"`
	}
	r.decode(&detail)
	o := detail.Options
	if o.Status != "ready" || !o.Supported || len(o.SubTypes) != 1 || o.SubTypes[0].ID != 6 || o.LabelLimit != 3 || len(o.LabelGroups) != 2 ||
		o.LabelGroups[0].Title != "玩法" || len(o.Tags) != 2 || len(o.PriceTypes) != 2 || len(o.PriceRanks) != 2 || o.PriceRanks[0].Rank != 1 ||
		o.PriceRanks[0].Price != 300 || string(detail.Form["pri_type"]) != "2" {
		t.Fatalf("options：%s", r.body)
	}
	if strings.Contains(string(r.body), `"base"`) || !strings.Contains(string(r.body), `"form_schema":2`) {
		t.Fatalf("新建作品没有 base：%s", r.body)
	}
	e.m.post(fmt.Sprintf("/api/submissions/%d/base/refresh", nw.ID), nil).wantError(http.StatusConflict, "bad_kind")

	upd := e.create(e.m, map[string]any{"kind": "update", "account_id": 1, "platform": "pe", "listing_id": e.listingID(e.comp, "pe")})
	var v submissionView
	e.m.get(fmt.Sprintf("/api/submissions/%d", upd.ID)).wantStatus(http.StatusOK).decode(&v)
	if v.Base == nil || v.Base.Status != "pending" || v.Base.Form != nil || !v.Can.RefreshBase {
		t.Fatalf("base：%+v", v.Base)
	}
	if _, err := e.subs.RunBaseReads(context.Background()); err != nil {
		t.Fatal(err)
	}
	r = e.m.get(fmt.Sprintf("/api/submissions/%d", upd.ID)).wantStatus(http.StatusOK)
	r.decode(&v)
	b := v.Base
	if b.Status != "ready" || (*b.Form)["item_name"] == nil || string((*b.Form)["price_rank"]) != "1" || len(b.Images) != 1 ||
		b.Images[0].URL == nil || b.Video == nil || b.Video.URL != nil || b.Video.Cover == nil || len(b.Packages) != 1 ||
		b.Packages[0].Name != "包.zip" || b.ItemStatus != "online" {
		t.Fatalf("base：%s", r.body)
	}
	if strings.Contains(string(r.body), "evil.example") || strings.Contains(string(r.body), "gph.netease.com") {
		t.Fatalf("不在白名单的地址不给：%s", r.body)
	}
	if v.Title != "网易上的名字" || !strings.Contains(string((*v.Form)["info"]), "https://x19.fp.ps.netease.com/file/a.png") ||
		strings.Join(v.Blockers, ",") != "no_change" {
		t.Fatalf("预填：%s %v", v.Title, v.Blockers)
	}
	// 列表里没有 options、base。
	list := e.m.get("/api/submissions").wantStatus(http.StatusOK)
	if strings.Contains(string(list.body), `"options"`) || strings.Contains(string(list.body), `"base"`) {
		t.Fatalf("列表：%s", list.body)
	}
	// 改定价：price_locked。
	var saved submissionView
	e.m.patch(fmt.Sprintf("/api/submissions/%d", upd.ID), map[string]any{"revision": v.Revision,
		"form": map[string]any{"price": 600, "price_rank": 0, "update_summary": "修复"}}).wantStatus(http.StatusOK).decode(&saved)
	if strings.Join(saved.Blockers, ",") != "price_locked" {
		t.Fatalf("%v", saved.Blockers)
	}
	got := e.m.post(fmt.Sprintf("/api/submissions/%d/submit", upd.ID), map[string]any{"revision": saved.Revision}).
		wantError(http.StatusConflict, "submission_incomplete")
	if got.Detail != "更新里不能改定价" {
		t.Fatalf("%+v", got)
	}
	// 重读：刚读过 429；过了 30 秒可以。
	e.m.post(fmt.Sprintf("/api/submissions/%d/base/refresh", upd.ID), nil).wantError(http.StatusTooManyRequests, "refresh_too_soon")
	e.clock.Advance(submissions.BaseRefreshEvery)
	e.m.post(fmt.Sprintf("/api/submissions/%d/base/refresh", upd.ID), nil).wantStatus(http.StatusOK).decode(&v)
	if v.Base.Status != "pending" || v.Base.Form == nil {
		t.Fatalf("重读时之前的照旧给：%+v", v.Base)
	}
	e.m2.post(fmt.Sprintf("/api/submissions/%d/base/refresh", upd.ID), nil).wantError(http.StatusNotFound, "not_found")
}

// 限时折扣：options.discount 给出全局限制；资料的 discount 形状不对 400 bad_discount（is_activity_discount 不能填）；base 里平台
// 活动的折扣另给（activity_discounts），不进 base.form、不预填；只改折扣的更新不被 price_locked 挡。
func TestSubmissionDiscount(t *testing.T) {
	e := newUploadsEnv(t)
	forms := formconfig.New(e.conn)
	e.subs.Slots, e.subs.Forms = forms, forms
	const own = `{"begin_at":1706630400,"end_at":1709308799,"discount":60,"vip_discount":60}`
	detail := strings.Replace(detailForAPI, `"price":300,"price_rank":1`, `"price":600,"price_rank":0,"discount":[`+
		`{"begin_at":1893427200,"end_at":1894031999,"discount":80,"vip_discount":80,"is_activity_discount":1},`+
		strings.Replace(own, `}`, `,"is_activity_discount":0}`, 1)+`]`, 1)
	e.subs.Bases = &fakeItemDetails{data: map[string]string{"4600000000000000001": detail}}
	e.formConfigRow()

	upd := e.create(e.m, map[string]any{"kind": "update", "account_id": 1, "platform": "pe", "listing_id": e.listingID(e.comp, "pe")})
	if _, err := e.subs.RunBaseReads(context.Background()); err != nil {
		t.Fatal(err)
	}
	r := e.m.get(fmt.Sprintf("/api/submissions/%d", upd.ID)).wantStatus(http.StatusOK)
	var v submissionView
	r.decode(&v)
	today := e.clock.Now().Unix() + 8*3600
	today = today - today%86400 - 8*3600
	if d := v.Options.Discount; d.Max != 99 || d.MaxSegments != 10 || d.UTCOffset != 28800 || d.TodayBeginAt != today {
		t.Fatalf("options.discount：%s", r.body)
	}
	if !strings.Contains(string(r.body), `"activity_discounts":[{"begin_at":1893427200,"end_at":1894031999,"discount":80,"vip_discount":80,"is_activity_discount":1}]`) ||
		string((*v.Base.Form)["discount"]) != "["+own+"]" || string((*v.Form)["discount"]) != "["+own+"]" {
		t.Fatalf("base：%s", r.body)
	}
	e.m.patch(fmt.Sprintf("/api/submissions/%d", upd.ID), map[string]any{"revision": v.Revision, "form": map[string]any{
		"discount": []any{map[string]any{"begin_at": today, "end_at": today + 86399, "discount": 80, "is_activity_discount": 0}}}}).
		wantError(http.StatusBadRequest, "bad_discount")
	var saved submissionView
	e.m.patch(fmt.Sprintf("/api/submissions/%d", upd.ID), map[string]any{"revision": v.Revision, "form": map[string]any{
		"discount": []any{map[string]any{"begin_at": today, "end_at": today + 86399, "discount": 80}}}}).wantStatus(http.StatusOK).decode(&saved)
	if len(saved.Blockers) != 0 {
		t.Fatalf("只改折扣：%v", saved.Blockers)
	}
}

// 内容安全策略：img-src、media-src 各多了网易文件服务器那一个主机，别的没变；不把平台的地址带给网易；取上传文件的接口照旧是
// 自己的 sandbox 策略。
func TestCSPAllowsNeteaseMedia(t *testing.T) {
	e := newUploadsEnv(t)
	r := e.m.get("/api/submissions").wantStatus(http.StatusOK)
	csp := r.header.Get("Content-Security-Policy")
	const host = "https://x19.fp.ps.netease.com"
	if !strings.Contains(csp, "img-src 'self' data: "+host+";") || !strings.Contains(csp, "media-src 'self' "+host+";") ||
		strings.Count(csp, "https://") != 2 || strings.Count(csp, host) != 2 {
		t.Fatalf("%s", csp)
	}
	for _, d := range []string{"default-src 'self'", "script-src 'self'", "connect-src 'self'", "object-src 'none'", "frame-ancestors 'none'"} {
		if !strings.Contains(csp, d) {
			t.Fatalf("少了 %s：%s", d, csp)
		}
	}
	if got := r.header.Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy %q", got)
	}
	v := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	f := e.uploadFile(e.m, v.ID, "proof", "p.png", pngData(t, 8, 8), 1<<20)
	content := e.m.get(fmt.Sprintf("/api/submissions/%d/files/%d/content", v.ID, f.ID)).wantStatus(http.StatusOK)
	if got := content.header.Get("Content-Security-Policy"); got != "sandbox; default-src 'none'" {
		t.Fatalf("取文件的策略：%q", got)
	}
}

// 联调：没有 uploads.review.own 的审批人批准自己的提交（还有别的审批人时）先回答 403 self_approval，不先要身份确认；状态不对、
// revision 不对也一样先回答。有这个节点的（管理员是 *）能批自己的：照样先要身份确认，can.approve 为真。
func TestApprovePrechecksBeforeReauth(t *testing.T) {
	e := newUploadsEnv(t)
	rv := e.makeUser("reviewer", userOpts{nodes: []string{"uploads.submit", "uploads.view.own", "uploads.review"}, totp: true})
	rc := e.loggedIn(rv)
	submit := func(c *client) submissionView {
		t.Helper()
		v := e.create(c, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
		e.uploadFile(c, v.ID, "package", "a.zip", zipData(t), 1<<20)
		c.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantStatus(http.StatusOK).decode(&v)
		c.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": v.Revision,
			"form": map[string]any{"item_name": "作品", "info": "<p>介绍</p>"}}).wantStatus(http.StatusOK).decode(&v)
		path := fmt.Sprintf("/api/submissions/%d/approve", v.ID)
		c.post(path, map[string]any{"revision": v.Revision}).wantError(http.StatusConflict, "bad_state") // 还是草稿
		c.post(fmt.Sprintf("/api/submissions/%d/submit", v.ID), map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
		c.post(path, map[string]any{"revision": v.Revision + 9}).wantError(http.StatusConflict, "revision_conflict")
		return v
	}
	v := submit(rc) // 有审批权、没有 uploads.review.own；另有管理员这个审批人
	path := fmt.Sprintf("/api/submissions/%d/approve", v.ID)
	if v.Can.Approve {
		t.Fatalf("can.approve：%+v", v.Can)
	}
	rc.post(path, map[string]any{"revision": v.Revision}).wantError(http.StatusForbidden, "self_approval")
	rc.reauth(rv)
	rc.post(path, map[string]any{"revision": v.Revision}).wantError(http.StatusForbidden, "self_approval")
	// 管理员（* 含 uploads.review.own）：批自己的，先要身份确认，确认之后批准。
	v = submit(e.b)
	path = fmt.Sprintf("/api/submissions/%d/approve", v.ID)
	if !v.Can.Approve {
		t.Fatalf("管理员 can.approve：%+v", v.Can)
	}
	e.b.post(path, map[string]any{"revision": v.Revision}).wantError(http.StatusForbidden, "reauth_required")
	e.b.reauth(e.boss)
	e.b.post(path, map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	if v.State != "approved" {
		t.Fatalf("批自己的：%s", v.State)
	}
}

// 联调：review_decision 在列表和详情里都有：没审批过 null，退回之后 returned，再提交也不清；reviewed_* 说的是那一次。
// 评审 M1：更新类的提交没读到现状时 blockers 有 base_unread，提交审批 409；要求重读按人限频（两份草稿轮流重读，第二份 429）。
func TestReviewDecisionAndBaseUnread(t *testing.T) {
	e := newUploadsEnv(t)
	v := e.create(e.m, map[string]any{"kind": "update", "account_id": 1, "platform": "pe", "listing_id": e.listingID(e.comp, "pe")})
	r := e.m.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantStatus(http.StatusOK)
	if !strings.Contains(string(r.body), `"review_decision":null`) {
		t.Fatalf("%s", r.body)
	}
	r.decode(&v)
	if strings.Join(v.Blockers, ",") != "info,base_unread,no_change" {
		t.Fatalf("%v", v.Blockers)
	}
	e.m.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": v.Revision,
		"form": map[string]any{"info": "<p>修了</p>"}}).wantStatus(http.StatusOK).decode(&v)
	got := e.m.post(fmt.Sprintf("/api/submissions/%d/submit", v.ID), map[string]any{"revision": v.Revision}).
		wantError(http.StatusConflict, "submission_incomplete")
	if got.Detail != "网易上的现状还没读到" {
		t.Fatalf("%+v", got)
	}
	// 按人限频：另一份草稿刚建、这一份过了 30 秒——先重读这一份，再重读那一份被按人挡住。
	other := e.create(e.m, map[string]any{"kind": "update", "account_id": 1, "platform": "pc", "listing_id": e.listingID(e.comp, "pc")})
	e.clock.Advance(submissions.BaseRefreshEvery)
	e.m.post(fmt.Sprintf("/api/submissions/%d/base/refresh", v.ID), nil).wantStatus(http.StatusOK)
	e.m.post(fmt.Sprintf("/api/submissions/%d/base/refresh", other.ID), nil).wantError(http.StatusTooManyRequests, "refresh_too_soon")

	e.readBases()
	e.m.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantStatus(http.StatusOK).decode(&v)
	e.m.post(fmt.Sprintf("/api/submissions/%d/submit", v.ID), map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	e.b.post(fmt.Sprintf("/api/submissions/%d/return", v.ID), map[string]any{"revision": v.Revision, "note": "再改改"}).
		wantStatus(http.StatusOK).decode(&v)
	e.m.post(fmt.Sprintf("/api/submissions/%d/submit", v.ID), map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	if v.ReviewDecision == nil || *v.ReviewDecision != "returned" || v.ReviewNote != "再改改" || v.ReviewedBy == nil || *v.ReviewedBy != e.boss.ID {
		t.Fatalf("%+v", v)
	}
	var page submissionPageView
	e.m.get("/api/submissions").wantStatus(http.StatusOK).decode(&page)
	for _, it := range page.Items {
		if it.ID == v.ID && (it.ReviewDecision == nil || *it.ReviewDecision != "returned") {
			t.Fatalf("列表：%+v", it)
		}
	}
}

// 更新类的资料里没有 item_name（照网易上的）：列表、详情里的 title 用组件名，不是空的。
func TestUpdateTitleFallsBackToComponentName(t *testing.T) {
	e := newUploadsEnv(t)
	v := e.create(e.m, map[string]any{"kind": "update", "account_id": 1, "platform": "pe", "listing_id": e.listingID(e.comp, "pe")})
	var saved submissionView // 新的变量：decode 到旧的上面，form 这个 map 会留着旧的键
	e.m.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": v.Revision,
		"form": map[string]any{"item_name": nil}}).wantStatus(http.StatusOK).decode(&saved)
	if _, has := (*saved.Form)["item_name"]; saved.Title != "齿轮工坊" || has {
		t.Fatalf("详情：%q %v", saved.Title, *saved.Form)
	}
	v = saved
	var page submissionPageView
	e.m.get("/api/submissions").wantStatus(http.StatusOK).decode(&page)
	if len(page.Items) != 1 || page.Items[0].Title != "齿轮工坊" {
		t.Fatalf("列表：%+v", page.Items)
	}
	// 清空成空串（键在）：照实是空的。
	e.m.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": v.Revision,
		"form": map[string]any{"item_name": ""}}).wantStatus(http.StatusOK).decode(&v)
	if v.Title != "" {
		t.Fatalf("清空了：%q", v.Title)
	}
}
