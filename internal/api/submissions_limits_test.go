package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"arris/internal/submissions"
)

// 评审修复（b40）在接口层的部分：列表不带 meta 和 sha256、一页的体积有上限；撤销已批准的要身份确认；下载的并发上限；
// 传一片按最低速率判死（真的连接上测）；options 不给看不到的提交编号；uploads.view.all 不放开"能更新哪些"。

// 构造最坏的一页：50 份提交，每份 54 个文件（资源包、视频、封面、证明、30 张宣传图、20 张详情插图），文件名都是 200 个字、
// meta 都是 64 KiB，审批意见 1000 个字。列表的回答不带 meta、sha256，整页有上限。
func TestSubmissionListPageIsBounded(t *testing.T) {
	e := newUploadsEnv(t)
	long := strings.Repeat("长", submissions.MaxFileNameRunes)
	meta := `{"entries":1,"pad":"` + strings.Repeat("x", submissions.MaxMetaBytes-40) + `"}`
	digest := strings.Repeat("0", 64)
	for i := 0; i < submissions.MaxListLimit+5; i++ {
		res, err := e.conn.Exec(`INSERT INTO submissions (kind, account_id, platform, title, initial_form_digest, state, created_by,
			review_note, created_at, updated_at) VALUES ('new', 1, 'pe', ?, ?, 'draft', ?, ?, 0, 0)`,
			strings.Repeat("名", submissions.MaxTitleRunes), digest, e.member.ID, strings.Repeat("意", submissions.MaxNoteRunes))
		if err != nil {
			t.Fatal(err)
		}
		sid, _ := res.LastInsertId()
		add := func(role string, slot any) {
			if _, err := e.conn.Exec(`INSERT INTO submission_files (submission_id, role, slot, name, size, sha256, content_type, meta,
				path, uploaded_at) VALUES (?, ?, ?, ?, 1, ?, 'image/png', ?, 'x', 0)`, sid, role, slot, long, digest, meta); err != nil {
				t.Fatal(err)
			}
		}
		for _, role := range []string{"package", "video", "video_cover", "proof"} {
			add(role, nil)
		}
		for k := 0; k < submissions.MaxImagesPerSubmission; k++ {
			add("image", k)
		}
		for k := 0; k < submissions.MaxDetailImages; k++ {
			add("detail_image", nil)
		}
	}
	r := e.b.get("/api/submissions").wantStatus(http.StatusOK)
	var page submissionPageView
	r.decode(&page)
	if len(page.Items) != submissions.MaxListLimit || len(page.Items[0].Files) != 54 {
		t.Fatalf("一页 %d 份、每份 %d 个文件", len(page.Items), len(page.Items[0].Files))
	}
	if bytes.Contains(r.body, []byte(`"meta"`)) || bytes.Contains(r.body, []byte(`"sha256"`)) {
		t.Fatal("列表里的文件不带 meta、sha256")
	}
	const bound = 3 << 20
	if len(r.body) > bound {
		t.Fatalf("一页 %d 字节，上限 %d", len(r.body), bound)
	}
	t.Logf("最坏的一页 %d KiB", len(r.body)>>10)
	e.b.get("/api/submissions?limit=51").wantError(http.StatusBadRequest, "invalid_input")
	// 详情照旧全带。
	var d submissionView
	e.b.get(fmt.Sprintf("/api/submissions/%d", page.Items[0].ID)).wantStatus(http.StatusOK).decode(&d)
	if d.Files[0].SHA256 != digest || len(d.Files[0].Meta) == 0 {
		t.Fatalf("详情的文件：%+v", d.Files[0])
	}
}

