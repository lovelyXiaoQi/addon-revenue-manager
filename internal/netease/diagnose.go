package netease

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"reflect"
	"slices"
	"strings"
	"time"
)

// 本文件和 diagnose_*.go 是“协议探测”：负责人用自己的账号对真实的网易服务跑一遍检查，
// 核对本包按参考实现写下的协议假设（见 Client.Diagnose、Client.DiagnoseLogin）。
//
// 网易的原始回复里有 Cookie、登录票据、买家 ID、订单号、作品名和昵称，它们不出本包：探测在包内
// 拿原文做检查，对外只给 DiagnoseReport——里面只有数量、真假、字段名和类型、HTTP 状态码、网易的
// status / ret 代号、枚举取值、Cookie 的名字和域、主机名、耗时；作品 ID 只留前后各 4 位。
// 收尾时还会把探测途中见过的敏感原文在报告里再查一遍，万一漏了就替换成 ***（Scrubbed 记次数，正常是 0）。

// 探测的默认值和上限。
const (
	// 默认 60：最多要 53 个左右——账号信息、作品列表和订单约 30 个（作品列表翻页时更多），站内消息、审核反馈、公告
	// 十来个，核实上游事实（diagnose_facts.go）最多 11 个。
	diagDefaultMaxRequests = 60
	diagMaxRequestsCap     = 200
	diagDefaultDays        = 30
	diagMaxDays            = 366
	// 相邻两个请求至少隔 1 秒：这是非官方接口，探测要比平台平时还克制。
	diagMinInterval = time.Second
	// 自动挑作品查订单时，最多试这么多个作品、最多要两个有订单的。
	diagMaxOrderCandidates = 4
	diagWantOrderItems     = 2
	diagMaxSpecifiedItems  = 3
	// 登录模式不控制间隔（照平台真实的登录节奏走），只设一个防失控的总数。
	diagLoginMaxRequests = 100
	diagMaxCaptchaRounds = 3
)

// DiagnoseMode 是探测的方式。
type DiagnoseMode string

const (
	DiagnoseCookieMode DiagnoseMode = "cookie" // 拿现成的会话做只读检查
	DiagnoseLoginMode  DiagnoseMode = "login"  // 走一遍邮箱密码登录
)

// DiagnoseReport 是一次探测的结果，已经脱敏，可以整个打印、存盘、发给开发方。
// Text 把它写成给人看的中文报告。
type DiagnoseReport struct {
	Mode      DiagnoseMode
	Started   time.Time
	Elapsed   time.Duration
	UserAgent string // 探测时冒充的浏览器标识（网易可能按版本号风控）

	Cookie *CookieDiagnosis // Cookie 模式的结论；登录模式为 nil
	Login  *LoginDiagnosis  // 登录模式的结论；Cookie 模式为 nil

	// Mismatches 是看到的、与本包现有解析假设不符的地方，每条一句话。
	Mismatches []string
	// Requests 是发出的每个请求的明细。
	Requests []DiagnoseRequest
	// Scrubbed 是收尾检查时在报告里替换掉的疑似敏感内容的处数；不是 0 说明探测逻辑有漏洞。
	Scrubbed int
}

// DiagnoseRequest 是报告里的一个请求。
type DiagnoseRequest struct {
	At         time.Duration // 距探测开始
	Method     string
	Host       string
	What       string // 查的是什么（作品 ID 只留前后 4 位）
	HTTPStatus int    // 0 表示没拿到回复
	Code       string // 回复里网易的 status（开发者平台）或 ret（登录服务）
	SetCookies []string
	Took       time.Duration
	Problem    string // 没拿到回复时的原因
}

// CallResult 是一次接口调用的结果。
type CallResult struct {
	Tried       bool   // 请求发出去了（没被跳过）
	OK          bool   // 成功：HTTP 2xx、status=ok，本包也解析得了
	NotLoggedIn bool   // 网易说没登录（status=no_login 或 HTTP 401）
	HTTPStatus  int    // 0 表示没拿到回复
	Status      string // 回复里的 status（字符串带引号）
	Problem     string // 没成功时的原因（本工具的说明，不含网易的原话）
}

