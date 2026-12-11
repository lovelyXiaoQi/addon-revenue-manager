package api

import (
	"container/list"
	"net/http"
	"sync"
	"time"

	"golang.org/x/time/rate"
)

// 给写请求（GET、HEAD、OPTIONS 以外）限速，两层令牌桶，两层都有余量才放行：
//
//   - 按会话：每个会话一个桶，最多 writeBurst 个，每秒补 writeRefill 个。界面上一次操作最多连发几个写请求（批量设置
//     时也就十来个），一个人手动操作一分钟也点不出几十次；脚本刷接口（复审时一个普通成员每秒能刷四千多次"退出其他
//     地方的登录"，每次写一行审计）被压到每秒 1 次。
//   - 按账号：同一个账号的全部会话共用一个桶，最多 accountWriteBurst 个，每秒补 accountWriteRefill 个。一个账号最多
//     10 个会话、10 分钟能登录 20 次，只按会话限速时开几个会话就成倍放大；一个人同时开着四个浏览器各自操作，加起来
//     也就两三个会话的突发量，持续速度一个人点不到每秒 1 次。
//
// 超了回答 429 rate_limited，带 Retry-After。没登录的请求不在这里限：登录有自己的限次（internal/auth 的 Throttle），
// 其余接口没登录直接 401。退出登录不限（见 logoutPath）。
//
// 凭个人访问令牌来的写请求：按会话的那一层换成按令牌（每个令牌一个桶，大小、补充速度同按会话的），按账号的那一层和网页
// 共用（一个人的网页和 AI 工具加起来受同一个上限）。令牌的读请求另有按令牌的桶（tokenReadBurst，挡住 AI 循环刷接口）。
const (
	writeBurst         = 30
	writeRefill        = 1 // 每秒
	accountWriteBurst  = 60
	accountWriteRefill = 1 // 每秒
	// 多久没写过的桶可以丢掉：桶早就补满了，重建一个是一样的。
	writeIdle = 10 * time.Minute
)

type writeLimiter struct {
	mu        sync.Mutex
	now       func() time.Time
	session   bucketSpec
	account   bucketSpec
	buckets   map[bucketKey]*writeBucket
	lastSweep time.Time
}

type bucketSpec struct {
	burst  int
	refill rate.Limit
}

// bucketKey 是一个桶：按会话的（id 是会话 id）、按账号的（id 是账号 id）或按访问令牌的（id 是令牌 id）。
type bucketKey struct {
	kind bucketKind
	id   int64
}

type bucketKind uint8

const (
	bucketSession bucketKind = iota
	bucketAccount
	bucketToken
)

type writeBucket struct {
	l    *rate.Limiter
	seen time.Time
}

// spec：burst、refill 为 0（或小于 0）时取默认值。
func spec(burst int, refill float64, defBurst int, defRefill float64) bucketSpec {
	if burst <= 0 {
		burst = defBurst
	}
	if refill <= 0 {
		refill = defRefill
	}
	return bucketSpec{burst: burst, refill: rate.Limit(refill)}
}

// newWriteLimiter：各项为 0 时取默认值（按会话 30、1，按账号 60、1）。
func newWriteLimiter(now func() time.Time, burst int, refill float64, accountBurst int, accountRefill float64) *writeLimiter {
	if now == nil {
		now = time.Now
	}
	return &writeLimiter{now: now, session: spec(burst, refill, writeBurst, writeRefill),
		account: spec(accountBurst, accountRefill, accountWriteBurst, accountWriteRefill), buckets: map[bucketKey]*writeBucket{}}
}

func (w *writeLimiter) bucket(k bucketKey, s bucketSpec, now time.Time) *rate.Limiter {
	b := w.buckets[k]
	if b == nil {
		b = &writeBucket{l: rate.NewLimiter(s.refill, s.burst)}
		w.buckets[k] = b
	}
	b.seen = now
	return b.l
}

// allow 判断这个会话（属于账号 userID）现在能不能再发一个写请求；不能时返回要等多久。两层都要有余量，
// 有一层不够时两层都不扣。
func (w *writeLimiter) allow(sessionID, userID int64) (bool, time.Duration) {
	return w.allowKey(bucketKey{kind: bucketSession, id: sessionID}, userID)
}

