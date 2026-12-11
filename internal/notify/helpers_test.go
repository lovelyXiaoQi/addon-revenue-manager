package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/audit"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
	"arris/internal/ledger"
	"arris/internal/pending"
	"arris/internal/secret"
)

// 测试辅助。时钟从北京时间 2027-01-15 16:00 开始（不在默认的安静时段里，也过了每日汇总的钟点——要测汇总以外的事时
// 用 noDigest 关掉它），只在测试里拨动，从不真的等。飞书都是本机的假服务器（fakeFeishu），不访问外网。

// 测试用的飞书凭据。都是编造的；它们绝不能出现在审计、日志和错误信息里。
const (
	testToken  = "7f3c2a10-9b4e-4d21-8c55-1a2b3c4d5e6f"
	testSecret = "qYrVhzBNjjYF4BuUiRXqre"
	testHook   = "https://open.feishu.cn/open-apis/bot/v2/hook/" + testToken
)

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

func (c *fakeClock) Set(t time.Time) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.t = t
}

// fakeFeishu 是本机的假飞书群机器人。handle 为 nil 时一律回答成功；记下收到的请求。
//
// 只认发到群机器人地址（POST /open-apis/bot/v2/hook/…）的请求：别的请求记在 strays 里、回 404，不算收到（b140）。它的端口是
// 系统随手给的，满载时（几十个包的测试一起跑）别的测试进程里还没收手的客户端可能正好连到刚被分给它的端口上，原来一律记一笔，
// 数收到几条的断言就偶尔多出一条。
type fakeFeishu struct {
	srv    *httptest.Server
	mu     sync.Mutex
	bodies []string
	paths  []string
	strays []string // 不是发给群机器人的请求："方法 路径"
	handle func(w http.ResponseWriter, r *http.Request, body []byte)
}

func newFakeFeishu(t *testing.T) *fakeFeishu {
	t.Helper()
	f := &fakeFeishu{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		if r.Method != http.MethodPost || !strings.HasPrefix(r.URL.Path, "/open-apis/bot/v2/hook/") {
			f.mu.Lock()
			f.strays = append(f.strays, r.Method+" "+r.URL.Path)
			f.mu.Unlock()
			http.NotFound(w, r)
			return
		}
		f.mu.Lock()
		f.bodies = append(f.bodies, string(raw))
		f.paths = append(f.paths, r.URL.Path)
		h := f.handle
		f.mu.Unlock()
		if h != nil {
			h(w, r, raw)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"msg":"success","data":{}}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeFeishu) setHandler(h func(w http.ResponseWriter, r *http.Request, body []byte)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handle = h
}

// reply 让假飞书一律按 status、body 回答。
func (f *fakeFeishu) reply(status int, body string) {
	f.setHandler(func(w http.ResponseWriter, _ *http.Request, _ []byte) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	})
}

func (f *fakeFeishu) received() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.bodies...)
}

// receivedAt 是发到 path（如 /open-apis/bot/v2/hook/<令牌>）的请求体。
func (f *fakeFeishu) receivedAt(path string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for i, p := range f.paths {
		if p == path {
			out = append(out, f.bodies[i])
		}
	}
	return out
}

// dump 是收到的全部请求（每个最多 800 字，够看到正文的几行）和不算数的请求，断言失败时打出来看多出来的是哪一条。
func (f *fakeFeishu) dump() string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var b strings.Builder
	for i, body := range f.bodies {
		r := []rune(body)
		if len(r) > 800 {
			r = r[:800]
		}
		fmt.Fprintf(&b, "请求 %d %s：%s\n", i+1, f.paths[i], string(r))
	}
	fmt.Fprintf(&b, "不算数的请求：%v", f.strays)
	return b.String()
}

// feishuBody 是假飞书收到的一个请求体。
type feishuBody struct {
	Timestamp string `json:"timestamp"`
	Sign      string `json:"sign"`
	MsgType   string `json:"msg_type"`
	Content   struct {
		Post map[string]struct {
			Title   string `json:"title"`
			Content [][]struct {
				Tag  string `json:"tag"`
				Text string `json:"text"`
				Href string `json:"href"`
			} `json:"content"`
		} `json:"post"`
	} `json:"content"`
}

