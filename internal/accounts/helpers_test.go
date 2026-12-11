package accounts

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/db/dbtest"
	"arris/internal/netease"
	"arris/internal/secret"
)

const (
	testEmail    = "mod.maker@example.net" // 编的地址；参考资料里出现过的邮箱不进代码
	testPassword = "Pw-SECRET-netease-9"
	smartID      = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	testItemID   = "4668510487232153601"
	apiLayout    = "2006-01-02T15:04:05.000Z"
)

// ───────────────────────── 假时钟 ─────────────────────────

// fakeClock：Sleep 不真的等，只把时间往后拨并记下来。网易客户端和 Manager 共用它。
type fakeClock struct {
	mu    sync.Mutex
	now   time.Time
	slept []time.Duration
}

func newFakeClock() *fakeClock {
	return &fakeClock{now: time.Date(2026, 11, 20, 8, 0, 0, 0, time.UTC)}
}

func (c *fakeClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *fakeClock) Sleep(ctx context.Context, d time.Duration) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	c.slept = append(c.slept, d)
	c.now = c.now.Add(d)
	return nil
}

func (c *fakeClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

// takeSleeps 返回并清空记下的等待。
func (c *fakeClock) takeSleeps() []time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := c.slept
	c.slept = nil
	return out
}

// ───────────────────────── 假网易 ─────────────────────────

// ursReply 是登录服务某一步的回复。
type ursReply struct {
	body  string
	grant bool   // 种下一个开发者平台认的新 NTES_SESS
	extra string // 再加一行 Set-Cookie（原样）
}

// apiReply 是开发者平台接口的一次脚本回复（会话有效时才用）。
type apiReply struct {
	body   string
	rotate bool // 换发一个新的 NTES_SESS，旧的作废
}

type fakeCall struct {
	name   string // 登录步骤名（ini、l…），或开发者平台接口的路径
	query  string
	cookie string
}

type orderWindow struct {
	begin, end time.Time
	truncated  bool
	huge       bool
	stalled    bool // 拖着没回复（见 fakeNetEase.stall）
}

type fakeOrder struct {
	id        string    // 回复里的 app_orderid；空串表示按它在 f.orders 里的位置编一个（同一笔订单每次都是同一个号）
	at        time.Time // 网易按它筛时段
	ship      string    // 回复里的 ship_time；空串表示把 at 写成北京时间
	point     int64
	pointType string // 空串表示付费钻石
	refund    string
}

type fakeItem struct {
	ItemID string `json:"item_id"`
	Name   string `json:"item_name"`
	Status string `json:"status"`
}

// fakeNetEase 假装网易：登录服务按步骤名回脚本里的回复（请求体是加密的，不解密），开发者平台按 Cookie 里的
// NTES_SESS 判断登录与否。所有请求都经 APIBase / URSBase 指到这台测试服务器。
type fakeNetEase struct {
	t    *testing.T
	srv  *httptest.Server
	host string

	mu          sync.Mutex
	valid       map[string]bool       // 开发者平台认的 NTES_SESS
	nickname    string                // users/me 回的昵称
	userID      string                // users/me 回的 user_id；空串表示不给这个字段
	userIDs     map[string]string     // 按 NTES_SESS 给的 user_id（有就用它，不用 userID）
	issued      int                   // 发过几个 NTES_SESS
	devices     int                   // ini 种过几个设备 Cookie
	steps       map[string][]ursReply // 登录步骤的脚本：依次用，最后一个重复用
	api         map[string][]apiReply // 开发者平台接口的脚本：依次用，用完回到默认行为
	items       map[string][]fakeItem // 平台段（pe / comp）→ 作品
	orders      []fakeOrder
	orderCap    int               // 订单接口一次最多给几条；0 = 不限
	hugeOver    time.Duration     // 时段长于它时订单接口回一个超过 32 MiB 的回复；0 = 不会
	hold        time.Duration     // 每个请求在服务器里停留多久（真实时间），用来检查并发
	onLogin     func(step string) // 收到登录步骤时调用（在锁外）
	drop        bool              // 网络故障：开发者平台的请求一律不回复、直接断开连接（登录服务不受影响）
	inflight    int
	maxInflight int
	calls       []fakeCall
	windows     []orderWindow

	// stall：订单请求的时段让它返回真时（在锁里调用），服务器不回复，一直拖到客户端放弃（客户端自己超时，或调用方取消），
	// 拖着的请求不用掉 scriptAPI 的脚本。stallMidBody：拖之前先回状态行和半截回复（读回复时超时）。onStall 在开始拖的时候
	// 调用（在锁外）。也由 mu 保护。
	stall        func(begin, end time.Time) bool
	stallMidBody bool
	onStall      func()
}

