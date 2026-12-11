package netease

import (
	"bytes"
	"context"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// errProbeBudget：探测的请求数到了上限，不再发请求。
var errProbeBudget = errors.New("已达到本次探测的请求上限，没有再发请求")

// errCheckBudget：某一项检查自己的请求数到了上限（比如翻页翻不完），这一项不再发请求，别的检查照做。
var errCheckBudget = errors.New("这一项检查的请求数到了上限，没有再发请求")

// probeLabelKey 让探测逻辑给接下来的请求起个名字（报告的请求明细里用）。
type probeLabelKey struct{}

func withProbeLabel(ctx context.Context, label string) context.Context {
	return context.WithValue(ctx, probeLabelKey{}, label)
}

// probeAliasKey 让请求明细里用一个代号（如“手机版作品#3”）代替作品 ID 的前后 4 位：按作品逐行列出的那几项检查
// 不让代号和 ID 在报告里对上。
type probeAliasKey struct{}

func withProbeAlias(ctx context.Context, alias string) context.Context {
	return context.WithValue(ctx, probeAliasKey{}, alias)
}

// exchange 是探测时的一次请求和它的回复。里面有 Cookie、回复原文，只在本包里用来分析，
// 报告只拿脱敏后的结论。
type exchange struct {
	Label       string
	ItemAlias   string // 不为空时，请求明细里用它代替作品 ID
	Method      string
	Host        string // 网易的真实主机名（不是测试服务器的地址）
	Path        string // 网易的真实路径
	RawQuery    string
	SentCookies []string // 请求带出的 Cookie 的名字
	Status      int      // 0 表示没拿到回复
	Header      http.Header
	Body        []byte
	Start, End  time.Time
	Err         error
}

// probeTransport 包在探测用的 http.Client 外面：数请求、让相邻请求隔开、记下每次的回复。
// 请求一个一个地发（持锁），探测本来就是串行的。
type probeTransport struct {
	next        http.RoundTripper
	now         func() time.Time
	sleep       func(ctx context.Context, d time.Duration) error
	minInterval time.Duration // 上一个回复收完到下一个请求发出至少隔多久；0 不限
	maxRequests int           // 0 不限
	progress    func(n int, what string)
	api, urs    probeBase

	mu         sync.Mutex
	log        []*exchange
	lastEnd    time.Time
	checkLimit int // 不为 0 时，当前这项检查最多发到第几个请求（见 limitCheck）
}

// setMax 改总数上限（Cookie 模式给最后一项检查留一个请求）。
func (p *probeTransport) setMax(n int) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.maxRequests = n
}

// limitCheck 让接下来的这项检查最多再发 n 个请求，返回恢复原状的函数。
func (p *probeTransport) limitCheck(n int) (reset func()) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.checkLimit = len(p.log) + n
	return func() {
		p.mu.Lock()
		defer p.mu.Unlock()
		p.checkLimit = 0
	}
}

// probeBase 是 APIBase / URSBase 实际指向的主机和路径前缀，用来认出请求发往的是哪个网易主机。
type probeBase struct{ host, path string }

func parseProbeBase(base, def string) probeBase {
	if base == "" {
		base = def
	}
	u, err := url.Parse(base)
	if err != nil {
		return probeBase{}
	}
	return probeBase{host: u.Host, path: strings.TrimSuffix(u.Path, "/")}
}

// identify 把实际的请求地址换回网易的真实主机名和路径。测试里 APIBase 和 URSBase 常指向同一台
// 假服务器，这时按路径分：/dl/zj/mail/ 下的是登录服务。
func (p *probeTransport) identify(u *url.URL) (host, path string) {
	if u.Host == p.urs.host {
		if rest, ok := strings.CutPrefix(u.Path, p.urs.path); ok && (p.urs.host != p.api.host || strings.HasPrefix(rest, "/dl/zj/mail/")) {
			return ursHost, rest
		}
	}
	if u.Host == p.api.host {
		if rest, ok := strings.CutPrefix(u.Path, p.api.path); ok {
			return apiHost, rest
		}
	}
	return canonicalHost(u), u.Path
}

func (p *probeTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	ctx := req.Context()
	fail := func(err error) (*http.Response, error) {
		if req.Body != nil {
			req.Body.Close()
		}
		return nil, err
	}
	if p.maxRequests > 0 && len(p.log) >= p.maxRequests {
		return fail(errProbeBudget)
	}
	if p.checkLimit > 0 && len(p.log) >= p.checkLimit {
		return fail(errCheckBudget)
	}
	if p.minInterval > 0 && !p.lastEnd.IsZero() {
		if wait := p.minInterval - p.now().Sub(p.lastEnd); wait > 0 {
			if err := p.sleep(ctx, wait); err != nil {
				return fail(err)
			}
		}
	}
	host, path := p.identify(req.URL)
	ex := &exchange{
		Method: req.Method, Host: host, Path: path, RawQuery: req.URL.RawQuery,
		SentCookies: cookieNames(req.Header.Get("Cookie")),
	}
	ex.Label, _ = ctx.Value(probeLabelKey{}).(string)
	ex.ItemAlias, _ = ctx.Value(probeAliasKey{}).(string)
	p.log = append(p.log, ex)
	if p.progress != nil {
		p.progress(len(p.log), ex.describe())
	}
	ex.Start = p.now()
	resp, err := p.next.RoundTrip(req)
	if err != nil {
		ex.Err, ex.End = err, p.now()
		p.lastEnd = ex.End
		return nil, err
	}
	// 先把回复整个读下来留给分析，再原样交回去；上限和 send 里最大的那个一样，超了 send 自己会报“回复太大”。
	body, err := io.ReadAll(io.LimitReader(resp.Body, apiBodyLimit+1))
	resp.Body.Close()
	ex.End = p.now()
	p.lastEnd = ex.End
	ex.Status, ex.Header, ex.Body = resp.StatusCode, resp.Header.Clone(), body
	if err != nil {
		ex.Err = err
		return nil, err
	}
	resp.Body = io.NopCloser(bytes.NewReader(body))
	resp.ContentLength = int64(len(body))
	return resp, nil
}

