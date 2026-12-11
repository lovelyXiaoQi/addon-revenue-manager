package qqbot

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

// ───────────────────────── 假的腾讯：HTTPS 接口 + 长连接 ─────────────────────────

// fakeGateway 是假的 QQ 开放平台：换凭证按顺序发 TOKEN-SECRET-1、2……；/gateway/bot 回 gatewayReply；
// /websocket 上的每条连接交给测试按剧本走（next 拿下一条）。
type fakeGateway struct {
	t   *testing.T
	srv *httptest.Server

	mu           sync.Mutex
	tokenN       int
	expiresIn    int
	gatewayReply func(n int) string // n 是第几次调用（从 1 起）
	gatewayCalls int
	conns        chan *serverConn
}

func newFakeGateway(t *testing.T) *fakeGateway {
	t.Helper()
	g := &fakeGateway{t: t, expiresIn: 7200, conns: make(chan *serverConn, 16)}
	g.srv = httptest.NewUnstartedServer(g)
	g.srv.Config.ErrorLog = log.New(io.Discard, "", 0) // 证书测试里客户端拒绝握手，别往终端打
	g.srv.StartTLS()
	t.Cleanup(g.srv.Close)
	return g
}

func (g *fakeGateway) wsURL() string {
	return "wss://" + strings.TrimPrefix(g.srv.URL, "https://") + "/websocket/"
}

func (g *fakeGateway) defaultGateway(remaining int) string {
	return fmt.Sprintf(`{"url":%q,"shards":1,"session_start_limit":{"total":1000,"remaining":%d,"reset_after":14400000,"max_concurrency":1}}`, g.wsURL(), remaining)
}

func (g *fakeGateway) set(fn func(g *fakeGateway)) {
	g.mu.Lock()
	defer g.mu.Unlock()
	fn(g)
}

func (g *fakeGateway) counts() (tokens, gateways int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.tokenN, g.gatewayCalls
}

func (g *fakeGateway) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/app/getAppAccessToken":
		body, _ := io.ReadAll(r.Body)
		var in map[string]string
		if json.Unmarshal(body, &in) != nil || in["appId"] != testAppID || in["clientSecret"] != testSecret {
			io.WriteString(w, `{"code":100016,"message":"invalid appid or secret"}`)
			return
		}
		g.mu.Lock()
		g.tokenN++
		n, exp := g.tokenN, g.expiresIn
		g.mu.Unlock()
		fmt.Fprintf(w, `{"access_token":"TOKEN-SECRET-%d","expires_in":"%d"}`, n, exp)
	case "/gateway/bot":
		if !strings.HasPrefix(r.Header.Get("Authorization"), "QQBot TOKEN-SECRET-") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		g.mu.Lock()
		g.gatewayCalls++
		n, fn := g.gatewayCalls, g.gatewayReply
		g.mu.Unlock()
		if fn == nil {
			io.WriteString(w, g.defaultGateway(999))
			return
		}
		io.WriteString(w, fn(n))
	case "/websocket/":
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			return
		}
		sc := &serverConn{c: c, frames: make(chan map[string]any, 64), beats: make(chan string, 64), closed: make(chan struct{})}
		go sc.readLoop()
		g.conns <- sc
		<-sc.closed
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

// waitLimit 是"等到条件成立"的上限：条件一成立就往下走，只有出错时才会等满。CI 上带 -race、机器又忙时，流的 goroutine
// 可能好几秒才轮到，给足（等不到的那种断言——"一段时间里不该有"——不用它，照旧用短的时长）。
const waitLimit = 15 * time.Second

// beatSlack 是要看心跳内容的用例给的心跳周期（毫秒）：回执要在一个周期之内回到流、断言要的帧要在第一拍之前到，
// 原来的 80、150 毫秒在机器忙时可能不够（回执晚了会按“心跳没有回执”断开）。要测丢回执的用例照旧用短的。
const beatSlack = 500

// next 等下一条连接。
func (g *fakeGateway) next(t *testing.T) *serverConn {
	t.Helper()
	select {
	case sc := <-g.conns:
		return sc
	case <-time.After(waitLimit):
		t.Fatal("等不到客户端连上来")
		return nil
	}
}

// noConn 断言一段时间内没有新连接。
func (g *fakeGateway) noConn(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case <-g.conns:
		t.Fatal("不该再拨号")
	case <-time.After(d):
	}
}

// serverConn 是假网关这边的一条连接。客户端的心跳进 beats（autoAck 时自动回 op 11），别的帧进 frames。
type serverConn struct {
	c       *websocket.Conn
	frames  chan map[string]any
	beats   chan string
	closed  chan struct{}
	mu      sync.Mutex
	autoAck bool
	readErr error
}

func (sc *serverConn) readLoop() {
	defer close(sc.closed)
	for {
		_, data, err := sc.c.Read(context.Background())
		if err != nil {
			sc.mu.Lock()
			sc.readErr = err
			sc.mu.Unlock()
			return
		}
		var f map[string]any
		_ = json.Unmarshal(data, &f)
		if op, _ := f["op"].(float64); op == 1 {
			sc.beats <- string(data)
			sc.mu.Lock()
			ack := sc.autoAck
			sc.mu.Unlock()
			if ack {
				sc.send(`{"op":11}`)
			}
			continue
		}
		sc.frames <- f
	}
}

func (sc *serverConn) setAutoAck(v bool) {
	sc.mu.Lock()
	defer sc.mu.Unlock()
	sc.autoAck = v
}

func (sc *serverConn) send(s string) {
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_ = sc.c.Write(ctx, websocket.MessageText, []byte(s))
}

func (sc *serverConn) next(t *testing.T) map[string]any {
	t.Helper()
	select {
	case f := <-sc.frames:
		return f
	case <-sc.closed:
		t.Fatal("客户端断开了，没等到帧")
	case <-time.After(waitLimit):
		t.Fatal("等不到客户端的帧")
	}
	return nil
}

func (sc *serverConn) beat(t *testing.T) string {
	t.Helper()
	select {
	case b := <-sc.beats:
		return b
	case <-time.After(waitLimit):
		t.Fatal("等不到心跳")
		return ""
	}
}

// closeWith 用关闭码关（走关闭握手，不挡住测试）。
func (sc *serverConn) closeWith(code int) {
	go sc.c.Close(websocket.StatusCode(code), "bye")
}

func (sc *serverConn) drop() { _ = sc.c.CloseNow() }

func (sc *serverConn) waitClosed(t *testing.T) {
	t.Helper()
	select {
	case <-sc.closed:
	case <-time.After(waitLimit):
		t.Fatal("客户端没断开")
	}
}

