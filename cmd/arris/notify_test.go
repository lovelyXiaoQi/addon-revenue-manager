package main

import (
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/netease"
	"arris/internal/notify"
	"arris/internal/secret"
)

// 通知接进服务：渠道的凭据被服务器密钥的核对和 reset-encrypted 覆盖到；serve 里通知的后台任务在跑、退出时停下；
// 账号管理器的事件既写审计、也产生通知，发到（本机的假）飞书。

// 测试用的飞书凭据（编造的）：不能出现在日志里。
const (
	cliNotifyToken  = "c0ffee00-1111-4222-8333-944455556666"
	cliNotifySecret = "cli-Notify-Secret-5150"
)

// addChannel 放一个用 key 加密了地址和签名密钥的飞书渠道（像在通知设置里配过那样），订全部类别。
func (e *cliEnv) addChannel(key string) {
	e.t.Helper()
	config := `{"webhook_url":"https://open.feishu.cn/open-apis/bot/v2/hook/` + cliNotifyToken + `","secret":"` + cliNotifySecret + `"}`
	var cats []string
	for _, c := range notify.Categories() {
		cats = append(cats, c.Key)
	}
	raw, _ := json.Marshal(cats)
	e.exec(`INSERT INTO notify_channels (type, name, is_active, categories, config_enc, created_at, updated_at)
		VALUES ('feishu', '团队群', 1, ?, ?, 0, 0)`, string(raw), seal(e.t, key, config, notify.PurposeChannel))
}

// addAccountWithSession 放一个保存了网易会话（Cookie 只有一个编造的 NTES_SESS）、登录正常的账号。
func (e *cliEnv) addAccountWithSession(label string) {
	e.t.Helper()
	box, err := secret.New(testSecretKey)
	if err != nil {
		e.t.Fatal(err)
	}
	sess, err := netease.SessionFromCookieHeader("NTES_SESS=notify-test-session")
	if err != nil {
		e.t.Fatal(err)
	}
	plain, err := sess.MarshalJSON()
	if err != nil {
		e.t.Fatal(err)
	}
	sealed, err := box.Encrypt(plain, accounts.PurposeSession)
	if err != nil {
		e.t.Fatal(err)
	}
	e.exec(`INSERT INTO netease_accounts (label, cookies_enc, session_state, created_at, updated_at) VALUES (?, ?, 'ok', 0, 0)`, label, sealed)
}

