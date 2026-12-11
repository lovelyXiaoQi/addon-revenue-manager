package qqbot

import (
	"context"
	"errors"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"
)

// 本文件是建会话的记账（会话配额、本机拨号的滚动窗口）、几个 Stream 共用的拨号上限，以及网关地址的校验。

// GatewayHostSuffix：网关地址的主机必须在这个域名下（端口只能是 443）。官方“获取带分片 WSS 接入点”和“WebSocket 方式”
// 两页的示例都是 wss://api.bot.qq.com/websocket/，旧文档和 botgo 用 api.sgroup.qq.com；两者都在 qq.com 下。
const GatewayHostSuffix = ".qq.com"

// ValidGatewayURL 是生产环境对网关地址的要求：wss://、主机在 GatewayHostSuffix 下、端口为空或 443、不带用户名密码。
// 新取到的、记账里缓存的、恢复用的地址都过这一道。
func ValidGatewayURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "wss" || u.User != nil || u.Opaque != "" || u.Host == "" {
		return false
	}
	if p := u.Port(); p != "" && p != "443" {
		return false
	}
	host := strings.ToLower(u.Hostname())
	return strings.HasSuffix(host, GatewayHostSuffix) && len(host) > len(GatewayHostSuffix) && !strings.HasPrefix(host, ".")
}

// QuotaLedger 是一个机器人建会话的记账：腾讯最近一次给的配额，加本机最近 24 小时每次拨号的时刻（拨号前先预扣、先存，
// 崩溃也算数）。ResetKnown 为假时 reset_after 不合规：RecheckAt 只表示“可以再查一次”，不表示配额已经重置。
type QuotaLedger struct {
	AppID          string      `json:"app_id"`
	URL            string      `json:"url"`
	Total          int         `json:"total"`
	Remaining      int         `json:"remaining"`
	MaxConcurrency int         `json:"max_concurrency"`
	ResetKnown     bool        `json:"reset_known"`
	ResetAt        time.Time   `json:"reset_at"`
	RecheckAt      time.Time   `json:"recheck_at"`
	SampledAt      time.Time   `json:"sampled_at"`
	Dials          []time.Time `json:"dials"`
}

// QuotaStore 存会话记账。UpdateQuota 在一把锁（或一个事务）里读出记账、交给 fn 改，fn 返回 nil 才存回去：
// 几个 Stream、几个进程共用一份记账时，检查各道闸门和预扣都在 fn 里做，不会两边各扣一次、也不会拿旧的记账做决定。
// 存不进去时返回错误，Stream 不拨号。
type QuotaStore interface {
	UpdateQuota(ctx context.Context, fn func(q *QuotaLedger) error) error
}

// MemoryQuota 是只记在内存里的 QuotaStore（零值可用）。同一个进程里几个 Stream 先后或同时用同一个机器人时共用一个。
type MemoryQuota struct {
	mu sync.Mutex
	q  QuotaLedger
}

func (m *MemoryQuota) UpdateQuota(ctx context.Context, fn func(q *QuotaLedger) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	q := m.q
	q.Dials = slices.Clone(m.q.Dials)
	if err := fn(&q); err != nil {
		return err
	}
	q.Dials = slices.Clone(q.Dials)
	m.q = q
	return nil
}

// Snapshot 返回记账的一份拷贝。
func (m *MemoryQuota) Snapshot() QuotaLedger {
	m.mu.Lock()
	defer m.mu.Unlock()
	q := m.q
	q.Dials = slices.Clone(m.q.Dials)
	return q
}

var errBadSample = errors.New("网关的会话配额不合规")

// validSample：total、max_concurrency 为正，0 ≤ remaining ≤ total。不默认成 1000 / 1。
func validSample(g *Gateway) bool {
	return g != nil && g.SessionsTotal > 0 && g.MaxConcurrency > 0 && g.SessionsRemaining >= 0 && g.SessionsRemaining <= g.SessionsTotal
}

// RecordGateway 把一次 /gateway/bot 的取样记进 store（和 Stream 自己取样的规则一样）：同一个配额窗口里剩余取本地和
// 腾讯的较小值。探测工具自己取的样本也要记进去，后面的拨号决定才看得到。样本不合规时返回错误、不记。
func RecordGateway(ctx context.Context, store QuotaStore, appID string, g *Gateway, now time.Time) error {
	_, err := recordSample(ctx, store, appID, g, now)
	return err
}

func recordSample(ctx context.Context, store QuotaStore, appID string, g *Gateway, now time.Time) (QuotaLedger, error) {
	if !validSample(g) {
		return QuotaLedger{}, errBadSample
	}
	var out QuotaLedger
	err := store.UpdateQuota(ctx, func(q *QuotaLedger) error {
		if q.AppID != appID {
			*q = QuotaLedger{AppID: appID}
		}
		b := quotaBook{*q}
		b.prune(now)
		b.apply(g, now)
		*q = b.QuotaLedger
		out = b.QuotaLedger
		return nil
	})
	return out, err
}

// DialBudget 是几个 Stream 共用的建连次数上限（自动重连、失败的握手都算）。用完之后 Stream 进终态（ReasonDialBudget），
// 不再拨号。探测工具用它兑现“确认时说了最多几次就是几次”。可以在多个 goroutine 里用。
type DialBudget struct {
	mu          sync.Mutex
	limit, used int
}

