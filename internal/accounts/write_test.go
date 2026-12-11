package accounts

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/netease"
)

// 写作品只发一次：网易说未登录时账号标成失效、发事件，不自动重新登录、不重发（存了密码也不）；成功、被拒照样交回结果。
func TestWriteItemSendsOnce(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("主号")
	h.f.scriptAPI("/items/categories/pe/upload", apiReply{body: `{"status":"no_login","msg":"请先登录"}`})
	res, err := h.m.WriteItem(h.ctx, id, "", []byte(`{"item_name":"x"}`))
	if err != nil || res.Outcome != netease.WriteNotLoggedIn {
		t.Fatalf("%+v %v", res, err)
	}
	if got := h.f.names(); !slices.Equal(got, []string{"/items/categories/pe/upload"}) {
		t.Fatalf("请求：%v（不该自动重新登录、重发）", got)
	}
	if st := h.stored(id); st.state != StateExpired {
		t.Fatalf("账号 %+v", st)
	}
	if got := kinds(h.takeEvents()); !slices.Equal(got, []string{EventSessionExpired}) {
		t.Fatalf("事件 %v", got)
	}
	// 已经失效了：不发。
	h.f.reset()
	if _, err := h.m.WriteItem(h.ctx, id, "", []byte(`{}`)); !errors.Is(err, ErrWriteNotSent) || len(h.f.allCalls()) != 0 {
		t.Fatalf("%v %v", err, h.f.names())
	}

	id2 := h.withCookie("副号", "sess-2")
	h.f.scriptAPI("/items/categories/pe/4690000000000007885/update",
		apiReply{body: `{"status":"params error","msg":"","errors":{"info":["提交内容中含有非法字符: bad tag: b"]}}`})
	res, err = h.m.WriteItem(h.ctx, id2, "4690000000000007885", []byte(`{}`))
	if err != nil || res.Outcome != netease.WriteRejected || !strings.Contains(string(res.Errors), "bad tag") || h.f.count("/items/categories/pe/4690000000000007885/update") != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if !strings.Contains(h.f.find("/items/categories/pe/4690000000000007885/update")[0].cookie, "NTES_SESS=sess-2") {
		t.Fatal("没带登录 Cookie")
	}
	// 停用的账号：一个字节都不发。
	h.f.reset()
	if _, err := h.conn.Exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, id2); err != nil {
		t.Fatal(err)
	}
	if _, err := h.m.WriteItem(h.ctx, id2, "", []byte(`{}`)); !errors.Is(err, ErrWriteNotSent) || len(h.f.allCalls()) != 0 {
		t.Fatalf("%v %v", err, h.f.names())
	}
}

// 传文件不占账号的锁、不等限速（r10 L1）：账号的锁被别的请求（拉取、读现状）占着时照样传，传的时候拉取照样能拿到锁；同一个
// 账号同一时间只传一个文件（第二个等第一个传完）；不带登录 Cookie。
func TestUploadFileOutsideAccountLock(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("主号", "sess-1")
	var mu sync.Mutex
	var cookie, host string
	inFlight, maxInFlight := 0, 0
	release := make(chan struct{})
	arrived := make(chan struct{}, 4)
	files := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		cookie, host = r.Header.Get("Cookie"), r.Header.Get("X-Orig-Host")
		inFlight++
		maxInFlight = max(maxInFlight, inFlight)
		mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		arrived <- struct{}{}
		<-release
		mu.Lock()
		inFlight--
		mu.Unlock()
		w.Header().Set("X-Ntes-Signature", "SIG")
		_, _ = io.WriteString(w, `{"url": "https://x19.fp.ps.netease.com/file/a", "fsize": 1}`)
	}))
	t.Cleanup(files.Close)
	target, _ := url.Parse(files.URL)
	h.m.Client.FileHTTP = &http.Client{Transport: rewrite{base: files.Client().Transport, target: target}}
	h.m.MinInterval = DefaultMinInterval
	tok := &netease.FileToken{Token: "Policy T:e30=", URL: "https://fp.ps.netease.com/x19/file/new/", FileType: "image"}
	upload := func() (*netease.UploadResult, error) {
		return h.m.UploadFile(h.ctx, id, tok, netease.UploadFile{Name: "a.png", ContentType: "image/png", Body: strings.NewReader("x"), Size: 1})
	}
	// 账号的锁被占着：照样传。
	st := h.m.account(id)
	held, err := st.lock(h.ctx)
	if err != nil {
		t.Fatal(err)
	}
	before := len(h.clock.slept)
	type result struct {
		res *netease.UploadResult
		err error
	}
	done := make(chan result, 2)
	go func() { r, err := upload(); done <- result{r, err} }()
	<-arrived
	st.unlock(held)
	// 传的时候拉取照样能拿到锁。
	if held, err = st.lock(h.ctx); err != nil {
		t.Fatal(err)
	}
	st.unlock(held)
	// 同一个账号的第二个文件等第一个传完。
	go func() { r, err := upload(); done <- result{r, err} }()
	select {
	case <-arrived:
		t.Fatal("第一个没传完，第二个就到了文件服务器")
	case <-time.After(100 * time.Millisecond):
	}
	close(release)
	for range 2 {
		r := <-done
		if r.err != nil || r.res.Outcome != netease.WriteOK {
			t.Fatalf("%+v %v", r.res, r.err)
		}
	}
	mu.Lock()
	defer mu.Unlock()
	if cookie != "" || host != "fp.ps.netease.com" || maxInFlight != 1 {
		t.Fatalf("cookie=%q host=%q 同时在传 %d 个", cookie, host, maxInFlight)
	}
	if slept := h.clock.slept[before:]; len(slept) != 0 {
		t.Fatalf("上传前等了 %v（不该等开发者平台接口的限速）", slept)
	}
}

// rewrite 把请求转到测试服务器，原来的主机放进 X-Orig-Host。
type rewrite struct {
	base   http.RoundTripper
	target *url.URL
}

func (t rewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("X-Orig-Host", req.URL.Host)
	r.URL.Scheme, r.URL.Host, r.Host = t.target.Scheme, t.target.Host, t.target.Host
	return t.base.RoundTrip(r)
}

// 作品操作和写作品走同一条路：只发一次，网易说未登录时账号标成失效、不重新登录不重发；账号用不了时一个字节都不发。
func TestOperateWorkSendsOnce(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("主号")
	h.f.scriptAPI("/items/categories/pe/4690000000000007885/apply_review", apiReply{body: `{"status":"no_login","msg":"请先登录"}`})
	res, err := h.m.OperateWork(h.ctx, id, "4690000000000007885", netease.WorkApplyReview, []byte(`{}`))
	if err != nil || res.Outcome != netease.WriteNotLoggedIn {
		t.Fatalf("%+v %v", res, err)
	}
	if got := h.f.names(); !slices.Equal(got, []string{"/items/categories/pe/4690000000000007885/apply_review"}) {
		t.Fatalf("请求：%v（不该自动重新登录、重发）", got)
	}
	h.f.reset()
	if _, err := h.m.OperateWork(h.ctx, id, "4690000000000007885", netease.WorkCancelReview, []byte(`{}`)); !errors.Is(err, ErrWriteNotSent) ||
		len(h.f.allCalls()) != 0 {
		t.Fatalf("%v %v", err, h.f.names())
	}
}
