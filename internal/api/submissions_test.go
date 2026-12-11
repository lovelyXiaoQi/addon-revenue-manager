package api

import (
	"archive/zip"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"image"
	"image/png"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/notify"
	"arris/internal/submissions"
)

// 接口组「上传」的测试：权限和范围、分片上传走 HTTP（原始字节、偏移、上限、并发、不按写请求限速）、取文件的响应头和 Range、
// 批准要身份确认、待处理事项和通知。规则本身（状态机、检查、崩溃后收拾）在 internal/submissions 里测。

type uploadsEnv struct {
	*harness
	member, member2, boss *testUser
	m, m2, b              *client
	comp, other           int64 // 小明负责的组件、别人的组件
}

func newUploadsEnv(t *testing.T, opts ...harnessOption) *uploadsEnv {
	t.Helper()
	h := newHarness(t, opts...)
	acc := h.addAccount("账号 1", 0)
	e := &uploadsEnv{harness: h}
	e.comp = h.addComponent(acc, "4600000000000000001", "齿轮工坊", "pe", "pc")
	e.other = h.addComponent(acc, "4600000000000000003", "别人的", "pe")
	h.setOwner(e.comp, memberWalter)
	e.member = h.makeUser("walter", userOpts{roles: []string{"member"}, member: memberWalter})
	e.member2 = h.makeUser("sm", userOpts{roles: []string{"member"}, member: memberSM})
	e.boss = h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
	e.m, e.m2, e.b = h.loggedIn(e.member), h.loggedIn(e.member2), h.loggedIn(e.boss)
	return e
}

func pngData(t *testing.T, w, h int) []byte {
	t.Helper()
	var b bytes.Buffer
	if err := png.Encode(&b, image.NewGray(image.Rect(0, 0, w, h))); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func zipData(t *testing.T) []byte {
	t.Helper()
	var b bytes.Buffer
	zw := zip.NewWriter(&b)
	w, _ := zw.Create("manifest.json")
	_, _ = w.Write([]byte(`{"header": {"name": "包", "uuid": "u", "version": [1, 0, 0]}, "modules": [{"type": "data"}]}`))
	w, _ = zw.Create("scripts/main.py")
	_, _ = w.Write([]byte(strings.Repeat("print(1)\n", 5000)))
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}
	return b.Bytes()
}

