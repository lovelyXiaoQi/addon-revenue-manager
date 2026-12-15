package main

import (
	"context"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/config"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
	"arris/internal/iam"
	"arris/internal/promotions"
	"arris/internal/secret"
	"arris/internal/submissions"
)

// serve 的后台定时任务的兜底：某一轮、某一项 panic 了，记一行 ERROR（位置和堆栈，没有 panic 的值），下一轮、别的项照常。

const panicSecret = "Cookie: NTES_SESS=secret-session; someone@example.com"

type safeLog struct {
	mu sync.Mutex
	b  strings.Builder
}

func (l *safeLog) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *safeLog) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

func wantGuarded(t *testing.T, logs, where string) {
	t.Helper()
	if !strings.Contains(logs, "level=ERROR") || !strings.Contains(logs, where) || !strings.Contains(logs, "stack=") {
		t.Fatalf("日志里应有 %q 的兜底记录：\n%s", where, logs)
	}
	if strings.Contains(logs, "NTES_SESS") || strings.Contains(logs, "someone@") {
		t.Fatalf("日志里不该有 panic 的值：\n%s", logs)
	}
}

// 保活某一轮 panic、保活之后看账号列表 panic：循环接着跑。
func TestKeepAliveLoopSurvivesPanics(t *testing.T) {
	logs := &safeLog{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	var keeps, afters atomic.Int32
	keep := func(context.Context) error {
		if keeps.Add(1) == 1 {
			panic(panicSecret)
		}
		return nil
	}
	after := func(context.Context) {
		if afters.Add(1) == 1 {
			var m map[string]int
			m["x"]++
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		keepAliveLoop(ctx, keep, after, 10*time.Millisecond, log)
		close(done)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for keeps.Load() < 3 || afters.Load() < 2 {
		if time.Now().After(deadline) {
			t.Fatalf("panic 之后循环没接着跑：keep %d 次，after %d 次", keeps.Load(), afters.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	wantGuarded(t, logs.String(), "网易账号保活")
	wantGuarded(t, logs.String(), "保活之后看一眼账号列表")
}

// 定时任务（清理验证码挑战）某一次 panic：下一次照常。
func TestTickLoopSurvivesPanics(t *testing.T) {
	logs := &safeLog{}
	var n atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() {
		tickLoop(ctx, 10*time.Millisecond, "清理验证码挑战", slog.New(slog.NewTextHandler(logs, nil)), func() {
			if n.Add(1) == 1 {
				panic(panicSecret)
			}
		})
		close(done)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for n.Load() < 3 {
		if time.Now().After(deadline) {
			t.Fatalf("只跑了 %d 次", n.Load())
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	<-done
	wantGuarded(t, logs.String(), "清理验证码挑战")
}

// 定期清理里有一项 panic（这里让通知那一项碰到空指针）：别的项照常清理、照常记"定期清理"。
func TestPruneSurvivesAPanickingPart(t *testing.T) {
	conn := dbtest.New(t)
	box, err := secret.New("serve-guard-test-secret-key-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	logs := &safeLog{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	subs := submissions.New(conn, t.TempDir())
	t.Cleanup(func() { subs.Close() }) // 先于临时目录的清理：Windows 上开着的目录删不掉
	prune(context.Background(), iam.New(conn, box, config.Config{}), flow.NewStore(conn), nil, subs, &promotions.Store{DB: conn, Now: time.Now}, log)
	out := logs.String()
	wantGuarded(t, out, "定期清理 notifications")
	if !strings.Contains(out, "msg=定期清理") || !strings.Contains(out, "sessions=0") || !strings.Contains(out, "sync_runs=0") ||
		!strings.Contains(out, "upload_sessions=0") || !strings.Contains(out, "promotion_images=0") {
		t.Fatalf("别的项照常清理：\n%s", out)
	}
}

// 记网易账号事件时某一条 panic：这一条不记，后面的照常写进审计。
func TestEventAuditSurvivesAPanic(t *testing.T) {
	conn := dbtest.New(t)
	logs := &safeLog{}
	a := newEventAudit(conn, slog.New(slog.NewTextHandler(logs, nil)))
	a.reported = nil // 写保活失败那一条时往 nil map 里写：panic
	go a.run()
	a.OnEvent(accounts.Event{Kind: accounts.EventKeepAliveFailed, AccountID: 1, Label: "账号 1", Message: panicSecret, At: 1})
	a.OnEvent(accounts.Event{Kind: accounts.EventSessionExpired, AccountID: 1, Label: "账号 1", Message: "网易登录已失效", At: 2})
	a.stop()
	var n int
	if err := conn.QueryRow(`SELECT COUNT(*) FROM audit_log WHERE action = 'netease.session_expired'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("后面那条照常记：%d %v", n, err)
	}
	wantGuarded(t, logs.String(), "记网易账号事件")
}
