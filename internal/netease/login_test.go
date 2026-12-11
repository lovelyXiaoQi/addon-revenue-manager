package netease

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testEmail    = "someone@example.com"
	testPassword = "pw-Secret-123456"
	testSmartID  = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testTopURL   = "https://mcdev.webapp.163.com/#/login/"

	deviceCookie = "l_s_device=dev-1; Path=/; Max-Age=86400" // 没写 Domain：只属于 dl.reg.163.com
	sessCookie   = "NTES_SESS=sess-from-login; Domain=.163.com; Path=/; HttpOnly; Secure"

	testPVInfo = `{"sid":"sid-1","hashFunc":"VDF_FUNCTION","needCheck":true,"minTime":30,"maxTime":2000,` +
		`"args":{"mod":"c5a1d3b7e9f10235","x":"1234567","t":50,"puzzle":"puzzle-1"}}`
	// 1234567 对 c5a1d3b7e9f10235 平方 50 次，用 Python 的 pow 独立算出。
	testPVInfoX = "74521aff20003bca"
)

// fakeCall 是假网易收到的一个请求。
type fakeCall struct {
	Method  string
	Host    string // 请求原本要去的主机（经 rewriteTransport 改道前）
	Path    string
	Query   string
	Header  http.Header
	Cookie  string
	Body    []byte
	Step    string         // 登录服务的步骤（ini、l…）；其他请求为空
	Keys    []string       // 登录参数解密后的字段顺序
	Payload map[string]any // 登录参数解密后的内容，数字是 json.Number
}

// name 是测试里列步骤用的名字：登录步骤名、本服务器上的路径，或其他主机的 主机+路径。
func (c fakeCall) name(self string) string {
	switch {
	case c.Step != "":
		return c.Step
	case c.Host == self:
		return c.Path
	}
	return c.Host + c.Path
}

type answer struct {
	status  int
	body    string
	cookies []string
	header  map[string]string
}

func reply(body string, cookies ...string) answer {
	return answer{status: http.StatusOK, body: body, cookies: cookies}
}

func redirect(location string, cookies ...string) answer {
	return answer{status: http.StatusFound, cookies: cookies, header: map[string]string{"Location": location}}
}

// fakeNetEase 假装网易：登录服务的每一步按脚本回答（最后一个答案重复用；没写脚本的用默认答案），
// 开发者平台的接口和 nextUrls 里的其他主机也在这里。
type fakeNetEase struct {
	t    *testing.T
	priv *rsa.PrivateKey
	srv  *httptest.Server
	self string // 测试服务器的 host:port

	mu     sync.Mutex
	script map[string][]answer // 键是登录步骤名或本服务器上的路径
	pages  map[string]answer   // 其他主机：键是 主机+路径
	calls  []fakeCall
}

func newFakeNetEase(t *testing.T) (*fakeNetEase, *Client, *fakeClock) {
	t.Helper()
	priv := rsaKeyForTest(t)
	f := &fakeNetEase{t: t, priv: priv, script: map[string][]answer{}, pages: map[string]answer{}}
	f.srv = httptest.NewTLSServer(f)
	t.Cleanup(f.srv.Close)
	u, _ := url.Parse(f.srv.URL)
	f.self = u.Host
	clock := newFakeClock()
	c := &Client{
		HTTP:    &http.Client{Transport: rewriteTransport{to: u, rt: f.srv.Client().Transport}, Timeout: 10 * time.Second},
		APIBase: f.srv.URL,
		URSBase: f.srv.URL,
		Now:     clock.Now,
		Sleep:   clock.Sleep,
		rsaKey:  &priv.PublicKey,
	}
	return f, c, clock
}

func (f *fakeNetEase) on(key string, answers ...answer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.script[key] = answers
}

func (f *fakeNetEase) page(hostPath string, a answer) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.pages[hostPath] = a
}

func (f *fakeNetEase) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	call := fakeCall{
		Method: r.Method, Host: r.Header.Get(testHostHeader), Path: r.URL.Path, Query: r.URL.RawQuery,
		Header: r.Header.Clone(), Cookie: r.Header.Get("Cookie"), Body: body,
	}
	var a answer
	switch step, isURS := strings.CutPrefix(r.URL.Path, "/dl/zj/mail/"); {
	case call.Host == f.self && isURS && r.Method == http.MethodPost:
		call.Step = step
		call.Keys, call.Payload = f.decrypt(body)
		a = f.ursAnswer(call)
	case call.Host == f.self:
		a = f.scripted(r.URL.Path, reply(`{"status":"ok"}`))
	default:
		f.mu.Lock()
		var ok bool
		if a, ok = f.pages[call.Host+r.URL.Path]; !ok {
			a = reply("")
		}
		f.mu.Unlock()
	}
	f.mu.Lock()
	f.calls = append(f.calls, call)
	f.mu.Unlock()
	for _, c := range a.cookies {
		w.Header().Add("Set-Cookie", c)
	}
	for k, v := range a.header {
		w.Header().Set(k, v)
	}
	w.WriteHeader(a.status)
	io.WriteString(w, a.body)
}