// count 是已经发出（或试图发出）的请求数。
func (p *probeTransport) count() int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(p.log)
}

// since 返回第 from 个（从 0 数）之后记下的请求。
func (p *probeTransport) since(from int) []*exchange {
	p.mu.Lock()
	defer p.mu.Unlock()
	if from >= len(p.log) {
		return nil
	}
	return append([]*exchange(nil), p.log[from:]...)
}

func (p *probeTransport) exhausted() bool {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.maxRequests > 0 && len(p.log) >= p.maxRequests
}

// cookieNames 取 Cookie 请求头里各个 Cookie 的名字。
func cookieNames(header string) []string {
	var names []string
	for _, part := range strings.Split(header, ";") {
		name, _, ok := strings.Cut(strings.TrimSpace(part), "=")
		if ok && name != "" {
			names = append(names, safeCookieName(name))
		}
	}
	return names
}

// safeCookieName：Cookie 的名字可以进报告；只防万一，不是正常 token 的不显示。
func safeCookieName(name string) string {
	if !isToken(name) || len(name) > 64 {
		return "（名字异常的 Cookie）"
	}
	return name
}

// safeToken 是进报告的路径段、查询参数值：只留字母数字和下划线，太长或有别的字符就不显示。
func safeToken(s string) string {
	if s == "" || len(s) > 24 {
		return "?"
	}
	for i := 0; i < len(s); i++ {
		b := s[i]
		if !('a' <= b && b <= 'z' || 'A' <= b && b <= 'Z' || '0' <= b && b <= '9' || b == '_') {
			return "?"
		}
	}
	return s
}

// describe 用一句脱敏的话说明这次请求查的是什么（作品 ID 只留前后 4 位，不带时间、票据）。
func (ex *exchange) describe() string {
	what := describeRequest(ex.Host, ex.Path, ex.RawQuery, ex.ItemAlias)
	if ex.Label != "" {
		what += "（" + ex.Label + "）"
	}
	return what
}

// describeRequest 的 alias 不为空时代替作品 ID 的前后 4 位（见 withProbeAlias）。
func describeRequest(host, path, rawQuery, alias string) string {
	switch host {
	case ursHost:
		if step, ok := strings.CutPrefix(path, "/dl/zj/mail/"); ok {
			return "登录步骤 " + safeToken(step)
		}
		return "登录服务的其他地址"
	case apiHost:
		switch path {
		case "/users/me":
			return "账号信息 users/me"
		case "/users/login":
			return "登录确认 users/login"
		case "/mailbox/":
			return "站内消息列表 mailbox/" + querySummary(rawQuery)
		case "/mailbox":
			return "站内消息列表 mailbox（不带尾斜杠）" + querySummary(rawQuery)
		case "/mailbox/unread/count":
			return "未读消息数 mailbox/unread/count"
		case "/square/news/":
			return "开发者新闻 square/news" + querySummary(rawQuery)
		case "/square/content/":
			return "首页横幅和弹窗 square/content"
		}
		if strings.HasPrefix(path, "/mailbox/") {
			// 探测从不打开某一封；万一有，也要在明细里一眼看出来。
			return "打开一封站内消息（会被网易标成已读）"
		}
		if rest, ok := strings.CutPrefix(path, "/items/categories/"); ok {
			parts := strings.Split(strings.TrimSuffix(rest, "/"), "/")
			item := func(id string) string {
				if alias != "" {
					return alias
				}
				return "作品 " + maskItemID(id)
			}
			switch {
			case len(parts) == 1:
				return "作品列表 " + safeToken(parts[0]) + querySummary(rawQuery)
			case len(parts) == 3 && parts[2] == "incomes":
				return "订单 " + safeToken(parts[0]) + " " + item(parts[1]) + querySummary(rawQuery)
			case len(parts) == 3 && parts[2] == "feedback":
				return "审核反馈 " + safeToken(parts[0]) + " " + item(parts[1])
			}
		}
		return "开发者平台的其他接口"
	}
	return "nextUrl " + safeHost(host)
}

// querySummary 列出请求里值得一提的参数（翻页、过滤）；时间段不列。
func querySummary(rawQuery string) string {
	q, err := url.ParseQuery(rawQuery)
	if err != nil {
		return ""
	}
	var parts []string
	for _, k := range []string{"start", "span", "is_third_party", "refund_status", "mail_type"} {
		if v, ok := q[k]; ok && len(v) > 0 {
			parts = append(parts, k+"="+safeToken(v[0]))
		}
	}
	if len(parts) == 0 {
		return ""
	}
	return " [" + strings.Join(parts, " ") + "]"
}

// safeHost：主机名可以进报告；只认正常的主机名字符。
func safeHost(h string) string {
	if h == "" || len(h) > 100 {
		return "（主机名异常）"
	}
	for i := 0; i < len(h); i++ {
		b := h[i]
		if !('a' <= b && b <= 'z' || '0' <= b && b <= '9' || b == '-' || b == '.' || b == ':') {
			return "（主机名异常）"
		}
	}
	return h
}
