package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
	"arris/internal/iam"
	"arris/internal/netease"
	"arris/internal/secret"
)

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

// writeDist 造一个最小的前端构建目录。
func writeDist(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for name, content := range map[string]string{
		"index.html":          "APP-INDEX",
		"login.html":          "LOGIN-PAGE",
		"assets/login.js":     "LOGIN-JS",
		"assets/app.js":       "APP-JS",
		".vite/manifest.json": `{"login.html": {"file": "assets/login.js"}, "index.html": {"file": "assets/app.js"}}`,
	} {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// startServe 在后台跑 serve，返回地址、停止函数（等它退出并返回退出码）和日志。opts 可以改 app 的测试钩子
// （定时任务的间隔、网易账号管理器）。
func startServe(t *testing.T, opts ...func(*app)) (string, func() int, *syncBuffer) {
	t.Helper()
	logs := &syncBuffer{}
	addrs := make(chan net.Addr, 1)
	ctx, cancel := context.WithCancel(context.Background())
	a := &app{stdin: strings.NewReader(""), stdout: io.Discard, stderr: logs, iamOptions: []iam.Option{cheapArgon2()},
		onListen: func(addr net.Addr) { addrs <- addr }}
	for _, o := range opts {
		o(a)
	}
	done := make(chan int, 1)
	go func() { done <- a.run(ctx, []string{"serve"}) }()
	select {
	case addr := <-addrs:
		var once sync.Once
		code := -1
		// stop 让 serve 退出并等它结束（数据库、前端目录都关掉之后临时目录才删得掉）。测试中途失败时由 Cleanup 调用。
		stop := func() int {
			once.Do(func() {
				cancel()
				select {
				case code = <-done:
				case <-time.After(30 * time.Second):
					t.Error("serve 30 秒内没有退出")
				}
			})
			return code
		}
		t.Cleanup(func() { stop() })
		return "http://" + addr.String(), stop, logs
	case code := <-done:
		cancel()
		t.Fatalf("serve 没起来（退出码 %d）：%s", code, logs.String())
	case <-time.After(30 * time.Second):
		cancel()
		t.Fatal("serve 30 秒内没有开始监听")
	}
	return "", nil, nil
}

func httpDo(t *testing.T, method, url, body string, header map[string]string) (*http.Response, string) {
	t.Helper()
	req, err := http.NewRequest(method, url, strings.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range header {
		req.Header.Set(k, v)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	raw, _ := io.ReadAll(res.Body)
	return res, string(raw)
}

func TestServeStartsAndShutsDown(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	t.Setenv("ARRIS_FRONTEND_DIST", writeDist(t))
	// 这里直接连服务，前面没有反向代理：本机不算受信代理（不然没带 X-Forwarded-For 的请求会触发"代理没带来访地址"的告警）。
	t.Setenv("ARRIS_TRUSTED_PROXIES", "192.0.2.1")
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "viewer", "--password-stdin").wantOK(t)

	// 拉取记录保留 400 天（syncRunRetention）：一条 401 天前的、一条 399 天前的，都已经结束。
	old, kept := time.Now().Add(-401*24*time.Hour).Unix(), time.Now().Add(-399*24*time.Hour).Unix()
	e.exec(`INSERT INTO sync_runs (kind, started_at, finished_at) VALUES ('schedule', ?, ?), ('backfill', ?, ?)`, old, old+5, kept, kept+5)

	// 定时拉取和保活转得快一点：没有网易账号时它们应该安静地空转。
	base, stop, logs := startServe(t, func(a *app) { a.syncTick, a.keepAliveEvery = 10*time.Millisecond, 10*time.Millisecond })
	// 开始监听的时候启动时的那次清理已经做完：删掉了保留期以前的拉取记录，保留期里的留着。
	if n := e.count(`SELECT COUNT(*) FROM sync_runs WHERE started_at = ?`, old); n != 0 {
		t.Fatalf("400 天前的拉取记录应已清掉：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM sync_runs WHERE started_at = ?`, kept); n != 1 {
		t.Fatalf("保留期里的拉取记录不该删：%d", n)
	}
	res, body := httpDo(t, http.MethodGet, base+"/api/health", "", nil)
	if res.StatusCode != http.StatusOK || strings.TrimSpace(body) != `{"ok":true}` {
		t.Fatalf("健康检查：%d %s", res.StatusCode, body)
	}
	// serve 不核对 Host（那是 arris local 才加的一层；生产环境前面的 Caddy 只转发自己的站点名）。
	if res, body := hostDo(t, http.MethodGet, base+"/api/health", "arris.example.com", "", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("serve 不该挑 Host：%d %s", res.StatusCode, body)
	}
	if _, body = httpDo(t, http.MethodGet, base+"/payments", "", nil); body != "LOGIN-PAGE" {
		t.Fatalf("没登录应给登录页：%s", body)
	}
	if res, _ = httpDo(t, http.MethodGet, base+"/api/auth/me", "", nil); res.StatusCode != http.StatusUnauthorized {
		t.Fatalf("没登录：%d", res.StatusCode)
	}
	res, body = httpDo(t, http.MethodPost, base+"/api/auth/login", `{"username": "alice", "password": "`+goodNewPassword+`"}`,
		map[string]string{"Content-Type": "application/json"})
	// 登录成功发两个 Cookie：会话，和"已识别设备"的标记。
	cookies := map[string]string{}
	for _, c := range res.Cookies() {
		cookies[c.Name] = c.Value
	}
	if res.StatusCode != http.StatusOK || len(cookies) != 2 || cookies["__Host-arris_session"] == "" || cookies["__Host-arris_device"] == "" {
		t.Fatalf("登录：%d %v %s", res.StatusCode, res.Header.Values("Set-Cookie"), body)
	}
	token := cookies["__Host-arris_session"]
	cookie := "__Host-arris_session=" + token
	res, body = httpDo(t, http.MethodGet, base+"/api/auth/me", "", map[string]string{"Cookie": cookie})
	if res.StatusCode != http.StatusOK || !strings.Contains(body, `"username":"alice"`) {
		t.Fatalf("当前用户：%d %s", res.StatusCode, body)
	}
	if _, body = httpDo(t, http.MethodGet, base+"/payments", "", map[string]string{"Cookie": cookie}); body != "APP-INDEX" {
		t.Fatalf("登录后应给应用页：%s", body)
	}
	// 业务接口接上了（只读角色能看成员、组件、流水和拉取计划）。
	for path, want := range map[string]string{
		"/api/members":    "[]",
		"/api/components": "[]",
		"/api/flow/daily?from=2026-12-01&to=2026-12-01": `[{"day":"2026-12-01","order_count":0,"refund_count":0,` +
			`"gross_diamonds":0,"refund_diamonds":0,"net_diamonds":0}]`,
		"/api/sync/settings": `{"enabled":true,"default_interval_minutes":30,"backfill_days":35,"backfill_hour":4,"listings_refresh_minutes":15,` +
			`"listings_fast":[]}`,
	} {
		res, body = httpDo(t, http.MethodGet, base+path, "", map[string]string{"Cookie": cookie})
		if res.StatusCode != http.StatusOK || strings.TrimSpace(body) != want {
			t.Fatalf("%s：%d %s", path, res.StatusCode, body)
		}
	}

	time.Sleep(100 * time.Millisecond) // 让定时拉取和保活多转几轮
	if code := stop(); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, logs.String())
	}
	out := logs.String()
	for _, want := range []string{"已启动", "定期清理", "sync_runs=1", "定时拉取已启动", "网易账号保活已启动", "path=/api/auth/login", "正在退出", "已退出"} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志里没有 %q：%s", want, out)
		}
	}
	if strings.Contains(out, goodNewPassword) || strings.Contains(out, token) || strings.Contains(out, cookies["__Host-arris_device"]) {
		t.Fatal("日志里不该有密码或 Cookie")
	}
	// 没有网易账号：定时拉取和保活空转，不报错、不刷日志（启动时各一行）。
	if strings.Contains(out, "level=WARN") || strings.Contains(out, "level=ERROR") || strings.Count(out, "拉取") != 1 ||
		strings.Count(out, "保活") != 1 {
		t.Fatalf("空转时不该有别的日志：%s", out)
	}
}

