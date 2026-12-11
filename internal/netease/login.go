package netease

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"sync"
)

// 登录页的固定参数：开发者平台（mcdev）在网易通行证里的产品标识。
const (
	ursProduct      = "x19_developer"
	ursProductKeyID = "kBSLIYY"
	ursProductHost  = "mcdev.webapp.163.com"
	ursTopURL       = "https://mcdev.webapp.163.com/#/login/"
	// captchaProductKey 是 mcdev 的易盾 productKey：滑块、点选验证码的 id，也是每次校验验证码时的 capkey。
	captchaProductKey = "8fbb88333ebb6288ef9bcd1c45443a1b"

	maxNextURLs     = 16
	maxRedirectHops = 3
	maxValidateLen  = 4096
)

// LoginFlow 是一次邮箱密码登录（网易通行证 dl.reg.163.com 的 mail 流程）：
//
//  1. ini      开始一次登录，可能要求验证码（capFlag）
//  2. powGetP  领一道工作量证明题
//  3. gt       领登录票据
//  4. l        提交 RSA 加密的密码、票据和题的答案
//
// 网易对这次登录起疑（新设备、新 IP 等）时会要求验证码：Start 或 Answer 返回 *CaptchaRequiredError。
// 这时留着这个 LoginFlow，等用户在浏览器里过了验证码，把易盾给的 validate 交给 Answer 继续——
// 网易把“验证通过”记在这次登录的 Cookie 和 rtid 上，换一个 LoginFlow 就不认了。
//
// 成功时返回本次登录的会话：有新种下的 NTES_SESS，也有下次登录要带上的设备 Cookie。
// LoginFlow 里有密码，String 等方法不显示任何内容。方法可以并发调用，但会排队执行。
type LoginFlow struct {
	c        *Client
	email    string
	password string // 验证码之后还要再交一次
	jar      *Session
	rtid     string

	mu       sync.Mutex
	started  bool
	finished bool
	smartID  string // 智能无感验证码的 id：ini 给的 capId，之后的回复带了新的就换
	kind     string // 下一次 Answer 要校验的验证码种类；空表示没有待完成的验证
}

// NewLogin 准备一次登录。device 是以前登录得到的会话（可以为 nil）：只带上其中的设备 Cookie
// （见 Session.Persistent），让这次登录看起来是同一台设备回来；旧的 NTES_SESS 不带。
func (c *Client) NewLogin(email, password string, device *Session) *LoginFlow {
	return &LoginFlow{c: c, email: email, password: password, jar: device.Persistent(), rtid: newRTID()}
}

// String、GoString、LogValue 不显示任何内容：LoginFlow 里有邮箱和密码。
func (f *LoginFlow) String() string       { return "网易登录流程" }
func (f *LoginFlow) GoString() string     { return "&netease.LoginFlow{}" }
func (f *LoginFlow) LogValue() slog.Value { return slog.StringValue("网易登录流程") }

// Start 开始登录。返回 *CaptchaRequiredError 时要先过验证码再调 Answer；其他失败是 *LoginError。
func (f *LoginFlow) Start(ctx context.Context) (*Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.started {
		return nil, &LoginError{Message: "这次登录已经开始过了"}
	}
	f.started = true
	// 字段顺序照抄登录页；ini 的 topURL 是空串。
	r, err := f.post(ctx, "ini", object{
		{"pd", ursProduct}, {"pkid", ursProductKeyID}, {"pkht", ursProductHost},
		{"channel", 0}, {"topURL", ""}, {"rtid", f.rtid},
	})
	if err != nil {
		return nil, err
	}
	if id := r.CapID.str(); id != "" {
		f.smartID = id
	}
	if !r.ok() {
		return nil, f.refuse(r)
	}
	if kind := captchaKindByFlag(r.CapFlag.intOr0()); kind != "" {
		return nil, f.ask(kind, 0, "")
	}
	return f.submit(ctx)
}

