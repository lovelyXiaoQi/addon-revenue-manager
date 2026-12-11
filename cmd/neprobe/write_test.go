package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/netease"
)

// 写探测的测试：假的网易（业务接口 + 文件服务器，文件服务器的主机经 rewriteTransport 转到同一个假服务器），记下每个请求。

const (
	wtItemID    = "4690000000000007885"
	wtCookie    = "NTES_SESS=WRITE-COOKIE-SECRET-1"
	wtSignature = "SIGNATURE-SECRET-abcdef0123456789"
	wtFileURL   = "https://x19.fp.ps.netease.com/file/FILEPATH-SECRET-0001"
)

type wtRequest struct {
	method, host, path, query string
	header                    http.Header
	body                      []byte
}

type fakeWrite struct {
	mu   sync.Mutex
	reqs []wtRequest

	createStatus int    // 新建的 HTTP 状态（0 = 200）
	createReply  string // 新建的回复（空 = ok 带作品 ID）
	needCheck    bool   // 提审回复 need_check_apply
	listStatus   string // 列表里测试作品的 status（空 = init）
	listed       bool   // 测试作品在列表里
	evilToken    bool   // 凭证里的上传地址不在白名单
	onList       func() // 读列表时调（测"先落盘"）
	testName     string
	info         string // 详情里的 info：新建、更新时发的那句（读回来是自己写的测试文字）
}

