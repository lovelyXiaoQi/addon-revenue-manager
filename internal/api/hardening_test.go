package api

import (
	"context"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/auth"
	"arris/internal/iam"
)

// 本文件是复审（登录、权限、会话）发现的问题的回归测试，编号对应复审报告（F1……）和修复清单（第 3 条……）。

// gatedHasher 让校验密码停在半路：每次校验先报到（entered），再等 release 关上才继续，
// 测试据此数出"走到了算哈希那一步的请求有几个"，不靠睡觉等时间。
type gatedHasher struct {
	iam.PasswordHasher
	entered chan struct{}
	release chan struct{}
}

func gate(h *harness, n int) *gatedHasher {
	g := &gatedHasher{PasswordHasher: h.iam.Passwords, entered: make(chan struct{}, n), release: make(chan struct{})}
	h.iam.Passwords = g
	return g
}

func (g *gatedHasher) wait() {
	g.entered <- struct{}{}
	<-g.release
}

func (g *gatedHasher) Verify(ctx context.Context, encoded, password string) (bool, error) {
	g.wait()
	return g.PasswordHasher.Verify(ctx, encoded, password)
}

func (g *gatedHasher) VerifyDummy(ctx context.Context, password string) error {
	g.wait()
	return g.PasswordHasher.VerifyDummy(ctx, password)
}

func (g *gatedHasher) TryVerify(ctx context.Context, encoded, password string) (bool, error) {
	g.wait()
	return g.PasswordHasher.TryVerify(ctx, encoded, password)
}

func (g *gatedHasher) TryVerifyDummy(ctx context.Context, password string) error {
	g.wait()
	return g.PasswordHasher.TryVerifyDummy(ctx, password)
}

// burst 并发发 n 个请求：等每个请求"要么已经回答、要么停在算哈希那一步"之后才放行，返回各自的回答和算了几次哈希。
func burst(g *gatedHasher, n int, send func(i int) *response) ([]*response, int) {
	out := make([]*response, n)
	done := make(chan int, n)
	for i := 0; i < n; i++ {
		go func(i int) {
			out[i] = send(i)
			done <- i
		}(i)
	}
	entered, finished := 0, 0
	for entered+finished < n {
		select {
		case <-g.entered:
			entered++
		case <-done:
			finished++
		}
	}
	close(g.release)
	for finished < n {
		<-done
		finished++
	}
	return out, entered
}

func statusCounts(rs []*response) map[int]int {
	m := map[int]int{}
	for _, r := range rs {
		m[r.status]++
	}
	return m
}

// F2：没登录的人从一个 IP 一次发几百个登录请求，算哈希的次数不超过按 IP 的限次（20），其余直接 429。
// 修之前：入口检查在算哈希之前、记失败在算完之后，几百个请求全都会排队算哈希（复审时 3000 个请求让内存涨到 551 MB）。
func TestLoginBurstFromOneIPHashesAtMostTheLimit(t *testing.T) {
	h := newHarness(t)
	g := gate(h, 300)
	rs, hashed := burst(g, 300, func(i int) *response {
		c := h.client()
		c.remoteAddr = "203.0.113.50:4000"
		return c.post("/api/auth/login", map[string]string{"username": "ghost-" + strconv.Itoa(i), "password": "x"})
	})
	if hashed != 20 {
		t.Fatalf("算了 %d 次哈希, want 20", hashed)
	}
	if got := statusCounts(rs); got[http.StatusUnauthorized] != 20 || got[http.StatusTooManyRequests] != 280 {
		t.Fatalf("回答：%v", got)
	}
	for _, r := range rs {
		if r.status == http.StatusTooManyRequests {
			r.wantError(http.StatusTooManyRequests, "too_many_attempts")
		}
	}
}

// busyHasher 假装哈希队列满了：陌生设备的校验一律 ErrBusy。
type busyHasher struct{ iam.PasswordHasher }

func (busyHasher) TryVerify(context.Context, string, string) (bool, error) {
	return false, auth.ErrBusy
}
func (busyHasher) TryVerifyDummy(context.Context, string) error { return auth.ErrBusy }

