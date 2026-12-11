package accounts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/netease"
)

// 同一个账号的请求排队分前台、后台两级（queue.go）：假网易 + 假时钟。请求用 call 直接发（fn 记下是谁、在假时钟的什么时刻发的，
// 需要时停在里面不回来，模拟一个在路上的请求）。

// sendLog 记下各个请求发出的先后和时刻。
type sendLog struct {
	mu    sync.Mutex
	names []string
	at    []time.Time
}

func (l *sendLog) add(name string, at time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.names = append(l.names, name)
	l.at = append(l.at, at)
}

func (l *sendLog) snapshot() ([]string, []time.Time) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.names), slices.Clone(l.at)
}

// queued 一直等到账号 id 的队里排着 fg 个前台、bg 个后台（真时间最多 5 秒）。
func queued(t *testing.T, h *harness, id int64, fg, bg int) {
	t.Helper()
	st := h.m.account(id)
	deadline := time.Now().Add(5 * time.Second)
	for {
		st.q.mu.Lock()
		f, b := len(st.q.fg), len(st.q.bg)
		st.q.mu.Unlock()
		if f == fg && b == bg {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("队里应排着 %d 个前台、%d 个后台，实际 %d、%d", fg, bg, f, b)
		}
		time.Sleep(time.Millisecond)
	}
}

// queueHarness 建一个有会话的账号，导入 Cookie 那一个请求早就过去了。
func queueHarness(t *testing.T) (*harness, int64, *sendLog) {
	h := newHarness(t)
	id := h.withCookie("账号 1", "pasted-1")
	h.clock.Advance(time.Minute)
	h.clock.takeSleeps()
	return h, id, &sendLog{}
}

// send 用 ctx（标没标前台由调用方定）在账号 id 上发一个请求：发出时记下 name；hold 不为 nil 时停在请求里直到它关掉。
func send(h *harness, ctx context.Context, id int64, log *sendLog, name string, hold <-chan struct{}) error {
	outcome, err := h.m.call(ctx, id, callOpts{what: "测试", source: !IsForeground(ctx), automatic: !IsForeground(ctx)},
		func(*netease.Session) error {
			log.add(name, h.clock.Now())
			if hold != nil {
				<-hold
			}
			return nil
		})
	if err != nil {
		return err
	}
	return outcome
}

// waitSent 一直等到 log 里有 n 个请求（真时间最多 5 秒）。
func waitSent(t *testing.T, log *sendLog, n int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if names, _ := log.snapshot(); len(names) >= n {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("等不到第 %d 个请求", n)
		}
		time.Sleep(time.Millisecond)
	}
}

// gapsAtLeast 检查相邻两个请求至少隔 gap（前台、后台之间也一样）。
func gapsAtLeast(t *testing.T, names []string, at []time.Time, gap time.Duration) {
	t.Helper()
	for i := 1; i < len(at); i++ {
		if d := at[i].Sub(at[i-1]); d < gap {
			t.Fatalf("第 %d 个（%s）和前一个（%s）只隔 %v，应至少 %v", i, names[i], names[i-1], d, gap)
		}
	}
}

