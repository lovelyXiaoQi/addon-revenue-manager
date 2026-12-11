package api

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"arris/internal/formconfig"
)

// 详情里的宣传图图位（slots、slots_status、slots_fetched_at）和传宣传图时按图位查：图位配置来自 internal/formconfig（这里直接
// 往库里放一份读到的配置，不经过网易）。
func TestSubmissionDetailSlots(t *testing.T) {
	e := newUploadsEnv(t)
	e.subs.Slots = formconfig.New(e.conn)
	v := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	if v.SlotsStatus != "pending" || v.Slots == nil || len(*v.Slots) != 0 || v.SlotsFetchedAt != nil {
		t.Fatalf("还没读到：%+v %+v %v", v.SlotsStatus, v.Slots, v.SlotsFetchedAt)
	}
	r := e.m.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantStatus(http.StatusOK)
	if !strings.Contains(string(r.body), `"slots":[],"slots_status":"pending"`) || strings.Contains(string(r.body), "slots_fetched_at") {
		t.Fatalf("%s", r.body)
	}
	// 还没读到时不查图位：任何图位都能建会话。
	e.m.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "image", "slot": 5, "name": "a.png", "size": 10}).
		wantStatus(http.StatusOK)

	// 后台读到了（真机的手机版那组：7 封面图只有 VIP 能用，不给）。
	if _, err := e.conn.Exec(`INSERT INTO netease_form_configs (account_id, raw, sha256, fetched_at, changed_at) VALUES (1, ?, ?, 1800000000, 1800000000)`,
		`{"channel":{"pe":[{"height":558,"id":3,"required":1,"title":"迭代ICON","version":2,"vip_only":false,"width":992},
			{"height":200,"id":7,"required":0,"title":"封面图","version":1,"vip_only":true,"width":200},
			{"height":558,"id":1001,"title":"轮播图1","version":1,"width":992}]}}`, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	e.m.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantStatus(http.StatusOK).decode(&v)
	if v.SlotsStatus != "ready" || v.SlotsFetchedAt == nil || *v.SlotsFetchedAt != 1800000000 || len(*v.Slots) != 2 {
		t.Fatalf("读到了：%+v %+v", v.SlotsStatus, v.Slots)
	}
	r = e.m.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantStatus(http.StatusOK)
	if !strings.Contains(string(r.body), `"slots":[{"id":3,"title":"迭代ICON","width":992,"height":558,"required":true,"version":2},`+
		`{"id":1001,"title":"轮播图1","width":992,"height":558,"required":false,"version":1}],"slots_status":"ready","slots_fetched_at":1800000000`) {
		t.Fatalf("%s", r.body)
	}
	// 列表项里没有图位。
	r = e.m.get("/api/submissions").wantStatus(http.StatusOK)
	if strings.Contains(string(r.body), "slots") {
		t.Fatalf("列表：%s", r.body)
	}

	// 不存在的图位：建会话就拒，说明列出有的图位。
	got := e.m.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "image", "slot": 7, "name": "a.png", "size": 10}).
		wantError(http.StatusBadRequest, "bad_slot")
	if got.Detail != "这个账号的手机版没有图位 7（有的图位：3、1001）" {
		t.Fatalf("%+v", got)
	}
	// 尺寸不对：传完被拒，说明写两边的尺寸。
	img := pngData(t, 1000, 1000)
	var u uploadView
	e.m.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "image", "slot": 3, "name": "a.png", "size": len(img)}).
		wantStatus(http.StatusOK).decode(&u)
	e.m.put(fmt.Sprintf("/api/uploads/%s?offset=0", u.UploadID), img).wantStatus(http.StatusOK)
	got = e.m.post("/api/uploads/"+u.UploadID+"/complete", nil).wantError(http.StatusUnprocessableEntity, "file_rejected")
	if got.Detail != "图位 3（迭代ICON）要 992×558，传的是 1000×1000" {
		t.Fatalf("%+v", got)
	}
	// 尺寸对的收下。
	img = pngData(t, 992, 558)
	e.m.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "image", "slot": 1001, "name": "b.png", "size": len(img)}).
		wantStatus(http.StatusOK).decode(&u)
	e.m.put(fmt.Sprintf("/api/uploads/%s?offset=0", u.UploadID), img).wantStatus(http.StatusOK)
	var f submissionFileView
	e.m.post("/api/uploads/"+u.UploadID+"/complete", nil).wantStatus(http.StatusOK).decode(&f)
	if f.Slot == nil || *f.Slot != 1001 {
		t.Fatalf("%+v", f)
	}
}

