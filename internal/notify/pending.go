package notify

import (
	"context"
	"database/sql"
	"fmt"
	"sort"
	"time"

	"arris/internal/bjtime"
)

// 排着的通知：已经发现、还没建成通知的事。同一种通知 30 分钟内只发一条（Cooldown）、最早的那件还要等 1 分钟合并
// （Gather）、状态型的事要持续一阵才算数（confirm）、被驳回的在等原因（ReasonWait）——这期间它们只在 notify_conditions
// 里，"最近的通知"里看不到，配置的人会以为漏发了。Pending 把它们按种类列出来：几件、因为什么在等、预计几点发、
// 安静时段的话几点送到。只读，不改任何状态。内容同"最近的通知"一样排版、清理（Render），没有金额。

// 在等什么。
const (
	WaitConfirm  = "confirm"  // 状态型的事要持续一阵才发（一闪而过的不打扰人）
	WaitReason   = "reason"   // 被驳回、系统下架的在等取原因
	WaitGather   = "gather"   // 最早的那件等一会儿，把同时冒出来的同种事合成一条
	WaitCooldown = "cooldown" // 同一种通知两条之间至少隔 Cooldown
)

// PendingGroup 是排着的同一种通知。
type PendingGroup struct {
	Kind      string
	Category  string
	Count     int     // 攒着几件
	Waiting   string  // WaitConfirm / WaitReason / WaitGather / WaitCooldown
	Note      string  // 给人看的一句：等到几点、几点发
	SendAt    int64   // 预计什么时候建成通知（Unix 秒；对照每 WatchEvery 一次，实际可能晚一点）
	DeliverAt int64   // 预计什么时候送到渠道：安静时段里推迟到时段结束，否则同 SendAt
	Message   Message // 排好的样子（同"最近的通知"）
}

// Pending 列出排着的通知，预计先发的在前。
func (s *Service) Pending(ctx context.Context) ([]PendingGroup, error) {
	st, err := loadSettingsIn(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	conds, err := loadConditions(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	now := s.now().Unix()
	opening := map[string][]*condRow{}
	closing := map[string][]*condRow{}
	for _, c := range conds {
		sp, ok := specs[c.kind]
		if !ok || sp.retired { // 不再往外发的种类不会发（下一轮对照时删掉，见 retireLeftovers）
			continue
		}
		switch {
		case c.notifiedAt.Valid && c.resolvedAt.Valid && sp.recovery != "":
			closing[sp.recovery] = append(closing[sp.recovery], c)
		case !c.notifiedAt.Valid && !c.resolvedAt.Valid:
			opening[c.kind] = append(opening[c.kind], c)
		}
	}
	var out []PendingGroup
	for _, kind := range kindOrder {
		for _, part := range []struct {
			rows    []*condRow
			closing bool // 等着发"恢复"的
		}{{opening[kind], false}, {closing[kind], true}} {
			if len(part.rows) == 0 {
				continue
			}
			g, err := s.pendingGroup(ctx, kind, part.rows, part.closing, now, st)
			if err != nil {
				return nil, err
			}
			out = append(out, g)
		}
	}
	sort.SliceStable(out, func(i, j int) bool { return out[i].SendAt < out[j].SendAt })
	return out, nil
}

func (s *Service) pendingGroup(ctx context.Context, kind string, rows []*condRow, closingRows bool, now int64, st Settings) (PendingGroup, error) {
	sortConds(rows)
	ready := func(c *condRow) int64 { return c.readyAt }
	if closingRows {
		ready = func(c *condRow) int64 { return c.resolvedAt.Int64 }
	}
	earliest := minOf(rows, ready)
	var last sql.NullInt64
	if err := s.DB.QueryRowContext(ctx, `SELECT MAX(created_at) FROM notifications WHERE kind = ?`, kind).Scan(&last); err != nil {
		return PendingGroup{}, err
	}
	gatherEnd := earliest + int64(s.gather()/time.Second)
	cooldownEnd := int64(0)
	if last.Valid {
		cooldownEnd = last.Int64 + int64(s.cooldownFor(kind)/time.Second)
	}
	g := PendingGroup{Kind: kind, Category: specs[kind].category, Count: len(rows), SendAt: max(gatherEnd, cooldownEnd, now)}
	switch {
	case earliest > now && (kind == KindReviewRejected || kind == KindReviewSystemOffline):
		g.Waiting = WaitReason
		g.Note = "取审核原因，最晚 " + hhmm(earliest)
	case earliest > now:
		g.Waiting = WaitConfirm
		g.Note = "持续到 " + hhmm(earliest) + " 才发"
	case cooldownEnd > gatherEnd && cooldownEnd > now:
		g.Waiting = WaitCooldown
		g.Note = fmt.Sprintf("间隔 %d 分钟，上一条 %s，%s 合并发出", int(s.cooldownFor(kind)/time.Minute), hhmm(last.Int64), hhmm(g.SendAt))
	default:
		g.Waiting = WaitGather
		g.Note = "合并中，" + hhmm(g.SendAt) + " 发出"
	}
	g.DeliverAt = g.SendAt
	if end, quiet := st.quietUntil(time.Unix(g.SendAt, 0)); quiet {
		g.DeliverAt = end.Unix()
		g.Note += fmt.Sprintf("；安静时段 %02d:00–%02d:00，%s 送达", st.QuietFromHour, st.QuietToHour, hhmm(g.DeliverAt))
	}
	g.Message = Render(Notification{Kind: kind, Items: itemsOf(rows, false)}, s.PublicOrigin)
	return g, nil
}

// hhmm 是北京时间的"12-08 15:04"。
func hhmm(ts int64) string { return time.Unix(ts, 0).In(bjtime.Zone).Format("01-02 15:04") }
