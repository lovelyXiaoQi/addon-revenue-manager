package accounts

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"arris/internal/flow"
)

// ───────────────────────── 同一个账号的请求排队：前台、后台两级 ─────────────────────────
//
// 同一个账号同一时间只有一个调用占着它（账号的锁），网易请求之间至少隔 MinInterval（限速：对网易的克制，两级共用，谁都不绕过）。
// 等着用这个账号的分两级：
//
//   - 前台：人发起、有人在页面上等的——发往网易（要凭证、读现状、写作品之前的读与写作品）、作品操作（提审 / 撤回 / 挂到主包前后的
//     读与写）、测试连接、登录与导入 Cookie、清除凭据、重读现状、手动刷新作品列表。调用方用 Foreground 标在 ctx 上；本包里只会由人
//     发起的入口（Check、Login / LoginWith、Relogin、AnswerChallenge、ImportCookie / ImportCookieWith、ClearCredentials、
//     ReadItemDetail，以及 write.go 的 GetFileToken、WriteItem、OperateWork、ListWorks）自己标。
//   - 后台：其余的（定时拉取、保活、定时读结算单与表单配置、通知要读的几样）。没有标记的一律按后台（保守）。
//
// 规则：
//
//  1. 锁空出来时先给等着的前台（前台之间、后台之间各按先来后到）。
//  2. 后台拿到锁以后、发这次调用的第一个请求之前，先等到能发：离上一个请求够 MinInterval，并且前台用完这个账号（发过请求的那次
//     占用放开）之后 ForegroundGrace（默认 5 秒）内不发——给前台的下一步留位置：发往网易是"要凭证 → 传文件 → 要下一个凭证"，传
//     文件不占账号的锁，锁在两个凭证之间是空着的。等的时候来了前台，就把锁让给它、自己排回后台的最前面。已经发出去的后台请求不
//     打断（等它回来或超时）；一次调用里的后续请求（表单配置的三个请求、自动重新登录之后的重试）也不让。拉流水时订单请求超时后
//     拆开重拉的每一段各是一次调用，各让一次。
//  3. 不饿死后台：有后台在等、而锁在前台手上，算"前台连续占用"——从这一串开始（后台排在前台后面、或者前台越过排着的后台拿到锁的
//     那一刻）起，前台已经用了 starveRequests（20）次（发出的每个请求算一次，占着锁一个请求也没发就放开的也算一次）、或者过了
//     starveAfter（60 秒），下一个就给后台：锁空出来先给它，它拿到以后不让、不等余量，只守限速。只有后台真的用过一次锁（发出了
//     请求），或者等着的后台都没了（排着的走了、占着锁的也不是后台）才重新计。
//
// 前台从排队到发出第一个请求等了 slowForegroundWait（10 秒）以上、其间账号被后台占过的，记一行 INFO（账号、等了多久），便于以后
// 判断这几条够不够。
//
// 排队的时间不算进 flow.WithCallTimeout 的超时：begin 排队时调 flow.EnterQueue（见 manager.go），排队超过上限按"账号正忙"返回。
//
// 认人：lock 返回这一次的持有凭据（begin 交回给调用方），unlock 要带上它。不是此刻占着锁的那一次的放开（锁空着，或者已经交给了
// 别人之后原来的又放一次）不做交接、记一行 ERROR（测试里 panic），免得把别人的锁交出去、两个调用同时占着账号。后台让过路以后
// 再轮到，持有凭据换成新的（backgroundTurn 交回）。

const (
	// DefaultForegroundGrace：前台用完一个账号之后，后台至少再等这么久才在这个账号上开始新的请求（见规则 2）。
	DefaultForegroundGrace = 5 * time.Second
	// starveRequests、starveAfter：有后台在等时，前台连续用了这么多次、或者连续占了这么久，下一个给后台（见规则 3）。
	starveRequests = 20
	starveAfter    = 60 * time.Second
	// slowForegroundWait：前台因为后台等了这么久以上记一行 INFO。
	slowForegroundWait = 10 * time.Second
)

