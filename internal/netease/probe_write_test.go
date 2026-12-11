package netease

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

// hostRewrite 把发往别的主机（文件服务器）的请求转到假服务器，原来的主机放进 X-Orig-Host。
type hostRewrite struct {
	base   http.RoundTripper
	target *url.URL
}

func (t hostRewrite) RoundTrip(req *http.Request) (*http.Response, error) {
	r := req.Clone(req.Context())
	r.Header.Set("X-Orig-Host", req.URL.Host)
	r.URL.Scheme, r.URL.Host, r.Host = t.target.Scheme, t.target.Host, t.target.Host
	return t.base.RoundTrip(r)
}

// probeServer 是一台假服务器：接口和文件服务器的请求都到它这里（文件服务器经 FileHTTP，接口经 HTTP）。
func probeServer(t *testing.T, h http.HandlerFunc) (*Client, *int32) {
	t.Helper()
	var n int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&n, 1)
		h(w, r)
	}))
	t.Cleanup(srv.Close)
	target, _ := url.Parse(srv.URL)
	rw := &http.Client{Transport: hostRewrite{base: srv.Client().Transport, target: target}}
	return &Client{HTTP: rw, FileHTTP: rw, APIBase: srv.URL}, &n
}

// 写探测只认几条路径：手机版的新建、更新、提审、撤回、自测、取消自测、删除；上架、改价、电脑版、不是 19 位的作品 ID 都不行。
func TestProbeWriteAllowed(t *testing.T) {
	id := "4690000000000007885"
	for _, c := range []struct {
		method, path string
		ok           bool
	}{
		{"POST", "items/categories/pe/upload", true}, {"POST", "items/categories/pe/" + id + "/update", true},
		{"PUT", "items/categories/pe/" + id + "/apply_review", true}, {"PUT", "items/categories/pe/" + id + "/cancel_review", true},
		{"PUT", "items/categories/pe/" + id + "/self-test-apply", true}, {"PUT", "items/categories/pe/" + id + "/cancel_self_test", true},
		{"DELETE", "items/categories/pe/" + id, true},
		{"PUT", "items/categories/pe/" + id + "/online", false}, {"PUT", "items/categories/pe/" + id + "/appoint_online", false},
		{"POST", "items/categories/pe/" + id + "/change_price", false}, {"POST", "items/categories/comp/upload", false},
		{"POST", "items/categories/pe/123/update", false}, {"GET", "items/categories/pe/upload", false}, {"POST", "incomes/apply", false},
		{"DELETE", "items/categories/pe/" + id + "/update", false}, {"POST", "items/categories/pe/upload/", false},
	} {
		if got := ProbeWriteAllowed(c.method, c.path); got != c.ok {
			t.Errorf("%s %s = %v", c.method, c.path, got)
		}
	}
	c, n := probeServer(t, func(w http.ResponseWriter, r *http.Request) {})
	if r := c.ProbeWrite(context.Background(), &Session{}, "PUT", "items/categories/pe/4690000000000007885/online", []byte("{}")); r.Outcome != WriteNotSent || *n != 0 {
		t.Fatalf("%+v，请求 %d 个", r, *n)
	}
}

// 试取文件：不带 Cookie 的 HEAD，只认 *.netease.com 的 https 地址。
func TestProbeFetch(t *testing.T) {
	var got *http.Request
	c, _ := probeServer(t, func(w http.ResponseWriter, r *http.Request) {
		got = r
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, "")
	})
	ctx := context.Background()
	if code, err := c.ProbeFetch(ctx, "https://x19.fp.ps.netease.com/file/a"); err != nil || code != http.StatusForbidden || got.Method != "HEAD" ||
		got.Header.Get("Cookie") != "" || got.Header.Get("X-Orig-Host") != "x19.fp.ps.netease.com" {
		t.Fatalf("%d %v", code, err)
	}
	if _, err := c.ProbeFetch(ctx, "https://evil.example/file/a"); err == nil {
		t.Fatal("别的主机也试取了")
	}
}