// 评审 L1：撤销已批准的要身份确认，确认之前什么都不改；补充：审批人撤销别人的提交不管哪个状态都要写原因。
func TestCancelApprovedNeedsReauth(t *testing.T) {
	e := newUploadsEnv(t)
	v := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	e.uploadFile(e.m, v.ID, "package", "a.zip", zipData(t), 1<<20)
	e.m.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantStatus(http.StatusOK).decode(&v)
	e.m.patch(fmt.Sprintf("/api/submissions/%d", v.ID), map[string]any{"revision": v.Revision,
		"form": map[string]any{"item_name": "作品", "info": "<p>介绍</p>"}}).wantStatus(http.StatusOK).decode(&v)
	// 审批人撤销别人的草稿：不写原因 400。
	e.b.post(fmt.Sprintf("/api/submissions/%d/cancel", v.ID), map[string]any{"revision": v.Revision}).
		wantError(http.StatusBadRequest, "note_required")
	e.m.post(fmt.Sprintf("/api/submissions/%d/submit", v.ID), map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	e.b.reauth(e.boss)
	e.b.post(fmt.Sprintf("/api/submissions/%d/approve", v.ID), map[string]any{"revision": v.Revision}).wantStatus(http.StatusOK).decode(&v)
	fresh := e.loggedIn(e.boss) // 新的会话，没做过身份确认
	path := fmt.Sprintf("/api/submissions/%d/cancel", v.ID)
	// 联调：不用确认身份就能判定的先回答（没写原因、revision 不对），不先要身份确认。
	fresh.post(path, map[string]any{"revision": v.Revision}).wantError(http.StatusBadRequest, "note_required")
	fresh.post(path, map[string]any{"revision": v.Revision + 9, "note": "不要了"}).wantError(http.StatusConflict, "revision_conflict")
	fresh.post(path, map[string]any{"revision": v.Revision, "note": "不要了"}).wantError(http.StatusForbidden, "reauth_required")
	var cur submissionView
	fresh.get(fmt.Sprintf("/api/submissions/%d", v.ID)).wantStatus(http.StatusOK).decode(&cur)
	if cur.State != "approved" || cur.Revision != v.Revision || !cur.Can.CancelNeedsNote {
		t.Fatalf("确认之前什么都不该改：%+v", cur)
	}
	fresh.reauth(e.boss)
	fresh.post(path, map[string]any{"revision": v.Revision}).wantError(http.StatusBadRequest, "note_required")
	fresh.post(path, map[string]any{"revision": v.Revision, "note": "不要了"}).wantStatus(http.StatusOK).decode(&cur)
	if cur.State != "cancelled" || cur.ReviewNote != "不要了" {
		t.Fatalf("%+v", cur)
	}
	// 提交人撤销自己的：不用写原因。
	own := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	e.m.post(fmt.Sprintf("/api/submissions/%d/cancel", own.ID), map[string]any{"revision": own.Revision}).wantStatus(http.StatusOK)
}

// 评审 L4、复查 N2：资源包、视频每人同时最多 4 个，第 5 个 429 download_busy（带 Retry-After）；放回之后又能取。图片不占
// 名额：4 个大文件正在取的时候，同一个人同时取 40 张图（走真的连接）都是 200。
func TestDownloadConcurrencyLimit(t *testing.T) {
	e := newUploadsEnv(t)
	v := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	pkg := e.uploadFile(e.m, v.ID, "package", "a.zip", zipData(t), 1<<20)
	var images []string
	for _, f := range []submissionFileView{
		e.uploadFile(e.m, v.ID, "proof", "p.png", pngData(t, 8, 8), 1<<20),
		e.uploadFile(e.m, v.ID, "detail_image", "d1.png", pngData(t, 16, 16), 1<<20),
		e.uploadFile(e.m, v.ID, "detail_image", "d2.png", pngData(t, 32, 32), 1<<20),
	} {
		images = append(images, fmt.Sprintf("/api/submissions/%d/files/%d/content", v.ID, f.ID))
	}
	url := fmt.Sprintf("/api/submissions/%d/files/%d/content", v.ID, pkg.ID)
	// 4 个资源包正在取（直接占住名额，模拟还没下完的 4 个）：第 5 个 429。
	var releases []func()
	for i := 0; i < submissions.MaxDownloadsPerUser; i++ {
		r, err := e.subs.Downloads.Acquire(e.member.ID)
		if err != nil {
			t.Fatal(err)
		}
		releases = append(releases, r)
	}
	r := e.m.get(url).wantStatus(http.StatusTooManyRequests)
	var body map[string]any
	r.decode(&body)
	if body["code"] != "download_busy" || body["retry_after"] == nil || r.header.Get("Retry-After") == "" {
		t.Fatalf("%s %v", r.body, r.header)
	}

	// 这时同时取 40 张图：都是 200，内容完整。
	ts := httptest.NewServer(e.srv)
	defer ts.Close()
	type result struct {
		status int
		n      int
		err    error
	}
	results := make(chan result, 40)
	for i := 0; i < 40; i++ {
		go func(i int) {
			req, _ := http.NewRequest(http.MethodGet, ts.URL+images[i%len(images)], nil)
			req.Header.Set("Cookie", e.cfg.SessionCookieName()+"="+e.m.token)
			res, err := ts.Client().Do(req)
			if err != nil {
				results <- result{err: err}
				return
			}
			raw, err := io.ReadAll(res.Body)
			res.Body.Close()
			results <- result{status: res.StatusCode, n: len(raw), err: err}
		}(i)
	}
	for i := 0; i < 40; i++ {
		if got := <-results; got.err != nil || got.status != http.StatusOK || got.n == 0 {
			t.Fatalf("第 %d 张图：%+v", i, got)
		}
	}

	e.b.get(url).wantStatus(http.StatusOK) // 别人不受影响
	releases[0]()
	e.m.get(url).wantStatus(http.StatusOK)
	// 取完了名额自己放回：再取 3 次都行。
	for i := 0; i < 3; i++ {
		e.m.get(url).wantStatus(http.StatusOK)
	}
}

// 复查 N3：正常的慢线路不被误杀。按比例缩小时间（chunkIdle 从 10 秒缩成 1 秒，速率跟着乘 10）：两个人同时各传一片最坏的
// 4 MiB，每片约 175 KB/s × 10，都收下；比最低速率（32 KiB/s × 10）还慢的照样断开。
func TestChunkNormalSlowLineNotKilled(t *testing.T) {
	e := newUploadsEnv(t)
	e.srv.chunkIdle = time.Second
	ts := httptest.NewServer(e.srv)
	defer ts.Close()
	begin := func(c *client) uploadView {
		v := e.create(c, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
		var u uploadView
		c.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "package", "name": "a.zip", "size": 8 << 20}).
			wantStatus(http.StatusOK).decode(&u)
		return u
	}
	// drip 按每 every 发 64 KiB 的节奏发 n 字节（发完关上）。
	drip := func(n int, every time.Duration) io.Reader {
		pr, pw := io.Pipe()
		go func() {
			for sent := 0; sent < n; sent += 64 << 10 {
				if _, err := pw.Write(make([]byte, min(64<<10, n-sent))); err != nil {
					return
				}
				time.Sleep(every)
			}
			pw.Close()
		}()
		return pr
	}
	put := func(c *client, u uploadView, offset int64, body io.Reader) (int, string) {
		req, _ := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/api/uploads/%s?offset=%d", ts.URL, u.UploadID, offset), body)
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Cookie", e.cfg.SessionCookieName()+"="+c.token)
		req.Header.Set("X-CSRF-Token", c.csrf)
		res, err := ts.Client().Do(req)
		if err != nil {
			return 0, err.Error()
		}
		raw, _ := io.ReadAll(res.Body)
		res.Body.Close()
		return res.StatusCode, string(raw)
	}
	// 175 KB/s × 10 ≈ 每 37 毫秒 64 KiB。
	const slowLine = 37 * time.Millisecond
	u1, u2 := begin(e.m), begin(e.m2)
	type result struct {
		status int
		body   string
	}
	done := make(chan result, 2)
	start := time.Now()
	for _, x := range []struct {
		c *client
		u uploadView
	}{{e.m, u1}, {e.m2, u2}} {
		go func() {
			status, body := put(x.c, x.u, 0, drip(4<<20, slowLine))
			done <- result{status, body}
		}()
	}
	for i := 0; i < 2; i++ {
		if got := <-done; got.status != http.StatusOK || !strings.Contains(got.body, fmt.Sprintf(`"received":%d`, 4<<20)) {
			t.Fatalf("慢线路被误杀：%+v", got)
		}
	}
	t.Logf("两片 4 MiB 同时传完用了 %v", time.Since(start))
	// 每 400 毫秒 64 KiB（160 KiB/s，最低速率按比例是 320 KiB/s）：1 秒里收不满一块，断开（400 upload_interrupted；客户端
	// 也可能只看到连接断了），这一片没收下。
	status, body := put(e.m, u1, 4<<20, drip(4<<20, 400*time.Millisecond))
	if status != 0 && (status != http.StatusBadRequest || !strings.Contains(body, "upload_interrupted")) {
		t.Fatalf("太慢的：%d %s", status, body)
	}
	var st uploadView
	e.m.get("/api/uploads/" + u1.UploadID).wantStatus(http.StatusOK).decode(&st)
	if st.Received != 4<<20 {
		t.Fatalf("太慢的那一片不该收下：%d", st.Received)
	}
}

