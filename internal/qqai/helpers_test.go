package qqai

import (
	"context"
	"crypto/x509"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
	"arris/internal/ledger"
	"arris/internal/qqcmd"
	"arris/internal/secret"
)

// 测试全程不出网：模型服务是本机的假服务（httptest 的 TLS 服务器），Service 的 Resolve 把测试用的域名解析成一个公网样子的
// 地址（地址检查照常跑在它上面），Dial 把这个地址接到本机的假服务，RootCAs 信任假服务的证书（它的证书带 *.example.com）。
// 密钥、原话都带着醒目的标记，断言它们不出现在不该出现的地方。

const (
	fakeHost = "llm.example.com"
	fakeBase = "https://" + fakeHost + "/v1"
	fakePath = "/v1/chat/completions"
	testKey  = "sk-MARKED-SECRET-KEY-6c1f2e"
	testMod  = "deepseek-flash"
)

// fakePublicIP 是假服务对外的样子：一个公网地址。Dial 只认它，并且只把它接到本机的假服务（从不真的连它）。
var fakePublicIP = netip.MustParseAddr("93.184.215.14")

// fakeModel 是本机的假兼容服务：按 handler 回答，记下收到的请求。
type fakeModel struct {
	t       *testing.T
	srv     *httptest.Server
	calls   atomic.Int64
	mu      sync.Mutex
	handler func(w http.ResponseWriter, r *http.Request, body []byte)
	bodies  [][]byte
	reqs    []*http.Request
}

func newFakeModel(t *testing.T) *fakeModel {
	t.Helper()
	f := &fakeModel{t: t}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		body, _ := io.ReadAll(io.LimitReader(r.Body, 64<<10))
		f.mu.Lock()
		f.bodies = append(f.bodies, body)
		f.reqs = append(f.reqs, r)
		h := f.handler
		f.mu.Unlock()
		if h == nil {
			w.WriteHeader(http.StatusInternalServerError)
			return
		}
		h(w, r, body)
	}))
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0) // 证书不对的那个测试里握手失败是预期的
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeModel) set(h func(w http.ResponseWriter, r *http.Request, body []byte)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.handler = h
}

// answer 让假服务回一个正常说完的补全，正文是 content。
func (f *fakeModel) answer(content string) {
	f.set(func(w http.ResponseWriter, _ *http.Request, _ []byte) { writeCompletion(w, content, "stop") })
}

func (f *fakeModel) last() []byte {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.bodies) == 0 {
		return nil
	}
	return f.bodies[len(f.bodies)-1]
}

func (f *fakeModel) lastRequest() *http.Request {
	f.mu.Lock()
	defer f.mu.Unlock()
	if len(f.reqs) == 0 {
		return nil
	}
	return f.reqs[len(f.reqs)-1]
}

func writeCompletion(w http.ResponseWriter, content, finish string) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"id": "x", "object": "chat.completion",
		"choices": []any{map[string]any{"index": 0, "finish_reason": finish,
			"message": map[string]any{"role": "assistant", "content": content, "reasoning_content": "想了想"}}},
		"usage": map[string]int{"prompt_tokens": 24, "completion_tokens": 12},
	})
}

func intentJSON(intent string) string {
	return `{"intent":"` + intent + `"}`
}

// point 把 s 接到假服务上。
func point(s *Service, f *fakeModel) {
	s.Resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		if host != fakeHost {
			return nil, errors.New("测试里只解析假服务的域名")
		}
		return []netip.Addr{fakePublicIP}, nil
	}
	s.Dial = func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
		if addr.Addr() != fakePublicIP || addr.Port() != 443 {
			return nil, errors.New("测试里只拨假服务")
		}
		var d net.Dialer
		return d.DialContext(ctx, "tcp", f.srv.Listener.Addr().String())
	}
	pool := x509.NewCertPool()
	pool.AddCert(f.srv.Certificate())
	s.RootCAs = pool
}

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

// env 是一个只有模糊识别的测试环境（配置、测试连接、识别器本身）。
type env struct {
	t     *testing.T
	ctx   context.Context
	conn  *sql.DB
	box   *secret.Box
	clock *fakeClock
	svc   *Service
	model *fakeModel
	admin Actor
}

