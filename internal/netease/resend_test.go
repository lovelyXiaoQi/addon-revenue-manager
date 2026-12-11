package netease

// 写作品的 POST 在各种"断"的情形下 net/http 不会自己再发一次（r10 评审的复现，原样留作回归）。

import (
	"context"
	"crypto/tls"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

// 照生产的配置：Client.HTTP 是 30 秒超时的 http.Client，Transport 是 DefaultTransport 的克隆（Egress 的 newTransport 同样）。
func resendClient(t *testing.T, srv *httptest.Server, h2 bool) *Client {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	tr.TLSClientConfig = srv.Client().Transport.(*http.Transport).TLSClientConfig.Clone()
	if !h2 {
		tr.ForceAttemptHTTP2 = false
		tr.TLSClientConfig.NextProtos = []string{"http/1.1"}
		tr.TLSNextProto = map[string]func(string, *tls.Conn) http.RoundTripper{}
	}
	return &Client{HTTP: &http.Client{Transport: tr, Timeout: 30 * time.Second}, APIBase: srv.URL, URSBase: srv.URL}
}

func TestPostNeverResent(t *testing.T) {
	for _, h2 := range []bool{false, true} {
		for _, mode := range []string{"close-after-body", "abort-handler", "close-before-read", "slow-timeout"} {
			var writes, reads atomic.Int32
			srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					reads.Add(1)
					_, _ = io.WriteString(w, `{"status":"ok","data":{}}`)
					return
				}
				writes.Add(1)
				switch mode {
				case "close-after-body":
					_, _ = io.ReadAll(r.Body)
					if hj, ok := w.(http.Hijacker); ok {
						c, _, _ := hj.Hijack()
						c.Close()
						return
					}
					panic(http.ErrAbortHandler)
				case "abort-handler":
					_, _ = io.ReadAll(r.Body)
					panic(http.ErrAbortHandler)
				case "close-before-read":
					if hj, ok := w.(http.Hijacker); ok {
						c, _, _ := hj.Hijack()
						c.Close()
						return
					}
					panic(http.ErrAbortHandler)
				case "slow-timeout":
					_, _ = io.ReadAll(r.Body)
					select {
					case <-r.Context().Done():
					case <-time.After(3 * time.Second):
					}
				}
			}))
			srv.EnableHTTP2 = h2
			srv.StartTLS()
			c := resendClient(t, srv, h2)
			s, _ := SessionFromCookieHeader("NTES_SESS=x")
			ctx := context.Background()
			// 先读一次，让写请求走复用的连接（net/http 只对复用的连接考虑自动重试）。
			if _, err := c.apiGetLimit(ctx, s, "users/me", "", smallBodyLimit); err != nil {
				t.Logf("预热：%v", err)
			}
			wctx := ctx
			var cancel context.CancelFunc
			if mode == "slow-timeout" {
				wctx, cancel = context.WithTimeout(ctx, 500*time.Millisecond)
			}
			res := c.WriteItem(wctx, s, "", []byte(`{"item_name":"x"}`))
			if cancel != nil {
				cancel()
			}
			time.Sleep(200 * time.Millisecond)
			t.Logf("h2=%v %-18s → 结果 %s（%s），服务器收到写请求 %d 次", h2, mode, res.Outcome, res.Reason, writes.Load())
			if writes.Load() > 1 {
				t.Errorf("h2=%v %s：写请求被发了 %d 次", h2, mode, writes.Load())
			}
			srv.Close()
		}
	}
}

// 写作品不受 Client.HTTP 的总超时限制（r10 M2）：Client.HTTP 照生产配一个总超时（按比例缩短：生产 30 秒、这里 100 毫秒），
// 假网易过了这个时间（生产的情形是 45 秒）才回——读请求超时，写请求等到了回复、只发了一次；写的超时只看 ctx。
func TestWriteIgnoresHTTPClientTimeout(t *testing.T) {
	var writes atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost {
			writes.Add(1)
		}
		_, _ = io.ReadAll(r.Body)
		select {
		case <-time.After(400 * time.Millisecond):
		case <-r.Context().Done():
			return
		}
		_, _ = io.WriteString(w, `{"status":"ok","data":{"item_id":"4690000000000007885"}}`)
	}))
	defer srv.Close()
	c := resendClient(t, srv, false)
	c.HTTP.Timeout = 100 * time.Millisecond
	s, _ := SessionFromCookieHeader("NTES_SESS=x")
	if _, err := c.apiGetLimit(context.Background(), s, "users/me", "", smallBodyLimit); err == nil {
		t.Fatal("读请求应当超时（总超时照旧）")
	}
	res := c.WriteItem(context.Background(), s, "", []byte(`{"item_name":"x"}`))
	if res.Outcome != WriteOK || writes.Load() != 1 {
		t.Fatalf("写：%s（%s），收到 %d 次", res.Outcome, res.Reason, writes.Load())
	}
	// 写的超时看 ctx：ctx 先到期时结果不明，也只发了一次。
	ctx, cancel := context.WithTimeout(context.Background(), 150*time.Millisecond)
	defer cancel()
	if res := c.WriteItem(ctx, s, "", []byte(`{"item_name":"x"}`)); res.Outcome != WriteUnknown || writes.Load() != 2 {
		t.Fatalf("ctx 到期：%s，收到 %d 次", res.Outcome, writes.Load())
	}
}