func newFakeNetEase(t *testing.T) *fakeNetEase {
	t.Helper()
	f := &fakeNetEase{
		t: t, valid: map[string]bool{}, nickname: "测试开发者",
		steps: map[string][]ursReply{}, api: map[string][]apiReply{}, items: map[string][]fakeItem{},
	}
	f.srv = httptest.NewTLSServer(f)
	t.Cleanup(f.srv.Close)
	u, err := url.Parse(f.srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	f.host = u.Host
	return f
}

type httpReply struct {
	status  int
	cookies []string
	body    string
	huge    bool
}

func (f *fakeNetEase) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	f.inflight++
	f.maxInflight = max(f.maxInflight, f.inflight)
	hold, onLogin, drop := f.hold, f.onLogin, f.drop
	f.mu.Unlock()
	if hold > 0 {
		time.Sleep(hold)
	}
	step, isLogin := strings.CutPrefix(r.URL.Path, "/dl/zj/mail/")
	if isLogin && onLogin != nil {
		onLogin(step)
	}
	_, _ = io.Copy(io.Discard, r.Body)
	if drop && !isLogin {
		f.mu.Lock()
		f.calls = append(f.calls, fakeCall{name: r.URL.Path, query: r.URL.RawQuery, cookie: r.Header.Get("Cookie")})
		f.inflight--
		f.mu.Unlock()
		// 什么都不写就断开：客户端读回复时出错。drop 一直开着，客户端换新连接重试也一样失败。
		panic(http.ErrAbortHandler)
	}
	if f.stallOrders(w, r) {
		return
	}
	reply := f.handle(r)
	// 先减计数再写回复：客户端收到回复之后才会发下一个请求，这样并发计数不会误报。
	f.mu.Lock()
	f.inflight--
	f.mu.Unlock()
	for _, c := range reply.cookies {
		w.Header().Add("Set-Cookie", c)
	}
	if reply.huge {
		chunk := []byte(strings.Repeat(" ", 1<<20))
		for range 33 { // 33 MiB，超过客户端 32 MiB 的上限
			if _, err := w.Write(chunk); err != nil {
				return
			}
		}
		return
	}
	if reply.status != 0 {
		w.WriteHeader(reply.status)
	}
	_, _ = io.WriteString(w, reply.body)
}

// stallOrders：订单请求的时段要拖着（见 stall）时记下这一次，然后不回复，直到客户端断开，再放弃这个回复（panic
// http.ErrAbortHandler，不返回）；不拖的返回假。
func (f *fakeNetEase) stallOrders(w http.ResponseWriter, r *http.Request) bool {
	if !strings.HasSuffix(r.URL.Path, "/incomes/") {
		return false
	}
	q := r.URL.Query()
	begin, err1 := time.Parse(apiLayout, q.Get("begin_time"))
	end, err2 := time.Parse(apiLayout, q.Get("end_time"))
	f.mu.Lock()
	if f.stall == nil || err1 != nil || err2 != nil || !f.stall(begin, end) {
		f.mu.Unlock()
		return false
	}
	midBody, onStall := f.stallMidBody, f.onStall
	f.calls = append(f.calls, fakeCall{name: r.URL.Path, query: r.URL.RawQuery, cookie: r.Header.Get("Cookie")})
	f.windows = append(f.windows, orderWindow{begin: begin, end: end, stalled: true})
	// 先减计数：客户端放弃以后就会发下一个请求，不等这边发现连接断了。
	f.inflight--
	f.mu.Unlock()
	if onStall != nil {
		onStall()
	}
	if midBody {
		_, _ = io.WriteString(w, `{"status":"ok","data":{"count":`)
		if fl, ok := w.(http.Flusher); ok {
			fl.Flush()
		}
	}
	select {
	case <-r.Context().Done(): // 客户端断开了连接
	case <-time.After(time.Minute): // 兜底：客户端一直不放弃时，别让测试服务器关不掉
	}
	// 放弃这个回复、直接断开（不能正常返回）：正常返回的话 net/http 会把分块的回复好好收尾（写上结尾的空块），而客户端超时关连接
	// 时先发 TLS 的 close_notify、再关套接字——机器忙时这两步之间隔得开，收尾的空块恰好赶在套接字关掉之前到，客户端就把半截正文
	// 当成读完了（"回复不是 JSON"，b96 查到的偶发）。真的网易卡住时也不会把回复好好收尾。
	panic(http.ErrAbortHandler)
}

