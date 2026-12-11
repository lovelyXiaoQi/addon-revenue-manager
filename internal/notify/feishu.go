package notify

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/brand"
	"arris/internal/egress"
)

// 飞书群机器人（自定义机器人）的 webhook。
//
// 协议以飞书开放平台的《自定义机器人使用指南》为准（https://open.feishu.cn/document/client-docs/bot-v3/add-custom-bot，
// 国际版 Lark 同一页在 https://open.larksuite.com/document/client-docs/bot-v3/add-custom-bot，2026-12-08 核对过）：
//
//   - 地址形如 https://open.feishu.cn/open-apis/bot/v2/hook/<机器人的令牌>，POST 一个 JSON；
//   - 签名校验：以"时间戳 + 换行 + 签名密钥"为 HMAC-SHA256 的密钥、对空消息算签名，再 Base64；时间戳是秒，
//     和飞书服务器的时间相差不能超过 1 小时；时间戳（字符串）和签名放在请求体的 timestamp、sign 字段；
//   - 成功回 {"code": 0, "msg": "success", "data": {}}（另有旧的 StatusCode、StatusMessage，文档说别用）；
//     错误码：19021 签名不对或时间戳超出 1 小时、19022 IP 不在白名单、19024 消息里没有设置的关键词、
//     9499 请求格式不对、11232 限流；
//   - 每个机器人每分钟最多 100 条、每秒 5 条；请求体不能超过 20 KB。
//
// 平台替管理员拿着 webhook 地址（地址本身就是凭据：知道它就能往群里发消息）往外发请求，所以：
//
//   - 地址只能是 https://open.feishu.cn 或 https://open.larksuite.com 下的 /open-apis/bot/v2/hook/<令牌>：不带端口、
//     用户名密码、查询串；保存时检查，发送前再检查一遍；
//   - 连接时再看一眼对方的 IP：解析到内网、本机、链路本地这类地址的一律不连（防 DNS 被篡改后打到内网），NAT64、6to4、
//     Teredo 这类 IPv6 地址里嵌着的 IPv4 也看；不走 HTTP 代理（代理在内网，会被这条挡住）；
//   - 不跟随跳转；有超时；回复最多读 64 KiB；
//   - 地址、令牌、签名密钥不进错误信息、日志和审计：飞书回复里的说明文字（可能把请求的地址回显出来）放进原因之前
//     抹掉令牌和签名密钥。
//
// 消息用富文本（post）：标题以团队名称开头（「名称｜」，没设过名称时是「组件管理平台｜」，internal/brand）——群机器人设了关键词
// 校验时，把关键词设成团队名称就能通过。名称在每次发送前读库里的当前值，改了马上生效。

// feishuHosts 是允许的 webhook 主机：飞书和它的国际版 Lark。
var feishuHosts = map[string]bool{"open.feishu.cn": true, "open.larksuite.com": true}

const (
	feishuHookPath   = "/open-apis/bot/v2/hook/"
	feishuReplyLimit = 64 << 10
	// feishuBodyLimit：飞书要求请求体不超过 20 KB，留点余量。
	feishuBodyLimit = 19 << 10
)

// 渠道输入的长度上限（字节）：飞书的 Webhook 地址、签名密钥。接口层的参数说明引用它们。
const (
	MaxWebhookLen = 512
	MaxSecretLen  = 128
)

var feishuTokenRe = regexp.MustCompile(`^[A-Za-z0-9_-]{8,128}$`)

func errWebhook(reason string) *apperr.Error { return apperr.BadRequest("bad_webhook_url", reason) }

// parseFeishuWebhook 检查管理员填的 webhook 地址，返回规整后的地址和其中的令牌。
func parseFeishuWebhook(raw string) (canonical, token string, err error) {
	s := strings.TrimSpace(raw)
	switch {
	case s == "":
		return "", "", errWebhook("Webhook 地址为空")
	case len(s) > MaxWebhookLen:
		return "", "", errWebhook("Webhook 地址超过 512 个字符")
	}
	u, perr := url.Parse(s)
	if perr != nil || u.Opaque != "" {
		return "", "", errWebhook("Webhook 地址格式不对")
	}
	switch {
	case u.Scheme != "https":
		return "", "", errWebhook("Webhook 地址须为 https")
	case u.User != nil:
		return "", "", errWebhook("Webhook 地址不能含用户名或密码")
	case !feishuHosts[strings.ToLower(u.Hostname())]:
		return "", "", errWebhook("主机须为 open.feishu.cn 或 open.larksuite.com")
	case u.Port() != "":
		return "", "", errWebhook("Webhook 地址不能带端口")
	case u.RawQuery != "" || u.Fragment != "" || u.ForceQuery || strings.ContainsAny(s, "?#"):
		return "", "", errWebhook("Webhook 地址不能带 ? 或 #")
	}
	token, ok := strings.CutPrefix(u.EscapedPath(), feishuHookPath)
	if !ok || !feishuTokenRe.MatchString(token) {
		return "", "", errWebhook("不是群机器人的 Webhook 地址")
	}
	return "https://" + strings.ToLower(u.Hostname()) + feishuHookPath + token, token, nil
}