func (f *fakeNetEase) decrypt(body []byte) ([]string, map[string]any) {
	var outer struct {
		EncParams string `json:"encParams"`
	}
	if err := json.Unmarshal(body, &outer); err != nil {
		f.t.Errorf("登录请求体不是 {encParams}: %s", body)
		return nil, nil
	}
	if keys, _ := objectKeys(body); !slices.Equal(keys, []string{"encParams"}) {
		f.t.Errorf("登录请求体多了字段：%s", body)
	}
	plain, err := decryptParams(outer.EncParams)
	if err != nil {
		f.t.Errorf("解不开 encParams：%v", err)
		return nil, nil
	}
	keys, err := objectKeys(plain)
	if err != nil {
		f.t.Errorf("登录参数不是 JSON 对象：%s", plain)
	}
	dec := json.NewDecoder(bytes.NewReader(plain))
	dec.UseNumber()
	var payload map[string]any
	if err := dec.Decode(&payload); err != nil {
		f.t.Errorf("登录参数不是 JSON：%s", plain)
	}
	return keys, payload
}

// scripted 取脚本里的下一个答案；没有脚本时用 def。
func (f *fakeNetEase) scripted(key string, def answer) answer {
	f.mu.Lock()
	defer f.mu.Unlock()
	q := f.script[key]
	if len(q) == 0 {
		return def
	}
	if len(q) > 1 {
		f.script[key] = q[1:]
	}
	return q[0]
}

func (f *fakeNetEase) ursAnswer(call fakeCall) answer {
	var def answer
	switch call.Step {
	case "ini":
		def = reply(`{"ret":"201","capFlag":0,"capId":"`+testSmartID+`"}`, deviceCookie)
	case "powGetP":
		def = reply(`{"ret":"201","pVInfo":` + testPVInfo + `}`)
	case "gt":
		def = reply(`{"ret":"201","tk":"ticket-1"}`)
	case "l":
		// 默认按密码判断：假服务器用测试私钥解出密码。
		if f.password(call) == testPassword {
			def = reply(`{"ret":"201"}`, sessCookie)
		} else {
			def = reply(`{"ret":"413"}`)
		}
	default:
		def = reply(`{"ret":"201"}`)
	}
	return f.scripted(call.Step, def)
}

func (f *fakeNetEase) password(call fakeCall) string {
	pw, _ := call.Payload["pw"].(string)
	raw, err := base64.StdEncoding.DecodeString(pw)
	if err != nil {
		f.t.Errorf("pw 不是 base64")
		return ""
	}
	plain, err := rsa.DecryptPKCS1v15(rand.Reader, f.priv, raw)
	if err != nil {
		f.t.Errorf("解不开 pw：%v", err)
		return ""
	}
	return string(plain)
}

func (f *fakeNetEase) allCalls() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCall(nil), f.calls...)
}

func (f *fakeNetEase) names() []string {
	var out []string
	for _, c := range f.allCalls() {
		out = append(out, c.name(f.self))
	}
	return out
}

