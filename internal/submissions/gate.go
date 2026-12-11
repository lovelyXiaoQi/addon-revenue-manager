package submissions

import (
	"context"
	"fmt"
	"net/http"
	"sync"
	"time"

	"arris/internal/apperr"
)

// Gate 是按人、全站的并发上限，多的不排队，直接回 429 带 retry_after。两处用它：
//
//   - 传一片（NewChunkGate）：同一个用户同一时间最多一片在传，全站最多两片。中转的出口只有 3 Mbps，两片同时传已经占满；
//     再多只会让每一片都慢到读超时。被挡回去的是 429 upload_busy，客户端过 retry_after 重发同一片（偏移不变）。它不按
//     普通写请求限速（一个 50 MB 的视频就是 25 个请求）。
//   - 取大文件（NewDownloadGate）：每人同时最多 MaxDownloadsPerUser 个，多的 429 download_busy（评审 L4：一个账号开很多个
//     很慢的下载，每个占住一个连接、一个打开的文件）。只管资源包、视频（BigDownload），图片不占名额（复查 N2）。
//
// 公平（复查 N3）：名额满了被挡回去的人记下来（"在等"）。空出来的名额先给等得最久的：排在他前面、还在等的人数不少于空着的
// 名额时，他也被挡回去。没在等的人——刚放回名额又来要的、新来的——排在所有在等的人后面。所以有别人在等时，刚传完一片的人
// 下一片要排到后面，同一个人不能一直占着全站的名额而让别人一直 429。挡回去之后 waitWindow 里没再来要的当作不等了（空出的
// 名额最多为他留这么久）。
//
// 连续占用的上限（只有传一片的 Gate 有，复查 N3）：一个人连续占着名额（放回之后 holdGap 内又占上也算连续）满 maxHold、
// 这时又有别人在等，他就 cooldown 内拿不到名额（retry_after 是剩下的时间）。没人在等时不限。
type Gate struct {
	mu      sync.Mutex
	perUser int
	total   int
	users   map[int64]int
	busy    int
	code    string
	userMsg string
	fullMsg string
	retry   time.Duration
	// now 是时钟（测试里换掉）；nil 时用 time.Now。
	now func() time.Time

	waiting map[int64]waitEntry

	maxHold  time.Duration // 0：不限
	cooldown time.Duration
	holds    map[int64]*holdEntry
}

// waitEntry 是一个在等名额的人：第一次被挡回去的时刻（排队的先后）、最近一次被挡回去的时刻（多久没来要就当作不等了）。
type waitEntry struct{ since, last time.Time }

// holdEntry 是一个人连续占用名额的情况。
type holdEntry struct {
	since    time.Time // 这一轮连续占用开始的时刻
	released time.Time // 最近一次把名额都放回的时刻（还占着时不看它）
	until    time.Time // 冷却到这个时刻（零值：没在冷却）
}

const (
	// gateRetry：被挡回去的那一片建议多久后再试。2 MiB 在 350 KB/s 下约 6 秒，等一半差不多就轮到了。
	gateRetry = 3 * time.Second
	// gateWaitRounds：被挡回去之后几个 retry 的时间里没再来要的，当作不等了。
	gateWaitRounds = 4
	// chunkHoldGap：放回名额之后这么久之内又占上，算同一轮连续占用（客户端传完一片马上传下一片，中间只隔一个来回）。
	chunkHoldGap = 5 * time.Second
)

// NewGate 返回一个 Gate：同一个用户最多 perUser 个名额，全站最多 total 个；有公平，不限连续占用。
func NewGate(perUser, total int) *Gate {
	return &Gate{perUser: max(perUser, 1), total: max(total, 1), users: map[int64]int{}, code: "upload_busy",
		userMsg: "你已经有一片正在上传，请等它传完", fullMsg: "上传通道正忙，请稍后再试", retry: gateRetry,
		waiting: map[int64]waitEntry{}, holds: map[int64]*holdEntry{}}
}

// NewChunkGate 返回传一片用的 Gate：同一个用户一片、全站两片，连续占用满 MaxChunkHold 而有别人在等时冷却
// ChunkHoldCooldown。
func NewChunkGate() *Gate {
	g := NewGate(1, 2)
	g.maxHold, g.cooldown = MaxChunkHold, ChunkHoldCooldown
	return g
}

// NewDownloadGate 返回取大文件用的 Gate：每人同时最多 perUser 个，全站不限。
func NewDownloadGate(perUser int) *Gate {
	return &Gate{perUser: max(perUser, 1), total: 1 << 30, users: map[int64]int{}, code: "download_busy",
		userMsg: "同时下载的文件太多，请等前面的下载完", fullMsg: "下载通道正忙，请稍后再试", retry: 5 * time.Second,
		waiting: map[int64]waitEntry{}, holds: map[int64]*holdEntry{}}
}

