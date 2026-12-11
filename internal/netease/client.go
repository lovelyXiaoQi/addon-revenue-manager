package netease

import (
	"bytes"
	"context"
	"crypto/rsa"
	"errors"
	"io"
	"maps"
	"net"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// 默认地址。
const (
	DefaultAPIBase = "https://mc-launcher.webapp.163.com" // 开发者平台接口
	DefaultURSBase = "https://dl.reg.163.com"             // 网易通行证登录服务
	// DefaultUserAgent 冒充桌面版 Chrome（登录页和开发者平台都是给浏览器用的）。版本号应随 Chrome 稳定版更新。
	DefaultUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/143.0.0.0 Safari/537.36"
)

const (
	apiHost = "mc-launcher.webapp.163.com"
	ursHost = "dl.reg.163.com"

	// 开发者平台网页的地址：浏览器从这里跨域调用接口，接口要求带上对应的 Origin、Referer。
	webOrigin  = "https://mcdev.webapp.163.com"
	webReferer = "https://mcdev.webapp.163.com/"
	// 登录框所在的页面（网易把它嵌在开发者平台的登录页里）。
	ursOrigin  = "https://dl.reg.163.com"
	ursReferer = "https://dl.reg.163.com/webzj/v1.0.1/pub/index_dl2.html"

	defaultTimeout = 30 * time.Second
	ursBodyLimit   = 1 << 20
	apiBodyLimit   = 32 << 20 // 订单多的作品，一段时间的订单列表能有几 MB
	// smallBodyLimit：站内消息、审核反馈、新闻的回复都只有几 KB 到几十 KB，超过这么多多半是出了问题。
	smallBodyLimit = 4 << 20
)

// ErrResponseTooLarge 表示网易的回复超过了本包肯读的大小（登录服务 1 MiB，开发者平台接口 32 MiB，其中站内消息、
// 审核反馈、新闻 4 MiB）。
// 它是 *APIError、*LoginError 的底层原因，用 errors.Is 判断。订单接口遇到它时，把时间段拆小重拉就行。
var ErrResponseTooLarge = errors.New("回复太大")

// Client 是网易开发者平台的客户端。它不保存任何账号状态：Cookie 都在调用方传入的 Session 里，
// 所以一个 Client 可以服务多个账号。零值可用（各字段取默认值）。
type Client struct {
	// HTTP 用来发请求。Client 会复制一份再用：去掉 Jar（Cookie 由 Session 管）、不自动跟随重定向。
	HTTP *http.Client
	// APIBase、URSBase 只决定请求实际发往哪里（测试里指向假服务器）；
	// Cookie 总是按网易的真实主机名匹配，和浏览器里一样。
	APIBase   string
	URSBase   string
	UserAgent string
	Now       func() time.Time
	Sleep     func(ctx context.Context, d time.Duration) error
	// FileHTTP 只用来连文件服务器（上传、试取，见 write.go）：nil 时用本包单独的直连 Transport。上传永远直连，不经过 HTTP
	// 上接着的出口（经中转）。测试里换成指向假服务器的。
	FileHTTP *http.Client

	rsaKey *rsa.PublicKey // 加密密码用的公钥；nil 表示网易登录页的公钥（测试换成自己的密钥对）
}

// NewClient 返回使用默认地址、30 秒超时的客户端。
func NewClient() *Client {
	return &Client{
		HTTP:      &http.Client{Timeout: defaultTimeout},
		APIBase:   DefaultAPIBase,
		URSBase:   DefaultURSBase,
		UserAgent: DefaultUserAgent,
		Now:       time.Now,
		Sleep:     sleepContext,
	}
}

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) sleep(ctx context.Context, d time.Duration) error {
	if c.Sleep != nil {
		return c.Sleep(ctx, d)
	}
	return sleepContext(ctx, d)
}

func (c *Client) userAgent() string {
	if c.UserAgent != "" {
		return c.UserAgent
	}
	return DefaultUserAgent
}

func (c *Client) publicKey() (*rsa.PublicKey, error) {
	if c.rsaKey != nil {
		return c.rsaKey, nil
	}
	return ursPublicKey()
}