// F2：哈希队列满了回答 503 busy（带 Retry-After，不计失败）；请求日志记 WARN 而不是 ERROR（复跑攻击时一次洪水
// 记了 291 行 ERROR）。
func TestBusyLoginIsAWarningNotAnError(t *testing.T) {
	h := newHarness(t)
	h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	h.iam.Passwords = busyHasher{h.iam.Passwords}
	h.client().post("/api/auth/login", map[string]string{"username": "alice", "password": "x"}).
		wantError(http.StatusServiceUnavailable, "busy")
	logs := h.logs.String()
	if !strings.Contains(logs, "level=WARN msg=请求 method=POST path=/api/auth/login status=503") || strings.Contains(logs, "level=ERROR") {
		t.Fatalf("日志：%s", logs)
	}
	if n := h.count(`SELECT COUNT(*) FROM login_attempts`); n != 0 {
		t.Fatalf("忙的时候不计数：%d", n)
	}
}

// F1：知道用户名的陌生人把管理员锁在门外，管理员在登录过的浏览器上（带着已识别设备的 Cookie）照样能登录。
func TestAdminIsNotLockedOutOnARecognizedBrowser(t *testing.T) {
	h := newHarness(t)
	admin := h.makeUser("admin", userOpts{roles: []string{"admin"}, totp: true})
	browser := h.loggedIn(admin) // 管理员平时用的浏览器：拿到了已识别设备的 Cookie
	if browser.device == "" {
		t.Fatal("登录成功应写已识别设备的 Cookie")
	}
	browser.post("/api/auth/logout", nil).wantStatus(http.StatusOK)

	// 攻击者：一个 IP，每 20 秒试一次，收到 429 就停（被拒的不计数）——复审时这样能把管理员一直锁着。
	attacker := h.client()
	attacker.remoteAddr = "203.0.113.200:1000"
	adminOK := 0
	for k := 0; k < 60; k++ {
		h.clock.Advance(20 * time.Second)
		for attacker.post("/api/auth/login", map[string]string{"username": "admin", "password": "x"}).status != http.StatusTooManyRequests {
		}
		if k%9 == 0 {
			h.clock.Advance(30 * time.Second) // 换一个时间步的验证码
			stranger := h.client()
			stranger.remoteAddr = "192.0.2.99:1000"
			stranger.post("/api/auth/login", map[string]string{"username": "admin", "password": admin.Password,
				"code": h.totp(admin.TOTPSecret)}).wantError(http.StatusTooManyRequests, "too_many_attempts")
			r := browser.post("/api/auth/login", map[string]string{"username": "admin", "password": admin.Password,
				"code": h.totp(admin.TOTPSecret)})
			if r.status == http.StatusOK {
				adminOK++
				var me iam.Me
				r.decode(&me)
				browser.csrf = me.CSRFToken
				browser.post("/api/auth/logout", nil).wantStatus(http.StatusOK)
			}
		}
	}
	if adminOK != 7 {
		t.Fatalf("管理员在自己的浏览器上试了 7 次，成功 %d 次", adminOK)
	}
	// 管理员在后台看得出这个账号正在被撞：锁着、二十多分钟里陌生设备失败了 10 次（每 15 分钟 5 次）。
	ac := h.loggedIn(h.makeUser("ops", userOpts{roles: []string{"admin"}, totp: true}))
	var users []iam.UserView
	ac.get("/api/admin/users").wantStatus(http.StatusOK).decode(&users)
	for _, u := range users {
		if u.Username == "admin" && (!u.Locked || u.LockedUntil == nil || u.FailedLogins24h != 10 || u.KnownDevices != 1) {
			t.Fatalf("账号视图看不出正在被撞：%+v", u)
		}
	}
}

// 第 17 条：被限次拒绝时告诉人还要等多久：响应带 Retry-After 头和 retry_after 字段，文案里的时间是真的剩余时间。
func TestTooManyAttemptsSaysHowLongToWait(t *testing.T) {
	h := newHarness(t)
	h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	c := h.client()
	for i := 0; i < 5; i++ {
		c.post("/api/auth/login", map[string]string{"username": "alice", "password": "nope"})
		if i == 0 {
			h.clock.Advance(5 * time.Minute)
		}
	}
	r := c.post("/api/auth/login", map[string]string{"username": "alice", "password": testPassword})
	e := r.wantError(http.StatusTooManyRequests, "too_many_attempts")
	// 第一次失败在 5 分钟前：再过 10 分钟它离开窗口，计数回到 4。
	if r.header.Get("Retry-After") != "600" || e.Detail != "尝试次数过多，请 10 分钟后再试" {
		t.Fatalf("等多久：%v %q", r.header.Get("Retry-After"), e.Detail)
	}
}