// checkFeishuSecret 检查签名密钥：飞书给的是一串字母数字，这里只要求 1–128 个可见的 ASCII 字符。
func checkFeishuSecret(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > MaxSecretLen {
		return "", apperr.BadRequest("bad_secret", "签名密钥应为 1–128 个可见 ASCII 字符")
	}
	for _, r := range s {
		if r <= ' ' || r > '~' {
			return "", apperr.BadRequest("bad_secret", "签名密钥应为 1–128 个可见 ASCII 字符")
		}
	}
	return s, nil
}

// maskFeishuWebhook 是给人看的地址：主机和路径照写，令牌只留头尾各 4 个字符（短的各 2 个）——认得出是哪个机器人，
// 拿不到完整的令牌。
func maskFeishuWebhook(canonical string) string {
	u, err := url.Parse(canonical)
	if err != nil {
		return ""
	}
	token := strings.TrimPrefix(u.EscapedPath(), feishuHookPath)
	keep := 4
	if len(token) < 16 {
		keep = 2
	}
	if len(token) <= 2*keep {
		return "https://" + u.Host + feishuHookPath + "…"
	}
	return "https://" + u.Host + feishuHookPath + token[:keep] + "…" + token[len(token)-keep:]
}

// feishuSign 是飞书签名校验要的签名：HMAC-SHA256(密钥 = 时间戳 + "\n" + 签名密钥, 消息为空)，再标准 Base64。
func feishuSign(timestamp int64, secret string) string {
	mac := hmac.New(sha256.New, []byte(strconv.FormatInt(timestamp, 10)+"\n"+secret))
	return base64.StdEncoding.EncodeToString(mac.Sum(nil))
}

// feishuSender 往一个飞书群机器人发消息。
type feishuSender struct {
	token  string // 只用来从错误文字里抹掉它
	secret string
	target string // 实际发往的地址：规整后的 webhook 地址，测试时换成本机的假服务器
	client *http.Client
	now    func() time.Time
	// brand 是团队名称（发送前从库里读的当前值；空串当成没设过，用 brand.DefaultName）：标题的前缀、关键词不对时的说明用它。
	brand string
}

// feishuTitlePrefix 是每条消息标题的开头「名称｜」：群机器人的关键词设成团队名称就能通过关键词校验。
func feishuTitlePrefix(name string) string { return brand.OrDefault(name) + "｜" }

func (f *feishuSender) Supports(audience string) bool { return audience == AudienceGroup }

type feishuNode struct {
	Tag  string `json:"tag"`
	Text string `json:"text"`
	Href string `json:"href,omitempty"`
}

type feishuPost struct {
	Title   string         `json:"title"`
	Content [][]feishuNode `json:"content"`
}

type feishuRequest struct {
	Timestamp string `json:"timestamp,omitempty"`
	Sign      string `json:"sign,omitempty"`
	MsgType   string `json:"msg_type"`
	Content   struct {
		Post map[string]feishuPost `json:"post"`
	} `json:"content"`
}

// body 是发一条消息的请求体：富文本，标题带品牌前缀；每件事一段，然后是 Action（有的话），最后是平台里的链接。
// 太长时从后往前去掉几件事，注明没有列全。
func (f *feishuSender) body(msg Message, timestamp int64) ([]byte, error) {
	lines := msg.Lines
	for {
		req := feishuRequest{MsgType: "post"}
		if f.secret != "" {
			req.Timestamp = strconv.FormatInt(timestamp, 10)
			req.Sign = feishuSign(timestamp, f.secret)
		}
		post := feishuPost{Title: feishuTitlePrefix(f.brand) + msg.Title}
		for _, l := range lines {
			post.Content = append(post.Content, []feishuNode{{Tag: "text", Text: l}})
		}
		if msg.Action != "" {
			post.Content = append(post.Content, []feishuNode{{Tag: "text", Text: msg.Action}})
		}
		if msg.Link != "" {
			post.Content = append(post.Content, []feishuNode{{Tag: "a", Text: "在平台上查看", Href: msg.Link}})
		}
		req.Content.Post = map[string]feishuPost{"zh_cn": post}
		raw, err := json.Marshal(req)
		if err != nil || len(raw) <= feishuBodyLimit || len(lines) <= 1 {
			return raw, err
		}
		keep := len(lines) / 2
		lines = append(append([]string(nil), lines[:keep]...), "……（未列全）")
	}
}

