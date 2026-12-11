package netease

import (
	"bytes"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"strings"
	"testing"
	"time"
)

var (
	testNow    = time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)
	ursLoginL  = "https://dl.reg.163.com/dl/zj/mail/l"
	apiUsersMe = "https://mc-launcher.webapp.163.com/users/me"
)

func setCookies(lines ...string) http.Header {
	h := http.Header{}
	for _, l := range lines {
		h.Add("Set-Cookie", l)
	}
	return h
}

func TestCookiesFollowDomainRules(t *testing.T) {
	s := &Session{}
	future := testNow.Add(24 * time.Hour).Format(http.TimeFormat)
	s.store(mustURL(t, ursLoginL), setCookies(
		"NTES_SESS=sess-1; Domain=.163.com; Path=/; HttpOnly; Secure",
		"l_s_device=dev-1; Path=/; Expires="+future, // 没写 Domain：只属于 dl.reg.163.com
		"P_INFO=p-1; Domain=163.com; Path=/",        // 不带点的 Domain 同样覆盖子域
		"evil=1; Domain=example.com; Path=/",        // 别人的域
		"tld=1; Domain=com; Path=/",                 // 顶级域
		"sibling=1; Domain=webapp.163.com; Path=/",  // 不是 dl.reg.163.com 的上级域
		"broken", // 不是 Cookie
	), testNow)

	if got := s.header(mustURL(t, apiUsersMe), testNow); got != "NTES_SESS=sess-1; P_INFO=p-1" {
		t.Fatalf("业务接口带的 Cookie：%q", got)
	}
	if got := s.header(mustURL(t, "https://dl.reg.163.com/dl/zj/mail/gt"), testNow); got != "NTES_SESS=sess-1; l_s_device=dev-1; P_INFO=p-1" {
		t.Fatalf("登录服务带的 Cookie：%q", got)
	}
	// 主机名大小写、末尾的点不影响匹配
	if got := s.header(mustURL(t, "https://MC-Launcher.WebApp.163.com./users/me"), testNow); got != "NTES_SESS=sess-1; P_INFO=p-1" {
		t.Fatalf("大小写：%q", got)
	}
	// Secure 的只走 https
	if got := s.header(mustURL(t, "http://mc-launcher.webapp.163.com/users/me"), testNow); got != "P_INFO=p-1" {
		t.Fatalf("http 下：%q", got)
	}
	// 163.com 本身也匹配 .163.com；相似但不同的域不匹配
	if got := s.header(mustURL(t, "https://163.com/"), testNow); got != "NTES_SESS=sess-1; P_INFO=p-1" {
		t.Fatalf("163.com：%q", got)
	}
	if got := s.header(mustURL(t, "https://evil163.com/"), testNow); got != "" {
		t.Fatalf("evil163.com：%q", got)
	}
	if s.count() != 3 {
		t.Fatalf("罐里应只有 3 个 Cookie，实际 %d", s.count())
	}
}

func TestCookiePaths(t *testing.T) {
	s := &Session{}
	s.store(mustURL(t, ursLoginL), setCookies(
		"auto=1",                // 默认路径：/dl/zj/mail
		"root=1; Path=/",        // 路径 /
		"dl=1; Path=/dl",        // /dl 和 /dl/… 都匹配，/dlx 不匹配
		"slash=1; Path=/dl/zj/", // 以 / 结尾
		"rel=1; Path=relative",  // 不以 / 开头：当没写
	), testNow)
	cases := map[string]string{
		"https://dl.reg.163.com/dl/zj/mail/gt": "auto=1; rel=1; slash=1; dl=1; root=1",
		"https://dl.reg.163.com/dl/zj/mail":    "auto=1; rel=1; slash=1; dl=1; root=1",
		"https://dl.reg.163.com/dl/zj/mailbox": "slash=1; dl=1; root=1",
		"https://dl.reg.163.com/dl/zj":         "dl=1; root=1",
		"https://dl.reg.163.com/dlx":           "root=1",
		"https://dl.reg.163.com":               "root=1",
	}
	for u, want := range cases {
		if got := s.header(mustURL(t, u), testNow); got != want {
			t.Errorf("%s: got %q, want %q", u, got, want)
		}
	}
	if got := defaultPath("/users/me"); got != "/users" {
		t.Errorf("defaultPath(/users/me) = %q", got)
	}
	if got := defaultPath("/login"); got != "/" {
		t.Errorf("defaultPath(/login) = %q", got)
	}
}