// 第 3 条：按会话给写请求限速。突发 30 个以内不受影响，之后每秒补 1 个；超了 429 rate_limited，带 Retry-After。
func TestWriteRequestsAreRateLimitedPerSession(t *testing.T) {
	h := newHarness(t, withDeps(func(d *Deps) { d.WriteBurst = -1 })) // 用正式的数字
	u := h.makeUser("member1", userOpts{roles: []string{"member"}})
	c := h.loggedIn(u)
	other := h.loggedIn(u)
	for i := 0; i < 29; i++ { // 登录本身不算（那时还没有会话）
		c.post("/api/auth/sessions/revoke-others", nil).wantStatus(http.StatusOK)
	}
	c.post("/api/auth/sessions/revoke-others", nil).wantStatus(http.StatusOK)
	r := c.post("/api/auth/sessions/revoke-others", nil)
	r.wantError(http.StatusTooManyRequests, "rate_limited")
	// 别的会话、读请求不受影响。
	c.get("/api/auth/me").wantStatus(http.StatusOK)
	other.post("/api/auth/logout", nil).wantStatus(http.StatusOK)
	h.clock.Advance(time.Second)
	c.post("/api/auth/sessions/revoke-others", nil).wantStatus(http.StatusOK)
	c.post("/api/auth/sessions/revoke-others", nil).wantError(http.StatusTooManyRequests, "rate_limited")
}

// 第 3 条：没有真的退掉会话时，"退出其他地方的登录"不写审计（复审时一个普通成员每秒能刷四千多行审计）。
func TestRevokeOthersWithoutOthersWritesNoAudit(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("member1", userOpts{roles: []string{"member"}})
	c := h.loggedIn(u)
	for i := 0; i < 10; i++ {
		c.post("/api/auth/sessions/revoke-others", nil).wantStatus(http.StatusOK)
	}
	if n := h.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'auth.sessions_revoked'`); n != 0 {
		t.Fatalf("什么都没退掉也写了 %d 行审计", n)
	}
	h.loggedIn(u)
	c.post("/api/auth/sessions/revoke-others", nil).wantStatus(http.StatusOK)
	if n := h.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'auth.sessions_revoked'`); n != 1 {
		t.Fatalf("退掉了一个会话应写一行审计, got %d", n)
	}
}

// F4：拿到一个"已开始绑定、还没确认"的会话的人，穷举确认码：5 次之后锁住，正确的码也不收。
// 修之前：确认码错多少次都不计数，复审时本机每秒七千多次，十秒内就撞中了。
func TestTOTPConfirmationCannotBeBruteForced(t *testing.T) {
	h := newHarness(t)
	owner := h.loggedIn(h.makeUser("newadmin", userOpts{roles: []string{"admin"}}))
	var setup struct {
		Secret string `json:"secret"`
	}
	owner.post("/api/auth/totp/setup", map[string]string{"password": testPassword}).wantStatus(http.StatusOK).decode(&setup)
	attacker := h.client()
	attacker.token, attacker.csrf = owner.token, owner.csrf
	cur := auth.TOTPStep(h.clock.Now())
	valid := map[string]bool{}
	for _, s := range []int64{cur - 1, cur, cur + 1} {
		code, _ := auth.TOTPCode(setup.Secret, s)
		valid[code] = true
	}
	tried := 0
	for i := 0; tried < 5; i++ {
		code := fmt.Sprintf("%06d", i)
		if valid[code] {
			continue
		}
		attacker.post("/api/auth/totp/enable", map[string]string{"code": code}).wantError(http.StatusBadRequest, "invalid_totp")
		tried++
	}
	right, _ := auth.TOTPCode(setup.Secret, cur)
	attacker.post("/api/auth/totp/enable", map[string]string{"code": right}).wantError(http.StatusTooManyRequests, "too_many_attempts")
	attacker.get("/api/admin/users").wantError(http.StatusForbidden, "totp_setup_required")
	// 待确认的密钥 10 分钟后作废：等锁过了也用不上了。
	h.clock.Advance(15 * time.Minute)
	right, _ = auth.TOTPCode(setup.Secret, auth.TOTPStep(h.clock.Now()))
	attacker.post("/api/auth/totp/enable", map[string]string{"code": right}).wantError(http.StatusBadRequest, "totp_not_started")
}