// Answer 交上用户在浏览器里过验证码后易盾给的 validate，然后接着登录。
// 验证没通过会再返回 *CaptchaRequiredError（Ret 为 442，或网易换了一种验证码时的 444/445/447）。
func (f *LoginFlow) Answer(ctx context.Context, validate string) (*Session, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	switch {
	case f.finished:
		return nil, &LoginError{Message: "这次登录已经完成"}
	case f.kind == "":
		return nil, &LoginError{Message: "没有待完成的安全验证"}
	case strings.TrimSpace(validate) == "":
		return nil, &LoginError{Message: "已取消安全验证"}
	case len(validate) > maxValidateLen:
		return nil, &LoginError{Message: "安全验证结果格式不对"}
	}
	r, err := f.post(ctx, checkStep(f.kind), object{
		{"un", f.email}, {"capkey", captchaProductKey}, {"pd", ursProduct}, {"pkid", ursProductKeyID},
		{"cap", validate}, {"channel", 0}, {"topURL", ursTopURL}, {"rtid", f.rtid},
	})
	if err != nil {
		return nil, err
	}
	if !r.ok() {
		kind := captchaKindByRet(r.ret())
		if kind == "" && r.ret() == retWrongAnswer {
			kind = f.kind // 没通过：同一种验证再来一次
		}
		if kind != "" {
			return nil, f.ask(kind, r.ret(), r.CapID.str())
		}
		return nil, r.failure()
	}
	// 网易把通过记在这次登录的会话里：在同一个 Cookie 罐、同一个 rtid 下重新走一遍。
	f.kind = ""
	return f.submit(ctx)
}

// ask 记下要做的验证码并返回 *CaptchaRequiredError。
func (f *LoginFlow) ask(kind string, ret int, capID string) error {
	if kind == CaptchaSmart && capID != "" {
		f.smartID = capID
	}
	id := captchaProductKey
	if kind == CaptchaSmart {
		id = f.smartID
	}
	if id == "" {
		f.kind = ""
		return &LoginError{Ret: ret, Message: "网易要求安全验证，未返回安全验证配置"}
	}
	f.kind = kind
	return &CaptchaRequiredError{Kind: kind, CaptchaID: id, Ret: ret}
}

// refuse 处理 ret 不是 200/201 的回复：要求验证码的变成 *CaptchaRequiredError，其余是 *LoginError。
// 验证码通常出在 l 这一步；mcdev_income 的测试里 gt 也回过 447，所以每一步都认。
func (f *LoginFlow) refuse(r *ursReply) error {
	if kind := captchaKindByRet(r.ret()); kind != "" {
		return f.ask(kind, r.ret(), r.CapID.str())
	}
	return r.failure()
}

// submit 走 powGetP → gt → l。谜题校验失败（803–806，多半是时间上的问题）时登录页自己也会整轮重来，最多 3 轮。
func (f *LoginFlow) submit(ctx context.Context) (*Session, error) {
	for round := 1; ; round++ {
		s, err := f.submitOnce(ctx)
		var le *LoginError
		if errors.As(err, &le) && le.Ret >= 803 && le.Ret <= 806 && round < 3 {
			continue
		}
		return s, err
	}
}

