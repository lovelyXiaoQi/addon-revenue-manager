package api

import (
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/config"
	"arris/internal/submissions"
)

// 主站的内容安全策略：脚本只能来自本站；样式允许内联是因为组件库会在运行时写 style；
// 图片允许 data:，两步验证的二维码就是 data URI。图片、视频另外允许网易文件服务器上的那一个主机（submissions.MediaHosts：
// 更新类的提交对照网易上现有的宣传图、视频、正文插图），只加这两类。全站的 Referrer-Policy 是 no-referrer，取这些图不会把
// 平台的地址带给网易。
// 验证码页面有自己更宽的策略，所以这里只在响应没有自带策略时才补上（见 htmlOut）。取上传文件的接口有自己的 sandbox 策略。
var defaultCSP = "default-src 'self'; script-src 'self'; style-src 'self' 'unsafe-inline'; " +
	"img-src 'self' data: " + mediaSources() + "; media-src 'self' " + mediaSources() + "; font-src 'self' data:; connect-src 'self'; " +
	"object-src 'none'; base-uri 'none'; form-action 'self'; frame-ancestors 'none'"

// mediaSources 是策略里网易文件服务器的来源（https://主机，空格隔开）。
func mediaSources() string {
	out := make([]string, 0, len(submissions.MediaHosts))
	for _, h := range submissions.MediaHosts {
		out = append(out, "https://"+h)
	}
	return strings.Join(out, " ")
}

// securityHeaders 给每个响应补上安全相关的默认头。处理函数自己设置过的头不覆盖，
// 这就是"按路由覆盖默认响应头"的方式（见 htmlOut、overrideHeaders）；接口响应的 Cache-Control 例外，一律 no-store——
// 只有取团队图标（GET /api/brand/icon）和取推广宣传图（ownsCache）自己按版本号定，它们写了 Cache-Control 就照它的（只是一张图，
// 没有账目数据；长期缓存的那种是 private，共享缓存不存）。
func securityHeaders(next http.Handler, secure bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hd := &headerDefaults{ResponseWriter: w, secure: secure, isAPI: isAPIPath(r.URL.Path),
			ownCache: ownsCache(r.Method, r.URL.Path)}
		next.ServeHTTP(hd, r)
		if !hd.applied {
			// 处理函数什么都没写：net/http 会自己补一个 200，那样就带不上这些头了。
			hd.WriteHeader(http.StatusOK)
		}
	})
}

// promotionPicturePath 是取推广宣传图的两个接口：素材编辑器的和核对单的。
var promotionPicturePath = regexp.MustCompile(`^/api/promotions/[0-9]+/(materials/[0-9]+|applications)/image$`)

// ownsCache：这个请求的接口自己定缓存。
func ownsCache(method, path string) bool {
	if method != http.MethodGet && method != http.MethodHead {
		return false
	}
	return path == brandIconPath || promotionPicturePath.MatchString(path)
}

// headerDefaults 在响应头发出前补上安全相关的默认头；处理函数已经自己设置过的不覆盖。
type headerDefaults struct {
	http.ResponseWriter
	secure bool // 是否走 HTTPS（决定要不要发 HSTS）
	isAPI  bool
	// ownCache：这个接口自己定缓存（取团队图标、推广宣传图），处理函数写了 Cache-Control 时不改成 no-store。
	ownCache bool
	applied  bool
}