// F5 / M2：拿到会话的人一次并发几十个"开始设置双因素身份认证"去试密码：被校验的不超过同一个账号的哈希闸门（2 个；
// 修之前全都会被校验，正确的那个也会成功；7fb6b4a 是限次的 5 个），其余 503 busy。期望从"5 个、其余 429"改成"2 个、其余 503"。
func TestReauthBurstIsLimited(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("victim", userOpts{roles: []string{"member"}}))
	g := gate(h, 60)
	rs, hashed := burst(g, 60, func(i int) *response {
		pw := "guess-" + strconv.Itoa(i)
		if i == 59 {
			pw = testPassword
		}
		return c.post("/api/auth/totp/setup", map[string]string{"password": pw})
	})
	if hashed != auth.MaxHashesPerAccount {
		t.Fatalf("校验了 %d 个密码, want %d", hashed, auth.MaxHashesPerAccount)
	}
	if got := statusCounts(rs); got[http.StatusServiceUnavailable] != 60-auth.MaxHashesPerAccount {
		t.Fatalf("回答：%v", got)
	}
}

// F6：已经开了两步验证的账号换绑要带现在的验证码或恢复码；关闭也要（本来就要），换绑不再是绕开它的路。
func TestRebindingNeedsTheCurrentSecondFactor(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("bob", userOpts{roles: []string{"member"}, totp: true})
	c := h.loggedIn(u)
	c.post("/api/auth/totp/setup", map[string]string{"password": testPassword}).wantError(http.StatusBadRequest, "second_factor_required")
	c.post("/api/auth/totp/setup", map[string]string{"password": testPassword, "code": "000000"}).
		wantError(http.StatusBadRequest, "invalid_totp")
	h.clock.Advance(30 * time.Second)
	c.post("/api/auth/totp/setup", map[string]string{"password": testPassword, "code": h.totp(u.TOTPSecret)}).
		wantStatus(http.StatusOK)
}

// 第 16 条：确认绑定两步验证之后换发会话令牌：旧 Cookie 作废，响应里有新的 Cookie 和新的 CSRF 令牌。
func TestEnablingTOTPRotatesTheSession(t *testing.T) {
	h := newHarness(t)
	c := h.loggedIn(h.makeUser("boss", userOpts{roles: []string{"admin"}}))
	oldToken, oldCSRF := c.token, c.csrf
	var setup struct {
		Secret string `json:"secret"`
	}
	c.post("/api/auth/totp/setup", map[string]string{"password": testPassword}).wantStatus(http.StatusOK).decode(&setup)
	code, _ := auth.TOTPCode(setup.Secret, auth.TOTPStep(h.clock.Now()))
	r := c.post("/api/auth/totp/enable", map[string]string{"code": code})
	r.wantStatus(http.StatusOK)
	var out struct {
		Codes []string `json:"recovery_codes"`
		Me    iam.Me   `json:"me"`
	}
	r.decode(&out)
	if len(out.Codes) != 10 || out.Me.CSRFToken == "" || out.Me.CSRFToken == oldCSRF || c.token == oldToken || c.token == "" {
		t.Fatalf("应换发会话：%s", r.body)
	}
	stale := h.client()
	stale.token = oldToken
	stale.get("/api/auth/me").wantError(http.StatusUnauthorized, "not_authenticated")
	c.csrf = out.Me.CSRFToken
	c.get("/api/admin/users").wantStatus(http.StatusOK)
}