func (f *fakeWrite) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	host := r.Header.Get("X-Orig-Host")
	f.mu.Lock()
	f.reqs = append(f.reqs, wtRequest{method: r.Method, host: host, path: r.URL.Path, query: r.URL.RawQuery, header: r.Header.Clone(), body: body})
	f.mu.Unlock()
	say := func(s string) { w.Header().Set("Content-Type", "application/json"); _, _ = io.WriteString(w, s) }
	id := "/items/categories/pe/" + wtItemID
	switch {
	case host == "fp.ps.netease.com" || host == "pfp.ps.netease.com":
		reply := `{"url": "` + wtFileURL + `", "fsize": 123, "md5": "0123456789abcdef0123456789abcdef"}`
		w.Header().Set("X-Ntes-Signature", wtSignature)
		if r.Header.Get("Accept") != "application/json" {
			w.Header().Set("Content-Type", "text/html")
			_, _ = io.WriteString(w, `<html><script>document.domain="163.com"</script><textarea>`+strings.ReplaceAll(reply, `"`, "&quot;")+`</textarea></html>`)
			return
		}
		say(reply)
	case strings.HasSuffix(host, ".netease.com"):
		w.WriteHeader(http.StatusOK)
	case r.URL.Path == "/items/mc_consts/":
		say(`{"status":"ok","data":{"sub_type":{"pe":{"2":[{"id":6,"title":"玩法拓展"},{"id":9,"title":"其他功能"},{"id":19,"title":"特效粒子","vip_only":true}]}},
			"mod_second_type":{"2":[{"id":201,"title":"武器装备"},{"id":202,"title":"物品道具"}]},"mod_version":["2.9","2.10","3.10","3.9"],
			"label_type":{"1":[{"id":102,"title":"解谜"}],"2":[{"id":201,"title":"古代"}]},
			"channel":{"pe":[{"height":558,"id":3,"required":1,"version":2,"vip_only":false,"width":992},{"height":1000,"id":5,"required":1,"version":3,"width":1000},
				{"height":580,"id":6,"required":1,"version":1,"width":900},{"height":200,"id":7,"required":0,"version":1,"vip_only":true,"width":200}]}}}`)
	case r.URL.Path == "/filepicker/file_token":
		u := "https://fp.ps.netease.com/x19/file/new/"
		if r.URL.Query().Get("secure") == "true" {
			u = "https://pfp.ps.netease.com/x19s/file/new/"
		}
		if f.evilToken {
			u = "https://evil.example/x19/file/new/"
		}
		policy := base64.StdEncoding.EncodeToString([]byte(`{"fsizeLimit":[1,10485760],"url":"` + u + `","timestamp":1}`))
		say(`{"status":"ok","data":{"token":"Policy TOKENSIG-SECRET-0123456789ab:` + policy + `"}}`)
	case r.Method == "POST" && r.URL.Path == "/items/categories/pe/upload":
		if f.createStatus != 0 {
			w.WriteHeader(f.createStatus)
		}
		if f.createReply != "" {
			_, _ = io.WriteString(w, f.createReply)
			return
		}
		f.listed = true
		var c struct {
			Info string `json:"info"`
		}
		_ = json.Unmarshal(body, &c)
		f.info = c.Info
		say(`{"status":"ok","data":{"item_id":"` + wtItemID + `","need_check_apply":false,"queue_length":0}}`)
	case r.Method == "GET" && r.URL.Path == "/items/categories/pe/":
		if f.onList != nil {
			f.onList()
		}
		rows := ""
		if f.listed {
			st := f.listStatus
			if st == "" {
				st = "init"
			}
			rows = `{"item_id":"` + wtItemID + `","item_name":"` + f.testName + `","status":"` + st + `","item_real_status":99}`
		}
		say(`{"status":"ok","data":{"count":1,"item":[` + rows + `]}}`)
	case r.Method == "GET" && r.URL.Path == id:
		say(`{"status":"ok","data":{"item_id":"` + wtItemID + `","item_name":"` + f.testName + `","info":` + jsonText(f.info) + `,"status":"init","dlc_info":{"dlc_switch":false,"dlc_type":"off","master":null,"slave_list":null},"item_real_status":99,
			"item_version":"0.1","category":"pe","author_info":"<p>作者</p>","x_unknown":{"keep":1},"discount":[],
			"res":[{"res_id":11,"res_name":"a.zip","res_url":"res_url","cdn_url":"https://x19.gph.netease.com/p.zip","add_version":true,"mc_version":[],
				"res_info":{"res_md5":"m","res_size":1}}],"channel":[{"channel_id":3,"channel_url":"` + wtFileURL + `","version":2}],"video_info_list":[]}}`)
	case r.Method == "GET" && r.URL.Path == id+"/feedback":
		say(`{"status":"ok","data":{"feedback":"","op_time":"2026-12-09T08:00:00+00:00"}}`)
	case r.Method == "POST" && r.URL.Path == id+"/update":
		var upd struct {
			Info    string          `json:"info"`
			DLCInfo json.RawMessage `json:"dlc_info"`
		}
		_ = json.Unmarshal(body, &upd)
		if upd.DLCInfo != nil {
			say(`{"status":"params error","msg":"","errors":{"dlc_info":{"master":["Field may not be null."],"slave_list":["Field may not be null."]}}}`)
			return
		}
		if strings.Contains(string(body), "<b>") {
			say(`{"status":"invalid","msg":"提交内容中含有非法字符: bad tag: b","errors":{"info":["bad tag: b"]}}`)
			return
		}
		f.info = upd.Info
		say(`{"status":"ok","data":{}}`)
	case r.Method == "PUT" && r.URL.Path == id+"/apply_review":
		queue := f.needCheck && !strings.Contains(string(body), `"is_check_apply":true`)
		if !queue {
			f.listStatus = "reviewing"
		}
		say(fmt.Sprintf(`{"status":"ok","data":{"need_check_apply":%v,"queue_length":3}}`, queue))
	case r.Method == "PUT" && r.URL.Path == id+"/self-test-apply":
		f.listStatus = "self_test_prepare"
		say(`{"status":"ok","data":null}`)
	case r.Method == "PUT" && (r.URL.Path == id+"/cancel_review" || r.URL.Path == id+"/cancel_self_test"):
		f.listStatus = ""
		say(`{"status":"ok","data":null}`)
	case r.Method == "DELETE" && r.URL.Path == id:
		f.listed = false
		say(`{"status":"ok","data":null}`)
	default:
		http.Error(w, "not found", http.StatusNotFound)
	}
}

// rewriteTransport 把发往别的主机（文件服务器、文件地址）的请求转到假服务器，原来的主机放进 X-Orig-Host。
type rewriteTransport struct {
	base   http.RoundTripper
	target *url.URL
}

func (t *rewriteTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	if req.URL.Host != t.target.Host {
		r.Header.Set("X-Orig-Host", req.URL.Host)
		r.URL.Scheme, r.URL.Host, r.Host = t.target.Scheme, t.target.Host, t.target.Host
	}
	return t.base.RoundTrip(r)
}

type writeTest struct {
	*testRun
	fake   *fakeWrite
	sleeps []time.Duration
}