// 库里只有通知渠道的配置是加密的：换了密钥、密钥丢了照样拒绝启动；密钥确实找不回来时 reset-encrypted 清掉它、停用渠道
// （名字和订阅的类别留着），之后服务起得来。
func TestKeyCheckCoversNotifyChannels(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "admin", "--password-stdin").wantOK(t)
	e.addChannel(testSecretKey)

	t.Setenv("ARRIS_SECRET_KEY", otherSecretKey)
	r := e.run("", "serve")
	r.wantFail(t, exitError, "解不开库里加密的数据")
	if !strings.Contains(r.stderr, "核对了 1 条，一条都解不开") || !strings.Contains(r.stderr, "通知渠道的地址和密钥") {
		t.Fatalf("应说清楚：%s", r.stderr)
	}
	t.Setenv("ARRIS_SECRET_KEY", "")
	e.run("", "serve").wantFail(t, exitError, "没有找到服务器密钥")
	if e.keyFileExists() {
		t.Fatal("库里有密文时不该生成新密钥")
	}
	t.Setenv("ARRIS_SECRET_KEY", testSecretKey)
	_, stop, logs := startServe(t)
	if code := stop(); code != exitOK {
		t.Fatalf("对的密钥应照常启动：%d\n%s", code, logs.String())
	}

	t.Setenv("ARRIS_SECRET_KEY", "")
	r = e.run("", "reset-encrypted").wantOK(t)
	for _, want := range []string{"通知渠道的地址和签名密钥：1 条", "通知渠道的 Webhook 地址和签名密钥清掉、渠道停用", "什么都没改"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("输出里应有 %q：%s", want, r.stdout)
		}
	}
	r = e.run("", "reset-encrypted", "--yes").wantOK(t)
	if !strings.Contains(r.stdout, "已清掉 0 个账号的双因素身份认证、0 个网易账号的凭据、1 个通知渠道的地址和签名密钥。现在可以启动服务了") {
		t.Fatalf("输出：%s", r.stdout)
	}
	if e.count(`SELECT COUNT(*) FROM notify_channels WHERE config_enc IS NULL AND is_active = 0 AND name = '团队群'
		AND categories LIKE '%"account"%'`) != 1 {
		t.Fatal("渠道的配置应已清掉、渠道停用，名字和类别留着")
	}
	if e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'cli.encrypted_data_reset'
		AND detail = '{"users":0,"netease_accounts":0,"notify_channels":1,"qq_bot":0,"qq_sessions":0}'`) != 1 {
		t.Fatal("审计 cli.encrypted_data_reset")
	}
	_, stop, logs = startServe(t)
	if code := stop(); code != exitOK || !e.keyFileExists() {
		t.Fatalf("清掉后应能启动：%d\n%s", code, logs.String())
	}
}

// "把飞书的请求改发到本机"的测试设置只能是本机地址，不然拒绝启动。
func TestServeRejectsANonLocalFeishuTestBase(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run("", "init").wantOK(t)
	for _, bad := range []string{"https://open.feishu.cn", "http://10.0.0.5:8080", "http://127.0.0.1:8080/open-apis"} {
		t.Setenv("ARRIS_FEISHU_TEST_BASE", bad)
		e.run("", "serve").wantFail(t, exitError, "环境变量 ARRIS_FEISHU_TEST_BASE")
	}
}

// fakeFeishu 是本机的假飞书群机器人：一律回答成功，记下收到的请求体。
type fakeFeishu struct {
	srv    *httptest.Server
	mu     sync.Mutex
	bodies []string
}

func newFakeFeishu(t *testing.T) *fakeFeishu {
	t.Helper()
	f := &fakeFeishu{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
		f.mu.Lock()
		f.bodies = append(f.bodies, r.URL.Path+" "+string(raw))
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"code":0,"msg":"success","data":{}}`)
	}))
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeFeishu) received() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.bodies...)
}

