package qqbot

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

const (
	testAppID  = "102000001"
	testSecret = "APP-SECRET-0123456789"
)

// fakeQQ 是假的 QQ 开放平台：换凭证按顺序发 TOKEN-SECRET-1、2……，其余接口按 reply 回答。
type fakeQQ struct {
	mu         sync.Mutex
	tokenN     int
	tokenReply string // 不为空时换凭证原样回它（HTTP 200）
	expiresIn  string // expires_in 的 JSON 写法
	auths      []string
	paths      []string
	bodies     []string
	status     int
	reply      string
	header     http.Header
}

func (f *fakeQQ) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.URL.Path == "/app/getAppAccessToken" {
		var in map[string]string
		if r.Method != http.MethodPost || json.Unmarshal(body, &in) != nil || in["appId"] != testAppID || in["clientSecret"] != testSecret {
			io.WriteString(w, `{"code":100016,"message":"invalid appid or secret"}`)
			return
		}
		if f.tokenReply != "" {
			io.WriteString(w, f.tokenReply)
			return
		}
		f.tokenN++
		exp := f.expiresIn
		if exp == "" {
			exp = `"7200"`
		}
		fmt.Fprintf(w, `{"access_token":"TOKEN-SECRET-%d","expires_in":%s}`, f.tokenN, exp)
		return
	}
	f.auths = append(f.auths, r.Header.Get("Authorization"))
	f.paths = append(f.paths, r.Method+" "+r.URL.Path)
	f.bodies = append(f.bodies, string(body))
	for k, v := range f.header {
		w.Header()[k] = v
	}
	if f.status != 0 {
		w.WriteHeader(f.status)
	}
	io.WriteString(w, f.reply)
}

func (f *fakeQQ) answer(status int, reply string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.reply = status, reply
}

// set 在锁里改假服务器的设置（处理请求的 goroutine 也在读它们）。
func (f *fakeQQ) set(fn func(f *fakeQQ)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeQQ) tokens() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.tokenN
}

func (f *fakeQQ) last() (auth, path, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.paths) == 0 {
		return "", "", ""
	}
	n := len(f.paths) - 1
	return f.auths[n], f.paths[n], f.bodies[n]
}

type clock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newTestClient(t *testing.T) (*fakeQQ, *Client, *clock, *httptest.Server) {
	t.Helper()
	f := &fakeQQ{reply: `{"id":"ROBOT1.0_x","timestamp":"2026-12-08T10:00:00+08:00"}`}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	clk := &clock{now: time.Date(2026, 12, 8, 2, 0, 0, 0, time.UTC)}
	c := New(testAppID, testSecret)
	c.HTTP = srv.Client()
	c.APIBase, c.TokenURL, c.Now = srv.URL, srv.URL+"/app/getAppAccessToken", clk.Now
	return f, c, clk, srv
}

func TestTokenCachedAndRenewedBeforeExpiry(t *testing.T) {
	f, c, clk, _ := newTestClient(t)
	ctx := context.Background()
	send := func() string {
		t.Helper()
		if _, err := c.SendGroup(ctx, "G1", Message{Content: "x"}); err != nil {
			t.Fatal(err)
		}
		auth, _, _ := f.last()
		return auth
	}
	if a := send(); a != "QQBot TOKEN-SECRET-1" {
		t.Fatalf("%q", a)
	}
	clk.Advance(7200*time.Second - 31*time.Second)
	if a := send(); a != "QQBot TOKEN-SECRET-1" || f.tokens() != 1 {
		t.Fatalf("还没到换新的时候：%q，换了 %d 次", a, f.tokens())
	}
	// 到期前 30 秒内：换新的（官方：这 60 秒内获取会拿到新值，旧值仍可用）
	clk.Advance(2 * time.Second)
	if a := send(); a != "QQBot TOKEN-SECRET-2" || f.tokens() != 2 {
		t.Fatalf("应换新：%q，换了 %d 次", a, f.tokens())
	}
}

func TestRenewTokenReportsExpiresInType(t *testing.T) {
	f, c, _, _ := newTestClient(t)
	info, err := c.RenewToken(context.Background())
	if err != nil || info.TTL != 2*time.Hour || !info.TTLAsString || info.TokenLength != len("TOKEN-SECRET-1") || info.RenewAtDelay != 2*time.Hour-30*time.Second {
		t.Fatalf("%+v %v", info, err)
	}
	f.set(func(f *fakeQQ) { f.expiresIn = `60` })
	info, err = c.RenewToken(context.Background())
	if err != nil || info.TTL != time.Minute || info.TTLAsString || info.RenewAtDelay != 30*time.Second {
		t.Fatalf("%+v %v", info, err)
	}
}

