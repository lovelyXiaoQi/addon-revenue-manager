package qqchan

import (
	"bytes"
	"context"
	"database/sql"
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

	"arris/internal/audit"
	"arris/internal/db"
	"arris/internal/db/dbtest"
	"arris/internal/notify"
	"arris/internal/pending"
	"arris/internal/qqbot"
	"arris/internal/qqcmd"
	"arris/internal/secret"
)

// 假的腾讯（换凭证、取网关、长连接、发群消息）和一套运行时。群号、成员号、消息号、会话号都带 SECRET 字样，断言它们
// 不进日志、审计详情。

const (
	testAppID  = "102000001"
	testSecret = "TEST-APP-SECRET-0123"
	groupA     = "GROUP-SECRET-A"
	groupB     = "GROUP-SECRET-B"
	memberOwn  = "MEMBER-SECRET-OWNER"
	memberX    = "MEMBER-SECRET-X"
	memberY    = "MEMBER-SECRET-Y"
)

type sentMsg struct {
	group   string
	content string
	msgID   string
	seq     int
	at      time.Time
}

type fakeSession struct {
	id  string
	seq int
}

// fakeQQ 是假的腾讯。respond 不为 nil 时由它决定第 n 次发消息的回答（status 为 0 时按默认：成功，被动回复同一 msg_id + seq 重复
// 回 40054005，同一个 msg_id 第 limit 个以后回 40034128）。
type fakeQQ struct {
	t   *testing.T
	srv *httptest.Server

	mu        sync.Mutex
	tokenN    int
	tokenGate func() // 换凭证时调（在锁外）：测试用它卡住换凭证
	sessions  map[string]*fakeSession
	live      *websocket.Conn
	liveSess  *fakeSession
	wsConns   int
	identify  int
	resumes   []string // Resume 带来的 session_id
	sends     []sentMsg
	used      map[string]bool
	limit     int
	respond   func(n int, m sentMsg) (int, string)
	onSend    func(n int)
	// 机器人群内状态（GET /v2/groups/{group}/bot_state）：botState 不为 nil 时由它回答第 n 次查询（默认 404：查不到）；
	// botGate 不为 nil 时查询先等它（测"查询卡住"）。
	botQueries []string
	botState   func(n int, group string) (int, string)
	botGate    chan struct{}
	// panels 是假的指令面板接口（panel_test.go）；nil 时 /v2/panels 同别的不认识的路径回 404。
	panels *fakePanels
}

