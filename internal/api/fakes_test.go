package api

// 网易账号管理器和拉取调度器的替身：这一层的测试不调网易。
//
//   - fakeAccounts：不调网易的方法（List、Get、Create、Update、ClearCredentials）就是真的 accounts.Manager，
//     数据在测试库里（和 h.addAccount 插的是同一张表）；要调网易的（登录、重新登录、回答验证码、导入 Cookie、
//     检查）按脚本回答，成功时把账号的状态写进库里，好让接下来的 Get 看得到。挑战照真的规则管：只在内存里、
//     5 分钟过期、只有发起人能取、回答一次就作废。
//   - fakeSyncer：记下每次被调用的参数，按脚本回答；hold 不为 nil 时一直"跑"到它被关掉或 ctx 结束。
//   - fakeNotify：真的 notify.Service，只是飞书的请求发往本机的假飞书（fakeFeishu，按设好的回答回答）。

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
	"arris/internal/netease"
	"arris/internal/notify"
	"arris/internal/pending"
	"arris/internal/qqbot"
	"arris/internal/qqchan"
	"arris/internal/qqcmd"
	"arris/internal/secret"
)

// testCaptchaID 是易盾验证码 id 的样子（32 位小写十六进制）。
const testCaptchaID = "0123456789abcdef0123456789abcdef"

// loginStep 是一次登录类操作（Login、Relogin、AnswerChallenge）的脚本：captcha 非空是要人工验证（种类），
// err 非 nil 是返回这个错误，都没有是登录成功。
type loginStep struct {
	captcha string
	err     error
}

// accountCall 是对假账号管理器的一次调用。密码、Cookie、验证码答案只记在内存里，用来核对是不是原样传到了。
type accountCall struct {
	method    string
	id        int64
	email     string
	password  string
	save      bool
	userID    int64
	challenge string
	validate  string
	cookie    string
	same      bool // SwapOptions.SameAccount
}

type fakeChallenge struct {
	accounts.Challenge
	userID int64
	email  string
	save   bool
}

type fakeAccounts struct {
	*accounts.Manager
	conn *sql.DB
	now  func() time.Time

	mu         sync.Mutex
	calls      []accountCall
	steps      []loginStep
	challenges map[string]*fakeChallenge
	seq        int
	cookieErr  error // ImportCookie 返回的错误
	// unverified：网易身份核对不了（同真的账号管理器对已有作品、身份没记下、原来的会话又核对不了的账号）：
	// LoginWith、ImportCookieWith 不带 SameAccount 时回答 409 netease_identity_unverified，什么都不改。
	unverified bool
	checkState string // Check 之后账号的状态；空串 = ok
	checkError string // Check 之后的 last_error
}

func newFakeAccounts(t *testing.T, conn *sql.DB, box *secret.Box, now func() time.Time) *fakeAccounts {
	t.Helper()
	m := accounts.New(conn, box, nil) // 只用不调网易的方法，Client 用不着
	m.Now = now
	return &fakeAccounts{Manager: m, conn: conn, now: now, challenges: map[string]*fakeChallenge{}}
}

// script 排好接下来几次登录类操作的结果。
func (f *fakeAccounts) script(steps ...loginStep) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.steps = append(f.steps, steps...)
}

func (f *fakeAccounts) takeCalls() []accountCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func (f *fakeAccounts) record(c accountCall) loginStep {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls = append(f.calls, c)
	if len(f.steps) == 0 {
		return loginStep{}
	}
	step := f.steps[0]
	f.steps = f.steps[1:]
	return step
}

func (f *fakeAccounts) park(c *fakeChallenge, kind string) *accounts.Challenge {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.seq++
	id := fmt.Sprintf("CHALLENGE%04d", f.seq)
	for k, old := range f.challenges { // 每人同时只有一个
		if old.userID == c.userID {
			delete(f.challenges, k)
		}
	}
	c.ID, c.Kind, c.CaptchaID, c.ExpiresAt = id, kind, testCaptchaID, f.now().Add(5*time.Minute).Unix()
	f.challenges[id] = c
	out := c.Challenge
	return &out
}

func (f *fakeAccounts) find(id string, userID int64) *fakeChallenge {
	c, ok := f.challenges[id]
	if !ok || c.userID != userID || f.now().Unix() >= c.ExpiresAt {
		return nil
	}
	return c
}