func newWriteTest(t *testing.T) *writeTest {
	t.Helper()
	f := &fakeWrite{testName: "接口测试 请忽略 1209"}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	target, _ := url.Parse(srv.URL)
	wt := &writeTest{fake: f}
	tr := newTestRun(t)
	tr.app.now = func() time.Time { return time.Date(2026, 12, 9, 7, 0, 0, 0, time.UTC) }
	tr.app.newClient = func() *netease.Client {
		hc := &http.Client{Transport: &rewriteTransport{base: srv.Client().Transport, target: target}, Timeout: 10 * time.Second}
		return &netease.Client{HTTP: hc, FileHTTP: hc,
			APIBase: srv.URL, URSBase: srv.URL, UserAgent: netease.DefaultUserAgent, Now: time.Now,
			Sleep: func(ctx context.Context, d time.Duration) error { wt.sleeps = append(wt.sleeps, d); return ctx.Err() }}
	}
	wt.testRun = tr
	tr.write(t, cookieFileName, wtCookie)
	return wt
}

func (wt *writeTest) count() int {
	wt.fake.mu.Lock()
	defer wt.fake.mu.Unlock()
	return len(wt.fake.reqs)
}

func (wt *writeTest) requests(from int) []wtRequest {
	wt.fake.mu.Lock()
	defer wt.fake.mu.Unlock()
	return append([]wtRequest(nil), wt.fake.reqs[from:]...)
}

func (wt *writeTest) state(t *testing.T) *writeState {
	t.Helper()
	st, err := loadWriteState(filepath.Join(wt.dir, writeStateName))
	if err != nil {
		t.Fatal(err)
	}
	return st
}

// latest 是数据目录里最新的一份写探测报告。
func (wt *writeTest) latest(t *testing.T, step string) string {
	t.Helper()
	list, _ := filepath.Glob(filepath.Join(wt.dir, "neprobe-write-"+step+"-*.txt"))
	if len(list) == 0 {
		t.Fatalf("没有 %s 的报告", step)
	}
	data, _ := os.ReadFile(list[len(list)-1])
	return string(data)
}

func (wt *writeTest) mustRun(t *testing.T, want int, args ...string) {
	t.Helper()
	wt.stdout.Reset()
	wt.stderr.Reset()
	if code := wt.run(t, args...); code != want {
		t.Fatalf("%v：退出码 %d，want %d\n%s\n%s", args, code, want, wt.stderr, wt.stdout)
	}
}

// assertWriteClean：报告、终端输出里没有 Cookie、凭证、签名、文件地址的路径、作品 ID 原文。
func assertWriteClean(t *testing.T, text string) {
	t.Helper()
	for _, s := range []string{"WRITE-COOKIE-SECRET", "TOKENSIG-SECRET", "SIGNATURE-SECRET", "FILEPATH-SECRET", wtItemID, "x19.gph.netease.com/p.zip"} {
		if strings.Contains(text, s) {
			t.Fatalf("输出里有 %q：\n%s", s, text)
		}
	}
}

// requestBlock 取出"请求"那一段里除了结果（→）以外的行：演练和真跑要一模一样。
func requestBlock(text string) []string {
	var out []string
	on := false
	for _, l := range strings.Split(text, "\n") {
		switch {
		case strings.HasPrefix(l, "请求（按发出的先后）：") || strings.HasPrefix(l, "请求：最多"):
			on = true
		case on && (l == "" || !strings.HasPrefix(l, " ")):
			on = false
		case on && !strings.Contains(l, "→ "):
			out = append(out, l)
		}
	}
	return out
}

// 不带 --confirm、--confirm 对不上：只打印将要做什么，一个请求都不发，状态文件不建。
func TestWriteNeedsConfirm(t *testing.T) {
	wt := newWriteTest(t)
	for _, args := range [][]string{{"--write", "files"}, {"--write", "files", "--confirm", "create"}, {"--write", "create"}} {
		wt.mustRun(t, exitOK, args...)
		if !strings.Contains(wt.stdout.String(), "将要做什么") || !strings.Contains(wt.stdout.String(), "--confirm "+args[1]) {
			t.Fatalf("%v：\n%s", args, wt.stdout)
		}
	}
	if wt.count() != 0 {
		t.Fatalf("发了 %d 个请求", wt.count())
	}
	if _, err := os.Stat(filepath.Join(wt.dir, writeStateName)); err == nil {
		t.Fatal("建了状态文件")
	}
	wt.mustRun(t, exitUsage, "--write", "online")
	wt.mustRun(t, exitUsage, "--write", "files", "--body", "full")
}

