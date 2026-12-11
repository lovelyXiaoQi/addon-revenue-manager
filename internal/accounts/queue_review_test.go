package accounts

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/flow"
	"arris/internal/netease"
)

// r12 评审（队列，12fb206）的几条：复现改成断言修好以后的行为。

// 测试里多放一次锁直接 panic（平时只记 ERROR）。
func init() { panicOnBadUnlock = true }

// Q1：后台按规则 3 拿到锁、还在等限速间隔时，另一个排着的后台超时走了：连续占用不清零（占着锁的后台还算在等），它照样不让、
// 先发，前台在它后面。
func TestStarvedTurnKeptWhenOtherBackgroundCancels(t *testing.T) {
	h, id, log := queueHarness(t)
	h.m.ForegroundGrace = 5 * time.Second
	h.m.SetMinInterval(2 * time.Second)
	bc := &blockingClock{fakeClock: h.clock, asleep: make(chan time.Duration, 8), release: make(chan struct{})}
	h.m.Sleep = bc.Sleep
	st := h.m.account(id)
	f0 := mustLock(t, st, Foreground(h.ctx)) // 前台 F0 占着
	var wg sync.WaitGroup
	wg.Go(func() { _ = send(h, h.ctx, id, log, "后台 B1", nil) })
	queued(t, h, id, 0, 1)
	ctx2, cancel2 := context.WithCancel(h.ctx)
	defer cancel2()
	wg.Go(func() { _ = send(h, ctx2, id, log, "后台 B2（会超时）", nil) })
	queued(t, h, id, 0, 2)
	wg.Go(func() { _ = send(h, Foreground(h.ctx), id, log, "前台 F1", nil) })
	queued(t, h, id, 1, 2)
	// 前台已经连续占了 61 秒（规则 3 满足），F0 刚发过一个请求。
	st.q.mu.Lock()
	st.q.streakStart, st.q.streakCount = h.clock.Now().Add(-61*time.Second), 1
	st.q.mu.Unlock()
	st.lastRequest = h.clock.Now()
	st.unlock(f0) // F0 放开：后台该轮到了 → 给 B1
	if d := <-bc.asleep; d != 2*time.Second {
		t.Fatalf("B1 只等限速间隔：%v", d)
	}
	cancel2() // B2 的超时到了，走了
	queued(t, h, id, 1, 0)
	bc.release <- struct{}{} // B1 等完间隔
	for {
		select {
		case <-bc.asleep:
			bc.release <- struct{}{}
			continue
		case <-time.After(300 * time.Millisecond):
		}
		break
	}
	wg.Wait()
	if names, _ := log.snapshot(); !slices.Equal(names, []string{"后台 B1", "前台 F1"}) {
		t.Fatalf("B1 该轮到的那一次不能丢：%v", names)
	}
}

// Q2：前台占着锁却不发请求（清除凭据、账号不能用时在发之前就返回的调用）也算连续占用：每次占用算一次，从后台排在前台后面那一刻
// 起计时。一串这样的前台首尾相接时，后台满 60 秒（或 20 次）就轮到。
func TestNonSendingForegroundCountsAsOccupancy(t *testing.T) {
	for _, tc := range []struct {
		name string
		hold time.Duration
		want int // 第几次前台放开以后后台发出
	}{
		{"按时间", 10 * time.Second, 5}, // 第 6 次放开时满 60 秒
		{"按次数", time.Second, 19},     // 第 20 次放开时满 20 次（20 秒）
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, id, log := queueHarness(t)
			h.m.ForegroundGrace = 5 * time.Second
			st := h.m.account(id)
			cur := mustLock(t, st, Foreground(h.ctx))
			var wg sync.WaitGroup
			wg.Go(func() { _ = send(h, h.ctx, id, log, "后台", nil) })
			queued(t, h, id, 0, 1)
			sentAt := -1
			for i := range 30 {
				got := make(chan *waiter, 1)
				wg.Go(func() {
					if tok, err := st.lock(Foreground(h.ctx)); err == nil {
						got <- tok
					}
				})
				want := 1
				if sentAt >= 0 {
					want = 0
				}
				queued(t, h, id, 1, want)
				h.clock.Advance(tc.hold)
				st.unlock(cur) // 前台放开（没发请求）
				select {
				case cur = <-got:
				case <-time.After(5 * time.Second):
					t.Fatalf("第 %d 轮：锁没交给下一个前台", i)
				}
				if names, _ := log.snapshot(); len(names) == 1 && sentAt < 0 {
					sentAt = i
				}
			}
			st.unlock(cur)
			wg.Wait()
			if sentAt != tc.want {
				t.Fatalf("后台在第 %d 次放开以后发出，应是第 %d 次", sentAt, tc.want)
			}
		})
	}
}