// newDiagnosis 准备一次探测：复制一份客户端，把 HTTP 换成会计数、控制间隔、记录回复的那个。
func (c *Client) newDiagnosis(mode DiagnoseMode, maxRequests int, interval time.Duration, progress func(int, string)) *diagnosis {
	pc := *c
	pc.Now = c.now
	pc.Sleep = c.sleep
	next := http.DefaultTransport
	hc := http.Client{Timeout: defaultTimeout}
	if c.HTTP != nil {
		hc = *c.HTTP
		if hc.Transport != nil {
			next = hc.Transport
		}
	}
	pt := &probeTransport{
		next: next, now: c.now, sleep: c.sleep,
		minInterval: interval, maxRequests: maxRequests, progress: progress,
		api: parseProbeBase(c.APIBase, DefaultAPIBase), urs: parseProbeBase(c.URSBase, DefaultURSBase),
	}
	hc.Transport = pt
	pc.HTTP = &hc
	d := &diagnosis{c: &pc, pt: pt, start: c.now()}
	d.report = &DiagnoseReport{Mode: mode, Started: d.start, UserAgent: c.userAgent()}
	return d
}

// diagnosis 是一次探测的内部状态。
type diagnosis struct {
	c       *Client
	pt      *probeTransport
	report  *DiagnoseReport
	secrets secretSet
	start   time.Time
}

// finish 填好请求明细、耗时，再用安全网过一遍整个报告。
func (d *diagnosis) finish() {
	for _, ex := range d.pt.since(0) {
		r := DiagnoseRequest{
			At: ex.Start.Sub(d.start), Method: ex.Method, Host: safeHost(ex.Host), What: ex.describe(),
			HTTPStatus: ex.Status, Took: ex.End.Sub(ex.Start),
			Code: d.allowed(replyCode(ex)), SetCookies: setCookieSummary(ex),
		}
		if ex.Start.IsZero() {
			r.At, r.Took = 0, 0
		}
		if ex.Err != nil {
			r.Problem = probeErrorText(ex.Err)
		}
		d.report.Requests = append(d.report.Requests, r)
		for _, line := range ex.Header.Values("Set-Cookie") {
			if hc, err := http.ParseSetCookie(line); err == nil {
				d.secrets.add(hc.Value)
			}
		}
		q, _ := url.ParseQuery(ex.RawQuery)
		if ex.Host != apiHost && ex.Host != ursHost {
			// nextUrl 的查询串里有一次性票据。
			for _, vs := range q {
				for _, v := range vs {
					d.secrets.add(v)
				}
			}
		} else {
			// 请求明细里显示的翻页、过滤参数是我们自己发的，放行。
			for _, k := range []string{"start", "span", "is_third_party", "refund_status", "mail_type"} {
				d.allowed(q.Get(k))
			}
		}
	}
	d.report.Elapsed = d.c.now().Sub(d.start)
	if r := d.secrets.replacer(); r != nil {
		d.report.Scrubbed = scrubStrings(reflect.ValueOf(d.report), r)
	}
}

// allowed 把一个要在报告里显示的取值登记为放行，原样返回。
func (d *diagnosis) allowed(v string) string {
	if v != "" {
		d.secrets.allow(v)
	}
	return v
}

// enums 是 counter.enumList，并把显示出来的取值登记为放行。
func (d *diagnosis) enums(c *counter) []ValueCount {
	list := c.enumList()
	for _, v := range list {
		d.allowed(v.Value)
	}
	return list
}

// result 是 callResult，并放行显示出来的 status。
func (d *diagnosis) result(err error, last *exchange) CallResult {
	r := callResult(err, last)
	d.allowed(r.Status)
	return r
}

// replyCode 取回复里网易的代号：开发者平台的 status，或登录服务的 ret。
func replyCode(ex *exchange) string {
	o, ok := objectOf(ex.Body)
	if !ok {
		return ""
	}
	key := "status"
	if ex.Host == ursHost {
		key = "ret"
	}
	raw, present := o[key]
	if !present {
		return ""
	}
	return enumValue(raw, true)
}

// setCookieSummary 列出回复里 Set-Cookie 的名字和域（不含值）：“名字（域）”，删除 Cookie 的另外标出。
func setCookieSummary(ex *exchange) []string {
	var out []string
	for _, line := range ex.Header.Values("Set-Cookie") {
		hc, err := http.ParseSetCookie(line)
		if err != nil {
			out = append(out, "（无法解析的 Set-Cookie）")
			continue
		}
		s := safeCookieName(hc.Name) + "（" + cookieDomainText(hc.Domain, ex.Host) + "）"
		if setCookieDeletes(hc, ex.End) {
			s += "，是删除"
		}
		out = append(out, s)
	}
	return out
}

