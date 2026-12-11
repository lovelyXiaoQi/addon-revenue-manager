package netease

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
)

// 写作品的路径只有新建、更新手机版两条；作品 ID 不是 19 位不发。结果：ok、被拒（带 msg、errors 原文）、未登录、结果不明（5xx、
// 3xx、不是 JSON、没有 status）；每次只发一个请求。
func TestWriteItemOutcomes(t *testing.T) {
	var status int
	var reply string
	var got *http.Request
	var body []byte
	c, n := probeServer(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		body, _ = io.ReadAll(r.Body)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	})
	s, _ := SessionFromCookieHeader("NTES_SESS=abc")
	if r := c.WriteItem(context.Background(), s, "123", []byte(`{}`)); r.Outcome != WriteNotSent || *n != 0 {
		t.Fatalf("%+v", r)
	}
	for _, cs := range []struct {
		status int
		reply  string
		want   WriteOutcome
	}{
		{200, `{"status":"ok","data":{"item_id":"1"}}`, WriteOK},
		{200, `{"status":"params error","msg":"","errors":{"dlc_info":{"master":["Field may not be null."]}}}`, WriteRejected},
		{200, `{"status":"no_login"}`, WriteNotLoggedIn},
		{401, ``, WriteNotLoggedIn},
		{502, `{"status":"ok"}`, WriteUnknown},
		{302, ``, WriteUnknown},
		{200, `<html>ok</html>`, WriteUnknown},
		{200, `{"data":{}}`, WriteUnknown},
		{400, `{"status":"error","msg":"bad"}`, WriteRejected},
	} {
		status, reply = cs.status, cs.reply
		before := *n
		r := c.WriteItem(context.Background(), s, "", []byte(`{"a":1}`))
		if r.Outcome != cs.want || *n != before+1 {
			t.Errorf("%d %s：%s（%s），请求 %d 个", cs.status, cs.reply, r.Outcome, r.Reason, *n-before)
		}
		if cs.want == WriteRejected && cs.status == 200 && (r.Status != "params error" || !strings.Contains(string(r.Errors), "dlc_info")) {
			t.Errorf("%+v", r)
		}
	}
	if got.URL.Path != "/items/categories/pe/upload" || got.Header.Get("Content-Type") != "application/json;charset=UTF-8" ||
		got.Header.Get("Origin") != webOrigin || !strings.Contains(got.Header.Get("Cookie"), "NTES_SESS") || string(body) != `{"a":1}` {
		t.Fatalf("%s %v %s", got.URL.Path, got.Header, body)
	}
	status, reply = 200, `{"status":"ok","data":{"item_id":"4690000000000007885"}}`
	if r := c.WriteItem(context.Background(), s, "4690000000000007885", []byte(`{}`)); r.Outcome != WriteOK ||
		got.URL.Path != "/items/categories/pe/4690000000000007885/update" {
		t.Fatalf("%+v %s", r, got.URL.Path)
	}
	// ctx 取消：结果不明（不知道发出去没有）。
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if r := c.WriteItem(ctx, s, "", []byte(`{}`)); r.Outcome != WriteUnknown {
		t.Fatalf("%+v", r)
	}
}

// 上传凭证：解开、主机在白名单里、记下 file_type 和 secure；凭证里的地址不在白名单报错。
func TestGetFileToken(t *testing.T) {
	var host string
	c, _ := probeServer(t, func(w http.ResponseWriter, r *http.Request) {
		policy := base64.StdEncoding.EncodeToString([]byte(`{"timestamp": 1, "url": "https://` + host + `/x19s/file/new/"}`))
		_, _ = io.WriteString(w, `{"status":"ok","data":{"token":"Policy SIG:`+policy+`"}}`)
	})
	s, _ := SessionFromCookieHeader("NTES_SESS=abc")
	host = "pfp.ps.netease.com"
	tok, err := c.GetFileToken(context.Background(), s, "zip_package", true)
	if err != nil || tok.URL != "https://pfp.ps.netease.com/x19s/file/new/" || tok.FileType != "zip_package" || !tok.Secure ||
		strings.Join(tok.Keys, ",") != "timestamp,url" {
		t.Fatalf("%+v %v", tok, err)
	}
	host = "evil.example"
	if _, err := c.GetFileToken(context.Background(), s, "image", false); err == nil {
		t.Fatal("不在白名单的上传地址认了")
	}
	if _, err := c.GetFileToken(context.Background(), s, "Image!", false); err == nil {
		t.Fatal("file_type 不对也发了")
	}
	policy := base64.StdEncoding.EncodeToString([]byte(`{"fsizeLimit":[1,2],"url":"https://fp.ps.netease.com/x19/file/new/","timestamp":1}`))
	tok, err = ParseFileToken([]byte(`{"token":"Policy SIG:` + policy + `"}`))
	if err != nil || tok.URL != "https://fp.ps.netease.com/x19/file/new/" || strings.Join(tok.Keys, ",") != "fsizeLimit,url,timestamp" {
		t.Fatalf("%+v %v", tok, err)
	}
	for _, bad := range []string{`{"token":"Bearer x"}`, `{"token":"Policy nocolon"}`, `{"token":"Policy a:!!!"}`, `{"token":"Policy a:e30="}`, `[]`} {
		if _, err := ParseFileToken([]byte(bad)); err == nil {
			t.Errorf("%s 认了", bad)
		}
	}
}