// panicOnBadUnlock：不该有的放开（锁空着，或者带的不是此刻持有者的凭据）时 panic（测试里打开）；平时只记一行 ERROR。
var panicOnBadUnlock bool

// errBusy：排队等账号超过了 flow.WithCallTimeout 的上限，这次没调网易（errors.Is(err, flow.ErrAccountBusy) 为真）。不是网易出错。
func errBusy() error {
	return fmt.Errorf("%w：排队等这个账号超过了上限，这次没调网易", flow.ErrAccountBusy)
}

type foregroundKey struct{}

// Foreground 返回标成前台（人发起、有人在等）的 ctx：经它在本包里调网易时排在后台的前面（见上面的规则）。标过的原样返回。
// 标记跟着 ctx 往下传（context.WithoutCancel、WithCancel 派生的都还在）。
func Foreground(ctx context.Context) context.Context {
	if IsForeground(ctx) {
		return ctx
	}
	return context.WithValue(ctx, foregroundKey{}, true)
}

// IsForeground 报告 ctx 是不是标成了前台；没有标记的按后台。
func IsForeground(ctx context.Context) bool {
	v, _ := ctx.Value(foregroundKey{}).(bool)
	return v
}

// waiter 是排队等账号的锁的一个调用。
type waiter struct {
	fg    bool
	since time.Time     // 开始排队的时刻（让过路的后台保留最初的）
	ready chan struct{} // 锁交到它手上时关闭；直接拿到锁的为 nil
	// 以下在 queue.mu 里读写。
	granted bool // 锁已经交给它
	byBG    bool // 前台：排队期间账号被后台占着过（写 INFO 用）
}

// queue 是账号的锁和排队的状态，都在 mu 里读写。
type queue struct {
	mu sync.Mutex

	held      bool      // 有调用占着锁
	holder    *waiter   // 占着锁的那一次（lock 交回给调用方的持有凭据，unlock 认它）
	holderFG  bool      // 占着的是前台
	holdSince time.Time // 占着的那个开始排队的时刻
	holdByBG  bool      // 占着的那个（前台）排队时等过后台
	holdSent  bool      // 占着的那个这次已经发过请求

	fg, bg []*waiter // 排着的，各按先来后到（让过路的后台排在后台的最前面）
	// fgArrived 在有前台排进来时关闭（之后有人要等再建一个）：正等着能发的后台醒来让路。
	fgArrived chan struct{}

	lastFGDone time.Time // 上一个发过请求的前台放开锁的时刻（规则 2 的余量从它算起）

	// 规则 3 的"前台连续占用"：这一串开始的时刻、前台用了几次。清零见 resetStreakLocked 的调用处。
	streakStart time.Time
	streakCount int
}

// starvedLocked 报告排着的后台是不是该轮到了（规则 3）。
func (q *queue) starvedLocked(now time.Time) bool {
	return !q.streakStart.IsZero() && (q.streakCount >= starveRequests || now.Sub(q.streakStart) >= starveAfter)
}

// startStreakLocked：这一串前台连续占用从 now 开始（已经开始了的不动）。
func (q *queue) startStreakLocked(now time.Time) {
	if q.streakStart.IsZero() {
		q.streakStart = now
	}
}

func (q *queue) resetStreakLocked() { q.streakStart, q.streakCount = time.Time{}, 0 }

// noBackgroundLocked：没有后台在等这个账号——排着的没有，占着锁的也不是后台。
func (q *queue) noBackgroundLocked() bool { return len(q.bg) == 0 && !(q.held && !q.holderFG) }

// lock 拿账号的锁，按 ctx 是前台还是后台排队（见规则 1、3），返回这一次的持有凭据：放的时候交回给 unlock。ctx 取消时返回它的
// 错误，不占锁。
func (s *accountState) lock(ctx context.Context) (*waiter, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	now := s.m.now()
	w := &waiter{fg: IsForeground(ctx), since: now}
	q := &s.q
	q.mu.Lock()
	if !q.held {
		s.grantLocked(w, now)
		q.mu.Unlock()
		return w, nil
	}
	w.ready = make(chan struct{})
	s.enqueueLocked(w, false, now)
	q.mu.Unlock()
	if err := s.await(ctx, w); err != nil {
		return nil, err
	}
	return w, nil
}

