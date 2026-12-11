package api

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/apperr"
	"arris/internal/catalog"
	"arris/internal/netease"
)

// 测试用的网易凭据。都是编造的；它们绝不能出现在响应、审计和日志里（见 TestNeteaseSecretsNeverLeak）。
const (
	neteaseEmail    = "plum.orbit@example.net"
	neteaseMasked   = "pl***@example.net"
	neteasePassword = "nt-pass-Quartz-7781"
	neteaseCookie   = "NTES_SESS=cookie-Velvet-4407-secret"
	neteaseValidate = "validate-Maple-5513-token"
)

func neteasePath(id int64, rest ...string) string {
	return "/api/netease/accounts/" + itoa(id) + strings.Join(rest, "")
}

// newNeteaseAccount 通过接口新建一个没有凭据的账号。
func (e *adminEnv) newNeteaseAccount(label string) int64 {
	e.t.Helper()
	var a neteaseAccountView
	e.c.post("/api/netease/accounts", map[string]any{"label": label}).wantStatus(http.StatusOK).decode(&a)
	return a.ID
}

func loginBody(save bool) map[string]any {
	return map[string]any{"email": neteaseEmail, "password": neteasePassword, "save_password": save}
}

func decodeLogin(t *testing.T, r *response) neteaseLoginView {
	t.Helper()
	var v neteaseLoginView
	r.wantStatus(http.StatusOK).decode(&v)
	return v
}

func TestNeteaseAccountsListCreateUpdate(t *testing.T) {
	e := newAdminEnv(t)
	if r := e.c.get("/api/netease/accounts").wantStatus(http.StatusOK); string(r.body) != "[]\n" {
		t.Fatalf("没有账号时是空数组：%s", r.body)
	}

	// 新建：名称去掉首尾空白；还没有凭据。
	r := e.c.post("/api/netease/accounts", map[string]any{"label": " 账号 1 ", "sort_order": 2}).wantStatus(http.StatusOK)
	wantKeys(t, "网易账号", r.body, "id", "label", "email_masked", "has_password", "session_state", "nickname", "last_login_at",
		"last_ok_at", "last_error", "last_error_code", "last_error_at", "is_active", "sort_order", "identity_blocked", "component_count",
		"uncertain_creates_open")
	var a neteaseAccountView
	r.decode(&a)
	if a.Label != "账号 1" || a.SessionState != "none" || !a.IsActive || a.SortOrder != 2 || a.HasPassword || a.EmailMasked != "" ||
		a.LastLoginAt != nil || a.ComponentCount != 0 {
		t.Fatalf("新建的账号：%+v", a)
	}
	e.wantAudit(e.admin, "settings.netease_account_created", "账号 1", fmt.Sprintf(`{"account_id":%d,"sort_order":2}`, a.ID))
	second := e.newNeteaseAccount("账号 2")

	// 修改：只改带了的字段；审计的对象是改名前的名字，详情是带了的字段的新值。
	var u neteaseAccountView
	e.c.patch(neteasePath(a.ID), map[string]any{"label": "主账号", "is_active": false}).wantStatus(http.StatusOK).decode(&u)
	if u.Label != "主账号" || u.IsActive || u.SortOrder != 2 {
		t.Fatalf("改名并停用：%+v", u)
	}
	e.wantAudit(e.admin, "settings.netease_account_updated", "账号 1",
		fmt.Sprintf(`{"account_id":%d,"is_active":false,"label":"主账号"}`, a.ID))
	e.c.patch(neteasePath(a.ID), map[string]any{"sort_order": 0, "label": nil}).wantStatus(http.StatusOK).decode(&u)
	if u.Label != "主账号" || u.SortOrder != 0 || u.IsActive {
		t.Fatalf("只改排序：%+v", u)
	}
	e.wantAudit(e.admin, "settings.netease_account_updated", "主账号", fmt.Sprintf(`{"account_id":%d,"sort_order":0}`, a.ID))

	// 列表按排序号、id，含停用的。
	var list []neteaseAccountView
	e.c.get("/api/netease/accounts").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 2 || list[0].ID != a.ID || list[1].ID != second || list[0].IsActive {
		t.Fatalf("列表：%+v", list)
	}

	// 账号管理器的规则原样返回；HTTP 层只管类型。失败的不记审计。
	rows := e.auditCount("settings.netease_account_created") + e.auditCount("settings.netease_account_updated")
	for _, tc := range []struct {
		method, path string
		body         any
		status       int
		code, detail string
	}{
		{"POST", "/api/netease/accounts", map[string]any{"label": "账号 2"}, 400, "label_exists", "账号名称已存在"},
		{"POST", "/api/netease/accounts", map[string]any{"label": "  "}, 400, "bad_label", ""},
		{"POST", "/api/netease/accounts", map[string]any{"label": strings.Repeat("长", 33)}, 400, "bad_label", ""},
		{"POST", "/api/netease/accounts", map[string]any{}, 400, "invalid_input", "请求参数不正确：名称（body.label）"},
		{"POST", "/api/netease/accounts", map[string]any{"label": "x", "email": "a@b.c"}, 400, "invalid_input", ""},
		{"PATCH", neteasePath(a.ID), map[string]any{"label": "账号 2"}, 400, "label_exists", ""},
		{"PATCH", neteasePath(999), map[string]any{"label": "x"}, 404, "not_found", "网易账号不存在"},
		{"PATCH", neteasePath(a.ID), map[string]any{"is_active": "no"}, 400, "invalid_input", ""},
		{"PATCH", "/api/netease/accounts/abc", map[string]any{"label": "x"}, 400, "invalid_input", ""},
	} {
		r := e.c.do(tc.method, tc.path, tc.body)
		if got := r.wantError(tc.status, tc.code); tc.detail != "" && got.Detail != tc.detail {
			t.Fatalf("%s %s %v：%s", tc.method, tc.path, tc.body, got.Detail)
		}
	}
	if n := e.auditCount("settings.netease_account_created") + e.auditCount("settings.netease_account_updated"); n != rows {
		t.Fatalf("失败的操作不该留下审计：%d → %d", rows, n)
	}
	// 没有删除（账号下挂着组件和历史流水，只能停用）。
	e.c.delete(neteasePath(a.ID)).wantError(http.StatusMethodNotAllowed, "method_not_allowed")
}

