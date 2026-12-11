package iam

import (
	"context"
	"database/sql"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/auth"
	"arris/internal/config"
	"arris/internal/db/dbtest"
	"arris/internal/secret"
)

// testPassword 是测试账号的密码。
const testPassword = "plum-orbit-canyon-47"

// goodNewPassword 能通过强度检查（测试里用来改密码）。
const goodNewPassword = "violet-harbor-lantern-82"

const testIP = "10.0.0.9"

// fakeClock 是可拨动的时钟。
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

// countingHasher 包住真正的密码工具，记下各方法被调用的次数；onVerify 在每次校验前调用，
// 用来模拟"校验密码期间别的请求改了数据"。
type countingHasher struct {
	PasswordHasher
	mu                  sync.Mutex
	verify, dummy, hash int
	onVerify            func()
}

func (h *countingHasher) Verify(ctx context.Context, encoded, password string) (bool, error) {
	h.mu.Lock()
	h.verify++
	hook := h.onVerify
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return h.PasswordHasher.Verify(ctx, encoded, password)
}

func (h *countingHasher) VerifyDummy(ctx context.Context, password string) error {
	h.mu.Lock()
	h.dummy++
	hook := h.onVerify
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return h.PasswordHasher.VerifyDummy(ctx, password)
}

// TryVerify、TryVerifyDummy 和不限排队的那两个一样计数（陌生设备的登录用它们）。
func (h *countingHasher) TryVerify(ctx context.Context, encoded, password string) (bool, error) {
	h.mu.Lock()
	h.verify++
	hook := h.onVerify
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return h.PasswordHasher.TryVerify(ctx, encoded, password)
}

// TryVerifyKnown（已识别设备的登录）同样计数。
func (h *countingHasher) TryVerifyKnown(ctx context.Context, encoded, password string) (bool, error) {
	h.mu.Lock()
	h.verify++
	hook := h.onVerify
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return h.PasswordHasher.TryVerifyKnown(ctx, encoded, password)
}

func (h *countingHasher) TryVerifyDummy(ctx context.Context, password string) error {
	h.mu.Lock()
	h.dummy++
	hook := h.onVerify
	h.mu.Unlock()
	if hook != nil {
		hook()
	}
	return h.PasswordHasher.TryVerifyDummy(ctx, password)
}

func (h *countingHasher) Hash(ctx context.Context, password string) (string, error) {
	h.mu.Lock()
	h.hash++
	h.mu.Unlock()
	return h.PasswordHasher.Hash(ctx, password)
}

func (h *countingHasher) counts() (verify, dummy, hash int) {
	h.mu.Lock()
	defer h.mu.Unlock()
	return h.verify, h.dummy, h.hash
}

// cheapArgon2 是测试用的低成本参数（同 argon2-cffi 的 PasswordHasher(time_cost=1, memory_cost=1024, parallelism=1)）。
func cheapArgon2() auth.Argon2Params {
	return auth.Argon2Params{Time: 1, Memory: 1024, Threads: 1, SaltLen: 16, KeyLen: 32}
}

func testConfig() config.Config {
	return config.Config{
		SessionIdle:             2 * time.Hour,
		SessionMax:              12 * time.Hour,
		PasswordMinLength:       12,
		HashConcurrency:         4,
		LoginWindow:             15 * time.Minute,
		LoginMaxFailuresPerUser: 5,
		LoginMaxFailuresPerIP:   20,
	}
}

type env struct {
	t      *testing.T
	ctx    context.Context
	conn   *sql.DB
	box    *secret.Box
	clock  *fakeClock
	svc    *Service
	hasher *countingHasher
}

// 测试用的成员和组件：Frank=1、小明=2、司马某=3；青铜重工=1、仙境=2。
// 组件就是网易作品，必须挂在某个网易账号下、带作品 ID，所以先建一个网易账号。
const (
	memberFrank  int64 = 1
	memberWalter int64 = 2
	memberSM     int64 = 3

	componentMech int64 = 1
	componentLand int64 = 2
)