func (f *LoginFlow) submitOnce(ctx context.Context) (*Session, error) {
	pub, err := f.c.publicKey()
	if err != nil {
		return nil, &LoginError{Message: "网易登录公钥无效", err: err}
	}
	pw, err := encryptPassword(pub, f.password)
	if err != nil {
		return nil, &LoginError{Message: "网易账号密码太长，无法加密"}
	}
	power, err := f.call(ctx, "powGetP", object{
		{"pkid", ursProductKeyID}, {"pd", ursProduct}, {"un", f.email},
		{"channel", 0}, {"topURL", ursTopURL}, {"rtid", f.rtid},
	})
	if err != nil {
		return nil, err
	}
	answer, err := f.c.solvePuzzle(ctx, power.PVInfo)
	if err != nil {
		return nil, err
	}
	ticket, err := f.call(ctx, "gt", object{
		{"un", f.email}, {"pd", ursProduct}, {"pkid", ursProductKeyID},
		{"channel", 0}, {"topURL", ursTopURL}, {"rtid", f.rtid},
	})
	if err != nil {
		return nil, err
	}
	tk := ticket.Tk.str()
	if tk == "" {
		return nil, &LoginError{Ret: ticket.ret(), Message: "网易登录票据获取失败"}
	}
	payload := object{
		{"un", f.email}, {"pw", pw}, {"pd", ursProduct}, {"l", 0}, {"d", 10},
		{"t", f.c.now().UnixMilli()}, {"tk", tk}, {"pwdKeyUp", 1}, {"pkid", ursProductKeyID}, {"domains", ""},
	}
	if answer != nil {
		payload = append(payload, field{"pVParam", answer})
	}
	payload = append(payload, field{"channel", 0}, field{"topURL", ursTopURL}, field{"rtid", f.rtid})
	r, err := f.post(ctx, "l", payload)
	if err != nil {
		return nil, err
	}
	// 423 是“账号安全等级低”的提示：网易的页面允许继续，此时 NTES_SESS 已经种下了。
	if !r.ok() && !(r.ret() == retWeakPassword && f.jar.Has(sessionCookieName)) {
		return nil, f.refuse(r)
	}
	f.followNextURLs(ctx, r.NextURLs)
	f.confirmDeveloperLogin(ctx)
	// 罐里起初没有 NTES_SESS（NewLogin 不带旧的），有就是这次登录种下的。
	if !f.jar.Has(sessionCookieName) {
		// 比如网易要做只有它自己的页面才能完成的二次校验，会在 mode 里说明。
		message := "网易登录未返回 Cookie"
		if _, isObject := modeText(r.Mode); isObject {
			message = r.failure().Message
		}
		return nil, &LoginError{Ret: r.ret(), Detail: r.Dt.str(), Message: message}
	}
	f.finished = true
	f.kind = ""
	return f.jar, nil
}

// call 发一个登录步骤，ret 不是 200/201 就算失败。
func (f *LoginFlow) call(ctx context.Context, step string, payload object) (*ursReply, error) {
	r, err := f.post(ctx, step, payload)
	if err != nil {
		return nil, err
	}
	if !r.ok() {
		return nil, f.refuse(r)
	}
	return r, nil
}

func (f *LoginFlow) post(ctx context.Context, step string, payload object) (*ursReply, error) {
	return f.c.ursPost(ctx, f.jar, step, payload)
}

// ursReply 是登录服务的回复。各字段有时是字符串、有时是数字。
type ursReply struct {
	Ret      flex            `json:"ret"`
	Dt       flex            `json:"dt"`
	CapFlag  flex            `json:"capFlag"`
	CapID    flex            `json:"capId"`
	Tk       flex            `json:"tk"`
	PVInfo   json.RawMessage `json:"pVInfo"`
	Mode     json.RawMessage `json:"mode"`
	NextURLs json.RawMessage `json:"nextUrls"`
}

func (r *ursReply) ret() int { return int(r.Ret.intOr0()) }

func (r *ursReply) ok() bool { return r.ret() == 200 || r.ret() == 201 }

func (r *ursReply) failure() *LoginError {
	dt := r.Dt.str()
	return &LoginError{Ret: r.ret(), Detail: dt, Message: loginMessage(r.ret(), dt, r.Mode)}
}

// ursPost 发一个登录步骤：POST {URSBase}/dl/zj/mail/<step>，请求体 {"encParams": 加密后的参数}。
func (c *Client) ursPost(ctx context.Context, jar *Session, step string, payload object) (*ursReply, error) {
	plain, err := payload.MarshalJSON()
	if err != nil {
		return nil, &LoginError{Message: "网易登录参数编码失败", err: err}
	}
	enc, err := encryptParams(plain)
	if err != nil {
		return nil, &LoginError{Message: "网易登录参数加密失败", err: err}
	}
	body, err := object{{"encParams", enc}}.MarshalJSON()
	if err != nil {
		return nil, &LoginError{Message: "网易登录参数编码失败", err: err}
	}
	h := http.Header{}
	h.Set("Content-Type", "application/json")
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("Origin", ursOrigin)
	h.Set("Referer", ursReferer)
	h.Set("User-Agent", c.userAgent())
	resp, err := c.send(ctx, jar, http.MethodPost, &url.URL{Scheme: "https", Host: ursHost, Path: "/dl/zj/mail/" + step}, h, body, ursBodyLimit)
	if err != nil {
		return nil, &LoginError{Message: "连接网易登录服务失败：" + netReason(err), err: err}
	}
	if resp.status < 200 || resp.status > 299 {
		return nil, &LoginError{Message: fmt.Sprintf("连接网易登录服务失败：HTTP %d", resp.status)}
	}
	var r ursReply
	if !isJSONObject(resp.body) || json.Unmarshal(resp.body, &r) != nil {
		return nil, &LoginError{Message: "连接网易登录服务失败：回复不是 JSON"}
	}
	return &r, nil
}