// fakeNetEase 是一个只认几个接口的假网易：账号信息（保活检查用）一律 502，两个平台的作品列表是空的，表单配置有一个
// 手机版图位，定价设置一个档位，默认标签一个，结算单列表是空的；别的请求都算意外。记下每个路径被请求了几次。
type fakeNetEase struct {
	srv  *httptest.Server
	mu   sync.Mutex
	hits map[string]int
}

func newFakeNetEase(t *testing.T) *fakeNetEase {
	t.Helper()
	f := &fakeNetEase{hits: map[string]int{}}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.hits[r.URL.Path]++
		f.mu.Unlock()
		switch r.URL.Path {
		case "/users/me":
			http.Error(w, "bad gateway", http.StatusBadGateway)
		case "/items/categories/pe/", "/items/categories/comp/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status": "ok", "data": {"item": [], "count": 0}}`)
		case "/items/mc_consts/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status": "ok", "data": {"channel": {"pe": [{"id": 3, "title": "迭代ICON", "width": 992, "height": 558}]}}}`)
		case "/setting/common/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status": "ok", "data": {"name": "item_price_setting", "setting": {"item_price_rank": "[{\"price\": 300}]"}}}`)
		case "/item-tag/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status": "ok", "data": {"tag_list": ["生存"]}}`)
		case "/incomes/":
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"status": "ok", "data": {"count": 0, "incomes": []}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeNetEase) snapshot() map[string]int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return maps.Clone(f.hits)
}

