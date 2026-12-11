package flow

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"
)

// busyStatements 是结算单的替身：一直到期；读的时候按 busy 回"账号正忙"或读成功；有 queue 时报给定时任务的排队上限，并在读的时候
// 像账号管理器一样开始排队、一直等到 ctx 结束（看排队上限有没有传到）。
type busyStatements struct {
	mu    sync.Mutex
	busy  bool
	queue time.Duration
	cause error
}

func (b *busyStatements) StatementsDue(context.Context, int64, time.Time) (bool, error) {
	return true, nil
}

func (b *busyStatements) RefreshStatements(ctx context.Context, _ int64) error {
	b.mu.Lock()
	busy, queue := b.busy, b.queue
	b.mu.Unlock()
	if queue > 0 {
		EnterQueue(ctx) // 一直排着：排队上限到了以 ErrAccountBusy 取消
		<-ctx.Done()
		b.mu.Lock()
		b.cause = context.Cause(ctx)
		b.mu.Unlock()
		return context.Cause(ctx)
	}
	if busy {
		return ErrAccountBusy
	}
	return nil
}

func (b *busyStatements) StatementsQueueLimit(context.Context, int64, time.Time) (time.Duration, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.queue, nil
}

// 后台的读碰上账号正忙：同一个账号、同一种读 30 分钟内只记一行 INFO，不忙了记一行恢复（r25 C3）。
func TestBusyReadsLogAtMostEvery30Minutes(t *testing.T) {
	fx := newFixture(t)
	fx.account("账号 1", "ok")
	st := &busyStatements{busy: true}
	fx.syncer.Statements = st
	logs := fx.captureLogs()
	count := func(s string) int { return strings.Count(logs.String(), s) }
	for minute := 0; minute < 29; minute++ {
		fx.runDue()
		fx.now = fx.now.Add(time.Minute)
	}
	if n := count("网易账号正忙，这一轮不读结算单"); n != 1 {
		t.Fatalf("29 分钟里记了 %d 行：%s", n, logs.String())
	}
	fx.now = fx.now.Add(time.Minute)
	fx.runDue()
	if n := count("网易账号正忙，这一轮不读结算单"); n != 2 {
		t.Fatalf("满 30 分钟再记一行：%d", n)
	}
	st.mu.Lock()
	st.busy = false
	st.mu.Unlock()
	fx.now = fx.now.Add(time.Minute)
	fx.runDue()
	fx.now = fx.now.Add(time.Minute)
	fx.runDue()
	if n := count("网易账号不再正忙，结算单照常读"); n != 1 {
		t.Fatalf("恢复记一行：%d %s", n, logs.String())
	}
}

// 结算单的实现报来的排队上限传到账号管理器的排队上（等上个月结算单时短）：排满就以"账号正忙"结束，不按失败记。
func TestStatementsQueueLimitReachesTheCall(t *testing.T) {
	fx := newFixture(t)
	fx.account("账号 1", "ok")
	st := &busyStatements{queue: 50 * time.Millisecond}
	fx.syncer.Statements = st
	logs := fx.captureLogs()
	done := make(chan struct{})
	go func() {
		defer close(done)
		fx.runDue()
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("排队上限没传到：10 秒还在等")
	}
	st.mu.Lock()
	cause := st.cause
	st.mu.Unlock()
	if cause != ErrAccountBusy || strings.Contains(logs.String(), "读取结算单失败") || !strings.Contains(logs.String(), "网易账号正忙") {
		t.Fatalf("%v %s", cause, logs.String())
	}
}