// followNextURLs 走一遍 l 回复里的 nextUrls：浏览器登录成功后会依次访问它们，让网易的各个域
// 都种上登录 Cookie（NTES_SESS 也可能是在这里种下的）。只有 mcdev_income 做了这一步。
//
// 全部尽力而为：失败只是少收几个 Cookie，不影响登录结果，也不报错（地址里有一次性票据，不能进错误信息）。
// 只访问网易自己的域名，免得回复被篡改时把 Cookie 带给别人。
func (f *LoginFlow) followNextURLs(ctx context.Context, raw json.RawMessage) {
	var list []json.RawMessage
	if isJSONNull(raw) || json.Unmarshal(raw, &list) != nil {
		return
	}
	for i, item := range list {
		if i >= maxNextURLs {
			return
		}
		var v flex
		if json.Unmarshal(item, &v) != nil || v.kind != flexString {
			continue
		}
		u, ok := trustedNextURL(v.text)
		if !ok {
			continue
		}
		if canonicalHost(u) == ursHost && u.Path == "/dl/zj/mail/go" {
			// go 是登录服务的一个步骤：不 GET，而是照登录页的做法 POST 加密参数。
			// 参数是查询串里原样（不解码）的键值，比如 ticket=opaque%2Bvalue 就传 "opaque%2Bvalue"。
			payload := rawQueryObject(u.RawQuery)
			if !payload.has("channel") {
				payload = append(payload, field{"channel", 0})
			}
			payload = payload.with("topURL", ursTopURL).with("rtid", f.rtid)
			_, _ = f.post(ctx, "go", payload)
			continue
		}
		f.c.fetchForCookies(ctx, f.jar, u)
	}
}

// trustedNextURL 检查 nextUrl：只认网易的域名（见 trustedCookieHost），http 升级成 https。
func trustedNextURL(raw string) (*url.URL, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return nil, false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return nil, false
	}
	switch strings.ToLower(u.Scheme) {
	case "https", "http":
		u.Scheme = "https"
	default:
		return nil, false
	}
	if !trustedCookieHost(u) {
		return nil, false
	}
	return u, true
}