// 后台排着 50 个请求时插进来的前台请求：在路上的那个后台请求回来、再隔一个限速间隔就发，不排在 50 个后面；在路上的后台请求不
// 打断；两级之间照样守限速；一个也不丢。
func TestForegroundJumpsQueuedBackground(t *testing.T) {
	h, id, log := queueHarness(t)
	gap := h.m.MinInterval
	hold := make(chan struct{})
	var wg sync.WaitGroup
	errs := make(chan error, 60)
	wg.Go(func() { errs <- send(h, h.ctx, id, log, "后台 0", hold) })
	waitSent(t, log, 1)
	for i := 1; i <= 50; i++ {
		wg.Go(func() { errs <- send(h, h.ctx, id, log, fmt.Sprintf("后台 %d", i), nil) })
	}
	queued(t, h, id, 0, 50)
	wg.Go(func() { errs <- send(h, Foreground(h.ctx), id, log, "前台", nil) })
	queued(t, h, id, 1, 50)
	close(hold)
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	names, at := log.snapshot()
	if len(names) != 52 || names[0] != "后台 0" || names[1] != "前台" {
		t.Fatalf("在路上的后台回来以后先发前台：%v", names[:min(len(names), 3)])
	}
	if d := at[1].Sub(at[0]); d != gap {
		t.Fatalf("前台在后台那个请求之后隔一个间隔（%v）就发：%v", gap, d)
	}
	gapsAtLeast(t, names, at, gap)
	seen := map[string]bool{}
	for _, n := range names {
		if seen[n] {
			t.Fatalf("%s 发了两次", n)
		}
		seen[n] = true
	}
}

// 后台拿到锁、在等限速和前台的余量时来了前台：让它先走、自己排回去，前台走了以后再等余量；前台用完以后 ForegroundGrace 内
// 后台不发（给前台的下一步留位置）。
func TestBackgroundYieldsWhileWaiting(t *testing.T) {
	h, id, log := queueHarness(t)
	h.m.ForegroundGrace = 5 * time.Second
	bc := &blockingClock{fakeClock: h.clock, asleep: make(chan time.Duration, 8), release: make(chan struct{})}
	h.m.Sleep = bc.Sleep
	t0 := h.clock.Now()
	if err := send(h, Foreground(h.ctx), id, log, "前台 A", nil); err != nil { // 不用等
		t.Fatal(err)
	}
	done := make(chan error, 2)
	go func() { done <- send(h, h.ctx, id, log, "后台 B", nil) }()
	if d := <-bc.asleep; d != 5*time.Second {
		t.Fatalf("前台刚用完：后台等到余量过了（5 秒，比 2 秒的间隔长）：%v", d)
	}
	go func() { done <- send(h, Foreground(h.ctx), id, log, "前台 C", nil) }()
	if d := <-bc.asleep; d != 2*time.Second {
		t.Fatalf("后台让路，前台 C 只等限速间隔：%v", d)
	}
	bc.release <- struct{}{} // C 发出
	if d := <-bc.asleep; d != 5*time.Second {
		t.Fatalf("C 用完以后后台再等 5 秒的余量：%v", d)
	}
	bc.release <- struct{}{}
	for range 2 {
		if err := <-done; err != nil {
			t.Fatal(err)
		}
	}
	names, at := log.snapshot()
	want := []string{"前台 A", "前台 C", "后台 B"}
	if !slices.Equal(names, want) || !at[0].Equal(t0) || at[1].Sub(t0) != 2*time.Second || at[2].Sub(t0) != 7*time.Second {
		t.Fatalf("%v %v", names, at)
	}
	// 不限速（只在测试里用）时也不留余量。
	h.m.Sleep = h.clock.Sleep
	h.m.SetMinInterval(0)
	if err := send(h, Foreground(h.ctx), id, log, "前台 D", nil); err != nil {
		t.Fatal(err)
	}
	if err := send(h, h.ctx, id, log, "后台 E", nil); err != nil {
		t.Fatal(err)
	}
	if got := h.clock.takeSleeps(); len(got) != 0 {
		t.Fatalf("不限速时不等：%v", got)
	}
}

// starveRun：前台 0 在路上时排进一个后台，再排进 n 个前台；放开以后返回发出的先后。
func starveRun(t *testing.T, gap time.Duration, n int) []string {
	t.Helper()
	h, id, log := queueHarness(t)
	h.m.ForegroundGrace = 5 * time.Second
	h.m.SetMinInterval(gap)
	hold := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() {
		if err := send(h, Foreground(h.ctx), id, log, "前台 0", hold); err != nil {
			t.Error(err)
		}
	})
	waitSent(t, log, 1)
	wg.Go(func() {
		if err := send(h, h.ctx, id, log, "后台", nil); err != nil {
			t.Error(err)
		}
	})
	queued(t, h, id, 0, 1)
	for i := 1; i <= n; i++ {
		wg.Go(func() {
			if err := send(h, Foreground(h.ctx), id, log, fmt.Sprintf("前台 %d", i), nil); err != nil {
				t.Error(err)
			}
		})
	}
	queued(t, h, id, n, 1)
	close(hold)
	wg.Wait()
	names, at := log.snapshot()
	gapsAtLeast(t, names, at, gap)
	return names
}

