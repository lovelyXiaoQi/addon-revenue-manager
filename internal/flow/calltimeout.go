package flow

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"
)

// ───────────────────────── 调账号管理器时的超时：从轮到这个账号起算 ─────────────────────────
//
// 后台的几样读取（表单配置、结算单、通知取审核原因）各有一个超时。同一个网易账号的请求在账号管理器里排队（前台优先，见
// internal/accounts 的 queue.go），前台忙时后台要排上一阵；超时要是把排队也算进去，前台一忙它们就"超时"、按读失败退避。
//
// WithCallTimeout 给的 ctx 和 context.WithTimeout 的用法一样，只是账号管理器开始排队时（EnterQueue）超时停下、改按排队上限计，
// 轮到这个账号（拿到锁；后台还要等到能发第一个请求）时超时从这一刻重新起算整整一个 d；一个 ctx 里先后调几次，每次都这样。排队
// 超过上限，这个 ctx 以 ErrAccountBusy 为原因取消：ctx.Err() 是 context.Canceled、context.Cause 是 ErrAccountBusy，调用方照
// "被取消"处理——不记失败、不退避，下一轮再来。到了超时 ctx.Err() 是 context.DeadlineExceeded（同 WithTimeout）。不经账号管理器
// 的实现（测试替身）不调 EnterQueue，这时它就是一个从建出来起算的普通超时。
//
// 另有一个总上限，从建出来起算、排队和跑都算在里面：每一段都不超时、一次接一次地调下去也有个头。到了同超时（DeadlineExceeded）。
// WithCallTimeout、WithCallLimits 的总上限是 2 ×（排队上限 + d）——够两次各自排满队、跑满超时的调用：现在的调用方里结算单一次
// 读两个平台（两次调用），表单配置、取审核原因各一次，最坏情形都不会被总上限截断；拿它包一个循环、调很多次的，到这里就停。
//
// 同一个 ctx 同一时间只能有一个调用在账号管理器里排队（计时器只有一个：一个轮到了把它改回"跑"，另一个还在排的就按跑的超时算
// 了）。EnterQueue 发现重入时记一行 ERROR（测试里 panic），排队上限照第一个的算，等排着的都轮到了才重新起算超时。

// ErrAccountBusy：排队等网易账号超过了上限，这次没调网易。不是网易出错，调用方不该按失败记、退避。
var ErrAccountBusy = errors.New("网易账号正忙")

// DefaultQueueLimit 是 WithCallTimeout 的排队上限。同一个账号前台一直忙时，后台按规则 3（accounts 的 queue.go）连续占用满 60
// 秒就轮到一次，再加正在路上的一个请求，90 秒够；定时任务一轮里表单配置、结算单在前、流水拉取在后，排队上限也是它们最多拖住
// 这一轮的时间，不宜太长。超过了按"账号正忙"返回，下一轮再来。
const DefaultQueueLimit = 90 * time.Second

// panicOnQueueReentry：EnterQueue 发现同一个 ctx 重入时 panic（测试里打开）；平时只记一行 ERROR。
var panicOnQueueReentry bool

// WithCallTimeout 返回超时 d 从轮到网易账号起算、排队最多 DefaultQueueLimit、总上限 2 ×（DefaultQueueLimit + d）的 ctx（见上）。
// cancel 用完要调。
func WithCallTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	return WithCallLimits(ctx, d, DefaultQueueLimit)
}

// WithCallLimits 同 WithCallTimeout，排队上限是 queue，总上限 2 ×（queue + run）。
func WithCallLimits(ctx context.Context, run, queue time.Duration) (context.Context, context.CancelFunc) {
	return WithCallBudget(ctx, run, queue, 2*(queue+run))
}

// WithCallBudget 同 WithCallLimits，总上限是 total（从建出来起算）。
func WithCallBudget(ctx context.Context, run, queue, total time.Duration) (context.Context, context.CancelFunc) {
	parent, busy := context.WithCancelCause(ctx)
	c := &callCtx{Context: parent, busy: busy, run: run, queue: queue, done: make(chan struct{})}
	c.mu.Lock()
	c.armLocked(run, true)
	c.end = time.Now().Add(total)
	c.total = time.AfterFunc(total, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.finishLocked(context.DeadlineExceeded)
	})
	c.mu.Unlock()
	go func() {
		select {
		case <-parent.Done(): // 调用方的 ctx 取消了，或者排队超过上限
			c.mu.Lock()
			c.finishLocked(parent.Err())
			c.mu.Unlock()
		case <-c.done:
		}
	}()
	return c, func() {
		busy(context.Canceled)
		c.mu.Lock()
		c.finishLocked(context.Canceled)
		c.mu.Unlock()
	}
}