// 传文件：主机不在白名单不传；不带 Cookie、带 Accept；Authorization 在 fpfile 前；流式发送但带准确的 Content-Length（和整块
// 拼好的字节逐个相同）；有进度；回执取原文（包在 <textarea> 里时取出、解 HTML 实体）；没有签名、4xx、5xx 的结果。
func TestUploadFile(t *testing.T) {
	var status int
	var sig, reply string
	var got *http.Request
	var fields []string
	var raw []byte
	c, n := probeServer(t, func(w http.ResponseWriter, r *http.Request) {
		got, fields = r, nil
		raw, _ = io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(raw))
		mr, err := r.MultipartReader()
		if err == nil {
			for p, err := mr.NextPart(); err == nil; p, err = mr.NextPart() {
				data, _ := io.ReadAll(p)
				fields = append(fields, p.FormName()+"="+p.FileName()+"|"+p.Header.Get("Content-Type")+"|"+strconv.Itoa(len(data)))
			}
		}
		if sig != "" {
			w.Header().Set("X-Ntes-Signature", sig)
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	})
	ctx := context.Background()
	file := func(data []byte) UploadFile {
		return UploadFile{Name: "a.png", ContentType: "image/png", Body: bytes.NewReader(data), Size: int64(len(data))}
	}
	for _, bad := range []string{"https://evil.example/x19/file/new/", "http://fp.ps.netease.com/x19/file/new/", "https://fp.ps.netease.com:8443/x",
		"https://user@fp.ps.netease.com/x", "https://x19.fp.ps.netease.com.evil.example/"} {
		if r := c.UploadFile(ctx, &FileToken{Token: "Policy a:b", URL: bad}, file([]byte("x"))); r.Outcome != WriteNotSent {
			t.Errorf("%s：%s", bad, r.Outcome)
		}
	}
	if *n != 0 {
		t.Fatalf("不在白名单也发了 %d 个", *n)
	}
	data := bytes.Repeat([]byte("p"), 200<<10)
	var progress []int64
	status, sig = 200, "SIG"
	reply = `{"url": "https://x19.fp.ps.netease.com/file/a", "mime": "image/png", "fsize": 204800, "md5": "x", "picSize": [1, 1]}`
	f := file(data)
	f.Progress = func(sent int64) { progress = append(progress, sent) }
	r := c.UploadFile(ctx, &FileToken{Token: "Policy TOKEN:e30=", URL: "https://fp.ps.netease.com/x19/file/new/"}, f)
	if r.Outcome != WriteOK || r.Wrapped || r.JSON != reply || r.Signature != "SIG" || r.Sent != int64(len(data)) {
		t.Fatalf("%+v", r)
	}
	if got.Header.Get("X-Orig-Host") != "fp.ps.netease.com" || got.Header.Get("Cookie") != "" || got.Header.Get("Accept") != "application/json" ||
		got.ContentLength != int64(len(raw)) || strings.Join(fields, ",") != "Authorization=||17,fpfile=a.png|image/png|204800" {
		t.Fatalf("%v %d %d %v", got.Header, got.ContentLength, len(raw), fields)
	}
	if len(progress) < 2 || progress[len(progress)-1] != int64(len(data)) || !slices.IsSorted(progress) {
		t.Fatalf("进度：%v", progress)
	}
	rec, ok := ReceiptOf(r.JSON, "image", r.Signature)
	if !ok || rec.URL != "https://x19.fp.ps.netease.com/file/a" || rec.FSize != 204800 || rec.Body != reply {
		t.Fatalf("%+v", rec)
	}
	status, sig, reply = 200, "SIG", `<html><textarea>{&quot;url&quot;: &quot;https://x19.fp.ps.netease.com/file/a&amp;b&quot;, &quot;fsize&quot;: 1}</textarea></html>`
	if r := c.UploadFile(ctx, &FileToken{Token: "Policy T:e30=", URL: "https://fp.ps.netease.com/x19/file/new/"}, file([]byte("x"))); r.Outcome != WriteOK ||
		!r.Wrapped || r.JSON != `{"url": "https://x19.fp.ps.netease.com/file/a&b", "fsize": 1}` {
		t.Fatalf("%+v", r)
	}
	for _, cs := range []struct {
		status    int
		sig, body string
		want      WriteOutcome
	}{
		{200, "", `{"url":"u"}`, WriteUnknown}, {401, "", `Require Token`, WriteRejected}, {413, "", ``, WriteRejected}, {503, "", ``, WriteUnknown},
		{200, "S", `{"status":"error","msg":"x"}`, WriteRejected}, {200, "S", `<textarea>{}</textarea><textarea>{}</textarea>`, WriteUnknown},
	} {
		status, sig, reply = cs.status, cs.sig, cs.body
		if r := c.UploadFile(ctx, &FileToken{Token: "Policy T:e30=", URL: "https://pfp.ps.netease.com/x19s/file/new/"},
			UploadFile{Name: "a.zip", ContentType: "application/zip", Body: strings.NewReader("z"), Size: 1}); r.Outcome != cs.want {
			t.Errorf("%d %s：%s（%s）", cs.status, cs.body, r.Outcome, r.Reason)
		}
	}
	// 文件比说的短：读不满就不算成功。
	status, sig, reply = 200, "S", `{"url": "u"}`
	if r := c.UploadFile(ctx, &FileToken{Token: "Policy T:e30=", URL: "https://pfp.ps.netease.com/x19s/file/new/"},
		UploadFile{Name: "a.zip", ContentType: "application/zip", Body: strings.NewReader("zz"), Size: 5}); r.Outcome == WriteOK {
		t.Fatalf("%+v", r)
	}
}