// 写探测才用的函数只给 cmd/neprobe 用：平台的包（internal 下别的包、cmd 下别的命令）不得引用。正式的写（WriteItem、
// GetFileToken、UploadFile、ParseFileToken、CheckUploadURL）在 write.go，平台的发送用的就是它们，不在这张名单里。
func TestProbeWriteOnlyForNeprobe(t *testing.T) {
	names := []string{"ProbeWrite(", "ProbeWriteGuarded(", "CheckProbeDLC(", "ProbeFetch(", "ProbeWriteAllowed(", "ProbeUpload("}
	for _, root := range []string{"..", filepath.Join("..", "..", "cmd")} {
		err := filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() && (d.Name() == "netease" || d.Name() == "neprobe") {
				return filepath.SkipDir
			}
			if d.IsDir() || !strings.HasSuffix(path, ".go") {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for _, name := range names {
				if strings.Contains(string(data), "."+name) {
					t.Errorf("%s 引用了 %s", path, name)
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

// b84：写探测的正文里主包只能是登记的测试主包，名单、online_dlc_id、relate_item_id 里只能是登记的测试作品；对不上的一个字节都不发。
func TestCheckProbeDLC(t *testing.T) {
	const master, main, slave2, real = "4690000000000001111", "4690000000000007885", "4690000000000002222", "4690000000000009999"
	g := ProbeDLCGuard{Master: master, Works: []string{main, master, slave2}}
	ok := func(body string) {
		t.Helper()
		if err := CheckProbeDLC([]byte(body), g); err != nil {
			t.Errorf("%s：%v", body, err)
		}
	}
	bad := func(body string, guard ProbeDLCGuard) {
		t.Helper()
		if err := CheckProbeDLC([]byte(body), guard); err == nil {
			t.Errorf("%s 应拒绝", body)
		}
	}
	for _, b := range []string{"", `{"info":"x"}`, `{"dlc_info":null}`,
		`{"dlc_info":{"dlc_switch":false,"dlc_type":"off","master":null,"slave_list":null}}`,
		`{"dlc_info":{"dlc_switch":true,"dlc_type":"master","master":{},"slave_list":[]}}`, // MCDevManager 的写法
		`{"dlc_info":{"dlc_switch":true,"dlc_type":"slave","master":{"item_id":"` + master + `","item_name":"主包"}}}`,
		`{"dlc_info":{"dlc_type":"slave","master":{"item_id":` + master + `},"slave_list":[{"item_id":"` + slave2 + `"},{"item_id":"` + main + `"}]}}`,
		`{"dlc_info":{"dlc_type":"slave","master":{"item_id":"` + master + `"},"slave_list":[{"item_id":"","item_name":"新建的自己"}]}}`,
		`{"online_dlc_id":"` + master + `","relate_item_id":""}`, `{"online_dlc_id":null,"relate_item_id":0}`} {
		ok(b)
	}
	for _, b := range []string{
		`{"dlc_info":{"dlc_type":"slave","master":{"item_id":"` + real + `"}}}`,                                             // 真主包
		`{"dlc_info":{"dlc_type":"slave","master":{"item_id":"` + main + `"}}}`,                                             // 测试作品，但不是登记的主包
		`{"dlc_info":{"dlc_type":"slave","master":{"item_id":""}}}`,                                                         // 空编号
		`{"dlc_info":{"dlc_type":"slave","master":{"item_name":"没有编号"}}}`,                                                   // 没有编号
		`{"dlc_info":{"dlc_type":"slave","master":"` + master + `"}}`,                                                       // 不是对象
		`{"dlc_info":{"dlc_type":"slave","master":{"item_id":"` + master + `"},"slave_list":[{"item_id":"` + real + `"}]}}`, // 名单里有外面的
		`{"dlc_info":{"slave_list":[{"item_name":"没有编号"}]}}`,
		`{"dlc_info":{"slave_list":{"item_id":"` + main + `"}}}`,
		`{"dlc_info":"slave"}`, `{"online_dlc_id":"` + real + `"}`, `{"relate_item_id":` + real + `}`, `[1]`, `不是 JSON`,
	} {
		bad(b, g)
	}
	// 还没登记测试主包：任何主包都不认（ProbeWrite 就是这样）。
	bad(`{"dlc_info":{"dlc_type":"slave","master":{"item_id":"`+master+`"}}}`, ProbeDLCGuard{Works: []string{main}})
	c, n := probeServer(t, func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, `{"status":"ok"}`) })
	body := []byte(`{"dlc_info":{"dlc_type":"slave","master":{"item_id":"` + master + `"}}}`)
	path := "items/categories/pe/" + main + "/update"
	if r := c.ProbeWrite(context.Background(), &Session{}, "POST", path, body); r.Outcome != WriteNotSent || *n != 0 {
		t.Fatalf("ProbeWrite 不认任何主包：%+v，请求 %d 个", r, *n)
	}
	if r := c.ProbeWriteGuarded(context.Background(), &Session{}, "POST", path, body, g); r.Outcome != WriteOK || *n != 1 {
		t.Fatalf("登记的测试主包：%+v，请求 %d 个", r, *n)
	}
}