func (f *fakeNetEase) handle(r *http.Request) httpReply {
	cookie := r.Header.Get("Cookie")
	f.mu.Lock()
	defer f.mu.Unlock()
	if step, ok := strings.CutPrefix(r.URL.Path, "/dl/zj/mail/"); ok {
		f.calls = append(f.calls, fakeCall{name: step, cookie: cookie})
		return f.loginReplyLocked(step)
	}
	f.calls = append(f.calls, fakeCall{name: r.URL.Path, query: r.URL.RawQuery, cookie: cookie})
	if r.URL.Path == "/users/login" {
		return httpReply{body: `{"status":"ok"}`}
	}
	sess := cookieValue(cookie, "NTES_SESS")
	if !f.valid[sess] {
		return httpReply{body: `{"status":"no_login","msg":"请先登录"}`}
	}
	if q := f.api[r.URL.Path]; len(q) > 0 {
		a := q[0]
		f.api[r.URL.Path] = q[1:]
		reply := httpReply{body: a.body}
		if a.rotate {
			delete(f.valid, sess)
			value := f.issueLocked("rotated")
			reply.cookies = append(reply.cookies, "NTES_SESS="+value+"; Domain=.163.com; Path=/; Secure; HttpOnly")
		}
		return reply
	}
	switch path := r.URL.Path; {
	case path == "/users/me":
		nick, _ := json.Marshal(f.nickname)
		uid, who := "", f.userID
		if v, ok := f.userIDs[sess]; ok {
			who = v
		}
		if who != "" {
			raw, _ := json.Marshal(who)
			uid = `"user_id":` + string(raw) + `,`
		}
		return httpReply{body: `{"status":"ok","data":{` + uid + `"nickname":` + string(nick) + `,"level":3}}`}
	case strings.HasSuffix(path, "/incomes/"):
		return f.ordersReplyLocked(r.URL.Query())
	case strings.HasPrefix(path, "/items/categories/"):
		seg := strings.Trim(strings.TrimPrefix(path, "/items/categories/"), "/")
		items := f.items[seg]
		if items == nil {
			items = []fakeItem{}
		}
		data, _ := json.Marshal(items)
		return httpReply{body: fmt.Sprintf(`{"status":"ok","data":{"count":%d,"item":%s}}`, len(items), data)}
	}
	f.t.Errorf("假网易收到意外的请求：%s %s", r.Method, r.URL.Path)
	return httpReply{status: http.StatusNotFound}
}

func (f *fakeNetEase) loginReplyLocked(step string) httpReply {
	var a ursReply
	if q := f.steps[step]; len(q) > 0 {
		a = q[0]
		if len(q) > 1 {
			f.steps[step] = q[1:]
		}
	} else {
		a = defaultURS(step)
	}
	reply := httpReply{body: a.body}
	if step == "ini" {
		// 没写 Domain：设备 Cookie 只属于 dl.reg.163.com；有过期时间，算"设备 Cookie"。
		f.devices++
		reply.cookies = append(reply.cookies, fmt.Sprintf("l_s_device=dev-%d; Path=/; Max-Age=31536000", f.devices))
	}
	if a.grant {
		value := f.issueLocked("sess-from-login")
		reply.cookies = append(reply.cookies, "NTES_SESS="+value+"; Domain=.163.com; Path=/; Secure; HttpOnly")
	}
	if a.extra != "" {
		reply.cookies = append(reply.cookies, a.extra)
	}
	return reply
}

func defaultURS(step string) ursReply {
	switch step {
	case "ini":
		return ursReply{body: `{"ret":"201","capFlag":0,"capId":"` + smartID + `"}`}
	case "powGetP":
		return ursReply{body: `{"ret":"201","pVInfo":{"needCheck":false}}`} // 不出工作量证明题
	case "gt":
		return ursReply{body: `{"ret":"201","tk":"ticket-1"}`}
	case "l":
		return ursReply{body: `{"ret":"201"}`, grant: true}
	}
	return ursReply{body: `{"ret":"201"}`}
}

func (f *fakeNetEase) issueLocked(prefix string) string {
	f.issued++
	value := fmt.Sprintf("%s-%d", prefix, f.issued)
	f.valid[value] = true
	return value
}

