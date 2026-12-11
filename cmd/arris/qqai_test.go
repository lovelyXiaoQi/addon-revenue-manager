package main

import (
	"context"
	"crypto/x509"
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
	"testing"

	"arris/internal/qqai"
	"arris/internal/qqchan"
	"arris/internal/qqcmd"
)

// 模糊指令识别接进服务：它的 API 密钥被服务器密钥的核对、db-check、reset-encrypted 覆盖到；serve 把同一个识别器接到群内
// 指令上。全程不出网（模型服务是本机的假服务，解析、拨号、根证书由 tuneQQAI 接过去）。

const (
	cliAIBase = "https://llm.example.com/v1"
	cliAIKey  = "sk-CLI-MARKED-AI-KEY-4d2"
)

// addQQAI 放一份启用着、测试通过的模糊指令识别配置，API 密钥（连同地址）用 key 加密。
func (e *cliEnv) addQQAI(key string) {
	e.t.Helper()
	raw, _ := json.Marshal(map[string]string{"base_url": cliAIBase, "api_key": cliAIKey})
	e.exec(`INSERT INTO qq_ai (id, revision, profile, enabled, base_url, model, key_enc, test_at, test_ok, test_code, test_revision,
		test_profile, passed_profile, updated_at) VALUES (1, 1, 1, 1, ?, 'deepseek-flash', ?, 0, 1, 'ok', 1, 1, 1, 0)`,
		cliAIBase, seal(e.t, key, string(raw), qqai.PurposeKey))
}

// API 密钥是用服务器密钥加密的：db-check 对得上是 key=match，换一把密钥是 5、serve 拒绝启动并说到它；密钥确实找不回来时
// reset-encrypted 清掉它、停用模糊指令识别（地址和模型留着，配置换代：要重新测试），审计里有条数；之后服务起得来。
func TestKeyCheckCoversQQAI(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run("", "init").wantOK(t)
	e.addQQAI(testSecretKey)
	e.run("", "db-check").wantCode(t, dbCheckOK, okLine(t, latestSchema(t), "match"), "")
	t.Setenv("ARRIS_SECRET_KEY", otherSecretKey)
	r := e.run("", "db-check").wantCode(t, dbCheckKeyWrong, "", "核对了 1 条，一条都解不开")
	if strings.Contains(r.stderr, cliAIKey) {
		t.Fatal("输出里不该有 API 密钥")
	}
	e.run("", "serve").wantFail(t, exitError, "模糊指令识别的 API 密钥")

	t.Setenv("ARRIS_SECRET_KEY", "")
	r = e.run("", "reset-encrypted").wantOK(t)
	for _, want := range []string{"模糊指令识别的 API 密钥：1 条", "模糊指令识别的 API 密钥清掉、模糊指令识别停用", "什么都没改"} {
		if !strings.Contains(r.stdout, want) {
			t.Fatalf("输出里应有 %q：%s", want, r.stdout)
		}
	}
	if e.count(`SELECT COUNT(*) FROM qq_ai WHERE key_enc IS NOT NULL AND enabled = 1`) != 1 {
		t.Fatal("不加 --yes 不该改")
	}
	r = e.run("", "reset-encrypted", "--yes").wantOK(t)
	if !strings.Contains(r.stdout, "、模糊指令识别的 API 密钥（模糊指令识别已停用）。") {
		t.Fatalf("输出：%s", r.stdout)
	}
	if e.count(`SELECT COUNT(*) FROM qq_ai WHERE key_enc IS NULL AND enabled = 0 AND profile = 2 AND revision = 2 AND passed_profile = 1
		AND base_url = ? AND model = 'deepseek-flash'`, cliAIBase) != 1 {
		t.Fatal("密钥应已清掉、停用、配置换代，地址和模型留着")
	}
	if e.count(`SELECT COUNT(*) FROM audit_log WHERE action = 'cli.encrypted_data_reset'
		AND detail = '{"users":0,"netease_accounts":0,"notify_channels":0,"qq_bot":0,"qq_sessions":0,"qq_ai":1}'`) != 1 {
		t.Fatal("审计 cli.encrypted_data_reset")
	}
	_, stop, logs := startServe(t)
	if code := stop(); code != exitOK || !e.keyFileExists() {
		t.Fatalf("清掉后应能启动：%d\n%s", code, logs.String())
	}
}

