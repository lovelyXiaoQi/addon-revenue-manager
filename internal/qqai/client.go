package qqai

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/netip"
	"strconv"
	"strings"
	"time"

	"arris/internal/egress"
)

// 结果代号（测试连接的 code、运行状态的 code、最近一次失败）。都是本地的固定说法，不带上游的原文。
const (
	CodeOK                 = "ok"
	CodeBadConfig          = "bad_config"            // 配置的地址在调用时不合规则（不该发生：保存时检查过）
	CodeBlockedAddress     = "blocked_address"       // 域名解析到了内网、本机这类地址，没有连
	CodeRedirect           = "redirect"              // 上游要求跳转，没有跟随
	CodeDNS                = "dns"                   // 解析不了域名
	CodeTLS                = "tls"                   // 证书或握手不对
	CodeUnreachable        = "unreachable"           // 连不上、连接断了
	CodeTimeout            = "timeout"               // 超时
	CodeAuth               = "auth"                  // 401：密钥不对
	CodeForbidden          = "forbidden"             // 403：无权
	CodeBilling            = "billing"               // 402，或已知的欠费代号
	CodeModelNotFound      = "model_not_found"       // 已知的"模型不存在"代号
	CodeEndpointOrModel    = "endpoint_or_model"     // 404：路径或模型不对（分不清）
	CodeRateLimited        = "rate_limited"          // 429，已知是限频
	CodeQuotaOrRateUnknown = "quota_or_rate_unknown" // 429，分不清是额度还是限频
	CodeOverloaded         = "overloaded"            // 503，或已知的过载代号
	CodeUnsupported        = "unsupported"           // 400、413、422：请求的写法这个服务不支持；或者回了流式（SSE）
	CodeUpstreamError      = "upstream_error"        // 别的 4xx、5xx
	CodeBadResponse        = "bad_response"          // 回复看不懂：不是 JSON、太大、压缩了、不是一个 choice、带 error，或者正文不合规则
	CodeTruncated          = "truncated"             // 模型没说完（finish_reason 是 length）
	CodeInvalidIntent      = "invalid_intent"        // 测试连接：结构合规则，但不是预期的那条指令
	CodeKeyUnreadable      = "key_unreadable"        // 测试连接：库里的密钥解不开
	CodeLocalLimit         = "local_limit"           // 运行时：同时在途的调用占满了，没有调用
	codeCanceled           = "canceled"              // 调用方取消了（服务退出）：不算失败
)

// aiPolicy 是模型服务的地址检查：internal/egress 的底线（本机、内网、链路本地、CGNAT、组播、嵌着这些 IPv4 的 IPv6……），
// 再挡文档、基准测试、保留、IETF 协议分配这几段——公网的模型服务不会在这些地址上。
var aiPolicy = egress.Policy{Extra: []netip.Prefix{
	netip.MustParsePrefix("192.0.2.0/24"),    // 文档（TEST-NET-1）
	netip.MustParsePrefix("198.51.100.0/24"), // 文档（TEST-NET-2）
	netip.MustParsePrefix("203.0.113.0/24"),  // 文档（TEST-NET-3）
	netip.MustParsePrefix("198.18.0.0/15"),   // 基准测试
	netip.MustParsePrefix("192.88.99.0/24"),  // 6to4 中继（已废弃）
	netip.MustParsePrefix("240.0.0.0/4"),     // 保留（含 255.255.255.255）
	netip.MustParsePrefix("2001::/23"),       // IETF 协议分配（含 Teredo、ORCHID、基准测试）
	netip.MustParsePrefix("2001:db8::/32"),   // 文档
	netip.MustParsePrefix("3fff::/20"),       // 文档
	netip.MustParsePrefix("100::/64"),        // 丢弃
	netip.MustParsePrefix("5f00::/16"),       // SRv6
}}

// outcome 是一次调用的结果。
type outcome struct {
	code       string        // CodeOK：拿到了一个 choice（正文合不合规则另看 finish、content）
	status     int           // 上游的 HTTP 状态码；0 = 没拿到
	retryAfter time.Duration // 429 的冷却
	finish     string        // choice 的 finish_reason
	content    string        // choice 的正文（不超过 maxContentBytes；超了为空、tooLong 为真）
	tooLong    bool
	toolCalls  bool // choice 带了工具调用、函数调用或拒答
	elapsed    time.Duration
}

// failed：没拿到 choice。
func (o outcome) failed() bool { return o.code != CodeOK }

// errDNS：解析不了域名（自己的解析出了错，或者一个地址都没有）。
var errDNS = errors.New("解析不了域名")