func TestTokenFailures(t *testing.T) {
	cases := []struct {
		reply string
		kind  Kind
		code  int64
	}{
		{`{"code":100016,"message":"invalid appid or secret"}`, KindAuth, 100016}, // 失败也是 HTTP 200
		{`{"code":"100007","message":"appid invalid"}`, KindAuth, 100007},
		{`{"code":100001,"message":"Too many requests"}`, KindRateLimited, 100001},
		{`{"code":12345}`, KindOther, 12345},
		{`{"access_token":""}`, KindOther, 0},
		{`{"access_token":"T","expires_in":"abc"}`, KindOther, 0},
		{`{"access_token":"T","expires_in":0}`, KindOther, 0},
		{`not json`, KindOther, 0},
	}
	for _, tc := range cases {
		f, c, _, _ := newTestClient(t)
		f.set(func(f *fakeQQ) { f.tokenReply = tc.reply })
		_, err := c.SendGroup(context.Background(), "G1", Message{Content: "x"})
		var ae *APIError
		if !errors.As(err, &ae) || ae.Kind != tc.kind || ae.Code != tc.code || ae.HTTPStatus != http.StatusOK {
			t.Errorf("%s：%#v", tc.reply, err)
		}
		if _, path, _ := f.last(); path != "" {
			t.Errorf("%s：没换到凭证不该调接口", tc.reply)
		}
	}
	if _, err := New("", "").RenewToken(context.Background()); KindOf(err) != KindAuth {
		t.Errorf("没配凭据：%v", err)
	}
}

func TestSendRequestBodies(t *testing.T) {
	cases := []struct {
		group bool
		to    string
		m     Message
		path  string
		body  string
	}{
		{true, "G1", Message{Content: "【探测 1/9】文本"}, "POST /v2/groups/G1/messages", `{"msg_type":0,"content":"【探测 1/9】文本"}`},
		{true, "G1", Message{Markdown: true, Content: "# 标题", ReplyTo: "M1", Seq: 2}, "POST /v2/groups/G1/messages",
			`{"msg_type":2,"markdown":{"content":"# 标题"},"msg_id":"M1","msg_seq":2}`},
		{true, "G1", Message{Content: "x", ReplyTo: "M1"}, "POST /v2/groups/G1/messages", `{"msg_type":0,"content":"x","msg_id":"M1","msg_seq":1}`},
		{false, "U1", Message{Content: "x", EventID: "E1"}, "POST /v2/users/U1/messages", `{"msg_type":0,"content":"x","event_id":"E1"}`},
	}
	for _, tc := range cases {
		f, c, _, _ := newTestClient(t)
		send := c.SendC2C
		if tc.group {
			send = c.SendGroup
		}
		sent, err := send(context.Background(), tc.to, tc.m)
		if err != nil || sent.ID != "ROBOT1.0_x" || sent.Timestamp != "2026-12-08T10:00:00+08:00" {
			t.Fatalf("%+v %v", sent, err)
		}
		_, path, body := f.last()
		if path != tc.path || !sameJSON(body, tc.body) {
			t.Errorf("%s %s，应为 %s %s", path, body, tc.path, tc.body)
		}
	}
}

func TestSendRejectsBadMessages(t *testing.T) {
	f, c, _, _ := newTestClient(t)
	for _, m := range []Message{
		{Content: " "},
		{Content: "x", ReplyTo: "M", EventID: "E"},
		{Content: "x", Seq: 2},
		{Content: "x", ReplyTo: "M", Seq: -1},
	} {
		if _, err := c.SendGroup(context.Background(), "G1", m); KindOf(err) != KindOther {
			t.Errorf("%+v：%v", m, err)
		}
	}
	if _, err := c.SendGroup(context.Background(), "a/b", Message{Content: "x"}); err == nil {
		t.Error("编号里有 / 应报错")
	}
	if _, path, _ := f.last(); path != "" {
		t.Errorf("不该发出请求：%s", path)
	}
}