// allowToken 同 allow，按会话的那一层换成按访问令牌 tokenID 的（大小、补充速度相同），按账号的那一层和网页共用。
func (w *writeLimiter) allowToken(tokenID, userID int64) (bool, time.Duration) {
	return w.allowKey(bucketKey{kind: bucketToken, id: tokenID}, userID)
}

func (w *writeLimiter) allowKey(first bucketKey, userID int64) (bool, time.Duration) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	if now.Sub(w.lastSweep) > time.Minute {
		for k, b := range w.buckets {
			if now.Sub(b.seen) > writeIdle {
				delete(w.buckets, k)
			}
		}
		w.lastSweep = now
	}
	rs := w.bucket(first, w.session, now).ReserveN(now, 1)
	ra := w.bucket(bucketKey{kind: bucketAccount, id: userID}, w.account, now).ReserveN(now, 1)
	wait := max(rs.DelayFrom(now), ra.DelayFrom(now))
	if wait > 0 {
		rs.CancelAt(now)
		ra.CancelAt(now)
		return false, wait
	}
	return true, 0
}

// rekey 把按会话的桶从 from 接到 to：身份确认换发会话时用，按会话的余量不因换了令牌而重新装满。
// 按账号的桶本来就按账号 id，不受影响。
func (w *writeLimiter) rekey(from, to int64) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if b, ok := w.buckets[bucketKey{kind: bucketSession, id: from}]; ok {
		delete(w.buckets, bucketKey{kind: bucketSession, id: from})
		w.buckets[bucketKey{kind: bucketSession, id: to}] = b
	}
}

func errRateLimited(wait time.Duration) *httpError {
	e := newHTTPError(http.StatusTooManyRequests, "rate_limited", "操作太频繁，请稍后再试")
	secs := max(int64((wait+time.Second-1)/time.Second), 1)
	e.RetryAfter = &secs
	return e
}

// logoutPath 是退出登录：它不受写请求限速挡。退出是恢复手段（别的设备、批量操作刚把余量用光时也要能退出本机），
// 每次成功的退出都结束了这个会话，同一枚令牌刷不出第二次（失效的会话退出是不加载会话、不写任何东西的空操作）。
const logoutPath = "/api/auth/logout"

// limitWrites 在登录检查之后、CSRF 检查之前，对已登录的写请求限速（会话的按会话、令牌的按令牌，都再按账号）。退出登录除外；
// 传一片（PUT /api/uploads/{upload_id}）也除外：一个 50 MB 的视频就是 25 个请求，它有自己的限制（同一个用户一片、全站两片，
// 见 submissions.Gate）。凭访问令牌来的读请求按令牌另有一个桶（tokenReads）。
func (s *Server) limitWrites(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p := principalOf(r.Context())
		switch {
		case p == nil:
		case !isUnsafeMethod(r.Method):
			if p.TokenID != 0 {
				if ok, wait := s.tokenReads.take(p.TokenID); !ok {
					writeError(w, errRateLimited(wait))
					return
				}
			}
		case isChunkUpload(r):
		case p.TokenID != 0:
			if ok, wait := s.writes.allowToken(p.TokenID, p.UserID); !ok {
				writeError(w, errRateLimited(wait))
				return
			}
		case !(r.Method == http.MethodPost && r.URL.EscapedPath() == logoutPath):
			if ok, wait := s.writes.allow(p.SessionID, p.UserID); !ok {
				writeError(w, errRateLimited(wait))
				return
			}
		}
		next.ServeHTTP(w, r)
	})
}

// 访问令牌的读请求：每个令牌每分钟 120 次（桶 120 个，每秒补 2 个），超了 429 rate_limited（带 retry_after）。
const (
	tokenReadBurst  = 120
	tokenReadRefill = 2 // 每秒
)

// tokenLimiterKeys 是 keyLimiter 最多记几个键：能换很多来访地址的人（IPv6）不能把表撑大（评审 r7 L4）。超了丢最久没动的那个
// （它的桶多半已经补满了，丢掉最多让那个地址早一点再试）。每个键百来字节，一万个不到几 MB。
const tokenLimiterKeys = 10000

// keyLimiter 是按键分桶的令牌桶（访问令牌的读请求按令牌编号、认令牌失败按来访地址）。多久没动过的桶丢掉（桶早就补满了）；
// 键最多 max 个，按最近动过的先后排成一列，超了从最久没动的那头丢。
type keyLimiter[K comparable] struct {
	mu      sync.Mutex
	now     func() time.Time
	spec    bucketSpec
	idle    time.Duration
	max     int
	buckets map[K]*list.Element // 值是 *keyBucket[K]
	order   *list.List          // 最近动过的在前
}

