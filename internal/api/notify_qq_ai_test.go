package api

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
	"strconv"
	"strings"
	"sync/atomic"
	"testing"

	"arris/internal/qqai"
)

// 通知设置里的模糊指令识别。识别器是真的 qqai.Service，模型服务是本机的假服务（TLS）：Resolve 把测试域名解析成一个公网地址
// （地址检查照常），Dial 接到本机，RootCAs 信任它的证书。密钥带 MARKED 字样，断言它不进回答、审计、日志。

const (
	aiHost = "llm.example.com"
	aiBase = "https://" + aiHost + "/v1"
	aiKey  = "sk-MARKED-API-KEY-31f9"
)

var aiPublicIP = netip.MustParseAddr("93.184.215.14")

type fakeAI struct {
	srv     *httptest.Server
	calls   atomic.Int64
	handler atomic.Value // func(http.ResponseWriter, *http.Request)
}

func newFakeAI(t *testing.T) *fakeAI {
	f := &fakeAI{}
	f.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.calls.Add(1)
		_, _ = io.Copy(io.Discard, r.Body)
		f.handler.Load().(func(http.ResponseWriter, *http.Request))(w, r)
	}))
	f.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	f.srv.StartTLS()
	t.Cleanup(f.srv.Close)
	f.answer(`{"intent":"flow"}`) // 第二版的回答：今天的流水
	return f
}

func (f *fakeAI) set(h func(http.ResponseWriter, *http.Request)) { f.handler.Store(h) }

func (f *fakeAI) answer(content string) {
	f.set(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{"choices": []any{map[string]any{"index": 0, "finish_reason": "stop",
			"message": map[string]any{"role": "assistant", "content": content}}}})
	})
}

// withQQAI 给 e 装上一个接到假服务上的识别器。
func (e *adminEnv) withQQAI() *fakeAI {
	e.t.Helper()
	f := newFakeAI(e.t)
	ai := qqai.New(e.conn, e.box)
	ai.Now = e.clock.Now
	ai.Resolve = func(_ context.Context, host string) ([]netip.Addr, error) {
		if host != aiHost {
			return nil, errors.New("测试里只解析假服务的域名")
		}
		return []netip.Addr{aiPublicIP}, nil
	}
	ai.Dial = func(ctx context.Context, addr netip.AddrPort) (net.Conn, error) {
		if addr.Addr() != aiPublicIP {
			return nil, errors.New("测试里只拨假服务")
		}
		var d net.Dialer
		return d.DialContext(ctx, "tcp", f.srv.Listener.Addr().String())
	}
	pool := x509.NewCertPool()
	pool.AddCert(f.srv.Certificate())
	ai.RootCAs = pool
	e.srv.deps.QQAI = ai
	return f
}

var qqAIViewKeys = []string{"configured", "revision", "enabled", "base_url", "model", "thinking", "token_param", "max_tokens",
	"timeout_seconds", "has_api_key", "tested", "updated_at", "last_test", "runtime", "counts"}

func (e *adminEnv) qqAI() qqAIView {
	e.t.Helper()
	var v qqAIView
	e.c.get("/api/notify/qq/ai").wantStatus(http.StatusOK).decode(&v)
	return v
}

// 权限：要 settings.notify；保存、测试要身份确认——没确认时库里什么都没变、没有出网。
func TestQQAIAccess(t *testing.T) {
	e := newAdminEnv(t)
	f := e.withQQAI()
	viewer := e.loggedIn(e.makeUser("viewer", userOpts{roles: []string{"viewer"}}))
	viewer.get("/api/notify/qq/ai").wantError(http.StatusForbidden, "forbidden")
	viewer.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 0}).wantError(http.StatusForbidden, "forbidden")
	viewer.post("/api/notify/qq/ai/test", map[string]any{"expected_revision": 0}).wantError(http.StatusForbidden, "forbidden")

	fresh := e.loggedIn(e.admin)
	fresh.get("/api/notify/qq/ai").wantStatus(http.StatusOK)
	body := map[string]any{"expected_revision": 0, "base_url": aiBase, "model": "deepseek-flash", "api_key": aiKey}
	fresh.do(http.MethodPut, "/api/notify/qq/ai", body).wantError(http.StatusForbidden, "reauth_required")
	if e.count(`SELECT COUNT(*) FROM qq_ai`) != 0 || e.count(`SELECT COUNT(*) FROM audit_log WHERE action LIKE 'settings.notify_qq_ai%'`) != 0 {
		t.Fatal("没确认时不该写")
	}
	e.c.do(http.MethodPut, "/api/notify/qq/ai", body).wantStatus(http.StatusOK)
	fresh.post("/api/notify/qq/ai/test", map[string]any{"expected_revision": 1}).wantError(http.StatusForbidden, "reauth_required")
	if f.calls.Load() != 0 || e.count(`SELECT COUNT(*) FROM qq_ai WHERE test_at IS NOT NULL`) != 0 {
		t.Fatal("没确认时不该出网、不该记结果")
	}
}