// 前台连续占用时后台不被饿死：有后台在等时前台连续发了 20 个请求，下一个给后台。
func TestBackgroundNotStarvedByCount(t *testing.T) {
	names := starveRun(t, 2*time.Second, 30)
	// 前台 0 发的时候后台还没排进来，不算；之后 20 个前台（40 秒，没到 60 秒），第 22 个是后台。
	if i := slices.Index(names, "后台"); i != 21 || len(names) != 32 {
		t.Fatalf("后台排在第 %d 个：%v", i, names)
	}
}

// 前台连续占用时后台不被饿死：有后台在等时前台从第一个请求起连续占了 60 秒，下一个给后台。
func TestBackgroundNotStarvedByTime(t *testing.T) {
	names := starveRun(t, 5*time.Second, 30)
	// 间隔 5 秒：后台在 t 排到占着锁的前台 0 后面，连续占用从 t 算起；前台 k 在 t+5k 秒发出，前台 12 放开时满 60 秒，下一个给
	// 后台（第 14 个）。
	if i := slices.Index(names, "后台"); i != 13 || len(names) != 32 {
		t.Fatalf("后台排在第 %d 个：%v", i, names)
	}
}

// 没有标记的按后台；标过的是前台（重复标不变）；「测试连接」（Check）不用标也是前台；派生的 ctx 带着标记。
func TestUnmarkedIsBackground(t *testing.T) {
	ctx := context.Background()
	if IsForeground(ctx) || !IsForeground(Foreground(ctx)) {
		t.Fatal("标记")
	}
	if fg := Foreground(ctx); fg != Foreground(fg) || !IsForeground(context.WithoutCancel(fg)) {
		t.Fatal("重复标原样返回、派生的 ctx 带着标记")
	}
	h, id, log := queueHarness(t)
	hold := make(chan struct{})
	var wg sync.WaitGroup
	wg.Go(func() { _ = send(h, h.ctx, id, log, "后台 0", hold) })
	waitSent(t, log, 1)
	h.f.reset()
	wg.Go(func() { _ = send(h, h.ctx, id, log, "没标的", nil) })
	queued(t, h, id, 0, 1)
	wg.Go(func() { _ = send(h, Foreground(h.ctx), id, log, "标了前台", nil) })
	queued(t, h, id, 1, 1)
	wg.Go(func() {
		if _, err := h.m.ListItems(h.ctx, id, "pe"); err != nil {
			t.Error(err)
		}
	})
	queued(t, h, id, 1, 2)
	wg.Go(func() {
		if _, err := h.m.Check(h.ctx, id); err != nil {
			t.Error(err)
		}
	})
	queued(t, h, id, 2, 2)
	close(hold)
	wg.Wait()
	if names, _ := log.snapshot(); !slices.Equal(names, []string{"后台 0", "标了前台", "没标的"}) {
		t.Fatalf("%v", names)
	}
	if got := h.f.names(); !slices.Equal(got, []string{"/users/me", "/items/categories/pe/"}) {
		t.Fatalf("测试连接排在拉作品列表前面：%v", got)
	}
}

