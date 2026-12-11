package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"
	"unsafe"

	"github.com/coder/websocket"

	"arris/internal/qqbot"
)

// 假的腾讯（HTTPS + 长连接 + 发消息），加一个照终端提示在群里操作的“人”，把流程完整跑一遍。
// 群号、成员号、消息号、会话号、昵称、消息原文都带 SECRET 或特定字样，最后断言它们不出现在报告和终端里。

const (
	fakeGroup  = "GROUP-OPENID-SECRET-1"
	fakeMember = "MEMBER-OPENID-SECRET-1"
	otherGroup = "GROUP-OPENID-SECRET-OTHER"
	otherUser  = "MEMBER-OPENID-SECRET-OTHER"
	fakeNick   = "昵称张三丰"
	fakeText   = "今天的流水是多少"
)

var sensitive = []string{testSecret, testAppID, "TOKEN-SECRET", "GROUP-OPENID-SECRET", "MEMBER-OPENID-SECRET", "MSG-ID-SECRET",
	"EVENT-ID-SECRET", "IDX-SECRET", "SESSION-SECRET", "BOT-ID-SECRET", fakeNick, fakeText, "重复的一句话", "UNION-SECRET"}

type sentMsg struct {
	path    string
	content string
	msgID   string
	seq     int
}

type logged struct {
	s     int
	frame string
}

type fakeSession struct {
	id  string
	seq int
	log []logged
}

type liveConn struct {
	c    *websocket.Conn
	sess *fakeSession
}

type fakeTencent struct {
	t   *testing.T
	srv *httptest.Server

	mu         sync.Mutex
	tokenN     int
	sessions   map[string]*fakeSession
	current    *fakeSession
	live       *liveConn
	wsConns    int
	sends      []sentMsg
	used       map[string]bool
	count      map[string]int
	push       bool
	deny26     bool        // 订 1<<26 时关 4014
	onSend     func(n int) // 收到第 n 条消息时（持有 mu）
	sendStatus int         // 不为 0 时发消息一律回这个状态码和 sendBody
	sendBody   string
	gatewayRaw string // 不为空时 /gateway/bot 回它
	wsStatus   int    // 不为 0 时长连接升级一律回这个状态码

	gatewayN    int    // /gateway/bot 被请求了几次
	failMessage string // 不为空时发消息失败的 message 用它（默认 "x"）
	traceHeader string // 不为空时发消息失败的追踪编号放在回复头 X-Tps-trace-ID（回复体不带 trace_id）
	stateStatus int    // 不为 0 时 bot_state 回这个状态码和 stateBody
	stateBody   string
	stateCalls  []string // bot_state 请求的路径
	stateAt     []int    // bot_state 请求时已经收到几条消息
}