// --dry-run 一个请求都不发，列出的请求（方法、主机、路径、查询串、请求头、正文）和真跑时一模一样。
func TestWriteDryRunMatchesRealRun(t *testing.T) {
	wt := newWriteTest(t)
	for _, step := range []string{"create", "update-info", "update-package", "apply-review", "cancel-review", "self-test", "cancel-self-test", "delete"} {
		wt.mustRun(t, exitOK, "--write", step, "--dry-run")
		plan := requestBlock(wt.stdout.String())
		if wt.count() != 0 && step == "create" {
			t.Fatalf("演练发了请求")
		}
		before := wt.count()
		wt.mustRun(t, exitOK, "--write", step, "--dry-run")
		if wt.count() != before {
			t.Fatalf("%s 演练发了请求", step)
		}
		wt.mustRun(t, exitOK, "--write", step, "--confirm", step)
		real := requestBlock(wt.latest(t, step))
		if strings.Join(plan, "\n") != strings.Join(real, "\n") {
			t.Fatalf("%s 演练和真跑不一样：\n演练：\n%s\n真跑：\n%s", step, strings.Join(plan, "\n"), strings.Join(real, "\n"))
		}
		if len(plan) == 0 || wt.count()-before == 0 {
			t.Fatalf("%s 什么都没列", step)
		}
		assertWriteClean(t, wt.latest(t, step))
	}
}

// W0：凭证 4 个、上传 4 个、试取 4 个；文件服务器不带 Cookie；Authorization 在 fpfile 前面；第二次不带 Accept，回复包在
// <textarea> 里也认得；报告里没有凭证、签名、地址的路径；回执原文进状态文件。
func TestWriteFiles(t *testing.T) {
	wt := newWriteTest(t)
	wt.mustRun(t, exitOK, "--write", "files", "--confirm", "files")
	reqs := wt.requests(0)
	if len(reqs) != 12 {
		t.Fatalf("请求 %d 个", len(reqs))
	}
	accepts := []string{}
	for i, r := range reqs {
		kind := i % 3
		switch {
		case kind == 0 && (r.path != "/filepicker/file_token" || r.header.Get("Cookie") == ""):
			t.Fatalf("第 %d 个：%+v", i+1, r)
		case kind == 1:
			if r.method != "POST" || r.header.Get("Cookie") != "" || (r.host != "fp.ps.netease.com" && r.host != "pfp.ps.netease.com") {
				t.Fatalf("上传：%s %s Cookie=%q", r.method, r.host, r.header.Get("Cookie"))
			}
			mr := multipart.NewReader(bytes.NewReader(r.body), strings.TrimPrefix(strings.Split(r.header.Get("Content-Type"), "boundary=")[1], ""))
			p1, _ := mr.NextPart()
			p2, _ := mr.NextPart()
			if p1 == nil || p2 == nil || p1.FormName() != "Authorization" || p2.FormName() != "fpfile" {
				t.Fatalf("表单字段的先后不对")
			}
			accepts = append(accepts, r.header.Get("Accept"))
		case kind == 2 && (r.method != "HEAD" || r.header.Get("Cookie") != "" || r.host != "x19.fp.ps.netease.com"):
			t.Fatalf("试取：%+v", r)
		}
	}
	if strings.Join(accepts, ",") != "application/json,,application/json,application/json" || reqs[7].host != "pfp.ps.netease.com" {
		t.Fatalf("Accept：%v；第 3 次上传的主机 %s", accepts, reqs[7].host)
	}
	if reqs[6].query != "file_type=zip_package&secure=true" {
		t.Fatalf("%s", reqs[6].query)
	}
	report := wt.latest(t, "files")
	assertWriteClean(t, report)
	for _, want := range []string{"这次做了写操作：POST fp.ps.netease.com/x19/file/new/（上传 arris-probe-16.png）", "JSON 包在 <textarea> 里：true",
		"x-ntes-signature 有（", "url（字符串）、fsize（数字）、md5（字符串）", `冒号后有空格 3 处`, "主机 x19.fp.ps.netease.com（地址只写主机）：HTTP 200"} {
		if !strings.Contains(report, want) {
			t.Fatalf("报告里没有 %q：\n%s", want, report)
		}
	}
	if raw, _ := os.ReadFile(filepath.Join(wt.dir, writeStateName)); strings.Contains(string(raw), "TOKENSIG-SECRET") || strings.Contains(string(raw), "WRITE-COOKIE") {
		t.Fatal("状态文件里存了凭证或 Cookie")
	}
	st := wt.state(t)
	last := st.Steps[len(st.Steps)-1]
	if len(last.Requests) != 12 || last.Requests[1].Receipt == nil || last.Requests[1].Receipt.Sign != wtSignature ||
		!strings.Contains(last.Requests[4].Receipt.Body, wtFileURL) {
		t.Fatalf("状态文件里的回执：%+v", last.Requests[1])
	}
}

