package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/netease"
)

// 假网易：登录服务按步骤名回答（不解密参数），开发者平台按路径回答。不该进报告的原文都带 SECRET。
type fakeNE struct {
	mu        sync.Mutex
	captcha   bool // l 第一次回 447，要过验证码
	lCalls    int
	expired   bool     // 会话失效
	rotate    bool     // users/me 换 NTES_SESS
	meCookies []string // 每次 users/me 带来的 Cookie 头
	paths     []string // 发往开发者平台的请求路径
	// itemLists 按路径（/items/categories/pe/、/items/categories/comp/）给作品列表的回复；没有的用默认的。
	itemLists map[string]string
	// incomes 不为 nil 时回答订单请求（参数是路径和查询串）。
	incomes func(path string, query url.Values) string
	// custom 不为 nil 时先问它（ok 为真就用它的回复），用来回答作品详情这类没有默认回复的请求。
	custom func(path string, query url.Values) (body string, ok bool)
	// status 不为 nil 时最先问它：回一个非 0 的 HTTP 状态码就只回这个状态码（模拟 308 之类）。
	status func(path string, query url.Values) int
	// methods 是发往开发者平台的请求方法，和 paths 一一对应。
	methods []string
}

const (
	testEmail    = "owner@example.com"
	testPassword = "PASSWORD-SECRET-1"
	testMailID   = "6740aa01b2c3d4e5f6a7b8c9"
	testUserID   = "30876543210" // users/me 的 user_id：值不能进报告
)

// bom 是记事本存 UTF-8 时在文件开头加的字节序标记。
var bom = string(rune(0xFEFF))

func (f *fakeNE) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	say := func(text string, cookies ...string) {
		for _, c := range cookies {
			w.Header().Add("Set-Cookie", c)
		}
		io.WriteString(w, text)
	}
	if step, ok := strings.CutPrefix(r.URL.Path, "/dl/zj/mail/"); ok {
		if !bytes.HasPrefix(body, []byte(`{"encParams":"`)) {
			http.Error(w, "bad", http.StatusBadRequest)
			return
		}
		switch step {
		case "ini":
			say(`{"ret":"201","capFlag":0,"capId":"`+strings.Repeat("a", 32)+`"}`, "l_s_device=DEV-SECRET-1; Path=/; Max-Age=86400")
		case "powGetP":
			say(`{"ret":"201","pVInfo":{"sid":"s","hashFunc":"VDF_FUNCTION","needCheck":true,"minTime":5,"maxTime":2000,"args":{"mod":"c5a1d3b7e9f10235","x":"1234567","t":50,"puzzle":"p"}}}`)
		case "gt":
			say(`{"ret":"201","tk":"TK-SECRET-1"}`)
		case "l":
			f.lCalls++
			if f.captcha && f.lCalls == 1 {
				say(`{"ret":"447"}`)
				return
			}
			say(`{"ret":"201"}`, "NTES_SESS=SESS-SECRET-1; Domain=.163.com; Path=/; Secure")
		case "vfscp":
			say(`{"ret":"201"}`)
		default:
			say(`{"ret":"201"}`)
		}
		return
	}
	f.paths = append(f.paths, r.URL.Path)
	f.methods = append(f.methods, r.Method)
	if f.status != nil {
		if code := f.status(r.URL.Path, r.URL.Query()); code != 0 {
			w.WriteHeader(code)
			return
		}
	}
	if f.custom != nil {
		if body, ok := f.custom(r.URL.Path, r.URL.Query()); ok {
			say(body)
			return
		}
	}
	switch {
	case r.URL.Path == "/mailbox/unread/count":
		say(`{"status":"ok","data":{"count":1}}`)
	case r.URL.Path == "/mailbox/":
		say(`{"status":"ok","data":{"count":1,"unread_count":1,"mail":[{"_id":"` + testMailID +
			`","title":"审核通知SECRET","mail_type":"review_notice","have_read":false,"time":"2026-12-01 10:00:00"}]}}`)
	case r.URL.Path == "/square/news/":
		say(`{"status":"ok","data":{"count":1,"data":[{"title":"新闻SECRET","content":"摘要SECRET","link":"https://mc.163.com/SECRET.html"}]}}`)
	case strings.HasPrefix(r.URL.Path, "/items/categories/") && strings.HasSuffix(r.URL.Path, "/feedback"):
		say(`{"status":"ok","data":{"feedback":"","op_time":"","rich_feedback":""}}`)
	case r.URL.Path == "/users/login":
		say(`{"status":"ok"}`)
	case r.URL.Path == "/users/me":
		f.meCookies = append(f.meCookies, r.Header.Get("Cookie"))
		if f.expired {
			say(`{"status":"no_login"}`)
			return
		}
		var cookies []string
		if f.rotate {
			cookies = append(cookies, "NTES_SESS=ROTATED-SECRET-1; Domain=.163.com; Path=/; Secure")
		}
		say(`{"status":"ok","data":{"user_id":"`+testUserID+`","nickname":"昵称SECRET","level":1}}`, cookies...)
	case strings.HasPrefix(r.URL.Path, "/items/categories/") && strings.HasSuffix(r.URL.Path, "/incomes/"):
		if f.incomes != nil {
			say(f.incomes(r.URL.Path, r.URL.Query()))
			return
		}
		say(`{"status":"ok","data":{"count":0,"orders":[]}}`)
	case f.itemLists[r.URL.Path] != "":
		say(f.itemLists[r.URL.Path])
	case strings.HasPrefix(r.URL.Path, "/items/categories/"):
		say(`{"status":"ok","data":{"count":1,"item":[{"item_id":"4668510487232153601","item_name":"作品SECRET","status":"online","price_type":"diamond","price":100,"online_time":""}]}}`)
	default:
		http.Error(w, `{"status":"error"}`, http.StatusNotFound)
	}
}

