package flow

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"
)

// 测试里同一个 ctx 重入排队直接 panic（平时只记 ERROR）。
func init() { panicOnQueueReentry = true }

// r13 复查：一个 ctx 里先后调几次、每一段都短于超时，也有总上限——到了按超时（DeadlineExceeded）。默认的总上限是
// 2 ×（排队上限 + 超时）。真时间。
func TestCallTimeoutOverallCap(t *testing.T) {
	ctx, cancel := WithCallBudget(context.Background(), 60*time.Millisecond, time.Minute, 200*time.Millisecond)
	defer cancel()
	for range 8 {
		leave := EnterQueue(ctx)
		time.Sleep(5 * time.Millisecond) // 排队
		leave()
		time.Sleep(45 * time.Millisecond) // 一次调用，短于 60 毫秒
	}
	// 一共 400 毫秒，每一段都没超时：结束是总上限（200 毫秒）到了，循环一完就已经结束。
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) || !errors.Is(context.Cause(ctx), context.DeadlineExceeded) {
		t.Fatalf("到了总上限按超时：%v %v", ctx.Err(), context.Cause(ctx))
	}
	// 默认：WithCallTimeout 的总上限是 2 ×（90 秒 + d）。
	if DefaultQueueLimit != 90*time.Second {
		t.Fatal("排队上限 90 秒")
	}
	c, cancelC := WithCallTimeout(context.Background(), 15*time.Second)
	defer cancelC()
	EnterQueue(c)
	if d, ok := c.Deadline(); !ok || time.Until(d) < 210*time.Second-time.Second || time.Until(d) > 210*time.Second {
		t.Fatalf("表单配置的总上限 2 ×（90 + 15）= 210 秒：%v", time.Until(d))
	}
}

// r13 复查（正面）：派生的 ctx、context.Cause、Deadline 与它配合——到了超时，子 ctx 跟着结束、Cause 是 DeadlineExceeded；排队
// 超过上限，子 ctx 的 Cause 是 ErrAccountBusy；排队时 Deadline 是总上限（没有超时）。
func TestCallCtxDerived(t *testing.T) {
	ctx, cancel := WithCallLimits(context.Background(), 30*time.Millisecond, time.Minute)
	defer cancel()
	child, cc := context.WithCancel(ctx)
	defer cc()
	<-child.Done()
	if context.Cause(child) != context.DeadlineExceeded || context.Cause(ctx) != context.DeadlineExceeded {
		t.Fatalf("超时：子 %v，父 %v", context.Cause(child), context.Cause(ctx))
	}
	ctx2, cancel2 := WithCallLimits(context.Background(), time.Minute, 30*time.Millisecond)
	defer cancel2()
	leave := EnterQueue(ctx2)
	if d, ok := ctx2.Deadline(); !ok || time.Until(d) < 2*time.Minute {
		t.Fatalf("排队时 Deadline 是总上限 2 ×（30 毫秒 + 1 分钟）：%v %v", time.Until(d), ok)
	}
	child2, cc2 := context.WithTimeout(ctx2, time.Hour)
	defer cc2()
	<-child2.Done()
	leave()
	if context.Cause(child2) != ErrAccountBusy {
		t.Fatalf("排队超限：子 ctx 的 Cause %v", context.Cause(child2))
	}
}

// 同一个 ctx 两次调用同时排队：测试里 panic；平时记一行 ERROR，排队上限照先排的算，排着的都轮到了才重新起算超时。
func TestEnterQueueReentry(t *testing.T) {
	ctx, cancel := WithCallLimits(context.Background(), 50*time.Millisecond, time.Minute)
	defer cancel()
	first := EnterQueue(ctx)
	func() {
		defer func() {
			if recover() == nil {
				t.Fatal("测试里重入应 panic")
			}
		}()
		EnterQueue(ctx)
	}()
	first()
	first() // 多调只算一次

	ctx2, cancel2 := WithCallLimits(context.Background(), 50*time.Millisecond, time.Minute)
	defer cancel2()
	panicOnQueueReentry = false
	defer func() { panicOnQueueReentry = true }()
	var buf bytes.Buffer
	old := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
	defer slog.SetDefault(old)
	a := EnterQueue(ctx2)
	b := EnterQueue(ctx2)
	if out := buf.String(); !strings.Contains(out, "level=ERROR") || !strings.Contains(out, "同时在账号管理器里排队") {
		t.Fatalf("%q", out)
	}
	a()
	time.Sleep(150 * time.Millisecond)
	if err := ctx2.Err(); err != nil {
		t.Fatalf("还有一个在排，不该按超时算：%v", err)
	}
	b()
	select {
	case <-ctx2.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("都轮到了以后照常超时")
	}
	if !errors.Is(ctx2.Err(), context.DeadlineExceeded) {
		t.Fatal(ctx2.Err())
	}
}