// trustedCookieHost：https、不带用户名密码、默认端口，主机是网易的域名（或其子域）。
func trustedCookieHost(u *url.URL) bool {
	if u.Scheme != "https" || u.User != nil || u.Opaque != "" {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	host := canonicalHost(u)
	for _, domain := range []string{"163.com", "netease.com", "126.com", "126.net", "yeah.net"} {
		if host == domain || strings.HasSuffix(host, "."+domain) {
			return true
		}
	}
	return false
}

// rawQueryObject 把查询串拆成有序的键值，键和值都不解码；同名的后者覆盖前者的值、保留前者的位置。
func rawQueryObject(rawQuery string) object {
	var o object
	for _, part := range strings.Split(rawQuery, "&") {
		if part == "" {
			continue
		}
		k, v, _ := strings.Cut(part, "=")
		o = o.with(k, v)
	}
	return o
}

// fetchForCookies GET 一个 nextUrl，只为收下 Set-Cookie。手动跟随重定向，最多 3 跳，
// 每一跳都重新检查是不是网易的域名（只认 https）。
func (c *Client) fetchForCookies(ctx context.Context, jar *Session, u *url.URL) {
	for hop := 0; ; hop++ {
		h := http.Header{}
		h.Set("Accept", "*/*")
		h.Set("Referer", ursReferer)
		h.Set("User-Agent", c.userAgent())
		resp, err := c.send(ctx, jar, http.MethodGet, u, h, nil, ursBodyLimit)
		if err != nil || resp.status < 300 || resp.status > 399 || hop >= maxRedirectHops {
			return
		}
		loc := strings.TrimSpace(resp.header.Get("Location"))
		if loc == "" {
			return
		}
		next, err := u.Parse(loc)
		if err != nil || !trustedCookieHost(next) {
			return
		}
		u = next
	}
}

// confirmDeveloperLogin 照 mcdev_income 的做法告诉开发者平台这个通行证登录了：POST users/login。
// 不做这一步也能用业务接口，所以尽力而为：失败不影响登录，但收下它种的 Cookie。
func (f *LoginFlow) confirmDeveloperLogin(ctx context.Context) {
	// monitor_system 是浏览器所在的系统；默认 UA 是 Windows 版 Chrome，这里保持一致。
	body, err := object{{"monitor_system", "Windows"}, {"browser", "Chrome"}, {"source", ""}, {"urs", f.email}}.MarshalJSON()
	if err != nil {
		return
	}
	h := f.c.webHeaders()
	h.Set("Content-Type", "application/json;charset=UTF-8")
	_, _ = f.c.send(ctx, f.jar, http.MethodPost, &url.URL{Scheme: "https", Host: apiHost, Path: "/users/login"}, h, body, apiBodyLimit)
}

// LoginError 是网易拒绝登录或登录过程出错。Message 是可以直接给管理员看的中文说明，
// 里面不会有密码、Cookie 和登录票据。
type LoginError struct {
	Ret     int    // 网易的 ret；0 表示不是网易回的（网络错误、回复格式不对等）
	Detail  string // 网易的 dt（ret 的细分）
	Message string
	err     error // 底层原因（网络错误、取消），供 errors.Is / errors.As 使用
}

func (e *LoginError) Error() string { return e.Message }
func (e *LoginError) Unwrap() error { return e.err }

// CaptchaRequiredError 表示网易要先在浏览器里过一道易盾验证码才肯收密码。
// 拿 Kind 和 CaptchaID 打开验证码页（见 CaptchaFrame），用户过了之后把易盾给的 validate
// 交给同一个 LoginFlow 的 Answer。
type CaptchaRequiredError struct {
	Kind      string // slide（滑块）、click（点选）、smart（智能无感）
	CaptchaID string // 易盾验证码 id
	// Ret 是触发验证的 ret：444/445/447 是网易要求验证，442 是上次的验证没通过、要重做，
	// 0 表示是 ini 的 capFlag 要求的。
	Ret int
}

func (e *CaptchaRequiredError) Error() string { return "网易要求安全验证" }

// 验证码种类。
const (
	CaptchaSlide = "slide"
	CaptchaClick = "click"
	CaptchaSmart = "smart"
)

const (
	retWrongAnswer = 442 // 验证码答案不对
	// 账号安全等级低，建议改密码：网易的页面允许继续，此时会话 Cookie 已经种下了。
	retWeakPassword = 423
)

func captchaKindByRet(ret int) string {
	switch ret {
	case 444:
		return CaptchaSlide
	case 445:
		return CaptchaClick
	case 447:
		return CaptchaSmart
	}
	return ""
}

func captchaKindByFlag(flag int64) string {
	switch flag {
	case 4:
		return CaptchaSlide
	case 5:
		return CaptchaClick
	case 6:
		return CaptchaSmart
	}
	return ""
}

// checkStep 是校验各类验证码答案的登录步骤。
func checkStep(kind string) string {
	switch kind {
	case CaptchaSlide:
		return "vftcp"
	case CaptchaClick:
		return "vfccp"
	}
	return "vfscp"
}

// retMessage 把网易登录服务的 ret 换成中文的一句事实，不带"请稍后再试"这类指导语。
// 前一组是常见的几种；“扩展”一组取自 MCDevManager（NeteaseLoginStatus.kt）。
func retMessage(ret int, dt string) string {
	switch ret {
	case 408:
		return "网易账号开启了登录保护，待网易账号管家确认"
	case 438:
		return "正在等待网易账号管家确认登录"
	case 409:
		return "登录太频繁"
	case 410:
		return "服务器 IP 登录次数超限"
	case 411:
		return "登录不存在的账号次数过多，5 分钟内受限"
	case 412:
		return "登录失败次数过多"
	case 413:
		return "网易账号或密码错误"
	case 414:
		return "服务器 IP 登录失败次数过多"
	case 416:
		return "服务器 IP 登录太频繁"
	case 417:
		return "服务器 IP 登录成功次数过多"
	case 418:
		return "账号登录成功次数过多"
	case 419:
		return "登录太频繁"
	case 420:
		return "网易账号不存在"
	case 424:
		return "网易账号服务已到期"
	case 425:
		return "网易账号未激活"
	case 421:
		return "网易账号存在安全风险"
	case 423:
		return "网易提示账号安全等级低"
	case 427:
		return "网易要求验证手机号"
	case 428:
		return "网易要求修改密码"
	case 441:
		return "网易要求图片验证码"
	case 442:
		return "安全验证未通过"
	case 505:
		return "安全验证次数过多"

	// 扩展（取自 MCDevManager）
	case 401:
		if dt == "10" {
			return "网易账号格式不对"
		}
		return "网易登录操作超时"
	case 402:
		return "网易提示当前网络环境异常"
	case 403, 404:
		return "网易提示网络异常"
	case 405:
		return "网易提示本次登录存在异常"
	case 426:
		return "网易账号未及时激活"
	case 431:
		return "网易登录请求错误"
	case 433, 500:
		return "网易登录服务繁忙"
	case 503:
		return "网易服务器繁忙"
	case 434, 436, 690:
		return "安全验证错误次数过多"
	case 435, 437:
		return "安全验证错误次数过多，当日受限"
	case 446:
		return "网易账号管家拒绝了本次登录"
	case 452:
		return "网易账号正在注销中"
	case 453:
		return "网易账号已注销"
	case 454:
		return "网易要求账号绑定安全手机"
	case 455:
		return "该网易账号无法使用"
	case 602:
		return "网易邮箱服务已到期"
	case 801, 802, 803, 804, 805, 806:
		return "网易登录的安全校验未通过"
	}
	return ""
}

// stripTags 把 <...> 换成空格（等同于把正则 <[^>]*> 的每处匹配换成空格）：没有配对的 < 原样保留。
func stripTags(s string) string {
	var b strings.Builder
	for {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			break
		}
		j := strings.IndexByte(s[i:], '>')
		if j < 0 {
			break
		}
		b.WriteString(s[:i])
		b.WriteByte(' ')
		s = s[i+j+1:]
	}
	b.WriteString(s)
	return b.String()
}