func (f *fakeNetEase) find(name string) []fakeCall {
	var out []fakeCall
	for _, c := range f.allCalls() {
		if c.name(f.self) == name {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeNetEase) rtids() map[string]bool {
	out := map[string]bool{}
	for _, c := range f.allCalls() {
		if c.Step != "" {
			out[fmt.Sprint(c.Payload["rtid"])] = true
		}
	}
	return out
}

func asLoginError(t *testing.T, err error) *LoginError {
	t.Helper()
	var le *LoginError
	if !errors.As(err, &le) {
		t.Fatalf("应返回 *LoginError，得到 %T：%v", err, err)
	}
	return le
}

func asCaptcha(t *testing.T, err error) *CaptchaRequiredError {
	t.Helper()
	var ce *CaptchaRequiredError
	if !errors.As(err, &ce) {
		t.Fatalf("应返回 *CaptchaRequiredError，得到 %T：%v", err, err)
	}
	return ce
}

// checkPayload 核对一个登录步骤的字段顺序和部分字段的值（数字按文字比较）。
func checkPayload(t *testing.T, c fakeCall, keys []string, values map[string]string) {
	t.Helper()
	if !slices.Equal(c.Keys, keys) {
		t.Errorf("%s 的字段顺序：%v，应为 %v", c.Step, c.Keys, keys)
	}
	for k, want := range values {
		if got := fmt.Sprint(c.Payload[k]); got != want {
			t.Errorf("%s.%s = %q，应为 %q", c.Step, k, got, want)
		}
	}
}

func TestLoginHappyPath(t *testing.T) {
	f, c, clock := newFakeNetEase(t)
	sess, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ini", "powGetP", "gt", "l", "/users/login"}; !slices.Equal(f.names(), want) {
		t.Fatalf("步骤：%v", f.names())
	}
	if len(f.rtids()) != 1 {
		t.Fatalf("同一次登录应只用一个 rtid：%v", f.rtids())
	}
	ini, power, gt, l := f.find("ini")[0], f.find("powGetP")[0], f.find("gt")[0], f.find("l")[0]
	rtid := fmt.Sprint(ini.Payload["rtid"])
	if len(rtid) != 32 {
		t.Fatalf("rtid=%q", rtid)
	}
	checkPayload(t, ini, []string{"pd", "pkid", "pkht", "channel", "topURL", "rtid"}, map[string]string{
		"pd": "x19_developer", "pkid": "kBSLIYY", "pkht": "mcdev.webapp.163.com", "channel": "0", "topURL": "",
	})
	checkPayload(t, power, []string{"pkid", "pd", "un", "channel", "topURL", "rtid"}, map[string]string{
		"pkid": "kBSLIYY", "pd": "x19_developer", "un": testEmail, "channel": "0", "topURL": testTopURL, "rtid": rtid,
	})
	checkPayload(t, gt, []string{"un", "pd", "pkid", "channel", "topURL", "rtid"}, map[string]string{
		"un": testEmail, "pd": "x19_developer", "pkid": "kBSLIYY", "channel": "0", "topURL": testTopURL, "rtid": rtid,
	})
	checkPayload(t, l, []string{"un", "pw", "pd", "l", "d", "t", "tk", "pwdKeyUp", "pkid", "domains", "pVParam", "channel", "topURL", "rtid"},
		map[string]string{
			"un": testEmail, "pd": "x19_developer", "l": "0", "d": "10", "tk": "ticket-1", "pwdKeyUp": "1",
			"pkid": "kBSLIYY", "domains": "", "channel": "0", "topURL": testTopURL, "rtid": rtid,
			// 解完题睡够 minTime（30 毫秒）之后才提交
			"t": fmt.Sprint(time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC).Add(30 * time.Millisecond).UnixMilli()),
		})
	if got := f.password(l); got != testPassword {
		t.Fatalf("密码解出来是 %q", got)
	}

	// pVParam：题解对了、签名对了、字段和登录页一样。
	pv, _ := l.Payload["pVParam"].(map[string]any)
	if pv == nil {
		t.Fatalf("pVParam：%v", l.Payload["pVParam"])
	}
	var inner struct {
		X    string `json:"x"`
		T    int64  `json:"t"`
		Sign uint32 `json:"sign"`
	}
	if err := json.Unmarshal([]byte(pv["args"].(string)), &inner); err != nil {
		t.Fatal(err)
	}
	signed := "runTimes=50&spendTime=30&t=50&x=" + testPVInfoX
	if inner.X != testPVInfoX || inner.T != 50 || inner.Sign != murmur3([]byte(signed), 50) ||
		fmt.Sprint(pv["runTimes"]) != "50" || fmt.Sprint(pv["spendTime"]) != "30" ||
		pv["puzzle"] != "puzzle-1" || pv["sid"] != "sid-1" || len(pv) != 5 {
		t.Fatalf("pVParam 不对：%v", pv)
	}
	if !slices.Equal(clock.Sleeps(), []time.Duration{30 * time.Millisecond}) {
		t.Fatalf("应睡到 minTime：%v", clock.Sleeps())
	}

	// 请求头像浏览器里的登录框
	for _, call := range []fakeCall{ini, power, gt, l} {
		h := call.Header
		if h.Get("Content-Type") != "application/json" || h.Get("Origin") != "https://dl.reg.163.com" ||
			h.Get("Referer") != "https://dl.reg.163.com/webzj/v1.0.1/pub/index_dl2.html" ||
			h.Get("User-Agent") != DefaultUserAgent || h.Get("Accept") != "application/json, text/plain, */*" {
			t.Errorf("%s 的请求头：%v", call.Step, h)
		}
	}
	// Cookie：设备 Cookie 只属于 dl.reg.163.com，NTES_SESS 属于整个 .163.com
	if ini.Cookie != "" || power.Cookie != "l_s_device=dev-1" || l.Cookie != "l_s_device=dev-1" {
		t.Errorf("登录服务收到的 Cookie：ini=%q powGetP=%q l=%q", ini.Cookie, power.Cookie, l.Cookie)
	}

	// users/login 确认
	confirm := f.find("/users/login")[0]
	if keys, _ := objectKeys(confirm.Body); !slices.Equal(keys, []string{"monitor_system", "browser", "source", "urs"}) {
		t.Errorf("users/login 的字段顺序：%v", keys)
	}
	if string(confirm.Body) != `{"monitor_system":"Windows","browser":"Chrome","source":"","urs":"someone@example.com"}` {
		t.Errorf("users/login 的请求体：%s", confirm.Body)
	}
	if h := confirm.Header; h.Get("Content-Type") != "application/json;charset=UTF-8" ||
		h.Get("Origin") != "https://mcdev.webapp.163.com" || h.Get("Referer") != "https://mcdev.webapp.163.com/" ||
		confirm.Method != http.MethodPost || confirm.Cookie != "NTES_SESS=sess-from-login" {
		t.Errorf("users/login：%s %v cookie=%q", confirm.Method, h, confirm.Cookie)
	}

	if !sess.Has("NTES_SESS") || !sess.Has("l_s_device") {
		t.Fatalf("会话：%v", sess)
	}
	if p := sess.Persistent(); !p.Has("l_s_device") || p.Has("NTES_SESS") {
		t.Fatal("设备 Cookie 应能留到下次")
	}
}