// 邮箱密码登录的两种结果、回答验证码的两种结果，以及每一步的审计。
func TestNeteaseLoginAndChallenges(t *testing.T) {
	e := newAdminEnv(t)
	id := e.newNeteaseAccount("账号 1")

	// 一次就登录好了：返回账号的最新状态（脱敏邮箱、保存了密码）。
	r := e.c.post(neteasePath(id, "/login"), loginBody(true))
	wantKeys(t, "登录好了", r.body, "result", "account")
	v := decodeLogin(t, r)
	if v.Result != "logged_in" || v.Challenge != nil || v.Account == nil || v.Account.ID != id || v.Account.EmailMasked != neteaseMasked ||
		!v.Account.HasPassword || v.Account.SessionState != "ok" {
		t.Fatalf("登录好了：%s", r.body)
	}
	calls := e.accts.takeCalls()
	if len(calls) != 1 || calls[0] != (accountCall{method: "Login", id: id, email: neteaseEmail, password: neteasePassword, save: true,
		userID: e.admin.ID}) {
		t.Fatalf("应原样交给账号管理器，挑战绑定在操作人身上：%+v", calls)
	}
	e.wantAudit(e.admin, "settings.netease_account_saved", "账号 1",
		fmt.Sprintf(`{"account_id":%d,"email":"%s","save_password":true}`, id, neteaseMasked))

	// 网易要人工验证：返回挑战，不记审计（登录还没完成）。
	e.accts.script(loginStep{captcha: "slide"})
	r = e.c.post(neteasePath(id, "/login"), loginBody(false))
	wantKeys(t, "要验证码", r.body, "result", "challenge")
	v = decodeLogin(t, r)
	if v.Result != "captcha_required" || v.Account != nil || v.Challenge == nil || v.Challenge.Kind != "slide" ||
		v.Challenge.CaptchaID != testCaptchaID || v.Challenge.ExpiresAt != e.clock.Now().Add(5*time.Minute).Unix() || v.Challenge.ID == "" ||
		v.Challenge.ExpiresIn != 300 {
		t.Fatalf("要验证码：%s", r.body)
	}
	var raw map[string]json.RawMessage
	r.decode(&raw)
	wantKeys(t, "挑战", raw["challenge"], "id", "kind", "captcha_id", "expires_at", "expires_in")
	if n := e.auditCount("settings.netease_account_saved"); n != 1 {
		t.Fatalf("要验证码时不记审计：%d", n)
	}
	first := v.Challenge.ID

	// 回答后还要再过一道：新的挑战，旧的作废。
	e.accts.script(loginStep{captcha: "click"})
	r = e.c.post("/api/netease/challenges/"+first, map[string]any{"validate": neteaseValidate})
	v = decodeLogin(t, r)
	if v.Result != "captcha_required" || v.Challenge.Kind != "click" || v.Challenge.ID == first {
		t.Fatalf("再过一道：%s", r.body)
	}
	e.c.post("/api/netease/challenges/"+first, map[string]any{"validate": neteaseValidate}).
		wantError(http.StatusNotFound, "netease_challenge_expired")

	// 回答后登录好了：按挑战是由邮箱密码登录发起的，记 netease_account_saved，带上验证码的种类。
	r = e.c.post("/api/netease/challenges/"+v.Challenge.ID, map[string]any{"validate": neteaseValidate})
	v = decodeLogin(t, r)
	if v.Result != "logged_in" || v.Account.HasPassword || v.Account.EmailMasked != neteaseMasked {
		t.Fatalf("回答后登录好了（没保存密码）：%s", r.body)
	}
	e.wantAudit(e.admin, "settings.netease_account_saved", "账号 1",
		fmt.Sprintf(`{"account_id":%d,"captcha":"click","email":"%s","save_password":false}`, id, neteaseMasked))
	for _, c := range e.accts.takeCalls() {
		if c.method == "AnswerChallenge" && (c.validate != neteaseValidate || c.userID != e.admin.ID) {
			t.Fatalf("验证码答案应原样交给账号管理器：%+v", c)
		}
	}

	// 网易拒绝：400 netease_login_failed（网易的说明），审计带网易的代号。
	e.accts.script(loginStep{err: realLoginFailure(t, 413)})
	if got := e.c.post(neteasePath(id, "/login"), loginBody(true)).wantError(http.StatusBadRequest, "netease_login_failed"); got.Detail != "网易账号或密码错误" {
		t.Fatalf("文案：%s", got.Detail)
	}
	e.wantAudit(e.admin, "settings.netease_account_rejected", "账号 1",
		fmt.Sprintf(`{"account_id":%d,"error":"网易账号或密码错误","ret":413}`, id))

	// 回答验证码后被拒绝：同样记 netease_account_rejected。
	e.accts.script(loginStep{captcha: "smart"}, loginStep{err: realLoginFailure(t, 412)})
	v = decodeLogin(t, e.c.post(neteasePath(id, "/login"), loginBody(true)))
	e.c.post("/api/netease/challenges/"+v.Challenge.ID, map[string]any{"validate": neteaseValidate}).
		wantError(http.StatusBadRequest, "netease_login_failed")
	e.wantAudit(e.admin, "settings.netease_account_rejected", "账号 1",
		fmt.Sprintf(`{"account_id":%d,"captcha":"smart","error":"登录失败次数过多","ret":412}`, id))

	// 参数不对的不记审计。
	before := e.auditCount("settings.netease_account_rejected") + e.auditCount("settings.netease_account_saved")
	for _, tc := range []struct {
		path   string
		body   any
		status int
		code   string
	}{
		{neteasePath(id, "/login"), map[string]any{"email": neteaseEmail}, 400, "invalid_input"},
		{neteasePath(id, "/login"), map[string]any{"email": neteaseEmail, "password": neteasePassword, "save_password": "yes"}, 400, "invalid_input"},
		{neteasePath(999, "/login"), loginBody(true), 404, "not_found"},
		{"/api/netease/challenges/x", map[string]any{"validate": ""}, 400, "invalid_input"},
		{"/api/netease/challenges/x", map[string]any{}, 400, "invalid_input"},
	} {
		e.c.post(tc.path, tc.body).wantError(tc.status, tc.code)
	}
	if n := e.auditCount("settings.netease_account_rejected") + e.auditCount("settings.netease_account_saved"); n != before {
		t.Fatalf("参数不对不该留下审计：%d → %d", before, n)
	}
}