// 评审 L5、L6：options 里别人那份提交只给 has_open_submission、不给编号；uploads.view.all 不放开"能更新哪些"。
func TestOptionsAndUpdateScope(t *testing.T) {
	e := newUploadsEnv(t)
	listing := e.listingID(e.comp, "pe")
	v := e.create(e.m, map[string]any{"kind": "update", "account_id": 1, "platform": "pe", "listing_id": listing})
	e.grant(e.member2.ID, e.comp) // 司马某也能在流水里看到这个组件
	find := func(c *client) optionListingView {
		var o submissionOptionsView
		c.get("/api/submissions/options").wantStatus(http.StatusOK).decode(&o)
		for _, l := range o.Listings {
			if l.ID == listing {
				return l
			}
		}
		t.Fatal("options 里没有这个上架项")
		return optionListingView{}
	}
	if l := find(e.m2); !l.HasOpenSubmission || l.OpenSubmissionID != nil {
		t.Fatalf("别人的那份：%+v", l)
	}
	if l := find(e.m); !l.HasOpenSubmission || l.OpenSubmissionID == nil || *l.OpenSubmissionID != v.ID {
		t.Fatalf("自己的那份：%+v", l)
	}
	// 只有 uploads.view.all（加上提交权限）、在流水里什么都看不到的人：不能为别人的组件建更新。
	watcher := e.makeUser("watcher", userOpts{nodes: []string{"uploads.submit", "uploads.view.all"}})
	wc := e.loggedIn(watcher)
	wc.post("/api/submissions", map[string]any{"kind": "update", "account_id": 1, "platform": "pe",
		"listing_id": e.listingID(e.other, "pe")}).wantError(http.StatusNotFound, "not_found")
	var o submissionOptionsView
	wc.get("/api/submissions/options").wantStatus(http.StatusOK).decode(&o)
	if len(o.Listings) != 0 {
		t.Fatalf("view.all 不放开能更新的上架项：%+v", o.Listings)
	}
}