func hexSum(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func octet(r *http.Request) { r.Header.Set("Content-Type", "application/octet-stream") }

// minimalDetails 是只给作品 ID 的"网易上的作品详情"：读到了一份空的现状（不预填任何东西）。
type minimalDetails struct{}

func (minimalDetails) ReadItemDetail(_ context.Context, _ int64, _ string, itemID string) (json.RawMessage, error) {
	return json.RawMessage(`{"item_id":"` + itemID + `"}`), nil
}

// readBases 让后台读一轮现状（没接现状来源时接上 minimalDetails）：更新类的提交要读到过现状才能提交审批。
func (e *uploadsEnv) readBases() {
	e.t.Helper()
	if e.subs.Bases == nil {
		e.subs.Bases = minimalDetails{}
	}
	if _, err := e.subs.RunBaseReads(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *uploadsEnv) create(c *client, body map[string]any) submissionView {
	e.t.Helper()
	var v submissionView
	c.post("/api/submissions", body).wantStatus(http.StatusOK).decode(&v)
	return v
}

// put 传一片。
func (c *client) put(target string, data []byte) *response {
	c.h.t.Helper()
	return c.do(http.MethodPut, target, data, octet)
}

// uploadFile 走完整个上传：建会话、按 chunk 字节一片片传、结束。
func (e *uploadsEnv) uploadFile(c *client, sid int64, role string, name string, data []byte, chunk int) submissionFileView {
	e.t.Helper()
	var u uploadView
	c.post(fmt.Sprintf("/api/submissions/%d/uploads", sid), map[string]any{"role": role, "name": name, "size": len(data),
		"sha256": hexSum(data)}).wantStatus(http.StatusOK).decode(&u)
	for off := 0; off < len(data); off += chunk {
		end := min(off+chunk, len(data))
		var res chunkView
		c.put(fmt.Sprintf("/api/uploads/%s?offset=%d", u.UploadID, off), data[off:end]).wantStatus(http.StatusOK).decode(&res)
		if res.Received != int64(end) {
			e.t.Fatalf("偏移 %d：%+v", off, res)
		}
	}
	var f submissionFileView
	c.post("/api/uploads/"+u.UploadID+"/complete", nil).wantStatus(http.StatusOK).decode(&f)
	return f
}

// 成员的完整流程：建草稿 → 传资源包 → 填资料 → 提交审批 → 管理员批准（要身份确认）。
func TestSubmissionsHappyPath(t *testing.T) {
	e := newUploadsEnv(t)
	var opts submissionOptionsView
	e.m.get("/api/submissions/options").wantStatus(http.StatusOK).decode(&opts)
	if len(opts.Accounts) != 1 || len(opts.Listings) != 2 || opts.Listings[0].ComponentName != "齿轮工坊" {
		t.Fatalf("options：%+v", opts)
	}
	v := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	if v.State != "draft" || v.Form == nil || v.Limits == nil || v.Limits.ChunkSize != 2<<20 || v.Limits.Files["package"] != 200<<20 ||
		v.Limits.Submission != 300<<20 || v.Limits.Used != 0 || v.Limits.DetailImages != 20 || v.Limits.MaxChunkSize != 4<<20 ||
		v.Slots == nil || len(*v.Slots) != 0 || !v.Can.Edit || strings.Join(v.Blockers, ",") != "item_name,info,package" {
		t.Fatalf("草稿：%+v", v)
	}
	data := zipData(t)
	f := e.uploadFile(e.m, v.ID, "package", "组件.mcpack", data, 7000)
	if f.SHA256 != hexSum(data) || f.ContentType != "application/zip" || f.SubmissionRevision != v.Revision+1 ||
		!strings.Contains(string(f.Meta), `"manifests":[{"path":"manifest.json","name":"包"`) {
		t.Fatalf("文件：%+v %s", f, f.Meta)
	}
	e.m.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": f.SubmissionRevision,
		"form": map[string]any{"item_name": "齿轮工坊", "info": `<p style="x">介绍<script>x</script></p>`, "extra": []int{1}}}).
		wantStatus(http.StatusOK).decode(&v)
	if form := *v.Form; string(form["info"]) != `"<p>介绍</p>"` || string(form["extra"]) != "[1]" || v.Title != "齿轮工坊" {
		t.Fatalf("资料：%v", v.Form)
	}
	e.m.post(fmt.Sprintf("/api/submissions/%d/submit", v.ID), map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	if v.State != "pending" || v.ContentDigest == "" || v.Can.Edit || !v.Can.Withdraw {
		t.Fatalf("提交审批：%+v", v)
	}
	// 管理员看得到；批准要身份确认，没确认时什么都没改。
	var list submissionPageView
	e.b.get("/api/submissions?state=pending").wantStatus(http.StatusOK).decode(&list)
	if len(list.Items) != 1 || !list.Items[0].Can.Approve || list.Items[0].Form != nil || list.Items[0].CreatorName != "walter" ||
		*list.Items[0].CreatedBy != e.member.ID {
		t.Fatalf("列表：%+v", list)
	}
	path := fmt.Sprintf("/api/submissions/%d/approve", v.ID)
	e.b.post(path, map[string]any{"revision": v.Revision}).wantError(http.StatusForbidden, "reauth_required")
	e.b.reauth(e.boss)
	e.b.post(path, map[string]any{"revision": v.Revision, "note": "可以"}).wantStatus(http.StatusOK).decode(&v)
	if v.State != "approved" || v.ReviewNote != "可以" || v.ReviewedBy == nil || *v.ReviewedBy != e.boss.ID || v.ReviewerName != "frank" {
		t.Fatalf("批准：%+v", v)
	}
	if n := len(e.auditOf("frank", submissions.ActionApproved)); n != 1 {
		t.Fatalf("批准的审计：%d", n)
	}
}

// 权限：没有上传权限的 403；看不到别人的提交和文件（404，和不存在一样）；update 选了看不到的上架项 404；成员不能批准。
func TestSubmissionsPermissions(t *testing.T) {
	e := newUploadsEnv(t)
	viewer := e.makeUser("viewer", userOpts{roles: []string{"viewer"}})
	vc := e.loggedIn(viewer)
	vc.get("/api/submissions").wantError(http.StatusForbidden, "forbidden")
	vc.post("/api/submissions", map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}).wantError(http.StatusForbidden, "forbidden")
	vc.get("/api/submissions/options").wantError(http.StatusForbidden, "forbidden")

	v := e.create(e.m, map[string]any{"kind": "update", "account_id": 1, "platform": "pe", "listing_id": e.listingID(e.comp, "pe")})
	f := e.uploadFile(e.m, v.ID, "proof", "证明.png", pngData(t, 8, 8), 1<<20)
	e.m2.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantError(http.StatusNotFound, "not_found")
	e.m2.get(fmt.Sprintf("/api/submissions/%d", v.ID+100)).wantError(http.StatusNotFound, "not_found")
	e.m2.get(fmt.Sprintf("/api/submissions/%d/files/%d/content", v.ID, f.ID)).wantError(http.StatusNotFound, "not_found")
	e.m2.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": 1, "form": map[string]any{}}).
		wantError(http.StatusNotFound, "not_found")
	var list submissionPageView
	e.m2.get("/api/submissions").wantStatus(http.StatusOK).decode(&list)
	if len(list.Items) != 0 {
		t.Fatalf("看不到别人的：%+v", list.Items)
	}
	// 司马某在流水里看不到「别人的」以外……他什么都看不到：选小明负责的组件 404，options 里也没有。
	e.m2.post("/api/submissions", map[string]any{"kind": "update", "account_id": 1, "platform": "pe",
		"listing_id": e.listingID(e.comp, "pc")}).wantError(http.StatusNotFound, "not_found")
	var opts submissionOptionsView
	e.m2.get("/api/submissions/options").wantStatus(http.StatusOK).decode(&opts)
	if len(opts.Listings) != 0 || len(opts.Accounts) != 1 {
		t.Fatalf("options：%+v", opts)
	}
	// 管理员看得到、能取文件，但不是提交人，不能改。
	e.b.get(fmt.Sprintf("/api/submissions/%d/files/%d/content", v.ID, f.ID)).wantStatus(http.StatusOK)
	e.b.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": v.Revision, "form": map[string]any{}}).
		wantError(http.StatusForbidden, "forbidden")
	// 成员不能批准、退回。
	e.m.post(fmt.Sprintf("/api/submissions/%d/approve", v.ID), map[string]any{"revision": 1}).wantError(http.StatusForbidden, "forbidden")
	e.m.post(fmt.Sprintf("/api/submissions/%d/return", v.ID), map[string]any{"revision": 1, "note": "x"}).
		wantError(http.StatusForbidden, "forbidden")
	// 同一个上架项再建：409。
	e.m.post("/api/submissions", map[string]any{"kind": "update", "account_id": 1, "platform": "pe",
		"listing_id": e.listingID(e.comp, "pe")}).wantError(http.StatusConflict, "submission_open")
}