// handshake：Hello → 收 Identify / Resume → 回 READY（readyS>0 时）。返回客户端发的鉴权帧。
func (sc *serverConn) handshake(t *testing.T, intervalMS int, ready string) map[string]any {
	t.Helper()
	sc.send(fmt.Sprintf(`{"op":10,"d":{"heartbeat_interval":%d}}`, intervalMS))
	f := sc.next(t)
	if ready != "" {
		sc.send(ready)
	}
	return f
}

func readyFrame(session string, s int) string {
	return fmt.Sprintf(`{"op":0,"s":%d,"t":"READY","d":{"version":1,"session_id":%q,"user":{"id":"bot-1","username":"测试机器人","bot":true},"shard":[0,1]}}`, s, session)
}

func groupAt(s int, msgID string) string {
	return fmt.Sprintf(`{"op":0,"id":"ev-%s","s":%d,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":%q,"group_openid":"g1","author":{"member_openid":"u1","id":"u1"},"content":" /今日流水 ","timestamp":"2026-12-08T09:00:00+08:00","message_type":0}}`, msgID, s, msgID)
}

func opOf(f map[string]any) int { v, _ := f["op"].(float64); return int(v) }

func dOf(f map[string]any) map[string]any { d, _ := f["d"].(map[string]any); return d }

// ───────────────────────── 时钟、事件记录 ─────────────────────────

// testClock：Now 随真实时间走，Sleep 不真等、把时钟往前拨并记下等了多久。
type testClock struct {
	mu     sync.Mutex
	base   time.Time
	start  time.Time
	offset time.Duration
	sleeps []time.Duration
}

func newTestClock() *testClock {
	return &testClock{base: time.Date(2026, 12, 8, 1, 0, 0, 0, time.UTC), start: time.Now()}
}

func (c *testClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.base.Add(time.Since(c.start) + c.offset)
}

func (c *testClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.offset += d
}

func (c *testClock) Sleep(ctx context.Context, d time.Duration) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	c.mu.Lock()
	c.offset += max(d, 0)
	c.sleeps = append(c.sleeps, d)
	c.mu.Unlock()
	time.Sleep(2 * time.Millisecond) // 别空转
	return ctx.Err()
}

func (c *testClock) slept() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]time.Duration(nil), c.sleeps...)
}

// maxSleepSince 是第 from 次以后最长的一次等待。
func (c *testClock) maxSleepSince(from int) time.Duration {
	var m time.Duration
	for _, d := range c.slept()[from:] {
		m = max(m, d)
	}
	return m
}

type recorder struct {
	mu     sync.Mutex
	events []*Event
	ch     chan *Event
	fn     func(ev *Event) error
}

func (r *recorder) handle(_ context.Context, ev *Event) error {
	r.mu.Lock()
	fn := r.fn
	r.mu.Unlock()
	if fn != nil {
		if err := fn(ev); err != nil {
			return err
		}
	}
	r.mu.Lock()
	r.events = append(r.events, ev)
	r.mu.Unlock()
	r.ch <- ev
	return nil
}

func (r *recorder) next(t *testing.T) *Event {
	t.Helper()
	select {
	case ev := <-r.ch:
		return ev
	case <-time.After(waitLimit):
		t.Fatal("等不到事件")
		return nil
	}
}

func (r *recorder) none(t *testing.T, d time.Duration) {
	t.Helper()
	select {
	case ev := <-r.ch:
		t.Fatalf("不该再收到事件：%s s=%d", ev.Type, ev.Seq)
	case <-time.After(d):
	}
}

func (r *recorder) types() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	var out []string
	for _, ev := range r.events {
		out = append(out, fmt.Sprintf("%s/%d", ev.Type, ev.Seq))
	}
	return out
}

type traceLog struct {
	mu   sync.Mutex
	list []Trace
}

func (l *traceLog) add(t Trace) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.list = append(l.list, t)
}

func (l *traceLog) all() []Trace {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]Trace(nil), l.list...)
}

func (l *traceLog) count(kind TraceKind) int {
	n := 0
	for _, t := range l.all() {
		if t.Kind == kind {
			n++
		}
	}
	return n
}