// mustLock 用 ctx 拿账号的锁，返回持有凭据。
func mustLock(t *testing.T, st *accountState, ctx context.Context) *waiter {
	t.Helper()
	tok, err := st.lock(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return tok
}

// Q4 的另一半（r13 复查）：锁已经交给了别人之后，原来的人又放一次——不是此刻的持有者，不做交接：测试里 panic；平时记一行
// ERROR。占着锁的照旧占着，排着的照旧排着；持有者自己放的时候照常交给下一个。
func TestDoubleUnlockWhileOtherHolds(t *testing.T) {
	h, id, _ := queueHarness(t)
	st := h.m.account(id)
	a := mustLock(t, st, Foreground(h.ctx)) // A 占着
	var wg sync.WaitGroup
	got := make(chan *waiter, 2)
	names := map[*waiter]string{}
	var mu sync.Mutex
	for _, name := range []string{"B", "C"} {
		wg.Go(func() {
			if tok, err := st.lock(Foreground(h.ctx)); err == nil {
				mu.Lock()
				names[tok] = name
				mu.Unlock()
				got <- tok
			}
		})
		queued(t, h, id, map[string]int{"B": 1, "C": 2}[name], 0)
	}
	st.unlock(a) // A 放开 → B
	b := <-got
	mu.Lock()
	if names[b] != "B" {
		t.Fatalf("先给 B：%s", names[b])
	}
	mu.Unlock()
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("测试里多放一次应 panic")
			}
		}()
		st.unlock(a) // A 又放了一次（程序错误）：此刻占着锁的是 B
	}()
	panicOnBadUnlock = false
	var buf bytes.Buffer
	h.m.Log = slog.New(slog.NewTextHandler(&buf, nil))
	st.unlock(a)
	panicOnBadUnlock = true
	if out := buf.String(); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "已经交给了别人") {
		t.Fatalf("%q", out)
	}
	select {
	case tok := <-got:
		t.Fatalf("B 还占着，%s 也拿到了锁", names[tok])
	case <-time.After(200 * time.Millisecond):
	}
	queued(t, h, id, 1, 0) // C 照旧排着
	st.unlock(b)           // B 自己放：交给 C
	c := <-got
	st.unlock(c)
	wg.Wait()
	st.q.mu.Lock()
	defer st.q.mu.Unlock()
	if st.q.held || st.q.holder != nil {
		t.Fatal("锁应空着")
	}
}

// Q4：没占着锁时放开不做交接：测试里 panic；平时记一行 ERROR，锁照旧空着、之后照常能用。
func TestUnlockWithoutHold(t *testing.T) {
	h, id, log := queueHarness(t)
	st := h.m.account(id)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("测试里多放一次应 panic")
			}
		}()
		st.unlock(nil)
	}()
	panicOnBadUnlock = false
	defer func() { panicOnBadUnlock = true }()
	var buf bytes.Buffer
	h.m.Log = slog.New(slog.NewTextHandler(&buf, nil))
	st.unlock(nil)
	if out := buf.String(); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "没占着却被放开") {
		t.Fatalf("%q", out)
	}
	st.q.mu.Lock()
	held := st.q.held
	st.q.mu.Unlock()
	if held {
		t.Fatal("锁应还空着")
	}
	if err := send(h, h.ctx, id, log, "之后", nil); err != nil {
		t.Fatal(err)
	}
}