func newFakeQQ(t *testing.T) *fakeQQ {
	f := &fakeQQ{t: t, sessions: map[string]*fakeSession{}, used: map[string]bool{}, limit: 50}
	f.srv = httptest.NewUnstartedServer(f)
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeQQ) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	switch {
	case r.URL.Path == "/app/getAppAccessToken":
		f.mu.Lock()
		gate := f.tokenGate
		f.mu.Unlock()
		if gate != nil {
			gate()
		}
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
	case r.URL.Path == "/gateway/bot":
		fmt.Fprintf(w, `{"url":"wss://%s/websocket/","shards":1,"session_start_limit":{"total":1500,"remaining":1490,"reset_after":14400000,"max_concurrency":1}}`,
			strings.TrimPrefix(f.srv.URL, "https://"))
	case r.URL.Path == "/websocket/":
		f.serveWS(w, r)
	case strings.HasPrefix(r.URL.Path, "/v2/groups/") && strings.HasSuffix(r.URL.Path, "/bot_state"):
		f.botStateReply(w, strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/v2/groups/"), "/bot_state"))
	case r.URL.Path == "/v2/panels" || strings.HasPrefix(r.URL.Path, "/v2/panels/"):
		f.mu.Lock()
		panels := f.panels
		f.mu.Unlock()
		if panels == nil {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		panels.serve(w, r, body)
	case strings.HasPrefix(r.URL.Path, "/v2/groups/"):
		f.message(w, r.URL.Path, body)
	default:
		w.WriteHeader(http.StatusNotFound)
	}
}

func (f *fakeQQ) message(w http.ResponseWriter, path string, body []byte) {
	var b struct {
		Content string `json:"content"`
		MsgType int    `json:"msg_type"`
		MsgID   string `json:"msg_id"`
		MsgSeq  int    `json:"msg_seq"`
	}
	_ = json.Unmarshal(body, &b)
	group := strings.TrimSuffix(strings.TrimPrefix(path, "/v2/groups/"), "/messages")
	m := sentMsg{group: group, content: b.Content, msgID: b.MsgID, seq: b.MsgSeq, at: time.Now()}
	f.mu.Lock()
	f.sends = append(f.sends, m)
	n := len(f.sends)
	respond, onSend := f.respond, f.onSend
	f.mu.Unlock()
	if onSend != nil {
		onSend(n)
	}
	if b.MsgType != 0 {
		f.t.Errorf("第 %d 条不是纯文本：msg_type %d", n, b.MsgType)
	}
	if respond != nil {
		if status, out := respond(n, m); status != 0 {
			w.WriteHeader(status)
			io.WriteString(w, out)
			return
		}
	}
	f.mu.Lock()
	key := fmt.Sprintf("%s/%d", b.MsgID, b.MsgSeq)
	dup := b.MsgID != "" && f.used[key] // 去重只对被动回复（同一 msg_id + msg_seq）；主动消息没有这两项
	f.used[key] = true
	over := b.MsgSeq > f.limit
	f.mu.Unlock()
	switch {
	case dup:
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"err_code":40054005,"message":"dup"}`)
	case over:
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"err_code":40034128,"message":"over"}`)
	default:
		fmt.Fprintf(w, `{"id":"ROBOT1.0_SENT-%d","timestamp":"2026-12-08T10:00:00+08:00"}`, n)
	}
}

func (f *fakeQQ) botStateReply(w http.ResponseWriter, group string) {
	f.mu.Lock()
	f.botQueries = append(f.botQueries, group)
	n, respond, gate := len(f.botQueries), f.botState, f.botGate
	f.mu.Unlock()
	if gate != nil {
		<-gate
	}
	if respond == nil {
		w.WriteHeader(http.StatusNotFound)
		io.WriteString(w, `{}`)
		return
	}
	status, body := respond(n, group)
	w.WriteHeader(status)
	io.WriteString(w, body)
}

// queries 是假腾讯收到的群内状态查询次数。
func (f *fakeQQ) queries() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.botQueries)
}

// grantReply 是群内状态的回答：allow 为真是已授权。
func grantReply(allow bool) func(int, string) (int, string) {
	return func(int, string) (int, string) {
		return 200, fmt.Sprintf(`{"allow_proactive_msg":%v,"member_role":"member"}`, allow)
	}
}

func (f *fakeQQ) serveWS(w http.ResponseWriter, r *http.Request) {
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
	write(`{"op":10,"d":{"heartbeat_interval":30000}}`)
	defer func() {
		f.mu.Lock()
		if f.live == c {
			f.live, f.liveSess = nil, nil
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
				SessionID string `json:"session_id"`
				Seq       int    `json:"seq"`
			} `json:"d"`
		}
		_ = json.Unmarshal(data, &fr)
		switch fr.Op {
		case 1:
			write(`{"op":11}`)
		case 2:
			f.mu.Lock()
			f.identify++
			sess := &fakeSession{id: fmt.Sprintf("SESSION-SECRET-%d", len(f.sessions)+1), seq: 1}
			f.sessions[sess.id] = sess
			f.live, f.liveSess = c, sess
			write(fmt.Sprintf(`{"op":0,"s":1,"t":"READY","d":{"version":1,"session_id":%q,"user":{"id":"BOT","username":"bot","bot":true},"shard":[0,1]}}`, sess.id))
			f.mu.Unlock()
		case 6:
			f.mu.Lock()
			f.resumes = append(f.resumes, fr.D.SessionID)
			sess := f.sessions[fr.D.SessionID]
			if sess == nil {
				f.mu.Unlock()
				write(`{"op":9,"d":false}`)
				continue
			}
			// 真实探测：恢复时腾讯不补发断开期间的 @。这里也不补。
			sess.seq++
			f.live, f.liveSess = c, sess
			write(fmt.Sprintf(`{"op":0,"s":%d,"t":"RESUMED","d":""}`, sess.seq))
			f.mu.Unlock()
		}
	}
}