// 用保存的密码重新登录：两种结果、回答验证码、被拒绝、没保存密码。
func TestNeteaseRelogin(t *testing.T) {
	e := newAdminEnv(t)
	id := e.newNeteaseAccount("账号 1")
	// 没保存密码：账号管理器的 400 netease_no_password（单独的代号，不是网易拒绝），不记审计（没去找网易）。
	if got := e.c.post(neteasePath(id, "/relogin"), nil).wantError(http.StatusBadRequest, "netease_no_password"); got.Detail != "这个账号没有保存密码，请用邮箱和密码登录" {
		t.Fatalf("文案：%s", got.Detail)
	}
	if n := e.auditCount("settings.netease_login_failed"); n != 0 {
		t.Fatalf("没去找网易就不记：%d", n)
	}
	decodeLogin(t, e.c.post(neteasePath(id, "/login"), loginBody(true)))
	e.accts.takeCalls()

	v := decodeLogin(t, e.c.post(neteasePath(id, "/relogin"), nil))
	if v.Result != "logged_in" || v.Account.SessionState != "ok" {
		t.Fatalf("重新登录：%+v", v)
	}
	if calls := e.accts.takeCalls(); len(calls) != 1 || calls[0] != (accountCall{method: "Relogin", id: id, userID: e.admin.ID}) {
		t.Fatalf("%+v", calls)
	}
	e.wantAudit(e.admin, "settings.netease_login", "账号 1", fmt.Sprintf(`{"account_id":%d}`, id))

	// 要验证码 → 回答 → 登录好了：按挑战是由重新登录发起的，记 netease_login。
	e.accts.script(loginStep{captcha: "smart"})
	v = decodeLogin(t, e.c.post(neteasePath(id, "/relogin"), nil))
	if v.Result != "captcha_required" || v.Challenge.Kind != "smart" {
		t.Fatalf("%+v", v)
	}
	v = decodeLogin(t, e.c.post("/api/netease/challenges/"+v.Challenge.ID, map[string]any{"validate": neteaseValidate}))
	if v.Result != "logged_in" {
		t.Fatalf("%+v", v)
	}
	e.wantAudit(e.admin, "settings.netease_login", "账号 1", fmt.Sprintf(`{"account_id":%d,"captcha":"smart"}`, id))
	if n := e.auditCount("settings.netease_account_saved"); n != 1 {
		t.Fatalf("重新登录不记成保存账号：%d", n)
	}

	// 被网易拒绝：netease_login_failed，带网易的代号。
	e.accts.script(loginStep{err: realLoginFailure(t, 413)})
	e.c.post(neteasePath(id, "/relogin"), nil).wantError(http.StatusBadRequest, "netease_login_failed")
	e.wantAudit(e.admin, "settings.netease_login_failed", "账号 1", fmt.Sprintf(`{"account_id":%d,"error":"网易账号或密码错误","ret":413}`, id))
	e.accts.script(loginStep{captcha: "slide"}, loginStep{err: realLoginFailure(t, 413)})
	v = decodeLogin(t, e.c.post(neteasePath(id, "/relogin"), nil))
	e.c.post("/api/netease/challenges/"+v.Challenge.ID, map[string]any{"validate": neteaseValidate}).
		wantError(http.StatusBadRequest, "netease_login_failed")
	e.wantAudit(e.admin, "settings.netease_login_failed", "账号 1",
		fmt.Sprintf(`{"account_id":%d,"captcha":"slide","error":"网易账号或密码错误","ret":413}`, id))

	// 账号管理器的别的错误（等验证期间凭据被改了）原样返回，不记审计。
	e.accts.script(loginStep{err: apperr.New(http.StatusConflict, "netease_credentials_changed", "等待验证期间，这个账号的登录信息被修改或清除了，请重新登录")})
	before := e.auditCount("settings.netease_login_failed")
	e.c.post(neteasePath(id, "/relogin"), nil).wantError(http.StatusConflict, "netease_credentials_changed")
	if n := e.auditCount("settings.netease_login_failed"); n != before {
		t.Fatalf("不是网易拒绝的不记：%d → %d", before, n)
	}
	e.c.post(neteasePath(999, "/relogin"), nil).wantError(http.StatusNotFound, "not_found")
}