// 凭证里的上传地址不在白名单：不传。
func TestWriteUploadHostWhitelist(t *testing.T) {
	wt := newWriteTest(t)
	wt.fake.evilToken = true
	wt.mustRun(t, exitOK, "--write", "files", "--confirm", "files")
	for _, r := range wt.requests(0) {
		if r.method == "POST" || r.host == "evil.example" {
			t.Fatalf("传了：%+v", r)
		}
	}
	if !strings.Contains(wt.latest(t, "files"), "不在白名单里") {
		t.Fatal(wt.latest(t, "files"))
	}
}

// 新建：拿到作品 ID 先落盘再读列表；正文是精简的、免费、不带折扣、类别从表单配置现选；报告里作品 ID 打码。
func TestWriteCreate(t *testing.T) {
	wt := newWriteTest(t)
	saved := false
	wt.fake.onList = func() {
		data, _ := os.ReadFile(filepath.Join(wt.dir, writeStateName))
		saved = strings.Contains(string(data), `"item_id": "`+wtItemID+`"`)
	}
	wt.mustRun(t, exitOK, "--write", "create", "--confirm", "create")
	if !saved {
		t.Fatal("读列表时作品 ID 还没落盘")
	}
	var create *wtRequest
	for _, r := range wt.requests(0) {
		if r.method == "POST" && r.path == "/items/categories/pe/upload" {
			create = &r
		}
	}
	var body map[string]json.RawMessage
	if create == nil || json.Unmarshal(create.body, &body) != nil {
		t.Fatal("没有新建")
	}
	for k, want := range map[string]string{"price_type": `"free"`, "price": "0", "sub_type": "9", "mod_second_type": "202", "mod_version": `"3.10"`,
		"label_type_list": "[102,201]", "is_check_apply": "false", "is_original": "true", "item_name": `"接口测试 请忽略 1209"`, "pri_type": "2"} {
		if string(body[k]) != want {
			t.Errorf("%s = %s，want %s", k, body[k], want)
		}
	}
	if _, has := body["discount"]; has {
		t.Error("免费作品不带折扣")
	}
	var res []map[string]json.RawMessage
	_ = json.Unmarshal(body["res"], &res)
	var url map[string]string
	_ = json.Unmarshal(res[0]["res_url"], &url)
	if url["sign"] != wtSignature || url["file_type"] != "zip_package" || !strings.Contains(url["body"], `"url": "`) {
		t.Fatalf("回执：%v", url)
	}
	st := wt.state(t)
	if st.Item != itemCreated || st.ItemID != wtItemID || st.TestName != "接口测试 请忽略 1209" {
		t.Fatalf("%+v", st)
	}
	report := wt.latest(t, "create")
	assertWriteClean(t, report)
	if !strings.Contains(report, "测试作品建成了：4690…7885") || !strings.Contains(report, "次类别 9（其他功能）") {
		t.Fatal(report)
	}
	// 已经有测试作品：不再建。
	n := wt.count()
	wt.mustRun(t, exitUsage, "--write", "create", "--confirm", "create")
	if wt.count() != n {
		t.Fatal("又发了请求")
	}
}

