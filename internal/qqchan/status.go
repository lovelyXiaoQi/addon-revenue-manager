package qqchan

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"arris/internal/notify"
	"arris/internal/qqbot"
)

// Status 是给设置页看的 QQ 机器人状态。时间的零值表示"没有"。没有群和人的编号（目标群只给编号的末 4 位）。
type Status struct {
	Configured bool
	Enabled    bool // 配置了、启用了、有能用的 AppSecret
	AppID      string
	SecretSet  bool
	MaxReplies int

	// 长连接。State 是 qqbot 的状态（offline、connecting、resuming、online、waiting_quota、terminal），没连时 offline；
	// Reason 是终态或最近一次断线的原因（固定的说法、关闭码、错误码）。
	State       qqbot.State
	Reason      string
	CloseCode   int
	Since       time.Time
	NextAttempt time.Time
	LastReady   time.Time
	LastResumed time.Time
	LastAck     time.Time
	AckLatency  time.Duration
	// Gap 是最近一次可能漏收 @ 的时段（断开到重新上线：腾讯恢复连接时不补发漏掉的消息）；nil = 没有。
	Gap *qqbot.Gap
	// 会话配额：腾讯最近一次给的剩余和总数（-1 = 没取到过）、可信的重置时刻。
	SessionsRemaining int
	SessionsTotal     int
	QuotaResetAt      time.Time

	Target TargetStatus
	// Anchor 是最近一个可以拿来马上带出的回复锚点；nil = 没有（新通知先存着，等有人 @）。
	Anchor  *AnchorStatus
	Held    int // QQ 渠道上存着、可以带出的通知
	Review  int // 结果待核的（要人核实）
	Sending int // 停在发出中的消息（正在发的；停了 stuckAfter 以上的会被按结果不明处理）
	// Active 是主动发送：没打开（off）、还没试过（unknown）、可用（ok，最近一次成功的时刻）、受限（restricted，哪个码、
	// 什么时候）、超频后等着（backoff，什么时候再试）。
	Active ActiveStatus
	// Grant 是目标群有没有授权机器人主动发言（查"机器人群内状态"的 allow_proactive_msg，见 grant.go）：最近一次确定的结果
	// 已授权、未授权，从来没查到过时不明（查询失败不改它，只记 Error）；没有目标群时是不明。主动发送关着时也查，设置页据此
	// 显示"开了也发不出去"还是"可以开"。
	Grant GrantStatus
	// Panel 是指令面板（群里 ＠机器人 时弹出的那一排指令，panel.go）：同步到哪了、这一版的面板项。没配置时是 off。
	Panel PanelStatus

	LastError *LastError // 最近一次腾讯回了本包不认识的错误码（"停并留下码和时间"）
	Counts    Counts
}

// TargetStatus 是目标群。
type TargetStatus struct {
	State       string // TargetNone / TargetConfirmed / TargetUnavailable / TargetRemoved
	GroupTail   string // 群编号的末 4 位（分辨用）
	ConfirmedAt time.Time
	Problem     string // 不可用、被移出的原因
	ProblemCode int64
	ProblemAt   time.Time
}

// AnchorStatus 是回复锚点还能用多久、还剩几个序号。
type AnchorStatus struct {
	Remaining time.Duration
	SeqLeft   int
}

// LastError 是一次腾讯回了本包不认识的错误码。
type LastError struct {
	Code   int64
	Reason string
	At     time.Time
}

