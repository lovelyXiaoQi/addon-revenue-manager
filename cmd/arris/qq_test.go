package main

import (
	"database/sql"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/notify"
	"arris/internal/qqbot"
	"arris/internal/qqchan"
)

// QQ 机器人接进服务：它的 AppSecret 和长连接的恢复点被服务器密钥的核对、reset-encrypted 覆盖到；serve 按库里的配置启动运行时、
// 退出时停下。全程不连腾讯（假的换凭证服务在本机）。

const (
	cliQQAppID   = "102000009"
	cliQQSecret  = "cli-QQ-App-Secret-77"
	cliQQSession = "cli-qq-session-SECRET"
)

// addQQBot 放一份用 key 加密了 AppSecret 的机器人配置（像在通知设置里保存过那样），和一个用 key 加密了的长连接恢复点。
func (e *cliEnv) addQQBot(key string, enabled bool) {
	e.t.Helper()
	e.exec(`INSERT INTO qq_bot (id, app_id, secret_enc, enabled, updated_at) VALUES (1, ?, ?, ?, 0)`, cliQQAppID,
		seal(e.t, key, cliQQSecret, notify.PurposeChannel), enabled)
	e.exec(`INSERT INTO qq_gateway (app_id, session_enc, seq, updated_at) VALUES (?, ?, 7, 0)`, cliQQAppID,
		seal(e.t, key, cliQQSession, qqchan.PurposeSession))
}

// AppSecret、恢复点是用服务器密钥加密的：db-check 对得上是 key=match，换一把密钥是 5；密钥确实找不回来时 reset-encrypted
// 清掉它们、停用机器人（AppID 留着），审计里有条数；之后服务起得来。
func TestKeyCheckCoversTheQQBot(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run("", "init").wantOK(t)
	e.addQQBot(testSecretKey, true)
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, latestSchema(t), "match"), "")
	t.Setenv("ARRIS_SECRET_KEY", otherSecretKey)
	r := e.run("", "db-check").wantCode(t, dbCheckKeyWrong, "", "核对了 2 条，一条都解不开")
	if strings.Contains(r.stderr, otherSecretKey) || strings.Contains(r.stderr, cliQQSecret) {
		t.Fatal("输出里不该有密钥和 AppSecret")
	}
	e.run("", "serve").wantFail(t, exitError, "QQ 机器人的 AppSecret")

	t.Setenv("ARRIS_SECRET_KEY", "")
	r = e.run("", "reset-encrypted").wantOK(t)
	for _, want := range []string{"QQ 机器人的 AppSecret：1 条", "QQ 长连接的恢复点：1 条", "QQ 机器人的 AppSecret 清掉、机器人停用", "什么都没改"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("输出里应有 %q：%s", want, r.stdout)
		}
	}
	r = e.run("", "reset-encrypted", "--yes").wantOK(t)
	if !strings.Contains(r.stdout, "、QQ 机器人的 AppSecret（机器人已停用）。") {
		t.Fatalf("输出：%s", r.stdout)
	}
	if e.count(`SELECT COUNT(*) FROM qq_bot WHERE secret_enc IS NULL AND enabled = 0 AND app_id = ?`, cliQQAppID) != 1 ||
		e.count(`SELECT COUNT(*) FROM qq_gateway WHERE session_enc IS NULL AND seq IS NULL`) != 1 {
		t.Fatal("AppSecret、恢复点应已清掉，机器人停用，AppID 留着")
	}
	if e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'cli.encrypted_data_reset'
		AND detail = '{"users":0,"netease_accounts":0,"notify_channels":0,"qq_bot":1,"qq_sessions":1}'`) != 1 {
		t.Fatal("审计 cli.encrypted_data_reset")
	}
	_, stop, logs := startServe(t)
	if code := stop(); code != exitOK || !e.keyFileExists() {
		t.Fatalf("清掉后应能启动：%d\n%s", code, logs.String())
	}
}

// fakeQQToken 是本机的假换凭证服务：一律回答"AppID 或 AppSecret 不对"（腾讯的 100016），并记下收到的请求。
type fakeQQToken struct {
	mu     sync.Mutex
	bodies []string
}

func (f *fakeQQToken) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, _ := io.ReadAll(r.Body)
	f.mu.Lock()
	f.bodies = append(f.bodies, r.URL.Path+" "+string(body))
	f.mu.Unlock()
	io.WriteString(w, `{"code":100016,"message":"invalid appid or secret"}`)
}

func (f *fakeQQToken) seen() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.bodies...)
}

// serve 按库里的配置启动 QQ 机器人的运行时：启用了的机器人去换凭证（这里换到本机的假服务，回答凭据不对），长连接进终态、
// 记进库里；服务照常运行、照常退出；日志里没有 AppSecret。没启用时不连。
func TestServeRunsTheQQBot(t *testing.T) {
	for _, enabled := range []bool{false, true} {
		t.Run(map[bool]string{false: "停用", true: "启用"}[enabled], func(t *testing.T) {
			e := newCLIEnv(t)
			t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
			e.run("", "init").wantOK(t)
			e.addQQBot(testSecretKey, enabled)
			fake := &fakeQQToken{}
			srv := httptest.NewServer(fake)
			defer srv.Close()
			base, stop, logs := startServe(t, func(a *app) {
				a.tuneQQ = func(d *qqchan.Deps) {
					d.NewClient = func(appID, secret string) *qqbot.Client {
						c := qqbot.New(appID, secret)
						c.HTTP = srv.Client()
						c.APIBase, c.TokenURL = srv.URL, srv.URL+"/app/getAppAccessToken"
						return c
					}
				}
			})
			res, _ := httpDo(t, http.MethodGet, base+"/api/health", "", nil)
			if res.StatusCode != http.StatusOK {
				t.Fatalf("健康检查：%d", res.StatusCode)
			}
			var terminal sql.NullString
			if enabled {
				deadline := time.Now().Add(10 * time.Second)
				for !terminal.Valid && time.Now().Before(deadline) {
					conn := e.open()
					_ = conn.QueryRow(`SELECT terminal FROM qq_gateway WHERE app_id = ?`, cliQQAppID).Scan(&terminal)
					conn.Close()
					time.Sleep(20 * time.Millisecond)
				}
				if !terminal.Valid || !strings.Contains(terminal.String, "100016") {
					t.Fatalf("凭据不对应记成终态：%v\n%s", terminal, logs.String())
				}
				if got := fake.seen(); len(got) == 0 || !strings.HasPrefix(got[0], "/app/getAppAccessToken") {
					t.Fatalf("应去换凭证：%v", got)
				}
			}
			if code := stop(); code != exitOK {
				t.Fatalf("退出码 %d：%s", code, logs.String())
			}
			if !enabled && len(fake.seen()) != 0 {
				t.Fatalf("停用时不该连：%v", fake.seen())
			}
			if out := logs.String(); strings.Contains(out, cliQQSecret) || strings.Contains(out, cliQQSession) {
				t.Fatalf("日志里不该有 AppSecret、恢复点：%s", out)
			}
			if enabled && !strings.Contains(logs.String(), "QQ 机器人已启动") {
				t.Fatalf("日志：%s", logs.String())
			}
		})
	}
}