func TestLoginWrongPassword(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	_, err := c.NewLogin(testEmail, "wrong-password", nil).Start(context.Background())
	le := asLoginError(t, err)
	if le.Ret != 413 || le.Message != "网易账号或密码错误" {
		t.Fatalf("%+v", le)
	}
	if want := []string{"ini", "powGetP", "gt", "l"}; !slices.Equal(f.names(), want) {
		t.Fatalf("步骤：%v", f.names())
	}
}

func TestLoginRefusalMessages(t *testing.T) {
	longText := strings.Repeat("长", 250)
	cases := []struct {
		name    string
		l       answer
		ret     int
		detail  string
		message string
	}{
		{"密码错太多次", reply(`{"ret":"413","dt":"01"}`), 413, "01", "网易账号密码错误次数过多"},
		{"风控说明", reply(`{"ret":"421","mode":{"txt0":"您的账号存在风险<br>请到 <b>网易账号中心</b>\n 处理"}}`), 421, "",
			"网易：您的账号存在风险 请到 网易账号中心 处理"},
		{"说明截到 200 字", reply(`{"ret":"421","mode":{"txt0":"` + longText + `"}}`), 421, "", "网易：" + strings.Repeat("长", 200)},
		{"说明不是字符串", reply(`{"ret":"421","mode":{"txt0":5}}`), 421, "", "网易账号存在安全风险"},
		{"不认识的码带 dt", reply(`{"ret":999,"dt":"07"}`), 999, "07", "网易登录失败（ret=999, dt=07）"},
		{"不认识的码", reply(`{"ret":"999"}`), 999, "", "网易登录失败（ret=999）"},
		{"没有 ret", reply(`{}`), 0, "", "网易登录失败（ret=0）"},
		{"扩展的码", reply(`{"ret":"446"}`), 446, "", "网易账号管家拒绝了本次登录"},
		{"图片验证码", reply(`{"ret":"441"}`), 441, "", "网易要求图片验证码"},
		{"成功但没种 Cookie", reply(`{"ret":"201"}`), 201, "", "网易登录未返回 Cookie"},
		{"成功但要二次校验", reply(`{"ret":"201","mode":{"txt0":"请在网页上完成<br>二次验证"}}`), 201, "", "网易：请在网页上完成 二次验证"},
		{"成功、mode 里没说明", reply(`{"ret":"200","mode":{}}`), 200, "", "网易登录失败（ret=200）"},
		{"安全等级低但没种 Cookie", reply(`{"ret":"423"}`), 423, "", "网易提示账号安全等级低"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f, c, _ := newFakeNetEase(t)
			f.on("l", tc.l)
			_, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
			le := asLoginError(t, err)
			if le.Ret != tc.ret || le.Detail != tc.detail || le.Message != tc.message {
				t.Fatalf("got %+v", le)
			}
		})
	}
}

func TestRetMessageTable(t *testing.T) {
	cases := map[int]string{
		408: "网易账号开启了登录保护，待网易账号管家确认",
		420: "网易账号不存在",
		442: "安全验证未通过",
		505: "安全验证次数过多",
		// 扩展
		433: "网易登录服务繁忙",
		435: "安全验证错误次数过多，当日受限",
		453: "网易账号已注销",
		806: "网易登录的安全校验未通过",
	}
	for ret, want := range cases {
		if got := retMessage(ret, ""); got != want {
			t.Errorf("%d: %q", ret, got)
		}
	}
	if retMessage(401, "10") != "网易账号格式不对" || retMessage(401, "") != "网易登录操作超时" {
		t.Error("401 的 dt 细分不对")
	}
	// 只写事实，不带"请稍后再试"这类指导语。
	for ret := range 1000 {
		for _, dt := range []string{"", "10"} {
			if m := strings.ReplaceAll(retMessage(ret, dt), "请求", ""); strings.Contains(m, "请") || strings.Contains(m, "再试") || strings.Contains(m, "重试") {
				t.Errorf("%d：%q", ret, m)
			}
		}
	}
	if retMessage(200, "") != "" || retMessage(777, "") != "" {
		t.Error("不认识的码应返回空串")
	}
}

func TestLoginWeakPasswordWarningStillLogsIn(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":"423"}`, sessCookie))
	sess, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
	if err != nil || !sess.Has("NTES_SESS") {
		t.Fatalf("%v", err)
	}
}

func TestLoginSmartCaptchaRoundTrip(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":"447"}`, "URS_RISK=challenge; Path=/"), reply(`{"ret":"201"}`, sessCookie))
	flow := c.NewLogin(testEmail, testPassword, nil)
	_, err := flow.Start(context.Background())
	ce := asCaptcha(t, err)
	if ce.Kind != CaptchaSmart || ce.CaptchaID != testSmartID || ce.Ret != 447 {
		t.Fatalf("%+v", ce)
	}
	if len(f.find("/users/login")) != 0 {
		t.Fatal("验证码之前不该确认登录")
	}
	sess, err := flow.Answer(context.Background(), "token-from-yidun")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"ini", "powGetP", "gt", "l", "vfscp", "powGetP", "gt", "l", "/users/login"}; !slices.Equal(f.names(), want) {
		t.Fatalf("步骤：%v", f.names())
	}
	if len(f.rtids()) != 1 {
		t.Fatalf("验证码前后应是同一个 rtid：%v", f.rtids())
	}
	check := f.find("vfscp")[0]
	checkPayload(t, check, []string{"un", "capkey", "pd", "pkid", "cap", "channel", "topURL", "rtid"}, map[string]string{
		"un": testEmail, "capkey": captchaProductKey, "pd": "x19_developer", "pkid": "kBSLIYY",
		"cap": "token-from-yidun", "channel": "0", "topURL": testTopURL,
	})
	// 同一个 Cookie 罐：l 回 447 时种下的 Cookie 在校验时带回去
	if check.Cookie != "l_s_device=dev-1; URS_RISK=challenge" {
		t.Fatalf("校验请求的 Cookie：%q", check.Cookie)
	}
	if !sess.Has("NTES_SESS") || !sess.Has("URS_RISK") {
		t.Fatal("会话里缺 Cookie")
	}
	if _, err := flow.Answer(context.Background(), "again"); asLoginError(t, err).Message != "这次登录已经完成" {
		t.Fatalf("%v", err)
	}
}

