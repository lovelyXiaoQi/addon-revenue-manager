package main

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/db/dbtest"
)

func newTestEvents(t *testing.T) (*eventAudit, *sql.DB, *syncBuffer) {
	t.Helper()
	conn := dbtest.New(t)
	logs := &syncBuffer{}
	a := startEventAudit(conn, slog.New(slog.NewTextHandler(logs, nil)))
	t.Cleanup(a.stop) // 在关库之前
	return a, conn, logs
}

// eventRows 是审计表里网易账号事件的行："用户名 来源 动作 对象 详情 时间"。
func eventRows(t *testing.T, conn *sql.DB) []string {
	t.Helper()
	rows, err := conn.Query(`SELECT COALESCE(username, ''), COALESCE(ip, ''), action, COALESCE(target, ''), COALESCE(detail, ''),
		created_at, user_id IS NULL FROM audit_log WHERE action LIKE 'netease.%' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var user, ip, action, target, detail string
		var at int64
		var noUser bool
		if err := rows.Scan(&user, &ip, &action, &target, &detail, &at, &noUser); err != nil {
			t.Fatal(err)
		}
		if !noUser {
			t.Fatalf("系统操作不该有账号 id：%s", action)
		}
		out = append(out, fmt.Sprintf("%s %s %s %s %s %d", user, ip, action, target, detail, at))
	}
	return out
}

// 账号管理器报告的事件按系统操作记：动作 netease.<种类>，对象是账号名称，详情是事件本身，时间是事件的时间。
func TestEventAuditRecordsSystemEvents(t *testing.T) {
	a, conn, logs := newTestEvents(t)
	a.OnEvent(accounts.Event{Kind: accounts.EventSessionExpired, AccountID: 1, Label: "账号 1", Message: "网易登录已失效（保活检查时发现）", At: 1_800_000_000})
	a.OnEvent(accounts.Event{Kind: accounts.EventAutoReloginFailed, AccountID: 1, Label: "账号 1", Message: "网易账号或密码错误",
		Ret: 413, At: 1_800_000_002})
	a.OnEvent(accounts.Event{Kind: accounts.EventAutoRelogin, AccountID: 2, Label: "账号 2", Message: "已用保存的密码自动重新登录", At: 1_800_000_003})
	a.stop() // 写完队列里的
	got := eventRows(t, conn)
	want := []string{
		`system server netease.session_expired 账号 1 {"kind":"session_expired","account_id":1,"label":"账号 1","message":"网易登录已失效（保活检查时发现）","at":1800000000} 1800000000`,
		`system server netease.auto_relogin_failed 账号 1 {"kind":"auto_relogin_failed","account_id":1,"label":"账号 1","message":"网易账号或密码错误","ret":413,"at":1800000002} 1800000002`,
		`system server netease.auto_relogin 账号 2 {"kind":"auto_relogin","account_id":2,"label":"账号 2","message":"已用保存的密码自动重新登录","at":1800000003} 1800000003`,
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("审计：\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if out := logs.String(); strings.Count(out, "网易账号事件") != 3 || !strings.Contains(out, "level=WARN") || !strings.Contains(out, "level=INFO") {
		t.Fatalf("每个事件一行日志（重新登录成功是 INFO，其余 WARN）：%s", out)
	}
	// 停下以后再来的不记，也不卡住。
	a.OnEvent(accounts.Event{Kind: accounts.EventSessionExpired, AccountID: 3, Label: "账号 3", At: 1})
	if n := len(eventRows(t, conn)); n != 3 {
		t.Fatalf("停下以后：%d", n)
	}
}

// 保活失败每一轮都会报：同一个账号同一个原因只记第一次；原因变了、别的账号、恢复正常之后、报了别的事件之后，照记。
func TestEventAuditDoesNotRepeatKeepAliveFailures(t *testing.T) {
	a, conn, logs := newTestEvents(t)
	fail := func(account int64, message string) {
		a.OnEvent(accounts.Event{Kind: accounts.EventKeepAliveFailed, AccountID: account, Label: fmt.Sprintf("账号 %d", account),
			Message: message, At: 1_800_000_000})
	}
	timeout, http502 := "连接网易开发者平台失败：请求超时", "网易开发者平台请求失败（HTTP 502）"
	for range 5 { // 网易连不上的这几轮
		fail(1, timeout)
	}
	fail(1, http502) // 原因变了
	fail(1, timeout) // 又回到原来的原因：这次出问题以来记过了
	fail(2, timeout) // 别的账号
	// 一轮保活之后：账号 1 恢复正常了，账号 2 还没有。
	a.noteHealthy(context.Background(), func(context.Context) ([]accounts.Account, error) {
		return []accounts.Account{{ID: 1, SessionState: accounts.StateOK}, {ID: 2, SessionState: accounts.StateError}}, nil
	})
	fail(1, timeout) // 恢复之后又坏了
	fail(2, timeout) // 还是那个问题
	a.OnEvent(accounts.Event{Kind: accounts.EventSessionExpired, AccountID: 2, Label: "账号 2", Message: "网易登录已失效", At: 1_800_000_000})
	fail(2, timeout) // 状态变过了，重新算
	a.stop()

	var got []string
	for _, row := range eventRows(t, conn) {
		f := strings.Fields(row)
		got = append(got, f[2]+" "+f[3]+" "+f[4]) // 动作、对象（"账号" 和编号分开了）
	}
	want := []string{
		"netease.keepalive_failed 账号 1", "netease.keepalive_failed 账号 1", "netease.keepalive_failed 账号 2",
		"netease.keepalive_failed 账号 1", "netease.session_expired 账号 2", "netease.keepalive_failed 账号 2",
	}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Fatalf("审计：\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if n := strings.Count(logs.String(), "网易账号事件"); n != len(want) {
		t.Fatalf("没记审计的也不写日志（不刷屏）：%d 行\n%s", n, logs.String())
	}
}

// OnEvent 可能被很多 goroutine 同时调用，要马上返回：只排队，不等写库；排满了丢掉并记日志，不卡住调用方。
func TestEventAuditOnEventNeverBlocks(t *testing.T) {
	conn := dbtest.New(t)
	logs := &syncBuffer{}
	a := newEventAudit(conn, slog.New(slog.NewTextHandler(logs, nil))) // 还没开始写：队列只进不出
	var wg sync.WaitGroup
	var sent atomic.Int64
	for g := range 8 {
		wg.Go(func() {
			for i := range (eventQueueSize + 16) / 8 {
				a.OnEvent(accounts.Event{Kind: accounts.EventSessionExpired, AccountID: int64(g*1000 + i), Label: "账号", At: 1})
				sent.Add(1)
			}
		})
	}
	done := make(chan struct{})
	go func() {
		wg.Wait()
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("OnEvent 被卡住了")
	}
	dropped := int(sent.Load()) - eventQueueSize
	if n := strings.Count(logs.String(), "没有记进审计"); dropped <= 0 || n != dropped {
		t.Fatalf("排满以后丢掉并记日志：丢了 %d，日志 %d 行", dropped, n)
	}
	go a.run()
	a.stop()
	if n := len(eventRows(t, conn)); n != eventQueueSize {
		t.Fatalf("排进队列的都记了：%d", n)
	}
}

// 保活：马上一次，之后每隔 every 一次，每轮之后调 after；出错只记日志；ctx 结束就停。
func TestKeepAliveLoop(t *testing.T) {
	logs := &syncBuffer{}
	log := slog.New(slog.NewTextHandler(logs, nil))
	var mu sync.Mutex
	var calls []time.Time
	var afters int
	keep := func(context.Context) error {
		mu.Lock()
		defer mu.Unlock()
		calls = append(calls, time.Now())
		if len(calls) == 2 {
			return errors.New("读取网易账号列表：database is locked")
		}
		return nil
	}
	after := func(context.Context) {
		mu.Lock()
		defer mu.Unlock()
		afters++
	}
	const every = 40 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	start := time.Now()
	stopped := make(chan struct{})
	go func() {
		keepAliveLoop(ctx, keep, after, every, log)
		close(stopped)
	}()
	deadline := time.Now().Add(10 * time.Second)
	for {
		mu.Lock()
		n := len(calls)
		mu.Unlock()
		if n >= 3 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("10 秒内只保活了 %d 次", n)
		}
		time.Sleep(5 * time.Millisecond)
	}
	cancel()
	select {
	case <-stopped:
	case <-time.After(5 * time.Second):
		t.Fatal("ctx 结束后没有停")
	}
	mu.Lock()
	defer mu.Unlock()
	if first := calls[0].Sub(start); first >= every {
		t.Fatalf("启动时应马上保活一次：等了 %v", first)
	}
	if gap := calls[2].Sub(calls[1]); gap < every/2 {
		t.Fatalf("之后按间隔：%v", gap)
	}
	if afters < len(calls)-1 || afters > len(calls) {
		t.Fatalf("每轮之后调 after：%d 轮，%d 次", len(calls), afters)
	}
	n := len(calls)
	mu.Unlock()
	time.Sleep(3 * every)
	mu.Lock()
	if len(calls) != n {
		t.Fatal("停了以后不该再保活")
	}
	if out := logs.String(); strings.Count(out, "网易账号保活出错") != 1 || !strings.Contains(out, "database is locked") {
		t.Fatalf("出错只记日志：%s", out)
	}
}