type testRun struct {
	app      *app
	stdout   *bytes.Buffer
	stderr   *bytes.Buffer
	dir      string // 数据目录
	fake     *fakeNE
	restrict []string
}

func newTestRun(t *testing.T) *testRun {
	t.Helper()
	f := &fakeNE{}
	srv := httptest.NewTLSServer(f)
	t.Cleanup(srv.Close)
	tr := &testRun{stdout: &bytes.Buffer{}, stderr: &bytes.Buffer{}, dir: filepath.Join(t.TempDir(), "data"), fake: f}
	tr.app = &app{
		stdout: tr.stdout, stderr: tr.stderr,
		getenv: func(string) string { return "" },
		now:    func() time.Time { return time.Date(2026, 12, 8, 7, 30, 0, 0, time.UTC) },
		newClient: func() *netease.Client {
			return &netease.Client{
				HTTP: &http.Client{Transport: srv.Client().Transport, Timeout: 10 * time.Second}, APIBase: srv.URL, URSBase: srv.URL,
				UserAgent: netease.DefaultUserAgent, Now: time.Now,
				Sleep: func(ctx context.Context, _ time.Duration) error { return ctx.Err() }, // 测试里不真的等
			}
		},
		restrict: func(path string) error { tr.restrict = append(tr.restrict, path); return nil },
	}
	return tr
}

func (tr *testRun) run(t *testing.T, args ...string) int {
	t.Helper()
	return tr.app.run(context.Background(), append(args, "--data", tr.dir))
}

