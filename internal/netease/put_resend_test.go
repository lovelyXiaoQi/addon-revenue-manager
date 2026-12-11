package netease

// 作品操作（提审、撤回提审）的 PUT 在各种"断"的情形下 net/http 不会自己再发一次（r11 评审的复现，原样留作回归；客户端的配置同
// resend_test.go 的 resendClient）。

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"
)

func TestPutNeverResent(t *testing.T) {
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
			res := c.OperateWork(wctx, s, "4600000000000000001", WorkApplyReview, []byte(`{"apply_review_text":"","is_check_apply":false}`))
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
