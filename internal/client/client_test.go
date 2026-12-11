package client

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const secret = "arris_pat_CLIENT-SECRET-0123456789"

// 平台地址只认 https（本机调试的 http 除外）；令牌写法不对不建客户端。
func TestBaseURL(t *testing.T) {
	for _, bad := range []string{"http://arris.example", "ftp://x", "https://u:p@arris.example", "https://arris.example/?a=1", "arris.example", ""} {
		if _, err := New(bad, secret, nil); err == nil {
			t.Errorf("%q 认了", bad)
		}
	}
	for _, ok := range []string{"https://arris.example", "https://arris.example/sub/", "http://localhost:8080", "http://127.0.0.1:1"} {
		if _, err := New(ok, secret, nil); err != nil {
			t.Errorf("%q：%v", ok, err)
		}
	}
	if _, err := New("https://arris.example", "ghp_xxx", nil); err == nil {
		t.Fatal("别的令牌也认")
	}
}

// 不跟随跳转；错误里没有令牌（即使平台把请求头回显进说明）；带 Bearer、User-Agent。
func TestNoRedirectNoLeak(t *testing.T) {
	var sawAuth, sawUA string
	ts := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawAuth, sawUA = r.Header.Get("Authorization"), r.Header.Get("User-Agent")
		switch r.URL.Path {
		case "/api/auth/token-info":
			http.Redirect(w, r, "https://evil.example/steal", http.StatusFound)
		default:
			w.Header().Set("Retry-After", "7")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"code":"upload_busy","detail":"回显：` + r.Header.Get("Authorization") + `"}`))
		}
	}))
	defer ts.Close()
	c, err := New(ts.URL, secret, ts.Client())
	if err != nil {
		t.Fatal(err)
	}
	c.UserAgent = "arrisctl/1.0"
	_, err = c.TokenInfo(context.Background())
	if err == nil || !strings.Contains(err.Error(), "跳转") || sawAuth != "Bearer "+secret || sawUA != "arrisctl/1.0" {
		t.Fatalf("%v %q %q", err, sawAuth, sawUA)
	}
	_, err = c.Get(context.Background(), 1)
	ae, ok := err.(*APIError)
	if !ok || ae.RetryAfter != 7 || !IsCode(err, "upload_busy") || strings.Contains(err.Error(), "CLIENT-SECRET") {
		t.Fatalf("%v", err)
	}
}