// modeText 取回复里 mode.txt0：风控时网易自己的说明（带 <br> 之类的 HTML），比 ret 说得清楚。
// isObject 报告 mode 是不是一个对象（没有 txt0 也算）。
func modeText(raw json.RawMessage) (text string, isObject bool) {
	if !isJSONObject(raw) {
		return "", false
	}
	var mode struct {
		Txt0 flex `json:"txt0"`
	}
	if err := json.Unmarshal(raw, &mode); err != nil {
		return "", true
	}
	if mode.Txt0.kind != flexString {
		return "", true
	}
	// 风控说明里可能写着账号的邮箱（"您的帐号 xx@163.com ……"）：它会进 last_error、审计和日志，先打码。
	text = RedactEmails(strings.Join(strings.Fields(stripTags(mode.Txt0.text)), " "))
	return truncateRunes(text, 200), true
}

// loginMessage 是登录失败时给管理员看的说明：密码错误次数过多、网易给的原文、ret 对应的事实，都没有时报 ret 和 dt。
func loginMessage(ret int, dt string, mode json.RawMessage) string {
	if ret == 413 && (dt == "01" || dt == "02" || dt == "03") {
		return "网易账号密码错误次数过多"
	}
	if text, _ := modeText(mode); text != "" {
		return "网易：" + text
	}
	if m := retMessage(ret, dt); m != "" {
		return m
	}
	if dt != "" {
		return fmt.Sprintf("网易登录失败（ret=%d, dt=%s）", ret, truncateRunes(dt, 32))
	}
	return fmt.Sprintf("网易登录失败（ret=%d）", ret)
}