func TestCookieExpiryAndDeletion(t *testing.T) {
	s := &Session{}
	u := mustURL(t, ursLoginL)
	s.store(u, setCookies(
		"a=1; Path=/; Max-Age=3600",
		"b=1; Path=/; Expires="+testNow.Add(2*time.Hour).Format(http.TimeFormat),
		"c=1; Path=/; Expires=Wed, 21-Oct-37 07:28:00 GMT", // 两位年份，net/http 不认
		"d=1; Path=/",
		"e=1; Path=/",
		"f=1; Path=/",
		"g=1; Path=/; Expires=not a date", // 解析不了：当会话 Cookie
	), testNow)
	byName := map[string]cookie{}
	for _, c := range s.cookies {
		byName[c.Name] = c
	}
	if byName["a"].Expires != testNow.Unix()+3600 || byName["b"].Expires != testNow.Add(2*time.Hour).Unix() {
		t.Fatalf("过期时间：%+v %+v", byName["a"], byName["b"])
	}
	if want := time.Date(2037, 10, 21, 7, 28, 0, 0, time.UTC).Unix(); byName["c"].Expires != want {
		t.Fatalf("两位年份：%d", byName["c"].Expires)
	}
	if byName["d"].Expires != 0 || byName["g"].Expires != 0 {
		t.Fatal("会话 Cookie 不该有过期时间")
	}

	// Max-Age=0、负数、已过的 Expires 都是删除；不存在的删了也不算变化。
	s.ResetChanged()
	s.store(u, setCookies("d=; Path=/; Max-Age=0"), testNow)
	if !s.Changed() || s.Has("d") {
		t.Fatal("Max-Age=0 应删除")
	}
	s.store(u, setCookies("e=x; Path=/; Max-Age=-1", "f=x; Path=/; Expires=Thu, 01 Jan 1970 00:00:00 GMT"), testNow)
	if s.Has("e") || s.Has("f") {
		t.Fatal("负的 Max-Age、过去的 Expires 应删除")
	}
	s.ResetChanged()
	s.store(u, setCookies("nothing=; Path=/; Max-Age=0"), testNow)
	if s.Changed() {
		t.Fatal("删除不存在的 Cookie 不算变化")
	}
	// 只删同路径的
	s.store(u, setCookies("a=; Path=/other; Max-Age=0"), testNow)
	if !s.Has("a") {
		t.Fatal("路径不同的不该被删")
	}

	// 时间过了，发请求前清掉，并算作变化。
	s.ResetChanged()
	later := testNow.Add(90 * time.Minute)
	if got := s.header(mustURL(t, "https://dl.reg.163.com/"), later); got != "b=1; c=1; g=1" {
		t.Fatalf("一个半小时后：%q", got)
	}
	if !s.Changed() || s.Has("a") {
		t.Fatal("过期的应被清掉并标记变化")
	}
}

