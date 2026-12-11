package qqbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// 默认地址。官方“变更记录”2026-08-10：所有接口调用域名统一为 api.bot.qq.com。
// 旧域名官方没说何时停用（官方 Node.js SDK 还在用），只留给探测工具对照。
const (
	DefaultAPIBase  = "https://api.bot.qq.com"
	DefaultTokenURL = "https://api.bot.qq.com/app/getAppAccessToken"
	LegacyAPIBase   = "https://api.sgroup.qq.com"
	LegacyTokenURL  = "https://bots.qq.com/app/getAppAccessToken"
)

const (
	defaultTimeout = 15 * time.Second
	bodyLimit      = 1 << 20
	// 官方“获取访问凭证”：有效期内重复获取返回同一个值；到期前 60 秒内获取会拿到新值，旧值在这 60 秒内仍可用。
	// 提前 30 秒换，正好落在这个窗口里。
	tokenRenewMargin = 30 * time.Second
)

// Client 是 QQ 机器人开放接口的客户端。可以在多个 goroutine 里同时用。用 New 创建。
type Client struct {
	HTTP     *http.Client
	APIBase  string // 测试里指向假服务器
	TokenURL string
	Now      func() time.Time

	appID  string
	secret string

	mu      sync.Mutex // 管 token、renewAt；换凭证时一直持有，同一时刻只有一个请求在换
	token   string
	renewAt time.Time
}

// New 返回用默认地址、15 秒超时的客户端。
func New(appID, secret string) *Client {
	return &Client{
		HTTP: &http.Client{Timeout: defaultTimeout}, APIBase: DefaultAPIBase, TokenURL: DefaultTokenURL, Now: time.Now,
		appID: appID, secret: secret,
	}
}

// AppID 返回机器人的 AppID。
func (c *Client) AppID() string { return c.appID }

// String、GoString、LogValue 只显示 AppID：结构体里有 AppSecret 和调用凭证。
func (c *Client) String() string       { return "qqbot.Client{AppID: " + c.appID + "}" }
func (c *Client) GoString() string     { return c.String() }
func (c *Client) LogValue() slog.Value { return slog.GroupValue(slog.String("app_id", c.appID)) }

func (c *Client) now() time.Time {
	if c.Now != nil {
		return c.Now()
	}
	return time.Now()
}

func (c *Client) httpClient() *http.Client {
	if c.HTTP != nil {
		return c.HTTP
	}
	return &http.Client{Timeout: defaultTimeout}
}

func orDefault(s, def string) string {
	if s == "" {
		return def
	}
	return s
}

// TokenInfo 是一次换凭证的结果（不含凭证本身）。
type TokenInfo struct {
	TTL          time.Duration // 腾讯给的有效期
	TTLAsString  bool          // expires_in 是字符串（官方示例的写法）而不是数字（官方表格的写法）
	TokenLength  int
	RenewAtDelay time.Duration // 多久之后换新
}

// RenewToken 不看缓存，立刻换一个调用凭证并缓存。平时不用调（发消息时会自己换），用来检查凭据。
func (c *Client) RenewToken(ctx context.Context) (TokenInfo, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.renewLocked(ctx)
}

// accessToken 返回可用的调用凭证：缓存里的还没到换新的时候就用它。
func (c *Client) accessToken(ctx context.Context) (string, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token != "" && c.now().Before(c.renewAt) {
		return c.token, nil
	}
	if _, err := c.renewLocked(ctx); err != nil {
		return "", err
	}
	return c.token, nil
}

// dropToken 在接口说凭证失效时扔掉缓存（只扔这一个：别的请求可能已经换了新的）。
func (c *Client) dropToken(tok string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.token == tok {
		c.token, c.renewAt = "", time.Time{}
	}
}