// 新建结果不明（HTTP 500）：只发一次，状态记"不明"，之后的写步骤拒绝；find 只读核对，--confirm find 把 ID 记进状态。
func TestWriteCreateUnknown(t *testing.T) {
	wt := newWriteTest(t)
	wt.fake.createStatus, wt.fake.createReply = http.StatusBadGateway, "<html>bad gateway</html>"
	wt.mustRun(t, exitOK, "--write", "create", "--confirm", "create")
	posts := 0
	for _, r := range wt.requests(0) {
		if r.path == "/items/categories/pe/upload" {
			posts++
		}
	}
	st := wt.state(t)
	if posts != 1 || st.Item != itemUnknown || st.Blocked == nil {
		t.Fatalf("POST %d 次；%+v", posts, st)
	}
	if !strings.Contains(wt.latest(t, "create"), "neprobe --write find") {
		t.Fatal(wt.latest(t, "create"))
	}
	n := wt.count()
	for _, step := range []string{"update-info", "files", "create", "delete"} {
		wt.mustRun(t, exitUsage, "--write", step, "--confirm", step)
	}
	if wt.count() != n {
		t.Fatal("结果不明时还发了请求")
	}
	wt.fake.listed = true // 其实建成了
	wt.mustRun(t, exitOK, "--write", "find")
	if wt.count() != n+1 || wt.state(t).Item != itemUnknown || !strings.Contains(wt.latest(t, "find"), "同名的作品 1 件") {
		t.Fatalf("find：%d\n%s", wt.count(), wt.latest(t, "find"))
	}
	wt.mustRun(t, exitOK, "--write", "find", "--confirm", "find")
	if st := wt.state(t); st.Item != itemCreated || st.ItemID != wtItemID || st.Blocked != nil {
		t.Fatalf("%+v", st)
	}
	wt.mustRun(t, exitOK, "--write", "update-info", "--confirm", "update-info")
}

// 新建被拒绝：只发一次，记下错误的原文，状态还是"没有测试作品"；更新时去掉只读的键、不认识的键保留；带 <b> 的被拒绝照写文案。
func TestWriteRejectedAndUpdateBody(t *testing.T) {
	wt := newWriteTest(t)
	wt.fake.createReply = `{"status":"invalid","msg":"缺少资源文件","errors":{"res":["required"]}}`
	wt.mustRun(t, exitOK, "--write", "create", "--confirm", "create")
	report := wt.latest(t, "create")
	if st := wt.state(t); st.Item != itemNone || st.Blocked != nil || !strings.Contains(report, "msg 原文：「缺少资源文件」") ||
		!strings.Contains(report, `{"res":["required"]}`) || !strings.Contains(report, "--body lean / full") {
		t.Fatalf("%+v\n%s", st, report)
	}
	wt.fake.createReply = ""
	wt.mustRun(t, exitOK, "--write", "create", "--confirm", "create", "--body", "full")
	n := wt.count()
	wt.mustRun(t, exitOK, "--write", "update-info", "--confirm", "update-info")
	var upd map[string]json.RawMessage
	for _, r := range wt.requests(n) {
		if r.method == "POST" {
			_ = json.Unmarshal(r.body, &upd)
			if r.path != "/items/categories/pe/"+wtItemID+"/update" || r.header.Get("Content-Type") != "application/json;charset=UTF-8" {
				t.Fatalf("%+v", r)
			}
		}
	}
	for _, k := range []string{"item_id", "status", "category", "author_info", "item_real_status"} {
		if _, has := upd[k]; has {
			t.Errorf("只读的 %s 没去掉", k)
		}
	}
	if string(upd["x_unknown"]) != `{"keep":1}` || !strings.Contains(string(upd["info"]), "只改了这一句") || string(upd["is_check_apply"]) != "false" {
		t.Fatalf("%s", upd)
	}
	wt.mustRun(t, exitOK, "--write", "bad-request", "--confirm", "bad-request")
	if r := wt.latest(t, "bad-request"); !strings.Contains(r, "msg 原文：「提交内容中含有非法字符: bad tag: b」") {
		t.Fatal(r)
	}
}