func parseFeishu(t *testing.T, raw string) feishuBody {
	t.Helper()
	var b feishuBody
	if err := json.Unmarshal([]byte(raw), &b); err != nil {
		t.Fatalf("飞书收到的不是 JSON：%v\n%s", err, raw)
	}
	return b
}

// text 是富文本消息里的全部文字（标题、各段、链接），一段一行。
func (b feishuBody) text() string {
	post := b.Content.Post["zh_cn"]
	lines := []string{post.Title}
	for _, para := range post.Content {
		var parts []string
		for _, n := range para {
			parts = append(parts, n.Text+n.Href)
		}
		lines = append(lines, strings.Join(parts, ""))
	}
	return strings.Join(lines, "\n")
}

type env struct {
	t      *testing.T
	ctx    context.Context
	conn   *sql.DB
	box    *secret.Box
	clock  *fakeClock
	cat    *catalog.Store
	fl     *flow.Store
	led    *ledger.Service
	mgr    *accounts.Manager
	svc    *Service
	feishu *fakeFeishu
	logs   *syncBuffer
}

type syncBuffer struct {
	mu  sync.Mutex
	buf strings.Builder
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newEnv(t *testing.T) *env {
	t.Helper()
	conn := dbtest.New(t)
	box, err := secret.New("notify-test-secret-key-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{t: time.Date(2027, 1, 15, 16, 0, 0, 0, bjtime.Zone)}
	cat := catalog.New(conn)
	cat.Now = clock.Now
	fl := flow.NewStore(conn)
	fl.Now = clock.Now
	led := ledger.NewService(conn, cat, fl)
	led.Now = clock.Now
	mgr := accounts.New(conn, box, nil) // 只用 List，不调网易
	mgr.Now = clock.Now
	svc := New(conn, box, &pending.Finder{Netease: mgr, Catalog: cat, Flow: fl, Ledger: led})
	svc.Now = clock.Now
	svc.SendGap = -1
	logs := &syncBuffer{}
	svc.Log = newTestLogger(logs)
	feishu := newFakeFeishu(t)
	svc.FeishuTestBase = feishu.srv.URL
	svc.Audit = func(ctx context.Context, q db.Querier, action, target string, detail any) error {
		return audit.Record(ctx, q, audit.System(action, target, detail, clock.Now()))
	}
	t.Cleanup(svc.Stop)
	e := &env{t: t, ctx: context.Background(), conn: conn, box: box, clock: clock, cat: cat, fl: fl, led: led, mgr: mgr, svc: svc,
		feishu: feishu, logs: logs}
	return e
}

// noDigest 关掉每日汇总（测别的事时免得它混进来）。
func (e *env) noDigest() {
	e.t.Helper()
	st := DefaultSettings()
	st.DigestEnabled = false
	if err := e.svc.SaveSettings(e.ctx, st, nil); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) exec(query string, args ...any) {
	e.t.Helper()
	if _, err := e.conn.Exec(query, args...); err != nil {
		e.t.Fatalf("%s：%v", query, err)
	}
}

func (e *env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.conn.QueryRow(query, args...).Scan(&n); err != nil {
		e.t.Fatalf("%s：%v", query, err)
	}
	return n
}

func (e *env) addAccount(label string) int64 {
	e.t.Helper()
	res, err := e.conn.Exec(`INSERT INTO netease_accounts (label, session_state, created_at, updated_at) VALUES (?, 'ok', 0, 0)`, label)
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// setAccount 直接改网易账号的一行，造出账号管理器给出的各种状态。
func (e *env) setAccount(id int64, assignments string, args ...any) {
	e.t.Helper()
	e.exec(`UPDATE netease_accounts SET `+assignments+` WHERE id = ?`, append(args, id)...)
}

// listedSince 是 addComponent 的作品的上架时间：它们都是上过架的（状态是审核中、驳回的，是上过架的作品提交了更新）。
// 要测从未上架的用 addItem，不写上架时间。
const listedSince = "2026-06-01 10:00:00"

// addComponent 让（账号, itemID）这件上过架的作品以状态 status 出现在给定的平台上（经 catalog 的镜像入口，同正式运行），
// 返回组件 ID。
func (e *env) addComponent(accountID int64, itemID, name, status string, platforms ...string) int64 {
	e.t.Helper()
	var id int64
	for _, p := range platforms {
		id = e.addItem(accountID, p, catalog.RemoteItem{ItemID: itemID, Name: name, Status: status, PriceType: "diamond", Price: 300,
			OnlineTime: listedSince})
	}
	return id
}

// addItem 让作品 item（状态、价格、上架时间照写）出现在账号的 platform 上，返回组件 ID。
func (e *env) addItem(accountID int64, platform string, item catalog.RemoteItem) int64 {
	e.t.Helper()
	var r catalog.Ensured
	err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error {
		var err error
		r, err = e.cat.EnsureListing(e.ctx, tx, accountID, platform, item)
		return err
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return r.ComponentID
}

func (e *env) listingID(componentID int64, platform string) int64 {
	e.t.Helper()
	var id int64
	if err := e.conn.QueryRow(`SELECT id FROM listings WHERE component_id = ? AND platform = ?`, componentID, platform).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// failures 设一个"组件 × 平台"的连续失败次数和原因。
func (e *env) failures(listingID int64, n int, lastError string) {
	e.t.Helper()
	e.exec(`INSERT INTO sync_state (listing_id, last_attempt_at, last_error, failures) VALUES (?, ?, ?, ?)
		ON CONFLICT (listing_id) DO UPDATE SET last_error = excluded.last_error, failures = excluded.failures`,
		listingID, e.clock.Now().Unix(), lastError, n)
}

func (e *env) channel(name string, cats ...string) int64 {
	e.t.Helper()
	in := ChannelInput{Type: ChannelFeishu, Name: name, WebhookURL: testHook, Secret: testSecret}
	if len(cats) > 0 {
		in.Categories = &cats
	}
	c, err := e.svc.CreateChannel(e.ctx, in)
	if err != nil {
		e.t.Fatal(err)
	}
	return c.ID
}

func (e *env) eval() {
	e.t.Helper()
	if err := e.svc.Evaluate(e.ctx); err != nil {
		e.t.Fatal(err)
	}
}

// evalAfter 拨过 d 再对照一次。
func (e *env) evalAfter(d time.Duration) {
	e.t.Helper()
	e.clock.Advance(d)
	e.eval()
}

// notes 返回全部通知（旧的在前）。
func (e *env) notes() []Notification {
	e.t.Helper()
	list, err := e.svc.loadNotifications(e.ctx, e.conn,
		`SELECT n.id, n.kind, n.category, n.audience, n.payload, n.created_at FROM notifications n ORDER BY n.id`)
	if err != nil {
		e.t.Fatal(err)
	}
	return list
}

// kinds 是全部通知的种类（旧的在前），每条后面带合并的件数，如 "sync_failed×3 sync_recovered×1"。
func (e *env) kinds() string {
	e.t.Helper()
	var out []string
	for _, n := range e.notes() {
		out = append(out, fmt.Sprintf("%s×%d", n.Kind, len(n.Items)))
	}
	return strings.Join(out, " ")
}

// last 是最新的一条通知。
func (e *env) last() Notification {
	e.t.Helper()
	list := e.notes()
	if len(list) == 0 {
		e.t.Fatal("没有通知")
	}
	return list[len(list)-1]
}

func (e *env) wantKinds(want string) {
	e.t.Helper()
	if got := e.kinds(); got != want {
		e.t.Fatalf("通知：%q\nwant %q", got, want)
	}
}

// delivery 是一条通知在一个渠道上的送达记录。
func (e *env) delivery(notificationID, channelID int64) Delivery {
	e.t.Helper()
	rec, err := e.svc.Record(e.ctx, notificationID)
	if err != nil {
		e.t.Fatal(err)
	}
	for _, d := range rec.Deliveries {
		if d.ChannelID == channelID {
			return d
		}
	}
	e.t.Fatalf("通知 %d 在渠道 %d 上没有送达记录：%+v", notificationID, channelID, rec.Deliveries)
	return Delivery{}
}

func newTestLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

// rendered 是一条通知排好的全部文字（每段一行，末尾也有换行）。
func rendered(n Notification) string {
	m := Render(n, "https://arris.example.com")
	return strings.Join(append(append([]string{m.Title}, m.Lines...), m.Action, m.Link), "\n") + "\n"
}