// emit 往现在的连接上发一个事件（s 由假网关编）；没连着时丢掉（同真实的腾讯：断开期间的不补发）。返回是否发出。
func (f *fakeQQ) emit(frame func(s int) string) bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.live == nil || f.liveSess == nil {
		return false
	}
	f.liveSess.seq++
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	return f.live.Write(ctx, websocket.MessageText, []byte(frame(f.liveSess.seq))) == nil
}

// drop 断开现在的长连接（不发关闭帧）。
func (f *fakeQQ) drop() {
	f.mu.Lock()
	c := f.live
	f.live, f.liveSess = nil, nil
	f.mu.Unlock()
	if c != nil {
		_ = c.CloseNow()
	}
}

func (f *fakeQQ) online() bool {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.live != nil
}

func (f *fakeQQ) snapshot() []sentMsg {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]sentMsg(nil), f.sends...)
}

func (f *fakeQQ) set(fn func(f *fakeQQ)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

// ───────────────────────── 环境 ─────────────────────────

type fakeClock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = c.t.Add(d)
}

type env struct {
	t      *testing.T
	ctx    context.Context
	conn   *sql.DB
	box    *secret.Box
	clock  *fakeClock
	fake   *fakeQQ
	notify *notify.Service
	cmd    *qqcmd.Service
	rt     *Runtime
	users  map[string]int64
	msgN   int
	chID   int64
	logs   *syncBuffer
	// streamClock 是长连接用的时钟：等待（退避、每 5 秒的拨号窗口）不真等，把时钟往前拨。
	streamClock *fastClock
	// panelTimeout 不为 0 时是新建的运行时一次同步指令面板最多多久（Deps.PanelTimeout）。
	panelTimeout time.Duration
}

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

// syncBuffer 收日志（几个 goroutine 同时写）。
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