func newFakeTencent(t *testing.T) *fakeTencent {
	f := &fakeTencent{t: t, sessions: map[string]*fakeSession{}, used: map[string]bool{}, count: map[string]int{}, push: true, deny26: true}
	f.srv = httptest.NewUnstartedServer(f)
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeTencent) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	path := r.URL.Path
	for _, p := range []string{"/new", "/old"} {
		path = strings.TrimPrefix(path, p)
	}
	switch {
	case path == "/app/getAppAccessToken":
		var in map[string]string
		if json.Unmarshal(body, &in) != nil || in["appId"] != testAppID || in["clientSecret"] != testSecret {
			io.WriteString(w, `{"code":100016,"message":"invalid"}`)
			return
		}
		f.mu.Lock()
		f.tokenN++
		n := f.tokenN
		f.mu.Unlock()
		fmt.Fprintf(w, `{"access_token":"TOKEN-SECRET-%d","expires_in":"7200"}`, n)
	case path == "/gateway/bot":
		f.mu.Lock()
		f.gatewayN++
		raw := f.gatewayRaw
		f.mu.Unlock()
		if raw != "" {
			io.WriteString(w, raw)
			return
		}
		fmt.Fprintf(w, `{"url":"wss://%s/websocket/","shards":1,"session_start_limit":{"total":1000,"remaining":990,"reset_after":14400000,"max_concurrency":1}}`,
			strings.TrimPrefix(f.srv.URL, "https://"))
	case path == "/websocket/":
		f.serveWS(w, r)
	case strings.HasPrefix(path, "/v2/groups/") && strings.HasSuffix(path, "/bot_state") && r.Method == http.MethodGet:
		f.botState(w, r.URL.EscapedPath())
	case strings.HasPrefix(path, "/v2/"):
		f.message(w, path, body)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeTencent) message(w http.ResponseWriter, path string, body []byte) {
	var b struct {
		Content  string `json:"content"`
		Markdown struct {
			Content string `json:"content"`
		} `json:"markdown"`
		MsgID  string `json:"msg_id"`
		MsgSeq int    `json:"msg_seq"`
	}
	_ = json.Unmarshal(body, &b)
	content := b.Content + b.Markdown.Content
	f.mu.Lock()
	defer f.mu.Unlock()
	f.sends = append(f.sends, sentMsg{path: path, content: content, msgID: b.MsgID, seq: b.MsgSeq})
	if f.onSend != nil {
		f.onSend(len(f.sends))
	}
	if f.sendStatus != 0 {
		w.WriteHeader(f.sendStatus)
		io.WriteString(w, f.sendBody)
		return
	}
	fail := func(code int) {
		msg := f.failMessage
		if msg == "" {
			msg = "x"
		}
		if f.traceHeader != "" {
			w.Header().Set("X-Tps-trace-ID", f.traceHeader)
			w.WriteHeader(http.StatusBadRequest)
			fmt.Fprintf(w, `{"err_code":%d,"message":%q}`, code, msg)
			return
		}
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"err_code":%d,"message":%q,"trace_id":"TRACE"}`, code, msg)
	}
	if b.MsgID != "" {
		key := fmt.Sprintf("%s/%d", b.MsgID, b.MsgSeq)
		if f.used[key] {
			fail(40054005)
			return
		}
		f.used[key] = true
		if f.count[b.MsgID]++; f.count[b.MsgID] > 5 {
			fail(40034128)
			return
		}
	} else if !f.push {
		fail(40034105)
		return
	}
	switch {
	case utf8.RuneCountInString(content) > 1500:
		fail(40054007)
	case strings.Contains(content, "203.0.113.10"):
		fail(40054010)
	default:
		fmt.Fprintf(w, `{"id":"OUT-%d","timestamp":"2026-12-08T10:00:00+08:00"}`, len(f.sends))
	}
}

// botState 是“获取机器人群内状态”：默认回三个字段齐全的成功（带一个不该进报告的编号）。
func (f *fakeTencent) botState(w http.ResponseWriter, path string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stateCalls = append(f.stateCalls, strings.TrimPrefix(strings.TrimPrefix(path, "/new"), "/old"))
	f.stateAt = append(f.stateAt, len(f.sends))
	if f.stateStatus != 0 {
		w.WriteHeader(f.stateStatus)
		io.WriteString(w, f.stateBody)
		return
	}
	io.WriteString(w, `{"allow_proactive_msg":false,"recv_msg_setting":"only_mention","member_openid":"MEMBER-OPENID-SECRET-BOT","joined_at":1765000000,"member_role":"member"}`)
}

func (f *fakeTencent) serveWS(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	status := f.wsStatus
	if status != 0 {
		f.wsConns++
	}
	f.mu.Unlock()
	if status != 0 {
		w.WriteHeader(status)
		return
	}
	c, err := websocket.Accept(w, r, nil)
	if err != nil {
		return
	}
	f.mu.Lock()
	f.wsConns++
	f.mu.Unlock()
	ctx := context.Background()
	write := func(s string) {
		wctx, cancel := context.WithTimeout(ctx, 3*time.Second)
		defer cancel()
		_ = c.Write(wctx, websocket.MessageText, []byte(s))
	}
	write(`{"op":10,"d":{"heartbeat_interval":1000}}`)
	var mine *liveConn
	defer func() {
		f.mu.Lock()
		if f.live == mine {
			f.live = nil
		}
		f.mu.Unlock()
		_ = c.CloseNow()
	}()
	for {
		_, data, err := c.Read(ctx)
		if err != nil {
			return
		}
		var fr struct {
			Op int `json:"op"`
			D  struct {
				Token     string `json:"token"`
				Intents   int64  `json:"intents"`
				SessionID string `json:"session_id"`
				Seq       int    `json:"seq"`
			} `json:"d"`
		}
		_ = json.Unmarshal(data, &fr)
		if fr.Op != 1 && !strings.HasPrefix(fr.D.Token, "QQBot TOKEN-SECRET-") {
			_ = c.Close(4004, "auth")
			return
		}
		switch fr.Op {
		case 1:
			write(`{"op":11}`)
		case 2:
			if fr.D.Intents&int64(qqbot.IntentInteraction) != 0 && f.deny26 {
				_ = c.Close(4014, "intents")
				return
			}
			f.mu.Lock()
			sess := &fakeSession{id: fmt.Sprintf("SESSION-SECRET-%d", len(f.sessions)+1), seq: 1}
			f.sessions[sess.id], f.current = sess, sess
			mine = &liveConn{c: c, sess: sess}
			f.live = mine
			write(fmt.Sprintf(`{"op":0,"s":1,"t":"READY","d":{"version":1,"session_id":%q,"user":{"id":"BOT-ID-SECRET","username":"机器人XYZ","bot":true},"shard":[0,1]}}`, sess.id))
			f.mu.Unlock()
		case 6:
			f.mu.Lock()
			sess := f.sessions[fr.D.SessionID]
			if sess == nil {
				f.mu.Unlock()
				write(`{"op":9,"d":false}`)
				continue
			}
			for _, l := range sess.log {
				if l.s > fr.D.Seq {
					write(l.frame)
				}
			}
			sess.seq++
			write(fmt.Sprintf(`{"op":0,"s":%d,"t":"RESUMED","d":""}`, sess.seq))
			mine = &liveConn{c: c, sess: sess}
			f.live = mine
			f.mu.Unlock()
		}
	}
}

// emit 在当前会话里发一个事件（s 由假网关编）。没连着时只记下来，Resume 时补发。
func (f *fakeTencent) emit(frame func(s int) string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.emitLocked(frame)
}

// emitLocked 同 emit，调用方已经持有 mu（比如在 onSend 里）。
func (f *fakeTencent) emitLocked(frame func(s int) string) {
	sess := f.current
	if sess == nil {
		f.t.Error("还没有会话")
		return
	}
	sess.seq++
	fr := frame(sess.seq)
	sess.log = append(sess.log, logged{sess.seq, fr})
	if f.live != nil && f.live.sess == sess {
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()
		_ = f.live.c.Write(ctx, websocket.MessageText, []byte(fr))
	}
}

// atFrom：group 里 member 发的 @机器人。extra 是 d 里另加的 JSON 片段（以逗号开头）。
func (f *fakeTencent) atFrom(group, member string, bot bool, name, content, ref string, msgType int, extra string) {
	ext := `"msg_idx=IDX-SECRET-` + name + `"`
	if ref != "" {
		ext += `,"ref_msg_idx=IDX-SECRET-` + ref + `"`
	}
	ts := time.Now().In(time.FixedZone("CST", 8*3600)).Format(time.RFC3339)
	f.emit(func(s int) string {
		return fmt.Sprintf(`{"op":0,"id":"EVENT-ID-SECRET-%s","s":%d,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"MSG-ID-SECRET-%s",`+
			`"group_openid":%q,"author":{"id":%q,"member_openid":%q,"member_role":"owner","member_nickname":%q,"union_openid":"UNION-SECRET","bot":%v},`+
			`"content":%q,"timestamp":%q,"message_type":%d,"message_scene":{"source":"default","ext":[%s]}%s}}`,
			name, s, name, group, member, member, fakeNick, bot, content, ts, msgType, ext, extra)
	})
}

func (f *fakeTencent) at(name, content, ref string, msgType int) {
	f.atFrom(fakeGroup, fakeMember, false, name, content, ref, msgType, "")
}

func (f *fakeTencent) groupSwitch(t string) {
	f.emit(func(s int) string {
		return fmt.Sprintf(`{"op":0,"id":"EVENT-ID-SECRET-%s","s":%d,"t":%q,"d":{"timestamp":%d,"group_openid":%q,"op_member_openid":%q}}`,
			t, s, t, time.Now().Unix(), fakeGroup, fakeMember)
	})
}

func (f *fakeTencent) setPush(v bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.push = v
}

func (f *fakeTencent) snapshot() ([]sentMsg, int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentMsg(nil), f.sends...), f.wsConns
}

// watchWriter 是终端：记下输出，让“人”等某句提示出现。
type watchWriter struct {
	mu    sync.Mutex
	b     bytes.Buffer
	ended bool // 探测已经结束：不会再有新提示
}

func (w *watchWriter) end() {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.ended = true
}

func (w *watchWriter) done() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.ended
}

func (w *watchWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func (w *watchWriter) String() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.String()
}

// waitFor 等 text 在 from 之后出现，返回它之后的位置。
func (w *watchWriter) waitFor(text string, from int) (int, bool) {
	deadline := time.Now().Add(humanWait)
	for time.Now().Before(deadline) {
		ended := w.done()
		s := w.String()
		if i := strings.Index(s[min(from, len(s)):], text); i >= 0 {
			return from + i + len(text), true
		}
		if ended { // 探测结束了还没有：不会再有
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	return from, false
}

// fastClock：长连接的等待（5 秒窗口、退避）不真等，把时钟往前拨。
type fastClock struct {
	mu     sync.Mutex
	offset time.Duration
}

func (c *fastClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return time.Now().Add(c.offset)
}

func (c *fastClock) Sleep(ctx context.Context, d time.Duration) error {
	c.mu.Lock()
	c.offset += max(d, 0)
	c.mu.Unlock()
	time.Sleep(time.Millisecond)
	return ctx.Err()
}

// allowLoopback 放行假腾讯（本机的 wss://）；生产的校验是 qqbot.ValidGatewayURL。
func allowLoopback(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "wss" && u.Hostname() == "127.0.0.1"
}

type probeRun struct {
	f      *fakeTencent
	app    *app
	out    *watchWriter
	term   *watchWriter
	stdin  *io.PipeWriter
	stdinR *io.PipeReader
	dir    string
	timing flowTiming
	humans sync.WaitGroup
}

// act 让“人”在另一个 goroutine 里照提示操作；run 结束时等它们都退出（测试结束之后不会再有人写日志）。
func (p *probeRun) act(do func()) {
	p.humans.Add(1)
	go func() {
		defer p.humans.Done()
		do()
	}()
}

// humanWait 是测试里“等人、等对方”的上限：探测等确认、等口令、等 @、等上线、断开后等人发完，终端里的“人”等提示，
// 都是条件一成立就往下走，只有出错时才会等满。原来是几秒，机器一忙（CI 带 -race、本机同时跑别的测试）就偶发不够。
// 要测“过期、超时”的用例各自把对应的时间设短；断开等人的那几步由“人”发完之后回车提前结束。
const humanWait = 60 * time.Second

func newProbeRun(t *testing.T) *probeRun {
	t.Helper()
	f := newFakeTencent(t)
	pr, pw := io.Pipe()
	t.Cleanup(func() { pw.Close() })
	clk := &fastClock{}
	p := &probeRun{f: f, out: &watchWriter{}, term: &watchWriter{}, stdin: pw, stdinR: pr, dir: filepath.Join(t.TempDir(), "data")}
	// settle、switchWait、replyEarly、replyLate 在成功的路径上也会等满（核对晚到的第二个来源、说做完了之后等事件、回复时效），
	// 保持短的；不会有东西来时等满是对的
	p.timing = flowTiming{wait: humanWait, confirm: humanWait, codeTTL: humanWait, settle: 500 * time.Millisecond, switchWait: 300 * time.Millisecond,
		resumeHold: humanWait, online: humanWait, sendGap: time.Millisecond, clockSkew: 30 * time.Second, longWindows: []time.Duration{200 * time.Millisecond},
		replyEarly: 300 * time.Millisecond, replyLate: 600 * time.Millisecond}
	p.app = &app{
		stdout: p.out, stderr: p.term, stdin: pr,
		getenv: func(k string) string {
			return map[string]string{envAppID: testAppID, envAppSecret: testSecret}[k]
		},
		now: func() time.Time { return time.Date(2026, 12, 8, 7, 30, 0, 0, time.UTC) },
		endpoints: []endpoint{
			{"新域名", f.srv.URL + "/new/app/getAppAccessToken", f.srv.URL + "/new"},
			{"旧域名", f.srv.URL + "/old/app/getAppAccessToken", f.srv.URL + "/old"},
		},
		newClient: func(appID, secret string) *qqbot.Client {
			c := qqbot.New(appID, secret)
			c.HTTP = f.srv.Client()
			return c
		},
		allowGateway: allowLoopback,
		streamHook:   func(o *qqbot.StreamOptions) { o.Now, o.Sleep = clk.Now, clk.Sleep },
		timing:       &p.timing,
	}
	return p
}

func (p *probeRun) run(ctx context.Context, args ...string) int {
	code := p.app.run(ctx, append(args, "--data", p.dir))
	p.term.end()
	_ = p.stdinR.Close() // 探测不再读输入：之后“人”的输入直接失败，不会卡住
	p.humans.Wait()
	return code
}

func (p *probeRun) report(t *testing.T) string {
	t.Helper()
	list, _ := filepath.Glob(filepath.Join(p.dir, "qqprobe-*.txt"))
	if len(list) != 1 {
		t.Fatalf("报告文件：%v", list)
	}
	data, err := os.ReadFile(list[0])
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

// human 照提示操作：等某句提示出现，做一件事。
type human struct {
	t    *testing.T
	p    *probeRun
	pos  int
	code string
}

func (h *human) on(text string, do func()) bool {
	pos, ok := h.p.term.waitFor(text, h.pos)
	if !ok {
		if !h.p.term.done() { // 探测提前结束（停止、作废）时提示本来就不会出现，对错由各测试的断言判断
			h.t.Errorf("等不到提示“%s”；终端：\n%s", text, h.p.term.String())
		}
		return false
	}
	h.pos = pos
	afterPrompt()
	do()
	return true
}

// afterPrompt 等本机时钟走过看到提示的这一刻再动手。探测只认“提示之后收到”的 @ 和开关事件（收到时刻 After 提示时刻），
// 而 Windows 上 time.Now() 跟着时钟中断一跳一跳地走（本机实测 0.5～1 毫秒一跳，默认可到 15.6 毫秒）：假的“人”看到提示
// 不到一毫秒就 @ 了，收到时刻和提示时刻落在同一跳里、两者相等，这条就不算数——口令一直等到过期，一条都不发。
// 真人不会在同一跳里做出反应。
func afterPrompt() {
	seen := time.Now()
	for !time.Now().After(seen) {
		time.Sleep(100 * time.Microsecond)
	}
}

var codeRE = regexp.MustCompile(`口令：探测 (\d{6})`)

// bind 等终端显示口令，读出来。
func (h *human) bind() bool {
	return h.on("口令：探测 ", func() {
		m := codeRE.FindStringSubmatch(h.p.term.String())
		if m == nil {
			h.t.Error("终端里没有口令")
			return
		}
		h.code = m[1]
	})
}

func (h *human) say(line string) { _, _ = io.WriteString(h.p.stdin, line+"\n") }

func assertClean(t *testing.T, what, text string) {
	t.Helper()
	for _, s := range sensitive {
		if strings.Contains(text, s) {
			t.Errorf("%s 里出现了 %q", what, s)
		}
	}
}

var prefixRE = regexp.MustCompile(`^【探测 (\d+)/(\d+)】`)

// assertSends：每条都带前缀、编号不重复、都发往绑定的那个群、不 @全体、不超过 max 条。
func assertSends(t *testing.T, sends []sentMsg, total, max int) {
	t.Helper()
	if len(sends) > max {
		t.Errorf("发了 %d 条，超过 %d", len(sends), max)
	}
	seen := map[string]bool{}
	for _, s := range sends {
		m := prefixRE.FindStringSubmatch(s.content)
		if m == nil || m[2] != fmt.Sprint(total) {
			t.Errorf("没有前缀：%.40q", s.content)
			continue
		}
		if s.path != "/v2/groups/"+fakeGroup+"/messages" {
			t.Errorf("发错地方：%s", s.path)
		}
		if strings.Contains(s.content, "at-everyone") {
			t.Errorf("不能 @全体：%s", m[0])
		}
		if seen[m[1]] {
			t.Errorf("编号重复：%s", m[0])
		}
		seen[m[1]] = true
	}
}

// confirmBind：终端问“是你刚发的那条吗”时输入 y。
func (h *human) confirmBind() bool {
	return h.on("是你刚发的那条吗", func() { h.say("y") })
}

// defaultHuman 照默认流程操作；before 在带口令 @ 之前执行（比如别的群先 @）。
func defaultHuman(h *human, before func()) func() {
	p := h.p
	return func() {
		_ = h.on("继续输入 y 回车", func() { h.say("y") }) &&
			h.bind() &&
			h.on("等待中", func() {
				if before != nil {
					before()
				}
				p.f.at("A1", fakeText+" 探测 "+h.code, "", 0)
			}) &&
			h.confirmBind() &&
			h.on("把同一句话连发两次", func() { p.f.at("A2", "重复的一句话", "", 0); p.f.at("A3", "重复的一句话", "", 0) }) &&
			h.on("引用上面任意一条", func() { p.f.at("A4", "引用", "A2", 103) }) &&
			h.on("已断开", func() { droppedTwo(h) }) &&
			h.on("停用群消息推送", func() {
				p.f.setPush(false)
				p.f.groupSwitch(qqbot.EventGroupMsgReject)
			}) &&
			h.on("推送停用中", func() { p.f.at("D", "停用时", "", 0) }) &&
			h.on("重新启用群消息推送", func() {
				p.f.setPush(true)
				p.f.groupSwitch(qqbot.EventGroupMsgReceive)
			})
	}
}

// defaultHumanUntilSwitch 照默认流程做到开关之前。
func defaultHumanUntilSwitch(h *human) bool {
	p := h.p
	return h.on("继续输入 y 回车", func() { h.say("y") }) &&
		h.bind() &&
		h.on("等待中", func() { p.f.at("A1", "探测 "+h.code, "", 0) }) &&
		h.confirmBind() &&
		h.on("把同一句话连发两次", func() { p.f.at("A2", "重复的一句话", "", 0); p.f.at("A3", "重复的一句话", "", 0) }) &&
		h.on("引用上面任意一条", func() { p.f.at("A4", "引用", "A2", 103) }) &&
		h.on("已断开", func() { droppedTwo(h) })
}

// droppedTwo：断开期间 @ 两条，发完回车提前恢复（不靠断开的时长赶在恢复之前发完）。
func droppedTwo(h *human) {
	h.p.f.at("B", "断开时一", "", 0)
	h.p.f.at("C", "断开时二", "", 0)
	h.say("")
}

func TestDefaultFlowAgainstFakeTencent(t *testing.T) {
	p := newProbeRun(t)
	h := &human{t: t, p: p}
	done := make(chan struct{})
	p.act(func() {
		defer close(done)
		// 绑定之前：别的群的机器人带着口令、别的群和同一个群的别人不带口令先 @；都不算候选
		defaultHuman(h, func() {
			p.f.atFrom(otherGroup, otherUser, true, "X1", "探测 "+h.code, "", 0, "")
			p.f.atFrom(otherGroup, otherUser, false, "X2", "没有口令", "", 0, `,"OUTSIDE_GROUP_KEY":false`)
			p.f.atFrom(fakeGroup, otherUser, false, "X3", "没有口令", "", 0, "")
		})()
	})
	code := p.run(context.Background())
	<-done
	text := p.report(t)
	term := p.term.String()
	sends, conns := p.f.snapshot()
	if code != exitOK {
		t.Errorf("退出码 %d", code)
	}
	if len(sends) != 22 {
		t.Errorf("应发 22 条，发了 %d 条", len(sends))
	}
	assertSends(t, sends, 22, 22)
	if conns > 6 {
		t.Errorf("长连接 %d 次，超过确认时说的 6 次", conns)
	}
	t.Logf("默认：建连 %d 次（确认时显示 6）、发了 %d 条（确认时显示 22）", conns, len(sends))
	for _, want := range []string{
		"| 5 | 确认 |  | 已确认 |", "| 6 | 建长连接（意图 1<<25） | P01 P04 | 成功 |", "| 在要测的群里 @机器人，带上终端显示的口令 | P01 P05 P09 | 已绑定 |",
		"| 被动回复：序号 1、重复 1、2～6 | P07 | 发出 7 条，成功 5 |",
		"| 2 | 1 | 重复序号1 | 失败 | 400 | 40054005 | duplicate |", "| 7 | 6 | 被动回复 序号6 | 失败 | 400 | 40034128 | reply_expired |",
		"RESUMED，补发 @ 2 条", "RESUMED，补发 5 条", "| 5/5 | 0 | 5/5 | 5/5 | 5/5 | 5/5 |",
		"| 9 | 中文 2000 字 | 否 | 2000 | ", "| 失败 | 400 | 40054007 | content_rejected |", "| 16 | Markdown IP 链接 | 是 |",
		"| 停用后 主动 | GROUP_MSG_REJECT | 失败 | 40034105 |", "| 停用后 被动 | — | 成功 |  |", "| 启用后 主动 | GROUP_MSG_RECEIVE | 成功 |  |",
		"| 建长连接（意图 1<<25 + 1<<26） | P01 | 失败 |  | 4014 |", "关闭码 4014：intents 未获授权",
		"| A2、A3 的 content | 相同 |", "| A2、A3 的 d.id | 不同 |", "| A2、A3 的 msg_idx | 不同 |", "| A4 的 message_type | 103 |",
		"| A4 的 ref_msg_idx 指向 | A2 |", "| author.id 等于 member_openid | 6/6 |", "| GROUP_MSG_REJECT 的操作人与操作人 | 相同 |",
		"| author.member_nickname | string | 5 |", "- READY：version 1；shard 回包 [0,1]；user.bot 是；s 1", "| 开始 | 0 秒 | 990 |", "| 结束 |",
		"绑定之前的 @ 消息 ×3", "- 建长连接：用了 4 次，上限 6", "- 往群里发：发了 22 条，上限 22", "- 留存：",
		"- P11 按钮", "- P16 积压带出（依赖平台）", "脱敏复查：替换 0 处",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”", want)
		}
	}
	// 假腾讯在 127.0.0.1 上：只有网关地址这一条不符，别的都和本包的假设一致
	_, after, _ := strings.Cut(text, "、与本包现有假设不符的地方\n")
	mism, _, _ := strings.Cut(after, "\n\n")
	for _, l := range strings.Split(mism, "\n") {
		if !strings.Contains(l, "网关地址不是 qq.com 下的 wss:// 地址") {
			t.Errorf("不该有的不符：%s", l)
		}
	}
	if t.Failed() || testing.Verbose() {
		t.Logf("报告：\n%s\n终端：\n%s", text, term)
	}
	assertClean(t, "报告", text)
	assertClean(t, "终端", term)
	assertClean(t, "标准输出", p.out.String())
	if strings.Contains(text, h.code) || strings.Contains(text, "OUTSIDE_GROUP_KEY") {
		t.Error("口令、别的群的键名不该进报告")
	}
	for _, want := range []string{"[6/20] 建长连接（意图 1<<25）", "       成功", "候选 1：", "群内角色 owner", "已绑定",
		"【探测 2/22】重复序号1  失败 40054005", "往群里发        最多 22 条", "建长连接        最多 6 次"} {
		if !strings.Contains(term, want) {
			t.Errorf("终端里缺“%s”：\n%s", want, term)
		}
	}
}

// 第 1 条：两个不同群的人带着同一个有效口令 @，不论谁先到，整次绑定作废，一条都不发。
func TestTwoSourcesWithSameCodeSendNothing(t *testing.T) {
	for _, order := range []string{"别的群先到", "目标群先到", "确认提示之后才到", "按 y 之后才到"} {
		t.Run(order, func(t *testing.T) {
			p := newProbeRun(t)
			// 晚到的第二个来源要在核对的那段时间里送到：放宽到 humanWait（第二个来源一到就作废，不会等满）
			p.timing.settle = humanWait
			h := &human{t: t, p: p}
			p.act(func() {
				_ = h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() && h.on("等待中", func() {
					switch order {
					case "别的群先到":
						p.f.atFrom(otherGroup, otherUser, false, "O1", "探测 "+h.code, "", 0, "")
						p.f.at("A1", "探测 "+h.code, "", 0)
					case "目标群先到":
						p.f.at("A1", "探测 "+h.code, "", 0)
						p.f.atFrom(otherGroup, otherUser, false, "O1", "探测 "+h.code, "", 0, "")
					default:
						p.f.at("A1", "探测 "+h.code, "", 0)
					}
				}) && h.on("是你刚发的那条吗", func() {
					if order == "确认提示之后才到" {
						p.f.atFrom(fakeGroup, otherUser, false, "O1", "探测 "+h.code, "", 0, "") // 同一个群的另一个人
					}
					h.say("y")
				}) && order == "按 y 之后才到" && h.on("核对有没有别的来源", func() {
					// 路上晚到的：确认之后、核对的那几秒之内才到
					p.f.atFrom(otherGroup, otherUser, false, "O1", "探测 "+h.code, "", 0, "")
				})
			})
			if code := p.run(context.Background()); code != exitIncomplete {
				t.Errorf("退出码 %d", code)
			}
			if sends, _ := p.f.snapshot(); len(sends) != 0 {
				t.Fatalf("口令出现在两个来源还发了 %d 条", len(sends))
			}
			text := p.report(t)
			for _, want := range []string{"| 在要测的群里 @机器人，带上终端显示的口令 | P01 P05 P09 | 作废（口令出现在多个来源） |",
				"口令出现在多个来源", "已跳过（没有绑定群）"} {
				if !strings.Contains(text, want) {
					t.Errorf("报告里缺“%s”：\n%s", want, text)
				}
			}
		})
	}
}

// 第 1 条：不确认、口令过期、author.bot 类型不对，都不绑定，一条都不发；口令用完就从流程对象上清掉。
func TestBindingNeedsLocalConfirmation(t *testing.T) {
	for _, tc := range []struct {
		name string
		ttl  time.Duration // 要等到过期的用例才设短
		act  func(h *human)
		want string
	}{
		{"不确认", humanWait, func(h *human) {
			_ = h.on("等待中", func() { h.p.f.at("A1", "探测 "+h.code, "", 0) }) && h.on("是你刚发的那条吗", func() { h.say("n") })
		}, "未确认（操作的人没有确认候选）"},
		{"过期", 600 * time.Millisecond, func(h *human) {}, "口令过期"},
		{"bot 类型不对", 600 * time.Millisecond, func(h *human) {
			_ = h.on("等待中", func() {
				h.p.f.emit(func(s int) string {
					return fmt.Sprintf(`{"op":0,"id":"EVENT-ID-SECRET-B","s":%d,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"MSG-ID-SECRET-B","group_openid":%q,`+
						`"author":{"member_openid":%q,"bot":"false"},"content":"探测 %s","timestamp":%q}}`, s, fakeGroup, fakeMember, h.code,
						time.Now().Format(time.RFC3339))
				})
			})
		}, "口令过期"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProbeRun(t)
			p.timing.codeTTL = tc.ttl
			h := &human{t: t, p: p}
			p.act(func() {
				if h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() {
					tc.act(h)
				}
			})
			p.run(context.Background())
			if sends, _ := p.f.snapshot(); len(sends) != 0 {
				t.Fatalf("发了 %d 条", len(sends))
			}
			if text := p.report(t); !strings.Contains(text, "| P01 P05 P09 | "+tc.want+" |") {
				t.Errorf("报告里缺“%s”：\n%s", tc.want, text)
			}
		})
	}
	// 绑定结束（这里是过期）之后口令从流程对象上清掉，之后带口令的 @ 不再留存
	p := newProbeRun(t)
	p.timing.codeTTL = 100 * time.Millisecond
	c := p.app.newClient(testAppID, testSecret)
	c.APIBase, c.TokenURL = p.f.srv.URL, p.f.srv.URL+"/new/app/getAppAccessToken"
	f := newFlow(p.app, &report{}, c, p.timing, flowOptions{}, 20)
	f.lines = make(chan string)
	f.bind(context.Background())
	if f.bindCode != "" {
		t.Fatal("口令没清掉")
	}
}

// 第 2 条：节流间隔里收到 4915，之后一条也不发。
func TestBanDuringThrottleSendsNothing(t *testing.T) {
	p := newProbeRun(t)
	c := p.app.newClient(testAppID, testSecret)
	c.APIBase, c.TokenURL = p.f.srv.URL, p.f.srv.URL+"/new/app/getAppAccessToken"
	f := newFlow(p.app, &report{}, c, p.timing, flowOptions{}, 20)
	ctx := context.Background()
	_ = qqbot.RecordGateway(ctx, f.quota, testAppID, &qqbot.Gateway{URL: "wss://" + strings.TrimPrefix(p.f.srv.URL, "https://") + "/websocket/",
		SessionsTotal: 1000, SessionsRemaining: 990, MaxConcurrency: 1, ResetAfter: 4 * time.Hour}, time.Now())
	f.connect(ctx)
	defer f.stopStream()
	f.group, f.operator = fakeGroup, fakeMember
	p.f.mu.Lock()
	live := p.f.live.c
	p.f.mu.Unlock()
	f.t.sendGap, f.lastSend = 400*time.Millisecond, time.Now()
	go func() { time.Sleep(50 * time.Millisecond); _ = live.Close(4915, "") }()
	row := f.send(ctx, msgP06First, nil, 0)
	row2 := f.send(ctx, msgP06First+1, nil, 0)
	if sends, _ := p.f.snapshot(); len(sends) != 0 || row.res.text != "因终态跳过" || row2.res.text != "因终态跳过" {
		t.Fatalf("节流中封禁之后还发了：%d 条，%s / %s", len(sends), row.res.text, row2.res.text)
	}
	if !strings.Contains(f.stop, "4915") {
		t.Errorf("%s", f.stop)
	}
}

// 第 2 条：HTTP 429、401 不管正文里的业务码是什么都停下（业务码照常记）；之后一条也不发。
func TestHTTP429Or401StopsWhateverTheCode(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		result string
	}{
		{429, `{"code":40054005}`, "因限频跳过"},
		{429, `{}`, "因限频跳过"},
		{401, `{"err_code":40034006}`, "因终态跳过"},
		{200, `{"code":40034100,"message":"x"}`, "因限频跳过"},
	} {
		p := newProbeRun(t)
		p.f.sendStatus, p.f.sendBody = tc.status, tc.body
		h := &human{t: t, p: p}
		p.act(func() { _ = defaultHumanUntilSwitch(h) })
		p.run(context.Background())
		sends, _ := p.f.snapshot()
		if len(sends) != 1 {
			t.Errorf("%d %s：发了 %d 条", tc.status, tc.body, len(sends))
		}
		text := p.report(t)
		for _, want := range []string{"| 2 | 1 | 重复序号1 | " + tc.result + " |", "停止："} {
			if !strings.Contains(text, want) {
				t.Errorf("%d %s：报告里缺“%s”：\n%s", tc.status, tc.body, want, text)
			}
		}
	}
}

// 第 2 条：长连接升级回 429：停下，之后不再拨号。
func TestUpgrade429InProbeStopsDialing(t *testing.T) {
	p := newProbeRun(t)
	p.f.wsStatus = 429
	h := &human{t: t, p: p}
	p.act(func() { h.on("继续输入 y 回车", func() { h.say("y") }) })
	if code := p.run(context.Background()); code != exitIncomplete {
		t.Errorf("退出码 %d", code)
	}
	if sends, conns := p.f.snapshot(); conns != 1 || len(sends) != 0 {
		t.Fatalf("升级 429 之后：连了 %d 次、发了 %d 条", conns, len(sends))
	}
	if text := p.report(t); !strings.Contains(text, "连接网关被限频（HTTP 429）") || !strings.Contains(text, "| 建长连接（意图 1<<25 + 1<<26） | P01 | 因终态跳过 |") {
		t.Errorf("%s", text)
	}
}

// 1：别的群先 @（机器人或普通人），负责人一直没带口令 @：一条都不发。
func TestOtherGroupFirstSendsNothing(t *testing.T) {
	p := newProbeRun(t)
	p.timing.codeTTL = 400 * time.Millisecond
	h := &human{t: t, p: p}
	p.act(func() {
		_ = h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() && h.on("等待中", func() {
			p.f.atFrom(otherGroup, otherUser, true, "X1", "探测 "+h.code, "", 0, "")  // 机器人：不认
			p.f.atFrom(otherGroup, otherUser, false, "X2", "随便说点", "", 0, "")       // 没口令：不认
			p.f.atFrom(fakeGroup, fakeMember, false, "X3", "探测 000000x", "", 0, "") // 口令不对
		})
	})
	if code := p.run(context.Background()); code != exitIncomplete {
		t.Errorf("退出码 %d", code)
	}
	if sends, _ := p.f.snapshot(); len(sends) != 0 {
		t.Fatalf("没绑定就发了：%v", sends)
	}
	text := p.report(t)
	if !strings.Contains(text, "| 在要测的群里 @机器人，带上终端显示的口令 | P01 P05 P09 | 口令过期 |") || !strings.Contains(text, "已跳过（没有绑定群）") {
		t.Errorf("%s", text)
	}
}

// 2、3：远端的 message、网络错误的原文、对方给的键名和事件名、别的主机和路径，一个字也不进报告和终端。
func TestReportWhitelist(t *testing.T) {
	markers := []string{"member=sample-member", "/private-route", "10.1.2.3", "SYNTHETIC_PREFIX", "private-host.invalid", "account-alias",
		"query-marker", "SYNTHETIC_ALIAS", "SYNTHETIC_EVENT_NAME", "SYNTHETIC_KEY", "OUTSIDE_GROUP_KEY"}
	check := func(t *testing.T, what string, texts ...string) {
		t.Helper()
		for _, text := range texts {
			for _, m := range markers {
				if strings.Contains(text, m) {
					t.Errorf("%s：出现了 %q", what, m)
				}
			}
		}
	}
	for _, mode := range []string{"502", "network", "secret"} {
		tr := newTestRun(t)
		tr.env = map[string]string{envAppID: testAppID, envAppSecret: "SYNTHETIC_PREFIX-with-a-suffix"}
		tr.app.newClient = func(id, sec string) *qqbot.Client {
			c := qqbot.New(id, sec)
			c.HTTP = &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
				switch {
				case mode == "network":
					return nil, fmt.Errorf("dial tcp 10.1.2.3:443: connect via private-host.invalid: unreachable")
				case strings.Contains(r.URL.Path, "AccessToken"):
					return reply(200, `{"access_token":"test-only-token-long","expires_in":7200}`), nil
				case mode == "secret":
					return reply(502, `{"message":"`+strings.Repeat("z", 190)+`SYNTHETIC_PREFIX"}`), nil
				}
				return reply(502, `{"message":"member=sample-member, path=/private-route token=test-only-token-long"}`), nil
			})}
			return c
		}
		if code := tr.run(t, context.Background()); code != exitIncomplete {
			t.Errorf("%s：退出码 %d", mode, code)
		}
		check(t, mode, tr.report(t), tr.stdout.String(), tr.stderr.String())
		if strings.Contains(tr.report(t), "test-only-token-long") {
			t.Errorf("%s：凭证进了报告", mode)
		}
	}
	if got := gatewayLabel("wss://private-host.invalid/account-alias?ticket=query-marker"); got != "wss://（其他主机）（其他路径）（带查询参数）" {
		t.Errorf("%s", got)
	}
	if got := gatewayLabel("wss://api.bot.qq.com/websocket/"); got != "wss://api.bot.qq.com/websocket/" {
		t.Errorf("%s", got)
	}
	// 事件：不认识的事件名和键名、卡片的动态键、别的群的消息
	p := newProbeRun(t)
	// 只看报告里事件那几项：绑定之后人不再配合，余下等人的几步都等到超时
	p.timing.wait, p.timing.resumeHold = 500*time.Millisecond, 300*time.Millisecond
	h := &human{t: t, p: p}
	p.act(func() {
		_ = h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() &&
			h.on("等待中", func() { p.f.at("A1", "探测 "+h.code, "", 0) }) && h.confirmBind() &&
			h.on("把同一句话连发两次", func() {
				p.f.emit(func(s int) string {
					return fmt.Sprintf(`{"op":0,"s":%d,"t":"SYNTHETIC_EVENT_NAME","d":{"SYNTHETIC_KEY":"x"}}`, s)
				})
				p.f.atFrom(otherGroup, otherUser, false, "X1", "x", "", 0, `,"OUTSIDE_GROUP_KEY":false`)
				p.f.atFrom(fakeGroup, fakeMember, false, "A2", "x", "", 0, `,"ark_data":{"prompt":"p","fields":{"SYNTHETIC_ALIAS":"example"}},"SYNTHETIC_KEY":1`)
			})
	})
	p.run(context.Background())
	text := p.report(t)
	check(t, "事件", text, p.out.String(), p.term.String())
	for _, want := range []string{"不认识的类型 ×1", "别的群的 @ 消息 ×1", "群 @ 消息里有本包没解析的字段：2 个"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func reply(status int, body string) *http.Response {
	return &http.Response{StatusCode: status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(body))}
}

// 10（上一轮）：群主没切换开关（没有事件）时，相关的三条都不发；操作人说做完了但没事件，记“未知”。
func TestSwitchNeedsObservedEvent(t *testing.T) {
	p := newProbeRun(t)
	h := &human{t: t, p: p}
	p.act(func() {
		_ = defaultHumanUntilSwitch(h) && h.on("停用群消息推送", func() {}) && h.on("做完输入 y 回车", func() { h.say("y") })
	})
	p.run(context.Background())
	sends, _ := p.f.snapshot()
	for _, s := range sends {
		for _, n := range []string{"【探测 20/22】", "【探测 21/22】", "【探测 22/22】"} {
			if strings.HasPrefix(s.content, n) {
				t.Errorf("没观察到切换就发了 %s", n)
			}
		}
	}
	text := p.report(t)
	for _, want := range []string{"已确认，没收到事件（未知）", "| 停用 | 未知 | 没发 |  |", "已跳过（没观察到停用）"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
}

// 第 2 条：等绑定时长连接收到 4915（封禁）：停止，之后不再拨号、不再发，报告写“因终态跳过”。
func TestTerminalIsLatched(t *testing.T) {
	p := newProbeRun(t)
	h := &human{t: t, p: p}
	p.act(func() {
		_ = h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() && h.on("等待中", func() {
			p.f.mu.Lock()
			c := p.f.live.c
			p.f.mu.Unlock()
			_ = c.Close(4915, "")
		})
	})
	// 全开可选项：失效会话、长恢复、回复时效这几支也要先查停止状态
	if code := p.run(context.Background(), "--reply-window", "--long-resume", "--stale-resume"); code != exitIncomplete {
		t.Errorf("退出码 %d", code)
	}
	sends, conns := p.f.snapshot()
	if len(sends) != 0 || conns != 1 {
		t.Fatalf("终态之后还在动：发了 %d 条、连了 %d 次", len(sends), conns)
	}
	text := p.report(t)
	for _, want := range []string{"| 在要测的群里 @机器人，带上终端显示的口令 | P01 P05 P09 | 因终态跳过 |", "| 建长连接（意图 1<<25 + 1<<26） | P01 | 因终态跳过 |",
		"停止：长连接终态：关闭码 4915：机器人被封禁", "| 用失效的会话 Resume 一次 | P15 | 因终态跳过 |",
		"| 断开 0 秒，期间在绑定的群里 @机器人 发一条 | P02 | 因终态跳过 |", "| 在绑定的群里 @机器人 发一条消息，之后等 1 秒 | P07 | 因终态跳过 |"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
}

// 一直断线：自动重连也算进建连上限，实际连接数不超过确认时说的数。
func TestDialCapHonored(t *testing.T) {
	p := newProbeRun(t)
	h := &human{t: t, p: p}
	p.act(func() {
		_ = h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() && h.on("等待中", func() { h.keepDropping(12) })
	})
	p.run(context.Background())
	_, conns := p.f.snapshot()
	if conns > 6 {
		t.Fatalf("确认时说最多 6 次，实际 %d 次", conns)
	}
	if text := p.report(t); !strings.Contains(text, "- 建长连接：用了 6 次，上限 6") {
		t.Errorf("%s", text)
	}
}

// keepDropping 在等绑定的时候一次次断掉长连接（最多 times 次）：每次等探测连上新的一条再断。建连次数用完时探测不再重连，
// 绑定那一步以“长连接已停止”结束，这时就停手。按条件等，不按固定的时长（机器一忙，重连可能要好几百毫秒）。
func (h *human) keepDropping(times int) {
	p := h.p
	for range times {
		p.f.mu.Lock()
		prev, c := p.f.wsConns, p.f.live
		p.f.mu.Unlock()
		if c == nil {
			return
		}
		_ = c.c.CloseNow()
		deadline := time.Now().Add(humanWait)
		for {
			p.f.mu.Lock()
			ok := p.f.wsConns > prev && p.f.live != nil && p.f.live != c
			p.f.mu.Unlock()
			if ok {
				break
			}
			if s := p.term.String(); strings.Contains(s[min(h.pos, len(s)):], "长连接已停止") || p.term.done() {
				return
			}
			if !time.Now().Before(deadline) {
				h.t.Errorf("断开之后等不到重连，也等不到绑定结束；终端：\n%s", p.term.String())
				return
			}
			time.Sleep(time.Millisecond)
		}
	}
}

// 全开可选项：实际发送条数、建连次数都不超过确认时显示的两个数。
func TestAllOptionsWithinCaps(t *testing.T) {
	p := newProbeRun(t)
	// 三个断开窗口：人在断开期间 @ 一条、回车提前恢复（不靠窗口的长短赶在恢复之前发完）
	p.timing.longWindows = []time.Duration{humanWait, humanWait + time.Second, humanWait + 2*time.Second}
	p.f.deny26 = false
	h := &human{t: t, p: p}
	done := make(chan struct{})
	p.act(func() {
		defer close(done)
		defaultHuman(h, nil)()
		for i := range 3 {
			_ = h.on("期间在绑定的群里 @机器人 发一条", func() {}) && h.on("已断开", func() {
				p.f.at(fmt.Sprintf("L%d", i), "window", "", 0)
				h.say("")
			})
		}
		_ = h.on("之后等", func() {}) && h.on("等待中", func() { p.f.at("W", "window", "", 0) })
	})
	code := p.run(context.Background(), "--reply-window", "--long-resume", "--stale-resume")
	<-done
	sends, conns := p.f.snapshot()
	term := p.term.String()
	assertSends(t, sends, 24, 24)
	if !strings.Contains(term, "往群里发        最多 24 条") || !strings.Contains(term, "建长连接        最多 12 次") {
		t.Errorf("确认时应显示实际的上限：\n%s", term)
	}
	if conns > 12 || len(sends) != 24 || code != exitOK {
		t.Errorf("退出码 %d；建连 %d 次（上限 12）、发了 %d 条（应为 24）", code, conns, len(sends))
	}
	t.Logf("全开：建连 %d 次（确认时显示 12）、发了 %d 条（确认时显示 24）", conns, len(sends))
	text := p.report(t)
	for _, want := range []string{"| 失效会话 Resume | — | — | — | op 9 d=false", "| 23 | 1 | 被动回复 59 分钟 | 成功 |", "| 24 | 2 | 被动回复 61 分钟 | 成功 |",
		"消息发出 61 分钟后被动回复仍然成功", "| 建长连接（意图 1<<25 + 1<<26） | P01 | 成功 |"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”", want)
		}
	}
	if code != exitOK || t.Failed() {
		t.Logf("退出码 %d\n报告：\n%s\n终端：\n%s", code, text, term)
	}
	assertClean(t, "报告", text)
}

// 没有消息编号的 200 记“待核”，不算成功。
func TestReceiptMissingIsUnconfirmed(t *testing.T) {
	p := newProbeRun(t)
	p.f.sendStatus, p.f.sendBody = 200, `{}`
	h := &human{t: t, p: p}
	// 不切换开关：回车跳过那一步（不等它超时）
	p.act(func() { _ = defaultHumanUntilSwitch(h) && h.on("做完输入 y 回车", func() { h.say("") }) })
	p.run(context.Background())
	text := p.report(t)
	if !strings.Contains(text, "| 1 | 1 | 被动回复 序号1 | 待核 | 200 |  | unconfirmed |") || strings.Contains(text, "| 1 | 1 | 被动回复 序号1 | 成功 |") {
		t.Errorf("%s", text)
	}
}

// 第 4 条：用尽的锚点和重复投递的同一条消息不能当成新锚点；可选的回复时效那一步拿不到锚点时跳过，不 panic。
func TestExhaustedOrDuplicateAnchorsAreNotReused(t *testing.T) {
	p := newProbeRun(t)
	p.timing.wait = 400 * time.Millisecond
	c := p.app.newClient(testAppID, testSecret)
	f := newFlow(p.app, &report{}, c, p.timing, flowOptions{replyWindow: true}, 20)
	f.lines = make(chan string)
	f.group, f.operator = "G", "U"
	rec := func(id string) *got {
		return &got{at: time.Now(), typ: qqbot.EventGroupAtMessage,
			msg: &msgInfo{id: id, group: "G", sender: "U", ts: time.Now().Truncate(time.Second)}}
	}
	a1 := f.keep("A1", rec("same"))
	a1.used = a1.max
	// 等新 @ 时来的是 A1 的重投（同一个 d.id）：不算
	go func() {
		if _, ok := p.term.waitFor("等待中", 0); ok {
			time.Sleep(20 * time.Millisecond)
			f.mu.Lock()
			f.events = append(f.events, rec("same"))
			f.mu.Unlock()
			select {
			case f.notify <- struct{}{}:
			default:
			}
		}
	}()
	if a := f.nextAnchor(context.Background()); a != nil {
		t.Fatalf("拿到了不能用的锚点：%+v", a)
	}
	if f.anchorFor("A1") != nil || f.keep("W", rec("same")) != nil {
		t.Fatal("用尽的、重投的都不该给锚点")
	}
	// 回复时效那一步：只来了重投，跳过、不 panic
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		f.stream = nil
		f.dial = qqbot.NewDialBudget(0)
		f.replyWindowStep(context.Background())
	}()
	if panicked != nil {
		t.Fatalf("panic：%v", panicked)
	}
	// 任何一步 panic：锁存成停止，报告照样能写
	f2 := newFlow(p.app, &report{}, c, p.timing, flowOptions{}, 20)
	f2.safe(context.Background(), func(context.Context) {
		var m map[string]*anchor
		_ = m["x"].used
	})
	if f2.stopResult != "因程序错误跳过" || !strings.Contains(f2.stop, "程序错误") {
		t.Fatalf("%q %q", f2.stopResult, f2.stop)
	}
}

// 第 5 条：留存按流程对象实际引用的字节算（正文、附件、嵌套元素不再被引用），READY 不被样本上限挡。
func TestRetainedBytesCoverParsedContent(t *testing.T) {
	f := newFlow(&app{stderr: io.Discard}, &report{}, nil, defaultTiming(), flowOptions{}, 20)
	for i := range 5100 {
		raw := fmt.Sprintf(`{"op":0,"t":"C2C_MESSAGE_CREATE","d":{"id":"unit-%d","content":"%s","author":{"user_openid":"unit-person"}}}`, i, strings.Repeat("q", 128))
		ev, _ := qqbot.ParseDispatch([]byte(raw), time.Now())
		f.onEvent(1, ev)
	}
	if len(f.events) != 0 || f.kept != 0 || f.dropped["单聊消息"] != 5100 {
		t.Fatalf("留存了 %d 条、%d 字节；计数 %v", len(f.events), f.kept, f.dropped)
	}
	// 绑定的群里操作人的大消息：正文、附件、嵌套元素都很大，记录只引用摘要
	f.group, f.operator = "G", "U"
	big := strings.Repeat("q", 600<<10)
	for i := range 3 {
		raw := fmt.Sprintf(`{"op":0,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"m%d","group_openid":"G","author":{"member_openid":"U"},"content":"%s",`+
			`"attachments":[{"url":"%s"}],"msg_elements":[{"content":"%s"}]}}`, i, big, big, big)
		ev, _ := qqbot.ParseDispatch([]byte(raw), time.Now())
		f.onEvent(1, ev)
	}
	if len(f.events) != 3 {
		t.Fatalf("应留 3 条记录：%d", len(f.events))
	}
	if held := heldBytes(reflect.ValueOf(f.events), map[uintptr]bool{}); held > f.kept {
		t.Fatalf("记录实际引用 %d 字节，记账只有 %d", held, f.kept)
	}
	// 整个流程对象（记录、锚点、脱敏清单、计数……）实际引用的字节：三条 1.8 MB 的消息之后仍然很小
	if held := heldBytes(reflect.ValueOf(f), map[uintptr]bool{}); held > 64<<10 {
		t.Fatalf("流程对象还引用着 %d 字节", held)
	}
	// 条数上限
	for i := range maxKeptEvents + 100 {
		raw := fmt.Sprintf(`{"op":0,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"n%d","group_openid":"G","author":{"member_openid":"U"},"content":"x"}}`, i)
		ev, _ := qqbot.ParseDispatch([]byte(raw), time.Now())
		f.onEvent(1, ev)
	}
	if len(f.events) != maxKeptEvents || f.dropped["超出留存上限"] != 103 || f.kept > maxKeptBytes {
		t.Fatalf("留了 %d 条、%d 字节；%v", len(f.events), f.kept, f.dropped)
	}
	if held := heldBytes(reflect.ValueOf(f), map[uintptr]bool{}); held > maxKeptBytes {
		t.Fatalf("流程对象还引用着 %d 字节，超过 %d", held, maxKeptBytes)
	}
	// 样本缓冲满了也挡不住握手结果
	f.kept = maxKeptBytes
	ready, _ := qqbot.ParseDispatch([]byte(`{"op":0,"s":1,"t":"READY","d":{"session_id":"s","version":1}}`), time.Now())
	f.onEvent(2, ready)
	if last := f.events[len(f.events)-1]; last.typ != qqbot.EventReady {
		t.Fatal("READY 被留存上限挡住了")
	}
}

// heldBytes 是从 v 出发引用到的字符串和字节切片的总长（按底层数组去重）。
func heldBytes(v reflect.Value, seen map[uintptr]bool) int {
	switch v.Kind() {
	case reflect.String:
		if v.Len() == 0 {
			return 0
		}
		p := uintptr(unsafe.Pointer(unsafe.StringData(v.String())))
		if seen[p] {
			return 0
		}
		seen[p] = true
		return v.Len()
	case reflect.Pointer, reflect.Interface:
		if v.IsNil() {
			return 0
		}
		if v.Kind() == reflect.Pointer {
			if seen[v.Pointer()] {
				return 0
			}
			seen[v.Pointer()] = true
		}
		return heldBytes(v.Elem(), seen)
	case reflect.Struct:
		n := 0
		for i := range v.NumField() {
			n += heldBytes(v.Field(i), seen)
		}
		return n
	case reflect.Slice, reflect.Array:
		if v.Kind() == reflect.Slice && v.Type().Elem().Kind() == reflect.Uint8 {
			return v.Len()
		}
		n := 0
		for i := range v.Len() {
			n += heldBytes(v.Index(i), seen)
		}
		return n
	case reflect.Map:
		n := 0
		for _, k := range v.MapKeys() {
			n += heldBytes(k, seen) + heldBytes(v.MapIndex(k), seen)
		}
		return n
	}
	return 0
}

// 探测自己取的网关样本也记进共用的记账（较小的剩余为准）；数值不合规的那一步不显示“完成”。
func TestSamplesFeedTheLedger(t *testing.T) {
	p := newProbeRun(t)
	c := p.app.newClient(testAppID, testSecret)
	c.APIBase, c.TokenURL = p.f.srv.URL, p.f.srv.URL+"/app/getAppAccessToken"
	f := newFlow(p.app, &report{}, c, p.timing, flowOptions{}, 20)
	now := time.Now()
	_ = qqbot.RecordGateway(context.Background(), f.quota, testAppID, &qqbot.Gateway{URL: "wss://api.bot.qq.com/websocket/", SessionsTotal: 1000,
		SessionsRemaining: 999, MaxConcurrency: 1, ResetAfter: 4 * time.Hour}, now)
	_ = f.quota.UpdateQuota(context.Background(), func(q *qqbot.QuotaLedger) error { q.Dials = append(q.Dials, now); return nil })
	if r := f.sample(context.Background(), "取样"); r != "完成" {
		t.Fatal(r)
	}
	if q := f.quota.Snapshot(); q.Remaining != 990 {
		t.Fatalf("取到 990 应以它为准：%+v", q)
	}
	p.f.gatewayRaw = `{"url":"wss://x/","session_start_limit":{"total":2,"remaining":8,"max_concurrency":1}}`
	f.sampleStep(context.Background())
	if got := f.r.steps[len(f.r.steps)-1].Result; got != "未完成（配额数值不合规）" {
		t.Fatalf("%s", got)
	}
}

// 第 6 条：最后一次配额取样失败：这一步“未完成”，退出码不是 0。
func TestLastQuotaSampleFailureIsIncomplete(t *testing.T) {
	p := newProbeRun(t)
	newClient := p.app.newClient
	p.app.newClient = func(i, s string) *qqbot.Client {
		c := newClient(i, s)
		base := c.HTTP.Transport
		hc := *c.HTTP
		hc.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
			p.f.mu.Lock()
			n := p.f.wsConns
			p.f.mu.Unlock()
			if n >= 4 && strings.HasSuffix(r.URL.Path, "/gateway/bot") {
				return reply(502, "{}"), nil
			}
			return base.RoundTrip(r)
		})
		c.HTTP = &hc
		return c
	}
	h := &human{t: t, p: p}
	p.act(defaultHuman(h, nil))
	code := p.run(context.Background())
	text := p.report(t)
	if code != exitIncomplete || !strings.Contains(text, "| 会话配额取样 | P03 | 未完成（取样失败（other HTTP 502）） |") {
		t.Fatalf("退出码 %d：\n%s", code, text)
	}
}

func TestSkipTimeoutAndDecline(t *testing.T) {
	// 不确认：不建长连接、不发消息
	p := newProbeRun(t)
	h := &human{t: t, p: p}
	p.act(func() { h.on("继续输入 y 回车", func() { h.say("n") }) })
	if code := p.run(context.Background()); code != exitIncomplete {
		t.Fatal(code)
	}
	if sends, conns := p.f.snapshot(); len(sends) != 0 || conns != 0 {
		t.Errorf("没确认就动了：%d 条，%d 次连接", len(sends), conns)
	}
	if text := p.report(t); !strings.Contains(text, "| 确认 |  | 未确认 |") {
		t.Errorf("%s", text)
	}

	// 回车跳过绑定：没有绑定群，后面一条也不发
	p = newProbeRun(t)
	h = &human{t: t, p: p}
	p.act(func() {
		_ = h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() && h.on("等待中", func() { h.say("") })
	})
	if code := p.run(context.Background()); code != exitIncomplete {
		t.Fatal(code)
	}
	text := p.report(t)
	if sends, _ := p.f.snapshot(); len(sends) != 0 {
		t.Errorf("跳过后不该发：%d", len(sends))
	}
	for _, want := range []string{"| 在要测的群里 @机器人，带上终端显示的口令 | P01 P05 P09 | 已跳过 |", "已跳过（没有绑定群）",
		"第 7 步 在要测的群里 @机器人，带上终端显示的口令：已跳过"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
}

// Ctrl+C：已经做完的写进报告，没做的记“已中止”，之后不再发。
func TestInterruptMidRunWritesReport(t *testing.T) {
	p := newProbeRun(t)
	h := &human{t: t, p: p}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// 第 3 条到了假腾讯那里时按 Ctrl+C（在服务器里取消，免得测试和发送抢时间）
	p.f.onSend = func(n int) {
		if n == 3 {
			cancel()
		}
	}
	p.act(func() {
		_ = h.on("继续输入 y 回车", func() { h.say("y") }) && h.bind() &&
			h.on("等待中", func() { p.f.at("A1", "探测 "+h.code, "", 0) }) && h.confirmBind()
	})
	if code := p.run(ctx); code != exitIncomplete {
		t.Fatal(code)
	}
	text := p.report(t)
	sends, _ := p.f.snapshot()
	if len(sends) != 3 {
		t.Errorf("中止后不该再发：%d", len(sends))
	}
	assertSends(t, sends, 22, 3)
	for _, want := range []string{"| 建长连接（意图 1<<25） | P01 P04 | 成功 |", "（中止）", "| 已中止 |", "| 2 | 1 | 重复序号1 | 失败 | 400 | 40054005 |",
		"| 4 | 3 | 被动回复 序号3 | 已中止 |"} {
		if !strings.Contains(text, want) {
			t.Errorf("报告里缺“%s”：\n%s", want, text)
		}
	}
	assertClean(t, "报告", text)
	assertClean(t, "终端", p.term.String())
}

func TestMessagePlanAndCode(t *testing.T) {
	plan := messagePlan(flowOptions{})
	if len(plan) != 22 || len(messagePlan(flowOptions{replyWindow: true})) != 24 {
		t.Fatal(len(plan))
	}
	for i, m := range plan {
		c := m.content(i+1, len(plan))
		if !strings.HasPrefix(c, prefix(i+1, len(plan))+m.what) || strings.Contains(c, "at-everyone") || !utf8.ValidString(c) {
			t.Errorf("%d：%.30q", i+1, c)
		}
		if m.runes > 0 && utf8.RuneCountInString(c) != m.runes {
			t.Errorf("%d：%d 字", i+1, utf8.RuneCountInString(c))
		}
	}
	if got := strings.Count(plan[msgLenFirst+2].content(11, 22), "😀"); got != 100 {
		t.Errorf("emoji：%d", got)
	}
	if text, n := scrub("a XYZ-123 b XYZ-1234", []string{"XYZ-123", "XYZ-1234"}); text != "a *** b ***" || n != 2 {
		t.Errorf("%s %d", text, n)
	}
	if d := dialBudget(flowOptions{}, defaultTiming()); d != 6 {
		t.Error(d)
	}
	if d := dialBudget(flowOptions{longResume: true, staleResume: true, replyWindow: true}, defaultTiming()); d != 12 {
		t.Error(d)
	}
	codes := map[string]bool{}
	for range 50 {
		c := newCode()
		if len(c) != 6 || !isDigits(c) {
			t.Fatal(c)
		}
		codes[c] = true
	}
	if len(codes) < 40 {
		t.Error("口令不够随机")
	}
	for content, want := range map[string]bool{"探测 123456": true, "123456": true, "x123456y": true, "1234567": false, "0123456": false,
		"12345": false, "探测 123456 再见": true} {
		if hasCode(content, "123456") != want {
			t.Errorf("%q", content)
		}
	}
}

// 第 6 条：补发的事件和原消息一对一配对：先按 d.id，配不上的按 s；同一个 d.id 补发了两次的算“有歧义”、单列，不配；
// 别的会话的不配；配过的补发不再用。
func TestReplayPairingIsOneToOne(t *testing.T) {
	mk := func(session, id string, seq int64) *got {
		return &got{session: session, seq: seq, hasSeq: true, msg: &msgInfo{id: id}}
	}
	o1, o2, o3, o4 := mk("S", "m1", 5), mk("S", "m2", 6), mk("S", "m3", 7), mk("S", "m4", 8)
	r1, r2a, r2b, r3, r4 := mk("S", "m1", 5), mk("S", "m2", 6), mk("S", "m2", 9), mk("S", "changed", 7), mk("T", "m4", 8)
	pairs, ambiguous := pairReplays([]*got{o1, o2, o3, o4}, []*got{r1, r2a, r2b, r3, r4})
	if ambiguous != 1 || len(pairs) != 2 || pairs[0] != [2]*got{o1, r1} || pairs[1] != [2]*got{o3, r3} {
		t.Fatalf("配对：%d 对、歧义 %d", len(pairs), ambiguous)
	}
	// 两条原消息不会配到同一条补发上
	pairs, ambiguous = pairReplays([]*got{mk("S", "", 5), mk("S", "", 5)}, []*got{mk("S", "", 5)})
	if len(pairs) != 1 || ambiguous != 0 {
		t.Fatalf("重复配对：%d 对、歧义 %d", len(pairs), ambiguous)
	}
}

// 本轮第 1 条：预检（新旧域名的换凭证、取网关）里出现停止类的失败：锁存停止，不建长连接、不往群里发，退出码 3。
func TestPreflightStopClassFailureStopsEverything(t *testing.T) {
	for _, tc := range []struct {
		name, path string
		status     int
		body, want string
	}{
		{"旧域名取网关回429加已知业务码", "/old/gateway/bot", 429, `{"err_code":40054005,"message":"x"}`,
			"停止：取网关 GET /gateway/bot（旧域名 （其他主机））：限频（HTTP 429，错误码 40054005）"},
		{"旧域名换凭证回429加100001", "/old/app/getAppAccessToken", 429, `{"code":100001,"message":"x"}`,
			"停止：换凭证（旧域名 （其他主机））：限频（HTTP 429，错误码 100001）"},
		{"新域名换凭证回401", "/new/app/getAppAccessToken", 401, `{"code":100016,"message":"x"}`, "停止：换凭证（新域名 （其他主机））：凭据或机器人状态异常"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProbeRun(t)
			newClient := p.app.newClient
			p.app.newClient = func(id, sec string) *qqbot.Client {
				c := newClient(id, sec)
				base, hc := c.HTTP.Transport, *c.HTTP
				hc.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
					if r.URL.Path == tc.path {
						return reply(tc.status, tc.body), nil
					}
					return base.RoundTrip(r)
				})
				c.HTTP = &hc
				return c
			}
			h := &human{t: t, p: p}
			p.act(defaultHuman(h, nil))
			if code := p.run(context.Background()); code != exitIncomplete {
				t.Errorf("退出码 %d", code)
			}
			if sends, conns := p.f.snapshot(); len(sends) != 0 || conns != 0 {
				t.Fatalf("预检停止之后还发了 %d 条、连了 %d 次长连接", len(sends), conns)
			}
			text := p.report(t)
			for _, want := range []string{tc.want, "- 长连接和群里的各项：预检时已停止，没有建长连接，也没有往群里发"} {
				if !strings.Contains(text, want) {
					t.Errorf("报告里缺“%s”：\n%s", want, text)
				}
			}
			if strings.Contains(text, "| 确认 |") || strings.Contains(p.term.String(), "继续输入 y 回车") {
				t.Error("预检停止之后不该再请人确认")
			}
			assertClean(t, "报告", text)
		})
	}
}

// 本轮第 2 条：发送时要续期凭证，续期的这段时间里长连接进了终态（4915）：取到凭证之后、群 POST 出门之前的检查点拦下，
// 新的群 POST 为 0。“放行”：换凭证的回复等终态之后照常回来（不理 ctx），靠检查点拦；“取消”：换凭证的请求跟着发送用的
// ctx 取消，不用等它回来。
func TestBanDuringTokenRenewalSendsNothing(t *testing.T) {
	for _, mode := range []string{"放行", "取消"} {
		t.Run(mode, func(t *testing.T) {
			p := newProbeRun(t)
			c := p.app.newClient(testAppID, testSecret)
			c.APIBase, c.TokenURL = p.f.srv.URL, p.f.srv.URL+"/new/app/getAppAccessToken"
			var later atomic.Bool
			c.Now = func() time.Time {
				if later.Load() {
					return time.Now().Add(3 * time.Hour) // 缓存的凭证过期了：发送前要续期
				}
				return time.Now()
			}
			renewing, release := make(chan struct{}), make(chan struct{})
			base, hc := c.HTTP.Transport, *c.HTTP
			hc.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
				if later.Load() && strings.HasSuffix(r.URL.Path, "AccessToken") {
					close(renewing)
					if mode == "取消" {
						<-r.Context().Done()
						return nil, r.Context().Err()
					}
					<-release
					return base.RoundTrip(r.Clone(context.Background()))
				}
				return base.RoundTrip(r)
			})
			c.HTTP = &hc
			f := newFlow(p.app, &report{}, c, p.timing, flowOptions{}, 20)
			ctx := context.Background()
			f.connect(ctx)
			defer f.stopStream()
			f.group, f.operator = fakeGroup, fakeMember
			p.f.mu.Lock()
			live := p.f.live.c
			p.f.mu.Unlock()
			st := f.stream
			later.Store(true)
			go func() {
				<-renewing
				_ = live.Close(4915, "")
				<-st.Done()
				if mode == "放行" {
					close(release)
				}
			}()
			done := make(chan sendRow, 1)
			go func() { done <- f.send(ctx, msgP06First, nil, 0) }()
			var row sendRow
			select {
			case row = <-done:
			case <-time.After(humanWait):
				t.Fatal("发送没有结束")
			}
			if sends, _ := p.f.snapshot(); len(sends) != 0 || row.res.text != "因终态跳过" || f.sentN != 0 {
				t.Fatalf("续期中封禁之后还发了：%d 条，%s，计数 %d", len(sends), row.res.text, f.sentN)
			}
			if !strings.Contains(f.stop, "4915") {
				t.Errorf("%s", f.stop)
			}
		})
	}
}

// 本轮第 4 条：绑定之后（核对的那几秒已经过去）才送到第二个带同一口令的来源（消息时间还在确认之前）：立即停止，
// 之后的新 POST 为 0；报告写“口令出现在多个来源（绑定之后）”和停止之前已经发出的条数。
func TestCodeFromSecondSourceAfterBindingStops(t *testing.T) {
	for _, tc := range []struct{ name, group, member string }{
		{"别的群", otherGroup, otherUser},
		{"同一个群的别人", fakeGroup, otherUser},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProbeRun(t)
			h := &human{t: t, p: p}
			// 冲突的那条被探测处理完（onEvent 返回）时关闭 processed：假腾讯等它关了才回第 1 条的结果，
			// 所以“第 1 条之后”的每一次发送都在探测已经知道冲突之后
			processed := make(chan struct{})
			var once sync.Once
			hook := p.app.streamHook
			p.app.streamHook = func(o *qqbot.StreamOptions) {
				hook(o)
				handle := o.Handler
				o.Handler = func(ctx context.Context, ev *qqbot.Event) error {
					err := handle(ctx, ev)
					if ev.Message != nil && ev.Message.ID == "MSG-ID-SECRET-LATE" {
						once.Do(func() { close(processed) })
					}
					return err
				}
			}
			before := time.Now().Add(-90 * time.Second).In(time.FixedZone("CST", 8*3600)).Format(time.RFC3339)
			p.f.onSend = func(n int) {
				if n != 1 {
					return
				}
				p.f.emitLocked(func(s int) string {
					return fmt.Sprintf(`{"op":0,"id":"EVENT-ID-SECRET-LATE","s":%d,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":"MSG-ID-SECRET-LATE",`+
						`"group_openid":%q,"author":{"member_openid":%q,"bot":false},"content":"探测 %s","timestamp":%q}}`,
						s, tc.group, tc.member, h.code, before)
				})
				select {
				case <-processed:
				case <-time.After(humanWait):
					t.Error("探测没处理冲突的那条")
				}
			}
			p.act(defaultHuman(h, nil))
			if code := p.run(context.Background()); code != exitIncomplete {
				t.Errorf("退出码 %d", code)
			}
			sends, _ := p.f.snapshot()
			if len(sends) != 1 {
				t.Fatalf("绑定之后出现第二个来源，之后还发了 %d 条", len(sends)-1)
			}
			assertSends(t, sends, 22, 1)
			text := p.report(t)
			for _, want := range []string{"停止：口令出现在多个来源（绑定之后）", "在这之前已往绑定的群发出 1 条，发出去的收不回",
				"| 2 | 1 | 重复序号1 | 因口令冲突跳过 |", "| 在绑定的群里 @机器人，把同一句话连发两次 | P05 | 因口令冲突跳过 |"} {
				if !strings.Contains(text, want) {
					t.Errorf("报告里缺“%s”：\n%s", want, text)
				}
			}
			assertClean(t, "报告", text)
		})
	}
}