type keyBucket[K comparable] struct {
	key  K
	l    *rate.Limiter
	seen time.Time
}

// newKeyLimiter：maxKeys 是最多记几个键（至少 1）。
func newKeyLimiter[K comparable](now func() time.Time, s bucketSpec, maxKeys int) *keyLimiter[K] {
	if now == nil {
		now = time.Now
	}
	// 从空补到满要多久：不到 writeIdle 的按 writeIdle 算（丢掉之前一定补满了）。
	idle := max(writeIdle, time.Duration(float64(s.burst)/float64(s.refill)*float64(time.Second)))
	return &keyLimiter[K]{now: now, spec: s, idle: idle, max: max(maxKeys, 1), buckets: map[K]*list.Element{}, order: list.New()}
}

// limiter 返回键 k 的桶（没有就建一个满的）。调用方持锁。
func (l *keyLimiter[K]) limiter(k K, now time.Time) *rate.Limiter {
	// 从最久没动的那头丢掉闲置的：列表按最近动过的先后排，碰到一个还没闲置够的就停。
	for e := l.order.Back(); e != nil; e = l.order.Back() {
		b := e.Value.(*keyBucket[K])
		if now.Sub(b.seen) <= l.idle {
			break
		}
		l.order.Remove(e)
		delete(l.buckets, b.key)
	}
	if e, ok := l.buckets[k]; ok {
		b := e.Value.(*keyBucket[K])
		b.seen = now
		l.order.MoveToFront(e)
		return b.l
	}
	if len(l.buckets) >= l.max {
		oldest := l.order.Back()
		l.order.Remove(oldest)
		delete(l.buckets, oldest.Value.(*keyBucket[K]).key)
	}
	b := &keyBucket[K]{key: k, l: rate.NewLimiter(l.spec.refill, l.spec.burst), seen: now}
	l.buckets[k] = l.order.PushFront(b)
	return b.l
}

// size 是现在记着几个键（测试用）。
func (l *keyLimiter[K]) size() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.buckets)
}

// take 从键 k 的桶里扣一个；不够时不扣，返回要等多久。
func (l *keyLimiter[K]) take(k K) (bool, time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	r := l.limiter(k, now).ReserveN(now, 1)
	if wait := r.DelayFrom(now); wait > 0 {
		r.CancelAt(now)
		return false, wait
	}
	return true, 0
}

// 读请求一般不限速；只有算起来贵的几个只读接口（本期收益预估、网易结算单列表）按人、按接口限：每人每个接口每分钟 30 次（桶 30 个，
// 每 2 秒补 1 个），超了 429 rate_limited（带 retry_after）。结果本来就有缓存（见 routes_estimate.go），这里挡的是一个人开着
// 很多连接狂刷、把库的连接池占满。
const (
	readBurst  = 30
	readRefill = 0.5 // 每秒
)

type readLimiter struct {
	mu        sync.Mutex
	now       func() time.Time
	buckets   map[readKey]*writeBucket
	lastSweep time.Time
}

// readKey 是一个桶：哪个账号、哪个接口。
type readKey struct {
	userID int64
	what   string
}

func newReadLimiter(now func() time.Time) *readLimiter {
	if now == nil {
		now = time.Now
	}
	return &readLimiter{now: now, buckets: map[readKey]*writeBucket{}}
}

// check 判断账号 userID 现在能不能再调一次接口 what；不能时返回 429 rate_limited。
func (l *readLimiter) check(userID int64, what string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	now := l.now()
	if now.Sub(l.lastSweep) > time.Minute {
		for k, b := range l.buckets {
			if now.Sub(b.seen) > writeIdle {
				delete(l.buckets, k)
			}
		}
		l.lastSweep = now
	}
	k := readKey{userID, what}
	b := l.buckets[k]
	if b == nil {
		b = &writeBucket{l: rate.NewLimiter(readRefill, readBurst)}
		l.buckets[k] = b
	}
	b.seen = now
	r := b.l.ReserveN(now, 1)
	if wait := r.DelayFrom(now); wait > 0 {
		r.CancelAt(now)
		return errRateLimited(wait)
	}
	return nil
}