// Status 返回现在的状态。
func (r *Runtime) Status(ctx context.Context) (*Status, error) {
	cfg, err := r.Config(ctx)
	if err != nil {
		return nil, err
	}
	st := &Status{State: qqbot.StateOffline, SessionsRemaining: -1, SessionsTotal: -1, Active: ActiveStatus{State: ActiveOff},
		Grant: GrantStatus{State: GrantUnknown, Queryable: true}, Panel: PanelStatus{State: PanelOff, Version: panelVersion, Items: PanelItems()}}
	r.mu.Lock()
	st.Counts = r.counts
	live := r.status
	enabled := r.enabled
	if !r.lastErr.At.IsZero() {
		le := LastError(r.lastErr)
		st.LastError = &le
	}
	r.mu.Unlock()
	if cfg == nil {
		return st, nil
	}
	st.Configured, st.AppID, st.SecretSet, st.MaxReplies = true, cfg.AppID, cfg.SecretSet, cfg.MaxReplies
	st.Enabled = enabled
	if st.Active, err = r.loadActive(ctx, r.d.DB); err != nil {
		return nil, err
	}
	if live.State != "" {
		st.State, st.Reason, st.CloseCode, st.Since, st.NextAttempt = live.State, live.Reason, live.CloseCode, live.Since, live.NextAttempt
		st.LastReady, st.LastResumed, st.LastAck, st.AckLatency = live.LastReady, live.LastResumed, live.LastAck, live.AckLatency
	}
	gw, err := r.loadGateway(ctx, cfg.AppID)
	if err != nil {
		return nil, err
	}
	st.Gap = gw.gap
	if gw.terminal != "" && st.State != qqbot.StateTerminal {
		st.State, st.Reason, st.Since = qqbot.StateTerminal, gw.terminal, gw.terminalAt
	}
	if !gw.quota.SampledAt.IsZero() {
		st.SessionsRemaining, st.SessionsTotal = gw.quota.Remaining, gw.quota.Total
		if gw.quota.ResetKnown {
			st.QuotaResetAt = gw.quota.ResetAt
		}
	}
	tgt, err := loadTarget(ctx, r.d.DB, cfg.AppID)
	if err != nil {
		return nil, err
	}
	st.Target.State = TargetNone
	if tgt != nil && tgt.routes(tgt.group) {
		st.Grant = r.grantStatus(cfg.AppID, tgt)
	} else {
		st.Grant = r.grantStatus(cfg.AppID, nil)
	}
	if st.Panel, err = r.panelStatus(ctx, cfg.AppID, tgt); err != nil {
		return nil, err
	}
	if tgt != nil {
		st.Target = TargetStatus{State: tgt.state, ConfirmedAt: unixTime(tgt.confirmedAt), Problem: tgt.problem, ProblemCode: tgt.problemCode,
			ProblemAt: unixTime(tgt.problemAt)}
		if n := len(tgt.group); n >= 4 {
			st.Target.GroupTail = tgt.group[n-4:]
		}
	}
	if id, left, err := r.usableAnchor(ctx, cfg.AppID); err != nil {
		return nil, err
	} else if id != 0 {
		var expires int64
		if err := r.d.DB.QueryRowContext(ctx, `SELECT expires_at FROM qq_anchors WHERE id = ?`, id).Scan(&expires); err != nil {
			return nil, err
		}
		st.Anchor = &AnchorStatus{Remaining: time.Unix(expires, 0).Sub(r.now()), SeqLeft: left}
	}
	if chID, _, ok, err := notify.QQChannel(ctx, r.d.DB); err != nil {
		return nil, err
	} else if ok {
		if st.Held, st.Review, err = r.d.Notify.CountHeldQQ(ctx, r.d.DB, chID); err != nil {
			return nil, err
		}
	}
	if err := r.d.DB.QueryRowContext(ctx, `SELECT COUNT(*) FROM qq_replies WHERE app_id = ? AND status = 'sending'`, cfg.AppID).
		Scan(&st.Sending); err != nil {
		return nil, err
	}
	return st, nil
}

// Problem 是 QQ 机器人现在的一类问题（给总览的待处理事项和通知用）。
type Problem = notify.QQProblem

// 通知不会发到群里的两类问题（Problems 里 QQProblem.ID 的取值，接口的代号 channel_missing、channel_disabled）：机器人配置了、
// 启用着、目标群已确认（confirmed、unavailable），却没有 QQ 通知渠道，或者 QQ 渠道停用了。它们是配置，不是故障：只在 Problems
// 里（设置页、总览），不在 Health 里（不往别的渠道发 qq_down）。建了渠道、启用了渠道就没有了。
const (
	ProblemChannelMissing  = 6
	ProblemChannelDisabled = 7
)