func TestLoginSlideCaptchaWrongAnswerAsksAgain(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":"444"}`), reply(`{"ret":"201"}`, sessCookie))
	f.on("vftcp", reply(`{"ret":"442"}`), reply(`{"ret":"201"}`))
	flow := c.NewLogin(testEmail, testPassword, nil)
	_, err := flow.Start(context.Background())
	if ce := asCaptcha(t, err); ce.Kind != CaptchaSlide || ce.CaptchaID != captchaProductKey || ce.Ret != 444 {
		t.Fatalf("%+v", ce)
	}
	_, err = flow.Answer(context.Background(), "wrong")
	if ce := asCaptcha(t, err); ce.Kind != CaptchaSlide || ce.CaptchaID != captchaProductKey || ce.Ret != 442 {
		t.Fatalf("答错后应同类再来一次：%+v", ce)
	}
	if _, err := flow.Answer(context.Background(), "right"); err != nil {
		t.Fatal(err)
	}
	if n := len(f.find("vftcp")); n != 2 {
		t.Fatalf("vftcp %d 次", n)
	}
	if f.find("vftcp")[0].Payload["capkey"] != captchaProductKey {
		t.Fatal("capkey 应是 productKey")
	}
}

func TestLoginClickCaptcha(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":445}`), reply(`{"ret":201}`, sessCookie))
	flow := c.NewLogin(testEmail, testPassword, nil)
	_, err := flow.Start(context.Background())
	if ce := asCaptcha(t, err); ce.Kind != CaptchaClick || ce.CaptchaID != captchaProductKey {
		t.Fatalf("%+v", ce)
	}
	if _, err := flow.Answer(context.Background(), "t"); err != nil {
		t.Fatal(err)
	}
	if len(f.find("vfccp")) != 1 {
		t.Fatalf("步骤：%v", f.names())
	}
}

func TestLoginCaptchaRequestedByIni(t *testing.T) {
	cases := []struct {
		capFlag string
		kind    string
		id      string
		step    string
	}{
		{`6`, CaptchaSmart, testSmartID, "vfscp"},
		{`"6"`, CaptchaSmart, testSmartID, "vfscp"},
		{`4`, CaptchaSlide, captchaProductKey, "vftcp"},
		{`"5"`, CaptchaClick, captchaProductKey, "vfccp"},
	}
	for _, tc := range cases {
		t.Run(tc.capFlag, func(t *testing.T) {
			f, c, _ := newFakeNetEase(t)
			f.on("ini", reply(`{"ret":"201","capFlag":`+tc.capFlag+`,"capId":"`+testSmartID+`"}`, deviceCookie))
			flow := c.NewLogin(testEmail, testPassword, nil)
			_, err := flow.Start(context.Background())
			ce := asCaptcha(t, err)
			if ce.Kind != tc.kind || ce.CaptchaID != tc.id || ce.Ret != 0 {
				t.Fatalf("%+v", ce)
			}
			if !slices.Equal(f.names(), []string{"ini"}) {
				t.Fatalf("验证码之前不该继续：%v", f.names())
			}
			if _, err := flow.Answer(context.Background(), "ok"); err != nil {
				t.Fatal(err)
			}
			if want := []string{"ini", tc.step, "powGetP", "gt", "l", "/users/login"}; !slices.Equal(f.names(), want) {
				t.Fatalf("步骤：%v", f.names())
			}
		})
	}
}

func TestLoginCaptchaOnOtherSteps(t *testing.T) {
	// gt 回 447 并带了新的 capId：换用新的 id
	f, c, _ := newFakeNetEase(t)
	newID := strings.Repeat("b", 32)
	f.on("gt", reply(`{"ret":"447","capId":"`+newID+`"}`), reply(`{"ret":"201","tk":"ticket-2"}`))
	flow := c.NewLogin(testEmail, testPassword, nil)
	_, err := flow.Start(context.Background())
	if ce := asCaptcha(t, err); ce.Kind != CaptchaSmart || ce.CaptchaID != newID || ce.Ret != 447 {
		t.Fatalf("%+v", ce)
	}
	if _, err := flow.Answer(context.Background(), "v"); err != nil {
		t.Fatal(err)
	}
	if got := f.find("l")[0].Payload["tk"]; got != "ticket-2" {
		t.Fatalf("验证后应用新票据：%v", got)
	}

	// ini、powGetP 也认
	for _, step := range []string{"ini", "powGetP"} {
		f, c, _ := newFakeNetEase(t)
		f.on(step, reply(`{"ret":"444"}`))
		_, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
		if ce := asCaptcha(t, err); ce.Kind != CaptchaSlide || ce.Ret != 444 {
			t.Fatalf("%s: %+v", step, ce)
		}
	}
}