func (tr *testRun) write(t *testing.T, name, content string) string {
	t.Helper()
	if err := os.MkdirAll(tr.dir, 0o700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(tr.dir, name)
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// reports 返回数据目录里的报告文件。
func (tr *testRun) reports(t *testing.T) []string {
	t.Helper()
	list, _ := filepath.Glob(filepath.Join(tr.dir, "neprobe-*.txt"))
	return list
}

func assertNoSecrets(t *testing.T, text string, more ...string) {
	t.Helper()
	for _, s := range append([]string{"SECRET", testEmail, "owner@", "4668510487232153601"}, more...) {
		if strings.Contains(text, s) {
			t.Errorf("出现了 %q：\n%s", s, text)
		}
	}
}

func TestHelp(t *testing.T) {
	for _, args := range [][]string{{"--help"}, {"-h"}, {"help"}, {"login", "--help"}} {
		tr := newTestRun(t)
		if code := tr.app.run(context.Background(), args); code != exitOK {
			t.Fatalf("%v：%d", args, code)
		}
		out := tr.stdout.String()
		for _, want := range []string{"Cookie 模式", "登录模式", "netease-cookie.txt", "neprobe login --email", "不要发给任何人", "复制值"} {
			if !strings.Contains(out, want) {
				t.Errorf("%v：帮助里缺“%s”", args, want)
			}
		}
	}
}

func TestBadArguments(t *testing.T) {
	cases := []struct {
		args []string
		want string
	}{
		{[]string{"--nope"}, "参数不对：不认识的参数 -nope"},
		{[]string{"--days", "abc"}, "参数不对：参数 -days 的值 \"abc\" 不对"},
		{[]string{"extra"}, "多了不认识的参数"},
		{[]string{"--days", "0"}, "--days 要在 1 到 366 之间"},
		{[]string{"--max-requests", "1000"}, "--max-requests 要在 5 到 200 之间"},
		{[]string{"--item", "12a"}, "--item 应该是作品 ID"},
		{[]string{"--item", "1,2,3,4"}, "--item 最多 3 个"},
		{[]string{"--cookie-file", "a", "--session", "b"}, "只能用一个"},
		{[]string{"login"}, "要用 --email"},
		{[]string{"login", "--email", "not-an-email"}, "完整的邮箱地址"},
		{[]string{"login", "--email", testEmail, "--password", "x"}, "密码不能写在命令行参数里"},
		{[]string{"login", "--email", testEmail, "--password=x"}, "密码不能写在命令行参数里"},
		{[]string{"login", "--email", testEmail}, "没有找到密码"},
	}
	for _, tc := range cases {
		tr := newTestRun(t)
		if code := tr.run(t, tc.args...); code != exitUsage {
			t.Errorf("%v：退出码 %d", tc.args, code)
		}
		if !strings.Contains(tr.stderr.String(), tc.want) {
			t.Errorf("%v：提示里缺“%s”：%s", tc.args, tc.want, tr.stderr.String())
		}
		if len(tr.reports(t)) != 0 {
			t.Errorf("%v：参数不对时不该生成报告", tc.args)
		}
	}
}

func TestMissingInputFile(t *testing.T) {
	tr := newTestRun(t)
	if code := tr.run(t); code != exitUsage {
		t.Fatalf("退出码 %d", code)
	}
	msg := tr.stderr.String()
	for _, want := range []string{"没有找到输入文件", filepath.Join(tr.dir, cookieFileName), filepath.Join(tr.dir, sessionFileName),
		"F12", "mc-launcher.webapp.163.com", "复制值"} {
		if !strings.Contains(msg, want) {
			t.Errorf("提示里缺“%s”：\n%s", want, msg)
		}
	}
	if tr.stdout.Len() != 0 {
		t.Error("没有输入时不该输出报告")
	}
	// 文件里没有 NTES_SESS
	tr.write(t, cookieFileName, "P_INFO=COOKIE-SECRET-1")
	if code := tr.run(t); code != exitUsage || !strings.Contains(tr.stderr.String(), "Cookie 里没有 NTES_SESS") ||
		strings.Contains(tr.stderr.String(), "COOKIE-SECRET") {
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
}

func TestCookieModeWritesReport(t *testing.T) {
	tr := newTestRun(t)
	// 记事本存的 UTF-8 带 BOM；从浏览器复制时可能带着 “Cookie:” 前缀
	tr.write(t, cookieFileName, bom+"Cookie: NTES_SESS=COOKIE-SECRET-1; P_INFO=COOKIE-SECRET-2\r\n")
	if code := tr.run(t); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	reports := tr.reports(t)
	if len(reports) != 1 || filepath.Base(reports[0]) != "neprobe-cookie-20261208-153000.txt" {
		t.Fatalf("报告文件：%v", reports)
	}
	data, _ := os.ReadFile(reports[0])
	text := string(data)
	for _, want := range []string{
		"网易开发者平台协议探测报告（Cookie 模式）", "生成时间：2026-12-08 15:30:00（北京时间）", "工具版本：neprobe " + toolVersion,
		"本报告不含 Cookie、密码、买家信息，可以直接发给开发方。", "会话有效", "从浏览器复制的 Cookie（netease-cookie.txt）",
		"附：请求明细", "站内消息、公告只报数量、类别和格式", "站内消息（mailbox）", "作品审核：状态的取值和审核反馈",
		"公告：开发者新闻、首页横幅和弹窗", "未读数（mailbox/unread/count）：成功",
		"上游事实一：作品的上架时间（online_time）会不会变", "上游事实二：订单回复靠不靠得住", "上游事实三：作品列表的总数（count）是什么",
		"上游事实四：账号的身份标识（users/me 的 user_id）", "两次都有 user_id，前后相同（值不显示）。",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”", want)
		}
	}
	if !strings.HasPrefix(text, "网易开发者平台协议探测报告") {
		t.Error("报告应以标题开头")
	}
	assertNoSecrets(t, text, tr.dir, testMailID, "2026-12-01", testUserID)
	// 只读：没有打开任何一封站内消息（打开会被网易标成已读）。
	for _, p := range tr.fake.paths {
		if strings.HasPrefix(p, "/mailbox/") && p != "/mailbox/" && p != "/mailbox/unread/count" {
			t.Errorf("不该打开站内消息：%s", p)
		}
	}
	// 终端里也打印了同一份报告，最后说明报告存在哪
	out := tr.stdout.String()
	if !strings.Contains(out, text) || !strings.Contains(out, "报告已保存到 "+reports[0]) {
		t.Errorf("终端输出：\n%s", out)
	}
	assertNoSecrets(t, out+tr.stderr.String())
	if !strings.Contains(tr.stderr.String(), "[1] 账号信息 users/me（带全部 Cookie）") {
		t.Errorf("进度：%s", tr.stderr.String())
	}
	// 网易没换 Cookie：不存会话
	if _, err := os.Stat(filepath.Join(tr.dir, sessionFileName)); err == nil {
		t.Error("会话没变时不该写会话文件")
	}
}

func TestCookieModeSavesRotatedSession(t *testing.T) {
	tr := newTestRun(t)
	tr.fake.rotate = true
	tr.write(t, cookieFileName, "NTES_SESS=COOKIE-SECRET-1; P_INFO=COOKIE-SECRET-2")
	if code := tr.run(t); code != exitOK {
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
	path := filepath.Join(tr.dir, sessionFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s netease.Session
	if err := json.Unmarshal(data, &s); err != nil || !s.Has("NTES_SESS") || !strings.Contains(string(data), "ROTATED-SECRET-1") {
		t.Fatalf("会话文件：%v", err)
	}
	if len(tr.restrict) != 1 {
		t.Errorf("会话文件应收紧权限：%v", tr.restrict)
	}
	out := tr.stdout.String()
	if !strings.Contains(out, "新的会话已保存到 "+path) || strings.Contains(out, "ROTATED-SECRET") {
		t.Errorf("%s", out)
	}
	// 下次运行：会话文件比粘贴的 Cookie 新，自动用它
	tr.stderr.Reset()
	later := time.Now().Add(time.Minute)
	os.Chtimes(path, later, later)
	tr.fake.meCookies = nil
	if code := tr.run(t); code != exitOK || !strings.Contains(tr.stderr.String(), "用较新的 "+path) {
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
	if !slices.Contains(tr.fake.meCookies, "NTES_SESS=ROTATED-SECRET-1; P_INFO=COOKIE-SECRET-2") {
		t.Errorf("第二次应带新的 NTES_SESS：%q", tr.fake.meCookies)
	}
	reports := tr.reports(t)
	data, _ = os.ReadFile(reports[len(reports)-1])
	if !strings.Contains(string(data), "登录模式保存的会话（netease-session.json）") {
		t.Error(string(data))
	}
}

func TestCookieModeExpiredCookie(t *testing.T) {
	tr := newTestRun(t)
	tr.fake.expired = true
	tr.write(t, cookieFileName, "NTES_SESS=COOKIE-SECRET-1")
	if code := tr.run(t); code != exitOK {
		t.Fatalf("%d", code)
	}
	if out := tr.stdout.String(); !strings.Contains(out, "Cookie 已经失效") || !strings.Contains(out, "重新在浏览器里登录开发者平台后再复制一次 Cookie") {
		t.Errorf("%s", out)
	}
	if len(tr.reports(t)) != 1 {
		t.Error("失效时也要留下报告")
	}
}

func TestLoginModeWithCaptcha(t *testing.T) {
	tr := newTestRun(t)
	tr.fake.captcha = true
	tr.write(t, passwordFileName, bom+testPassword+"\r\n")
	var pageURL string
	submitted := make(chan int, 1)
	tr.app.onCaptchaPage = func(url string) {
		pageURL = url
		// 像负责人在浏览器里做完验证：打开页面，拿到令牌，提交验证结果
		go func() {
			code, err := browserSubmit(url, "VALIDATE-SECRET-1")
			if err != nil {
				t.Errorf("提交验证结果：%v", err)
			}
			submitted <- code
		}()
	}
	if code := tr.run(t, "login", "--email", testEmail); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, tr.stderr.String())
	}
	if code := <-submitted; code != http.StatusOK {
		t.Fatalf("提交验证结果：%d", code)
	}
	// 终端里给了本机地址；登录结束后页面关掉了
	msg := tr.stderr.String()
	if !strings.Contains(msg, "请用浏览器打开下面的地址") || !strings.Contains(msg, pageURL) || !strings.HasPrefix(pageURL, "http://127.0.0.1:") {
		t.Errorf("%s", msg)
	}
	if _, err := http.Get(pageURL); err == nil {
		t.Error("登录结束后验证码页面应该关掉")
	}
	// 会话存好了、收紧了权限；终端里只说已保存
	path := filepath.Join(tr.dir, sessionFileName)
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var s netease.Session
	if json.Unmarshal(data, &s) != nil || !s.Has("NTES_SESS") || !s.Has("l_s_device") || len(tr.restrict) != 1 {
		t.Fatalf("会话文件：%s %v", data, tr.restrict)
	}
	out := tr.stdout.String()
	if !strings.Contains(out, "登录得到的会话已保存到 "+path) || !strings.Contains(out, "密码文件 "+filepath.Join(tr.dir, passwordFileName)+" 用完请删掉") {
		t.Errorf("%s", out)
	}
	reports := tr.reports(t)
	if len(reports) != 1 || !strings.HasPrefix(filepath.Base(reports[0]), "neprobe-login-") {
		t.Fatalf("%v", reports)
	}
	text, _ := os.ReadFile(reports[0])
	for _, want := range []string{"网易开发者平台协议探测报告（登录模式）", "登录成功", "网易要求智能无感验证", "之后登录成功", "本报告不含 Cookie、密码、买家信息"} {
		if !strings.Contains(string(text), want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
	assertNoSecrets(t, string(text), testPassword, "VALIDATE")
	assertNoSecrets(t, out+msg, testPassword, "VALIDATE")
}

func TestLoginModeCaptchaTimeout(t *testing.T) {
	tr := newTestRun(t)
	tr.fake.captcha = true
	tr.app.captchaTimeout = 30 * time.Millisecond
	tr.app.getenv = func(name string) string {
		if name == defaultPassEnv {
			return testPassword
		}
		return ""
	}
	var pageURL string
	tr.app.onCaptchaPage = func(url string) { pageURL = url }
	if code := tr.run(t, "login", "--email", testEmail); code != exitOK {
		t.Fatalf("%d %s", code, tr.stderr.String())
	}
	if _, err := os.Stat(filepath.Join(tr.dir, sessionFileName)); err == nil {
		t.Error("登录没成功，不该有会话文件")
	}
	out := tr.stdout.String()
	if !strings.Contains(out, "登录失败：网易要求验证码，验证没有完成") || !strings.Contains(out, "没有收到验证结果") {
		t.Errorf("%s", out)
	}
	if strings.Contains(out, "用完请删掉") {
		t.Error("密码来自环境变量时不用提醒删文件")
	}
	if pageURL == "" {
		t.Fatal("应该开过验证码页面")
	}
	if _, err := http.Get(pageURL); err == nil {
		t.Error("超时后验证码页面应该关掉")
	}
	assertNoSecrets(t, out+tr.stderr.String(), testPassword)
}

func TestReadPassword(t *testing.T) {
	tr := newTestRun(t)
	path := tr.write(t, "pw.txt", bom+"  spaces kept  \n")
	pw, from, code := tr.app.readPassword(tr.dir, path, defaultPassEnv)
	if code != exitOK || pw != "  spaces kept  " || from != path {
		t.Fatalf("%q %q %d", pw, from, code)
	}
	tr.write(t, "two.txt", "a\nb\n")
	if _, _, code := tr.app.readPassword(tr.dir, filepath.Join(tr.dir, "two.txt"), ""); code != exitUsage {
		t.Error("多行的密码文件应报错")
	}
	// 环境变量优先于默认文件
	tr.write(t, passwordFileName, "from-file")
	tr.app.getenv = func(string) string { return "from-env" }
	if pw, from, _ := tr.app.readPassword(tr.dir, "", defaultPassEnv); pw != "from-env" || from != "" {
		t.Errorf("%q %q", pw, from)
	}
	tr.app.getenv = func(string) string { return "" }
	if pw, _, _ := tr.app.readPassword(tr.dir, "", defaultPassEnv); pw != "from-file" {
		t.Errorf("%q", pw)
	}
}

func TestIsPasswordFlag(t *testing.T) {
	for arg, want := range map[string]bool{
		"--password": true, "-password=x": true, "--PW": true, "--pass=1": true,
		"--password-file": false, "--password-env=X": false, "password": false, "--email": false,
	} {
		if got := isPasswordFlag(arg); got != want {
			t.Errorf("%s：%v", arg, got)
		}
	}
}

func TestRestrictToOwner(t *testing.T) {
	if runtime.GOOS == "windows" {
		if _, err := exec.LookPath("icacls"); err != nil {
			t.Skip("没有 icacls")
		}
	}
	path := filepath.Join(t.TempDir(), "s.json")
	if err := os.WriteFile(path, []byte("{}"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := restrictToOwner(path); err != nil {
		t.Fatal(err)
	}
	// 自己还能读写
	if data, err := os.ReadFile(path); err != nil || string(data) != "{}" {
		t.Fatalf("%q %v", data, err)
	}
	if err := os.WriteFile(path, []byte("{\"x\":1}"), 0o600); err != nil {
		t.Fatal(err)
	}
	if runtime.GOOS != "windows" {
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Errorf("%v", fi.Mode())
		}
	}
}

func TestVersionText(t *testing.T) {
	if v := versionText(); !strings.HasPrefix(v, "neprobe "+toolVersion) {
		t.Fatal(v)
	}
}

// browserSubmit 像负责人用浏览器做完验证那样：打开页面、读出令牌、提交结果。可以在别的 goroutine 里用。
func browserSubmit(url, validate string) (int, error) {
	resp, err := http.Get(url)
	if err != nil {
		return 0, err
	}
	page, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	token := tokenPattern.FindSubmatch(page)
	round := roundPattern.FindSubmatch(page)
	if token == nil || round == nil {
		return 0, io.ErrUnexpectedEOF
	}
	body := `{"token":"` + string(token[1]) + `","round":` + string(round[1]) + `,"validate":"` + validate + `"}`
	req, _ := http.NewRequest(http.MethodPost, url+"submit", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Origin", strings.TrimSuffix(url, "/"))
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	resp.Body.Close()
	return resp.StatusCode, nil
}