func newEnv(t *testing.T) *env {
	t.Helper()
	conn := dbtest.New(t)
	box, err := secret.New("qqchan-test-secret-key-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	// 从真实的时刻起（假腾讯的消息时间用这个时钟；长连接自己用真实的时间）。避开安静时段：北京时间 12 点。
	now := time.Now().Truncate(time.Second)
	bj := now.In(time.FixedZone("CST", 8*3600))
	start := time.Date(bj.Year(), bj.Month(), bj.Day(), 12, 0, 0, 0, bj.Location())
	clock := &fakeClock{t: start}
	e := &env{t: t, ctx: context.Background(), conn: conn, box: box, clock: clock, fake: newFakeQQ(t), users: map[string]int64{},
		logs: &syncBuffer{}, streamClock: &fastClock{}}
	// 日志里不能有 AppSecret、调用凭证、群和人的编号、消息编号、会话、确认码（这些测试里都带 SECRET 字样）。
	t.Cleanup(func() {
		if out := e.logs.String(); strings.Contains(out, "SECRET") || strings.Contains(out, testSecret) {
			t.Errorf("日志里有不该有的东西：\n%s", out)
		}
	})
	e.notify = notify.New(conn, box, &pending.Finder{})
	e.notify.Now = clock.Now
	e.notify.Audit = func(ctx context.Context, q db.Querier, action, target string, detail any) error {
		return audit.Record(ctx, q, audit.System(action, target, detail, clock.Now()))
	}
	e.cmd = qqcmd.New(qqcmd.Deps{DB: conn, Box: box, Now: clock.Now})
	e.rt = e.newRuntime()
	return e
}

// newRuntime 是一个新的运行时（模拟进程重启时再调一次）。
func (e *env) newRuntime() *Runtime {
	rt := New(Deps{DB: e.conn, Box: e.box, Notify: e.notify, Commands: e.cmd, Now: e.clock.Now,
		Log: slog.New(slog.NewTextHandler(e.logs, &slog.HandlerOptions{Level: slog.LevelDebug})), RetryWaits: []time.Duration{20 * time.Millisecond, 20 * time.Millisecond},
		PanelTimeout: e.panelTimeout,
		NewClient: func(appID, secret string) *qqbot.Client {
			c := qqbot.New(appID, secret)
			c.HTTP = e.fake.srv.Client()
			c.APIBase, c.TokenURL = e.fake.srv.URL, e.fake.srv.URL+"/app/getAppAccessToken"
			return c
		},
		StreamHook: func(o *qqbot.StreamOptions) {
			o.AllowGateway = func(raw string) bool {
				u, err := url.Parse(raw)
				return err == nil && u.Scheme == "wss" && u.Hostname() == "127.0.0.1"
			}
			o.Jitter = func() float64 { return 0 }
			o.Now, o.Sleep = e.streamClock.Now, e.streamClock.Sleep // 退避、拨号窗口不真等
		},
	})
	rt.WireNotify(e.notify)
	return rt
}

func (e *env) exec(q string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(q, args...); err != nil {
		e.t.Fatalf("%s：%v", q, err)
	}
}

func (e *env) count(q string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.conn.QueryRow(q, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s：%v", q, err)
	}
	return n
}

// user 插一个能用的账号（只有 members.view：不要求双因素身份认证）。
func (e *env) user(name string, mustChange bool) int64 {
	e.t.Helper()
	res, err := e.conn.Exec(`INSERT INTO users (username, display_name, password_hash, must_change_password, created_at, updated_at)
		VALUES (?, ?, 'h', ?, 0, 0)`, name, strings.ToUpper(name), mustChange)
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	e.exec(`INSERT INTO user_permissions (user_id, node) VALUES (?, 'members.view')`, id)
	e.users[name] = id
	return id
}

// bind 把群 group 里的 member 绑到账号 name（直接写库）。
func (e *env) bind(group, member, name string) {
	e.t.Helper()
	e.exec(`INSERT INTO qq_bindings (app_id, scene, group_id, openid, user_id, nickname, created_at) VALUES (?, 'group', ?, ?, ?, '', 0)`,
		testAppID, group, member, e.users[name])
}

// configure 保存机器人配置（启用、主动发送关：只测被动的用例）并启动运行时，等长连接上线。
func (e *env) configure() {
	e.t.Helper()
	on, off := true, false
	if _, err := e.rt.SaveConfig(e.ctx, BotInput{AppID: testAppID, Secret: testSecret, Enabled: &on, ActiveSend: &off}, Actor{UserID: 0, Username: "admin"}); err != nil {
		e.t.Fatal(err)
	}
	e.start(e.rt)
}

func (e *env) start(rt *Runtime) {
	e.t.Helper()
	if err := rt.Start(e.ctx); err != nil {
		e.t.Fatal(err)
	}
	e.t.Cleanup(rt.Stop)
	e.waitOnline(rt)
}

func (e *env) waitOnline(rt *Runtime) {
	e.t.Helper()
	e.eventually("长连接上线", func() bool {
		st, err := rt.Status(e.ctx)
		return err == nil && st.State == qqbot.StateOnline && e.fake.online()
	})
}

// channel 建 QQ 渠道（订全部类别）。
func (e *env) channel() int64 {
	e.t.Helper()
	cats := []string{}
	for _, c := range notify.Categories() {
		cats = append(cats, c.Key)
	}
	ch, err := e.notify.CreateChannel(e.ctx, notify.ChannelInput{Type: notify.ChannelQQ, Name: "QQ 群", Categories: &cats})
	if err != nil {
		e.t.Fatal(err)
	}
	e.chID = ch.ID
	return ch.ID
}

// target 直接把 group 设成已确认的目标群。
func (e *env) target(group string) {
	e.t.Helper()
	e.exec(`INSERT INTO qq_target (app_id, group_id, state, confirmed_at) VALUES (?, ?, 'confirmed', ?)
		ON CONFLICT (app_id) DO UPDATE SET group_id = excluded.group_id, state = 'confirmed'`, testAppID, group, e.clock.Now().Unix())
}

// post 发一条通知（作品列表刷新失败这类系统问题：名字里放进金额和网址，检查 QQ 的文字里都没有）。
func (e *env) post(label string) int64 {
	e.t.Helper()
	id, err := e.notify.Post(e.ctx, notify.KindListingMissing, []notify.Item{{ComponentID: 1, ComponentName: label, Platform: "pe",
		AccountLabel: "账号 1", Since: e.clock.Now().Unix()}})
	if err != nil {
		e.t.Fatal(err)
	}
	return id
}

// at 是 group 里 member（role）@机器人 说 text，返回消息编号。
func (e *env) at(group, member, role, text string) string {
	e.t.Helper()
	e.msgN++
	id := fmt.Sprintf("MSG-SECRET-%d", e.msgN)
	ts := e.clock.Now().In(time.FixedZone("CST", 8*3600)).Format(time.RFC3339)
	ok := e.fake.emit(func(s int) string {
		return fmt.Sprintf(`{"op":0,"id":"EVENT-SECRET-%d","s":%d,"t":"GROUP_AT_MESSAGE_CREATE","d":{"id":%q,"group_openid":%q,`+
			`"author":{"id":%q,"member_openid":%q,"member_role":%q,"bot":false},"content":%q,"timestamp":%q}}`,
			e.msgN, s, id, group, member, member, role, " "+text, ts)
	})
	if !ok {
		e.t.Fatal("长连接没连着，发不出 @")
	}
	return id
}

// eventually 等 cond 成立（最多 5 秒）。
func (e *env) eventually(what string, cond func() bool) {
	e.t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	e.t.Fatalf("等不到：%s", what)
}

// waitSends 等假腾讯收到 n 条消息，再等一小会儿确认没有更多。
func (e *env) waitSends(n int) []sentMsg {
	e.t.Helper()
	e.eventually(fmt.Sprintf("收到 %d 条消息", n), func() bool { return len(e.fake.snapshot()) >= n })
	time.Sleep(80 * time.Millisecond)
	got := e.fake.snapshot()
	if len(got) != n {
		e.t.Fatalf("应收到 %d 条，收到 %d 条：%+v", n, len(got), got)
	}
	return got
}

// idle 等运行时把队列里的事处理完（工作 goroutine 和马上带出都空下来）。
func (e *env) idle() {
	e.t.Helper()
	time.Sleep(60 * time.Millisecond)
	e.eventually("运行时空闲", func() bool {
		if len(e.rt.tasks) > 0 {
			return false
		}
		return e.count(`SELECT COUNT(*) FROM qq_replies WHERE status = 'sending'`) == 0
	})
	time.Sleep(60 * time.Millisecond)
}

// delivery 是通知在 QQ 渠道上的送达状态。
func (e *env) delivery(id int64) (status string, replyID int64, review bool, note string) {
	e.t.Helper()
	var r sql.NullInt64
	var n sql.NullString
	if err := e.conn.QueryRow(`SELECT status, qq_reply_id, needs_review, note FROM notify_deliveries WHERE notification_id = ? AND channel_id = ?`,
		id, e.chID).Scan(&status, &r, &review, &n); err != nil {
		e.t.Fatal(err)
	}
	return status, r.Int64, review, n.String
}
