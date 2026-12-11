package main

import (
	"context"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/netease"
)

const testCaptchaID = "0123456789abcdef0123456789abcdef"

var (
	tokenPattern = regexp.MustCompile(`name="neprobe-token" content="([0-9a-f]+)"`)
	roundPattern = regexp.MustCompile(`name="neprobe-round" content="(\d+)"`)
)

type pageInfo struct {
	url, origin, token string
	round              int
	header             http.Header
	body               string
}

// openPage 像浏览器一样打开父页面，读出里面的令牌和第几次验证。
func openPage(t *testing.T, url string) pageInfo {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	p := pageInfo{url: url, origin: strings.TrimSuffix(url, "/"), header: resp.Header, body: string(body)}
	if m := tokenPattern.FindStringSubmatch(p.body); m != nil {
		p.token = m[1]
	}
	if m := roundPattern.FindStringSubmatch(p.body); m != nil {
		p.round, _ = strconv.Atoi(m[1])
	}
	return p
}

// submit 像父页面的脚本一样提交验证结果。
func submit(t *testing.T, p pageInfo, token string, round int, validate string, mutate func(*http.Request)) int {
	t.Helper()
	body := `{"token":"` + token + `","round":` + strconv.Itoa(round) + `,"validate":"` + validate + `"}`
	req, _ := http.NewRequest(http.MethodPost, p.url+"submit", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", p.origin)
	req.Header.Set("Sec-Fetch-Site", "same-origin")
	if mutate != nil {
		mutate(req)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	return resp.StatusCode
}

type askResult struct {
	validate string
	err      error
}

// ask 在后台等一道验证，页面准备好后把地址交回来。
func ask(t *testing.T, s *captchaServer, ctx context.Context, kind string, round int) (pageInfo, <-chan askResult) {
	t.Helper()
	ready := make(chan string, 1)
	done := make(chan askResult, 1)
	go func() {
		v, err := s.Ask(ctx, kind, testCaptchaID, round, func(url string) { ready <- url })
		done <- askResult{v, err}
	}()
	select {
	case url := <-ready:
		return openPage(t, url), done
	case r := <-done:
		t.Fatalf("Ask 提前结束：%v", r.err)
	case <-time.After(5 * time.Second):
		t.Fatal("页面没准备好")
	}
	return pageInfo{}, nil
}

func wait(t *testing.T, done <-chan askResult) askResult {
	t.Helper()
	select {
	case r := <-done:
		return r
	case <-time.After(5 * time.Second):
		t.Fatal("Ask 没有结束")
	}
	return askResult{}
}

func TestCaptchaServerRoundTrip(t *testing.T) {
	s, err := startCaptchaServer(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if !strings.HasPrefix(s.URL(), "http://127.0.0.1:") {
		t.Fatalf("只该监听本机：%s", s.URL())
	}
	p, done := ask(t, s, context.Background(), netease.CaptchaSlide, 1)
	if p.token == "" || p.token != s.token || p.round != 1 {
		t.Fatalf("父页面里应有令牌和第几次：%+v", p)
	}
	// 父页面：验证码放在 sandbox 的 iframe 里，CSP 只放行自己的脚本
	if !strings.Contains(p.body, `<iframe id="captcha" sandbox="allow-scripts" src="/frame?round=1"`) ||
		!strings.Contains(p.header.Get("Content-Security-Policy"), "script-src "+scriptHash(parentScript)) ||
		!strings.Contains(p.header.Get("Content-Security-Policy"), "frame-ancestors 'none'") ||
		p.header.Get("X-Frame-Options") != "DENY" || p.header.Get("Cache-Control") != "no-store" ||
		!strings.Contains(p.body, "<script>"+parentScript+"</script>") || !strings.Contains(p.body, "滑块验证") {
		t.Fatalf("父页面：%v\n%s", p.header, p.body)
	}
	// 验证码页就是 netease.CaptchaFrame 的输出，带它自己的 CSP
	resp, err := http.Get(s.URL() + "frame?round=1")
	if err != nil {
		t.Fatal(err)
	}
	frame, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	wantPage, wantCSP, _ := netease.CaptchaFrame(netease.CaptchaSlide, testCaptchaID)
	if string(frame) != string(wantPage) || resp.Header.Get("Content-Security-Policy") != wantCSP ||
		resp.Header.Get("X-Frame-Options") != "SAMEORIGIN" {
		t.Fatalf("验证码页：%v", resp.Header)
	}

	if code := submit(t, p, p.token, 1, "validate-from-yidun", nil); code != http.StatusOK {
		t.Fatalf("提交：%d", code)
	}
	if r := wait(t, done); r.err != nil || r.validate != "validate-from-yidun" {
		t.Fatalf("%+v", r)
	}
	// 同一道题只收一次
	if code := submit(t, p, p.token, 1, "again", nil); code != http.StatusConflict {
		t.Fatalf("重复提交：%d", code)
	}
}

func TestCaptchaServerRejectsForgedSubmissions(t *testing.T) {
	s, err := startCaptchaServer(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	p, done := ask(t, s, context.Background(), netease.CaptchaSmart, 1)
	if p.token == "" {
		t.Fatal("父页面里没有令牌")
	}
	cases := []struct {
		name   string
		token  string
		round  int
		mutate func(*http.Request)
		want   int
	}{
		{"没有令牌", "", 1, nil, http.StatusForbidden},
		{"令牌不对", strings.Repeat("0", 64), 1, nil, http.StatusForbidden},
		{"别的网页（Origin）", s.token, 1, func(r *http.Request) { r.Header.Set("Origin", "https://evil.example") }, http.StatusForbidden},
		{"别的网页（Sec-Fetch-Site）", s.token, 1, func(r *http.Request) { r.Header.Set("Sec-Fetch-Site", "cross-site") }, http.StatusForbidden},
		{"DNS 重绑定（Host 不对）", s.token, 1, func(r *http.Request) { r.Host = "evil.example:" + strings.Split(s.addr, ":")[1] }, http.StatusForbidden},
		{"表单格式（跨站表单不用预检）", s.token, 1, func(r *http.Request) { r.Header.Set("Content-Type", "text/plain") }, http.StatusUnsupportedMediaType},
		{"过期的那一次", s.token, 2, nil, http.StatusConflict},
		{"GET", s.token, 1, func(r *http.Request) { r.Method = http.MethodGet }, http.StatusMethodNotAllowed},
	}
	for _, tc := range cases {
		if code := submit(t, p, tc.token, tc.round, "forged", tc.mutate); code != tc.want {
			t.Errorf("%s：HTTP %d，应为 %d", tc.name, code, tc.want)
		}
	}
	// 被拒的提交都不算数：Ask 还在等，交上正确的才结束
	select {
	case r := <-done:
		t.Fatalf("伪造的提交不该被收下：%+v", r)
	default:
	}
	if code := submit(t, p, p.token, 1, "real", nil); code != http.StatusOK {
		t.Fatalf("%d", code)
	}
	if r := wait(t, done); r.validate != "real" {
		t.Fatalf("%+v", r)
	}
}

func TestCaptchaServerRejectsEmptyOrHugeValidate(t *testing.T) {
	s, err := startCaptchaServer(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	p, _ := ask(t, s, ctx, netease.CaptchaClick, 1)
	for _, v := range []string{"", "   ", strings.Repeat("v", maxValidateLen+1)} {
		if code := submit(t, p, p.token, 1, v, nil); code != http.StatusBadRequest {
			t.Errorf("%d 个字符：%d", len(v), code)
		}
	}
}

func TestCaptchaServerTimeoutAndCancel(t *testing.T) {
	s, err := startCaptchaServer(30 * time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	_, done := ask(t, s, context.Background(), netease.CaptchaSlide, 1)
	if r := wait(t, done); r.err == nil || !strings.Contains(r.err.Error(), "没有收到验证结果") {
		t.Fatalf("应超时：%+v", r)
	}

	s.timeout = time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	_, done = ask(t, s, ctx, netease.CaptchaSlide, 2)
	cancel()
	if r := wait(t, done); !errors.Is(r.err, context.Canceled) {
		t.Fatalf("应随 ctx 取消：%+v", r)
	}
}

func TestCaptchaServerNewRoundInvalidatesOldPage(t *testing.T) {
	s, err := startCaptchaServer(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	// 工具里一次只等一道验证：第 1 次结束（这里是取消）之后才出第 2 次。
	ctx1, cancel1 := context.WithCancel(context.Background())
	old, done1 := ask(t, s, ctx1, netease.CaptchaSlide, 1)
	cancel1()
	wait(t, done1)
	p, done := ask(t, s, context.Background(), netease.CaptchaSlide, 2)
	if p.round != 2 {
		t.Fatalf("%+v", p)
	}
	// 旧页面交上来的结果不算
	if code := submit(t, old, old.token, 1, "old", nil); code != http.StatusConflict {
		t.Fatalf("%d", code)
	}
	if resp, err := http.Get(s.URL() + "frame?round=1"); err != nil || resp.StatusCode != http.StatusConflict {
		t.Fatalf("旧的验证码页：%v %v", resp.StatusCode, err)
	}
	if code := submit(t, p, p.token, 2, "new", nil); code != http.StatusOK {
		t.Fatalf("%d", code)
	}
	if r := wait(t, done); r.validate != "new" {
		t.Fatalf("%+v", r)
	}
}

func TestCaptchaServerBadChallengeAndClose(t *testing.T) {
	s, err := startCaptchaServer(time.Minute)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Ask(context.Background(), "puzzle", testCaptchaID, 1, nil); err == nil {
		t.Error("不认识的验证码种类应报错")
	}
	if _, err := s.Ask(context.Background(), netease.CaptchaSmart, "not-hex", 1, nil); err == nil {
		t.Error("坏的验证码 ID 应报错")
	}
	// 还没有验证时，页面只说没有待完成的验证
	if p := openPage(t, s.URL()); p.token != "" || !strings.Contains(p.body, "现在没有待完成的验证") {
		t.Errorf("%s", p.body)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	if _, err := http.Get(s.URL()); err == nil {
		t.Fatal("关掉之后不该再能打开")
	}
}