// 前台因为后台等了 10 秒以上记一行 INFO（账号、等了多久）；不到 10 秒的、没等过后台的不记。
func TestSlowForegroundLogged(t *testing.T) {
	h, id, log := queueHarness(t)
	var buf bytes.Buffer
	var mu sync.Mutex
	h.m.Log = slog.New(slog.NewTextHandler(lockedWriter{&mu, &buf}, nil))
	logged := func() string {
		mu.Lock()
		defer mu.Unlock()
		out := buf.String()
		buf.Reset()
		return out
	}
	run := func(holderFG bool, wait time.Duration) {
		t.Helper()
		hold := make(chan struct{})
		ctx := h.ctx
		if holderFG {
			ctx = Foreground(ctx)
		}
		var wg sync.WaitGroup
		n, _ := log.snapshot()
		wg.Go(func() { _ = send(h, ctx, id, log, "占着的", hold) })
		waitSent(t, log, len(n)+1)
		wg.Go(func() { _ = send(h, Foreground(h.ctx), id, log, "前台", nil) })
		queued(t, h, id, 1, 0)
		h.clock.Advance(wait)
		close(hold)
		wg.Wait()
		h.clock.Advance(time.Minute)
	}
	run(false, 12*time.Second)
	if out := logged(); !strings.Contains(out, "level=INFO") || !strings.Contains(out, "前台的网易请求等后台的请求等了较久") ||
		!strings.Contains(out, fmt.Sprintf("account=%d", id)) || !strings.Contains(out, "waited=12s") {
		t.Fatalf("%q", out)
	}
	run(false, 5*time.Second) // 加上 2 秒的间隔也不到 10 秒
	run(true, 12*time.Second) // 等的是前台
	if out := logged(); out != "" {
		t.Fatalf("不该记：%q", out)
	}
}

type lockedWriter struct {
	mu *sync.Mutex
	w  *bytes.Buffer
}

func (l lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.w.Write(p)
}

// 并发：前台、后台混着来，有的排队时被取消（含让过路以后排回去的后台）：不死锁，没取消的都发了、各发一次，取消的不发，
// 最后锁空着、队里没人；两级之间照样守限速。
func TestQueueConcurrentNoDeadlockNoLoss(t *testing.T) {
	h, id, log := queueHarness(t)
	h.m.ForegroundGrace = 3 * time.Second
	h.m.SetMinInterval(500 * time.Millisecond)
	const n = 300
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := map[string]bool{}
	for i := range n {
		wg.Go(func() {
			ctx, name := h.ctx, fmt.Sprintf("后台 %d", i)
			if i%3 == 0 {
				ctx, name = Foreground(ctx), fmt.Sprintf("前台 %d", i)
			}
			if i%5 == 0 {
				var cancel context.CancelFunc
				ctx, cancel = context.WithTimeout(ctx, time.Duration(rand.IntN(3000))*time.Microsecond)
				defer cancel()
			}
			err := send(h, ctx, id, log, name, nil)
			switch {
			case err == nil:
				mu.Lock()
				ok[name] = true
				mu.Unlock()
			case !errors.Is(err, context.DeadlineExceeded):
				t.Errorf("%s：%v", name, err)
			}
		})
	}
	done := make(chan struct{})
	go func() { wg.Wait(); close(done) }()
	select {
	case <-done:
	case <-time.After(30 * time.Second):
		t.Fatal("死锁")
	}
	names, at := log.snapshot()
	if len(names) != len(ok) {
		t.Fatalf("发了 %d 个，成功返回的 %d 个", len(names), len(ok))
	}
	for _, name := range names {
		if !ok[name] {
			t.Fatalf("%s 发了却没成功返回（或发了两次）", name)
		}
		delete(ok, name)
	}
	gapsAtLeast(t, names, at, 500*time.Millisecond)
	st := h.m.account(id)
	st.q.mu.Lock()
	defer st.q.mu.Unlock()
	if st.q.held || len(st.q.fg) != 0 || len(st.q.bg) != 0 {
		t.Fatalf("锁应空着：held=%v fg=%d bg=%d", st.q.held, len(st.q.fg), len(st.q.bg))
	}
}