// unlock 放开 tok 这一次占着的锁，交给下一个（规则 1、3）。tok 不是此刻占着锁的那一次（锁空着，或者已经交给了别人）时不做交接——
// 那是程序错误（多放了一次），交出去就会两个调用同时占着账号——记一行 ERROR（测试里 panic）。
func (s *accountState) unlock(tok *waiter) {
	now := s.m.now()
	q := &s.q
	q.mu.Lock()
	if !q.held || tok == nil || q.holder != tok {
		held := q.held
		q.mu.Unlock()
		s.badUnlock(held)
		return
	}
	defer q.mu.Unlock()
	switch {
	case q.holderFG && q.holdSent:
		q.lastFGDone = now
	case q.holderFG && len(q.bg) > 0:
		q.startStreakLocked(now) // 占着锁没发请求：也算前台用了一次（规则 3）
		q.streakCount++
	case !q.holderFG && (q.holdSent || len(q.bg) == 0):
		q.resetStreakLocked() // 后台真的用过一次锁了，或者没有后台在等了
	}
	s.handOffLocked(now)
}

// badUnlock 记下一次不该有的放开（见 unlock）：held 为真时锁在别人手上，为假时锁空着。
func (s *accountState) badUnlock(held bool) {
	msg := "账号的锁没占着却被放开（程序错误），没有交给下一个"
	if held {
		msg = "账号的锁已经交给了别人，原来的又放了一次（程序错误），没有把别人的锁交出去"
	}
	if panicOnBadUnlock {
		panic("accounts: " + msg)
	}
	log := s.m.Log
	if log == nil {
		log = slog.Default()
	}
	log.Error(msg, "account", s.id)
}

// enqueueLocked 把 w 排进队里；front：排在后台的最前面（让过路的后台）。前台排进来时叫醒正等着能发的后台；后台排在占着锁的前台
// 后面时，前台连续占用从这时算起（规则 3）。
func (s *accountState) enqueueLocked(w *waiter, front bool, now time.Time) {
	q := &s.q
	if w.fg {
		w.byBG = q.held && !q.holderFG
		q.fg = append(q.fg, w)
		if q.fgArrived != nil {
			close(q.fgArrived)
			q.fgArrived = nil
		}
		return
	}
	if q.held && q.holderFG {
		q.startStreakLocked(now)
	}
	if front {
		q.bg = slices.Insert(q.bg, 0, w)
	} else {
		q.bg = append(q.bg, w)
	}
}

// await 等 w 轮到。ctx 先取消时把它从队里拿掉（这时锁恰好已经交给它的，交给下一个），返回 ctx 的错误。
func (s *accountState) await(ctx context.Context, w *waiter) error {
	select {
	case <-w.ready:
		return nil
	case <-ctx.Done():
	}
	q := &s.q
	q.mu.Lock()
	if w.granted {
		q.mu.Unlock()
		s.unlock(w)
		return ctx.Err()
	}
	if w.fg {
		q.fg = slices.DeleteFunc(q.fg, func(x *waiter) bool { return x == w })
	} else {
		q.bg = slices.DeleteFunc(q.bg, func(x *waiter) bool { return x == w })
		if q.noBackgroundLocked() {
			q.resetStreakLocked() // 等着的后台都没了（占着锁的后台还算在等：它可能正按规则 3 等间隔）
		}
	}
	q.mu.Unlock()
	return ctx.Err()
}