// 取文件：Content-Type 用认出来的类型；nosniff、沙箱 CSP、private no-store；图片 inline、资源包 attachment、download=1 都是
// attachment；文件名按 RFC 5987；支持 Range。
func TestSubmissionFileContent(t *testing.T) {
	e := newUploadsEnv(t)
	v := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	img := pngData(t, 16, 16)
	fi := e.uploadFile(e.m, v.ID, "detail_image", "插图 \"1\".png", img, 1<<20)
	pkg := zipData(t)
	fp := e.uploadFile(e.m, v.ID, "package", "包.zip", pkg, 1<<20)
	url := func(f submissionFileView) string {
		return fmt.Sprintf("/api/submissions/%d/files/%d/content", v.ID, f.ID)
	}

	r := e.m.get(url(fi)).wantStatus(http.StatusOK)
	if !bytes.Equal(r.body, img) {
		t.Fatal("内容不对")
	}
	for k, want := range map[string]string{
		"Content-Type":            "image/png",
		"X-Content-Type-Options":  "nosniff",
		"Content-Security-Policy": "sandbox; default-src 'none'",
		"Cache-Control":           "private, no-store",
		"Content-Disposition":     `inline; filename="__ _1_.png"; filename*=UTF-8''%E6%8F%92%E5%9B%BE%20%221%22.png`,
	} {
		if got := r.header.Get(k); got != want {
			t.Errorf("%s = %q，want %q", k, got, want)
		}
	}
	r = e.m.get(url(fp)).wantStatus(http.StatusOK)
	if r.header.Get("Content-Type") != "application/zip" || !strings.HasPrefix(r.header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("资源包：%v", r.header)
	}
	r = e.m.get(url(fi) + "?download=1").wantStatus(http.StatusOK)
	if !strings.HasPrefix(r.header.Get("Content-Disposition"), "attachment;") {
		t.Fatalf("download=1：%v", r.header.Get("Content-Disposition"))
	}
	// Range。
	r = e.m.get(url(fp), func(req *http.Request) { req.Header.Set("Range", "bytes=10-19") }).wantStatus(http.StatusPartialContent)
	if !bytes.Equal(r.body, pkg[10:20]) || r.header.Get("Content-Range") != fmt.Sprintf("bytes 10-19/%d", len(pkg)) ||
		r.header.Get("Cache-Control") != "private, no-store" {
		t.Fatalf("Range：%q %v", r.body, r.header)
	}
	r = e.m.get(url(fp), func(req *http.Request) { req.Header.Set("Range", fmt.Sprintf("bytes=%d-", len(pkg)-5)) }).
		wantStatus(http.StatusPartialContent)
	if !bytes.Equal(r.body, pkg[len(pkg)-5:]) {
		t.Fatal("后缀 Range")
	}
	e.m.get(fmt.Sprintf("/api/submissions/%d/files/abc/content", v.ID)).wantError(http.StatusNotFound, "not_found")
	e.m.get(fmt.Sprintf("/api/submissions/%d/files/%d/content", v.ID, fi.ID+50)).wantError(http.StatusNotFound, "not_found")
}