// 启动后定时拉取和保活确实在跑（用很短的间隔、指向假网易的账号管理器），退出时都停下；账号管理器报告的事件
// 写进了审计，一轮又一轮的同样的保活失败只记一行；定时任务顺带读了好账号的表单配置（只读一次：24 小时内不重读）和两个平台的
// 结算单（各一次：6 小时内不重读）。
func TestServeRunsSyncAndKeepAlive(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "viewer", "--password-stdin").wantOK(t)
	// 两个带着会话的网易账号：坏的上次检查出了错（保活会去检查它），好的刚刚调通过（保活不打扰它，定时拉取会用它刷新作品列表）。
	box, err := secret.New(testSecretKey)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := netease.SessionFromCookieHeader("NTES_SESS=serve-test-session")
	if err != nil {
		t.Fatal(err)
	}
	plain, err := sess.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	sealed, err := box.Encrypt(plain, accounts.PurposeSession)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().Unix()
	e.exec(`INSERT INTO netease_accounts (label, cookies_enc, session_state, last_ok_at, sort_order, created_at, updated_at)
		VALUES ('坏账号', ?, 'error', NULL, 0, 0, 0), ('好账号', ?, 'ok', ?, 1, 0, 0)`, sealed, sealed, now)
	// 上次进程被强杀时留下的"进行中"的拉取记录。别的命令不碰它，serve 启动时（定时拉取开始之前）把它收掉。
	// （开始时间用一小时前：太早的会被启动时的定期清理删掉，见 TestServeStartsAndShutsDown。）
	startedAt := now - 3600
	e.exec(`INSERT INTO sync_runs (kind, account_id, started_at, total, succeeded) VALUES ('manual', 2, ?, 5, 2)`, startedAt)
	stale := `SELECT COUNT(*) FROM sync_runs WHERE started_at = ? AND finished_at IS NULL`
	e.run("", "backup", filepath.Join(e.dir, "before-serve.db")).wantOK(t)
	e.run("", "user", "list").wantOK(t)
	if n := e.count(stale, startedAt); n != 1 {
		t.Fatalf("别的命令不该碰拉取记录：%d", n)
	}
	fake := newFakeNetEase(t)

	_, stop, logs := startServe(t, func(a *app) {
		a.syncTick, a.keepAliveEvery = 20*time.Millisecond, 20*time.Millisecond
		a.tuneAccounts = func(m *accounts.Manager) {
			m.Client = &netease.Client{HTTP: fake.srv.Client(), APIBase: fake.srv.URL, URSBase: fake.srv.URL}
			m.MinInterval = 0
		}
	})
	// 开始监听的时候已经收掉了（在定时拉取开始之前）：有结束时间，原因是服务重启，数字不动。
	if n := e.count(stale, startedAt); n != 0 {
		t.Fatalf("启动后应已收掉上次留下的记录：%d\n%s", n, logs.String())
	}
	if n := e.count(`SELECT COUNT(*) FROM sync_runs WHERE started_at = ? AND finished_at >= ? AND total = 5 AND succeeded = 2
		AND error = '已中止：服务重启'`, startedAt, now); n != 1 {
		t.Fatal("收尾的样子不对")
	}
	// 退出之前等的是后面要断言的结果都落了库，不只是假网易收到了几个请求：请求到了、回复还没处理完（存进度、镜像、记账号状态）时
	// 退出，那一次读按"被取消"什么都不记（下次启动重读），库里就少一行（竞态检测下常见，b133）。
	type wanted struct {
		what  string
		query string
		want  int
	}
	stored := []wanted{
		{"好账号两个平台的结算单进度", `SELECT COUNT(*) FROM netease_statement_reads r JOIN netease_accounts a ON a.id = r.account_id
			WHERE a.label = '好账号' AND r.failures = 0 AND r.first_ok_at IS NOT NULL`, 2},
		{"好账号的表单配置", `SELECT COUNT(*) FROM netease_form_configs f JOIN netease_accounts a ON a.id = f.account_id
			WHERE a.label = '好账号' AND f.raw LIKE '%迭代ICON%' AND f.price_raw LIKE '%item_price_rank%' AND f.tags_raw LIKE '%生存%'
			AND f.failures = 0`, 1},
		{"好账号刷新作品列表的拉取记录", `SELECT MIN(COUNT(*), 1) FROM sync_runs r JOIN netease_accounts a ON a.id = r.account_id
			WHERE r.kind = 'listings' AND a.label = '好账号' AND r.finished_at IS NOT NULL AND r.succeeded = 2 AND r.requested_by IS NULL`, 1},
		{"坏账号保活检查的结果", `SELECT COUNT(*) FROM netease_accounts WHERE label = '坏账号' AND session_state = 'error'
			AND last_error LIKE '%HTTP 502%'`, 1},
	}
	deadline := time.Now().Add(20 * time.Second)
	for {
		hits := fake.snapshot()
		missing := ""
		if !(hits["/users/me"] >= 4 && hits["/items/categories/pe/"] >= 1 && hits["/items/categories/comp/"] >= 1 && hits["/item-tag/"] >= 1 &&
			hits["/incomes/"] >= 2) {
			missing = fmt.Sprintf("假网易收到的请求 %v", hits)
		}
		for _, w := range stored {
			if missing != "" {
				break
			}
			if n := e.count(w.query); n != w.want {
				missing = fmt.Sprintf("%s（%d，应为 %d）", w.what, n, w.want)
			}
		}
		if missing == "" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("20 秒内没等到：%s\n%s", missing, logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, logs.String())
	}
	// 退出以后都停下了：不再有请求。
	stopped := fake.snapshot()
	time.Sleep(150 * time.Millisecond)
	if after := fake.snapshot(); !maps.Equal(after, stopped) {
		t.Fatalf("退出以后还在请求网易：%v → %v", stopped, after)
	}
	for path := range stopped {
		if path != "/users/me" && path != "/items/categories/pe/" && path != "/items/categories/comp/" && path != "/items/mc_consts/" &&
			path != "/setting/common/" && path != "/item-tag/" && path != "/incomes/" {
			t.Fatalf("意外的请求：%s", path)
		}
	}
	if stopped["/items/mc_consts/"] != 1 || stopped["/setting/common/"] != 1 || stopped["/item-tag/"] != 1 {
		t.Fatalf("表单配置（三样）只读一次：%v", stopped)
	}
	// 结算单：好账号两个平台各读一次（6 小时内不重读），读成功记下进度。
	if stopped["/incomes/"] != 2 {
		t.Fatalf("结算单两个平台各读一次：%v", stopped)
	}
	if n := e.count(`SELECT COUNT(*) FROM netease_statement_reads r JOIN netease_accounts a ON a.id = r.account_id
		WHERE a.label = '好账号' AND r.failures = 0 AND r.first_ok_at IS NOT NULL`); n != 2 {
		t.Fatalf("结算单的进度应存下：%d\n%s", n, logs.String())
	}
	if n := e.count(`SELECT COUNT(*) FROM netease_form_configs f JOIN netease_accounts a ON a.id = f.account_id
		WHERE a.label = '好账号' AND f.raw LIKE '%迭代ICON%' AND f.price_raw LIKE '%item_price_rank%' AND f.tags_raw LIKE '%生存%'
		AND f.failures = 0`); n != 1 {
		t.Fatalf("表单配置应存下：%s", logs.String())
	}

	// 保活失败了好几轮，审计里只有一行（按系统操作记，对象是账号名称）。
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'netease.keepalive_failed' AND target = '坏账号'
		AND username = 'system' AND ip = 'server' AND user_id IS NULL AND detail LIKE '%HTTP 502%'`); n != 1 {
		t.Fatalf("同样的保活失败应只记一行：%d（请求了 %d 次）", n, stopped["/users/me"])
	}
	if n := e.count(`SELECT COUNT(*) FROM netease_accounts WHERE label = '坏账号' AND session_state = 'error'
		AND last_error LIKE '%HTTP 502%'`); n != 1 {
		t.Fatal("保活检查的结果应记到账号上")
	}
	// 定时拉取用好账号刷新了作品列表：有一条刷新作品列表的拉取记录（系统发起）。
	if n := e.count(`SELECT COUNT(*) FROM sync_runs r JOIN netease_accounts a ON a.id = r.account_id
		WHERE r.kind = 'listings' AND a.label = '好账号' AND r.finished_at IS NOT NULL AND r.succeeded = 2 AND r.requested_by IS NULL`); n < 1 {
		t.Fatalf("定时拉取没有刷新作品列表：%s", logs.String())
	}
	out := logs.String()
	for _, want := range []string{"定时拉取已启动", "网易账号保活已启动", "已退出"} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志里没有 %q：%s", want, out)
		}
	}
	if n := strings.Count(out, "网易账号事件"); n != 1 {
		t.Fatalf("同样的保活失败只记一次日志：%d\n%s", n, out)
	}
	if strings.Contains(out, "level=ERROR") || strings.Contains(out, "serve-test-session") {
		t.Fatalf("日志：%s", out)
	}
}

// 业务服务都接上了审计回调：没有当前用户时（这里直接调用）按系统操作记，和修改在同一个事务里。
func TestBusinessServicesAreAudited(t *testing.T) {
	conn := dbtest.New(t)
	cat, fl, led := businessServices(conn)
	if cat.Audit == nil || fl.Audit == nil || led.Audit == nil || led.Catalog != cat || led.Flow != fl {
		t.Fatal("三个业务服务都要接上审计回调，账本要用同一个组件和流水服务")
	}
	ctx := context.Background()
	if _, err := cat.CreateMember(ctx, "甲", nil); err != nil {
		t.Fatal(err)
	}
	st := flow.DefaultSettings()
	st.DefaultIntervalMinutes = 10
	if err := fl.SaveSettings(ctx, st, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := led.CreatePeriod(ctx, 2026, 11, nil); err != nil {
		t.Fatal(err)
	}
	var n int
	err := conn.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE username = 'system' AND ip = 'server'
		AND action IN ('members.created', 'sync.settings_updated', 'income.period_created')`).Scan(&n)
	if err != nil || n != 3 {
		t.Fatalf("审计行：%d, %v", n, err)
	}
}