func (f *fakeNetEase) ordersReplyLocked(q url.Values) httpReply {
	begin, err1 := time.Parse(apiLayout, q.Get("begin_time"))
	end, err2 := time.Parse(apiLayout, q.Get("end_time"))
	if err1 != nil || err2 != nil {
		f.t.Errorf("订单接口的时间参数不对：%v", q)
		return httpReply{status: http.StatusBadRequest}
	}
	if f.hugeOver > 0 && end.Sub(begin) > f.hugeOver {
		f.windows = append(f.windows, orderWindow{begin: begin, end: end, huge: true})
		return httpReply{huge: true}
	}
	var matched []fakeOrder
	for i, o := range f.orders {
		if !o.at.Before(begin) && !o.at.After(end) {
			if o.id == "" {
				o.id = fmt.Sprintf("order-%d", i)
			}
			matched = append(matched, o)
		}
	}
	list := matched
	truncated := f.orderCap > 0 && len(list) > f.orderCap
	if truncated {
		list = list[:f.orderCap]
	}
	f.windows = append(f.windows, orderWindow{begin: begin, end: end, truncated: truncated})
	type wire struct {
		OrderID   string  `json:"app_orderid"`
		BuyerID   string  `json:"app_uid"`
		Point     int64   `json:"point"`
		PointType string  `json:"point_type"`
		Refund    *string `json:"refund_status"`
		Ship      string  `json:"ship_time"`
	}
	out := make([]wire, 0, len(list))
	for _, o := range list {
		w := wire{OrderID: o.id, BuyerID: "buyer-id", Point: o.point, PointType: o.pointType, Ship: o.ship}
		if w.PointType == "" {
			w.PointType = netease.PointTypePaid
		}
		if w.Ship == "" {
			w.Ship = o.at.In(bjtime.Zone).Format("2006-01-02T15:04:05-07:00")
		}
		refund := o.refund
		w.Refund = &refund
		out = append(out, w)
	}
	data, _ := json.Marshal(out)
	return httpReply{body: fmt.Sprintf(`{"status":"ok","data":{"count":%d,"total_diamonds":0,"orders":%s}}`, len(matched), data)}
}

func cookieValue(header, name string) string {
	for _, part := range strings.Split(header, ";") {
		k, v, _ := strings.Cut(strings.TrimSpace(part), "=")
		if k == name {
			return v
		}
	}
	return ""
}

func (f *fakeNetEase) accept(value string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.valid[value] = true
}

// revokeAll 让开发者平台不再认任何已发出的会话（会话过期）。
func (f *fakeNetEase) revokeAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.valid = map[string]bool{}
}

// script 设定登录服务某一步的回复；不给回复就回到默认行为。
func (f *fakeNetEase) script(step string, replies ...ursReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps[step] = replies
}

func (f *fakeNetEase) scriptAPI(path string, replies ...apiReply) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.api[path] = replies
}

func (f *fakeNetEase) set(fn func(f *fakeNetEase)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}

func (f *fakeNetEase) allCalls() []fakeCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]fakeCall(nil), f.calls...)
}

func (f *fakeNetEase) names() []string {
	var out []string
	for _, c := range f.allCalls() {
		out = append(out, c.name)
	}
	return out
}

func (f *fakeNetEase) find(name string) []fakeCall {
	var out []fakeCall
	for _, c := range f.allCalls() {
		if c.name == name {
			out = append(out, c)
		}
	}
	return out
}

func (f *fakeNetEase) count(name string) int { return len(f.find(name)) }

func (f *fakeNetEase) orderWindows() []orderWindow {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]orderWindow(nil), f.windows...)
}

// reset 清空请求记录。
func (f *fakeNetEase) reset() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = nil
	f.windows = nil
}

// onlyTo 只放行发往测试服务器的请求：测试绝不能连到真的网易。
type onlyTo struct {
	host string
	rt   http.RoundTripper
}

func (o onlyTo) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != o.host {
		return nil, fmt.Errorf("测试里不许访问 %s", r.URL.Host)
	}
	return o.rt.RoundTrip(r)
}

// ───────────────────────── 测试环境 ─────────────────────────