func TestLoginCaptchaCheckOutcomes(t *testing.T) {
	// 校验时网易换成了另一种验证码
	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":"447"}`), reply(`{"ret":"201"}`, sessCookie))
	f.on("vfscp", reply(`{"ret":"444"}`))
	flow := c.NewLogin(testEmail, testPassword, nil)
	_, _ = flow.Start(context.Background())
	_, err := flow.Answer(context.Background(), "v1")
	if ce := asCaptcha(t, err); ce.Kind != CaptchaSlide || ce.CaptchaID != captchaProductKey || ce.Ret != 444 {
		t.Fatalf("%+v", ce)
	}
	if _, err := flow.Answer(context.Background(), "v2"); err != nil {
		t.Fatal(err)
	}
	if len(f.find("vftcp")) != 1 {
		t.Fatalf("应改用滑块的校验：%v", f.names())
	}

	// 其他失败：报错，不继续登录
	f, c, _ = newFakeNetEase(t)
	f.on("l", reply(`{"ret":"447"}`))
	f.on("vfscp", reply(`{"ret":"505"}`))
	flow = c.NewLogin(testEmail, testPassword, nil)
	_, _ = flow.Start(context.Background())
	_, err = flow.Answer(context.Background(), "v")
	if le := asLoginError(t, err); le.Ret != 505 || le.Message != "安全验证次数过多" {
		t.Fatalf("%+v", le)
	}
	if n := len(f.find("l")); n != 1 {
		t.Fatalf("校验失败后不该再提交密码：%v", f.names())
	}
}

func TestLoginAnswerGuards(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	flow := c.NewLogin(testEmail, testPassword, nil)
	if _, err := flow.Answer(context.Background(), "v"); asLoginError(t, err).Message != "没有待完成的安全验证" {
		t.Fatalf("%v", err)
	}
	f.on("l", reply(`{"ret":"447"}`))
	_, _ = flow.Start(context.Background())
	if _, err := flow.Start(context.Background()); asLoginError(t, err).Message != "这次登录已经开始过了" {
		t.Fatalf("%v", err)
	}
	before := len(f.allCalls())
	for _, v := range []string{"", "   "} {
		if _, err := flow.Answer(context.Background(), v); asLoginError(t, err).Message != "已取消安全验证" {
			t.Fatalf("%v", err)
		}
	}
	if _, err := flow.Answer(context.Background(), strings.Repeat("v", 5000)); asLoginError(t, err).Message != "安全验证结果格式不对" {
		t.Fatalf("%v", err)
	}
	if len(f.allCalls()) != before {
		t.Fatal("空的 validate 不该发请求")
	}
}

func TestLoginSmartCaptchaWithoutID(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("ini", reply(`{"ret":"201","capFlag":0}`))
	f.on("l", reply(`{"ret":"447"}`))
	_, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
	if le := asLoginError(t, err); le.Message != "网易要求安全验证，未返回安全验证配置" || le.Ret != 447 {
		t.Fatalf("%+v", le)
	}
}

func TestLoginRetriesPuzzleFailures(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":"803"}`), reply(`{"ret":"806"}`), reply(`{"ret":"201"}`, sessCookie))
	if _, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	if n := len(f.find("powGetP")); n != 3 {
		t.Fatalf("应整轮重来：%v", f.names())
	}
	if len(f.rtids()) != 1 {
		t.Fatal("重试也用同一个 rtid")
	}

	// 三轮都失败就放弃
	f, c, _ = newFakeNetEase(t)
	f.on("l", reply(`{"ret":"805"}`))
	_, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
	if le := asLoginError(t, err); le.Ret != 805 || le.Message != "网易登录的安全校验未通过" {
		t.Fatalf("%+v", le)
	}
	if n := len(f.find("l")); n != 3 {
		t.Fatalf("l %d 次", n)
	}

	// gt 回的 804 也重试；其他码不重试
	f, c, _ = newFakeNetEase(t)
	f.on("gt", reply(`{"ret":"804"}`), reply(`{"ret":"201","tk":"t"}`))
	if _, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	f, c, _ = newFakeNetEase(t)
	f.on("l", reply(`{"ret":"409"}`))
	_, _ = c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
	if n := len(f.find("l")); n != 1 {
		t.Fatalf("409 不该重试：%d", n)
	}
}

func TestLoginReplaysDeviceCookies(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	first, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	before := len(f.allCalls())
	second, err := c.NewLogin(testEmail, testPassword, first).Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	ini := f.allCalls()[before]
	if ini.Step != "ini" || ini.Cookie != "l_s_device=dev-1" {
		t.Fatalf("第二次登录的 ini 应带设备 Cookie、不带旧的 NTES_SESS：%q", ini.Cookie)
	}
	if second == first {
		t.Fatal("每次登录应是新的会话")
	}
	// 旧会话里的 NTES_SESS 绝不当作这次登录成功的依据
	f.on("l", reply(`{"ret":"201"}`))
	_, err = c.NewLogin(testEmail, testPassword, first).Start(context.Background())
	if le := asLoginError(t, err); le.Message != "网易登录未返回 Cookie" {
		t.Fatalf("%+v", le)
	}
}