// 新建作品缺必填图位：详情的 blockers 里有 required_images（can.submit 照旧为真：它只说有没有权限、状态允不允许，还差的看
// blockers），提交审批回 409 submission_incomplete，detail 点名缺的图位。
func TestSubmitNeedsRequiredImages(t *testing.T) {
	e := newUploadsEnv(t)
	e.subs.Slots = formconfig.New(e.conn)
	if _, err := e.conn.Exec(`INSERT INTO netease_form_configs (account_id, raw, sha256, fetched_at, changed_at) VALUES (1, ?, ?, 1800000000, 1800000000)`,
		`{"channel":{"pe":[{"height":558,"id":3,"required":1,"title":"迭代ICON","width":992},{"height":558,"id":1001,"title":"轮播图1","width":992}]}}`,
		strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	v := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	e.uploadFile(e.m, v.ID, "package", "组件.mcpack", zipData(t), 1<<20)
	var saved submissionView
	e.m.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": v.Revision + 1,
		"form": map[string]any{"item_name": "齿轮工坊", "info": "<p>介绍</p>"}}).wantStatus(http.StatusOK).decode(&saved)
	if strings.Join(saved.Blockers, ",") != "required_images" || !saved.Can.Submit {
		t.Fatalf("%v %+v", saved.Blockers, saved.Can)
	}
	got := e.m.post(fmt.Sprintf("/api/submissions/%d/submit", v.ID), map[string]any{"revision": saved.Revision}).
		wantError(http.StatusConflict, "submission_incomplete")
	if got.Detail != "未上传：迭代ICON" {
		t.Fatalf("%+v", got)
	}
}

// 复查 N6：图位配置没读到时传的宣传图，读到之后按此刻的配置再核一遍：blockers 里有 image_slots，提交审批回 409
// submission_incomplete，detail 逐张写出图位、现有尺寸、应有尺寸。更新已有上架项也查。
func TestSubmitChecksImagesAgainstCurrentSlots(t *testing.T) {
	e := newUploadsEnv(t)
	e.subs.Slots = formconfig.New(e.conn)
	v := e.create(e.m, map[string]any{"kind": "update", "account_id": 1, "platform": "pe", "listing_id": e.listingID(e.comp, "pe")})
	e.readBases()
	img := pngData(t, 1000, 1000)
	var u uploadView
	e.m.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "image", "slot": 3, "name": "a.png", "size": len(img)}).
		wantStatus(http.StatusOK).decode(&u)
	e.m.put(fmt.Sprintf("/api/uploads/%s?offset=0", u.UploadID), img).wantStatus(http.StatusOK)
	e.m.post("/api/uploads/"+u.UploadID+"/complete", nil).wantStatus(http.StatusOK)
	var saved submissionView
	e.m.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantStatus(http.StatusOK).decode(&saved)
	e.m.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": saved.Revision,
		"form": map[string]any{"info": "<p>修了问题</p>"}}).wantStatus(http.StatusOK).decode(&saved)
	if len(saved.Blockers) != 0 {
		t.Fatalf("配置没读到时不查：%v", saved.Blockers)
	}
	if _, err := e.conn.Exec(`INSERT INTO netease_form_configs (account_id, raw, sha256, fetched_at, changed_at) VALUES (1, ?, ?, 1800000000, 1800000000)`,
		`{"channel":{"pe":[{"height":558,"id":3,"required":1,"title":"迭代ICON","width":992}]}}`, strings.Repeat("a", 64)); err != nil {
		t.Fatal(err)
	}
	e.m.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantStatus(http.StatusOK).decode(&saved)
	if strings.Join(saved.Blockers, ",") != "image_slots" || !saved.Can.Submit {
		t.Fatalf("%v %+v", saved.Blockers, saved.Can)
	}
	got := e.m.post(fmt.Sprintf("/api/submissions/%d/submit", v.ID), map[string]any{"revision": saved.Revision}).
		wantError(http.StatusConflict, "submission_incomplete")
	if got.Detail != "不符：迭代ICON 1000×1000（应为 992×558）" {
		t.Fatalf("%+v", got)
	}
}