// 传一片：原始字节；偏移不对 409 带 received；一片超过 4 MiB 413；不是 octet-stream 415；空的 400；不是自己的会话 404；
// 没传完就结束 409 带 received；不合格 422 file_rejected。
func TestChunkEndpoint(t *testing.T) {
	e := newUploadsEnv(t)
	v := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	var u uploadView
	e.m.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "package", "name": "a.zip", "size": 9 << 20}).
		wantStatus(http.StatusOK).decode(&u)
	if u.Received != 0 || u.ChunkSize != 2<<20 || u.MaxChunkSize != 4<<20 || len(u.UploadID) != 43 {
		t.Fatalf("会话：%+v", u)
	}
	base := "/api/uploads/" + u.UploadID
	var body map[string]any
	r := e.m.put(base+"?offset=5", []byte("abc")).wantStatus(http.StatusConflict)
	r.decode(&body)
	if body["code"] != "upload_offset" || body["received"] != float64(0) {
		t.Fatalf("偏移不对：%s", r.body)
	}
	e.m.put(base+"?offset=0", make([]byte, 4<<20+1)).wantError(http.StatusRequestEntityTooLarge, "chunk_too_large")
	// 请求体比放宽后的上限还大：在读的时候就截断，同样 413。
	e.m.put(base+"?offset=0", make([]byte, 5<<20)).wantError(http.StatusRequestEntityTooLarge, "chunk_too_large")
	e.m.do(http.MethodPut, base+"?offset=0", []byte("x")).wantError(http.StatusUnsupportedMediaType, "unsupported_media_type")
	e.m.put(base+"?offset=0", []byte{}).wantError(http.StatusBadRequest, "empty_chunk")
	e.m.put(base+"?offset=-1", []byte("x")).wantError(http.StatusBadRequest, "invalid_input")
	e.m.put(base, []byte("x")).wantError(http.StatusBadRequest, "invalid_input")
	e.m2.put(base+"?offset=0", []byte("x")).wantError(http.StatusNotFound, "not_found")
	// 正好 4 MiB 的一片收下（请求体上限单独放宽了）。
	var res chunkView
	e.m.put(base+"?offset=0", make([]byte, 4<<20)).wantStatus(http.StatusOK).decode(&res)
	if res.Received != 4<<20 || res.Size != 9<<20 {
		t.Fatalf("%+v", res)
	}
	var st uploadView
	e.m.get(base).wantStatus(http.StatusOK).decode(&st)
	if st.Received != 4<<20 {
		t.Fatalf("进度：%+v", st)
	}
	r = e.m.post(base+"/complete", nil).wantStatus(http.StatusConflict)
	r.decode(&body)
	if body["code"] != "upload_incomplete" || body["received"] != float64(4<<20) {
		t.Fatalf("没传完：%s", r.body)
	}
	e.m.put(fmt.Sprintf("%s?offset=%d", base, 4<<20), make([]byte, 4<<20)).wantStatus(http.StatusOK)
	e.m.put(fmt.Sprintf("%s?offset=%d", base, 8<<20), make([]byte, 1<<20)).wantStatus(http.StatusOK)
	e.m.post(base+"/complete", nil).wantError(http.StatusUnprocessableEntity, "file_rejected")
	e.m.get(base).wantError(http.StatusNotFound, "not_found")
	// 放弃。
	e.m.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "proof", "name": "a.png", "size": 10}).
		wantStatus(http.StatusOK).decode(&u)
	e.m.delete("/api/uploads/" + u.UploadID).wantStatus(http.StatusOK)
	e.m.get("/api/uploads/"+u.UploadID).wantError(http.StatusNotFound, "not_found")
	// 建会话时按声明的大小挡。
	e.m.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "video", "name": "a.mp4", "size": 51 << 20}).
		wantError(http.StatusRequestEntityTooLarge, "file_too_large")
	e.m.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "package", "name": "a.exe", "size": 1}).
		wantError(http.StatusBadRequest, "bad_file_type")
	e.m.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "nope", "name": "a.png", "size": 1}).
		wantError(http.StatusBadRequest, "invalid_input")
}