func (g *Gate) clock() time.Time {
	if g.now == nil {
		return time.Now()
	}
	return g.now()
}

func (g *Gate) deny(msg string, after time.Duration) error {
	return &RetryError{After: after, app: apperr.New(http.StatusTooManyRequests, g.code, msg)}
}

// Acquire 为用户 userID 占一个名额，返回放回名额的函数（放几次都只算一次）；占不到时返回 429：
//
//  1. 他自己已经占满 perUser 个：userMsg；
//  2. 他在冷却：剩下的时间后再试；
//  3. 他连续占用满了 maxHold、又有别人在等：开始冷却；
//  4. 排在他前面、还在等的人数不少于空着的名额（名额满了时总是这样）：记下他在等，fullMsg。
func (g *Gate) Acquire(userID int64) (func(), error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	now := g.clock()
	g.forget(now)
	if g.users[userID] >= g.perUser {
		return nil, g.deny(g.userMsg, g.retry)
	}
	h := g.holds[userID]
	if h != nil && now.Before(h.until) {
		return nil, g.deny(g.holdMsg(), h.until.Sub(now))
	}
	streak := h != nil && !h.since.IsZero() && (g.users[userID] > 0 || now.Sub(h.released) <= chunkHoldGap)
	if g.maxHold > 0 && streak && now.Sub(h.since) >= g.maxHold && g.othersWaiting(userID) {
		h.until, h.since = now.Add(g.cooldown), time.Time{}
		return nil, g.deny(g.holdMsg(), g.cooldown)
	}
	if g.ahead(userID) >= g.total-g.busy {
		w, ok := g.waiting[userID]
		if !ok {
			w.since = now
		}
		w.last = now
		g.waiting[userID] = w
		return nil, g.deny(g.fullMsg, g.retry)
	}
	delete(g.waiting, userID)
	if h == nil {
		h = &holdEntry{}
		g.holds[userID] = h
	}
	if !streak {
		h.since = now
	}
	g.users[userID]++
	g.busy++
	var once sync.Once
	return func() {
		once.Do(func() {
			g.mu.Lock()
			defer g.mu.Unlock()
			g.busy--
			if g.users[userID]--; g.users[userID] <= 0 {
				delete(g.users, userID)
				h.released = g.clock()
			}
		})
	}, nil
}

// ahead 是排在 userID 前面、还在等的人数：他在等时是比他先开始等的（同时开始的按编号），没在等时是所有在等的人。
func (g *Gate) ahead(userID int64) int {
	mine, waiting := g.waiting[userID]
	n := 0
	for id, w := range g.waiting {
		if id == userID {
			continue
		}
		if !waiting || w.since.Before(mine.since) || (w.since.Equal(mine.since) && id < userID) {
			n++
		}
	}
	return n
}

func (g *Gate) othersWaiting(userID int64) bool {
	for id := range g.waiting {
		if id != userID {
			return true
		}
	}
	return false
}

// forget 忘掉不再等的人（waitWindow 里没再来要），和已经结束的连续占用（名额都放回超过 holdGap、也不在冷却）。
func (g *Gate) forget(now time.Time) {
	window := gateWaitRounds * g.retry
	for id, w := range g.waiting {
		if now.Sub(w.last) > window {
			delete(g.waiting, id)
		}
	}
	for id, h := range g.holds {
		if g.users[id] == 0 && now.Sub(h.released) > chunkHoldGap && !now.Before(h.until) {
			delete(g.holds, id)
		}
	}
}

func (g *Gate) holdMsg() string {
	return fmt.Sprintf("你已连续上传 %s，有别人在等，%s后继续", durationText(g.maxHold), durationText(g.cooldown))
}

// durationText 把整分钟写成"N 分钟"，别的写成"N 秒"。
func durationText(d time.Duration) string {
	if d >= time.Minute && d%time.Minute == 0 {
		return fmt.Sprintf("%d 分钟", d/time.Minute)
	}
	return fmt.Sprintf("%d 秒", (d+time.Second-1)/time.Second)
}

// inspectTurn 等一个做进门检查的名额（全站 MaxConcurrentInspections 个，多的排队）；ctx 结束了就不等了。
func (s *Store) inspectTurn(ctx context.Context) (func(), error) {
	s.inspectOnce.Do(func() { s.inspectSem = make(chan struct{}, MaxConcurrentInspections) })
	select {
	case s.inspectSem <- struct{}{}:
		var once sync.Once
		return func() { once.Do(func() { <-s.inspectSem }) }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}