func TestErrorKinds(t *testing.T) {
	cases := []struct {
		status int
		reply  string
		kind   Kind
		code   int64
	}{
		{400, `{"err_code":40034105,"message":"主动消息发送失败，无权限","trace_id":"t1"}`, KindNoPermission, 40034105},
		{200, `{"code":40034100,"message":"x"}`, KindQuota, 40034100}, // 只有 code，HTTP 200
		{400, `{"err_code":40034128}`, KindReplyExpired, 40034128},
		{400, `{"err_code":40034005}`, KindReplyExpired, 40034005},
		{400, `{"err_code":40034006}`, KindContent, 40034006},
		{400, `{"err_code":40054010}`, KindURL, 40054010},
		{400, `{"err_code":40054004}`, KindNoPermission, 40054004},
		{202, `{"err_code":304023,"message":"push message is waiting for audit"}`, KindOther, 304023}, // 202 带错误体也算失败
		{401, ``, KindAuth, 0},
		{401, `{"code":11244,"message":"token not exist or expire"}`, KindAuth, 11244},
		{429, `{}`, KindRateLimited, 0},
		{500, `oops`, KindOther, 0},
		{200, `oops`, KindOther, 0},
	}
	for _, tc := range cases {
		f, c, _, _ := newTestClient(t)
		f.answer(tc.status, tc.reply)
		_, err := c.SendGroup(context.Background(), "G1", Message{Content: "x"})
		var ae *APIError
		if !errors.As(err, &ae) || ae.Kind != tc.kind || ae.Code != tc.code || ae.HTTPStatus != tc.status {
			t.Errorf("%d %s：%#v", tc.status, tc.reply, err)
			continue
		}
		if tc.code == 40034105 && (ae.TraceID != "t1" || !strings.Contains(err.Error(), "40034105")) {
			t.Errorf("%#v %s", ae, err)
		}
		// 凭证失效：扔掉缓存，下一次重新换
		f.answer(200, `{"id":"1"}`)
		if _, err := c.SendGroup(context.Background(), "G1", Message{Content: "x"}); err != nil {
			t.Fatal(err)
		}
		if want := map[bool]int{true: 2, false: 1}[tc.kind == KindAuth]; f.tokens() != want {
			t.Errorf("%d %s：换了 %d 次凭证，应为 %d", tc.status, tc.reply, f.tokens(), want)
		}
	}
	// 成功：200 带 err_code 0、204 没有回复体
	f, c, _, _ := newTestClient(t)
	f.answer(200, `{"err_code":0,"id":"1"}`)
	if _, err := c.SendGroup(context.Background(), "G1", Message{Content: "x"}); err != nil {
		t.Error(err)
	}
	f.set(func(f *fakeQQ) { f.header = http.Header{"X-Tps-Trace-Id": {"from-header"}} })
	f.answer(400, `{"err_code":40034006}`)
	if _, err := c.SendGroup(context.Background(), "G1", Message{Content: "x"}); err.(*APIError).TraceID != "from-header" {
		t.Errorf("trace_id 应从请求头取：%#v", err)
	}
}

func TestGatewayBot(t *testing.T) {
	f, c, _, _ := newTestClient(t)
	f.answer(200, `{"url":"wss://api.bot.qq.com/websocket/","shards":1,"session_start_limit":{"total":1000,"remaining":999,"reset_after":14400000,"max_concurrency":1}}`)
	g, err := c.GatewayBot(context.Background())
	if err != nil || *g != (Gateway{URL: "wss://api.bot.qq.com/websocket/", Shards: 1, SessionsTotal: 1000, SessionsRemaining: 999,
		ResetAfter: 4 * time.Hour, MaxConcurrency: 1}) {
		t.Fatalf("%+v %v", g, err)
	}
	if _, path, _ := f.last(); path != "GET /gateway/bot" {
		t.Error(path)
	}
	f.answer(200, `{"shards":1}`)
	if _, err := c.GatewayBot(context.Background()); err == nil {
		t.Error("没有 url 应报错")
	}
}

// AppSecret 和调用凭证不论哪条错误路径都不能出现在错误信息里；Client 打印、写日志时也不能带出。
func TestSecretsNeverReachErrorsOrLogs(t *testing.T) {
	ctx := context.Background()
	var errs []error
	f, c, _, srv := newTestClient(t)
	// 腾讯的 message 里万一带着秘密
	f.answer(400, `{"err_code":40034006,"message":"bad TOKEN-SECRET-1 `+testSecret+`"}`)
	_, err := c.SendGroup(ctx, "G1", Message{Content: "x"})
	errs = append(errs, err)
	f.set(func(f *fakeQQ) { f.tokenReply = `{"code":100016,"message":"secret ` + testSecret + ` wrong"}` })
	_, err = c.RenewToken(ctx)
	errs = append(errs, err)
	srv.Close()
	_, err = c.RenewToken(ctx)
	errs = append(errs, err)
	if KindOf(err) != KindNetwork {
		t.Errorf("连不上应是网络错误：%v", err)
	}
	_, err = c.SendC2C(ctx, "U1", Message{Content: "x"})
	errs = append(errs, err)

	var buf bytes.Buffer
	slog.New(slog.NewJSONHandler(&buf, nil)).Info("x", "c", c)
	slog.New(slog.NewTextHandler(&buf, nil)).Info("x", "c", c)
	texts := []string{fmt.Sprintf("%v %+v %#v %s", c, c, c, c), buf.String()}
	for _, err := range errs {
		if err == nil {
			t.Fatal("应出错")
		}
		texts = append(texts, fmt.Sprintf("%v / %+v / %#v", err, err, err))
	}
	for _, text := range texts {
		if strings.Contains(text, testSecret) || strings.Contains(text, "TOKEN-SECRET") {
			t.Errorf("泄露了秘密：%s", text)
		}
	}
	if !strings.Contains(texts[0], testAppID) {
		t.Errorf("打印应显示 AppID：%s", texts[0])
	}
}

func sameJSON(a, b string) bool {
	var x, y any
	if json.Unmarshal([]byte(a), &x) != nil || json.Unmarshal([]byte(b), &y) != nil {
		return false
	}
	xa, _ := json.Marshal(x)
	ya, _ := json.Marshal(y)
	return bytes.Equal(xa, ya)
}