// 并发上限：同一个用户已有一片在传时 429 upload_busy（带 Retry-After）；传一片不按普通写请求限速，别的写请求照样限速。
func TestChunkConcurrencyAndWriteLimit(t *testing.T) {
	e := newUploadsEnv(t, withDeps(func(d *Deps) { d.WriteBurst, d.WriteRefill = 4, 0.001 }))
	v := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"}) // 写请求 1
	var u uploadView
	e.m.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "package", "name": "a.zip", "size": 1 << 20}).
		wantStatus(http.StatusOK).decode(&u) // 写请求 2
	release, err := e.subs.Gate.Acquire(e.member.ID)
	if err != nil {
		t.Fatal(err)
	}
	e.m.put("/api/uploads/"+u.UploadID+"?offset=0", []byte("x")).wantError(http.StatusTooManyRequests, "upload_busy")
	release()
	// 别的用户占着两个名额：全站满了。
	r1, _ := e.subs.Gate.Acquire(e.member2.ID)
	r2, _ := e.subs.Gate.Acquire(e.boss.ID)
	e.m.put("/api/uploads/"+u.UploadID+"?offset=0", []byte("x")).wantError(http.StatusTooManyRequests, "upload_busy")
	r1()
	r2()
	// 二十片：不占写请求的额度。
	for i := 0; i < 20; i++ {
		e.m.put(fmt.Sprintf("/api/uploads/%s?offset=%d", u.UploadID, i*100), make([]byte, 100)).wantStatus(http.StatusOK)
	}
	e.m.delete("/api/uploads/" + u.UploadID).wantStatus(http.StatusOK) // 写请求 3
	e.m.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": v.Revision, "form": map[string]any{}}).
		wantStatus(http.StatusOK) // 写请求 4
	e.m.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": v.Revision, "form": map[string]any{}}).
		wantError(http.StatusTooManyRequests, "rate_limited")
}