// 上传永远直连：用的是 FileHTTP（默认本包单独的直连 Transport），不经过 Client.HTTP（那里可能接着经中转的出口）；文件服务器的
// 主机也不在经中转的名单里。
func TestUploadNeverUsesAPITransport(t *testing.T) {
	for _, h := range FileHosts {
		if slices.Contains(RelayHosts(), h) {
			t.Fatalf("文件服务器 %s 在经中转的名单里", h)
		}
	}
	used := 0
	c, _ := probeServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Ntes-Signature", "S")
		_, _ = io.WriteString(w, `{"url": "u"}`)
	})
	c.HTTP = &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		used++
		return nil, errors.New("上传走了接口的 Transport")
	})}
	if r := c.UploadFile(context.Background(), &FileToken{Token: "Policy T:e30=", URL: "https://fp.ps.netease.com/x19/file/new/"},
		UploadFile{Name: "a.png", ContentType: "image/png", Body: strings.NewReader("x"), Size: 1}); r.Outcome != WriteOK || used != 0 {
		t.Fatalf("%+v，接口的 Transport 用了 %d 次", r, used)
	}
	var zero Client
	if tr := zero.fileClient().Transport; tr != directTransport() || directTransport().Proxy != nil {
		t.Fatalf("默认的上传 Transport 不是本包的直连：%T", tr)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// 作品操作（2.5）：PUT items/categories/pe/{19 位作品 ID}/{操作}，JSON 正文，只发一次；路径不对、不认识的操作一个字节都不发；
// 结果的分类同写作品。
func TestOperateWork(t *testing.T) {
	var got *http.Request
	var body []byte
	reply := `{"status":"ok","data":{"need_check_apply":true,"queue_length":3}}`
	c, n := probeServer(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		body, _ = io.ReadAll(r.Body)
		_, _ = io.WriteString(w, reply)
	})
	s, _ := SessionFromCookieHeader("NTES_SESS=abc")
	for _, bad := range [][2]string{{"123", WorkApplyReview}, {"4690000000000007885", "self-test"}, {"4690000000000007885", "../upload"}} {
		if r := c.OperateWork(context.Background(), s, bad[0], bad[1], []byte(`{}`)); r.Outcome != WriteNotSent || *n != 0 {
			t.Fatalf("%v：%+v", bad, r)
		}
	}
	r := c.OperateWork(context.Background(), s, "4690000000000007885", WorkApplyReview, []byte(`{"apply_review_text":"","is_check_apply":false}`))
	if r.Outcome != WriteOK || *n != 1 || got.Method != http.MethodPut || got.URL.Path != "/items/categories/pe/4690000000000007885/apply_review" ||
		got.Header.Get("Content-Type") != "application/json;charset=UTF-8" || string(body) != `{"apply_review_text":"","is_check_apply":false}` ||
		!strings.Contains(string(r.Data), "need_check_apply") {
		t.Fatalf("%+v %s %s %s", r, got.Method, got.URL.Path, body)
	}
	reply = `{"status":"forbidden","msg":"冷却中"}`
	if r := c.OperateWork(context.Background(), s, "4690000000000007885", WorkCancelReview, []byte(`{}`)); r.Outcome != WriteRejected || *n != 2 ||
		got.URL.Path != "/items/categories/pe/4690000000000007885/cancel_review" || r.Msg != "冷却中" {
		t.Fatalf("%+v", r)
	}
}