// 挑战只有发起它的人能回答、能取验证码页；别人的、不存在的、过期的，回答一模一样。
func TestNeteaseChallengeBelongsToItsInitiator(t *testing.T) {
	e := newAdminEnv(t)
	id := e.newNeteaseAccount("账号 1")
	e.accts.script(loginStep{captcha: "slide"})
	ch := decodeLogin(t, e.c.post(neteasePath(id, "/login"), loginBody(true))).Challenge
	frame := "/api/netease/challenges/" + ch.ID + "/frame"
	answer := "/api/netease/challenges/" + ch.ID

	other := e.loggedIn(e.makeUser("other-admin", userOpts{roles: []string{"admin"}, totp: true}))
	same := func(a, b *response) {
		t.Helper()
		if a.status != b.status || string(a.body) != string(b.body) || !sameHeaders(a.header, b.header) {
			t.Fatalf("回答不一样：\n%d %v %s\n%d %v %s", a.status, a.header, a.body, b.status, b.header, b.body)
		}
	}
	missingAnswer := other.post("/api/netease/challenges/NO-SUCH-CHALLENGE", map[string]any{"validate": neteaseValidate})
	missingAnswer.wantError(http.StatusNotFound, "netease_challenge_expired")
	// 验证码页：不在了的挑战是 404 和一页很小的"验证已过期"，用 postMessage 告诉父页面 expired。
	missingFrame := other.get("/api/netease/challenges/NO-SUCH-CHALLENGE/frame").wantStatus(http.StatusNotFound)
	expiredPage, expiredCSP := netease.CaptchaExpiredFrame()
	if string(missingFrame.body) != string(expiredPage) {
		t.Fatalf("过期页：%s", missingFrame.body)
	}
	wantHeader(t, missingFrame, "Content-Security-Policy", expiredCSP)
	wantHeader(t, missingFrame, "X-Frame-Options", "SAMEORIGIN")
	wantHeader(t, missingFrame, "Cache-Control", "no-store")
	wantHeader(t, missingFrame, "Content-Type", "text/html; charset=utf-8")
	wantHeader(t, missingFrame, "X-Content-Type-Options", "nosniff")
	same(other.post(answer, map[string]any{"validate": neteaseValidate}), missingAnswer)
	same(other.get(frame), missingFrame)
	// 别人的尝试没有让它作废：发起人照样能取验证码页。
	e.c.get(frame).wantStatus(http.StatusOK)
	for _, c := range e.accts.takeCalls() {
		if c.method == "AnswerChallenge" {
			t.Fatalf("别人的挑战不该交给账号管理器去回答：%+v", c)
		}
	}

	// 过期以后对发起人也一样。
	e.clock.Advance(5 * time.Minute)
	same(e.c.get(frame), missingFrame)
	same(e.c.post(answer, map[string]any{"validate": neteaseValidate}), missingAnswer)
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action LIKE 'settings.netease_%' AND action != 'settings.netease_account_created'`); n != 0 {
		t.Fatalf("没完成的登录不记审计：%d", n)
	}
}

// 验证码页：账号管理器给的挑战 → netease.CaptchaFrame 的页面，用它的内容安全策略替换全站默认的，允许同源嵌入，不缓存。
func TestNeteaseCaptchaFramePage(t *testing.T) {
	e := newAdminEnv(t)
	id := e.newNeteaseAccount("账号 1")
	e.accts.script(loginStep{captcha: "smart"})
	ch := decodeLogin(t, e.c.post(neteasePath(id, "/login"), loginBody(true))).Challenge

	r := e.c.get("/api/netease/challenges/" + ch.ID + "/frame").wantStatus(http.StatusOK)
	page, csp, err := netease.CaptchaFrame("smart", testCaptchaID)
	if err != nil {
		t.Fatal(err)
	}
	if string(r.body) != string(page) {
		t.Fatalf("页面：%s", r.body)
	}
	wantHeader(t, r, "Content-Security-Policy", csp)
	wantHeader(t, r, "X-Frame-Options", "SAMEORIGIN")
	wantHeader(t, r, "Cache-Control", "no-store")
	wantHeader(t, r, "Content-Type", "text/html; charset=utf-8")
	wantHeader(t, r, "X-Content-Type-Options", "nosniff") // 其余安全头照常
	wantHeader(t, r, "X-Robots-Tag", "noindex, nofollow")
	if !strings.Contains(csp, "frame-ancestors 'self'") || !strings.Contains(csp, "sandbox allow-scripts") || csp == defaultCSP {
		t.Fatalf("验证码页自己的策略：%s", csp)
	}
	// 别的接口还是全站的策略。
	other := e.c.get("/api/netease/accounts")
	wantHeader(t, other, "Content-Security-Policy", defaultCSP)
	wantHeader(t, other, "X-Frame-Options", "DENY")

	// 只读角色没有 settings.netease。
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	viewer.get("/api/netease/challenges/"+ch.ID+"/frame").wantError(http.StatusForbidden, "forbidden")
}

func TestNeteaseCookieClearAndCheck(t *testing.T) {
	e := newAdminEnv(t)
	id := e.newNeteaseAccount("账号 1")

	// 导入 Cookie：原样交给账号管理器，返回确认有效后的状态。
	var a neteaseAccountView
	e.c.do(http.MethodPut, neteasePath(id, "/cookie"), map[string]any{"cookie": neteaseCookie}).wantStatus(http.StatusOK).decode(&a)
	if a.SessionState != "ok" || a.Nickname != "开发者" || a.LastLoginAt == nil || a.EmailMasked != "" || a.HasPassword {
		t.Fatalf("导入 Cookie：%+v", a)
	}
	if calls := e.accts.takeCalls(); len(calls) != 1 || calls[0].method != "ImportCookie" || calls[0].cookie != neteaseCookie {
		t.Fatalf("%+v", calls)
	}
	e.wantAudit(e.admin, "settings.netease_cookie_updated", "账号 1", fmt.Sprintf(`{"account_id":%d}`, id))
	// 无效的不保存，账号管理器的错误原样返回，不记审计。
	e.accts.cookieErr = apperr.BadRequest("netease_cookie_invalid", "这个 Cookie 无效或已过期，没有保存")
	e.c.do(http.MethodPut, neteasePath(id, "/cookie"), map[string]any{"cookie": neteaseCookie}).
		wantError(http.StatusBadRequest, "netease_cookie_invalid")
	e.accts.cookieErr = nil
	e.c.do(http.MethodPut, neteasePath(id, "/cookie"), map[string]any{}).wantError(http.StatusBadRequest, "invalid_input")
	e.c.do(http.MethodPut, neteasePath(999, "/cookie"), map[string]any{"cookie": neteaseCookie}).wantError(http.StatusNotFound, "not_found")
	if n := e.auditCount("settings.netease_cookie_updated"); n != 1 {
		t.Fatalf("失败的导入不记：%d", n)
	}

	// 检查登录状态：结果看返回的状态，审计记检查后的状态（不正常时带原因）。
	e.accts.checkState, e.accts.checkError = accounts.StateExpired, "网易登录已失效，请重新登录或导入 Cookie"
	e.c.post(neteasePath(id, "/check"), nil).wantStatus(http.StatusOK).decode(&a)
	if a.SessionState != "expired" || a.LastError != "网易登录已失效，请重新登录或导入 Cookie" || a.LastErrorAt == nil {
		t.Fatalf("检查后失效：%+v", a)
	}
	e.wantAudit(e.admin, "settings.netease_checked", "账号 1",
		fmt.Sprintf(`{"account_id":%d,"error":"网易登录已失效，请重新登录或导入 Cookie","session_state":"expired"}`, id))
	e.accts.checkState = ""
	e.c.post(neteasePath(id, "/check"), nil).wantStatus(http.StatusOK).decode(&a)
	if a.SessionState != "ok" || a.LastError != "" {
		t.Fatalf("检查后正常：%+v", a)
	}
	e.wantAudit(e.admin, "settings.netease_checked", "账号 1", fmt.Sprintf(`{"account_id":%d,"session_state":"ok"}`, id))
	e.c.post(neteasePath(999, "/check"), nil).wantError(http.StatusNotFound, "not_found")

	// 清除凭据（真的账号管理器）：邮箱、密码、会话都没了，状态回到 none。
	decodeLogin(t, e.c.post(neteasePath(id, "/login"), loginBody(true)))
	e.c.delete(neteasePath(id, "/credentials")).wantStatus(http.StatusOK).decode(&a)
	if a.SessionState != "none" || a.EmailMasked != "" || a.HasPassword || a.Nickname != "开发者" {
		t.Fatalf("清除凭据：%+v", a)
	}
	e.wantAudit(e.admin, "settings.netease_account_cleared", "账号 1", fmt.Sprintf(`{"account_id":%d}`, id))
	e.c.delete(neteasePath(999, "/credentials")).wantError(http.StatusNotFound, "not_found")
}

// 密码、Cookie、验证码答案不进审计和日志；响应里也没有它们，没有完整邮箱。
func TestNeteaseSecretsNeverLeak(t *testing.T) {
	e := newAdminEnv(t)
	id := e.newNeteaseAccount("账号 1")
	var bodies []string
	keep := func(r *response) *response {
		bodies = append(bodies, string(r.body))
		return r
	}
	keep(e.c.post(neteasePath(id, "/login"), loginBody(true)))
	e.accts.script(loginStep{captcha: "slide"}, loginStep{captcha: "click"}, loginStep{})
	v := decodeLogin(t, keep(e.c.post(neteasePath(id, "/login"), loginBody(true))))
	v = decodeLogin(t, keep(e.c.post("/api/netease/challenges/"+v.Challenge.ID, map[string]any{"validate": neteaseValidate})))
	keep(e.c.post("/api/netease/challenges/"+v.Challenge.ID, map[string]any{"validate": neteaseValidate}))
	keep(e.c.get("/api/netease/challenges/" + v.Challenge.ID + "/frame"))
	keep(e.c.do(http.MethodPut, neteasePath(id, "/cookie"), map[string]any{"cookie": neteaseCookie}))
	e.accts.script(loginStep{err: realLoginFailure(t, 413)})
	keep(e.c.post(neteasePath(id, "/login"), map[string]any{"email": neteaseEmail, "password": "wrong-" + neteasePassword, "save_password": true}))
	// 请求体格式不对的时候也一样。
	keep(e.c.post(neteasePath(id, "/login"), `{"email": "`+neteaseEmail+`", "password": "`+neteasePassword+`", "save_password": "yes"}`))
	keep(e.c.do(http.MethodPut, neteasePath(id, "/cookie"), `{"cookie": "`+neteaseCookie+`", "extra": 1}`))
	keep(e.c.post("/api/netease/challenges/"+v.Challenge.ID, `{"validate": "`+neteaseValidate+`", "x": 1}`))
	keep(e.c.post(neteasePath(id, "/check"), nil))
	keep(e.c.get("/api/netease/accounts"))
	keep(e.c.delete(neteasePath(id, "/credentials")))
	if !strings.Contains(strings.Join(bodies, "\n"), neteaseMasked) {
		t.Fatal("测试本身有问题：响应里应有脱敏邮箱")
	}

	var audits []string
	rows, err := e.conn.Query(`SELECT COALESCE(username, '') || ' ' || action || ' ' || COALESCE(target, '') || ' ' ||
		COALESCE(detail, '') || ' ' || COALESCE(ip, '') FROM audit_log`)
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var s string
		if err := rows.Scan(&s); err != nil {
			t.Fatal(err)
		}
		audits = append(audits, s)
	}
	rows.Close()
	if len(audits) < 6 {
		t.Fatalf("测试本身有问题：审计太少 %v", audits)
	}
	cookieValue := strings.TrimPrefix(neteaseCookie, "NTES_SESS=")
	for name, text := range map[string]string{"审计": strings.Join(audits, "\n"), "日志": e.logs.String(), "响应": strings.Join(bodies, "\n")} {
		for _, secret := range []string{neteasePassword, cookieValue, neteaseValidate, neteaseEmail} {
			if strings.Contains(text, secret) {
				t.Fatalf("%s里出现了 %q：\n%s", name, secret, text)
			}
		}
	}
}

// 网易账号的接口都要 settings.netease（特权节点，要两步验证）。
func TestNeteasePermissions(t *testing.T) {
	e := newAdminEnv(t)
	id := e.newNeteaseAccount("账号 1")
	all := []struct {
		method, path string
		body         any
	}{
		{"GET", "/api/netease/accounts", nil},
		{"POST", "/api/netease/accounts", map[string]any{"label": "x"}},
		{"PATCH", neteasePath(id), map[string]any{"label": "x"}},
		{"POST", neteasePath(id, "/login"), loginBody(true)},
		{"POST", neteasePath(id, "/relogin"), nil},
		{"POST", "/api/netease/challenges/x", map[string]any{"validate": "x"}},
		{"GET", "/api/netease/challenges/x/frame", nil},
		{"PUT", neteasePath(id, "/cookie"), map[string]any{"cookie": "x"}},
		{"DELETE", neteasePath(id, "/credentials"), nil},
		{"POST", neteasePath(id, "/check"), nil},
	}
	e.makeRole("syncer", "sync.manage", "items.manage")
	for _, u := range []*testUser{
		e.makeUser("viewer", userOpts{roles: []string{"viewer"}}),
		e.makeUser("syncer", userOpts{roles: []string{"syncer"}, totp: true}),
	} {
		c := e.loggedIn(u)
		for _, req := range all {
			c.do(req.method, req.path, req.body).wantError(http.StatusForbidden, "forbidden")
		}
	}
	if len(e.accts.takeCalls()) != 0 {
		t.Fatal("没权限的请求不该到账号管理器")
	}
	// 只有 settings.netease 的也能用全部；它是特权节点，没绑定两步验证的先要去绑定。
	e.makeRole("netease-only", "settings.netease")
	keeper := e.makeUser("keeper", userOpts{roles: []string{"netease-only"}, totp: true})
	e.loggedIn(keeper).get("/api/netease/accounts").wantStatus(http.StatusOK)
	e.loggedIn(keeper).post(neteasePath(id, "/check"), nil).wantStatus(http.StatusOK)
	e.wantAudit(keeper, "settings.netease_checked", "账号 1", fmt.Sprintf(`{"account_id":%d,"session_state":"ok"}`, id))
	noTOTP := e.loggedIn(e.makeUser("no-totp", userOpts{roles: []string{"netease-only"}}))
	noTOTP.get("/api/netease/accounts").wantError(http.StatusForbidden, "totp_setup_required")
}

// 账号的视图带着它下面的组件个数（列表和只返回一个账号的接口都带）；作品从网易列表里消失了的组件也算。
func TestNeteaseAccountsShowComponentCounts(t *testing.T) {
	e := newAdminEnv(t)
	one := e.newNeteaseAccount("账号 1")
	two := e.newNeteaseAccount("账号 2")
	e.newNeteaseAccount("账号 3")
	e.addComponent(one, itemGear, "齿轮工坊", catalog.PlatformPE, catalog.PlatformPC) // 两个平台也是一个组件
	e.addComponent(one, itemLib, "核心前置库", catalog.PlatformPE)
	e.addComponent(two, itemKitchen, "田园厨房", catalog.PlatformPE)
	if _, err := e.conn.Exec(`UPDATE listings SET missing_since = 1 WHERE item_id = ?`, itemLib); err != nil {
		t.Fatal(err)
	}
	var list []neteaseAccountView
	e.c.get("/api/netease/accounts").wantStatus(http.StatusOK).decode(&list)
	if len(list) != 3 || list[0].ComponentCount != 2 || list[1].ComponentCount != 1 || list[2].ComponentCount != 0 {
		t.Fatalf("组件个数：%+v", list)
	}
	var a neteaseAccountView
	e.c.patch(neteasePath(one), map[string]any{"sort_order": 5}).wantStatus(http.StatusOK).decode(&a)
	if a.ComponentCount != 2 {
		t.Fatalf("修改后的视图：%+v", a)
	}
	v := decodeLogin(t, e.c.post(neteasePath(two, "/login"), loginBody(true)))
	if v.Account == nil || v.Account.ComponentCount != 1 {
		t.Fatalf("登录后的视图：%+v", v.Account)
	}
	e.c.post(neteasePath(two, "/check"), nil).wantStatus(http.StatusOK).decode(&a)
	if a.ComponentCount != 1 {
		t.Fatalf("检查后的视图：%+v", a)
	}
}