// cookieDomainText：Set-Cookie 里写了 Domain 就是那个域（统一带点），没写就是只属于发回复的主机。
func cookieDomainText(domain, host string) string {
	if d := strings.ToLower(strings.TrimPrefix(domain, ".")); d != "" {
		return "." + safeHost(d)
	}
	return "仅 " + safeHost(host)
}

// setCookieDeletes 报告这行 Set-Cookie 是不是在删除 Cookie（Max-Age<=0 或 Expires 已过）。
func setCookieDeletes(hc *http.Cookie, now time.Time) bool {
	if hc.MaxAge < 0 {
		return true
	}
	if hc.MaxAge > 0 {
		return false
	}
	exp := hc.Expires
	if exp.IsZero() && hc.RawExpires != "" {
		exp = parseCookieDate(hc.RawExpires)
	}
	return !exp.IsZero() && !exp.After(now)
}

// probeErrorText 把请求失败的原因说成一句不带地址的话。
func probeErrorText(err error) string {
	switch {
	case errors.Is(err, errProbeBudget):
		return errProbeBudget.Error()
	case errors.Is(err, errCheckBudget):
		return errCheckBudget.Error()
	case errors.Is(err, context.Canceled):
		return "已取消"
	}
	return netReason(err)
}

// enumString 是 enumValue 的 Go 字符串版：当作 JSON 字符串显示（带引号）。
func enumString(s string) string {
	if !safeEnumText(s) {
		return "（不像枚举的文字，不显示）"
	}
	return `"` + s + `"`
}

// callResult 把本包函数返回的错误换成 CallResult：原因只用本工具自己的话（网易的 msg 可能带任何内容，不放进来）。
// last 是这次调用的最后一个请求（可为 nil），用来补上 HTTP 状态码和 status。
func callResult(err error, last *exchange) CallResult {
	r := CallResult{Tried: true, OK: err == nil}
	if last != nil {
		r.HTTPStatus = last.Status
		if o, ok := objectOf(last.Body); ok {
			if raw, present := o["status"]; present {
				r.Status = enumValue(raw, true)
			}
		}
	}
	if err == nil {
		return r
	}
	var ae *APIError
	switch {
	case errors.Is(err, ErrNotLoggedIn):
		r.NotLoggedIn = true
		r.Problem = "网易说没有登录（status=no_login 或 HTTP 401）"
	case errors.Is(err, errProbeBudget):
		r.Problem = errProbeBudget.Error()
	case errors.Is(err, context.Canceled):
		r.Problem = "已取消"
	case errors.As(err, &ae):
		switch {
		case ae.Status != "":
			r.Problem = "网易返回 status=" + enumString(ae.Status)
			if ae.Message != "" {
				r.Problem += "，附带了一段说明文字（报告里不显示）"
			}
		case strings.HasPrefix(ae.Message, "网易开发者平台的回复里没有 status"):
			r.Problem = "网易开发者平台的回复里没有 status"
		default:
			// 其余都是本包自己的说明（连接失败、HTTP 状态码、格式不对、第几条订单缺什么）。
			r.Problem = ae.Error()
		}
	default:
		r.Problem = err.Error()
	}
	return r
}

// lastOf 返回一组请求里的最后一个（没有时为 nil）。
func lastOf(list []*exchange) *exchange {
	if len(list) == 0 {
		return nil
	}
	return list[len(list)-1]
}

// cookieList 把会话里的 Cookie 列成“名字（域）”，不含值。
func cookieList(s *Session) []string {
	if s == nil {
		return nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]string, 0, len(s.cookies))
	for _, c := range s.cookies {
		domain := "仅 " + safeHost(c.Domain)
		if d, ok := strings.CutPrefix(c.Domain, "."); ok {
			domain = "." + safeHost(d)
		}
		out = append(out, safeCookieName(c.Name)+"（"+domain+"）")
	}
	return out
}

// sessionSecrets 记下会话里所有 Cookie 的值。
func (d *diagnosis) sessionSecrets(s *Session) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, c := range s.cookies {
		d.secrets.add(c.Value)
	}
}

// mismatch 记一条与现有解析假设不符的地方（同样的话只记一次）。
func (d *diagnosis) mismatch(text string) {
	if !slices.Contains(d.report.Mismatches, text) {
		d.report.Mismatches = append(d.report.Mismatches, text)
	}
}