// 配额取样失败：取样接口自己被限频（真实探测里刚建完长连接马上取网关时见过 40023001）不代表发消息会被限频——只记这次
// 取样失败，之后的被动回复和其余步骤照常，发出的条数和没有这个错误时一样；取样回 401（凭据、封禁、下线这类终态）仍然停止。
func TestQuotaSampleFailureOnlyStopsOnTerminal(t *testing.T) {
	for _, tc := range []struct {
		name   string
		status int
		body   string
		stops  bool
	}{
		{"建连后的取样回40023001", 400, `{"code":40023001,"message":"x"}`, false},
		{"建连后的取样回401", 401, `{"code":11244,"message":"x"}`, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := newProbeRun(t)
			newClient := p.app.newClient
			var failed atomic.Bool
			p.app.newClient = func(i, s string) *qqbot.Client {
				c := newClient(i, s)
				base, hc := c.HTTP.Transport, *c.HTTP
				hc.Transport = roundTrip(func(r *http.Request) (*http.Response, error) {
					p.f.mu.Lock()
					connected := p.f.wsConns >= 1
					p.f.mu.Unlock()
					// 建完长连接之后的第一次取网关：就是"建连后"那次取样
					if connected && strings.HasSuffix(r.URL.Path, "/gateway/bot") && failed.CompareAndSwap(false, true) {
						return reply(tc.status, tc.body), nil
					}
					return base.RoundTrip(r)
				})
				c.HTTP = &hc
				return c
			}
			h := &human{t: t, p: p}
			p.act(defaultHuman(h, nil))
			code := p.run(context.Background())
			text := p.report(t)
			sends, _ := p.f.snapshot()
			if !failed.Load() {
				t.Fatal("没碰到建连后的取样")
			}
			row := regexp.MustCompile(`\| 建连后 \| [^|]* \| ([^|]*) \|`).FindStringSubmatch(text)
			if row == nil || !strings.HasPrefix(row[1], "失败（") {
				t.Fatalf("建连后的取样应记失败：%v\n%s", row, text)
			}
			if !tc.stops {
				if code != exitOK || len(sends) != 22 || strings.Contains(text, "停止：") || row[1] != "失败（rate_limited 40023001）" {
					t.Fatalf("退出码 %d，发了 %d 条（应 22），取样 %q：\n%s", code, len(sends), row[1], text)
				}
				assertSends(t, sends, 22, 22)
				return
			}
			if code != exitIncomplete || len(sends) != 0 || !strings.Contains(text, "停止：凭据或机器人状态异常（HTTP 401，错误码 11244）") {
				t.Fatalf("退出码 %d，发了 %d 条：\n%s", code, len(sends), text)
			}
		})
	}
}