type harness struct {
	gw     *fakeGateway
	clk    *testClock
	rec    *recorder
	traces *traceLog
	logs   *syncBuffer
	s      *Stream
	quota  *MemoryQuota
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func newHarness(t *testing.T, edit func(o *StreamOptions)) *harness {
	t.Helper()
	h := &harness{gw: newFakeGateway(t), clk: newTestClock(), rec: &recorder{ch: make(chan *Event, 256)}, traces: &traceLog{},
		logs: &syncBuffer{}, quota: &MemoryQuota{}}
	c := New(testAppID, testSecret)
	c.HTTP = h.gw.srv.Client()
	c.APIBase, c.TokenURL, c.Now = h.gw.srv.URL, h.gw.srv.URL+"/app/getAppAccessToken", h.clk.Now
	opts := StreamOptions{
		Handler: h.rec.handle, Quota: h.quota, Trace: h.traces.add, Now: h.clk.Now, Sleep: h.clk.Sleep,
		Jitter: func() float64 { return 0 }, Logger: slog.New(slog.NewTextHandler(h.logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		MaxDialsPerHour: 1000, MaxDialsPerDay: 1000, AllowGateway: allowLoopback,
	}
	if edit != nil {
		edit(&opts)
	}
	h.s = NewStream(c, opts)
	h.s.minBeat = time.Millisecond
	// 握手按真实时间计时，由测试一步步驱动（发 Hello、读鉴权、回 READY）：机器一忙，2 秒也可能不够。要测握手超时的用例各自设短
	h.s.handshakeTimeout = waitLimit
	t.Cleanup(h.s.Stop)
	t.Cleanup(func() {
		if t.Failed() {
			for _, tr := range h.traces.all() {
				t.Logf("trace %s conn=%d type=%s s=%d v=%q code=%d", tr.Kind, tr.Conn, tr.Type, tr.Seq, tr.Value, tr.Code)
			}
			t.Logf("status %+v", h.s.Status())
		}
	})
	return h
}

func (h *harness) start(t *testing.T) {
	t.Helper()
	if err := h.s.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// online 走一遍 Hello → Identify → READY(s=1)，再发一条 s=2 的群消息，等两个事件都处理完。
func (h *harness) online(t *testing.T, session string) *serverConn {
	t.Helper()
	sc := h.gw.next(t)
	sc.setAutoAck(true)
	if f := sc.handshake(t, 60000, readyFrame(session, 1)); opOf(f) != 2 {
		t.Fatalf("应先 Identify：%v", f)
	}
	sc.send(groupAt(2, "m2"))
	h.rec.next(t)
	h.rec.next(t)
	return sc
}

// waitState 等状态到 want（最多 waitLimit），返回那时的状态。READY、RESUMED 是 Handler 返回之后才提交的（恢复点、Gap、
// LastReady / LastResumed、在线），记录器拿到事件时它们可能还没提交：要断言这些，先等在线。
func (h *harness) waitState(t *testing.T, want State) Status {
	t.Helper()
	return h.waitStatus(t, "状态到 "+string(want), func(st Status) bool { return st.State == want })
}

// waitStatus 轮询状态到 ok 成立（最多 waitLimit），返回那时的状态；超时时打印最后一次的状态。计数、Gap 这类在 Handler 返回
// 之后、或者在流自己的 goroutine 里才改的，都用它等，不要拿到事件就读。
func (h *harness) waitStatus(t *testing.T, what string, ok func(Status) bool) Status {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for {
		st := h.s.Status()
		if ok(st) {
			return st
		}
		if !time.Now().Before(deadline) {
			t.Fatalf("等不到%s：%+v", what, st)
			return st
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// waitPoint 等恢复点前进到 seq（含）以后（最多 waitLimit），返回它。
func (h *harness) waitPoint(t *testing.T, seq int64) *ResumePoint {
	t.Helper()
	deadline := time.Now().Add(waitLimit)
	for time.Now().Before(deadline) {
		if rp := h.s.ResumePoint(); rp != nil && rp.Seq >= seq {
			return rp
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("恢复点没到 %d：%+v", seq, h.s.ResumePoint())
	return nil
}

func (h *harness) waitDone(t *testing.T) {
	t.Helper()
	select {
	case <-h.s.Done():
	case <-time.After(waitLimit):
		t.Fatalf("后台没退出：%+v", h.s.Status())
	}
}

// ───────────────────────── 时序 ─────────────────────────

func TestIdentifyReadyDispatchAndHeartbeat(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.gw.next(t)
	sc.send(fmt.Sprintf(`{"op":10,"d":{"heartbeat_interval":%d}}`, beatSlack))
	id := sc.next(t)
	d := dOf(id)
	if opOf(id) != 2 || d["token"] != "QQBot TOKEN-SECRET-1" || d["intents"] != float64(33554432) || fmt.Sprint(d["shard"]) != "[0 1]" {
		t.Fatalf("Identify 不对：%v", id)
	}
	if _, has := d["properties"]; has {
		t.Errorf("不该上传 properties：%v", d)
	}
	sc.send(readyFrame("session-A", 1))
	ev := h.rec.next(t)
	if ev.Type != EventReady || ev.Ready == nil || ev.Ready.SessionID != "session-A" || ev.Session != "session-A" || !ev.Ready.HasShard || ev.Ready.Replaced {
		t.Fatalf("READY：%+v", ev)
	}
	st := h.waitState(t, StateOnline)
	if st.LastReady.IsZero() || st.SessionsRemaining != 998 || st.Dials != 1 {
		t.Errorf("状态：%+v", st)
	}
	sc.send(groupAt(2, "m2"))
	ev = h.rec.next(t)
	if ev.Message == nil || ev.Message.ID != "m2" || ev.ID != "ev-m2" || ev.Seq != 2 || ev.Session != "session-A" {
		t.Fatalf("事件：%+v", ev)
	}
	// 第一拍在一个周期后，带最新收到的 s
	if b := sc.beat(t); b != `{"op":1,"d":2}` {
		t.Errorf("心跳：%s", b)
	}
	sc.setAutoAck(true)
	sc.send(`{"op":11}`)
	h.waitStatus(t, "心跳回执", func(st Status) bool { return !st.LastAck.IsZero() })
	// 回环上的往返可能短于这台机器单调时钟的分辨率，延迟只要求不是负数
	if st := h.s.Status(); st.AckLatency < 0 || st.LastAck.IsZero() || st.State != StateOnline {
		t.Errorf("回执没记：%+v", st)
	}
	if rp := h.waitPoint(t, 2); rp == nil || rp.Seq != 2 || rp.SessionID != "session-A" || rp.Intents != IntentGroupAndC2C || rp.AppID != testAppID {
		t.Errorf("恢复点：%+v", rp)
	}
	if h.traces.count(TraceHello) != 1 || h.traces.count(TraceIdentify) != 1 || h.traces.count(TraceOnline) != 1 {
		t.Errorf("trace：%+v", h.traces.all())
	}
}

func TestFirstHeartbeatIsNullWithoutSeq(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.gw.next(t)
	sc.handshake(t, beatSlack, "") // 不回 READY
	b := sc.beat(t)
	if b != `{"op":1,"d":null}` {
		t.Fatalf("没收到 s 时 d 应是 null：%s", b)
	}
	// 两拍之间没有新序号时重复同一个值；回执照常
	sc.send(`{"op":11}`)
	if b := sc.beat(t); b != `{"op":1,"d":null}` {
		t.Fatalf("%s", b)
	}
}

func TestReconnectOp7ResumesAndReplaysBeforeResumed(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.online(t, "session-A")
	sc.send(`{"op":7}`)
	sc.waitClosed(t)
	sc2 := h.gw.next(t)
	sc2.setAutoAck(true)
	sc2.send(`{"op":10,"d":{"heartbeat_interval":45000}}`)
	f := sc2.next(t)
	d := dOf(f)
	if opOf(f) != 6 || d["session_id"] != "session-A" || d["seq"] != float64(2) || d["token"] != "QQBot TOKEN-SECRET-1" {
		t.Fatalf("应 Resume：%v", f)
	}
	if st := h.s.Status(); st.State != StateResuming {
		t.Errorf("恢复中：%+v", st)
	}
	sc2.send(`{"op":0,"s":3,"t":"GROUP_MSG_REJECT","id":"evt-3","d":{"group_openid":"g1","op_member_openid":"u1","timestamp":1796691600}}`)
	sc2.send(`{"op":0,"s":4,"t":"RESUMED","d":""}`)
	if ev := h.rec.next(t); ev.Type != EventGroupMsgReject || ev.Group == nil || ev.Session != "session-A" {
		t.Fatalf("补发：%+v", ev)
	}
	if ev := h.rec.next(t); ev.Type != EventResumed || len(ev.Problems) != 0 {
		t.Fatalf("RESUMED：%+v", ev)
	}
	st := h.waitState(t, StateOnline)
	if st.LastResumed.IsZero() || st.Gap != nil {
		t.Errorf("%+v", st)
	}
	if rp := h.waitPoint(t, 4); rp.Seq != 4 || rp.SessionID != "session-A" {
		t.Errorf("恢复点：%+v", rp)
	}
	if got := strings.Join(h.rec.types(), " "); got != "READY/1 GROUP_AT_MESSAGE_CREATE/2 GROUP_MSG_REJECT/3 RESUMED/4" {
		t.Errorf("次序：%s", got)
	}
}

func TestInvalidSession(t *testing.T) {
	cases := []struct {
		d        string
		wantOps  []int // 后面两条连接各自的鉴权 op
		finalGap bool
	}{
		{`false`, []int{2}, true},
		{`null`, []int{2}, true},
		{`{"x":1}`, []int{2}, true},
		{``, []int{2}, true},
		{`true`, []int{6, 2}, true}, // true 先用同一个恢复点再试一次；再被拒就新建
	}
	for _, tc := range cases {
		t.Run(tc.d, func(t *testing.T) {
			h := newHarness(t, nil)
			h.start(t)
			sc := h.online(t, "session-A")
			op9 := `{"op":9}`
			if tc.d != "" {
				op9 = `{"op":9,"d":` + tc.d + `}`
			}
			sleeps := len(h.clk.slept())
			sc.send(op9)
			sc.waitClosed(t)
			for i, want := range tc.wantOps {
				next := h.gw.next(t)
				next.setAutoAck(true)
				f := next.handshake(t, 45000, "")
				if opOf(f) != want {
					t.Fatalf("第 %d 条：op %d，应为 %d", i+1, opOf(f), want)
				}
				if h.clk.maxSleepSince(sleeps) < invalidSessionWait-slack {
					t.Errorf("op 9 之后至少等 3 秒：%v", h.clk.slept())
				}
				sleeps = len(h.clk.slept())
				if want == 6 {
					next.send(`{"op":9,"d":true}`)
					next.waitClosed(t)
					continue
				}
				next.send(readyFrame("session-B", 1))
				ev := h.rec.next(t)
				if ev.Ready == nil || !ev.Ready.Replaced || ev.Ready.GapFrom.IsZero() {
					t.Errorf("新会话应标出可能漏收：%+v", ev.Ready)
				}
			}
			st := h.waitState(t, StateOnline)
			if (st.Gap != nil) != tc.finalGap || h.s.ResumePoint().SessionID != "session-B" {
				t.Errorf("%+v %+v", st, h.s.ResumePoint())
			}
		})
	}
}

func TestCloseCodes(t *testing.T) {
	type want int
	const (
		stop want = iota
		resume
		identify
	)
	cases := []struct {
		code    int
		want    want
		minWait time.Duration
	}{
		{4001, stop, 0}, {4002, stop, 0}, {4005, stop, 0}, {4010, stop, 0}, {4011, stop, 0}, {4012, stop, 0},
		{4013, stop, 0}, {4014, stop, 0}, {4914, stop, 0}, {4915, stop, 0},
		{4006, identify, 0}, {4007, identify, 0}, {4900, identify, 0}, {4913, identify, 0}, {4003, identify, 0},
		{4008, resume, tooFastWait}, {4009, resume, 0}, {4000, resume, 0}, {4004, resume, 0}, {4321, resume, 0},
		{1000, resume, 0}, {1001, resume, 0}, {1011, resume, 0}, {1012, resume, 0},
	}
	for _, tc := range cases {
		t.Run(fmt.Sprint(tc.code), func(t *testing.T) {
			h := newHarness(t, nil)
			h.start(t)
			sc := h.online(t, "session-A")
			sleeps := len(h.clk.slept())
			sc.closeWith(tc.code)
			if tc.want == stop {
				h.waitDone(t)
				st := h.s.Status()
				if st.State != StateTerminal || st.CloseCode != tc.code || !strings.Contains(st.Reason, fmt.Sprint(tc.code)) {
					t.Fatalf("应停下：%+v", st)
				}
				h.gw.noConn(t, 100*time.Millisecond)
				return
			}
			next := h.gw.next(t)
			f := next.handshake(t, 45000, "")
			wantOp := map[want]int{resume: 6, identify: 2}[tc.want]
			if opOf(f) != wantOp {
				t.Fatalf("关闭码 %d 之后发了 op %d，应为 %d", tc.code, opOf(f), wantOp)
			}
			if tc.minWait > 0 && h.clk.maxSleepSince(sleeps) < tc.minWait-slack {
				t.Errorf("至少等 %s：%v", tc.minWait, h.clk.slept()[sleeps:])
			}
			if tc.code == 4004 {
				if tokens, _ := h.gw.counts(); tokens != 2 || dOf(f)["token"] != "QQBot TOKEN-SECRET-2" {
					t.Errorf("4004 应扔掉凭证重新换：换了 %d 次，%v", tokens, dOf(f)["token"])
				}
			}
		})
	}
}

// 有的码允许有限恢复一次：连着第二次就停下，不能无限新建。
func TestRepeatedCloseCodeStops(t *testing.T) {
	for _, code := range []int{4000, 4003, 4004, 4321} {
		t.Run(fmt.Sprint(code), func(t *testing.T) {
			h := newHarness(t, nil)
			h.start(t)
			sc := h.online(t, "session-A")
			sc.closeWith(code)
			next := h.gw.next(t)
			next.handshake(t, 45000, "")
			next.closeWith(code) // 没上线就又是同一个码
			h.waitDone(t)
			if st := h.s.Status(); st.State != StateTerminal || !strings.Contains(st.Reason, "连续") {
				t.Fatalf("%+v", st)
			}
		})
	}
	// 中间稳定在线（满 5 分钟）过就不算连续；只是短暂上线不清（4004 换了凭证、恢复上线后马上又 4004，仍是同一个问题）
	for _, stable := range []bool{true, false} {
		h := newHarness(t, nil)
		h.start(t)
		sc := h.online(t, "session-A")
		sc.closeWith(4004)
		next := h.gw.next(t)
		next.setAutoAck(true)
		next.handshake(t, 45000, `{"op":0,"s":3,"t":"RESUMED","d":""}`)
		h.rec.next(t)
		h.waitState(t, StateOnline)
		if stable {
			h.clk.Advance(6 * time.Minute)
		}
		next.closeWith(4004)
		if stable {
			h.gw.next(t)
			if st := h.s.Status(); st.State == StateTerminal {
				t.Fatalf("稳定在线之后不算连续：%+v", st)
			}
			continue
		}
		h.waitDone(t)
		if st := h.s.Status(); st.State != StateTerminal || st.CloseCode != 4004 {
			t.Fatalf("短暂上线不清连续：%+v", st)
		}
	}
}

// 换了原因就重新计数：4004、网络断开、4004 不算连续两次 4004。
func TestConsecutiveCausesAreSameCause(t *testing.T) {
	h := newHarness(t, nil)
	sv := &supervisor{}
	now := h.clk.Now()
	for i, r := range []connResult{
		{connEnd: connEnd{kind: endClosed, code: 4004}, started: now, ended: now},
		{connEnd: connEnd{kind: endNetwork}, started: now, ended: now},
		{connEnd: connEnd{kind: endClosed, code: 4004}, started: now, ended: now},
	} {
		if h.s.decide(sv, connPlan{}, r) {
			t.Fatalf("第 %d 次不该停：%+v", i+1, h.s.Status())
		}
	}
	// 新建会话连续三次被 op 9 拒才停；中间夹了别的原因重新计数
	sv = &supervisor{}
	for i := range 3 {
		stop := h.s.decide(sv, connPlan{}, connResult{connEnd: connEnd{kind: endInvalidSession}, started: now, ended: now})
		if stop != (i == 2) {
			t.Fatalf("第 %d 次：%v", i+1, stop)
		}
	}
	// 坏帧连续 5 次才停
	h2 := newHarness(t, nil)
	sv = &supervisor{}
	for i := range 5 {
		stop := h2.s.decide(sv, connPlan{}, connResult{connEnd: connEnd{kind: endBadFrame}, started: now, ended: now})
		if stop != (i == 4) {
			t.Fatalf("坏帧第 %d 次：%v", i+1, stop)
		}
	}
}

func TestMissingAckReconnects(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.gw.next(t)
	sc.handshake(t, 60, readyFrame("session-A", 1))
	h.rec.next(t)
	sc.beat(t) // 不回执
	sc.waitClosed(t)
	next := h.gw.next(t)
	if f := next.handshake(t, 45000, ""); opOf(f) != 6 {
		t.Fatalf("丢回执应 Resume：%v", f)
	}
	found := false
	for _, tr := range h.traces.all() {
		if tr.Kind == TraceClosed && tr.Value == "心跳没有回执" {
			found = true
		}
	}
	if !found {
		t.Errorf("trace：%+v", h.traces.all())
	}
}

func TestHandshakeTimeouts(t *testing.T) {
	h := newHarness(t, nil)
	h.s.handshakeTimeout = 200 * time.Millisecond
	h.start(t)
	sc := h.gw.next(t) // 不发 Hello
	sc.waitClosed(t)
	sc = h.gw.next(t)
	sc.setAutoAck(true)
	sc.handshake(t, 45000, "") // 不回 READY
	sc.waitClosed(t)
	h.gw.next(t)
	n := 0
	for _, tr := range h.traces.all() {
		if tr.Kind == TraceClosed && (tr.Value == "等 Hello 超时" || tr.Value == "等 READY 超时") {
			n++
		}
	}
	if n != 2 {
		t.Errorf("trace：%+v", h.traces.all())
	}
}

// 补发期间有进展就续等 RESUMED（不因为补发慢判超时）。
func TestResumeWaitExtendsWhileReplaying(t *testing.T) {
	h := newHarness(t, nil)
	h.s.handshakeTimeout = 300 * time.Millisecond
	h.start(t)
	sc := h.online(t, "session-A")
	sc.drop()
	next := h.gw.next(t)
	next.setAutoAck(true)
	next.handshake(t, 45000, "")
	for s := 3; s <= 6; s++ {
		time.Sleep(150 * time.Millisecond)
		next.send(groupAt(s, fmt.Sprintf("m%d", s)))
		h.rec.next(t)
	}
	next.send(`{"op":0,"s":7,"t":"RESUMED","d":null}`)
	h.rec.next(t)
	h.waitState(t, StateOnline)
}

// ───────────────────────── 帧和事件的意外 ─────────────────────────

func TestOddFramesDoNotDropConnection(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.online(t, "session-A")
	for _, raw := range []string{
		`{"op":42,"d":{"x":1}}`, // 不认识的 op
		`{"op":11}`,             // 没在等的回执
		`{"op":10,"d":{"heartbeat_interval":30000}}`, // 第二个 Hello
		`{"op":1,"d":5}`, // 腾讯发来的心跳
		`{"op":0,"s":3,"t":"SOMETHING_NEW","d":{"a":1}}`,
		`{"op":0,"s":4,"t":"GROUP_AT_MESSAGE_CREATE"}`,             // 缺 d
		`{"op":0,"t":"GROUP_ADD_ROBOT","d":{"group_openid":"g1"}}`, // 缺 s
		`{"op":0,"s":"9","t":"FRIEND_DEL","d":{"openid":"p1"}}`,    // s 是字符串：当没有
		groupAt(2, "m2"), // 同一个事件（同一个 s、同一个外层 id）又来了：重复，不再交出
		`{"op":0,"id":"ev-other","s":1,"t":"GROUP_ADD_ROBOT","d":{"group_openid":"g1"}}`, // s 倒退的另一个事件：交出、不提交
		`{"op":0,"s":5,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":5,"author":"x","content":7,"timestamp":"昨天","message_type":"0"}}`,
		`{"op":0,"s":6,"t":"C2C_MESSAGE_CREATE","d":[]}`,
		`{"op":0,"s":7,"d":{}}`, // 缺 t
	} {
		sc.send(raw)
	}
	want := []string{"SOMETHING_NEW/3", "GROUP_AT_MESSAGE_CREATE/4", "GROUP_ADD_ROBOT/0", "FRIEND_DEL/0", "GROUP_ADD_ROBOT/1",
		"GROUP_AT_MESSAGE_CREATE/5", "C2C_MESSAGE_CREATE/6", "/7"}
	for _, w := range want {
		ev := h.rec.next(t)
		if got := fmt.Sprintf("%s/%d", ev.Type, ev.Seq); got != w {
			t.Fatalf("得到 %s，应为 %s", got, w)
		}
		switch w {
		case "GROUP_AT_MESSAGE_CREATE/4", "C2C_MESSAGE_CREATE/6", "/7":
			if len(ev.Problems) == 0 || ev.Message != nil {
				t.Errorf("%s：%+v", w, ev)
			}
		case "GROUP_AT_MESSAGE_CREATE/5":
			// 编号是数字：不收（发送、授权要用的编号不能是猜出来的）
			if ev.Message == nil || ev.Message.ID != "" || ev.Message.Content != "7" || !ev.Message.Timestamp.IsZero() || len(ev.Problems) < 4 {
				t.Errorf("类型不对的字段：%+v %v", ev.Message, ev.Problems)
			}
		case "FRIEND_DEL/0":
			if ev.HasSeq || ev.Friend == nil || ev.Friend.OpenID != "p1" {
				t.Errorf("%+v", ev)
			}
		}
	}
	if rp := h.waitPoint(t, 7); rp.Seq != 7 { // Handler 返回之后才提交：等恢复点确定前进
		t.Errorf("恢复点：%+v", rp)
	}
	if h.traces.count(TraceDuplicate) != 1 || h.traces.count(TraceRegression) != 1 || h.traces.count(TraceServerHeartbeat) != 1 || h.traces.count(TraceUnknownOp) != 1 {
		t.Errorf("trace：%+v", h.traces.all())
	}
	if st := h.s.Status(); st.Duplicates != 1 || st.Regressions != 1 || st.NoSeq != 2 {
		t.Errorf("计数：%+v", st)
	}
	// Trace 里不认识的事件名只写 unknown，控制帧的 d 只有类型和数量
	for _, tr := range h.traces.all() {
		if tr.Type == "SOMETHING_NEW" || strings.Contains(tr.Shape, "x") {
			t.Errorf("Trace 带出了对方的文字：%+v", tr)
		}
	}
	// 腾讯发的心跳不立刻回：下一拍按周期来，不回环
	select {
	case b := <-sc.beats:
		t.Errorf("不该立刻回心跳：%s", b)
	case <-time.After(100 * time.Millisecond):
	}
	// 外层解不开：断开、从提交的 s 恢复
	sc.send(`not json`)
	sc.waitClosed(t)
	next := h.gw.next(t)
	if f := next.handshake(t, 45000, ""); opOf(f) != 6 || dOf(f)["seq"] != float64(7) {
		t.Fatalf("%v", f)
	}
}

func TestBinaryFrameReconnects(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.online(t, "session-A")
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	_ = sc.c.Write(ctx, websocket.MessageBinary, []byte(`{"op":11}`))
	sc.waitClosed(t)
	if f := h.gw.next(t).handshake(t, 45000, ""); opOf(f) != 6 {
		t.Fatalf("%v", f)
	}
}

func TestHandlerErrorResumesFromCommitted(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.online(t, "session-A")
	failed := false
	h.rec.mu.Lock()
	h.rec.fn = func(ev *Event) error {
		if ev.Seq == 3 && !failed {
			failed = true
			return fmt.Errorf("落不了库")
		}
		return nil
	}
	h.rec.mu.Unlock()
	sc.send(groupAt(3, "m3"))
	sc.send(groupAt(4, "m4")) // 已收到但前一条没提交：不处理
	sc.waitClosed(t)
	next := h.gw.next(t)
	next.setAutoAck(true)
	f := next.handshake(t, 45000, "")
	if opOf(f) != 6 || dOf(f)["seq"] != float64(2) {
		t.Fatalf("应从提交的 2 恢复：%v", f)
	}
	next.send(groupAt(3, "m3"))
	next.send(groupAt(4, "m4"))
	next.send(`{"op":0,"s":5,"t":"RESUMED","d":""}`)
	for _, w := range []int64{3, 4, 5} {
		if ev := h.rec.next(t); ev.Seq != w {
			t.Fatalf("%d：%+v", w, ev)
		}
	}
}

func TestHandlerPanicIsIsolated(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.online(t, "session-A")
	h.rec.mu.Lock()
	h.rec.fn = func(ev *Event) error {
		if ev.Seq == 3 {
			panic("坏包")
		}
		return nil
	}
	h.rec.mu.Unlock()
	sc.send(groupAt(3, "m3"))
	sc.send(groupAt(4, "m4"))
	if ev := h.rec.next(t); ev.Seq != 4 {
		t.Fatalf("%+v", ev)
	}
	// Handler 返回之后才提交、公布恢复点：记录器拿到 s=4 时恢复点可能还停在隔离掉的 s=3。等到恢复点确定前进到 4 再断言。
	if rp := h.waitPoint(t, 4); rp.Seq != 4 || h.traces.count(TraceHandlerPanic) != 1 {
		t.Errorf("%+v，隔离 %d 次", rp, h.traces.count(TraceHandlerPanic))
	}
	if strings.Contains(h.logs.String(), "坏包") {
		t.Errorf("panic 的值不该进日志：%s", h.logs.String())
	}
}

func TestQueueFullDisconnectsAndResumes(t *testing.T) {
	h := newHarness(t, nil)
	h.s.queueSize = 1
	release := make(chan struct{})
	h.start(t)
	sc := h.online(t, "session-A")
	h.rec.mu.Lock()
	h.rec.fn = func(ev *Event) error {
		if ev.Seq == 3 {
			<-release
		}
		return nil
	}
	h.rec.mu.Unlock()
	for s := 3; s <= 6; s++ {
		sc.send(groupAt(s, fmt.Sprintf("m%d", s)))
	}
	sc.waitClosed(t)
	close(release)
	next := h.gw.next(t)
	f := next.handshake(t, 45000, "")
	// 已经收进队列的照样处理完、提交；没收进来的等补发
	if opOf(f) != 6 || dOf(f)["seq"].(float64) < 3 {
		t.Fatalf("%v", f)
	}
}

// ───────────────────────── 配额和退避 ─────────────────────────

func TestQuotaReserveWaitsForReset(t *testing.T) {
	h := newHarness(t, nil)
	h.gw.set(func(g *fakeGateway) {
		g.gatewayReply = func(n int) string {
			if n == 1 {
				return fmt.Sprintf(`{"url":%q,"shards":1,"session_start_limit":{"total":100,"remaining":10,"reset_after":7200000,"max_concurrency":1}}`, g.wsURL())
			}
			return g.defaultGateway(999)
		}
	})
	var states []State
	var mu sync.Mutex
	h.s.opts.OnState = func(st Status) { mu.Lock(); states = append(states, st.State); mu.Unlock() }
	h.start(t)
	sc := h.gw.next(t) // 重置之后才拨
	mu.Lock()
	if !strings.Contains(fmt.Sprint(states), string(StateWaitingQuota)) {
		t.Errorf("应进等配额：%v", states)
	}
	mu.Unlock()
	if _, calls := h.gw.counts(); calls != 2 {
		t.Errorf("重置后应重新取样：%d", calls)
	}
	if h.clk.maxSleepSince(0) < 2*time.Hour-slack {
		t.Errorf("应等到重置：%v", h.clk.slept())
	}
	sc.handshake(t, 45000, readyFrame("s", 1))
	h.rec.next(t)
	if st := h.waitState(t, StateOnline); st.SessionsRemaining != 998 {
		t.Errorf("%+v", st)
	}
}

func TestQuotaWindows(t *testing.T) {
	now := newTestClock().Now()
	cases := []struct {
		name  string
		dials []time.Duration // 距现在多久以前
		want  time.Duration   // 至少等
		quota bool            // 状态是等配额
	}{
		{"5 秒窗口", []time.Duration{2 * time.Second}, 3 * time.Second, false},
		{"每小时 6 次", []time.Duration{50 * time.Minute, 40 * time.Minute, 30 * time.Minute, 20 * time.Minute, 10 * time.Minute, time.Minute}, 10 * time.Minute, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t, func(o *StreamOptions) { o.MaxDialsPerHour, o.MaxDialsPerDay = 0, 0 })
			led := trustedLedger(h.gw.wsURL(), now, 900)
			for _, d := range tc.dials {
				led.Dials = append(led.Dials, now.Add(-d))
			}
			setLedger(t, h.quota, led)
			var states []State
			var mu sync.Mutex
			h.s.opts.OnState = func(st Status) { mu.Lock(); states = append(states, st.State); mu.Unlock() }
			h.start(t)
			h.gw.next(t)
			if h.clk.maxSleepSince(0) < tc.want-time.Second {
				t.Errorf("应等 %s：%v", tc.want, h.clk.slept())
			}
			mu.Lock()
			defer mu.Unlock()
			if got := len(states) > 0 && states[0] == StateWaitingQuota; got != tc.quota {
				t.Errorf("状态：%v", states)
			}
			if _, calls := h.gw.counts(); calls != 0 {
				t.Errorf("记账可信时不该重新取样：%d", calls)
			}
		})
	}
	// 每 24 小时 48 次
	h := newHarness(t, func(o *StreamOptions) { o.MaxDialsPerHour, o.MaxDialsPerDay = 0, 0 })
	led := trustedLedger(h.gw.wsURL(), now, 900)
	for i := range 48 {
		led.Dials = append(led.Dials, now.Add(-23*time.Hour+time.Duration(i)*time.Second))
	}
	setLedger(t, h.quota, led)
	h.start(t)
	h.gw.next(t)
	if h.clk.maxSleepSince(0) < time.Hour-time.Second {
		t.Errorf("日上限：%v", h.clk.slept())
	}
}

// 记账存在库里：重启后接着算，不重新取样，剩余不归零。
func TestQuotaSurvivesRestart(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	h.online(t, "session-A")
	h.s.Stop()
	led := h.quota.Snapshot()
	if led.Remaining != 998 || len(led.Dials) != 1 {
		t.Fatalf("%+v", led)
	}
	// 新进程：同一个记账、同一个恢复点
	c := New(testAppID, testSecret)
	c.HTTP = h.gw.srv.Client()
	c.APIBase, c.TokenURL, c.Now = h.gw.srv.URL, h.gw.srv.URL+"/app/getAppAccessToken", h.clk.Now
	rp := h.s.ResumePoint()
	s2 := NewStream(c, StreamOptions{Handler: h.rec.handle, Quota: h.quota, Resume: rp, Now: h.clk.Now, Sleep: h.clk.Sleep,
		Jitter: func() float64 { return 0 }, AllowGateway: allowLoopback})
	s2.minBeat = time.Millisecond
	if err := s2.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	defer s2.Stop()
	f := h.gw.next(t).handshake(t, 45000, "")
	if opOf(f) != 6 || dOf(f)["seq"] != float64(2) {
		t.Fatalf("重启后应 Resume：%v", f)
	}
	if _, calls := h.gw.counts(); calls != 1 {
		t.Errorf("不该重新取样：%d", calls)
	}
	if h.clk.maxSleepSince(0) < 4*time.Second {
		t.Errorf("5 秒窗口跨进程也要守：%v", h.clk.slept())
	}
	led = h.quota.Snapshot()
	if led.Remaining != 997 || len(led.Dials) != 2 {
		t.Errorf("%+v", led)
	}
}

func TestInitialResumePointMismatch(t *testing.T) {
	clk := newTestClock()
	saved := &ResumePoint{AppID: testAppID, SessionID: "old", Seq: 9, Intents: IntentGroupAndC2C | IntentInteraction, Shard: [2]int{0, 1}, At: clk.Now().Add(-time.Minute)}
	h := newHarness(t, func(o *StreamOptions) { o.Resume = saved })
	h.start(t)
	sc := h.gw.next(t)
	if f := sc.handshake(t, 45000, readyFrame("new", 1)); opOf(f) != 2 {
		t.Fatalf("订阅变了应新建会话：%v", f)
	}
	ev := h.rec.next(t)
	if !ev.Ready.Replaced || !ev.Ready.GapFrom.Equal(saved.At) {
		t.Errorf("%+v", ev.Ready)
	}
	// Handler 返回之后才提交 Gap、标在线：记录器拿到 READY 时可能还没提交，等在线再断言（CI 上带 -race 撞到过）。
	if st := h.waitState(t, StateOnline); st.Gap == nil || !st.Gap.From.Equal(saved.At) {
		t.Errorf("%+v", st)
	}
}

func TestInvalidGatewaySamples(t *testing.T) {
	h := newHarness(t, nil)
	h.gw.set(func(g *fakeGateway) {
		g.gatewayReply = func(n int) string {
			switch n {
			case 1:
				return fmt.Sprintf(`{"url":%q,"session_start_limit":{"total":0,"remaining":5}}`, g.wsURL()) // 不默认成 1000/1
			case 2:
				return `{"err_code":11242,"message":"x"}`
			}
			return g.defaultGateway(999)
		}
	})
	h.start(t)
	h.gw.next(t)
	sl := h.clk.slept()
	if len(sl) < 2 || sl[0] != discoveryWait || sl[1] != 2*discoveryWait {
		t.Errorf("取网关失败的等待：%v", sl)
	}
}

func TestTerminalBeforeDialing(t *testing.T) {
	cases := map[string]func(g *fakeGateway) string{
		"取网关失败：错误码 11251":  func(g *fakeGateway) string { return `{"code":11251,"message":"appid invalid"}` },
		"网关地址不是腾讯的 wss 地址": func(g *fakeGateway) string { return strings.Replace(g.defaultGateway(9), "wss://", "ws://", 1) },
	}
	for want, reply := range cases {
		h := newHarness(t, nil)
		h.gw.set(func(g *fakeGateway) { g.gatewayReply = func(int) string { return reply(g) } })
		h.start(t)
		h.waitDone(t)
		if st := h.s.Status(); st.State != StateTerminal || st.Reason != want {
			t.Errorf("%+v", st)
		}
		h.gw.noConn(t, 50*time.Millisecond)
	}
}

func TestUntrustedCertificateIsTerminal(t *testing.T) {
	// httptest 的证书只签了 127.0.0.1、::1 和 example.com：用 localhost 连，主机名对不上。
	h := newHarness(t, nil)
	h.gw.set(func(g *fakeGateway) {
		g.gatewayReply = func(int) string {
			port := g.srv.URL[strings.LastIndex(g.srv.URL, ":"):]
			return `{"url":"wss://localhost` + port + `/websocket/","session_start_limit":{"total":1000,"remaining":99,"reset_after":1000,"max_concurrency":1}}`
		}
	})
	h.start(t)
	h.waitDone(t)
	if st := h.s.Status(); st.State != StateTerminal || !strings.Contains(st.Reason, "TLS") {
		t.Errorf("%+v", st)
	}
}

func TestBackoffLadderAndShortConnections(t *testing.T) {
	// 每条连接都撑过 5 秒（拨快时钟）再断：按阶梯 1、2、5、10、30、60、60 秒。
	h := newHarness(t, nil)
	h.start(t)
	sc := h.gw.next(t)
	for i, want := range []time.Duration{time.Second, 2 * time.Second, 5 * time.Second, 10 * time.Second, 30 * time.Second, time.Minute, time.Minute} {
		h.clk.Advance(6 * time.Second)
		n0 := len(h.clk.slept())
		sc.drop()
		sc = h.gw.next(t)
		if got := h.clk.maxSleepSince(n0); got < want-slack || got > want {
			t.Errorf("第 %d 次断线后等了 %s，应为 %s", i+1, got, want)
		}
	}
	// 在线满 5 分钟才清失败计数
	sc.setAutoAck(true)
	sc.handshake(t, 60000, readyFrame("s", 1))
	h.rec.next(t)
	h.waitState(t, StateOnline) // 在线的起点是 Handler 返回之后记的：没等就拨时钟，"在线满 5 分钟"会从拨过之后算起
	h.clk.Advance(6 * time.Minute)
	n0 := len(h.clk.slept())
	sc.drop()
	h.gw.next(t)
	if got := h.clk.maxSleepSince(n0); got < time.Second-slack || got > time.Second {
		t.Errorf("稳定在线之后应从 1 秒起：%s", got)
	}

	// 连续 3 次 5 秒内断开：至少等 60 秒
	h2 := newHarness(t, nil)
	h2.start(t)
	sc = h2.gw.next(t)
	var got []time.Duration
	for range 3 {
		n0 := len(h2.clk.slept())
		sc.drop()
		sc = h2.gw.next(t)
		got = append(got, h2.clk.maxSleepSince(n0))
	}
	// 等待从断开那一刻算到截止时刻；传给 Sleep 的是剩余时间，会比规定的短一点点（slack）
	if got[0] >= shortConnWait-slack || got[1] >= shortConnWait-slack || got[2] < shortConnWait-slack {
		t.Errorf("很快断开的等待：%v", got)
	}
}

func TestStopAndRestart(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.online(t, "session-A")
	if err := h.s.Start(context.Background()); err == nil {
		t.Error("运行中不能再 Start")
	}
	h.s.Stop()
	sc.waitClosed(t)
	if st := h.s.Status(); st.State != StateOffline {
		t.Errorf("%+v", st)
	}
	h.s.Stop() // 再停一次没事
	h.start(t)
	if f := h.gw.next(t).handshake(t, 45000, ""); opOf(f) != 6 {
		t.Fatalf("重新启动后 Resume：%v", f)
	}
}

// AppSecret、调用凭证不出现在日志、状态和 trace 里。
func TestSecretsStayOutOfLogsStatusAndTraces(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.online(t, "session-A")
	sc.closeWith(4004)
	next := h.gw.next(t)
	next.handshake(t, 45000, "")
	next.closeWith(4004)
	h.waitDone(t)
	texts := []string{h.logs.String(), fmt.Sprintf("%+v", h.s.Status())}
	for _, tr := range h.traces.all() {
		texts = append(texts, fmt.Sprintf("%+v", tr))
	}
	for _, text := range texts {
		if strings.Contains(text, testSecret) || strings.Contains(text, "TOKEN-SECRET") || strings.Contains(text, "session-A") {
			t.Errorf("泄露：%s", text)
		}
	}
	if !strings.Contains(h.logs.String(), "4004") {
		t.Errorf("日志应有关闭码：%s", h.logs.String())
	}
}

// slack：等待从断开那一刻算，测到的 sleep 会比规定的短几微秒到几毫秒（中间真实时间也在走）。
const slack = 200 * time.Millisecond

// 调用凭证到期：下一条连接的 Resume 用新换的凭证（缓存到期前 30 秒换新）。
func TestTokenRenewedForNextConnection(t *testing.T) {
	h := newHarness(t, nil)
	h.gw.set(func(g *fakeGateway) { g.expiresIn = 60 })
	h.start(t)
	sc := h.online(t, "session-A")
	h.clk.Advance(40 * time.Second)
	sc.drop()
	f := h.gw.next(t).handshake(t, 45000, "")
	if opOf(f) != 6 || dOf(f)["token"] != "QQBot TOKEN-SECRET-2" {
		t.Fatalf("应换新凭证再 Resume：%v", f)
	}
}

// 乱序：新建会话的 READY 之前先来一条分发事件。握手没走完，不交给 Handler（Status.Early 计数）；READY 之后照常。
func TestDispatchBeforeReady(t *testing.T) {
	h := newHarness(t, nil)
	h.start(t)
	sc := h.gw.next(t)
	sc.setAutoAck(true)
	sc.handshake(t, 60000, "")
	sc.send(`{"op":0,"id":"ev-ga","s":1,"t":"GROUP_ADD_ROBOT","d":{"timestamp":1796691600,"group_openid":"g1","op_member_openid":"u1"}}`)
	sc.send(readyFrame("session-A", 2))
	sc.send(groupAt(3, "m3"))
	for _, want := range []string{"READY/2", "GROUP_AT_MESSAGE_CREATE/3"} {
		if ev := h.rec.next(t); fmt.Sprintf("%s/%d", ev.Type, ev.Seq) != want {
			t.Fatalf("%s：%+v", want, ev)
		}
	}
	if rp := h.waitPoint(t, 3); rp == nil || rp.SessionID != "session-A" || rp.Seq != 3 {
		t.Errorf("%+v", rp)
	}
	if st := h.waitState(t, StateOnline); st.Early != 1 {
		t.Errorf("%+v", st)
	}
}

// allowLoopback 放行假网关（本机的 wss://）；生产的校验见 ValidGatewayURL。
func allowLoopback(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "wss" && (u.Hostname() == "127.0.0.1" || u.Hostname() == "localhost")
}

// setLedger 把记账整个换成 led（一份可信的取样：现在取的、4 小时后重置）。
func setLedger(t *testing.T, q *MemoryQuota, led QuotaLedger) {
	t.Helper()
	if err := q.UpdateQuota(context.Background(), func(l *QuotaLedger) error { *l = led; return nil }); err != nil {
		t.Fatal(err)
	}
}

func trustedLedger(url string, now time.Time, remaining int) QuotaLedger {
	return QuotaLedger{AppID: testAppID, URL: url, Total: 1000, Remaining: remaining, MaxConcurrency: 1, ResetKnown: true,
		ResetAt: now.Add(4 * time.Hour), RecheckAt: now.Add(4 * time.Hour), SampledAt: now}
}