func TestChangedTracking(t *testing.T) {
	s := &Session{}
	u := mustURL(t, apiUsersMe)
	if s.Changed() {
		t.Fatal("新会话不该是变化的")
	}
	s.store(u, setCookies("NTES_SESS=v1; Domain=.163.com; Path=/", "other=1; Domain=.163.com; Path=/"), testNow)
	if !s.Changed() {
		t.Fatal("新增应算变化")
	}
	s.ResetChanged()
	s.store(u, setCookies("NTES_SESS=v1; Domain=.163.com; Path=/"), testNow)
	if s.Changed() {
		t.Fatal("原样再设一次不算变化")
	}
	s.store(u, setCookies("NTES_SESS=v2; Domain=.163.com; Path=/"), testNow)
	if !s.Changed() {
		t.Fatal("改值应算变化")
	}
	// 原位替换：仍排在 other 前面
	if got := s.header(u, testNow); got != "NTES_SESS=v2; other=1" {
		t.Fatalf("替换后：%q", got)
	}
	s.ResetChanged()
	s.store(u, setCookies("NTES_SESS=v2; Domain=.163.com; Path=/; Max-Age=60"), testNow)
	if !s.Changed() {
		t.Fatal("改过期时间应算变化")
	}
	s.ResetChanged()
	// 同名但域不同是另一个 Cookie
	s.store(u, setCookies("NTES_SESS=host-only; Path=/"), testNow)
	if !s.Changed() || s.count() != 3 {
		t.Fatalf("不同域应是新 Cookie：%d", s.count())
	}
	if !s.Has("NTES_SESS") || s.Has("missing") {
		t.Fatal("Has 不对")
	}
	var nilSession *Session
	if nilSession.Has("NTES_SESS") || nilSession.Persistent().count() != 0 {
		t.Fatal("nil 会话")
	}
}

func TestPersistentKeepsOnlyDeviceCookies(t *testing.T) {
	s := &Session{}
	s.store(mustURL(t, ursLoginL), setCookies(
		"l_s_device=dev-1; Path=/; Max-Age=86400",
		"NTES_SESS=sess; Domain=.163.com; Path=/; Max-Age=86400", // 有过期时间也不要
		"S_INFO=s; Domain=.163.com; Path=/",                      // 会话 Cookie
	), testNow)
	p := s.Persistent()
	if p.count() != 1 || !p.Has("l_s_device") || p.Has("NTES_SESS") || p.Changed() {
		t.Fatalf("Persistent：%d 个", p.count())
	}
	// 拷贝是独立的
	p.store(mustURL(t, ursLoginL), setCookies("x=1; Path=/"), testNow)
	if s.Has("x") {
		t.Fatal("Persistent 应返回拷贝")
	}
}

func TestSessionJSONRoundTrip(t *testing.T) {
	s := &Session{}
	s.store(mustURL(t, ursLoginL), setCookies(
		"NTES_SESS=sess; Domain=.163.com; Path=/; Secure",
		"l_s_device=dev-1; Path=/; Max-Age=86400",
	), testNow)
	raw, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	want := fmt.Sprintf(`{"cookies":[{"name":"NTES_SESS","value":"sess","domain":".163.com","path":"/","expires":0,"secure":true},`+
		`{"name":"l_s_device","value":"dev-1","domain":"dl.reg.163.com","path":"/","expires":%d,"secure":false}]}`, testNow.Unix()+86400)
	if string(raw) != want {
		t.Fatalf("got  %s\nwant %s", raw, want)
	}
	var back Session
	if err := json.Unmarshal(raw, &back); err != nil {
		t.Fatal(err)
	}
	if back.Changed() {
		t.Fatal("解码后不该是变化的")
	}
	for _, u := range []string{ursLoginL, apiUsersMe} {
		if a, b := s.header(mustURL(t, u), testNow), back.header(mustURL(t, u), testNow); a != b {
			t.Fatalf("%s: %q != %q", u, a, b)
		}
	}
	empty, _ := json.Marshal(&Session{})
	if string(empty) != `{"cookies":[]}` {
		t.Fatalf("空会话：%s", empty)
	}

	bad := []string{
		`{"cookies":[{"name":"bad name","value":"v","domain":".163.com","path":"/"}]}`,
		`{"cookies":[{"name":"n","value":"SECRET;x=1","domain":".163.com","path":"/"}]}`,
		`{"cookies":[{"name":"n","value":"SECRET\r\nX: y","domain":".163.com","path":"/"}]}`,
		`{"cookies":[{"name":"n","value":"SECRET","domain":"","path":"/"}]}`,
		`{"cookies":[{"name":"n","value":"SECRET","domain":".163.com","path":"x"}]}`,
		`{"cookies":[{"name":"n","value":"SECRET","domain":".163.com","path":"/","expires":-1}]}`,
		`{"cookies":"SECRET"}`,
		`not json SECRET`,
	}
	for _, doc := range bad {
		var s Session
		err := json.Unmarshal([]byte(doc), &s)
		if err == nil {
			t.Errorf("应拒绝：%s", doc)
			continue
		}
		if strings.Contains(err.Error(), "SECRET") {
			t.Errorf("错误信息泄露了 Cookie 值：%v", err)
		}
	}
}