func challengeExpired() error {
	return apperr.New(http.StatusNotFound, "netease_challenge_expired", "安全验证已过期")
}

// loggedIn 把登录成功写进库：origin 是 login 时连邮箱、是否保存密码一起。
func (f *fakeAccounts) loggedIn(id int64, origin, email string, save bool) error {
	now := f.now().Unix()
	if origin == accounts.ChallengeLogin {
		_, err := f.conn.Exec(`UPDATE netease_accounts SET email = ?, password_enc = CASE WHEN ? THEN 'sealed' END,
			cookies_enc = 'sealed', session_state = 'ok', last_login_at = ?, last_ok_at = ?, last_error = NULL, last_error_at = NULL
			WHERE id = ?`, email, save, now, now, id)
		return err
	}
	_, err := f.conn.Exec(`UPDATE netease_accounts SET cookies_enc = 'sealed', session_state = 'ok', last_login_at = ?,
		last_ok_at = ?, last_error = NULL, last_error_at = NULL WHERE id = ?`, now, now, id)
	return err
}

// identityUnverified 是真的账号管理器的 errIdentityUnverified（没有导出）的样子。
func identityUnverified() error {
	return apperr.New(http.StatusConflict, "netease_identity_unverified", "这个账号已有作品，未记录网易身份，原来的会话无法核对网易身份，未保存")
}

func (f *fakeAccounts) LoginWith(ctx context.Context, id int64, email, password string, save bool, userID int64,
	opts accounts.SwapOptions) (*accounts.Challenge, error) {
	step := f.record(accountCall{method: "Login", id: id, email: email, password: password, save: save, userID: userID, same: opts.SameAccount})
	if _, err := f.Get(ctx, id); err != nil {
		return nil, err
	}
	f.mu.Lock()
	unverified := f.unverified
	f.mu.Unlock()
	if unverified && !opts.SameAccount {
		return nil, identityUnverified()
	}
	switch {
	case step.err != nil:
		return nil, step.err
	case step.captcha != "":
		return f.park(&fakeChallenge{Challenge: accounts.Challenge{AccountID: id, Origin: accounts.ChallengeLogin},
			userID: userID, email: email, save: save}, step.captcha), nil
	}
	return nil, f.loggedIn(id, accounts.ChallengeLogin, email, save)
}

func (f *fakeAccounts) Relogin(ctx context.Context, id, userID int64) (*accounts.Challenge, error) {
	step := f.record(accountCall{method: "Relogin", id: id, userID: userID})
	a, err := f.Get(ctx, id)
	if err != nil {
		return nil, err
	}
	if !a.HasPassword {
		return nil, apperr.BadRequest("netease_no_password", "这个账号没有保存密码，请用邮箱和密码登录")
	}
	switch {
	case step.err != nil:
		return nil, step.err
	case step.captcha != "":
		return f.park(&fakeChallenge{Challenge: accounts.Challenge{AccountID: id, Origin: accounts.ChallengeRelogin}, userID: userID},
			step.captcha), nil
	}
	return nil, f.loggedIn(id, accounts.ChallengeRelogin, "", false)
}

func (f *fakeAccounts) AnswerChallenge(_ context.Context, challengeID, validate string, userID int64) (*accounts.Challenge, error) {
	step := f.record(accountCall{method: "AnswerChallenge", challenge: challengeID, validate: validate, userID: userID})
	f.mu.Lock()
	c := f.find(challengeID, userID)
	if c != nil {
		delete(f.challenges, challengeID) // 回答一次就作废
	}
	f.mu.Unlock()
	if c == nil {
		return nil, challengeExpired()
	}
	switch {
	case step.err != nil:
		return nil, step.err
	case step.captcha != "":
		next := *c
		return f.park(&next, step.captcha), nil
	}
	return nil, f.loggedIn(c.AccountID, c.Origin, c.email, c.save)
}

func (f *fakeAccounts) LookupChallenge(challengeID string, userID int64) (*accounts.Challenge, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.find(challengeID, userID)
	if c == nil {
		return nil, false
	}
	out := c.Challenge
	return &out, true
}