// 待处理事项：有审批权的看到待审批的份数，提交人看到自己被退回的份数；通知：提交审批后发"新的待审批提交"，退回发带意见的。
func TestSubmissionTodosAndNotifications(t *testing.T) {
	e := newUploadsEnv(t)
	v := e.create(e.m, map[string]any{"kind": "update", "account_id": 1, "platform": "pe", "listing_id": e.listingID(e.comp, "pe")})
	e.readBases()
	e.m.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": v.Revision,
		"form": map[string]any{"info": "<p>修了问题</p>", "update_summary": "修复"}}).wantStatus(http.StatusOK).decode(&v)
	e.m.post(fmt.Sprintf("/api/submissions/%d/submit", v.ID), map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)

	todos := func(c *client) map[string]int {
		var list []map[string]any
		c.get("/api/overview/todos").wantStatus(http.StatusOK).decode(&list)
		out := map[string]int{}
		for _, td := range list {
			if k := td["kind"].(string); strings.HasPrefix(k, "submissions_") {
				out[k] = int(td["count"].(float64))
				if len(td) != 2 {
					t.Fatalf("只带 kind 和 count：%v", td)
				}
			}
		}
		return out
	}
	if got := todos(e.b); got["submissions_pending"] != 1 || len(got) != 1 {
		t.Fatalf("管理员：%v", got)
	}
	if got := todos(e.m); len(got) != 0 {
		t.Fatalf("成员：%v", got)
	}
	e.b.post(fmt.Sprintf("/api/submissions/%d/return", v.ID), map[string]any{"revision": v.Revision, "note": strings.Repeat("改", 120)}).
		wantStatus(http.StatusOK)
	if got := todos(e.m); got["submissions_returned"] != 1 {
		t.Fatalf("成员被退回：%v", got)
	}
	if got := todos(e.m2); len(got) != 0 {
		t.Fatalf("别的成员：%v", got)
	}
	if got := todos(e.b); len(got) != 0 {
		t.Fatalf("管理员没有待审批的了：%v", got)
	}
	// 退回之前那件"待审批"还没发出去，撤掉了；退回的那件等合并时间到了发出去。
	e.clock.Advance(2 * time.Minute)
	if err := e.notes.Evaluate(e.ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := e.conn.Query(`SELECT kind, payload FROM notifications ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	var payload string
	for rows.Next() {
		var k, p string
		_ = rows.Scan(&k, &p)
		kinds = append(kinds, k)
		payload = p
	}
	rows.Close()
	if strings.Join(kinds, ",") != notify.KindSubmissionReturned {
		t.Fatalf("通知：%v", kinds)
	}
	text := notify.QQText(notify.Notification{Kind: notify.KindSubmissionReturned, Items: []notify.Item{{SubmissionID: v.ID,
		ComponentName: "齿轮工坊", Submitter: "walter", Note: strings.Repeat("改", 120)}}})
	if !strings.Contains(text, "「齿轮工坊」（walter提交）：已退回。意见："+strings.Repeat("改", 100)+"…") ||
		!strings.Contains(payload, `"submission_id":`+strconv.FormatInt(v.ID, 10)) {
		t.Fatalf("QQ 文字：%s\n内容：%s", text, payload)
	}
}