// resolve 解析域名。
func (s *Service) resolve(ctx context.Context, host string) ([]netip.Addr, error) {
	if s.Resolve != nil {
		return s.Resolve(ctx, host)
	}
	return net.DefaultResolver.LookupNetIP(ctx, "ip", host)
}

// dialIP 拨一个检查过的地址：套接字要连的地址在 Control 里再查一遍。
func (s *Service) dialIP(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
	if s.Dial != nil {
		return s.Dial(ctx, addr)
	}
	d := &net.Dialer{Control: aiPolicy.Control}
	return d.DialContext(ctx, "tcp", addr.String())
}

// dialContext 是 Transport 的拨号：自己解析域名，全部地址都是公网地址才连（有一个不是就整体拒绝，防 DNS 重绑定时混着内网
// 地址），按顺序直接拨这些 IP（不交给默认拨号器再解析一次）。TLS 的服务器名仍是原来的域名（Transport 按请求的地址设）。
func (s *Service) dialContext(ctx context.Context, _, address string) (net.Conn, error) {
	host, portText, err := net.SplitHostPort(address)
	if err != nil {
		return nil, egress.ErrBlocked
	}
	port, err := strconv.ParseUint(portText, 10, 16)
	if err != nil || port != 443 {
		return nil, egress.ErrBlocked
	}
	ips, err := s.resolve(ctx, host)
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, errDNS
	}
	if len(ips) == 0 {
		return nil, errDNS
	}
	for _, ip := range ips {
		if !aiPolicy.Allowed(ip) {
			return nil, egress.ErrBlocked
		}
	}
	var last error
	for _, ip := range ips {
		conn, err := s.dialIP(ctx, netip.AddrPortFrom(ip.Unmap(), uint16(port)))
		if err == nil {
			return conn, nil
		}
		last = err
		if ctx.Err() != nil {
			break
		}
	}
	return nil, last
}

