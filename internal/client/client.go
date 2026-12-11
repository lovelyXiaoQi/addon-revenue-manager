// Package client 是命令行客户端（cmd/arrisctl）访问平台的那一层：凭个人访问令牌（Authorization: Bearer arris_pat_…）调平台
// 给命令行开放的接口。平台地址只认 https（本机调试的 http://localhost、127.0.0.1、[::1] 除外），不跟随任何跳转；令牌只放在
// 请求头里，不进任何错误信息、日志和输出。只给客户端用：服务端（cmd/arris）不引用它。
package client

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// Client 是一个平台的客户端。零值不可用，用 New。
type Client struct {
	base      *url.URL
	token     string
	http      *http.Client
	UserAgent string
}

// CheckBaseURL 检查平台地址：https，或者本机调试的 http（localhost、127.0.0.1、[::1]）；不带用户名、查询串、片段。
func CheckBaseURL(raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(strings.TrimSpace(raw), "/"))
	if err != nil || u.Host == "" || u.User != nil || u.RawQuery != "" || u.Fragment != "" || u.Opaque != "" {
		return nil, errors.New("平台地址不对（要 https://主机名）")
	}
	switch u.Scheme {
	case "https":
	case "http":
		if h := u.Hostname(); h != "localhost" && h != "127.0.0.1" && h != "::1" {
			return nil, errors.New("平台地址只认 https（本机调试的 http://localhost 除外）")
		}
	default:
		return nil, errors.New("平台地址只认 https")
	}
	return u, nil
}

// New 建一个客户端。hc 为 nil 时用 60 秒超时的默认客户端；不论哪个都不跟随跳转。
func New(baseURL, token string, hc *http.Client) (*Client, error) {
	u, err := CheckBaseURL(baseURL)
	if err != nil {
		return nil, err
	}
	if !strings.HasPrefix(token, "arris_pat_") {
		return nil, errors.New("令牌的写法不对（应以 arris_pat_ 开头）")
	}
	c := http.Client{Timeout: 60 * time.Second}
	if hc != nil {
		c = *hc
	}
	c.Jar = nil
	c.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	return &Client{base: u, token: token, http: &c, UserAgent: "arrisctl"}, nil
}

// BaseURL 是平台地址（不含令牌）。
func (c *Client) BaseURL() string { return c.base.String() }

// APIError 是平台的错误回答（{code, detail, retry_after}）或者没拿到回答。不含请求头、令牌。
type APIError struct {
	Status     int    // HTTP 状态；0：没拿到回答
	Code       string // 平台的错误代号
	Detail     string // 平台的说明
	RetryAfter int    // 429 等要等几秒
}

func (e *APIError) Error() string {
	switch {
	case e.Status == 0:
		return "连不上平台：" + e.Detail
	case e.Code != "":
		return fmt.Sprintf("平台返回 %d %s：%s", e.Status, e.Code, e.Detail)
	}
	return fmt.Sprintf("平台返回 HTTP %d：%s", e.Status, e.Detail)
}

// IsCode：err 是平台回的这个错误代号。
func IsCode(err error, code string) bool {
	var ae *APIError
	return errors.As(err, &ae) && ae.Code == code
}

// do 发一个请求，把回答解进 out（out 为 nil 时不解）。body 是 []byte 时原样发（application/octet-stream），别的按 JSON 发。
func (c *Client) do(ctx context.Context, method, path string, query url.Values, body any, out any) error {
	u := *c.base
	u.Path = strings.TrimRight(c.base.Path, "/") + path
	u.RawQuery = query.Encode()
	var rd io.Reader
	ct := ""
	switch b := body.(type) {
	case nil:
	case []byte:
		rd, ct = bytes.NewReader(b), "application/octet-stream"
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			return err
		}
		rd, ct = bytes.NewReader(raw), "application/json"
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), rd)
	if err != nil {
		return &APIError{Detail: "请求地址不对"}
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	req.Header.Set("Accept", "application/json")
	req.Header.Set("User-Agent", c.UserAgent)
	if ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return &APIError{Detail: netReason(err)}
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return &APIError{Status: resp.StatusCode, Detail: "回答没读完：" + netReason(err)}
	}
	if resp.StatusCode >= 300 && resp.StatusCode <= 399 {
		return &APIError{Status: resp.StatusCode, Detail: "平台回了跳转（不跟随；请检查平台地址）"}
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return c.errorOf(resp, raw)
	}
	if out == nil {
		return nil
	}
	if err := json.Unmarshal(raw, out); err != nil {
		return &APIError{Status: resp.StatusCode, Detail: "回答不是预期的 JSON"}
	}
	return nil
}

// errorOf 是平台的错误回答（{code, detail, retry_after}）。
func (c *Client) errorOf(resp *http.Response, raw []byte) *APIError {
	var e struct {
		Code       string `json:"code"`
		Detail     string `json:"detail"`
		RetryAfter int    `json:"retry_after"`
	}
	_ = json.Unmarshal(raw, &e)
	if e.RetryAfter == 0 {
		e.RetryAfter, _ = strconv.Atoi(resp.Header.Get("Retry-After"))
	}
	if e.Detail == "" {
		e.Detail = http.StatusText(resp.StatusCode)
	}
	// 平台的说明里不该有令牌；万一回显了（比如前面有不规矩的代理），也不让它出现在错误里。
	scrub := func(s string) string { return strings.ReplaceAll(s, c.token, "***") }
	return &APIError{Status: resp.StatusCode, Code: scrub(e.Code), Detail: scrub(e.Detail), RetryAfter: e.RetryAfter}
}

// netReason 是网络错误的一句话（不带地址：地址里没有令牌，但别的人的网络库可能带上请求的细节）。
func netReason(err error) string {
	var ne net.Error
	switch {
	case errors.Is(err, context.Canceled):
		return "已取消"
	case errors.Is(err, context.DeadlineExceeded), errors.As(err, &ne) && ne.Timeout():
		return "超时"
	}
	var ue *url.Error
	if errors.As(err, &ue) {
		err = ue.Err
	}
	return err.Error()
}