func sleepContext(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		return ctx.Err()
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (c *Client) httpClient() *http.Client {
	hc := http.Client{Timeout: defaultTimeout}
	if c.HTTP != nil {
		hc = *c.HTTP
	}
	hc.Jar = nil
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &hc
}

// writeHTTPClient 是写作品用的：同 httpClient（同一个出口），但没有总超时——HTTP 上的 Timeout（生产是 30 秒）一到就断，写
// 作品就成了结果不明（r10 M2）；写的超时只由 ctx 给（postJSON 在没有截止时间时按 WriteTimeout 给）。
func (c *Client) writeHTTPClient() *http.Client {
	hc := c.httpClient()
	hc.Timeout = 0
	return hc
}

// route 把网易的真实地址换成实际要发往的地址：登录服务、开发者平台接口分别发往 URSBase、APIBase，
// 其他主机（nextUrls 里的）照原样。cookieURL 是匹配 Cookie 用的地址：真实主机名、真实路径，
// scheme 取实际发出的那个（Secure Cookie 只在 https 下带）。
func (c *Client) route(real *url.URL) (target, cookieURL *url.URL, err error) {
	var base string
	switch canonicalHost(real) {
	case ursHost:
		base = c.URSBase
		if base == "" {
			base = DefaultURSBase
		}
	case apiHost:
		base = c.APIBase
		if base == "" {
			base = DefaultAPIBase
		}
	default:
		return real, real, nil
	}
	b, err := url.Parse(base)
	if err != nil || (b.Scheme != "https" && b.Scheme != "http") || b.Host == "" {
		return nil, nil, errors.New("网易服务地址配置不对")
	}
	t := &url.URL{
		Scheme:   b.Scheme,
		Host:     b.Host,
		Path:     strings.TrimSuffix(b.Path, "/") + real.Path,
		RawPath:  strings.TrimSuffix(b.EscapedPath(), "/") + real.EscapedPath(),
		RawQuery: real.RawQuery,
	}
	ck := *real
	ck.Scheme = b.Scheme
	return t, &ck, nil
}

type response struct {
	status int
	header http.Header
	body   []byte
}

// send 发出一个请求：Cookie 按真实地址从罐里取，响应的 Set-Cookie（不论状态码）收回罐里。
// 网络错误只返回 *url.Error 里面的原因——它的文字带着完整 URL，nextUrl 里有一次性票据。
func (c *Client) send(ctx context.Context, s *Session, method string, real *url.URL, header http.Header, body []byte, limit int64) (*response, error) {
	return c.sendWith(ctx, c.httpClient(), s, method, real, header, body, limit)
}

// sendWith 同 send，用给定的 http.Client 发。
func (c *Client) sendWith(ctx context.Context, hc *http.Client, s *Session, method string, real *url.URL, header http.Header, body []byte, limit int64) (*response, error) {
	target, cookieURL, err := c.route(real)
	if err != nil {
		return nil, err
	}
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target.String(), rd)
	if err != nil {
		return nil, errors.New("请求地址无效")
	}
	maps.Copy(req.Header, header)
	if ck := s.header(cookieURL, c.now()); ck != "" {
		req.Header.Set("Cookie", ck)
	}
	resp, err := hc.Do(req)
	if err != nil {
		return nil, bareError(err)
	}
	defer resp.Body.Close()
	s.store(cookieURL, resp.Header, c.now())
	data, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	if err != nil {
		return nil, bareError(err)
	}
	if int64(len(data)) > limit {
		return nil, ErrResponseTooLarge
	}
	return &response{status: resp.StatusCode, header: resp.Header, body: data}, nil
}

func bareError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	return err
}

// netReason 把网络错误说成一句短话放进错误信息。经中转失败的（*RelayError）带上"经中转连接网易失败"，和直连失败分得开。
func netReason(err error) string {
	var re *RelayError
	if errors.As(err, &re) {
		return "经中转连接网易失败：" + netReason(re.Err)
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "请求已取消"
	case errors.Is(err, context.DeadlineExceeded):
		return "请求超时"
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return "请求超时"
	}
	// 网络错误里带着请求的地址，地址里可能有邮箱（跟随网易给的跳转时）。
	return truncateRunes(RedactEmails(err.Error()), 200)
}

// webHeaders 是开发者平台网页里发起的请求会带的头。
func (c *Client) webHeaders() http.Header {
	h := http.Header{}
	h.Set("Accept", "application/json, text/plain, */*")
	h.Set("Accept-Language", "zh-CN,zh;q=0.9,en-US;q=0.8,en;q=0.7")
	h.Set("Origin", webOrigin)
	h.Set("Referer", webReferer)
	h.Set("User-Agent", c.userAgent())
	return h
}