func (c *Client) renewLocked(ctx context.Context) (TokenInfo, error) {
	if c.appID == "" || c.secret == "" {
		return TokenInfo{}, &APIError{Kind: KindAuth, Message: "没有配置 AppID 或 AppSecret"}
	}
	body, _ := json.Marshal(map[string]string{"appId": c.appID, "clientSecret": c.secret})
	resp, err := c.send(ctx, http.MethodPost, orDefault(c.TokenURL, DefaultTokenURL), "", body)
	if err != nil {
		return TokenInfo{}, c.netError("换调用凭证", err, c.token)
	}
	var r struct {
		AccessToken string          `json:"access_token"`
		ExpiresIn   json.RawMessage `json:"expires_in"`
	}
	if apiErr := c.replyError(resp, c.token); apiErr != nil {
		return TokenInfo{}, apiErr
	}
	if json.Unmarshal(resp.body, &r) != nil || r.AccessToken == "" {
		return TokenInfo{}, &APIError{HTTPStatus: resp.status, Kind: KindOther, Message: "换调用凭证的回复里没有 access_token"}
	}
	secs, asString, ok := intValue(r.ExpiresIn)
	if !ok || secs <= 0 {
		return TokenInfo{}, &APIError{HTTPStatus: resp.status, Kind: KindOther, Message: "换调用凭证的回复里 expires_in 不对"}
	}
	ttl := time.Duration(secs) * time.Second
	delay := ttl - min(tokenRenewMargin, ttl/2)
	c.token, c.renewAt = r.AccessToken, c.now().Add(delay)
	return TokenInfo{TTL: ttl, TTLAsString: asString, TokenLength: len(r.AccessToken), RenewAtDelay: delay}, nil
}

type gateKey struct{}

// WithGate 给 ctx 挂一个检查点：用这个 ctx 调开放接口（发消息、取网关等）时，在取得调用凭证之后、请求发出之前调用
// gate；它返回错误就不发这次请求，原样返回这个错误。续期凭证要花时间（几百毫秒到超时），调用方在这段时间里可能已经
// 决定不该再发（比如机器人被封禁），这里是请求出门之前的最后一个检查点。gate 在调用方的 goroutine 里同步执行。
func WithGate(ctx context.Context, gate func() error) context.Context {
	return context.WithValue(ctx, gateKey{}, gate)
}

// call 调一个开放接口：带上调用凭证，失败时返回 *APIError；out 不为 nil 时把回复解进去。
func (c *Client) call(ctx context.Context, method, path string, in, out any) error {
	tok, err := c.accessToken(ctx)
	if err != nil {
		return err
	}
	if gate, _ := ctx.Value(gateKey{}).(func() error); gate != nil {
		if err := gate(); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return c.netError("调用 QQ 开放平台接口", err, tok) // 取凭证的时候 ctx 已经取消了：不发
	}
	var body []byte
	if in != nil {
		if body, err = json.Marshal(in); err != nil {
			return &APIError{Kind: KindOther, Message: "请求内容无法编码"}
		}
	}
	resp, err := c.send(ctx, method, strings.TrimSuffix(orDefault(c.APIBase, DefaultAPIBase), "/")+path, "QQBot "+tok, body)
	if err != nil {
		return c.netError("调用 QQ 开放平台接口", err, tok)
	}
	if apiErr := c.replyError(resp, tok); apiErr != nil {
		if apiErr.Kind == KindAuth {
			c.dropToken(tok)
		}
		return apiErr
	}
	if out != nil && json.Unmarshal(resp.body, out) != nil {
		return &APIError{HTTPStatus: resp.status, Kind: KindOther, Message: "QQ 开放平台的回复格式不对", Shape: replyShape(resp.body)}
	}
	return nil
}

type response struct {
	status int
	header http.Header
	body   []byte
}

func (c *Client) send(ctx context.Context, method, target, auth string, body []byte) (*response, error) {
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, target, rd)
	if err != nil {
		return nil, errors.New("接口地址配置不对")
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if auth != "" {
		req.Header.Set("Authorization", auth)
	}
	resp, err := noRedirect(c.httpClient()).Do(req)
	if err != nil {
		return nil, bareError(err)
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, bodyLimit+1))
	if err != nil {
		return nil, bareError(err)
	}
	if len(data) > bodyLimit {
		return nil, errors.New("回复太大")
	}
	return &response{status: resp.StatusCode, header: resp.Header, body: data}, nil
}