func (f *feishuSender) Send(ctx context.Context, msg Message, audience string) error {
	err := f.send(ctx, msg, audience)
	var se *SendError
	if errors.As(err, &se) {
		se.Reason = scrubSecrets(se.Reason, f.token, f.secret)
	}
	return err
}

func (f *feishuSender) send(ctx context.Context, msg Message, audience string) error {
	if !f.Supports(audience) {
		return &SendError{Code: "unsupported_audience", Reason: "飞书群机器人只能发到群"}
	}
	payload, err := f.body(msg, f.now().Unix())
	if err != nil {
		return &SendError{Code: "bad_request", Reason: "消息编码失败"}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, f.target, bytes.NewReader(payload))
	if err != nil {
		return &SendError{Code: "bad_config", Reason: "Webhook 地址无效"}
	}
	req.Header.Set("Content-Type", "application/json; charset=utf-8")
	resp, err := f.client.Do(req)
	if err != nil {
		return f.networkError(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, feishuReplyLimit+1))
	if err != nil {
		return f.networkError(err)
	}
	if len(data) > feishuReplyLimit {
		return &SendError{Code: "too_large", Reason: "飞书回复超过 64 KiB", Retry: true}
	}
	return classifyFeishu(resp.StatusCode, resp.Header, data, f.brand, f.token, f.secret)
}

// scrubSecrets 把文字里的令牌、签名密钥换成"…"。短于 8 个字符的不管（令牌至少 8 个字符；签名密钥允许很短，
// 短到一两个字符时满篇替换只会把说明弄乱，也藏不住什么）。
func scrubSecrets(text string, secrets ...string) string {
	for _, s := range secrets {
		if len(s) >= 8 {
			text = strings.ReplaceAll(text, s, "…")
		}
	}
	return text
}

// errBlockedAddress：要连的地址是内网、本机这类地址（检查在 internal/egress，和模型服务共用；飞书用它的底线）。
var errBlockedAddress = egress.ErrBlocked

func (f *feishuSender) networkError(err error) *SendError {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		err = ue.Err // url.Error 的文字里带着完整的地址（含令牌）
	}
	var ne net.Error
	switch {
	case errors.Is(err, errBlockedAddress):
		return &SendError{Code: "network", Reason: "飞书主机解析到内网或本机地址，未连接", Retry: true}
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return &SendError{Code: "timeout", Reason: "连接飞书超时", Retry: true}
	case errors.Is(err, context.Canceled):
		return &SendError{Code: "network", Reason: "发送已取消", Retry: true}
	}
	text := scrubSecrets(err.Error(), f.token, f.secret)
	return &SendError{Code: "network", Reason: "连接飞书失败：" + clean(text, 120), Retry: true}
}