// Q5：占着锁却没发请求的前台（含后台让路以后接手、随即被取消的）放开时不给后台加余量：后台只守限速。
func TestNonSendingForegroundAddsNoGrace(t *testing.T) {
	h, id, log := queueHarness(t)
	h.m.ForegroundGrace = 5 * time.Second
	st := h.m.account(id)
	st.unlock(mustLock(t, st, Foreground(h.ctx)))
	if err := send(h, h.ctx, id, log, "后台", nil); err != nil {
		t.Fatal(err)
	}
	if got := h.clock.takeSleeps(); len(got) != 0 {
		t.Fatalf("没发请求的前台不留余量：%v", got)
	}
	// 发过请求的前台照旧留 5 秒。
	if err := send(h, Foreground(h.ctx), id, log, "前台", nil); err != nil {
		t.Fatal(err)
	}
	h.clock.takeSleeps()
	if err := send(h, h.ctx, id, log, "后台 2", nil); err != nil {
		t.Fatal(err)
	}
	if got := h.clock.takeSleeps(); !slices.Equal(got, []time.Duration{5 * time.Second}) {
		t.Fatalf("%v", got)
	}
}

// Q3：flow.WithCallTimeout 的超时不算排队的时间，从轮到这个账号起算；排队超过上限按"账号正忙"返回（ctx 以 ErrAccountBusy
// 为原因取消），这次不调网易、也不留在队里。真时间。
func TestCallTimeoutCountsFromTurn(t *testing.T) {
	h, id, log := queueHarness(t)
	st := h.m.account(id)
	hold := func() *waiter {
		t.Helper()
		return mustLock(t, st, Foreground(h.ctx))
	}

	// 排队 300 毫秒，超时 100 毫秒：不算超时，轮到了照常发。
	tok := hold()
	ctx, cancel := flow.WithCallLimits(h.ctx, 100*time.Millisecond, 5*time.Second)
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- send(h, ctx, id, log, "排了一阵", nil) }()
	queued(t, h, id, 0, 1)
	time.Sleep(300 * time.Millisecond)
	if err := ctx.Err(); err != nil {
		t.Fatalf("排队不算进超时：%v", err)
	}
	st.unlock(tok)
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	// 轮到以后照样有超时：网易一直不回，100 毫秒后放下（DeadlineExceeded，同 context.WithTimeout）。
	tok = hold()
	ctx2, cancel2 := flow.WithCallLimits(h.ctx, 100*time.Millisecond, 5*time.Second)
	defer cancel2()
	go func() {
		_, err := h.m.call(ctx2, id, callOpts{what: "测试", source: true, automatic: true}, func(*netease.Session) error {
			<-ctx2.Done()
			return ctx2.Err()
		})
		done <- err
	}()
	queued(t, h, id, 0, 1)
	time.Sleep(300 * time.Millisecond)
	st.unlock(tok)
	start := time.Now()
	if err := <-done; !errors.Is(err, context.DeadlineExceeded) || time.Since(start) < 80*time.Millisecond {
		t.Fatalf("轮到以后 100 毫秒超时：%v（%v）", err, time.Since(start))
	}

	// 排队超过上限：账号正忙，不调网易，不留在队里；ctx 以 ErrAccountBusy 为原因取消。
	tok = hold()
	ctx3, cancel3 := flow.WithCallLimits(h.ctx, time.Minute, 150*time.Millisecond)
	defer cancel3()
	go func() { done <- send(h, ctx3, id, log, "排太久", nil) }()
	if err := <-done; !errors.Is(err, flow.ErrAccountBusy) || !errors.Is(context.Cause(ctx3), flow.ErrAccountBusy) ||
		!errors.Is(ctx3.Err(), context.Canceled) {
		t.Fatalf("%v / %v / %v", err, context.Cause(ctx3), ctx3.Err())
	}
	queued(t, h, id, 0, 0)
	st.unlock(tok)
	if names, _ := log.snapshot(); !slices.Equal(names, []string{"排了一阵"}) {
		t.Fatalf("%v", names)
	}
}