func TestSessionFromCookieHeader(t *testing.T) {
	cases := []struct {
		in   string
		want string // 发往业务接口时的 Cookie 头
	}{
		{"NTES_SESS=abc; P_INFO=p|1|x", "NTES_SESS=abc; P_INFO=p|1|x"},
		{"Cookie: NTES_SESS=abc; S_INFO=s", "NTES_SESS=abc; S_INFO=s"},
		{"cookie:NTES_SESS=abc", "NTES_SESS=abc"},
		{"Set-Cookie: NTES_SESS=abc; Domain=.163.com; Path=/; Expires=Wed, 21 Oct 2026 07:28:00 GMT; HttpOnly; Secure",
			"NTES_SESS=abc"},
		{"Set-Cookie: NTES_SESS=abc; Path=/; HttpOnly\nSet-Cookie: P_INFO=p; Max-Age=100; SameSite=Lax\r\n",
			"NTES_SESS=abc; P_INFO=p"},
		{"  NTES_SESS = abc ;  other=1 ;", "NTES_SESS=abc; other=1"},
		{"NTES_SESS=first; NTES_SESS=second", "NTES_SESS=first"},
		{"weird name=1; NTES_SESS=abc", "NTES_SESS=abc"},   // 名字不合法的跳过
		{"abcDEF123+/xyz==", "NTES_SESS=abcDEF123+/xyz=="}, // 只粘了值
		{"  abcDEF123  \n", "NTES_SESS=abcDEF123"},
	}
	for _, c := range cases {
		s, err := SessionFromCookieHeader(c.in)
		if err != nil {
			t.Errorf("%q: %v", c.in, err)
			continue
		}
		if got := s.header(mustURL(t, apiUsersMe), testNow); got != c.want {
			t.Errorf("%q: got %q, want %q", c.in, got, c.want)
		}
		for _, ck := range s.cookies {
			if ck.Domain != ".163.com" || ck.Path != "/" || ck.Expires != 0 || ck.Secure {
				t.Errorf("%q: 粘贴的 Cookie 属性不对 %+v", c.in, ck)
			}
		}
	}

	bad := []string{
		"",
		"   ",
		"P_INFO=SECRET1; S_INFO=SECRET2", // 没有 NTES_SESS
		"NTES_SESS=; P_INFO=SECRET1",     // 空值
		"SECRET1 SECRET2",                // 有空白，不是单个值
		"SECRET1=SECRET2",                // = 不在末尾
		"NTES_SESS=SECRET1\x01; other=1", // 值里有控制字符
		strings.Repeat("A", 17<<10),      // 太长
	}
	for _, in := range bad {
		_, err := SessionFromCookieHeader(in)
		if err == nil {
			t.Errorf("%q 应报错", in)
			continue
		}
		if strings.Contains(err.Error(), "SECRET") || strings.Contains(err.Error(), "AAAA") {
			t.Errorf("错误信息泄露了粘贴的内容：%v", err)
		}
	}
}

func TestSessionPrintingShowsNoValues(t *testing.T) {
	s, err := SessionFromCookieHeader("NTES_SESS=SECRET-SESS; P_INFO=SECRET-PINFO")
	if err != nil {
		t.Fatal(err)
	}
	var buf bytes.Buffer
	log := slog.New(slog.NewJSONHandler(&buf, nil))
	log.Info("x", "session", s)
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "session", s)
	out := fmt.Sprintf("%v / %+v / %#v / %s / %q", s, s, s, s, s) + buf.String()
	if strings.Contains(out, "SECRET") {
		t.Fatalf("泄露了 Cookie：%s", out)
	}
	if !strings.Contains(out, "2") {
		t.Fatalf("应显示 Cookie 个数：%s", out)
	}
}