// classifyFeishu 按飞书的回复判断发没发成功。HTTP 200 不等于成功：要 code 为 0。飞书给的说明文字（msg）里的 secrets
// （令牌、签名密钥）先抹掉再截断、放进原因：说明文字可能把请求的地址回显出来，原因会进 last_error 和测试的审计。
// name 是这条消息标题里用的团队名称（空串是没设过），关键词不对时说明里写它。
func classifyFeishu(status int, header http.Header, data []byte, name string, secrets ...string) error {
	switch {
	case status >= 300 && status < 400:
		return &SendError{Code: "redirect", Reason: fmt.Sprintf("飞书返回跳转（HTTP %d），未跟随", status)}
	case status == http.StatusTooManyRequests:
		return &SendError{Code: "rate_limited", Reason: "飞书限流（HTTP 429）", Retry: true, After: retryAfter(header)}
	case status >= 500:
		return &SendError{Code: "http_status", Reason: fmt.Sprintf("飞书服务出错（HTTP %d）", status), Retry: true}
	}
	var r struct {
		Code       *int   `json:"code"`
		Msg        string `json:"msg"`
		StatusCode *int   `json:"StatusCode"`
	}
	if err := json.Unmarshal(data, &r); err != nil || (r.Code == nil && r.StatusCode == nil) {
		if status >= 400 {
			return &SendError{Code: "http_status", Reason: fmt.Sprintf("飞书拒绝（HTTP %d）", status)}
		}
		return &SendError{Code: "bad_response", Reason: "飞书回复无法解析", Retry: true}
	}
	code := 0
	if r.Code != nil {
		code = *r.Code
	} else {
		code = *r.StatusCode
	}
	switch code {
	case 0:
		if status >= 200 && status < 300 {
			return nil
		}
		return &SendError{Code: "http_status", Reason: fmt.Sprintf("飞书拒绝（HTTP %d）", status)}
	case 19021:
		return &SendError{Code: "sign_mismatch", Reason: "签名校验未通过（飞书 19021）"}
	case 19022:
		return &SendError{Code: "ip_not_allowed", Reason: "出口 IP 不在白名单（飞书 19022）"}
	case 19024:
		// 关键词只能是标题前缀里的团队名称：别的词不保证每条都有，这一条从结构上看不出来，留着（internal/api 的测试也钉着它）。
		return &SendError{Code: "keyword_mismatch", Reason: "关键词校验未通过（飞书 19024），关键词必须设成「" + brand.OrDefault(name) + "」"}
	case 9499:
		return &SendError{Code: "bad_request", Reason: "请求格式错误（飞书 9499）"}
	case 11232:
		return &SendError{Code: "rate_limited", Reason: "飞书限流（飞书 11232）", Retry: true, After: retryAfter(header)}
	}
	reason := fmt.Sprintf("飞书拒绝（代号 %d）", code)
	if m := clean(scrubSecrets(r.Msg, secrets...), 100); m != "" {
		reason += "：" + m
	}
	return &SendError{Code: "rejected", Reason: reason}
}

// retryAfter 读 Retry-After（秒），没有或看不懂时按 1 分钟；最长 1 小时。
func retryAfter(h http.Header) time.Duration {
	if secs, err := strconv.Atoi(strings.TrimSpace(h.Get("Retry-After"))); err == nil && secs > 0 {
		return min(time.Duration(secs)*time.Second, time.Hour)
	}
	return time.Minute
}

// guardDial 是连接前的检查（net.Dialer.Control）：address 是解析好的"IP:端口"，不是公网地址（egress.PublicAddress：
// 本机、内网、链路本地、组播、未指定、CGNAT、"本网络"，以及 IPv6 里嵌着这些 IPv4 的）就不连。
func guardDial(network, address string, c syscall.RawConn) error {
	return egress.GuardDial(network, address, c)
}

// newFeishuClient 是发飞书用的 HTTP 客户端：不走代理、不跟随跳转、有超时；guard 为真时连接前检查对方的 IP
// （只有发往本机假服务器的测试设置才关掉它）。
func newFeishuClient(timeout time.Duration, guard bool) *http.Client {
	dialer := &net.Dialer{Timeout: min(timeout, 5*time.Second)}
	if guard {
		dialer.Control = guardDial
	}
	transport := &http.Transport{
		Proxy:                 nil,
		DialContext:           dialer.DialContext,
		ForceAttemptHTTP2:     true,
		TLSClientConfig:       &tls.Config{MinVersion: tls.VersionTLS12},
		TLSHandshakeTimeout:   min(timeout, 5*time.Second),
		ResponseHeaderTimeout: timeout,
		MaxIdleConns:          4,
		MaxIdleConnsPerHost:   2,
		IdleConnTimeout:       90 * time.Second,
	}
	return &http.Client{
		Transport:     transport,
		Timeout:       timeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// CheckTestBase 检查"把飞书的请求改发到本机"的测试设置（config 的 ARRIS_FEISHU_TEST_BASE）：只能是本机地址
// （127.0.0.1、::1、localhost）上的 http(s)://主机:端口，不带路径。返回规整后的样子。
func CheckTestBase(raw string) (string, error) {
	s := strings.TrimRight(strings.TrimSpace(raw), "/")
	u, err := url.Parse(s)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.User != nil || u.Path != "" || u.RawQuery != "" ||
		u.Fragment != "" || !utf8.ValidString(s) {
		return "", errors.New("只能是 http://127.0.0.1:端口 这样的本机地址")
	}
	host := u.Hostname()
	if host != "localhost" {
		ip, err := netip.ParseAddr(host)
		if err != nil || !ip.Unmap().IsLoopback() {
			return "", errors.New("只能是本机地址（127.0.0.1、::1 或 localhost）")
		}
	}
	return u.Scheme + "://" + u.Host, nil
}