// EnterQueue 给账号管理器用：开始排队等账号时调用。ctx 带着 WithCallTimeout 的超时时停下它、改按排队上限计；返回的函数在轮到
// 这个账号（或者不排了）时调用：超时从这时重新起算。ctx 没带的什么都不做。同一个 ctx 已经有一个在排队时（重入）记一行 ERROR
// （测试里 panic），见上。返回的函数多调几次只算一次。
func EnterQueue(ctx context.Context) (leave func()) {
	c, ok := ctx.Value(callCtxKey{}).(*callCtx)
	if !ok {
		return func() {}
	}
	c.mu.Lock()
	c.queued++
	reentered := c.queued > 1
	if !reentered {
		c.armLocked(c.queue, false)
	}
	c.mu.Unlock()
	if reentered {
		const msg = "同一个 WithCallTimeout 的 ctx 有两次调用同时在账号管理器里排队（程序错误）：排队上限照先排的那个算"
		if panicOnQueueReentry {
			panic("flow: " + msg)
		}
		slog.Default().Error(msg)
	}
	var once sync.Once
	return func() {
		once.Do(func() {
			c.mu.Lock()
			defer c.mu.Unlock()
			if c.queued--; c.queued == 0 {
				c.armLocked(c.run, true)
			}
		})
	}
}

type callCtxKey struct{}

// callCtx 是 WithCallBudget 给的 ctx：Done、Err 由它自己管（超时能停下、重新起算），取消的原因（ErrAccountBusy）记在内嵌的
// WithCancelCause 上，context.Cause 认得出。
type callCtx struct {
	context.Context // 调用方的 ctx 派生的、能带原因取消的
	busy            context.CancelCauseFunc
	run, queue      time.Duration

	mu       sync.Mutex
	done     chan struct{}
	err      error
	timer    *time.Timer // 超时或排队上限（能停下、重新起算）
	gen      int         // 每重新起算一次加 1：停掉的计时器晚到的回调认得出自己过时了
	deadline time.Time   // 超时在走时是它到期的时刻；排队时为零
	total    *time.Timer // 总上限（从建出来起算，不停）
	end      time.Time   // 总上限到期的时刻
	queued   int         // 正在排队的调用数（多于一个是重入，见 EnterQueue）
}

// armLocked 停掉在走的计时器，重新起算：run 为真时是超时（到了 Err 是 DeadlineExceeded），否则是排队上限（到了以 ErrAccountBusy
// 取消）。已经结束的不动。
func (c *callCtx) armLocked(d time.Duration, run bool) {
	if c.err != nil {
		return
	}
	if c.timer != nil {
		c.timer.Stop()
	}
	c.gen++
	gen := c.gen
	c.deadline = time.Time{}
	if run {
		c.deadline = time.Now().Add(d)
	}
	c.timer = time.AfterFunc(d, func() {
		c.mu.Lock()
		defer c.mu.Unlock()
		if c.gen != gen || c.err != nil {
			return
		}
		if run {
			c.finishLocked(context.DeadlineExceeded)
			return
		}
		c.busy(ErrAccountBusy) // 只是关掉内嵌 ctx 的通道、记下原因，不等别人
		c.finishLocked(context.Canceled)
	})
}

func (c *callCtx) finishLocked(err error) {
	if c.err != nil {
		return
	}
	c.err = err
	if c.timer != nil {
		c.timer.Stop()
	}
	if c.total != nil {
		c.total.Stop()
	}
	close(c.done)
}

func (c *callCtx) Done() <-chan struct{} { return c.done }

func (c *callCtx) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.err
}

// Deadline 是最早的那一个：超时在走时它的到期时刻、总上限、调用方 ctx 的期限。排队时没有超时，只有后两个。
func (c *callCtx) Deadline() (time.Time, bool) {
	c.mu.Lock()
	d := c.end
	if !c.deadline.IsZero() && c.deadline.Before(d) {
		d = c.deadline
	}
	c.mu.Unlock()
	if pd, ok := c.Context.Deadline(); ok && pd.Before(d) {
		return pd, true
	}
	return d, true
}

func (c *callCtx) Value(key any) any {
	if key == (callCtxKey{}) {
		return c
	}
	return c.Context.Value(key)
}