// noRedirect 返回一个不跟随重定向的副本：换凭证的请求体里有 AppSecret，发消息的目的地必须是自己定的那个群，
// 307/308 会带着原来的正文再 POST 一次，所以这几类请求一律不跟；3xx 当失败（KindRedirect）。WebSocket 拨号也用它。
func noRedirect(hc *http.Client) *http.Client {
	cp := *hc
	cp.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &cp
}

// replyError 判断一个回复是不是失败。官方“API 调用指南”：失败的回复体是 {"err_code","message","trace_id"}，
// 换凭证的接口是 {"code","message"}，而且 HTTP 状态码可能是 200；201、202 是“异步成功”但带错误体。
// 所以不管状态码，先看错误码（err_code 优先，没有时看 code），没有错误码再看状态码。
// tok 是这次请求用的调用凭证（要从文字里抹掉；调用方可能持着 c.mu，这里不能再锁）。
func (c *Client) replyError(r *response, tok string) *APIError {
	if r.status >= 300 && r.status <= 399 {
		return &APIError{HTTPStatus: r.status, Kind: KindRedirect, Message: "接口回了重定向，没有跟随"}
	}
	var b struct {
		ErrCode json.RawMessage `json:"err_code"`
		Code    json.RawMessage `json:"code"`
		Message json.RawMessage `json:"message"`
		TraceID json.RawMessage `json:"trace_id"`
	}
	isObject := len(bytes.TrimSpace(r.body)) > 0 && bytes.TrimSpace(r.body)[0] == '{' && json.Unmarshal(r.body, &b) == nil
	code, _, _ := intValue(b.ErrCode)
	if code == 0 {
		code, _, _ = intValue(b.Code)
	}
	ok2xx := r.status >= 200 && r.status <= 299
	if code == 0 && ok2xx {
		if r.status != http.StatusNoContent && !isObject {
			return &APIError{HTTPStatus: r.status, Kind: KindOther, Message: "QQ 开放平台的回复不是 JSON 对象", Shape: replyShape(r.body)}
		}
		return nil
	}
	e := &APIError{HTTPStatus: r.status, Code: code, Kind: kindOf(code, r.status), peer: true}
	e.TraceID = safeText(stringValue(b.TraceID), 64)
	if e.TraceID == "" {
		e.TraceID = safeText(r.header.Get("X-Tps-trace-ID"), 64)
	}
	e.Message = c.scrub(safeText(stringValue(b.Message), 200), tok)
	return e
}

// netError 把网络错误说成一句话：不带地址，抹掉 AppSecret 和调用凭证 tok。
func (c *Client) netError(what string, err error, tok string) *APIError {
	reason := ""
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled):
		reason = "已取消"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		reason = "超时"
	default:
		reason = c.scrub(safeText(err.Error(), 200), tok)
	}
	return &APIError{Kind: KindNetwork, Message: what + "失败：" + reason, err: err}
}

// scrub 把文字里的 AppSecret 和调用凭证 tok 换成 ***。
func (c *Client) scrub(s, tok string) string {
	for _, v := range []string{c.secret, tok} {
		if len(v) >= 4 {
			s = strings.ReplaceAll(s, v, "***")
		}
	}
	return s
}

// bareError 去掉 *url.Error 的外壳：它的文字带着完整的请求地址。
func bareError(err error) error {
	var ue *url.Error
	if errors.As(err, &ue) && ue.Err != nil {
		return ue.Err
	}
	return err
}

// intValue 解一个整数：数字或者数字组成的字符串（asString 为真）。
func intValue(raw json.RawMessage) (n int64, asString, ok bool) {
	raw = bytes.TrimSpace(raw)
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false, false
	}
	if raw[0] == '"' {
		var s string
		if json.Unmarshal(raw, &s) != nil {
			return 0, true, false
		}
		v, err := strconv.ParseInt(strings.TrimSpace(s), 10, 64)
		return v, true, err == nil
	}
	v, err := strconv.ParseInt(string(raw), 10, 64)
	return v, false, err == nil
}

func stringValue(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	return s
}

// safeText 去掉控制字符、截到 n 个字。
func safeText(s string, n int) string {
	s = strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == utf8.RuneError {
			return -1
		}
		return r
	}, s)
	if utf8.RuneCountInString(s) > n {
		s = string([]rune(s)[:n]) + "…"
	}
	return s
}