// 评审 L3：传一片按最低速率判死。走真的连接（httptest.NewServer）：稳定的慢速请求体照常收下；停住不发的，在 chunkIdle 之后
// 回 400 upload_interrupted，这一片不收、名额马上放掉。
func TestChunkMinimumRate(t *testing.T) {
	e := newUploadsEnv(t)
	e.srv.chunkIdle = time.Second
	ts := httptest.NewServer(e.srv)
	defer ts.Close()
	v := e.create(e.m, map[string]any{"kind": "new", "account_id": 1, "platform": "pe"})
	var u uploadView
	e.m.post(fmt.Sprintf("/api/submissions/%d/uploads", v.ID), map[string]any{"role": "package", "name": "a.zip", "size": 4 << 20}).
		wantStatus(http.StatusOK).decode(&u)
	put := func(offset int64, body io.Reader) (*http.Response, error) {
		req, err := http.NewRequest(http.MethodPut, fmt.Sprintf("%s/api/uploads/%s?offset=%d", ts.URL, u.UploadID, offset), body)
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Content-Type", "application/octet-stream")
		req.Header.Set("Cookie", e.cfg.SessionCookieName()+"="+e.m.token)
		req.Header.Set("X-CSRF-Token", e.m.csrf)
		return ts.Client().Do(req)
	}
	// 慢但稳：每 100 毫秒 64 KiB（约 640 KB/s 的十分之一的节奏），一共 8 块。
	pr, pw := io.Pipe()
	go func() {
		for i := 0; i < 8; i++ {
			if _, err := pw.Write(make([]byte, 64<<10)); err != nil {
				return
			}
			time.Sleep(100 * time.Millisecond)
		}
		pw.Close()
	}()
	res, err := put(0, pr)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := io.ReadAll(res.Body)
	res.Body.Close()
	if res.StatusCode != http.StatusOK || !strings.Contains(string(raw), fmt.Sprintf(`"received":%d`, 8*64<<10)) {
		t.Fatalf("慢但稳的请求体：%d %s", res.StatusCode, raw)
	}
	// 发一点就停住：1 秒之后服务端不再等，回 400；名额放掉了、这一片没收下。
	pr, pw = io.Pipe()
	start := time.Now()
	type result struct {
		res *http.Response
		err error
	}
	done := make(chan result, 1)
	go func() {
		res, err := put(8*64<<10, pr)
		done <- result{res, err}
	}()
	if _, err := pw.Write(make([]byte, 10<<10)); err != nil {
		t.Fatal(err)
	}
	var got result
	select {
	case got = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("停住的请求体 10 秒还没断")
	}
	pw.CloseWithError(io.ErrClosedPipe)
	if elapsed := time.Since(start); elapsed > 6*time.Second {
		t.Fatalf("断得太慢：%v", elapsed)
	}
	if got.err == nil {
		raw, _ := io.ReadAll(got.res.Body)
		got.res.Body.Close()
		var body errBody
		_ = json.Unmarshal(raw, &body)
		if got.res.StatusCode != http.StatusBadRequest || body.Code != "upload_interrupted" {
			t.Fatalf("停住的请求体：%d %s", got.res.StatusCode, raw)
		}
	}
	// 名额已经放掉：同一个人马上能传下一片（不是 429），从没收下的地方续。
	var st uploadView
	e.m.get("/api/uploads/" + u.UploadID).wantStatus(http.StatusOK).decode(&st)
	if st.Received != 8*64<<10 {
		t.Fatalf("停住的那一片不该收下：%d", st.Received)
	}
	if res, err := put(st.Received, bytes.NewReader(make([]byte, 1000))); err != nil || res.StatusCode != http.StatusOK {
		t.Fatalf("名额应已放掉：%v %v", res, err)
	}
}