// 第 22 条：会话已经失效（或没带）时退出登录照样回答成功、清掉 Cookie；会话有效时照常退出（要带 CSRF 令牌）。
func TestLogoutIsIdempotent(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	c := h.loggedIn(u)
	token := c.token
	// 会话有效、没带 CSRF：照常拒绝（否则别的站能让人退出）。
	noCSRF := h.client()
	noCSRF.token = token
	noCSRF.post("/api/auth/logout", nil).wantError(http.StatusForbidden, "csrf_failed")
	c.post("/api/auth/logout", nil).wantStatus(http.StatusOK)
	for _, tok := range []string{token, "", "forged"} {
		stale := h.client()
		stale.token = tok
		r := stale.post("/api/auth/logout", nil)
		r.wantStatus(http.StatusOK)
		if c := r.sessionCookie(h.cfg.SessionCookieName()); c == nil || c.MaxAge >= 0 {
			t.Fatalf("应清掉会话 Cookie：%v", r.header.Values("Set-Cookie"))
		}
		if !strings.Contains(string(r.body), `"ok":true`) {
			t.Fatalf("回答：%s", r.body)
		}
	}
	if n := h.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'auth.logout'`); n != 1 {
		t.Fatalf("只有真的退出才写审计, got %d", n)
	}
}

// 第 15 条：受信代理转来的请求没带来访地址（或者带的全是受信代理）时告警：第一次马上记，之后每小时最多一条，
// 带上这段时间里遇到了几次。带了来访地址的、健康检查、不是受信代理直连的、本机直接连过来（回环地址、一个转发头都没带：
// 人在本机上用浏览器）的不告警；经代理过来（带了别的转发头）却没带来访地址的照报。时间用服务的时钟，不真的等。
func TestProxyWithoutClientAddressIsWarnedAtMostHourly(t *testing.T) {
	h := newHarness(t)
	const text = "受信代理转来的请求没有带来访地址"
	warnings := func() int { return strings.Count(h.logs.String(), text) }

	h.client().get("/api/auth/me") // 192.0.2.10 直连，不是受信代理
	proxied := h.client()
	proxied.remoteAddr = "127.0.0.1:50000"
	proxied.header.Set("X-Forwarded-For", "203.0.113.9")
	proxied.get("/api/auth/me")
	local := h.client() // 本机直连：回环地址、没有转发头
	local.remoteAddr = "127.0.0.1:50003"
	local.get("/api/auth/me")
	local6 := h.client()
	local6.remoteAddr = "[::1]:50004"
	local6.get("/api/auth/me")
	bare := h.client() // 经代理（带了 X-Forwarded-Proto），却没带来访地址
	bare.remoteAddr = "127.0.0.1:50001"
	bare.header.Set("X-Forwarded-Proto", "https")
	bare.get("/api/health")
	if n := warnings(); n != 0 {
		t.Fatalf("这些请求不该告警：%d\n%s", n, h.logs.String())
	}

	bare.get("/api/auth/me")
	if n := warnings(); n != 1 || !strings.Contains(h.logs.String(), "level=WARN") ||
		!strings.Contains(h.logs.String(), "proxy=127.0.0.1 requests=1") {
		t.Fatalf("第一次应马上告警：%d\n%s", n, h.logs.String())
	}
	for range 50 {
		bare.get("/api/auth/me")
	}
	onlyProxies := h.client()
	onlyProxies.remoteAddr = "127.0.0.1:50002"
	onlyProxies.header.Set("X-Forwarded-For", "127.0.0.1")
	onlyProxies.get("/api/auth/me")
	h.clock.Advance(59 * time.Minute)
	bare.get("/api/auth/me")
	if n := warnings(); n != 1 {
		t.Fatalf("一小时内只告警一次：%d", n)
	}
	h.clock.Advance(time.Minute)
	bare.get("/api/auth/me")
	if n := warnings(); n != 2 || !strings.Contains(h.logs.String(), "requests=53") {
		t.Fatalf("过了一小时再告警一次，带上这段时间的次数：%d\n%s", n, h.logs.String())
	}
}

// 第 21 条：会话列表不列已经过期（空闲超时或到了最长有效期）的会话，每一条带 expires_at（两者里先到的那个）。
func TestSessionListShowsOnlyLiveSessionsWithExpiry(t *testing.T) {
	h := newHarness(t)
	u := h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	h.loggedIn(u) // 这个会话之后不再用
	h.clock.Advance(90 * time.Minute)
	c := h.loggedIn(u)
	h.clock.Advance(40 * time.Minute) // 第一个会话空闲了 130 分钟，超过 2 小时的空闲上限
	var list []struct {
		ID         int64 `json:"id"`
		LastSeenAt int64 `json:"last_seen_at"`
		ExpiresAt  int64 `json:"expires_at"`
		Current    bool  `json:"current"`
	}
	r := c.get("/api/auth/sessions")
	r.wantStatus(http.StatusOK).decode(&list)
	if len(list) != 1 || !list[0].Current {
		t.Fatalf("空闲超时的会话不该列出来：%s", r.body)
	}
	// 刚用过（这次请求就算），空闲上限 2 小时比最长有效期（12 小时）先到。
	if want := h.clock.Now().Add(2 * time.Hour).Unix(); list[0].ExpiresAt != want {
		t.Fatalf("expires_at = %d, want %d（%s）", list[0].ExpiresAt, want, r.body)
	}
	if !strings.Contains(string(r.body), `"expires_at":`) {
		t.Fatalf("应有 expires_at：%s", r.body)
	}
}

// 第 24 条：审计日志能按精确动作、对象、时间段查，带总数；锁定事件查得到（谁、锁到什么时候）。
func TestLockEventsCanBeFoundInTheAudit(t *testing.T) {
	h := newHarness(t)
	admin := h.loggedIn(h.makeUser("boss", userOpts{roles: []string{"admin"}, totp: true}))
	h.makeUser("alice", userOpts{roles: []string{"viewer"}})
	start := h.clock.Now().Unix()
	attacker := h.client()
	attacker.remoteAddr = "198.51.100.7:4000"
	for range 5 {
		attacker.post("/api/auth/login", map[string]string{"username": "alice", "password": "wrong"}).
			wantError(http.StatusUnauthorized, "invalid_credentials")
	}
	attacker.post("/api/auth/login", map[string]string{"username": "alice", "password": "wrong"}).
		wantError(http.StatusTooManyRequests, "too_many_attempts")
	h.clock.Advance(time.Minute)

	var page struct {
		Items []struct {
			Action string  `json:"action"`
			Target *string `json:"target"`
			Detail *string `json:"detail"`
			IP     *string `json:"ip"`
		} `json:"items"`
		Total int64 `json:"total"`
	}
	q := fmt.Sprintf("/api/admin/audit?exact_action=auth.user_locked&target=ALICE&from=%d&to=%d", start, h.clock.Now().Unix())
	r := admin.get(q)
	r.wantStatus(http.StatusOK).decode(&page)
	until := start + int64((15 * time.Minute).Seconds())
	if page.Total != 1 || len(page.Items) != 1 || *page.Items[0].Target != "alice" || *page.Items[0].IP != "198.51.100.7" ||
		*page.Items[0].Detail != fmt.Sprintf(`{"until":%d}`, until) {
		t.Fatalf("锁定事件：%s", r.body)
	}
	// 同一账号的失败记录按对象也查得到；时间段之外的查不到。
	admin.get("/api/admin/audit?exact_action=auth.login_failed&target=alice").wantStatus(http.StatusOK).decode(&page)
	if page.Total != 5 {
		t.Fatalf("登录失败：%d", page.Total)
	}
	admin.get(fmt.Sprintf("/api/admin/audit?exact_action=auth.user_locked&to=%d", start)).wantStatus(http.StatusOK).decode(&page)
	if page.Total != 0 {
		t.Fatalf("时间段之外：%d", page.Total)
	}
	admin.get("/api/admin/audit?from=10&to=5").wantError(http.StatusBadRequest, "invalid_input")
}

// 第 3 条：网易账号"修改"带的值都和原来一样、"清除凭据"时本来就没有凭据：什么都没变，不写审计（以前照样写）。
func TestNeteaseNoOpChangesWriteNoAudit(t *testing.T) {
	e := newAdminEnv(t)
	id := e.newNeteaseAccount("账号 1")
	e.c.patch(neteasePath(id), map[string]any{"label": "账号 1", "is_active": true, "sort_order": 0}).wantStatus(http.StatusOK)
	if n := e.auditCount("settings.netease_account_updated"); n != 0 {
		t.Fatalf("没有变化的修改写了 %d 行审计", n)
	}
	e.c.delete(neteasePath(id, "/credentials")).wantStatus(http.StatusOK)
	if n := e.auditCount("settings.netease_account_cleared"); n != 0 {
		t.Fatalf("没有凭据可清也写了 %d 行审计", n)
	}
}
