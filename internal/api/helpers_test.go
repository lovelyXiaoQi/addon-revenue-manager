package api

// 这一层的测试辅助。写新接口组的测试时照着用：
//
//	h := newHarness(t)                                    // 组装好的完整处理链 + 测试库 + 可拨动的时钟
//	admin := h.makeUser("frank", userOpts{roles: []string{"admin"}, totp: true})
//	c := h.client()                                        // 像浏览器一样记住会话 Cookie 和 CSRF 令牌
//	c.login(admin)                                         // 开了两步验证的会自动带上验证码
//	r := c.post("/api/admin/users", map[string]any{...})   // 写请求自动带 X-CSRF-Token
//	r.wantStatus(200); r.decode(&v)                        // 或 r.wantError(403, "forbidden")
//
// 业务服务（组件、流水、账本）默认都有：h.cat、h.fl、h.led，用测试库和同一个可拨动的时钟，接着审计回调。
// 网易账号管理器和拉取调度器是替身（fakes_test.go）：h.accts、h.syncer，不调网易。通知是 h.notes：真的 notify.Service，
// 只是飞书的请求都发往本机的假飞书（h.notes.feishu），不往外发。
// 要换成别的：newHarness(t, withDeps(func(d *Deps) { d.Catalog = ... }))。只为测试用的接口：h.srv.api 上直接 huma.Register。

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/auth"
	"arris/internal/catalog"
	"arris/internal/config"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
	"arris/internal/iam"
	"arris/internal/ledger"
	"arris/internal/secret"
	"arris/internal/submissions"
)

// testPassword 是测试账号的密码；goodNewPassword 能通过强度检查。
const (
	testPassword    = "plum-orbit-canyon-47"
	goodNewPassword = "violet-harbor-lantern-82"
	testHost        = "arris.test"
)