func TestServeWithoutFrontendOnlyServesTheAPI(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run("", "init").wantOK(t)
	base, stop, logs := startServe(t)
	if res, _ := httpDo(t, http.MethodGet, base+"/api/health", "", nil); res.StatusCode != http.StatusOK {
		t.Fatalf("健康检查：%d", res.StatusCode)
	}
	if res, _ := httpDo(t, http.MethodGet, base+"/", "", nil); res.StatusCode != http.StatusNotFound {
		t.Fatalf("没有前端时页面应 404：%d", res.StatusCode)
	}
	if code := stop(); code != exitOK || !strings.Contains(logs.String(), "没有前端文件，只提供接口") {
		t.Fatalf("退出码 %d：%s", code, logs.String())
	}
}

// 上传的暂存目录：服务启动时自己建（数据目录下的 uploads 和 uploads/tmp），开始接请求之前把上次异常退出留下的东西收拾掉
// （库里没有对应行的正式文件、没有会话的临时文件），记一行。
func TestServeCreatesAndRecoversUploads(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run("", "init").wantOK(t)
	orphan := filepath.Join(e.dir, "uploads", "5", "9")
	temp := filepath.Join(e.dir, "uploads", "tmp", strings.Repeat("ab", 32))
	for _, p := range []string{orphan, temp} {
		if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	_, stop, logs := startServe(t)
	for _, p := range []string{orphan, temp} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Fatalf("%s 应已删掉：%v", p, err)
		}
	}
	if info, err := os.Stat(filepath.Join(e.dir, "uploads", "tmp")); err != nil || !info.IsDir() {
		t.Fatalf("uploads/tmp：%v", err)
	}
	if code := stop(); code != exitOK || !strings.Contains(logs.String(), "orphan_files=1") ||
		!strings.Contains(logs.String(), "orphan_temps=1") || !strings.Contains(logs.String(), "upload_sessions=0") {
		t.Fatalf("退出码 %d：%s", code, logs.String())
	}
}

func TestServeFailsLoudly(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run("", "init").wantOK(t)
	t.Setenv("ARRIS_FRONTEND_DIST", filepath.Join(e.dir, "no-such-dir"))
	e.run("", "serve").wantFail(t, exitError, "打开前端目录")

	// 前端目录不完整（缺清单）。
	dist := writeDist(t)
	if err := os.Remove(filepath.Join(dist, ".vite", "manifest.json")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("ARRIS_FRONTEND_DIST", dist)
	e.run("", "serve").wantFail(t, exitError, "manifest")

	// 配置写错了。
	t.Setenv("ARRIS_FRONTEND_DIST", "")
	t.Setenv("ARRIS_COOKIE_SECURE", "maybe")
	e.run("", "serve").wantFail(t, exitError, "ARRIS_COOKIE_SECURE")

	// 端口被占用。
	t.Setenv("ARRIS_COOKIE_SECURE", "")
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	t.Setenv("ARRIS_LISTEN", ln.Addr().String())
	e.run("", "serve").wantFail(t, exitError, "监听")
}