// serve 里通知在跑：网易说一个账号没登录 → 账号管理器报告"会话失效" → 审计里有一行，通知里有一条"登录已失效"，
// 发到了渠道配置的飞书（ARRIS_FEISHU_TEST_BASE 改发到本机的假飞书），签名验得过、带平台的链接；退出时停下。
func TestServeNotifiesAccountEvents(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	t.Setenv("ARRIS_PUBLIC_ORIGIN", "https://arris.example.com")
	feishu := newFakeFeishu(t)
	t.Setenv("ARRIS_FEISHU_TEST_BASE", feishu.srv.URL)
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "viewer", "--password-stdin").wantOK(t)
	e.addChannel(testSecretKey)
	// 真实的钟点可能落在安静时段里：这里关掉它（每日汇总也关掉），免得测试看钟点。
	e.exec(`INSERT INTO settings (key, value, updated_at) VALUES ('notify', '{"quiet_enabled":false,"quiet_from_hour":23,"quiet_to_hour":8,"digest_enabled":false,"digest_hour":10}', 0)`)
	box, err := secret.New(testSecretKey)
	if err != nil {
		t.Fatal(err)
	}
	sess, err := netease.SessionFromCookieHeader("NTES_SESS=notify-test-session")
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
	e.exec(`INSERT INTO netease_accounts (label, cookies_enc, session_state, created_at, updated_at) VALUES ('账号 1', ?, 'ok', 0, 0)`, sealed)
	nets := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized) // 网易：没登录
	}))
	defer nets.Close()

	_, stop, logs := startServe(t, func(a *app) {
		a.syncTick, a.keepAliveEvery = time.Hour, 20*time.Millisecond
		a.tuneAccounts = func(m *accounts.Manager) {
			m.Client = &netease.Client{HTTP: nets.Client(), APIBase: nets.URL, URSBase: nets.URL}
			m.MinInterval = 0
		}
		a.tuneNotify = func(n *notify.Service) {
			n.Gather, n.WatchEvery, n.DispatchEvery, n.SendGap = -1, 20*time.Millisecond, 20*time.Millisecond, -1
		}
	})
	deadline := time.Now().Add(20 * time.Second)
	for len(feishu.received()) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("20 秒内假飞书没收到通知：\n%s", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, logs.String())
	}
	got := feishu.received()
	time.Sleep(100 * time.Millisecond)
	if after := feishu.received(); len(after) != len(got) {
		t.Fatal("退出以后不该再发")
	}
	path, body, _ := strings.Cut(got[0], " ")
	var sent struct {
		Timestamp string `json:"timestamp"`
		Sign      string `json:"sign"`
	}
	if err := json.Unmarshal([]byte(body), &sent); err != nil {
		t.Fatal(err)
	}
	mac := hmac.New(sha256.New, []byte(sent.Timestamp+"\n"+cliNotifySecret))
	if path != "/open-apis/bot/v2/hook/"+cliNotifyToken || sent.Sign != base64.StdEncoding.EncodeToString(mac.Sum(nil)) {
		t.Fatalf("请求：%s", got[0])
	}
	for _, want := range []string{"组件管理平台｜网易账号登录已失效", "账号 1：网易登录已失效", "https://arris.example.com/system/accounts"} {
		if !strings.Contains(body, want) {
			t.Fatalf("消息里没有 %q：%s", want, body)
		}
	}
	if n := e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'netease.session_expired' AND target = '账号 1' AND username = 'system'`); n != 1 {
		t.Fatalf("账号管理器的事件应写审计：%d", n)
	}
	if n := e.count(`SELECT COUNT(*) FROM notifications n JOIN notify_deliveries d ON d.notification_id = n.id
		WHERE n.kind = 'account_expired' AND d.status = 'sent'`); n != 1 {
		t.Fatalf("应有一条发出去的登录失效通知：%d", n)
	}
	out := logs.String()
	for _, want := range []string{"通知已启动", "改发到本机的测试地址", "notifications=0", "已退出"} {
		if !strings.Contains(out, want) {
			t.Fatalf("日志里没有 %q：%s", want, out)
		}
	}
	if strings.Contains(out, cliNotifyToken) || strings.Contains(out, cliNotifySecret) || strings.Contains(out, "level=ERROR") {
		t.Fatalf("日志：%s", out)
	}
}

// fakeMailbox 是本机的假网易开发者平台：账号信息、空的作品列表、空的首页新闻、一个可以往里放消息的站内信箱；
// 记下每个请求的路径。
type fakeMailbox struct {
	srv   *httptest.Server
	mu    sync.Mutex
	mails []string // 每封一段 JSON，新的在前
	paths []string
}

func newFakeMailbox(t *testing.T) *fakeMailbox {
	t.Helper()
	f := &fakeMailbox{}
	f.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		f.paths = append(f.paths, r.URL.Path)
		mails := strings.Join(f.mails, ",")
		count := len(f.mails)
		f.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		switch path := r.URL.Path; {
		case path == "/users/me":
			_, _ = io.WriteString(w, `{"status":"ok","data":{"nickname":"测试","level":3}}`)
		case path == "/mailbox/":
			if r.URL.Query().Get("start") != "0" {
				mails, count = "", 0 // 测试里的信箱只有一页
			}
			_, _ = io.WriteString(w, `{"status":"ok","data":{"count":`+strconv.Itoa(count)+`,"unread_count":0,"mail":[`+mails+`]}}`)
		case path == "/square/news/":
			_, _ = io.WriteString(w, `{"status":"ok","data":{"count":0,"data":[]}}`)
		case strings.HasPrefix(path, "/items/categories/"):
			_, _ = io.WriteString(w, `{"status":"ok","data":{"count":0,"item":[]}}`)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(f.srv.Close)
	return f
}

// deliver 往信箱里放一封未读的信，时间是一分钟前（照网易的写法：微秒、+00:00）。不能写死日期：serve 拿真实的当前时间
// 判断信太旧（早于 7 天前）就不发，写死的日期过几天就成了"太旧"，测试跟着失败。
func (f *fakeMailbox) deliver(id, mailType, title string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	raw, _ := json.Marshal(title)
	at := time.Now().UTC().Add(-time.Minute).Format("2006-01-02T15:04:05.000000-07:00")
	f.mails = append([]string{`{"_id":"` + id + `","title":` + string(raw) + `,"mail_type":"` + mailType +
		`","have_read":false,"time":"` + at + `"}`}, f.mails...)
}