func (f *fakeAccounts) ImportCookieWith(ctx context.Context, id int64, raw string, opts accounts.SwapOptions) (*accounts.Account, error) {
	f.record(accountCall{method: "ImportCookie", id: id, cookie: raw, same: opts.SameAccount})
	if _, err := f.Get(ctx, id); err != nil {
		return nil, err
	}
	f.mu.Lock()
	cookieErr, unverified := f.cookieErr, f.unverified
	f.mu.Unlock()
	if cookieErr != nil {
		return nil, cookieErr
	}
	if unverified && !opts.SameAccount {
		return nil, identityUnverified()
	}
	now := f.now().Unix()
	if _, err := f.conn.Exec(`UPDATE netease_accounts SET cookies_enc = 'sealed', session_state = 'ok', nickname = '开发者',
		last_login_at = ?, last_ok_at = ?, last_error = NULL, last_error_at = NULL WHERE id = ?`, now, now, id); err != nil {
		return nil, err
	}
	return f.Get(ctx, id)
}

func (f *fakeAccounts) Check(ctx context.Context, id int64) (*accounts.Account, error) {
	f.record(accountCall{method: "Check", id: id})
	if _, err := f.Get(ctx, id); err != nil {
		return nil, err
	}
	f.mu.Lock()
	state, message := f.checkState, f.checkError
	f.mu.Unlock()
	now := f.now().Unix()
	var err error
	if state == "" || state == accounts.StateOK {
		_, err = f.conn.Exec(`UPDATE netease_accounts SET session_state = 'ok', last_ok_at = ?, last_error = NULL, last_error_at = NULL
			WHERE id = ?`, now, id)
	} else {
		_, err = f.conn.Exec(`UPDATE netease_accounts SET session_state = ?, last_error = ?, last_error_at = ? WHERE id = ?`,
			state, message, now, id)
	}
	if err != nil {
		return nil, err
	}
	return f.Get(ctx, id)
}

