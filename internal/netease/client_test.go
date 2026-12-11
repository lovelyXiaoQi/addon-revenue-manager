package netease

import (
	"bytes"
	"context"
	"errors"
	"net/http"
	"net/http/cookiejar"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"
)

// 回复超过上限时返回 ErrResponseTooLarge（包在 *APIError / *LoginError 里），文字不变。
func TestResponseTooLarge(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		chunk := bytes.Repeat([]byte("x"), 1<<20)
		for written := 0; written <= apiBodyLimit; written += len(chunk) {
			if _, err := w.Write(chunk); err != nil {
				return // 客户端读够上限就不读了
			}
		}
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), APIBase: srv.URL, URSBase: srv.URL}
	ctx := context.Background()

	// 开发者平台接口：上限 32 MiB
	_, err := c.UserInfo(ctx, loggedIn(t))
	if ae := asAPIError(t, err); !errors.Is(err, ErrResponseTooLarge) || ae.HTTPStatus != 0 ||
		ae.Error() != "连接网易开发者平台失败：回复太大" {
		t.Fatalf("%v", err)
	}
	// 登录服务：上限 1 MiB
	_, err = c.NewLogin(testEmail, testPassword, nil).Start(ctx)
	if le := asLoginError(t, err); !errors.Is(err, ErrResponseTooLarge) || le.Message != "连接网易登录服务失败：回复太大" {
		t.Fatalf("%v", err)
	}
	// 文字保持原样：现在还有调用方按文字认它
	if ErrResponseTooLarge.Error() != "回复太大" {
		t.Fatal(ErrResponseTooLarge)
	}
}

func TestNewClientDefaults(t *testing.T) {
	c := NewClient()
	if c.APIBase != DefaultAPIBase || c.URSBase != DefaultURSBase || c.UserAgent != DefaultUserAgent ||
		c.HTTP == nil || c.HTTP.Timeout != 30*time.Second || c.Now == nil || c.Sleep == nil || c.rsaKey != nil {
		t.Fatalf("%+v", c)
	}
	if key, err := c.publicKey(); err != nil || key.N.BitLen() != 1024 {
		t.Fatalf("默认应用网易的公钥：%v", err)
	}
}

func TestRoute(t *testing.T) {
	ini := &url.URL{Scheme: "https", Host: ursHost, Path: "/dl/zj/mail/ini"}
	me := &url.URL{Scheme: "https", Host: apiHost, Path: "/items/categories/pe/1/incomes/", RawQuery: "begin_time=2026-11-03T16:00:00.000Z"}

	// 零值 Client 发往网易的真实地址
	var zero Client
	target, ck, err := zero.route(ini)
	if err != nil || target.String() != "https://dl.reg.163.com/dl/zj/mail/ini" || ck.Host != ursHost {
		t.Fatalf("%v %v %v", target, ck, err)
	}

	// 自定义地址（可以带路径前缀）只改发往哪里；Cookie 仍按真实主机名匹配，scheme 取实际发出的
	c := &Client{URSBase: "http://127.0.0.1:9/proxy/", APIBase: "https://127.0.0.1:10"}
	target, ck, err = c.route(ini)
	if err != nil || target.String() != "http://127.0.0.1:9/proxy/dl/zj/mail/ini" ||
		ck.Scheme != "http" || ck.Host != ursHost || ck.Path != "/dl/zj/mail/ini" {
		t.Fatalf("%v %v %v", target, ck, err)
	}
	target, ck, err = c.route(me)
	if err != nil || target.String() != "https://127.0.0.1:10/items/categories/pe/1/incomes/?begin_time=2026-11-03T16:00:00.000Z" ||
		ck.Host != apiHost {
		t.Fatalf("%v %v %v", target, ck, err)
	}

	// 其他主机照原样
	other := &url.URL{Scheme: "https", Host: "passport.126.net", Path: "/x"}
	if target, ck, err := c.route(other); err != nil || target != other || ck != other {
		t.Fatalf("%v %v %v", target, ck, err)
	}

	// 配置错了报错
	for _, base := range []string{"ftp://x", "not a url", "https://"} {
		if _, _, err := (&Client{APIBase: base}).route(me); err == nil {
			t.Errorf("%q 应报错", base)
		}
	}
}

func TestHTTPClientIsACopy(t *testing.T) {
	jar, _ := cookiejar.New(nil)
	orig := &http.Client{Jar: jar, Timeout: 5 * time.Second}
	hc := (&Client{HTTP: orig}).httpClient()
	if hc.Jar != nil || hc.CheckRedirect == nil || hc.Timeout != 5*time.Second {
		t.Fatalf("%+v", hc)
	}
	if orig.Jar != jar || orig.CheckRedirect != nil {
		t.Fatal("不该改调用方的 http.Client")
	}
	if err := hc.CheckRedirect(nil, nil); !errors.Is(err, http.ErrUseLastResponse) {
		t.Fatal("重定向应自己处理")
	}
	if (&Client{}).httpClient().Timeout != defaultTimeout {
		t.Fatal("没给 HTTP 时用默认超时")
	}
}

func TestSleepContext(t *testing.T) {
	if err := sleepContext(context.Background(), time.Millisecond); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := sleepContext(ctx, time.Hour); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
	if err := sleepContext(ctx, 0); !errors.Is(err, context.Canceled) {
		t.Fatal(err)
	}
}

func TestTimeoutWording(t *testing.T) {
	_, c, _ := newFakeNetEase(t)
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	_, err := c.UserInfo(ctx, loggedIn(t))
	if ae := asAPIError(t, err); ae.Message != "连接网易开发者平台失败：请求超时" || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("%v", err)
	}
	_, err = c.NewLogin(testEmail, testPassword, nil).Start(ctx)
	if le := asLoginError(t, err); le.Message != "连接网易登录服务失败：请求超时" {
		t.Fatalf("%v", err)
	}
}