type harness struct {
	t     *testing.T
	ctx   context.Context
	m     *Manager
	f     *fakeNetEase
	clock *fakeClock
	conn  *sql.DB
	box   *secret.Box

	mu     sync.Mutex
	events []Event
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	f := newFakeNetEase(t)
	clock := newFakeClock()
	conn := dbtest.New(t)
	box, err := secret.New("accounts-test-server-key-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	h := &harness{t: t, ctx: context.Background(), f: f, clock: clock, conn: conn, box: box}
	h.m = h.newManager()
	return h
}

// newManager 用同一个库、同一把密钥、同一个假网易再建一个 Manager（模拟进程重启）。
func (h *harness) newManager() *Manager {
	client := &netease.Client{
		HTTP:    &http.Client{Transport: onlyTo{host: h.f.host, rt: h.f.srv.Client().Transport}, Timeout: 30 * time.Second},
		APIBase: h.f.srv.URL,
		URSBase: h.f.srv.URL,
		Now:     h.clock.Now,
		Sleep:   h.clock.Sleep,
	}
	m := New(h.conn, h.box, client)
	m.Now, m.Sleep = h.clock.Now, h.clock.Sleep
	// 前台用完以后给它留的余量（queue.go 的规则 2）在这里关掉：别的测试都是先导入 Cookie（前台）再拉取（后台），按的是限速间隔；
	// 余量由 queue_test.go 专门测。
	m.ForegroundGrace = 0
	m.OnEvent = func(e Event) {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.events = append(h.events, e)
	}
	return m
}

func (h *harness) takeEvents() []Event {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := h.events
	h.events = nil
	return out
}

func kinds(events []Event) []string {
	var out []string
	for _, e := range events {
		out = append(out, e.Kind)
	}
	return out
}

// create 新建一个没有凭据的账号。
func (h *harness) create(label string) int64 {
	h.t.Helper()
	a, err := h.m.Create(h.ctx, label, 0)
	if err != nil {
		h.t.Fatal(err)
	}
	return a.ID
}

// withCookie 新建账号并导入一个网易认的会话 value；清空请求记录、事件和等待记录。
func (h *harness) withCookie(label, value string) int64 {
	h.t.Helper()
	id := h.create(label)
	h.f.accept(value)
	if _, err := h.m.ImportCookie(h.ctx, id, "NTES_SESS="+value); err != nil {
		h.t.Fatal(err)
	}
	h.settle()
	return id
}

// withLogin 新建账号并用邮箱密码登录（保存密码）；清空记录。
func (h *harness) withLogin(label string) int64 {
	h.t.Helper()
	id := h.create(label)
	c, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1)
	if err != nil || c != nil {
		h.t.Fatalf("登录：%v %+v", err, c)
	}
	h.settle()
	return id
}

func (h *harness) settle() {
	h.f.reset()
	h.takeEvents()
	h.clock.takeSleeps()
}

// stored 是库里的一行原样。
type stored struct {
	email, passwordEnc, cookiesEnc sql.NullString
	state, nickname, lastError     string
	lastErrorAt, lastLoginAt       sql.NullInt64
	lastOKAt                       sql.NullInt64
}

func (h *harness) stored(id int64) stored {
	h.t.Helper()
	var s stored
	err := h.conn.QueryRow(`SELECT email, password_enc, cookies_enc, session_state, COALESCE(nickname, ''),
		COALESCE(last_error, ''), last_error_at, last_login_at, last_ok_at FROM netease_accounts WHERE id = ?`, id).
		Scan(&s.email, &s.passwordEnc, &s.cookiesEnc, &s.state, &s.nickname, &s.lastError, &s.lastErrorAt, &s.lastLoginAt, &s.lastOKAt)
	if err != nil {
		h.t.Fatal(err)
	}
	return s
}

// sessionJSON 解开库里存的会话。
func (h *harness) sessionJSON(id int64) string {
	h.t.Helper()
	s := h.stored(id)
	if !s.cookiesEnc.Valid {
		h.t.Fatal("库里没有会话")
	}
	plain, err := h.box.Decrypt(s.cookiesEnc.String, PurposeSession)
	if err != nil {
		h.t.Fatal(err)
	}
	return string(plain)
}

func (h *harness) challengeCount() int {
	h.m.mu.Lock()
	defer h.m.mu.Unlock()
	return len(h.m.challenges)
}

func codeOf(t *testing.T, err error) string {
	t.Helper()
	ae, ok := apperr.As(err)
	if !ok {
		t.Fatalf("应返回带 *apperr.Error 的错误，得到 %T：%v", err, err)
	}
	return ae.Code
}

func statusOf(t *testing.T, err error) int {
	t.Helper()
	ae, ok := apperr.As(err)
	if !ok {
		t.Fatalf("应返回带 *apperr.Error 的错误，得到 %T：%v", err, err)
	}
	return ae.Status
}

func asLoginFailed(t *testing.T, err error) *LoginFailedError {
	t.Helper()
	var lf *LoginFailedError
	if !errors.As(err, &lf) {
		t.Fatalf("应返回 *LoginFailedError，得到 %T：%v", err, err)
	}
	return lf
}

// bj 构造北京时间的时刻。
func bj(day string, hour, minute, second int) time.Time {
	d := bjtime.MustParse(day).Start()
	return d.Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute + time.Duration(second)*time.Second)
}