func (w *headerDefaults) apply() {
	if w.applied {
		return
	}
	w.applied = true
	h := w.Header()
	setDefault := func(key, value string) {
		if h.Get(key) == "" {
			h.Set(key, value)
		}
	}
	setDefault("Content-Security-Policy", defaultCSP)
	setDefault("X-Content-Type-Options", "nosniff")
	setDefault("X-Frame-Options", "DENY")
	setDefault("Referrer-Policy", "no-referrer")
	setDefault("Cross-Origin-Opener-Policy", "same-origin")
	setDefault("Cross-Origin-Resource-Policy", "same-origin")
	setDefault("Permissions-Policy", "camera=(), microphone=(), geolocation=(), payment=()")
	setDefault("X-Robots-Tag", "noindex, nofollow")
	if w.secure {
		setDefault("Strict-Transport-Security", "max-age=31536000; includeSubDomains")
	}
	if w.isAPI && !strings.Contains(h.Get("Cache-Control"), "no-store") && !(w.ownCache && h.Get("Cache-Control") != "") {
		// 账目数据：不让浏览器或中间代理缓存。处理函数自己写了带 no-store 的（取上传的文件：private, no-store）照它的。
		h.Set("Cache-Control", "no-store")
	}
}

func (w *headerDefaults) WriteHeader(status int) {
	w.apply()
	w.ResponseWriter.WriteHeader(status)
}

func (w *headerDefaults) Write(b []byte) (int, error) {
	w.apply()
	return w.ResponseWriter.Write(b)
}

// Flush 先补默认头再刷新：否则先刷新的响应会在没有这些头的情况下发出去。
func (w *headerDefaults) Flush() {
	w.apply()
	_ = http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap 让 http.ResponseController 能找到底层的 ResponseWriter（设置读超时等）。
func (w *headerDefaults) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// htmlOut 是接口直接返回的一整页 HTML（例如以后的网易验证码页）。CSP、X-Frame-Options 填了就替换全站默认值，
// 其余安全头照常补上，接口路径下的响应仍然一律不缓存。用法：
//
//	return &htmlOut{ContentType: "text/html; charset=utf-8", CSP: csp, FrameOptions: "SAMEORIGIN", Body: page}, nil
type htmlOut struct {
	ContentType  string `header:"Content-Type"`
	CSP          string `header:"Content-Security-Policy"`
	FrameOptions string `header:"X-Frame-Options"`
	Body         []byte
}

// overrideHeaders 是固定替换某些默认安全头的接口中间件，加到 huma.Operation 的 Middlewares 里：
//
//	o.Middlewares = append(o.Middlewares, overrideHeaders(map[string]string{"X-Frame-Options": "SAMEORIGIN"}))
//
// 每次请求都不同的值（如带脚本哈希的 CSP）用输出结构体里的 header 字段（见 htmlOut）。
func overrideHeaders(headers map[string]string) func(huma.Context, func(huma.Context)) {
	return func(ctx huma.Context, next func(huma.Context)) {
		for k, v := range headers {
			ctx.SetHeader(k, v)
		}
		next(ctx)
	}
}

func isAPIPath(path string) bool {
	return path == "/api" || strings.HasPrefix(path, "/api/")
}

// isUnsafeMethod：GET、HEAD、OPTIONS 以外的方法都可能改数据，要过来源检查和 CSRF 检查。
func isUnsafeMethod(method string) bool {
	switch method {
	case http.MethodGet, http.MethodHead, http.MethodOptions:
		return false
	}
	return true
}

// originAllowed 检查写请求的来源。浏览器发写请求时一定带 Origin；不带的不是浏览器，
// 跨站伪造无从谈起（已登录的请求另外还要过 CSRF 令牌这一关）。
// 设置了对外地址（ARRIS_PUBLIC_ORIGIN）时 Origin 必须与它完全一致；没设置时主机名和端口要与 Host 相同，
// 协议也要对：走 HTTPS（secure，会话 Cookie 带 Secure）时只认 https，否则 http、https 都认。
// 以前没设置对外地址时不看协议，同一主机上明文 http 页面发来的写请求也能过。
func originAllowed(r *http.Request, publicOrigin string, secure bool) bool {
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	if publicOrigin != "" {
		return origin == publicOrigin
	}
	u, err := url.Parse(origin)
	if err != nil || u.Host == "" || u.Host != r.Host {
		return false
	}
	return u.Scheme == "https" || (!secure && u.Scheme == "http")
}

// clientIP 返回来访者的 IP（见 resolveClient）。
func clientIP(r *http.Request, cfg config.Config) string {
	ip, _ := resolveClient(r, cfg)
	return ip
}

// resolveClient 返回来访者的 IP。只有直连方是受信任的反向代理时才采用 X-Forwarded-For，
// 并且从右往左取第一个不属于受信代理的地址——左边的部分是客户端自己能伪造的。
// 链上全是受信代理（来访者本身也在受信网段里）时取最左边那个合法地址。
//
// viaProxyOnly 为真：直连方是受信代理，却没有带来任何不属于受信代理的地址（没带 X-Forwarded-For，
// 或者带的全是受信代理）。这时得到的"来访地址"是代理自己的，所有人都会是同一个地址。
func resolveClient(r *http.Request, cfg config.Config) (ip string, viaProxyOnly bool) {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	remote, err := netip.ParseAddr(host)
	if err != nil {
		return "unknown", false
	}
	// 带接口名（fe80::1%eth0）的地址不会落在任何网段里，去掉再比。
	remote = remote.Unmap().WithZone("")
	if !cfg.IsTrustedProxy(remote) {
		return remote.String(), false
	}
	var hops []string
	for _, value := range r.Header.Values("X-Forwarded-For") {
		hops = append(hops, strings.Split(value, ",")...)
	}
	client := remote
	for i := len(hops) - 1; i >= 0; i-- {
		addr, err := netip.ParseAddr(strings.TrimSpace(hops[i]))
		if err != nil {
			break // 头里混进了不是 IP 的东西：到此为止，不再往左信任
		}
		addr = addr.Unmap().WithZone("")
		if !cfg.IsTrustedProxy(addr) {
			return addr.String(), false
		}
		client = addr
	}
	return client.String(), true
}

// forwardHeaders 是代理转发时会带上的头：带了其中任何一个，就是经过了代理。
var forwardHeaders = []string{"X-Forwarded-For", "X-Forwarded-Proto", "X-Forwarded-Host", "X-Real-Ip", "Forwarded", "Via"}

// directLoopback 报告这个请求是不是本机直接连过来的：直连方是回环地址，并且一个转发头都没带。
func directLoopback(r *http.Request) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	addr, err := netip.ParseAddr(host)
	if err != nil || !addr.Unmap().WithZone("").IsLoopback() {
		return false
	}
	for _, h := range forwardHeaders {
		if r.Header.Get(h) != "" {
			return false
		}
	}
	return true
}

