package accounts

import (
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"arris/internal/flow"
	"arris/internal/netease"
)

// 后台兜底：调网易、解析回复、自动重新登录时 panic 了，按网易出错处理（拉取记成那一件失败，账号级检查记到账号上，
// 自动重新登录按失败进冷却），账号的锁照常放开，服务不退出；日志里有位置和堆栈，没有 panic 的值。

// panickyTransport 在请求路径含 path、并且 Cookie 里有 cookie（为空时不看）时 panic，值里带着像 Cookie、邮箱的文字。
type panickyTransport struct {
	rt     http.RoundTripper
	mu     sync.Mutex
	path   string
	cookie string
}

func (p *panickyTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	p.mu.Lock()
	path, cookie := p.path, p.cookie
	p.mu.Unlock()
	if path != "" && strings.Contains(r.URL.Path, path) && (cookie == "" || strings.Contains(r.Header.Get("Cookie"), cookie)) {
		panic("解析出错：Cookie " + r.Header.Get("Cookie") + " 邮箱 " + testEmail)
	}
	return p.rt.RoundTrip(r)
}

func (p *panickyTransport) set(path, cookie string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.path, p.cookie = path, cookie
}

type logBuffer struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *logBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *logBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func (h *harness) panicky() (*panickyTransport, *logBuffer) {
	p := &panickyTransport{rt: h.m.Client.HTTP.Transport}
	h.m.Client.HTTP.Transport = p
	logs := &logBuffer{}
	h.m.Log = slog.New(slog.NewTextHandler(logs, nil))
	return p, logs
}

func wantGuardLog(t *testing.T, logs, where string) {
	t.Helper()
	for _, want := range []string{"level=ERROR", "where=" + where, "stack="} {
		if !strings.Contains(logs, want) {
			t.Fatalf("日志里应有 %q：\n%s", want, logs)
		}
	}
	for _, bad := range []string{"NTES_SESS", testEmail, "pasted-"} {
		if strings.Contains(logs, bad) {
			t.Fatalf("日志里不该有 %q：\n%s", bad, logs)
		}
	}
}

// 拉取时 panic：这一次按网易出错（502 netease_error）返回，不算账号不可用、不改账号状态；锁放开，下一次照常。
func TestPanicWhileFetchingIsAnError(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	p, logs := h.panicky()
	p.set("/incomes/", "")
	_, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-19", "2026-11-20")
	if err == nil || errors.Is(err, flow.ErrAccountUnavailable) || codeOf(t, err) != "netease_error" || !strings.Contains(err.Error(), "程序错误") {
		t.Fatalf("%v", err)
	}
	if s := h.stored(id); s.state != StateOK {
		t.Fatalf("拉取的失败不记到账号上：%+v", s)
	}
	p.set("", "")
	if _, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-19", "2026-11-20"); err != nil {
		t.Fatalf("锁应已放开、照常能拉：%v", err)
	}
	wantGuardLog(t, logs.String(), "调用网易")
}

// 保活时某个账号 panic：它记成检查出错（last_error 是程序错误的说明、发 keepalive_failed），另一个账号照常检查。
func TestPanicWhileKeepingAliveOneAccount(t *testing.T) {
	h := newHarness(t)
	a1 := h.withCookie("账号 1", "pasted-1")
	a2 := h.withCookie("账号 2", "pasted-2")
	h.m.KeepAliveIdle = 0
	p, logs := h.panicky()
	p.set("/users/me", "pasted-1")
	if err := h.m.KeepAlive(h.ctx); err != nil { // 网易这边的失败记在账号上，不算 KeepAlive 出错
		t.Fatal(err)
	}
	if s := h.stored(a1); s.state != StateError || !strings.Contains(s.lastError, "程序错误") {
		t.Fatalf("%+v", s)
	}
	if s := h.stored(a2); s.state != StateOK {
		t.Fatalf("另一个账号照常：%+v", s)
	}
	if got := kinds(h.takeEvents()); !slices.Equal(got, []string{EventKeepAliveFailed}) {
		t.Fatalf("事件：%v", got)
	}
	if len(h.f.find("/users/me")) != 1 {
		t.Fatalf("账号 2 照常查了：%v", h.f.names())
	}
	wantGuardLog(t, logs.String(), "调用网易")
}

// 自动重新登录时 panic：按这次重新登录失败算（标失效、进冷却、发 auto_relogin_failed），不让服务退出。
func TestPanicWhileReloggingIn(t *testing.T) {
	h := newHarness(t)
	id := h.withLogin("账号 1")
	h.f.revokeAll() // 网易说会话失效
	p, logs := h.panicky()
	p.set("/dl/zj/mail/", "")
	_, err := h.m.ListItems(h.ctx, id, "pe")
	if !errors.Is(err, flow.ErrAccountUnavailable) || !strings.Contains(err.Error(), "程序错误") {
		t.Fatalf("%v", err)
	}
	if s := h.stored(id); s.state != StateExpired || !strings.Contains(s.lastError, "自动重新登录失败") {
		t.Fatalf("%+v", s)
	}
	if got := kinds(h.takeEvents()); !slices.Equal(got, []string{EventSessionExpired, EventAutoReloginFailed}) {
		t.Fatalf("事件：%v", got)
	}
	// 冷却期内不再试（不会每一轮再崩一次）
	h.f.reset()
	if _, err := h.m.ListItems(h.ctx, id, "pe"); !errors.Is(err, flow.ErrAccountUnavailable) || len(h.f.allCalls()) != 0 {
		t.Fatalf("%v %v", err, h.f.names())
	}
	wantGuardLog(t, logs.String(), "自动重新登录")
	_ = netease.ErrNotLoggedIn
}