// 状态不对时拒绝（一个请求都不发）：没有测试作品、状态文件里的 ID 不对、没要求排队确认；删除只在 init 时发。
func TestWriteGuards(t *testing.T) {
	wt := newWriteTest(t)
	for _, step := range []string{"update-info", "apply-review", "delete", "status", "find", "apply-review-confirm"} {
		wt.mustRun(t, exitUsage, "--write", step, "--confirm", step)
	}
	wt.write(t, writeStateName, `{"version":1,"item":"created","item_id":"123","steps":[]}`)
	wt.mustRun(t, exitUsage, "--write", "update-info", "--confirm", "update-info")
	if wt.count() != 0 {
		t.Fatalf("发了 %d 个请求", wt.count())
	}
	wt.write(t, writeStateName, `{"version":1,"item":"created","item_id":"`+wtItemID+`","steps":[]}`)
	wt.mustRun(t, exitUsage, "--write", "apply-review-confirm", "--confirm", "apply-review-confirm")
	wt.fake.listed, wt.fake.listStatus = true, "reviewing"
	wt.mustRun(t, exitOK, "--write", "delete", "--confirm", "delete")
	for _, r := range wt.requests(0) {
		if r.method == "DELETE" {
			t.Fatal("不是 init 也删了")
		}
	}
	if r := wt.latest(t, "delete"); !strings.Contains(r, `此刻的状态是 "reviewing"`) || !strings.Contains(r, "这次没有发写请求") ||
		!strings.Contains(r, "先撤回提审") {
		t.Fatal(r)
	}
	wt.fake.listStatus = "init"
	wt.mustRun(t, exitOK, "--write", "delete", "--confirm", "delete")
	if st := wt.state(t); st.Item != itemDeleted {
		t.Fatalf("%+v", st)
	}
}

// 提审：回复要求排队确认时不自动再发；apply-review-confirm 带 is_check_apply true 发一次，之后每 20 秒看一次列表。
func TestWriteApplyReviewQueue(t *testing.T) {
	wt := newWriteTest(t)
	wt.mustRun(t, exitOK, "--write", "create", "--confirm", "create")
	wt.fake.needCheck = true
	n := wt.count()
	wt.mustRun(t, exitOK, "--write", "apply-review", "--confirm", "apply-review")
	puts := 0
	for _, r := range wt.requests(n) {
		if r.method == "PUT" {
			puts++
		}
	}
	if puts != 1 || !wt.state(t).QueueConfirm || len(wt.requests(n)) != 2 {
		t.Fatalf("PUT %d 次、请求 %d 个", puts, len(wt.requests(n)))
	}
	n, wt.sleeps = wt.count(), nil
	wt.fake.listStatus = "reviewing"
	wt.mustRun(t, exitOK, "--write", "apply-review-confirm", "--confirm", "apply-review-confirm") // 不是 init 了：读一次列表就停
	if len(wt.requests(n)) != 1 || !wt.state(t).QueueConfirm {
		t.Fatalf("不是 init 时：%d 个请求", len(wt.requests(n)))
	}
	n = wt.count()
	wt.fake.listStatus = ""
	wt.mustRun(t, exitOK, "--write", "apply-review-confirm", "--confirm", "apply-review-confirm")
	reqs := wt.requests(n)
	polls := 0
	for _, r := range reqs {
		if r.method == "PUT" && !strings.Contains(string(r.body), `"is_check_apply":true`) {
			t.Fatalf("%s", r.body)
		}
		if r.method == "GET" {
			polls++
		}
	}
	if wt.state(t).QueueConfirm || polls < 2 {
		t.Fatalf("轮询 %d 次", polls)
	}
	twenty := 0
	for _, d := range wt.sleeps {
		if d == writePollEvery {
			twenty++
		}
	}
	if twenty == 0 || !strings.Contains(wt.latest(t, "apply-review-confirm"), "cancel-review") {
		t.Fatalf("等了 %v", wt.sleeps)
	}
}

// 请求数上限：步骤最多要发的比 --max-requests 多就不做；相邻两个请求至少隔 2 秒。
func TestWriteBudgetAndInterval(t *testing.T) {
	wt := newWriteTest(t)
	wt.mustRun(t, exitUsage, "--write", "create", "--confirm", "create", "--max-requests", "5")
	wt.mustRun(t, exitUsage, "--write", "files", "--confirm", "files", "--max-requests", "41")
	if wt.count() != 0 {
		t.Fatal("发了请求")
	}
	wt.mustRun(t, exitOK, "--write", "files", "--confirm", "files")
	waits := 0
	for _, d := range wt.sleeps {
		if d > writeMinInterval-200*time.Millisecond && d <= writeMinInterval {
			waits++
		}
	}
	if waits != wt.count()-1 {
		t.Fatalf("隔 2 秒的等待 %d 次，请求 %d 个：%v", waits, wt.count(), wt.sleeps)
	}
}