// handOffLocked 把锁交给下一个：后台该轮到了（规则 3）或者没有前台在等时给后台，否则给前台；都没有就空着。
func (s *accountState) handOffLocked(now time.Time) {
	q := &s.q
	var w *waiter
	switch {
	case len(q.bg) > 0 && (len(q.fg) == 0 || q.starvedLocked(now)):
		w, q.bg = q.bg[0], q.bg[1:]
	case len(q.fg) > 0:
		w, q.fg = q.fg[0], q.fg[1:]
	default:
		q.held, q.holder = false, nil
		return
	}
	s.grantLocked(w, now)
}

// grantLocked 把锁交给 w。交给后台时，排着的前台都记下"等过后台"；前台越过排着的后台拿到锁时，前台连续占用从这时算起。
func (s *accountState) grantLocked(w *waiter, now time.Time) {
	q := &s.q
	q.held, q.holder, q.holderFG, q.holdSince, q.holdByBG, q.holdSent = true, w, w.fg, w.since, w.byBG, false
	if w.fg {
		if len(q.bg) > 0 {
			q.startStreakLocked(now)
		}
	} else {
		for _, f := range q.fg {
			f.byBG = true
		}
	}
	w.granted = true
	if w.ready != nil {
		close(w.ready)
	}
}

// backgroundTurn 在后台拿到锁（持有凭据 tok）以后、发第一个请求之前调用：等到能发（规则 2），等的时候来了前台就让（排回后台的
// 最前面，轮到了接着等——让过一次，持有凭据就换了一个）；后台该轮到了（规则 3）时不让、不等余量。返回 nil 错误时占着锁、可以发，
// 返回的是此刻的持有凭据；返回错误（ctx 取消）时不占锁。
func (m *Manager) backgroundTurn(ctx context.Context, st *accountState, tok *waiter) (*waiter, error) {
	q := &st.q
	for {
		gap, changed := m.interval()
		q.mu.Lock()
		now := m.now()
		starved := q.starvedLocked(now)
		if len(q.fg) > 0 && !starved {
			if q.holder != tok {
				q.mu.Unlock()
				st.badUnlock(true)
				return nil, errProgram
			}
			w := &waiter{since: q.holdSince, ready: make(chan struct{})}
			st.enqueueLocked(w, true, now)
			st.handOffLocked(now) // 有前台在等、后台还没轮到：交给前台
			q.mu.Unlock()
			if err := st.await(ctx, w); err != nil {
				return nil, err
			}
			tok = w
			continue
		}
		if gap <= 0 {
			q.mu.Unlock()
			return tok, nil
		}
		var next time.Time
		if !st.lastRequest.IsZero() {
			next = st.lastRequest.Add(gap)
		}
		if m.ForegroundGrace > 0 && !starved && !q.lastFGDone.IsZero() {
			if grace := q.lastFGDone.Add(m.ForegroundGrace); grace.After(next) {
				next = grace
			}
		}
		if !now.Before(next) {
			q.mu.Unlock()
			return tok, nil
		}
		if q.fgArrived == nil {
			q.fgArrived = make(chan struct{})
		}
		arrived := q.fgArrived
		q.mu.Unlock()
		if err := m.sleepUnless(ctx, next.Sub(now), changed, arrived); err != nil {
			st.unlock(tok)
			return nil, err
		}
	}
}

// noteSent 记下占着锁的调用刚放行了一个请求（throttle 里调用）：前台在有后台等着时算进连续占用（规则 3）；前台的第一个请求
// 因为后台等了 slowForegroundWait 以上时记一行 INFO。
func (m *Manager) noteSent(st *accountState, now time.Time) {
	q := &st.q
	q.mu.Lock()
	first := !q.holdSent
	q.holdSent = true
	var waited time.Duration
	if q.holderFG {
		if len(q.bg) > 0 {
			q.startStreakLocked(now)
			q.streakCount++
		}
		if first && q.holdByBG {
			waited = now.Sub(q.holdSince)
		}
	}
	q.mu.Unlock()
	if waited >= slowForegroundWait && m.Log != nil {
		m.Log.Info("前台的网易请求等后台的请求等了较久", "account", st.id, "waited", waited.Round(100*time.Millisecond).String())
	}
}