// serve 把模糊指令识别接到群内指令上：字典认不出来的说法交给它（带着保存的密钥、发到保存的地址），认出来的指令照常执行；
// 日志里没有密钥。
func TestServeWiresTheRecognizer(t *testing.T) {
	e := newCLIEnv(t)
	t.Setenv("ARRIS_LISTEN", "127.0.0.1:0")
	e.run("", "init").wantOK(t)
	e.addQQAI(testSecretKey)
	e.exec(`INSERT INTO users (id, username, display_name, password_hash, must_change_password, created_at, updated_at)
		VALUES (50, 'qq-user', 'Q', 'h', 0, 0, 0)`)
	e.exec(`INSERT INTO user_roles (user_id, role_id) SELECT 50, id FROM roles WHERE name = 'member'`)
	e.exec(`INSERT INTO qq_bindings (app_id, scene, group_id, openid, user_id, nickname, created_at) VALUES ('app', 'group', 'g', 's', 50, '', 0)`)

	var mu sync.Mutex
	var auths []string
	fake := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		auths = append(auths, r.Method+" "+r.URL.Path+" "+r.Header.Get("Authorization"))
		mu.Unlock()
		_, _ = io.Copy(io.Discard, r.Body)
		w.Header().Set("Content-Type", "application/json")
		_, _ = io.WriteString(w, `{"choices":[{"index":0,"finish_reason":"stop","message":{"role":"assistant",`+
			`"content":"{\"intent\":\"flow\"}"}}]}`)
	}))
	fake.Config.ErrorLog = log.New(io.Discard, "", 0)
	fake.StartTLS()
	defer fake.Close()
	public := netip.MustParseAddr("93.184.215.14")
	var cmds qqchan.Commands
	_, stop, logs := startServe(t, func(a *app) {
		a.tuneQQAI = func(ai *qqai.Service) {
			ai.Resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
				if host != "llm.example.com" {
					return nil, errors.New("测试里只解析假服务的域名")
				}
				return []netip.Addr{public}, nil
			}
			ai.Dial = func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
				if addr.Addr() != public {
					return nil, errors.New("测试里只拨假服务")
				}
				var d net.Dialer
				return d.DialContext(ctx, "tcp", fake.Listener.Addr().String())
			}
			pool := x509.NewCertPool()
			pool.AddCert(fake.Certificate())
			ai.RootCAs = pool
		}
		a.tuneQQ = func(d *qqchan.Deps) { cmds = d.Commands }
	})
	res, err := cmds.Handle(context.Background(), qqcmd.Message{AppID: "app", Scene: qqcmd.SceneGroup, GroupID: "g", SenderID: "s",
		Text: "今儿一共出了多少单呀"})
	if err != nil || !res.Recognized || res.Command != qqcmd.KindFlow || !strings.HasPrefix(res.Reply, "今日流水 ") {
		t.Fatalf("识别：%+v %v", res, err)
	}
	mu.Lock()
	got := append([]string(nil), auths...)
	mu.Unlock()
	if len(got) != 1 || got[0] != "POST /v1/chat/completions Bearer "+cliAIKey {
		t.Fatalf("应发一次、带保存的密钥：%v", got)
	}
	if code := stop(); code != exitOK {
		t.Fatalf("退出码 %d：%s", code, logs.String())
	}
	if strings.Contains(logs.String(), cliAIKey) || strings.Contains(logs.String(), "MARKED") {
		t.Fatalf("日志里不该有密钥：%s", logs.String())
	}
}