// client 是这份模型配置用的 HTTP 客户端：同一份配置复用连接；配置换代时换一个新的，旧的空闲连接关掉。
// 不走代理、不跟随跳转、没有 Cookie、不要压缩（DisableCompression：回复按原样读，限读才算数），TLS 至少 1.2、验证证书。
func (s *Service) client(key string) *http.Client {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.transport == nil || s.trKey != key {
		if s.transport != nil {
			s.transport.CloseIdleConnections()
		}
		s.transport = &http.Transport{
			Proxy:                  nil,
			DialContext:            s.dialContext,
			TLSClientConfig:        &tls.Config{MinVersion: tls.VersionTLS12, RootCAs: s.RootCAs},
			ForceAttemptHTTP2:      true,
			DisableCompression:     true,
			TLSHandshakeTimeout:    time.Duration(MaxTimeout) * time.Second,
			ResponseHeaderTimeout:  time.Duration(MaxTimeout) * time.Second,
			MaxResponseHeaderBytes: 16 << 10,
			MaxIdleConns:           4,
			MaxIdleConnsPerHost:    MaxInFlight,
			IdleConnTimeout:        90 * time.Second,
		}
		s.trKey = key
	}
	return &http.Client{
		Transport:     s.transport,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

// dropTransport 关掉旧配置的空闲连接（保存了新的模型配置之后）。
func (s *Service) dropTransport() {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.transport != nil {
		s.transport.CloseIdleConnections()
		s.transport, s.trKey = nil, ""
	}
}

// call 把请求体 POST 到 base + /chat/completions，最多一次（不重试），按回复给出 outcome。超时取 timeout 和 ctx 剩余时间里
// 小的。错误只变成代号，不带任何上游的文字。
func (s *Service) call(ctx context.Context, r *record, apiKey string, body []byte) outcome {
	start := time.Now()
	o := s.do(ctx, r, apiKey, body)
	o.elapsed = time.Since(start)
	return o
}

func (s *Service) do(ctx context.Context, r *record, apiKey string, body []byte) outcome {
	if _, err := CanonicalBaseURL(r.base); err != nil {
		return outcome{code: CodeBadConfig}
	}
	ctx, cancel := context.WithTimeout(ctx, time.Duration(r.timeout)*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, r.base+"/chat/completions", bytes.NewReader(body))
	if err != nil {
		return outcome{code: CodeBadConfig}
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+apiKey)
	resp, err := s.client(strconv.FormatInt(r.profile, 10) + " " + r.base).Do(req)
	if err != nil {
		return outcome{code: netCode(ctx, err)}
	}
	defer resp.Body.Close()
	o := outcome{status: resp.StatusCode}
	if resp.StatusCode >= 300 && resp.StatusCode < 400 {
		o.code = CodeRedirect
		return o
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxReplyBytes+1))
	if expired(ctx) {
		// 自己的时限已经过了：收到的只能是半截，或者是取消触发的（对端在连接被取消后写出的空包体 200），一律算超时，不看包体
		// 和状态码（状态码照记）。
		o.code = CodeTimeout
		return o
	}
	if err != nil {
		o.code = netCode(ctx, err)
		return o
	}
	if len(data) > maxReplyBytes {
		o.code = CodeBadResponse
		return o
	}
	if resp.StatusCode != http.StatusOK {
		o.code = statusCode(resp.StatusCode, vendorOf(r.base), data)
		if resp.StatusCode == http.StatusTooManyRequests {
			o.retryAfter = retryAfter(resp.Header, s.Now())
		}
		return o
	}
	if enc := strings.TrimSpace(resp.Header.Get("Content-Encoding")); enc != "" && !strings.EqualFold(enc, "identity") {
		o.code = CodeBadResponse
		return o
	}
	if ct := strings.ToLower(resp.Header.Get("Content-Type")); strings.HasPrefix(ct, "text/event-stream") ||
		bytes.HasPrefix(bytes.TrimSpace(data), []byte("data:")) {
		o.code = CodeUnsupported // 强制流式的服务（或型号）
		return o
	}
	return envelope(o, data)
}

// envelope 读 OpenAI 兼容的补全回复：一个 JSON 对象，没有 error，choices 恰好一个、带 message。message 里只取 content
// （字符串）；思考内容（reasoning_content 之类）、usage 和别的元数据一概不看。工具调用、函数调用、拒答记下来（正文不算数）。
func envelope(o outcome, data []byte) outcome {
	var env struct {
		Choices []struct {
			FinishReason *string `json:"finish_reason"`
			Message      *struct {
				Role         string          `json:"role"`
				Content      *string         `json:"content"`
				ToolCalls    json.RawMessage `json:"tool_calls"`
				FunctionCall json.RawMessage `json:"function_call"`
				Refusal      json.RawMessage `json:"refusal"`
			} `json:"message"`
		} `json:"choices"`
		Error json.RawMessage `json:"error"`
	}
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || trimmed[0] != '{' || json.Unmarshal(trimmed, &env) != nil || present(env.Error) || len(env.Choices) != 1 ||
		env.Choices[0].Message == nil {
		o.code = CodeBadResponse
		return o
	}
	c := env.Choices[0]
	o.code = CodeOK
	if c.FinishReason != nil {
		o.finish = *c.FinishReason
	}
	m := c.Message
	if (m.Role != "" && m.Role != "assistant") || present(m.ToolCalls) || present(m.FunctionCall) || present(m.Refusal) {
		o.toolCalls = true
	}
	if m.Content != nil {
		if len(*m.Content) > maxContentBytes {
			o.tooLong = true
		} else {
			o.content = *m.Content
		}
	}
	return o
}

// present：JSON 值不是缺的、null、空数组、空字符串、空对象。
func present(raw json.RawMessage) bool {
	switch strings.TrimSpace(string(raw)) {
	case "", "null", "[]", `""`, "{}":
		return false
	}
	return true
}

// expired：这次调用自己的时限已经过了——ctx 因时限取消了，或者已经到了 ctx 的截止时刻、取消还没传过来。
func expired(ctx context.Context) bool {
	if errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return true
	}
	d, ok := ctx.Deadline()
	return ok && !time.Now().Before(d)
}

// netCode 把连接、读回复时的错误变成代号（错误本身带着完整的地址，不往外给）。
func netCode(ctx context.Context, err error) string {
	var dnsErr *net.DNSError
	var certErr *tls.CertificateVerificationError
	var hostErr x509.HostnameError
	var authErr x509.UnknownAuthorityError
	var invalidErr x509.CertificateInvalidError
	var recordErr tls.RecordHeaderError
	var alertErr tls.AlertError
	var ne net.Error
	switch {
	case errors.Is(err, egress.ErrBlocked):
		return CodeBlockedAddress
	case errors.Is(err, errDNS), errors.As(err, &dnsErr):
		return CodeDNS
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return CodeTimeout
	case errors.Is(err, context.Canceled):
		if ctx.Err() == context.DeadlineExceeded {
			return CodeTimeout
		}
		return codeCanceled
	case errors.As(err, &certErr), errors.As(err, &hostErr), errors.As(err, &authErr), errors.As(err, &invalidErr),
		errors.As(err, &recordErr), errors.As(err, &alertErr):
		return CodeTLS
	}
	return CodeUnreachable
}

// vendor 是按基础地址的主机认出来的服务；只有认出来了，才按它已知的业务码细分错误（别家的同一个码可能是别的意思）。
type vendor int

const (
	vendorOther vendor = iota
	vendorDeepSeek
	vendorZhipu
	vendorMoonshot
	vendorSiliconFlow
	vendorAliyun
	vendorOpenAI
)