// proxyWarningEvery：同一种告警多久最多记一次。
const proxyWarningEvery = time.Hour

// proxyWarning 是"受信代理转来的请求没有带来访地址"的告警。这时所有人的来访地址都是代理自己的：按来访地址的登录
// 限次变成全站共用（随便谁失败 20 次，所有人 15 分钟登不上），审计和"我的登录"里的地址也全是代理的。
// 第一次遇到马上记一条，之后每小时最多一条（带上这段时间里遇到了几次），不每个请求都刷。
type proxyWarning struct {
	mu    sync.Mutex
	last  time.Time
	count int
}

func (p *proxyWarning) note(log *slog.Logger, proxy string, now time.Time) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.count++
	if !p.last.IsZero() && now.Sub(p.last) < proxyWarningEvery {
		return
	}
	log.Warn("受信代理转来的请求没有带来访地址（X-Forwarded-For）：现在所有人的来访地址都是代理自己的，"+
		"按来访地址的登录限次成了全站共用（任何人失败 20 次，所有人都要等 15 分钟才能登录），审计里的地址也认不出人。"+
		"请在中转/反向代理上设置 X-Forwarded-For（nginx：proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for；"+
		"Caddy 的 reverse_proxy 默认会设）；TCP 隧道（如 frp 的 tcp 类型）带不了这个头，要换成 HTTP 转发或 PROXY protocol。",
		"proxy", proxy, "requests", p.count)
	p.last, p.count = now, 0
}