// minRateReader、minRateWriter 的续期：开始时设一次，之后每满一块续一次。
func TestMinRateDeadlines(t *testing.T) {
	var sets []time.Time
	now := time.Unix(1000, 0)
	rec := func(d time.Time) error { sets = append(sets, d); return nil }
	r := newMinRateReader(bytes.NewReader(make([]byte, 200<<10)), rec, 10*time.Second, 64<<10)
	r.now = func() time.Time { return now }
	buf := make([]byte, 16<<10)
	for i := 0; i < 3; i++ { // 48 KiB：只有开始时那一次
		_, _ = r.Read(buf)
	}
	if len(sets) != 1 || !sets[0].Equal(now.Add(10*time.Second)) {
		t.Fatalf("读：%v", sets)
	}
	now = now.Add(5 * time.Second)
	_, _ = r.Read(buf) // 满 64 KiB：续到现在 + 10 秒
	if len(sets) != 2 || !sets[1].Equal(now.Add(10*time.Second)) {
		t.Fatalf("读满一块：%v", sets)
	}
	sets = nil
	w := newMinRateWriter(httptest.NewRecorder(), rec, 30*time.Second, 480<<10)
	w.now = func() time.Time { return now }
	w.WriteHeader(http.StatusOK)
	for i := 0; i < 14; i++ { // 14 × 32 KiB = 448 KiB
		_, _ = w.Write(make([]byte, 32<<10))
	}
	if len(sets) != 1 {
		t.Fatalf("写：%v", sets)
	}
	_, _ = w.Write(make([]byte, 32<<10)) // 满 480 KiB
	if len(sets) != 2 {
		t.Fatalf("写满一块：%v", sets)
	}
}