func (f *fakeMailbox) requested() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.paths...)
}

// serve 里看站内消息：启动后第一次看时信箱里已有的消息不发；之后新来的发到飞书（不推的类别不发）；只取列表、
// 从不打开消息；标题不进日志；退出时停下。
func TestServeNotifiesNewMailOnly(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	feishu := newFakeFeishu(t)
	t.Setenv("ARRIS_FEISHU_TEST_BASE", feishu.srv.URL)
	e.run(goodNewPassword+"\n", "user", "create", "alice", "--role", "viewer", "--password-stdin").wantOK(t)
	e.addChannel(testSecretKey)
	e.exec(`INSERT INTO settings (key, value, updated_at) VALUES ('notify', '{"quiet_enabled":false,"quiet_from_hour":23,"quiet_to_hour":8,"digest_enabled":false,"digest_hour":10}', 0)`)
	e.addAccountWithSession("账号 1")
	nets := newFakeMailbox(t)
	nets.deliver("6750a1b2c3d4e5f600000001", "important_notice", "启动前就有的重要通知")
	nets.deliver("6750a1b2c3d4e5f600000002", "system_notice", "启动前就有的公告")

	_, stop, logs := startServe(t, func(a *app) {
		a.syncTick, a.keepAliveEvery = time.Hour, time.Hour
		a.tuneAccounts = func(m *accounts.Manager) {
			m.Client = &netease.Client{HTTP: nets.srv.Client(), APIBase: nets.srv.URL, URSBase: nets.srv.URL}
			m.MinInterval = 0
		}
		a.tuneNotify = func(n *notify.Service) {
			n.Gather, n.WatchEvery, n.DispatchEvery, n.SendGap = -1, 20*time.Millisecond, 20*time.Millisecond, -1
			n.InboxEvery, n.MailEvery = 20*time.Millisecond, 20*time.Millisecond
		}
	})
	deadline := time.Now().Add(20 * time.Second)
	for e.count(`SELECT COUNT(*) FROM notify_mail_accounts WHERE baseline_at IS NOT NULL`) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("20 秒内没看站内消息：\n%s", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	nets.deliver("6750a1b2c3d4e5f600000003", "notify", "推广位申请结果")
	nets.deliver("6750a1b2c3d4e5f600000004", "income_notice", "发票信息有误，请重新提交")
	for len(feishu.received()) == 0 {
		if time.Now().After(deadline) {
			t.Fatalf("20 秒内假飞书没收到通知：\n%s", logs.String())
		}
		time.Sleep(10 * time.Millisecond)
	}
	time.Sleep(200 * time.Millisecond) // 再看几轮：不该再发
	if code := stop(); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, logs.String())
	}
	got := feishu.received()
	if len(got) != 1 {
		t.Fatalf("应只发一条：%q", got)
	}
	for _, want := range []string{"组件管理平台｜网易站内消息", "账号 1：【收益通知】发票信息有误，请重新提交"} {
		if !strings.Contains(got[0], want) {
			t.Fatalf("消息里没有 %q：%s", want, got[0])
		}
	}
	for _, not := range []string{"启动前就有", "推广位"} {
		if strings.Contains(got[0], not) {
			t.Fatalf("不该发 %q：%s", not, got[0])
		}
	}
	mailboxCalls := 0
	for _, p := range nets.requested() {
		if strings.HasPrefix(p, "/mailbox") && p != "/mailbox/" {
			t.Fatalf("不该打开消息：%s", p)
		}
		if p == "/mailbox/" {
			mailboxCalls++
		}
	}
	if mailboxCalls < 2 {
		t.Fatalf("应至少看了两轮：%v", nets.requested())
	}
	out := logs.String()
	if strings.Contains(out, "level=ERROR") || strings.Contains(out, "发票") || strings.Contains(out, "推广位") || strings.Contains(out, "启动前") {
		t.Fatalf("日志：%s", out)
	}
}