// NewDialBudget 返回最多 limit 次的拨号上限。
func NewDialBudget(limit int) *DialBudget { return &DialBudget{limit: limit} }

// Used 是已经用掉的次数；Left 是还剩几次。
func (b *DialBudget) Used() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.used
}

func (b *DialBudget) Left() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.limit - b.used
}

// refund 退回一次（拨号前就失败了，没有真的去连）。
func (b *DialBudget) refund() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used > 0 {
		b.used--
	}
}

func (b *DialBudget) take() bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.used >= b.limit {
		return false
	}
	b.used++
	return true
}

// ReasonDialBudget 是拨号上限用完时 Status.Reason 的取值。
const ReasonDialBudget = "本次的建连次数用完了"

// ───────────────────────── 记账的规则 ─────────────────────────

type quotaBook struct {
	QuotaLedger
}

// trusted：有一次合规的取样、地址过了校验、还没到该重查的时候、时间戳不在将来（时钟往回拨过就重查）。
func (q *quotaBook) trusted(now time.Time, urlOK func(string) bool) bool {
	return q.Total > 0 && q.MaxConcurrency > 0 && !q.SampledAt.IsZero() && q.URL != "" && urlOK(q.URL) &&
		now.Before(q.RecheckAt) && !q.SampledAt.After(now.Add(time.Minute)) && q.RecheckAt.Sub(now) <= 25*time.Hour
}

// reserve 是留给人工恢复、不供自动拨号用的名额：min(10, total/10)。
func (q *quotaBook) reserve() int { return min(10, q.Total/10) }

// apply 记下一次取样。上一个窗口已经结束（可信的重置时刻到了，或者本机 24 小时内没拨过）才以腾讯的剩余为准；
// 否则取本地和腾讯的较小值：查询成功不抹掉本地还没核销的预扣（腾讯可能还没算上，或根本不算只拨号不登录的那几次）。
// reset_after 合规（0～24 小时）时它就是可信的重置时刻；不合规时只约定一小时后再查，不当成已经重置。
func (q *quotaBook) apply(g *Gateway, now time.Time) {
	windowOver := q.SampledAt.IsZero() || q.Total <= 0 || len(q.Dials) == 0 || q.ResetKnown && !now.Before(q.ResetAt)
	if windowOver {
		q.Remaining = g.SessionsRemaining
	} else {
		q.Remaining = min(q.Remaining, g.SessionsRemaining)
	}
	if g.ResetAfter > 0 && g.ResetAfter <= 24*time.Hour {
		q.ResetKnown, q.ResetAt, q.RecheckAt = true, now.Add(g.ResetAfter), now.Add(g.ResetAfter)
	} else {
		q.ResetKnown, q.ResetAt, q.RecheckAt = false, time.Time{}, now.Add(time.Hour)
	}
	q.Total, q.MaxConcurrency, q.URL, q.SampledAt = g.SessionsTotal, g.MaxConcurrency, g.URL, now
}

// prune 去掉 24 小时以前的拨号，按时间排好（从库里读回来的可能乱序）。
func (q *quotaBook) prune(now time.Time) {
	keep := make([]time.Time, 0, len(q.Dials))
	for _, t := range q.Dials {
		if now.Sub(t) < 24*time.Hour {
			keep = append(keep, t)
		}
	}
	slices.SortFunc(keep, func(a, b time.Time) int { return a.Compare(b) })
	q.Dials = keep
}

type waitReason string

const (
	waitBackoff waitReason = "backoff"
	waitWindow  waitReason = "window_5s"
	waitHour    waitReason = "hour_limit"
	waitDay     waitReason = "day_limit"
	waitQuota   waitReason = "quota_reserve"
)

// nextDial 是最早能拨号的时刻：退避、5 秒窗口、小时和日上限、配额保留线里最晚的那个。
func (q *quotaBook) nextDial(now, notBefore time.Time, perHour, perDay int, jitter float64) (time.Time, waitReason) {
	if q.Remaining <= q.reserve() {
		// 留给人工恢复的名额不自动用：等可信的重置（不知道时等到可以再查），再带一点抖动去核实。
		at := q.RecheckAt
		if q.ResetKnown {
			at = q.ResetAt
		}
		return at.Add(time.Duration(jitter * float64(resetJitter))), waitQuota
	}
	at, why := notBefore, waitBackoff
	for _, w := range []struct {
		d     time.Duration
		limit int
		why   waitReason
	}{
		{dialWindow, min(1, q.MaxConcurrency), waitWindow},
		{time.Hour, perHour, waitHour},
		{24 * time.Hour, perDay, waitDay},
	} {
		if t := q.windowFree(now, w.d, w.limit); t.After(at) {
			at, why = t, w.why
		}
	}
	return at, why
}

// windowFree 是 d 这么长的滑动窗口里拨号次数降到 limit 以下的时刻（已经在下面时返回零值）。
func (q *quotaBook) windowFree(now time.Time, d time.Duration, limit int) time.Time {
	if limit <= 0 {
		return now.Add(d)
	}
	var in []time.Time
	for _, t := range q.Dials {
		if now.Sub(t) < d {
			in = append(in, t)
		}
	}
	if len(in) < limit {
		return time.Time{}
	}
	return in[len(in)-limit].Add(d)
}