// 成员与 iam 测试一致：Frank=1、小明=2、司马某=3。
const (
	memberFrank  int64 = 1
	memberWalter int64 = 2
	memberSM     int64 = 3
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

// syncBuffer 是并发安全的日志缓冲。
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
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

type harness struct {
	t      *testing.T
	ctx    context.Context
	conn   *sql.DB
	box    *secret.Box
	clock  *fakeClock
	cfg    config.Config
	iam    *iam.Service
	cat    *catalog.Store
	fl     *flow.Store
	led    *ledger.Service
	accts  *fakeAccounts      // 默认的网易账号管理器替身（换掉了 Deps.Accounts 时为 nil）
	syncer *fakeSyncer        // 默认的拉取调度器替身（换掉了 Deps.Syncer 时为 nil）
	notes  *fakeNotify        // 默认的通知替身（换掉了 Deps.Notify 时为 nil）；它的飞书请求都发往 notes.feishu
	qq     *fakeQQRuntime     // 默认的 QQ 机器人运行时替身（换掉了 Deps.QQ 时为 nil）
	subs   *submissions.Store // 提交单：暂存目录在测试的临时目录里，用同一个时钟，接着审计回调和通知
	srv    *Server
	logs   *syncBuffer
}

type harnessOption func(*Deps)

// configT 让 withConfig 的回调写起来短一点。
type configT = config.Config

// withConfig 在组装前改配置（例如打开文档、设置对外地址）。
func withConfig(f func(*config.Config)) harnessOption {
	return func(d *Deps) { f(&d.Config) }
}

// withFrontend 提供前端文件。
func withFrontend(files fs.FS) harnessOption {
	return func(d *Deps) { d.Frontend = files }
}

// withDeps 改任意依赖（给以后的业务服务用）。
func withDeps(f func(*Deps)) harnessOption { return f }

// testConfig 与正式默认值相同（Cookie 带 Secure 和 __Host- 前缀、只信本机代理），只是不读环境变量。
func testConfig() config.Config {
	return config.Config{
		DataDir:                 "unused",
		Listen:                  "127.0.0.1:0",
		CookieSecure:            true,
		TrustedProxies:          []netip.Prefix{netip.MustParsePrefix("127.0.0.1/32"), netip.MustParsePrefix("::1/128")},
		SessionIdle:             2 * time.Hour,
		SessionMax:              12 * time.Hour,
		PasswordMinLength:       12,
		HashConcurrency:         4,
		LoginWindow:             15 * time.Minute,
		LoginMaxFailuresPerUser: 5,
		LoginMaxFailuresPerIP:   20,
	}
}

// cheapArgon2 是测试用的最低开销的哈希参数（time 1、memory 1024 KiB、1 个线程），测试跑得快。
func cheapArgon2() auth.Argon2Params {
	return auth.Argon2Params{Time: 1, Memory: 1024, Threads: 1, SaltLen: 16, KeyLen: 32}
}

func newTestLogger(w io.Writer) *slog.Logger {
	return slog.New(slog.NewTextHandler(w, &slog.HandlerOptions{Level: slog.LevelDebug}))
}

func newHarness(t *testing.T, opts ...harnessOption) *harness {
	t.Helper()
	conn := dbtest.New(t)
	box, err := secret.New("api-test-secret-key-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	logs := &syncBuffer{}
	d := Deps{Config: testConfig(), Logger: newTestLogger(logs), Version: "test"}
	for _, o := range opts {
		o(&d)
	}
	svc := iam.New(conn, box, d.Config, iam.WithArgon2Params(cheapArgon2()), iam.WithClock(clock.Now))
	if d.IAM == nil {
		d.IAM = svc
	}
	if d.Catalog == nil {
		d.Catalog = catalog.New(conn)
		d.Catalog.Now = clock.Now
		d.Catalog.Audit = AuditHook(clock.Now)
	}
	if d.Flow == nil {
		d.Flow = flow.NewStore(conn)
		d.Flow.Now = clock.Now
		d.Flow.Audit = AuditHook(clock.Now)
	}
	if d.Ledger == nil {
		d.Ledger = ledger.NewService(conn, d.Catalog, d.Flow)
		d.Ledger.Now = clock.Now
		d.Ledger.Audit = AuditHook(clock.Now)
	}
	var accts *fakeAccounts
	if d.Accounts == nil {
		accts = newFakeAccounts(t, conn, box, clock.Now)
		d.Accounts = accts
	}
	var syncer *fakeSyncer
	if d.Syncer == nil {
		syncer = &fakeSyncer{}
		d.Syncer = syncer
	}
	var notes *fakeNotify
	if d.Notify == nil {
		notes = newFakeNotify(t, conn, box, clock.Now, d)
		d.Notify = notes
	}
	var qq *fakeQQRuntime
	if d.QQ == nil && notes != nil {
		qq = newFakeQQRuntime(conn, box, clock.Now, notes.Service, d)
		d.QQ = qq
	}
	if d.Submissions == nil {
		d.Submissions = submissions.New(conn, filepath.Join(t.TempDir(), "uploads"))
		d.Submissions.Now = clock.Now
		d.Submissions.Audit = AuditHook(clock.Now)
		if notes != nil {
			d.Submissions.Notify = notes.SubmissionEvent
		}
		t.Cleanup(func() { d.Submissions.Close() })
	}
	if d.WriteBurst == 0 {
		// 测试里一个会话会连发很多写请求（比如挨个试每个接口），时钟又是停着的：默认把写请求的限速放到很宽，
		// 专门测限速的测试自己设成正式的数字（-1）。
		d.WriteBurst = 1 << 20
	}
	if d.AccountWriteBurst == 0 {
		d.AccountWriteBurst = 1 << 20
	}
	srv, err := New(d)
	if err != nil {
		t.Fatal(err)
	}
	// 在测试库关掉之前（dbtest 的清理先登记、后执行）停下后台拉取任务。
	t.Cleanup(srv.Close)
	_, err = conn.Exec(`INSERT INTO members (id, name, created_at, updated_at)
		VALUES (1, 'Frank', 0, 0), (2, '小明', 0, 0), (3, '司马某', 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	return &harness{t: t, ctx: context.Background(), conn: conn, box: box, clock: clock, cfg: d.Config,
		iam: d.IAM, cat: d.Catalog, fl: d.Flow, led: d.Ledger, accts: accts, syncer: syncer, notes: notes, qq: qq, subs: d.Submissions,
		srv: srv, logs: logs}
}

type testUser struct {
	ID         int64
	Username   string
	Password   string
	TOTPSecret string
}

type userOpts struct {
	roles      []string
	nodes      []string
	member     int64
	mustChange bool
	totp       bool
	inactive   bool
}

// makeUser 直接往库里插一个账号（显示名 = 用户名）。
func (h *harness) makeUser(username string, o userOpts) *testUser {
	h.t.Helper()
	hash, err := h.iam.Passwords.Hash(h.ctx, testPassword)
	if err != nil {
		h.t.Fatal(err)
	}
	var secretB32 string
	var secretEnc sql.NullString
	if o.totp {
		secretB32 = auth.NewTOTPSecret()
		enc, err := h.box.EncryptString(secretB32, auth.TOTPSecretPurpose)
		if err != nil {
			h.t.Fatal(err)
		}
		secretEnc = sql.NullString{String: enc, Valid: true}
	}
	var member sql.NullInt64
	if o.member != 0 {
		member = sql.NullInt64{Int64: o.member, Valid: true}
	}
	res, err := h.conn.Exec(`INSERT INTO users (username, display_name, password_hash, member_id, is_active,
		must_change_password, totp_secret_enc, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0)`,
		username, username, hash, member, !o.inactive, o.mustChange, secretEnc)
	if err != nil {
		h.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	for _, r := range o.roles {
		res, err := h.conn.Exec(`INSERT INTO user_roles (user_id, role_id) SELECT ?, id FROM roles WHERE name = ?`, id, r)
		if err != nil {
			h.t.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			h.t.Fatalf("角色 %s 不存在", r)
		}
	}
	for _, n := range o.nodes {
		if _, err := h.conn.Exec(`INSERT INTO user_permissions (user_id, node) VALUES (?, ?)`, id, n); err != nil {
			h.t.Fatal(err)
		}
	}
	return &testUser{ID: id, Username: username, Password: testPassword, TOTPSecret: secretB32}
}

// makeRole 直接插一个角色，返回 id。
func (h *harness) makeRole(name string, nodes ...string) int64 {
	h.t.Helper()
	res, err := h.conn.Exec(`INSERT INTO roles (name, display_name, created_at) VALUES (?, ?, 0)`, name, name)
	if err != nil {
		h.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	for _, n := range nodes {
		if _, err := h.conn.Exec(`INSERT INTO role_permissions (role_id, node) VALUES (?, ?)`, id, n); err != nil {
			h.t.Fatal(err)
		}
	}
	return id
}

func (h *harness) roleID(name string) int64 {
	h.t.Helper()
	var id int64
	if err := h.conn.QueryRow(`SELECT id FROM roles WHERE name = ?`, name).Scan(&id); err != nil {
		h.t.Fatal(err)
	}
	return id
}

// totp 返回密钥在当前时间的验证码。
func (h *harness) totp(secretB32 string) string {
	h.t.Helper()
	code, err := auth.TOTPCode(secretB32, auth.TOTPStep(h.clock.Now()))
	if err != nil {
		h.t.Fatal(err)
	}
	return code
}

func (h *harness) count(query string, args ...any) int {
	h.t.Helper()
	var n int
	if err := h.conn.QueryRow(query, args...).Scan(&n); err != nil {
		h.t.Fatal(err)
	}
	return n
}

// client 像浏览器一样记住会话 Cookie 和 CSRF 令牌。
type client struct {
	h          *harness
	token      string // 会话 Cookie 的值
	device     string // "已识别设备"Cookie 的值
	csrf       string
	remoteAddr string
	header     http.Header // 每个请求都带的头（例如 X-Forwarded-For、Origin）
}

func (h *harness) client() *client {
	return &client{h: h, remoteAddr: "192.0.2.10:40000", header: http.Header{}}
}

type response struct {
	t      *testing.T
	status int
	header http.Header
	body   []byte
}

// do 发一个请求。body 是 nil、string（原样发送）或任意值（转成 JSON）。
// 写请求自动带上 CSRF 令牌；带 Origin 头的用 c.header 或 extra 设置。
func (c *client) do(method, target string, body any, extra ...func(*http.Request)) *response {
	c.h.t.Helper()
	var rd io.Reader
	switch b := body.(type) {
	case nil:
	case string:
		rd = strings.NewReader(b)
	case []byte:
		rd = bytes.NewReader(b)
	default:
		raw, err := json.Marshal(b)
		if err != nil {
			c.h.t.Fatal(err)
		}
		rd = bytes.NewReader(raw)
	}
	req := httptest.NewRequest(method, target, rd)
	req.Host = testHost
	req.RemoteAddr = c.remoteAddr
	if rd != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	for k, vs := range c.header {
		for _, v := range vs {
			req.Header.Add(k, v)
		}
	}
	if c.token != "" {
		req.AddCookie(&http.Cookie{Name: c.h.cfg.SessionCookieName(), Value: c.token})
	}
	if c.device != "" {
		req.AddCookie(&http.Cookie{Name: c.h.cfg.DeviceCookieName(), Value: c.device})
	}
	if c.csrf != "" && isUnsafeMethod(method) {
		req.Header.Set("X-CSRF-Token", c.csrf)
	}
	for _, f := range extra {
		f(req)
	}
	rec := httptest.NewRecorder()
	c.h.srv.ServeHTTP(rec, req)
	res := rec.Result()
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	c.absorbCookies(res)
	return &response{t: c.h.t, status: res.StatusCode, header: res.Header, body: raw}
}

// absorbCookies 像浏览器一样处理会话 Cookie 和"已识别设备"Cookie：写入就记住，过期就忘掉。
func (c *client) absorbCookies(res *http.Response) {
	for _, ck := range res.Cookies() {
		var slot *string
		switch ck.Name {
		case c.h.cfg.SessionCookieName():
			slot = &c.token
		case c.h.cfg.DeviceCookieName():
			slot = &c.device
		default:
			continue
		}
		if ck.MaxAge < 0 || ck.Value == "" {
			*slot = ""
		} else {
			*slot = ck.Value
		}
	}
}

func (c *client) get(target string, extra ...func(*http.Request)) *response {
	c.h.t.Helper()
	return c.do(http.MethodGet, target, nil, extra...)
}

func (c *client) post(target string, body any, extra ...func(*http.Request)) *response {
	c.h.t.Helper()
	return c.do(http.MethodPost, target, body, extra...)
}

func (c *client) patch(target string, body any) *response {
	c.h.t.Helper()
	return c.do(http.MethodPatch, target, body)
}

func (c *client) delete(target string) *response {
	c.h.t.Helper()
	return c.do(http.MethodDelete, target, nil)
}

// login 登录（开了两步验证的自动带上当前的验证码），记下 CSRF 令牌，返回当前用户。
// 用过的验证码不能再用（防重放），所以带验证码登录后把时钟拨过一个时间步。
func (c *client) login(u *testUser) *iam.Me {
	c.h.t.Helper()
	body := map[string]string{"username": u.Username, "password": u.Password}
	if u.TOTPSecret != "" {
		body["code"] = c.h.totp(u.TOTPSecret)
	}
	r := c.post("/api/auth/login", body)
	r.wantStatus(http.StatusOK)
	var me iam.Me
	r.decode(&me)
	c.csrf = me.CSRFToken
	if u.TOTPSecret != "" {
		c.h.clock.Advance(30 * time.Second)
	}
	return &me
}

// reauth 做一次身份确认（密码 + 当前的动态验证码），之后这个会话 10 分钟内可以做高危的管理操作。确认会换发会话：
// 新的会话 Cookie 由 do 记下，新的 CSRF 令牌从响应体里取。用过的动态验证码不能再用，确认之后把时钟拨过一个时间步。
func (c *client) reauth(u *testUser) {
	c.h.t.Helper()
	var res struct {
		ReauthUntil int64  `json:"reauth_until"`
		CSRFToken   string `json:"csrf_token"`
	}
	c.post("/api/auth/reauth", map[string]string{"password": u.Password, "code": c.h.totp(u.TOTPSecret)}).
		wantStatus(http.StatusOK).decode(&res)
	if res.CSRFToken == "" || res.CSRFToken == c.csrf {
		c.h.t.Fatalf("身份确认应换发 CSRF 令牌：%+v", res)
	}
	c.csrf = res.CSRFToken
	c.h.clock.Advance(30 * time.Second)
}

// loggedIn 返回一个已经登录的客户端。
func (h *harness) loggedIn(u *testUser) *client {
	h.t.Helper()
	c := h.client()
	c.login(u)
	return c
}

func (r *response) wantStatus(status int) *response {
	r.t.Helper()
	if r.status != status {
		r.t.Fatalf("状态码 = %d, want %d；响应：%s", r.status, status, r.body)
	}
	return r
}

func (r *response) decode(v any) {
	r.t.Helper()
	if err := json.Unmarshal(r.body, v); err != nil {
		r.t.Fatalf("解析响应 %q: %v", r.body, err)
	}
}

// confirmed 是确认照算的请求体：取结算期详情（periodPath）里的 confirm，原样带回。
func confirmed(t *testing.T, c *client, periodPath string) map[string]any {
	t.Helper()
	var d periodDetailView
	c.get(periodPath).wantStatus(http.StatusOK).decode(&d)
	if d.Confirm == nil {
		t.Fatalf("详情里没有 confirm")
	}
	return map[string]any{"confirm_incomplete": true, "confirm": d.Confirm}
}

// seenOf 是裁决请求的 seen：此刻没裁决、满足 where 的争议的编号和版本（直接读库，相当于界面刚刷新过列表）。
func seenOf(t *testing.T, conn *sql.DB, where string, args ...any) []map[string]any {
	t.Helper()
	rows, err := conn.Query(`SELECT id, version FROM flow_disputes WHERE resolution IS NULL AND (`+where+`) ORDER BY id`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []map[string]any{}
	for rows.Next() {
		var id, version int64
		if err := rows.Scan(&id, &version); err != nil {
			t.Fatal(err)
		}
		out = append(out, map[string]any{"id": id, "version": version})
	}
	return out
}

// errBody 是统一错误格式的响应体。
type errBody struct {
	Code    string   `json:"code"`
	Detail  string   `json:"detail"`
	Index   *int     `json:"index"`
	Reasons []string `json:"reasons"`
}

// reasonedCodes 是错误体一定带 reasons（机器可读的原因）的代号。
var reasonedCodes = map[string]bool{"member_in_use": true, "send_blocked": true, "work_blocked": true, "missing_unacknowledged": true}

// indexedCodes 是错误体一定带 index（出错的是第几项）的代号：修改扣除项的校验、计算时扣除算不下去。
var indexedCodes = map[string]bool{"bad_deduction_name": true, "bad_deduction_stage": true, "bad_deduction_kind": true,
	"bad_deduction_value": true, "bad_deduction_scope": true, "duplicate_deduction_name": true, "component_not_registered": true,
	"deduction_exceeds_bank": true, "deduction_unallocatable": true, "component_cost_exceeds": true}

// wantError 断言状态码和错误代号，并且响应体恰好只有 code 和 detail 两个字段；
// 要人过一会儿再试的（too_many_attempts、busy、rate_limited、resolve_too_soon、confirm_too_soon……）另有 retry_after，并且带
// Retry-After 头、两者一致。
// 修改扣除项的校验错误、计算时扣除算不下去（indexedCodes）另有 index（第几项），一定有。
func (r *response) wantError(status int, code string) errBody {
	r.t.Helper()
	r.wantStatus(status)
	var raw map[string]any
	r.decode(&raw)
	if code == "too_many_attempts" || code == "busy" || code == "rate_limited" || code == "upload_busy" ||
		code == "download_busy" || code == "refresh_too_soon" || code == "resolve_too_soon" || code == "confirm_too_soon" ||
		code == "review_refresh_too_often" {
		secs, ok := raw["retry_after"].(float64)
		if !ok || secs < 1 || r.header.Get("Retry-After") != strconv.FormatInt(int64(secs), 10) {
			r.t.Fatalf("%d 应带 retry_after 和一致的 Retry-After 头：%s %v", status, r.body, r.header.Get("Retry-After"))
		}
		delete(raw, "retry_after")
	}
	// 409 dispute_changed 另带 current、409 confirm_stale 另带 confirm（此刻的样子），409 upload_offset、upload_incomplete
	// 另带 received（服务端已经收到的字节数），一定有。
	for c, key := range map[string]string{"dispute_changed": "current", "confirm_stale": "confirm", "upload_offset": "received",
		"upload_incomplete": "received"} {
		if code != c {
			continue
		}
		if _, ok := raw[key]; !ok {
			r.t.Fatalf("%s 应带 %s：%s", code, key, r.body)
		}
		delete(raw, key)
	}
	if indexedCodes[code] {
		if i, ok := raw["index"].(float64); !ok || i < 0 {
			r.t.Fatalf("%s 应带 index：%s", code, r.body)
		}
		delete(raw, "index")
	}
	if reasonedCodes[code] {
		if rs, ok := raw["reasons"].([]any); !ok || len(rs) == 0 {
			r.t.Fatalf("%s 应带 reasons：%s", code, r.body)
		}
		delete(raw, "reasons")
	}
	if len(raw) != 2 {
		r.t.Fatalf("错误响应应只有 code 和 detail：%s", r.body)
	}
	var e errBody
	r.decode(&e)
	if e.Code != code || e.Detail == "" {
		r.t.Fatalf("错误 = %+v, want 代号 %s；响应：%s", e, code, r.body)
	}
	if ct := r.header.Get("Content-Type"); ct != "application/json" {
		r.t.Fatalf("错误响应的 Content-Type = %q", ct)
	}
	return e
}

// sessionCookie 找出响应里设置会话 Cookie 的那一行。
func (r *response) sessionCookie(name string) *http.Cookie {
	for _, c := range (&http.Response{Header: r.header}).Cookies() {
		if c.Name == name {
			return c
		}
	}
	return nil
}