func TestLoginFollowsNextURLs(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	next := []string{
		"https://dl.reg.163.com/dl/zj/mail/go?ticket=opaque%2Bvalue&pd=x19_developer&topURL=old&flag",
		"http://passport.126.com/sync?x=1", // 升级成 https
		"https://evil.example/steal",
		"https://163.com.evil.example/",
		"https://user:pw@reg.163.com/x",
		"https://reg.163.com:8443/x",
		"javascript:alert(1)",
		"",
		"https://www.netease.com/hop0",
		"https://yeah.net/r",
		"https://126.net/r",
	}
	list, _ := json.Marshal(next)
	// NTES_SESS 由 go 步种下，l 自己不种
	f.on("l", reply(`{"ret":"201","nextUrls":`+string(list)+`}`))
	f.on("go", reply(`{"ret":"201"}`, sessCookie))
	f.page("passport.126.com/sync", reply("", "P_INFO=p-126; Domain=.126.com; Path=/"))
	f.page("www.netease.com/hop0", redirect("/hop1", "N1=1; Path=/"))
	f.page("www.netease.com/hop1", redirect("https://www.netease.com/hop2"))
	f.page("www.netease.com/hop2", redirect("hop3"))
	f.page("www.netease.com/hop3", redirect("/hop4")) // 第 3 跳之后不再跟
	f.page("yeah.net/r", redirect("https://evil.example/"))
	f.page("126.net/r", redirect("http://126.net/insecure")) // 跳转只认 https

	sess, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"ini", "powGetP", "gt", "l", "go",
		"passport.126.com/sync",
		"www.netease.com/hop0", "www.netease.com/hop1", "www.netease.com/hop2", "www.netease.com/hop3",
		"yeah.net/r", "126.net/r", "/users/login"}
	if !slices.Equal(f.names(), want) {
		t.Fatalf("步骤：\n%v\n应为\n%v", f.names(), want)
	}
	goCall := f.find("go")[0]
	checkPayload(t, goCall, []string{"ticket", "pd", "topURL", "flag", "channel", "rtid"}, map[string]string{
		"ticket": "opaque%2Bvalue", "pd": "x19_developer", "topURL": testTopURL, "flag": "", "channel": "0",
		"rtid": fmt.Sprint(f.find("ini")[0].Payload["rtid"]),
	})
	sync := f.find("passport.126.com/sync")[0]
	if sync.Method != http.MethodGet || sync.Query != "x=1" || sync.Header.Get("Accept") != "*/*" ||
		sync.Header.Get("Referer") != "https://dl.reg.163.com/webzj/v1.0.1/pub/index_dl2.html" || sync.Cookie != "" {
		t.Fatalf("nextUrl 请求：%s %q %v cookie=%q", sync.Method, sync.Query, sync.Header, sync.Cookie)
	}
	if hop1 := f.find("www.netease.com/hop1")[0]; hop1.Cookie != "N1=1" {
		t.Fatalf("跳转时应带上前一跳种的 Cookie：%q", hop1.Cookie)
	}
	if !sess.Has("NTES_SESS") || !sess.Has("P_INFO") || !sess.Has("N1") {
		t.Fatal("nextUrls 种的 Cookie 应收下")
	}
	// .126.com 的 Cookie 不会带给开发者平台
	if confirm := f.find("/users/login")[0]; confirm.Cookie != "NTES_SESS=sess-from-login" {
		t.Fatalf("users/login 的 Cookie：%q", confirm.Cookie)
	}
}

func TestLoginNextURLLimit(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	var next []string
	for i := range 20 {
		next = append(next, fmt.Sprintf("https://h%d.163.com/p", i))
	}
	list, _ := json.Marshal(next)
	f.on("l", reply(`{"ret":"201","nextUrls":`+string(list)+`}`, sessCookie))
	if _, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, name := range f.names() {
		if strings.HasSuffix(name, ".163.com/p") {
			n++
		}
	}
	if n != 16 {
		t.Fatalf("最多看 16 个 nextUrl，实际 %d", n)
	}
	if len(f.find("h15.163.com/p")) != 1 || len(f.find("h16.163.com/p")) != 0 {
		t.Fatal("应是前 16 个")
	}
}