// 配置的整个流程：默认值；保存（密钥只说设没设）；版本冲突；启用要测试通过；测试的回答；改地址要重填密钥；审计只有字段名；
// 上游回显的密钥不进回答、审计、日志；测试的限次。
func TestQQAIConfigFlow(t *testing.T) {
	e := newAdminEnv(t)
	f := e.withQQAI()
	r := e.c.get("/api/notify/qq/ai").wantStatus(http.StatusOK)
	wantKeys(t, "模糊指令识别", r.body, qqAIViewKeys...)
	var raw map[string]json.RawMessage
	r.decode(&raw)
	wantKeys(t, "运行状态", raw["runtime"], "state", "code", "since", "until", "last_failure", "last_failure_at")
	wantKeys(t, "计数", raw["counts"], "calls", "recognized", "unrecognized", "failed", "filtered", "unavailable")
	v := e.qqAI()
	if v.Configured || v.Revision != 0 || v.Enabled || v.HasAPIKey || v.Tested || v.LastTest != nil || v.Thinking != "default" ||
		v.TokenParam != "max_tokens" || v.MaxTokens != 96 || v.TimeoutSeconds != 4 || v.Runtime.State != "off" || v.UpdatedAt != nil {
		t.Fatalf("没配置：%+v", v)
	}

	r = e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 0, "base_url": aiBase + "/", "model": "deepseek-flash",
		"api_key": aiKey, "thinking": "deepseek_disabled"}).wantStatus(http.StatusOK)
	if strings.Contains(string(r.body), aiKey) || strings.Contains(string(r.body), "MARKED") {
		t.Fatalf("回答里不该有密钥：%s", r.body)
	}
	r.decode(&v)
	if !v.Configured || v.Revision != 1 || v.BaseURL != aiBase || !v.HasAPIKey || v.Tested || v.Enabled || v.Thinking != "deepseek_disabled" {
		t.Fatalf("保存后：%+v", v)
	}
	e.wantAudit(e.admin, qqai.ActionUpdated, "", `{"created":true,"fields":["base_url","model","thinking"],"revision":1}`)
	e.wantAudit(e.admin, qqai.ActionKeyReplaced, "", `{"revision":1}`)

	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 0, "model": "x"}).
		wantError(http.StatusConflict, "qq_ai_revision_conflict")
	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 1, "enabled": true}).
		wantError(http.StatusConflict, "qq_ai_untested")
	e.c.post("/api/notify/qq/ai/test", map[string]any{"expected_revision": 2}).wantError(http.StatusConflict, "qq_ai_revision_conflict")
	if f.calls.Load() != 0 {
		t.Fatal("本地拦下的测试不该出网")
	}

	r = e.c.post("/api/notify/qq/ai/test", map[string]any{"expected_revision": 1}).wantStatus(http.StatusOK)
	wantKeys(t, "测试结果", r.body, "ok", "code", "upstream_status", "elapsed_ms", "revision")
	var res qqAITestResultView
	r.decode(&res)
	if !res.OK || res.Code != "ok" || res.UpstreamStatus == nil || *res.UpstreamStatus != 200 || res.Revision != 1 || f.calls.Load() != 1 {
		t.Fatalf("测试：%+v", res)
	}
	v = e.qqAI()
	if !v.Tested || v.LastTest == nil || !v.LastTest.OK || !v.LastTest.Current || v.Revision != 1 {
		t.Fatalf("测试之后：%+v %+v", v, v.LastTest)
	}
	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 1, "enabled": true}).wantStatus(http.StatusOK).decode(&v)
	if !v.Enabled || v.Revision != 2 || v.Runtime.State != "ok" {
		t.Fatalf("启用：%+v", v)
	}
	e.wantAudit(e.admin, qqai.ActionEnabled, "", `{"revision":2}`)

	// 改地址：要重填密钥或者清掉；两个都给不行；字段类型不对、多余的字段：400。
	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 2, "base_url": "https://api.deepseek.com"}).
		wantError(http.StatusBadRequest, "qq_ai_key_required")
	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 2, "api_key": aiKey, "clear_api_key": true}).
		wantError(http.StatusBadRequest, "bad_api_key")
	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 2, "base_url": "http://api.deepseek.com"}).
		wantError(http.StatusBadRequest, "bad_base_url")
	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 2, "max_tokens": 300}).
		wantError(http.StatusBadRequest, "bad_max_tokens")
	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 2, "max_tokens": "x"}).
		wantError(http.StatusBadRequest, "invalid_input")
	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 2, "prompt": "x"}).
		wantError(http.StatusBadRequest, "invalid_input")
	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"enabled": false}).wantError(http.StatusBadRequest, "invalid_input")

	// 改模型：自动停用、要重新测。
	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 2, "model": "deepseek-pro", "timeout_seconds": 6}).
		wantStatus(http.StatusOK).decode(&v)
	if v.Enabled || v.Tested || v.LastTest == nil || v.LastTest.Current || v.Revision != 3 || v.Runtime.State != "off" {
		t.Fatalf("改模型：%+v", v)
	}
	e.wantAudit(e.admin, qqai.ActionDisabled, "", `{"reason":"config_changed","revision":3}`)
	if got := e.lastAuditDetail(qqai.ActionUpdated); got != `{"fields":["model","timeout_seconds"],"revision":3}` {
		t.Fatalf("审计：%s", got)
	}

	// 上游回显密钥：回答、审计、日志里都只有本地的代号。
	f.set(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Echo", r.Header.Get("Authorization"))
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = io.WriteString(w, `{"error":{"message":"Incorrect API key provided: `+aiKey+`"}}`)
	})
	r = e.c.post("/api/notify/qq/ai/test", map[string]any{"expected_revision": 3}).wantStatus(http.StatusOK)
	r.decode(&res)
	if res.OK || res.Code != "auth" || res.UpstreamStatus == nil || *res.UpstreamStatus != 401 {
		t.Fatalf("鉴权失败：%+v", res)
	}
	v = e.qqAI()
	if v.LastTest == nil || v.LastTest.Code != "auth" || v.Runtime.State != "off" {
		t.Fatalf("鉴权失败之后：%+v", v)
	}
	var details strings.Builder
	rows, _ := e.conn.Query(`SELECT COALESCE(detail, '') FROM audit_log`)
	for rows.Next() {
		var d string
		_ = rows.Scan(&d)
		details.WriteString(d)
	}
	rows.Close()
	if all := string(r.body) + details.String() + e.logs.String(); strings.Contains(all, "MARKED") || strings.Contains(all, "Incorrect") ||
		strings.Contains(all, aiHost) {
		t.Fatalf("回答、审计、日志里不该有密钥、上游原文、地址：\n%s", all)
	}

	// 同一个管理员 10 分钟最多 3 次（上面已经测了 2 次）。
	e.c.post("/api/notify/qq/ai/test", map[string]any{"expected_revision": 3}).wantStatus(http.StatusOK)
	calls := f.calls.Load()
	r = e.c.post("/api/notify/qq/ai/test", map[string]any{"expected_revision": 3}).wantStatus(http.StatusTooManyRequests)
	var limited struct {
		Code       string `json:"code"`
		Detail     string `json:"detail"`
		RetryAfter int64  `json:"retry_after"`
	}
	r.decode(&limited)
	if limited.Code != "qq_ai_test_limited" || limited.Detail == "" || limited.RetryAfter < 1 ||
		r.header.Get("Retry-After") != strconv.FormatInt(limited.RetryAfter, 10) || f.calls.Load() != calls {
		t.Fatalf("限次：%s %v", r.body, r.header)
	}

	// 清密钥：不能启用。
	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 3, "clear_api_key": true}).wantStatus(http.StatusOK).decode(&v)
	if v.HasAPIKey {
		t.Fatalf("清密钥：%+v", v)
	}
	e.wantAudit(e.admin, qqai.ActionKeyCleared, "", `{"revision":4}`)
	e.c.do(http.MethodPut, "/api/notify/qq/ai", map[string]any{"expected_revision": 4, "enabled": true}).
		wantError(http.StatusConflict, "qq_ai_incomplete")
}

// 没装配识别器时（只有测试里会这样）接口回 503，不 panic。
func TestQQAINotWired(t *testing.T) {
	e := newAdminEnv(t)
	e.c.get("/api/notify/qq/ai").wantError(http.StatusServiceUnavailable, "qq_ai_unavailable")
}