// Problems 是现在的问题：长连接进了终态（凭据不对、封禁、下线……，ID 1）、目标群不可用或机器人被移出群（ID 2）、长连接
// 断开超过 OfflineAlarm（ID 3）、主动发送打开着而目标群未授权机器人主动发言（ID 4，ProblemProactiveDenied）、主动发送暂停了
// 而不是因为未授权（不认识的错误码，或者已授权仍被拒发；ID 5，ProblemActiveStopped）、没有 QQ 渠道或 QQ 渠道停用了（ID 6、7，
// 只在这里，见上）。没配置、停用了时没有问题。读库出错时沿用上一次读全了的结论（不能当成"问题都没了"：通知见到问题消失会发
// "已恢复"）。
func (r *Runtime) Problems() []Problem {
	h := r.Health()
	out := append([]Problem(nil), h.Problems...)
	if !h.Enabled {
		return out
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	ch, err := r.channelProblems(ctx)
	r.mu.Lock()
	if err != nil {
		ch = r.lastChannel
	} else {
		r.lastChannel = ch
	}
	r.mu.Unlock()
	return append(out, ch...)
}

// channelProblems 读 ProblemChannelMissing、ProblemChannelDisabled：目标群已确认时，没有 QQ 渠道（从确认的时刻算起）、QQ 渠道
// 停用了（从渠道最近一次修改算起）。
func (r *Runtime) channelProblems(ctx context.Context) ([]Problem, error) {
	cfg, err := r.Config(ctx)
	if err != nil || cfg == nil {
		return nil, err
	}
	tgt, err := loadTarget(ctx, r.d.DB, cfg.AppID)
	if err != nil || tgt == nil || !tgt.routes(tgt.group) {
		return nil, err
	}
	var active bool
	var updated int64
	err = r.d.DB.QueryRowContext(ctx, `SELECT is_active, updated_at FROM notify_channels WHERE type = ? ORDER BY id LIMIT 1`,
		notify.ChannelQQ).Scan(&active, &updated)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return []Problem{{ID: ProblemChannelMissing, Problem: "没有 QQ 渠道，通知不会发到群里", Since: tgt.confirmedAt}}, nil
	case err != nil:
		return nil, err
	case !active:
		return []Problem{{ID: ProblemChannelDisabled, Problem: "QQ 渠道已停用，通知不会发到群里", Since: updated}}, nil
	}
	return nil, nil
}

// Health 是 notify.Service.QQHealth（WireNotify 接上）：Evaluate 每一轮问一次。
func (r *Runtime) Health() notify.QQHealth {
	h, ok := r.readHealth()
	r.mu.Lock()
	defer r.mu.Unlock()
	if ok {
		r.health, r.healthKnown = h, true
		return h
	}
	if r.healthKnown {
		return r.health
	}
	return h
}

// readHealth 读一遍现在的问题；读库出错时 ok 为假（h 里只有读到的那些）。
func (r *Runtime) readHealth() (notify.QQHealth, bool) {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	now := r.now()
	r.mu.Lock()
	enabled, live, down, cur := r.enabled, r.status, r.downSince, r.cur
	r.mu.Unlock()
	if !enabled {
		return notify.QQHealth{}, true
	}
	h := notify.QQHealth{Enabled: true}
	cfg, err := r.Config(ctx)
	if err != nil {
		return h, false
	}
	if cfg == nil {
		return h, true
	}
	ok := true
	gw, err := r.loadGateway(ctx, cfg.AppID)
	if err != nil {
		ok = false
	}
	switch {
	case live.State == qqbot.StateTerminal:
		h.Problems = append(h.Problems, notify.QQProblem{ID: notify.QQProblemTerminal, Problem: "长连接终态", Reason: live.Reason, Since: unixOf(live.Since, now)})
	case err == nil && gw.terminal != "":
		h.Problems = append(h.Problems, notify.QQProblem{ID: notify.QQProblemTerminal, Problem: "长连接终态", Reason: gw.terminal, Since: gw.terminalAt.Unix()})
	case cur != nil && !down.IsZero() && now.Sub(down) >= OfflineAlarm:
		h.Problems = append(h.Problems, notify.QQProblem{ID: notify.QQProblemOffline, Problem: "长连接断开超过 2 分钟", Reason: live.Reason,
			Since: down.Unix()})
	}
	tgt, err := loadTarget(ctx, r.d.DB, cfg.AppID)
	if err != nil {
		return h, false
	}
	if tgt != nil && (tgt.state == TargetUnavailable || tgt.state == TargetRemoved) {
		h.Problems = append(h.Problems, notify.QQProblem{ID: notify.QQProblemTarget, Problem: "目标群不可用", Reason: tgt.problem,
			Since: tgt.problemAt})
	}
	act, err := r.loadActive(ctx, r.d.DB)
	if err != nil {
		return h, false
	}
	if p, found := r.proactiveProblem(cfg.AppID, tgt, act); found {
		h.Problems = append(h.Problems, p)
	}
	grant := GrantUnknown
	if tgt != nil && tgt.routes(tgt.group) {
		grant = r.grantOf(cfg.AppID, tgt).state
	}
	if p, found := activeStoppedProblem(act, grant); found {
		h.Problems = append(h.Problems, p)
	}
	return h, ok
}

func unixOf(t, fallback time.Time) int64 {
	if t.IsZero() {
		return fallback.Unix()
	}
	return t.Unix()
}