func TestLoginBestEffortStepsDoNotFailTheLogin(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("l", reply(`{"ret":"201","nextUrls":["https://dl.reg.163.com/dl/zj/mail/go?ticket=x","https://a.163.com/x"]}`, sessCookie))
	f.on("go", answer{status: http.StatusBadGateway, body: "oops"})
	f.page("a.163.com/x", answer{status: http.StatusInternalServerError})
	f.on("/users/login", answer{status: http.StatusInternalServerError, body: `{"status":"error"}`, cookies: []string{"mc_extra=x; Path=/"}})
	sess, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !sess.Has("mc_extra") {
		t.Fatal("users/login 失败时也要收下它的 Cookie")
	}
	// nextUrls 不是数组时直接跳过
	f, c, _ = newFakeNetEase(t)
	f.on("l", reply(`{"ret":"201","nextUrls":{"a":"https://a.163.com/"}}`, sessCookie))
	if _, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestLoginTransportFailures(t *testing.T) {
	cases := []struct {
		name    string
		ini     answer
		message string
	}{
		{"HTTP 502", answer{status: http.StatusBadGateway, body: "bad gateway"}, "连接网易登录服务失败：HTTP 502"},
		{"不是 JSON", reply("<html>"), "连接网易登录服务失败：回复不是 JSON"},
		{"不是对象", reply("[1]"), "连接网易登录服务失败：回复不是 JSON"},
		{"跳转", redirect("https://elsewhere.example/"), "连接网易登录服务失败：HTTP 302"},
	}
	for _, tc := range cases {
		f, c, _ := newFakeNetEase(t)
		f.on("ini", tc.ini)
		_, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
		if le := asLoginError(t, err); le.Ret != 0 || le.Message != tc.message {
			t.Errorf("%s: %+v", tc.name, le)
		}
	}

	// 连不上：错误里只有原因，没有 URL
	f, c, _ := newFakeNetEase(t)
	f.srv.Close()
	_, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
	le := asLoginError(t, err)
	if !strings.HasPrefix(le.Message, "连接网易登录服务失败：") || errors.Unwrap(le) == nil ||
		strings.Contains(le.Message, "/dl/zj/mail") || strings.Contains(le.Message, "https://") {
		t.Fatalf("%+v", le)
	}

	// 取消
	_, c, _ = newFakeNetEase(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	_, err = c.NewLogin(testEmail, testPassword, nil).Start(ctx)
	if !errors.Is(err, context.Canceled) || asLoginError(t, err).Message != "连接网易登录服务失败：请求已取消" {
		t.Fatalf("%v", err)
	}
}

func TestLoginMissingTicket(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("gt", reply(`{"ret":"201"}`))
	_, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
	if le := asLoginError(t, err); le.Message != "网易登录票据获取失败" {
		t.Fatalf("%+v", le)
	}
}

func TestLoginWithoutPuzzleOmitsPVParam(t *testing.T) {
	f, c, _ := newFakeNetEase(t)
	f.on("powGetP", reply(`{"ret":"201","pVInfo":{"needCheck":false}}`))
	if _, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	l := f.find("l")[0]
	if slices.Contains(l.Keys, "pVParam") {
		t.Fatalf("没有题时不带 pVParam：%v", l.Keys)
	}
	if !slices.Equal(l.Keys, []string{"un", "pw", "pd", "l", "d", "t", "tk", "pwdKeyUp", "pkid", "domains", "channel", "topURL", "rtid"}) {
		t.Fatalf("%v", l.Keys)
	}

	// 题目参数不对：不提交密码
	f, c, _ = newFakeNetEase(t)
	f.on("powGetP", reply(`{"ret":"201","pVInfo":{"needCheck":true}}`))
	_, err := c.NewLogin(testEmail, testPassword, nil).Start(context.Background())
	if le := asLoginError(t, err); le.Message != "网易登录的安全验证参数缺失" || len(f.find("l")) != 0 {
		t.Fatalf("%+v %v", le, f.names())
	}
}

func TestTrustedNextURL(t *testing.T) {
	good := map[string]string{
		"https://dl.reg.163.com/dl/zj/mail/go?a=1": "https://dl.reg.163.com/dl/zj/mail/go?a=1",
		"http://passport.126.net/x":                "https://passport.126.net/x",
		"HTTPS://WWW.NETEASE.COM/":                 "https://WWW.NETEASE.COM/",
		"https://yeah.net:443/":                    "https://yeah.net:443/",
		" https://126.com/ ":                       "https://126.com/",
	}
	for in, want := range good {
		u, ok := trustedNextURL(in)
		if !ok || u.String() != want {
			t.Errorf("%q: %v %v", in, u, ok)
		}
	}
	for _, in := range []string{
		"https://evil.example/", "https://163.com.evil.example/", "https://evil163.com/",
		"https://someuser@163.com/", "https://163.com:8443/", "ftp://163.com/", "//163.com/x", "/relative",
		"javascript:alert(1)", "https://", "",
	} {
		if _, ok := trustedNextURL(in); ok {
			t.Errorf("%q 不该被信任", in)
		}
	}
}

func TestStripTagsLikeTheOldRegex(t *testing.T) {
	cases := map[string]string{
		"a<br>b":            "a b",
		"a<b<c>d":           "a d", // [^>]* 能跨过第二个 <
		"a<b":               "a<b", // 没有配对的 > 原样保留
		"x>y<z>":            "x>y ",
		"<p\nclass=x>t</p>": " t ",
		"":                  "",
	}
	for in, want := range cases {
		if got := stripTags(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestRawQueryObject(t *testing.T) {
	o := rawQueryObject("ticket=a%2Bb&x=1&&flag&x=2&e=")
	got, _ := o.MarshalJSON()
	if string(got) != `{"ticket":"a%2Bb","x":"2","flag":"","e":""}` {
		t.Fatalf("%s", got)
	}
}