func vendorOf(base string) vendor {
	host := strings.TrimPrefix(base, "https://")
	if i := strings.IndexByte(host, '/'); i >= 0 {
		host = host[:i]
	}
	switch {
	case host == "api.deepseek.com":
		return vendorDeepSeek
	case host == "open.bigmodel.cn":
		return vendorZhipu
	case host == "api.moonshot.cn" || host == "api.moonshot.ai":
		return vendorMoonshot
	case host == "api.siliconflow.cn" || host == "api.siliconflow.com":
		return vendorSiliconFlow
	case strings.HasSuffix(host, ".aliyuncs.com"):
		return vendorAliyun
	case host == "api.openai.com":
		return vendorOpenAI
	}
	return vendorOther
}

// errorCodes 从错误回复里取业务码和类型（只拿来和已知的值比对，不往外给）：OpenAI 式的 {"error": {"code", "type"}}，
// 硅基流动的顶层 {"code"}。码可能是数字也可能是字符串。
func errorCodes(data []byte) (code, typ string) {
	var v struct {
		Error json.RawMessage `json:"error"`
		Code  json.RawMessage `json:"code"`
	}
	if json.Unmarshal(data, &v) != nil {
		return "", ""
	}
	var inner struct {
		Code json.RawMessage `json:"code"`
		Type string          `json:"type"`
	}
	if len(v.Error) > 0 && json.Unmarshal(v.Error, &inner) == nil {
		return scalar(inner.Code), inner.Type
	}
	return scalar(v.Code), ""
}

func scalar(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var n json.Number
	if json.Unmarshal(raw, &n) == nil {
		return n.String()
	}
	return ""
}

// statusCode 把上游的 HTTP 状态（和认出来的服务的已知业务码）变成代号。纯 HTTP 429 不能断言是欠费还是限频。
func statusCode(status int, v vendor, data []byte) string {
	code, typ := errorCodes(data)
	switch v {
	case vendorZhipu:
		switch code {
		case "1113":
			return CodeBilling
		case "1302":
			if status == http.StatusTooManyRequests {
				return CodeRateLimited
			}
		case "1305":
			if status == http.StatusTooManyRequests {
				return CodeOverloaded
			}
		case "1211":
			return CodeModelNotFound
		}
	case vendorMoonshot:
		switch typ {
		case "exceeded_current_quota_error":
			return CodeBilling
		case "rate_limit_reached_error":
			return CodeRateLimited
		case "engine_overloaded_error":
			return CodeOverloaded
		}
	case vendorAliyun:
		switch code {
		case "Arrearage":
			return CodeBilling
		case "Throttling.ServiceOverloaded":
			return CodeOverloaded
		}
	case vendorSiliconFlow:
		if code == "20012" {
			return CodeModelNotFound
		}
	case vendorOpenAI:
		switch code {
		case "insufficient_quota":
			return CodeBilling
		case "rate_limit_exceeded":
			return CodeRateLimited
		case "model_not_found":
			return CodeModelNotFound
		}
	case vendorDeepSeek:
		if status == http.StatusTooManyRequests {
			return CodeRateLimited // DeepSeek 的 429 只有"请求速率达到上限"一种
		}
	}
	switch {
	case status == http.StatusUnauthorized:
		return CodeAuth
	case status == http.StatusPaymentRequired:
		return CodeBilling
	case status == http.StatusForbidden:
		return CodeForbidden
	case status == http.StatusNotFound:
		return CodeEndpointOrModel
	case status == http.StatusTooManyRequests:
		return CodeQuotaOrRateUnknown
	case status == http.StatusBadRequest, status == http.StatusRequestEntityTooLarge, status == http.StatusUnprocessableEntity:
		return CodeUnsupported
	case status == http.StatusServiceUnavailable:
		return CodeOverloaded
	case status >= 200 && status < 300: // 200 以外的 2xx：不是一个补全
		return CodeBadResponse
	}
	return CodeUpstreamError
}

// retryAfter 读 Retry-After：秒数或 HTTP 日期；限制在 minCooldown–maxCooldown，没有或看不懂时 defaultCooldown。
func retryAfter(h http.Header, now time.Time) time.Duration {
	v := strings.TrimSpace(h.Get("Retry-After"))
	d := defaultCooldown
	if secs, err := strconv.ParseInt(v, 10, 64); err == nil && secs >= 0 {
		d = time.Duration(min(secs, int64(maxCooldown/time.Second))) * time.Second
	} else if t, err := http.ParseTime(v); err == nil {
		d = t.Sub(now)
	}
	return min(max(d, minCooldown), maxCooldown)
}