var today = bjtime.Day("2026-12-08")

func at(hour, minute int) time.Time {
	return today.Start().Add(time.Duration(hour)*time.Hour + time.Duration(minute)*time.Minute)
}

func newEnv(t *testing.T) *env {
	t.Helper()
	conn := dbtest.New(t)
	box, err := secret.New("qqai-test-secret-key-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	e := &env{t: t, ctx: context.Background(), conn: conn, box: box, clock: &fakeClock{t: at(10, 0)}}
	e.svc = New(conn, box)
	e.svc.Now = e.clock.Now
	e.model = newFakeModel(t)
	point(e.svc, e.model)
	res, err := conn.Exec(`INSERT INTO users (username, display_name, password_hash, created_at, updated_at) VALUES ('frank', 'Frank', 'h', 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	e.admin = Actor{UserID: id, Username: "frank", IP: "192.0.2.10"}
	return e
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
		e.t.Fatal(err)
	}
	return n
}

func (e *env) revision() int64 {
	e.t.Helper()
	st, err := e.svc.Status(e.ctx)
	if err != nil {
		e.t.Fatal(err)
	}
	return st.Revision
}

func ptr[T any](v T) *T { return &v }

// save 保存，带上此刻的版本号。
func (e *env) save(in Input) error {
	e.t.Helper()
	in.ExpectedRevision = e.revision()
	return e.svc.Save(e.ctx, in, e.admin)
}

func (e *env) mustSave(in Input) {
	e.t.Helper()
	if err := e.save(in); err != nil {
		e.t.Fatalf("保存：%v", err)
	}
}

// ready 保存一份完整的配置、测试通过、启用（假服务之后回 answer 的那一种）。
func (e *env) ready() {
	e.t.Helper()
	e.mustSave(Input{BaseURL: ptr(fakeBase), Model: ptr(testMod), APIKey: ptr(testKey), Thinking: ptr(ThinkingDeepSeekOff)})
	e.model.answer(intentJSON("flow"))
	res, err := e.svc.Test(e.ctx, e.revision(), e.admin)
	if err != nil || !res.OK {
		e.t.Fatalf("测试连接：%+v %v", res, err)
	}
	e.mustSave(Input{Enabled: ptr(true)})
	e.svc.tests = map[int64][]time.Time{} // 测试连接的限次不影响后面
}

// ───────────────────────── 整条链路：指令层 + 识别器 ─────────────────────────

// world 是指令层的一个小世界（北京时间 2026-12-08 10:00）：
//
//	组件 1 风铃小径   负责人成员 1   listing 11
//	组件 2 月光 工坊   负责人成员 1   listing 21
//	组件 3 雨后       负责人成员 1   listing 31
//	组件 4 雨后       负责人成员 1   listing 41
//	组件 5 雾港       负责人成员 2   listing 51（成员 1 看不到）
//
// 本期 2026-12（11-22～12-22）已建，每个 listing 11-22 起每天 1 单 10 钻，今天 09:00 拉过。账号：own（成员 1，只看自己的），
// admin（全部权限）。纸船不存在。
type world struct {
	*env
	cmds  *qqcmd.Service
	users map[string]int64
	next  int
}

type fakeAccounts struct{}

func (fakeAccounts) List(context.Context) ([]accounts.Account, error) {
	return []accounts.Account{{ID: 1, Label: "账号 1", SessionState: accounts.StateOK, IsActive: true}}, nil
}

func newWorld(t *testing.T) *world {
	t.Helper()
	e := newEnv(t)
	cat := catalog.New(e.conn)
	cat.Now = e.clock.Now
	fl := flow.NewStore(e.conn)
	fl.Now = e.clock.Now
	led := ledger.NewService(e.conn, cat, fl)
	led.Now = e.clock.Now
	w := &world{env: e, users: map[string]int64{}}
	w.cmds = qqcmd.New(qqcmd.Deps{DB: e.conn, Box: e.box, Catalog: cat, Flow: fl, Ledger: led, Netease: fakeAccounts{},
		Recognizer: e.svc, Now: e.clock.Now})
	e.exec(`INSERT INTO members (id, name, created_at, updated_at) VALUES (1, '甲', 0, 0), (2, '乙', 0, 0)`)
	e.exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0)`)
	e.exec(`INSERT INTO components (id, account_id, item_id, name, owner_member_id, created_at, updated_at) VALUES
		(1, 1, '4600000000000000011', '风铃小径', 1, 0, 0),
		(2, 1, '4600000000000000021', '月光 工坊', 1, 0, 0),
		(3, 1, '4600000000000000031', '雨后', 1, 0, 0),
		(4, 1, '4600000000000000041', '雨后', 1, 0, 0),
		(5, 1, '4600000000000000051', '雾港', 2, 0, 0)`)
	for _, id := range []int{1, 2, 3, 4, 5} {
		e.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, skip_sync, status, first_seen_at, last_seen_at,
			ever_listed, listed_from_day) VALUES (?, ?, 1, 'pe', ?, 0, 'online', 0, 0, 1, '2026-11-22')`,
			id*10+1, id, "46000000000000000"+string(rune('0'+id))+"1")
		for _, d := range bjtime.Range("2026-11-22", today) {
			fetched := d.AddDays(1).Start().Unix()
			if d == today {
				fetched = at(9, 0).Unix()
			}
			e.exec(`INSERT INTO flow_daily (listing_id, day, order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds, fetched_at)
				VALUES (?, ?, 1, 0, 10, 0, 10, ?)`, id*10+1, string(d), fetched)
		}
		e.exec(`INSERT INTO sync_state (listing_id, last_attempt_at, last_success_at, failures) VALUES (?, ?, ?, 0)`,
			id*10+1, at(9, 0).Unix(), at(9, 0).Unix())
	}
	e.exec(`INSERT INTO periods (year, month, start_day, end_day, settlement_day, created_at) VALUES (2026, 12, '2026-11-22', '2026-12-22', 22, 0)`)
	w.user("u_own_7731", "member", 1, false)
	w.user("u_admin_7732", "admin", 0, true)
	return w
}

func (w *world) user(name, role string, member int64, totp bool) {
	w.t.Helper()
	var m, enc any
	if member != 0 {
		m = member
	}
	if totp {
		enc = "enc"
	}
	res, err := w.conn.Exec(`INSERT INTO users (username, display_name, password_hash, member_id, must_change_password, totp_secret_enc,
		created_at, updated_at) VALUES (?, ?, 'h', ?, 0, ?, 0, 0)`, name, strings.ToUpper(name), m, enc)
	if err != nil {
		w.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	w.exec(`INSERT INTO user_roles (user_id, role_id) SELECT ?, id FROM roles WHERE name = ?`, id, role)
	w.users[name] = id
}

const (
	worldApp   = "APP-ID-102000777"
	worldGroup = "GROUP-OPENID-SECRET-55"
	nickname   = "群昵称NICK"
)

// bound 是一个已经绑到账号 name 的发送者。
func (w *world) bound(name string) qqcmd.Message {
	w.t.Helper()
	w.next++
	m := qqcmd.Message{AppID: worldApp, Scene: qqcmd.SceneGroup, GroupID: worldGroup,
		SenderID: "MEMBER-OPENID-" + string(rune('A'+w.next)), Nickname: nickname}
	w.exec(`INSERT INTO qq_bindings (app_id, scene, group_id, openid, user_id, nickname, created_at) VALUES (?, ?, ?, ?, ?, ?, 0)`,
		m.AppID, m.Scene, m.GroupID, m.SenderID, w.users[name], nickname)
	return m
}

// ask 让 m 说一句话（时刻取时钟），之后把时钟拨过 13 秒（每人每分钟 5 条的限次不挡后面的）。
func (w *world) ask(m qqcmd.Message, text string) (qqcmd.Result, error) {
	w.t.Helper()
	m.Text, m.At = text, w.clock.Now()
	res, err := w.cmds.Handle(w.ctx, m)
	w.clock.Advance(13 * time.Second)
	return res, err
}