// realLoginFailure 造一个网易拒绝登录时账号管理器真正返回的错误（*accounts.LoginFailedError 没有导出的构造函数）：
// 让一个真的账号管理器去登录一个只会回答 {"ret": ret} 的本地假登录服务。只为拿到这个错误值，不是在测登录流程。
func realLoginFailure(t *testing.T, ret int) error {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"ret": "%d"}`, ret)
	}))
	defer srv.Close()
	box, err := secret.New("api-test-login-failure-key-0123")
	if err != nil {
		t.Fatal(err)
	}
	m := accounts.New(dbtest.New(t), box, &netease.Client{HTTP: srv.Client(), URSBase: srv.URL, APIBase: srv.URL})
	m.MinInterval = 0
	a, err := m.Create(context.Background(), "造错误用", 0)
	if err != nil {
		t.Fatal(err)
	}
	_, err = m.Login(context.Background(), a.ID, "probe@example.invalid", "not-a-real-password", false, 1)
	var lf *accounts.LoginFailedError
	if !errors.As(err, &lf) || lf.Ret != ret {
		t.Fatalf("没造出网易拒绝登录的错误：%T %v", err, err)
	}
	return err
}

// fakeFeishu 是本机的假飞书群机器人：记下收到的每个请求（路径、请求体），按设好的状态码和回复回答。
type fakeFeishu struct {
	srv    *httptest.Server
	mu     sync.Mutex
	paths  []string
	bodies []string
	status int
	reply  string
}

func newFakeFeishu(t *testing.T) *fakeFeishu {
	t.Helper()
	f := &fakeFeishu{status: http.StatusOK, reply: `{"code":0,"msg":"success","data":{}}`}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		f.bodies = append(f.bodies, string(raw))
		status, reply := f.status, f.reply
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, reply)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// answer 设好之后的回答。
func (f *fakeFeishu) answer(status int, reply string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.status, f.reply = status, reply
}

// received 返回收到的请求体（旧的在前）和路径。
func (f *fakeFeishu) received() (bodies, paths []string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.bodies...), append([]string(nil), f.paths...)
}

// fakeNotify 是通知的替身：真的 notify.Service（数据在测试库里、用同一个时钟、接着审计回调），飞书的请求都发往本机的
// 假飞书（feishu），不往外发；另外记下每次测试渠道是谁发起的。
type fakeNotify struct {
	*notify.Service
	feishu *fakeFeishu

	mu    sync.Mutex
	tests []notifyTestCall
	// faults 不为 nil 时代替真的 Faults（真的要后台处理连续 panic 才有，测试里造不出来）。
	faults []notify.Fault
}

// Faults 同 notify.Service.Faults；设了 faults 时返回它。
func (f *fakeNotify) Faults() []notify.Fault {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.faults != nil {
		return append([]notify.Fault(nil), f.faults...)
	}
	return f.Service.Faults()
}

func (f *fakeNotify) setFaults(list []notify.Fault) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.faults = list
}

type notifyTestCall struct {
	channelID int64
	sender    string
}

func newFakeNotify(t *testing.T, conn *sql.DB, box *secret.Box, now func() time.Time, d Deps) *fakeNotify {
	t.Helper()
	feishu := newFakeFeishu(t)
	svc := notify.New(conn, box, &pending.Finder{Netease: d.Accounts, Catalog: d.Catalog, Flow: d.Flow, Ledger: d.Ledger})
	svc.Now = now
	svc.Audit = AuditHook(now)
	svc.PublicOrigin = d.Config.PublicOrigin
	svc.FeishuTestBase = feishu.srv.URL
	svc.SendGap = -1
	return &fakeNotify{Service: svc, feishu: feishu}
}

func (f *fakeNotify) TestChannel(ctx context.Context, id int64, sender string) (notify.TestResult, error) {
	f.mu.Lock()
	f.tests = append(f.tests, notifyTestCall{channelID: id, sender: sender})
	f.mu.Unlock()
	return f.Service.TestChannel(ctx, id, sender)
}

func (f *fakeNotify) takeTests() []notifyTestCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.tests
	f.tests = nil
	return out
}

// fakeQQRuntime 是 QQ 机器人运行时的替身：真的 qqchan.Runtime，只是不启动（不连长连接；配置、状态、群确认码、主动发送的
// 重试照常读写库；保存配置之后的重连什么都不做），客户端指向本机一个连不上的地址（万一被启动也不会往腾讯发请求）。
// problems 不为 nil 时代替真的 Problems（真的要长连接进终态、断线才有）；reloads 数手动重连的次数；live 不为空时代替 Status 里
// 长连接的状态（库里记着终态时照真的给 terminal）。panelSync 不为 nil 时代替真的 SyncPanel（真的要运行时在跑），panel 不为 nil 时
// 代替 Status 里的指令面板；panelActors 记下 SyncPanel 收到的操作人。
type fakeQQRuntime struct {
	*qqchan.Runtime
	mu          sync.Mutex
	problems    []qqchan.Problem
	reloads     int
	live        qqbot.State
	panel       *qqchan.PanelStatus
	panelSync   func() error
	panelActors []qqchan.Actor
}

func (f *fakeQQRuntime) setLive(s qqbot.State) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.live = s
}

func (f *fakeQQRuntime) Status(ctx context.Context) (*qqchan.Status, error) {
	st, err := f.Runtime.Status(ctx)
	f.mu.Lock()
	live, panel := f.live, f.panel
	f.mu.Unlock()
	if err == nil && live != "" && st.State != qqbot.StateTerminal {
		st.State, st.Enabled = live, true
	}
	if err == nil && panel != nil {
		st.Panel = *panel
	}
	return st, err
}

func (f *fakeQQRuntime) setPanel(p *qqchan.PanelStatus, hook func() error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.panel, f.panelSync = p, hook
}

func (f *fakeQQRuntime) SyncPanel(ctx context.Context, actor qqchan.Actor) error {
	f.mu.Lock()
	f.panelActors = append(f.panelActors, actor)
	hook := f.panelSync
	f.mu.Unlock()
	if hook != nil {
		return hook()
	}
	return f.Runtime.SyncPanel(ctx, actor)
}

func newFakeQQRuntime(conn *sql.DB, box *secret.Box, now func() time.Time, notes *notify.Service, d Deps) *fakeQQRuntime {
	cmds := qqcmd.New(qqcmd.Deps{DB: conn, Box: box, Catalog: d.Catalog, Flow: d.Flow, Ledger: d.Ledger, Netease: d.Accounts, Now: now})
	rt := qqchan.New(qqchan.Deps{DB: conn, Box: box, Notify: notes, Commands: cmds, Now: now,
		NewClient: func(appID, secret string) *qqbot.Client {
			c := qqbot.New(appID, secret)
			c.APIBase, c.TokenURL = "http://127.0.0.1:1", "http://127.0.0.1:1/app/getAppAccessToken"
			return c
		}})
	return &fakeQQRuntime{Runtime: rt}
}

func (f *fakeQQRuntime) Problems() []qqchan.Problem {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.problems != nil {
		return append([]qqchan.Problem(nil), f.problems...)
	}
	return f.Runtime.Problems()
}

func (f *fakeQQRuntime) setProblems(list []qqchan.Problem) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.problems = list
}

func (f *fakeQQRuntime) Reload(ctx context.Context) error {
	f.mu.Lock()
	f.reloads++
	f.mu.Unlock()
	return f.Runtime.Reload(ctx)
}

// syncCall 是对假调度器 SyncNow 的一次调用。
type syncCall struct {
	filter   flow.Filter
	from, to bjtime.Day
	by       *int64
	job      string // ctx 里的后台任务编号（flow.JobOf）
	vanished bool   // SyncVanished（补拉已经消失的）
}

type fakeSyncer struct {
	mu         sync.Mutex
	calls      []syncCall
	refreshes  []int64      // RefreshListings 的账号
	refreshBy  []*int64     // 和它的发起人
	refreshJob []string     // 和 ctx 里的后台任务编号
	summary    flow.Summary // SyncNow 返回的
	err        error        // SyncNow 返回的错误
	refresh    catalog.MirrorResult
	refreshErr error
	hold       chan struct{} // 非 nil：调用一直"跑"到它被关掉或 ctx 结束
	started    chan string   // 非 nil：每次调用开始时送一句（"sync" / "listings"）
	panicWith  any           // 非 nil：SyncNow panic，值就是它（模拟调度器里出了程序错误）
}

func (f *fakeSyncer) wait(ctx context.Context, what string) bool {
	f.mu.Lock()
	hold, started := f.hold, f.started
	f.mu.Unlock()
	if started != nil {
		started <- what
	}
	if hold == nil {
		return true
	}
	select {
	case <-hold:
		return true
	case <-ctx.Done():
		return false
	}
}

func (f *fakeSyncer) SyncNow(ctx context.Context, filter flow.Filter, from, to bjtime.Day, by *int64) (flow.Summary, error) {
	return f.pull(ctx, syncCall{filter: filter, from: from, to: to, by: by, job: flow.JobOf(ctx)})
}

func (f *fakeSyncer) SyncVanished(ctx context.Context, filter flow.Filter, from, to bjtime.Day, by *int64) (flow.Summary, error) {
	return f.pull(ctx, syncCall{filter: filter, from: from, to: to, by: by, job: flow.JobOf(ctx), vanished: true})
}

func (f *fakeSyncer) pull(ctx context.Context, c syncCall) (flow.Summary, error) {
	f.mu.Lock()
	f.calls = append(f.calls, c)
	p := f.panicWith
	f.mu.Unlock()
	if p != nil {
		panic(p)
	}
	if !f.wait(ctx, "sync") {
		// 同真的调度器：被取消时这一批以"已中止"收尾，手上那个不算失败，剩下的不拉。
		return flow.Summary{RunIDs: []int64{1}, Total: 1, Errors: []string{"已中止"}, Aborted: true}, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.summary, f.err
}

func (f *fakeSyncer) RefreshListings(ctx context.Context, accountID int64, by *int64) (catalog.MirrorResult, error) {
	f.mu.Lock()
	f.refreshes = append(f.refreshes, accountID)
	f.refreshBy = append(f.refreshBy, by)
	f.refreshJob = append(f.refreshJob, flow.JobOf(ctx))
	f.mu.Unlock()
	if !f.wait(ctx, "listings") {
		return catalog.MirrorResult{}, ctx.Err()
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.refresh, f.refreshErr
}

func (f *fakeSyncer) takeCalls() []syncCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

func (f *fakeSyncer) set(fn func(f *fakeSyncer)) {
	f.mu.Lock()
	defer f.mu.Unlock()
	fn(f)
}