func jsonText(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}

// 0.8.1：更新类步骤默认去掉 dlc_info（真机原样发回被拒），--drop-keys 另外去掉的生效并写进演练和报告；发出的正文照详情原来的
// 先后；报告列出发出的顶层键、被拒时 errors 的顶层键；--drop-keys 的写法不对、用在别的步骤上都拒绝。
func TestWriteDropKeys(t *testing.T) {
	wt := newWriteTest(t)
	wt.mustRun(t, exitOK, "--write", "create", "--confirm", "create")
	for _, bad := range [][]string{{"--write", "update-info", "--drop-keys", "Bad-Key"}, {"--write", "update-info", "--drop-keys", "a,,b"},
		{"--write", "create", "--drop-keys", "discount"}, {"--write", "apply-review", "--drop-keys", "x"}} {
		wt.mustRun(t, exitUsage, bad...)
	}
	wt.mustRun(t, exitOK, "--write", "update-info", "--dry-run", "--drop-keys", "x_unknown,discount")
	if out := wt.stdout.String(); !strings.Contains(out, "去掉默认不发的键（dlc_info）") || !strings.Contains(out, "这次额外去掉（--drop-keys）：x_unknown、discount") ||
		!strings.Contains(out, "--drop-keys x_unknown,discount") {
		t.Fatalf("演练：%s", out)
	}
	n := wt.count()
	wt.mustRun(t, exitOK, "--write", "update-info", "--confirm", "update-info", "--drop-keys", "x_unknown,discount")
	var sent []byte
	for _, r := range wt.requests(n) {
		if r.method == "POST" {
			sent = r.body
		}
	}
	keys := topKeys(sent)
	for _, k := range keys {
		if k == "dlc_info" || k == "x_unknown" || k == "discount" || k == "item_id" {
			t.Fatalf("没去掉 %s：%v", k, keys)
		}
	}
	if len(keys) < 3 || keys[0] != "item_name" || keys[1] != "info" || keys[len(keys)-1] != "is_check_apply" {
		t.Fatalf("键的先后：%v", keys)
	}
	report := wt.latest(t, "update-info")
	if !strings.Contains(report, "值是null的顶层键：") && !strings.Contains(report, "值是空数组的顶层键：") {
		t.Fatalf("没列值为空的键：%s", report)
	}
	if !strings.Contains(report, "发出的顶层键（") || !strings.Contains(report, "item_name、info、") || strings.Contains(report, "脱敏复查：发现") {
		t.Fatalf("%s", report)
	}
}

// 0.8.0 的误报：自己写的那句详情读回来之后被当成敏感内容，报告里成了 ***。现在放行自己写的测试文字；真正该挡的（作品 ID、
// 文件地址的路径、签名、凭证）照旧挡。dlc_info 没去掉时（模拟 0.8.0 的做法）网易的 errors 顶层键单独列一行。
func TestWriteScrubNoFalsePositive(t *testing.T) {
	wt := newWriteTest(t)
	wt.mustRun(t, exitOK, "--write", "create", "--confirm", "create")
	for _, step := range []string{"create", "status"} {
		if step == "status" {
			wt.mustRun(t, exitOK, "--write", "status")
		}
		r := wt.latest(t, step)
		if strings.Contains(r, "脱敏复查：发现") || strings.Contains(r, "***") {
			t.Fatalf("%s 误报：%s", step, r)
		}
		assertWriteClean(t, r)
	}
	if r := wt.latest(t, "create"); !strings.Contains(r, "这是开发方的接口测试，不会上架。") {
		t.Fatal(r)
	}
	wt.mustRun(t, exitOK, "--write", "update-info", "--confirm", "update-info")
	r := wt.latest(t, "update-info")
	if strings.Contains(r, "***") || !strings.Contains(r, "只改了这一句") {
		t.Fatalf("%s", r)
	}
	defaultDropKeys = nil
	defer func() { defaultDropKeys = []string{"dlc_info"} }()
	wt.mustRun(t, exitOK, "--write", "update-info", "--confirm", "update-info")
	if r := wt.latest(t, "update-info"); !strings.Contains(r, "errors 的顶层键：dlc_info") || !strings.Contains(r, `status="params error"`) {
		t.Fatalf("%s", r)
	}
}