// WithCallTimeout：不排队时同 context.WithTimeout（Err、Cause 都是 DeadlineExceeded，派生的 ctx 跟着结束）。真时间。
func TestCallTimeoutPlain(t *testing.T) {
	ctx, cancel := WithCallLimits(context.Background(), 50*time.Millisecond, time.Minute)
	defer cancel()
	if d, ok := ctx.Deadline(); !ok || time.Until(d) > 50*time.Millisecond {
		t.Fatalf("Deadline：%v %v", d, ok)
	}
	child, cancelChild := context.WithCancel(context.WithValue(ctx, struct{}{}, 1))
	defer cancelChild()
	select {
	case <-child.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("没到期")
	}
	if !errors.Is(ctx.Err(), context.DeadlineExceeded) || !errors.Is(context.Cause(ctx), context.DeadlineExceeded) ||
		!errors.Is(child.Err(), context.DeadlineExceeded) || !errors.Is(context.Cause(child), context.DeadlineExceeded) {
		t.Fatalf("%v %v %v %v", ctx.Err(), context.Cause(ctx), child.Err(), context.Cause(child))
	}
}

// 排队（EnterQueue）时超时停下，轮到了（leave）从头算整整一个；排队超过上限以 ErrAccountBusy 取消（Err 是 Canceled）；
// 经值派生的 ctx 也认得出；没带的什么都不做；cancel 以后是 Canceled。
func TestCallTimeoutQueue(t *testing.T) {
	ctx, cancel := WithCallLimits(context.Background(), 80*time.Millisecond, time.Minute)
	defer cancel()
	leave := EnterQueue(context.WithValue(ctx, struct{}{}, 1))
	// 排队时没有超时，Deadline 是总上限的：2 ×（1 分钟 + 80 毫秒）。
	if d, ok := ctx.Deadline(); !ok || time.Until(d) < 2*time.Minute-time.Second || time.Until(d) > 2*time.Minute+time.Second {
		t.Fatalf("排队时 Deadline 是总上限：%v %v", time.Until(d), ok)
	}
	time.Sleep(200 * time.Millisecond)
	if err := ctx.Err(); err != nil {
		t.Fatalf("排队的时间不算：%v", err)
	}
	leave()
	start := time.Now()
	<-ctx.Done()
	if el := time.Since(start); el < 60*time.Millisecond || !errors.Is(ctx.Err(), context.DeadlineExceeded) {
		t.Fatalf("轮到以后从头算：%v %v", el, ctx.Err())
	}
	leave() // 结束以后再调不出事

	busy, cancelBusy := WithCallLimits(context.Background(), time.Minute, 50*time.Millisecond)
	defer cancelBusy()
	EnterQueue(busy)
	select {
	case <-busy.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("排队上限没到")
	}
	if !errors.Is(busy.Err(), context.Canceled) || !errors.Is(context.Cause(busy), ErrAccountBusy) {
		t.Fatalf("%v %v", busy.Err(), context.Cause(busy))
	}

	EnterQueue(context.Background())() // 没带：什么都不做

	c, cancelC := WithCallTimeout(context.Background(), time.Minute)
	cancelC()
	if !errors.Is(c.Err(), context.Canceled) || errors.Is(context.Cause(c), ErrAccountBusy) {
		t.Fatalf("%v %v", c.Err(), context.Cause(c))
	}
	parent, cancelParent := context.WithCancel(context.Background())
	p, cancelP := WithCallTimeout(parent, time.Minute)
	defer cancelP()
	cancelParent()
	select {
	case <-p.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("调用方的 ctx 取消了没跟着结束")
	}
	if !errors.Is(p.Err(), context.Canceled) {
		t.Fatal(p.Err())
	}
}

// 定时任务顺带的读取遇上账号正忙（排队超过上限）：记一行 INFO，不当成读取失败（不记 WARN）；别的账号照读。
func TestDueReadBusyLoggedAsInfo(t *testing.T) {
	fx := newFixture(t)
	busy := fx.account("账号 1", "ok")
	fine := fx.account("账号 2", "ok")
	var logs bytes.Buffer
	fx.syncer.Log = slog.New(slog.NewTextHandler(&logs, nil))
	fc := &fakeFormConfigs{due: map[int64]bool{busy: true, fine: true},
		fail: map[int64]error{busy: fmt.Errorf("%w：排队等这个账号超过了上限", ErrAccountBusy)}, ended: map[int64]error{}}
	fx.syncer.FormConfigs = fc
	fx.runDue()
	if _, read := fc.take(); !slices.Equal(read, []int64{busy, fine}) {
		t.Fatalf("读了 %v", read)
	}
	out := logs.String()
	if strings.Contains(out, "读取表单配置失败") || !strings.Contains(out, "level=INFO") || !strings.Contains(out, "网易账号正忙，这一轮不读表单配置") {
		t.Fatalf("日志：%s", out)
	}
}

// 来回排队、轮到很多次：晚到的旧计时器不会把它误判成到期或正忙。
func TestCallTimeoutRearm(t *testing.T) {
	// 总上限给足（这里测的是旧计时器，不是总上限；默认的 2 ×（30 + 30）毫秒撑不过这 300 毫秒）。
	ctx, cancel := WithCallBudget(context.Background(), 30*time.Millisecond, 30*time.Millisecond, time.Minute)
	defer cancel()
	deadline := time.Now().Add(300 * time.Millisecond)
	for time.Now().Before(deadline) {
		leave := EnterQueue(ctx)
		time.Sleep(time.Millisecond)
		leave()
		time.Sleep(time.Millisecond)
		if err := ctx.Err(); err != nil {
			t.Fatalf("每次都重新起算，不该结束：%v", err)
		}
	}
}