func newEnv(t *testing.T) *env {
	t.Helper()
	conn := dbtest.New(t)
	box, err := secret.New("iam-test-secret-key-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	clock := &fakeClock{t: time.Unix(1_800_000_000, 0)}
	svc := New(conn, box, testConfig(), WithArgon2Params(cheapArgon2()), WithClock(clock.Now))
	hasher := &countingHasher{PasswordHasher: svc.Passwords}
	svc.Passwords = hasher
	_, err = conn.Exec(`
		INSERT INTO members (id, name, created_at, updated_at) VALUES (1, 'Frank', 0, 0), (2, '小明', 0, 0), (3, '司马某', 0, 0);
		INSERT INTO netease_accounts (id, label, created_at, updated_at) VALUES (1, '账号 1', 0, 0);
		INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES
			(1, 1, '4600000000000000001', '青铜重工', 0, 0), (2, 1, '4600000000000000002', '仙境', 0, 0);`)
	if err != nil {
		t.Fatal(err)
	}
	return &env{t: t, ctx: context.Background(), conn: conn, box: box, clock: clock, svc: svc, hasher: hasher}
}

// testUser 是测试里直接插入的账号。
type testUser struct {
	ID         int64
	Username   string
	Password   string
	TOTPSecret string // 开了两步验证时非空
}

type userOpts struct {
	roles      []string
	nodes      []string
	member     int64 // 0 = 不绑定
	components []int64
	mustChange bool
	totp       bool
	inactive   bool
	password   string
}

// makeUser 直接往库里插一个账号（显示名 = 用户名）。
func (e *env) makeUser(username string, o userOpts) *testUser {
	e.t.Helper()
	password := o.password
	if password == "" {
		password = testPassword
	}
	hash, err := e.svc.Passwords.Hash(e.ctx, password)
	if err != nil {
		e.t.Fatal(err)
	}
	var secretB32 string
	var secretEnc sql.NullString
	if o.totp {
		secretB32 = auth.NewTOTPSecret()
		enc, err := e.box.EncryptString(secretB32, auth.TOTPSecretPurpose)
		if err != nil {
			e.t.Fatal(err)
		}
		secretEnc = sql.NullString{String: enc, Valid: true}
	}
	var member sql.NullInt64
	if o.member != 0 {
		member = sql.NullInt64{Int64: o.member, Valid: true}
	}
	res, err := e.conn.Exec(`INSERT INTO users (username, display_name, password_hash, member_id, is_active,
		must_change_password, totp_secret_enc, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, 0, 0)`,
		username, username, hash, member, !o.inactive, o.mustChange, secretEnc)
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	for _, r := range o.roles {
		res, err := e.conn.Exec(`INSERT INTO user_roles (user_id, role_id) SELECT ?, id FROM roles WHERE name = ?`, id, r)
		if err != nil {
			e.t.Fatal(err)
		}
		if n, _ := res.RowsAffected(); n != 1 {
			e.t.Fatalf("角色 %s 不存在", r)
		}
	}
	for _, n := range o.nodes {
		if _, err := e.conn.Exec(`INSERT INTO user_permissions (user_id, node) VALUES (?, ?)`, id, n); err != nil {
			e.t.Fatal(err)
		}
	}
	for _, c := range o.components {
		if _, err := e.conn.Exec(`INSERT INTO user_components (user_id, component_id) VALUES (?, ?)`, id, c); err != nil {
			e.t.Fatal(err)
		}
	}
	return &testUser{ID: id, Username: username, Password: password, TOTPSecret: secretB32}
}

// makeRole 直接插一个角色，返回 id。
func (e *env) makeRole(name string, nodes ...string) int64 {
	e.t.Helper()
	res, err := e.conn.Exec(`INSERT INTO roles (name, display_name, created_at) VALUES (?, ?, 0)`, name, name)
	if err != nil {
		e.t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	for _, n := range nodes {
		if _, err := e.conn.Exec(`INSERT INTO role_permissions (role_id, node) VALUES (?, ?)`, id, n); err != nil {
			e.t.Fatal(err)
		}
	}
	return id
}

func (e *env) roleID(name string) int64 {
	e.t.Helper()
	var id int64
	if err := e.conn.QueryRow(`SELECT id FROM roles WHERE name = ?`, name).Scan(&id); err != nil {
		e.t.Fatal(err)
	}
	return id
}

// session 直接给账号开一个会话（绕过登录），返回令牌。
func (e *env) session(u *testUser) *auth.IssuedSession {
	e.t.Helper()
	issued, err := e.svc.Sessions.Create(e.ctx, e.conn, u.ID, testIP, "test-agent")
	if err != nil {
		e.t.Fatal(err)
	}
	return issued
}

func (e *env) authenticate(token string) (*Principal, error) {
	return e.svc.Authenticate(e.ctx, token, Client{IP: testIP, UserAgent: "test-agent"})
}

// principal 给账号开一个会话、记上"刚确认过身份"（高危的管理操作要它，见 StepUp），加载成 Principal。
// 测身份确认本身的用 sessionP（不带确认）。
func (e *env) principal(u *testUser) *Principal {
	e.t.Helper()
	sess := e.session(u)
	if err := e.svc.Sessions.MarkReauth(e.ctx, e.conn, sess.ID, e.clock.Now().Unix()); err != nil {
		e.t.Fatal(err)
	}
	p, err := e.authenticate(sess.Token)
	if err != nil {
		e.t.Fatal(err)
	}
	return p
}

// confirm 给 p 的会话记上"刚确认过身份"，返回重新加载的 Principal。
func (e *env) confirm(p *Principal) *Principal {
	e.t.Helper()
	if err := e.svc.Sessions.MarkReauth(e.ctx, e.conn, p.SessionID, e.clock.Now().Unix()); err != nil {
		e.t.Fatal(err)
	}
	p.ReauthAt = e.clock.Now().Unix()
	return p
}

// totp 返回密钥在当前时间偏移 offset 个时间步的验证码。
func (e *env) totp(secretB32 string, offset int64) string {
	e.t.Helper()
	code, err := auth.TOTPCode(secretB32, auth.TOTPStep(e.clock.Now())+offset)
	if err != nil {
		e.t.Fatal(err)
	}
	return code
}

// wrongTOTP 返回一个 6 位数字、但在前后各一个时间步内都不是正确验证码的码。
func (e *env) wrongTOTP(secretB32 string) string {
	e.t.Helper()
	valid := map[string]bool{}
	for off := int64(-1); off <= 1; off++ {
		valid[e.totp(secretB32, off)] = true
	}
	for _, c := range []string{"000000", "123456", "999999", "424242"} {
		if !valid[c] {
			return c
		}
	}
	e.t.Fatal("找不到错误的验证码")
	return ""
}

func (e *env) count(query string, args ...any) int {
	e.t.Helper()
	var n int
	if err := e.conn.QueryRow(query, args...).Scan(&n); err != nil {
		e.t.Fatal(err)
	}
	return n
}

// loginFailures 是登录（陌生设备和已识别设备）记下的失败次数；username 按用户名键（摘要）。
func (e *env) loginFailures(username string) int {
	return e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_key = ? AND outcome = 0 AND scope IN ('login', 'device')`,
		e.svc.userKey(username))
}

// reauthFailures 是已登录后重新验证（密码、验证码）记下的失败次数。
func (e *env) reauthFailures(username string) int {
	return e.count(`SELECT COUNT(*) FROM login_attempts WHERE user_key = ? AND outcome = 0 AND scope IN ('reauth', 'factor')`,
		e.svc.userKey(username))
}

// blocked 返回陌生设备这时登录 username（从 ip 来）会不会被拒。
func (e *env) blocked(username, ip string) *auth.Block {
	e.t.Helper()
	att := auth.Attempt{Scope: auth.ScopeLogin, UserKey: e.svc.userKey(username), IP: ip}
	if u, err := loadUserByName(e.ctx, e.conn, username); err != nil {
		e.t.Fatal(err)
	} else if u != nil {
		att.UserID = &u.ID
	}
	b, err := e.svc.Throttle.Check(e.ctx, e.conn, att)
	if err != nil {
		e.t.Fatal(err)
	}
	return b
}

// auditRow 是审计表里的一行。
type auditRow struct {
	UserID   sql.NullInt64
	Username sql.NullString
	Action   string
	Target   sql.NullString
	Detail   sql.NullString
	IP       sql.NullString
	At       int64
}

// audits 返回某个动作的全部审计行，旧的在前。
func (e *env) audits(action string) []auditRow {
	e.t.Helper()
	rows, err := e.conn.Query(`SELECT user_id, username, action, target, detail, ip, created_at
		FROM audit_log WHERE action = ? ORDER BY id`, action)
	if err != nil {
		e.t.Fatal(err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var r auditRow
		if err := rows.Scan(&r.UserID, &r.Username, &r.Action, &r.Target, &r.Detail, &r.IP, &r.At); err != nil {
			e.t.Fatal(err)
		}
		out = append(out, r)
	}
	return out
}

// lastAudit 返回某个动作最近的一行审计，没有就让测试失败。
func (e *env) lastAudit(action string) auditRow {
	e.t.Helper()
	rows := e.audits(action)
	if len(rows) == 0 {
		e.t.Fatalf("没有 %s 的审计", action)
	}
	return rows[len(rows)-1]
}

// expectAudit 检查最近一行 action 审计的操作人、对象和详情（detail 为空串表示 NULL）。
func (e *env) expectAudit(action string, actor *testUser, target, detail string) {
	e.t.Helper()
	r := e.lastAudit(action)
	if actor != nil && (r.UserID.Int64 != actor.ID || r.Username.String != actor.Username) {
		e.t.Fatalf("%s 的操作人 = %v/%v, want %d/%s", action, r.UserID, r.Username, actor.ID, actor.Username)
	}
	if r.Target.String != target || r.Target.Valid != (target != "") {
		e.t.Fatalf("%s 的对象 = %v, want %q", action, r.Target, target)
	}
	if r.Detail.String != detail || r.Detail.Valid != (detail != "") {
		e.t.Fatalf("%s 的详情 = %v, want %q", action, r.Detail, detail)
	}
	if r.At != e.clock.Now().Unix() {
		e.t.Fatalf("%s 的时间 = %d, want %d", action, r.At, e.clock.Now().Unix())
	}
}

// wantErr 断言 err 是给定状态码和代号的 *apperr.Error，返回它。
func wantErr(t *testing.T, err error, status int, code string) *apperr.Error {
	t.Helper()
	e, ok := apperr.As(err)
	if !ok {
		t.Fatalf("want %d %s, got %v", status, code, err)
	}
	if e.Status != status || e.Code != code {
		t.Fatalf("want %d %s, got %d %s（%s）", status, code, e.Status, e.Code, e.Message)
	}
	return e
}

// wantErrMsg 在 wantErr 的基础上还核对文案（包含 msg 即可）。
func wantErrMsg(t *testing.T, err error, status int, code, msg string) {
	t.Helper()
	e := wantErr(t, err, status, code)
	if !strings.Contains(e.Message, msg) {
		t.Fatalf("文案 = %q, want 包含 %q", e.Message, msg)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func ptr[T any](v T) *T { return &v }
