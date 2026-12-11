package qqchan

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"arris/internal/audit"
	"arris/internal/db"
	"arris/internal/notify"
	"arris/internal/qqbot"
)

// 主动发送（设置里的一项，第一次保存机器人配置时默认开）。
//
// 主动消息要目标群的群主或管理员打开机器人设置页上半部的"机器人主动在群聊内发言"：没打开时腾讯回 40034105，打开后主动消息
// 能发（真实探测，2026-12-08）。这个开关的状态查得到（"机器人群内状态"的 allow_proactive_msg，grant.go），所以主动发送默认开：
// 查到未授权时根本不去试，不会撞 40034105。关着时行为和只做被动一样：送达一律先存着、只在有人 @ 时带出。开着时：
//
//   - 被动优先：有可用的回复锚点时仍然用被动回复（不占主动的额度）；没有锚点时才试主动（纯文本，不带消息编号和事件编号），
//     成功就记已送达；
//   - 目标群授没授权以查到的"机器人群内状态"为准（grant.go）：查到未授权时不做主动尝试；已授权、不明时照下面的规则；
//     未授权变成已授权时自动恢复尝试；
//   - 本进程第一次查授权有结果（或者查询失败）之前不试：重启后的第一个窗口里不撞 40034105；
//   - 目标群不可用（机器人被禁言、不在群里）、被移出时不试：等被动回复成功一次、或重新确认；
//   - 主动消息没成功时：结果不明（可能已经发出去了）记结果待核；内容被拒的照 reply.go 开头的规则（只带一条的记失败，几条的
//     拆开逐条判定，不算故障、不退避）；别的放回去存着，留给被动带出；
//   - 40034105、40034102（没有权限）：主动发送的状态记成受限（码、时刻），暂停后续的主动尝试——不让每条通知都去撞一次——并查
//     一次授权；直到有人在设置里手动重试（RetryActive）、查到已授权、或者收到目标群的 GROUP_MSG_RECEIVE 而查到的不是未授权时
//     再试。查到的是已授权、腾讯却还是这样拒发的：进 Problems（ProblemActiveStopped，原因带码），之后有通知要发时每
//     ActiveRefusedRetry 再试一次，成功了自动恢复。不认识的码（含重定向、没有码的 4xx）同样记受限、留下码，并进 Problems
//     （ProblemActiveStopped），恢复的途径同上（不定期再试）；
//   - 40034100（超频）：存着，ActiveBackoff 之后再试；
//   - 结果不明（网络、超时、5xx）、限频：退避，ActiveFaultBackoff 起按连续的次数翻倍，最多 ActiveBackoff；成功一次清零；
//   - 自己的保守限速：每分钟最多 ActivePerMinute 条（只有一个目标群）；安静时段里不主动发。

const (
	// ActivePerMinute：主动消息每分钟最多几条（腾讯：每机器人 60 条/分钟、单群 20 条/分钟、每天 1000 条；只有一个目标群，
	// 取一半）。
	ActivePerMinute = 10
	// ActiveBackoff：主动消息超频（40034100）之后隔多久再试；也是故障退避的上限。
	ActiveBackoff = 30 * time.Minute
	// ActiveFaultBackoff：主动消息结果不明、限频之后第一次退避多久（之后连续一次翻一倍：1、2、4、8、16、30 分钟）。
	ActiveFaultBackoff = time.Minute
	// ActiveRefusedRetry：目标群查到已授权、主动消息却被 40034105 / 40034102 拒发之后，有通知要发时隔多久再试一次。
	ActiveRefusedRetry = time.Hour
)

// ProblemActiveStopped 是"主动发送暂停了、而不是因为目标群未授权"这一类问题（Problems 里 QQProblem.ID 的取值，接口的代号
// active_stopped）：腾讯回了不认识的错误码（Reason"错误码 N"，没有码时"未识别的回复"），或者目标群查到已授权、主动消息却被
// 40034105 / 40034102 拒发（Reason"已授权仍被拒（错误码 N）"）。Since 是被拒的时刻。恢复尝试（手动重试、定期再试成功、查到
// 已授权、收到 GROUP_MSG_RECEIVE）后消失。
const ProblemActiveStopped = 5

// 主动发送的状态（qq_bot.active_state；ActiveStatus.State 另有 off：没打开）。
const (
	ActiveOff        = "off"
	ActiveUnknown    = "unknown"    // 还没试过，或刚恢复尝试
	ActiveOK         = "ok"         // 最近一次成功
	ActiveRestricted = "restricted" // 没有权限，暂停尝试
	ActiveBackoffing = "backoff"    // 超频，等到 RetryAt
)

// ActionActiveRetried 是手动恢复主动尝试的审计动作。
const ActionActiveRetried = "settings.notify_qq_active_retried"

// ActiveStatus 是主动发送这一项（给设置页看）。
type ActiveStatus struct {
	State    string    // ActiveOff / ActiveUnknown / ActiveOK / ActiveRestricted / ActiveBackoffing
	LastOKAt time.Time // 最近一次成功
	Code     int64     // 最近一次被拒的错误码
	At       time.Time // 最近一次被拒的时刻
	RetryAt  time.Time // 超频后什么时候再试
}

func (r *Runtime) loadActive(ctx context.Context, q db.Querier) (ActiveStatus, error) {
	var on bool
	var state string
	var code, at, okAt, retry sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT active_send, active_state, active_code, active_at, active_ok_at, active_retry_at FROM qq_bot WHERE id = 1`).
		Scan(&on, &state, &code, &at, &okAt, &retry)
	if errors.Is(err, sql.ErrNoRows) {
		return ActiveStatus{State: ActiveOff}, nil
	}
	if err != nil {
		return ActiveStatus{}, err
	}
	st := ActiveStatus{State: state, LastOKAt: unixTime(okAt.Int64), Code: code.Int64, At: unixTime(at.Int64), RetryAt: unixTime(retry.Int64)}
	if !on {
		st.State = ActiveOff
	}
	return st, nil
}

// activeAllowed：打开了主动发送，而且没被判受限、不在超频的等待里。
func (st ActiveStatus) allowed(now time.Time) bool {
	switch st.State {
	case ActiveUnknown, ActiveOK:
		return true
	case ActiveBackoffing:
		return !now.Before(st.RetryAt)
	}
	return false
}

// setActive 在事务里记主动发送的结果：ok 成功；restricted 没有权限、不认识的码；backoff 等 wait 之后再试（不改受限的）。
func (r *Runtime) setActive(ctx context.Context, tx *sql.Tx, appID, state string, code int64, now time.Time, wait time.Duration) error {
	var err error
	switch state {
	case ActiveOK:
		_, err = tx.ExecContext(ctx, `UPDATE qq_bot SET active_state = 'ok', active_ok_at = ?, active_retry_at = NULL WHERE id = 1 AND app_id = ?`,
			now.Unix(), appID)
	case ActiveRestricted:
		_, err = tx.ExecContext(ctx, `UPDATE qq_bot SET active_state = 'restricted', active_code = ?, active_at = ?, active_retry_at = NULL
			WHERE id = 1 AND app_id = ?`, sql.NullInt64{Int64: code, Valid: code != 0}, now.Unix(), appID)
		if err == nil {
			r.restricts.Add(1) // 事务回滚时多计了也只是让 runGrant 少恢复一次（保守）
		}
	case ActiveBackoffing:
		_, err = tx.ExecContext(ctx, `UPDATE qq_bot SET active_state = 'backoff', active_code = ?, active_at = ?, active_retry_at = ?
			WHERE id = 1 AND app_id = ? AND active_state <> 'restricted'`, sql.NullInt64{Int64: code, Valid: code != 0}, now.Unix(),
			now.Add(wait).Unix(), appID)
	}
	return err
}

// resumeActive 让受限、超频的主动发送再试一次（GROUP_MSG_RECEIVE、手动重试）。返回有没有改。
func resumeActive(ctx context.Context, q db.Querier, appID string, includeBackoff bool) (bool, error) {
	states := `('restricted')`
	if includeBackoff {
		states = `('restricted', 'backoff')`
	}
	res, err := q.ExecContext(ctx, `UPDATE qq_bot SET active_state = 'unknown', active_retry_at = NULL WHERE id = 1 AND app_id = ? AND active_state IN `+states,
		appID)
	if err != nil {
		return false, err
	}
	n, err := res.RowsAffected()
	return n == 1, err
}

// RetryActive 是设置页上的"重试主动发送"：受限、超频的恢复尝试，马上看一眼有没有要发的。审计 ActionActiveRetried。
// 错误：409 qq_not_configured。
func (r *Runtime) RetryActive(ctx context.Context, actor Actor) error {
	now := r.now()
	err := db.Tx(ctx, r.d.DB, func(tx *sql.Tx) error {
		var appID string
		err := tx.QueryRowContext(ctx, `SELECT app_id FROM qq_bot WHERE id = 1`).Scan(&appID)
		if errors.Is(err, sql.ErrNoRows) {
			return errNotConfigured()
		}
		if err != nil {
			return err
		}
		changed, err := resumeActive(ctx, tx, appID, true)
		if err != nil || !changed {
			return err
		}
		r.mu.Lock()
		r.activeFaults = 0
		r.mu.Unlock()
		return audit.Record(ctx, tx, audit.Entry{UserID: nullable(actor.UserID), Username: actor.Username, Action: ActionActiveRetried,
			IP: actor.IP, At: now})
	})
	if err == nil {
		r.requestGrant(grantManual, "") // 时机 3：手动重试也重查授权（不受 GrantMinGap 限制）
		r.Wake()
	}
	return err
}

// activeBackoffFor 是主动消息这个结果之后退避多久：超频 ActiveBackoff；结果不明、限频按连续的次数从 ActiveFaultBackoff 起翻倍
// （上限 ActiveBackoff）；别的不退避（成功、受限、目标群不可用、没发出去、内容被拒）。
func (r *Runtime) activeBackoffFor(act action) time.Duration {
	switch act {
	case actActiveBackoff:
		return ActiveBackoff
	case actReview, actRetryLater:
		r.mu.Lock()
		r.activeFaults++
		n := r.activeFaults
		r.mu.Unlock()
		d := ActiveFaultBackoff
		for i := 1; i < n && d < ActiveBackoff; i++ {
			d *= 2
		}
		return min(d, ActiveBackoff)
	}
	return 0
}

// takeActiveSlot 按每分钟 ActivePerMinute 条的限速占一个名额。
func (r *Runtime) takeActiveSlot() bool {
	now := r.now()
	r.mu.Lock()
	defer r.mu.Unlock()
	keep := r.activeHits[:0]
	for _, t := range r.activeHits {
		if now.Sub(t) < time.Minute {
			keep = append(keep, t)
		}
	}
	r.activeHits = keep
	if len(keep) >= ActivePerMinute {
		return false
	}
	r.activeHits = append(r.activeHits, now)
	return true
}

func (r *Runtime) giveBackActiveSlot() {
	r.mu.Lock()
	defer r.mu.Unlock()
	if n := len(r.activeHits); n > 0 {
		r.activeHits = r.activeHits[:n-1]
	}
}

// activeSend 用主动消息把存着的通知发到目标群：打开了、没被判受限、不在退避里、不在安静时段里、目标群已确认（不是不可用）、
// 本进程查过授权（有结果或失败了）而查到的不是未授权时，一条一条地发（每条装得下的几条通知），直到发完、被拒、碰到限速。
// 内容被拒的拆开逐条判定（reply.go 开头），一次最多被拒 ContentRejectLimit 次。查到已授权却被拒发而暂停的，过了
// ActiveRefusedRetry 再试一次。
func (r *Runtime) activeSend(ctx context.Context, l *link) {
	if r.quiet(ctx) {
		return
	}
	tgt, err := loadTarget(ctx, r.d.DB, l.appID)
	if err != nil || tgt == nil || tgt.state != TargetConfirmed {
		return
	}
	// 查到目标群未授权机器人主动发言、本进程还没查过：不做主动尝试（不占频率额度、不留被拒的发送记录），通知照旧存着走被动。
	g := r.grantOf(l.appID, tgt)
	if !g.settled || g.state == GrantDenied {
		return
	}
	var suspects []int64 // 被判不合规的那一条主动消息里的通知：一条一条地发、判定
	rejects := 0
	for ctx.Err() == nil {
		st, err := r.loadActive(ctx, r.d.DB)
		if err != nil || !(st.allowed(r.now()) || st.refusedRetryDue(g.state, r.now())) {
			return
		}
		if !r.takeActiveSlot() {
			return // 下一分钟的 pushLoop 再来
		}
		var only int64
		if len(suspects) > 0 {
			only, suspects = suspects[0], suspects[1:]
		}
		rep, err := r.freezeActive(ctx, l, only)
		if err != nil || rep == nil {
			r.giveBackActiveSlot()
			if err != nil {
				if ctx.Err() == nil {
					r.d.Log.Warn("QQ：准备主动消息出错", "err", err)
				}
				return
			}
			if only != 0 {
				continue // 这一条已经不能带出了：看下一条
			}
			return
		}
		switch act := r.post(ctx, l, rep); act {
		case actSent:
		case actFail:
			rejects++
			if len(rep.notifs) > 1 {
				suspects = rep.notifs
			}
			if rejects >= ContentRejectLimit {
				return // 剩下的存着，下一次机会再判定
			}
		default:
			return
		}
	}
}

// refusedRetryDue：目标群查到已授权（grant）、主动发送却因为没有权限（40034105、40034102）暂停着，而且离被拒已经满了
// ActiveRefusedRetry：可以再试一次。
func (st ActiveStatus) refusedRetryDue(grant string, now time.Time) bool {
	return st.State == ActiveRestricted && activeRefusedCodes[st.Code] && grant == GrantAllowed && !now.Before(st.At.Add(ActiveRefusedRetry))
}

// freezeActive 是主动消息的第 1 步：目标群里能带出的通知装进一条（only 不为 0 时只装这一条），冻结、占住。没有要发的、这一条
// 已经不能带出、连接不再是当前的时返回 nil。
func (r *Runtime) freezeActive(ctx context.Context, l *link, only int64) (*replyRow, error) {
	if !r.alive(l) {
		return nil, nil
	}
	now := r.now()
	var rep *replyRow
	err := db.Tx(ctx, r.d.DB, func(tx *sql.Tx) error {
		rep = nil
		tgt, err := loadTarget(ctx, tx, l.appID)
		if err != nil || tgt == nil || tgt.state != TargetConfirmed {
			return err
		}
		channelID, items, held, err := r.heldIn(ctx, tx, l.appID, tgt.group, now)
		if err != nil || held == 0 {
			return err
		}
		if only != 0 {
			if items, held = pickOne(items, only), 1; len(items) == 0 {
				return nil
			}
		}
		text, used := pack("", items, held, false)
		if text == "" || len(used) == 0 {
			return nil
		}
		var id int64
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO qq_replies (app_id, group_id, anchor_id, seq, purpose, text, status, created_at, updated_at)
			 VALUES (?, ?, NULL, 0, 'active', ?, 'sending', ?, ?) RETURNING id`, l.appID, tgt.group, text, now.Unix(), now.Unix()).Scan(&id); err != nil {
			return err
		}
		if err := r.d.Notify.ClaimQQ(ctx, tx, channelID, id, used, now); err != nil {
			return err
		}
		rep = &replyRow{id: id, group: tgt.group, text: text, active: true, notifs: used}
		return nil
	})
	return rep, err
}

// activeStoppedProblem 是"主动发送暂停了、而不是因为目标群未授权"的问题（grant 是目标群的授权状态）；没有时 ok 为假。
func activeStoppedProblem(st ActiveStatus, grant string) (notify.QQProblem, bool) {
	if st.State != ActiveRestricted {
		return notify.QQProblem{}, false
	}
	var reason string
	switch {
	case activeRefusedCodes[st.Code] && grant == GrantAllowed:
		reason = "已授权仍被拒（错误码 " + itoa(st.Code) + "）"
	case activeRefusedCodes[st.Code]:
		return notify.QQProblem{}, false // 没有权限而授权不是"已授权"：未授权的有 proactive_denied，不明的等查
	case st.Code != 0:
		reason = "错误码 " + itoa(st.Code)
	default:
		reason = "未识别的回复"
	}
	return notify.QQProblem{ID: ProblemActiveStopped, Problem: "主动发送暂停", Reason: reason, Since: st.At.Unix()}, true
}

// testText 是通知渠道"测试"时发的那一句（不带任何业务内容）。
const testText = "通知渠道测试消息"

// 测试消息不真发时的结果代号（passive_only 是主动发送关着、目标群未授权、没连上、没有目标群）。
const (
	TestGrantUnchecked = "grant_unchecked" // 这次运行还没查到过目标群的授权结果（查询还没回来、一直查不到）
	TestActivePaused   = "active_paused"   // 主动发送暂停中（restricted）
	TestActiveBackoff  = "active_backoff"  // 主动发送退避中（backoff，还没到 retry_at）
)

// SendTest 是 QQ 渠道的测试消息（notify.Service.QQTest，WireNotify 接上）：长连接在线、主动发送开着而且能发（不在暂停、
// 退避里）、目标群已确认、这次运行查到过授权结果而且是已授权时，真发一条固定的测试消息（占主动的每分钟名额，不进发送账本、
// 不改主动发送的状态），结果照实回答。不真发时：主动发送关着、目标群未授权、没连上、没有目标群回答 passive_only；还没查到
// 授权结果 grant_unchecked；暂停中 active_paused；退避中 active_backoff。腾讯说凭证失效时换一个再试一次；凭据、封禁、下线
// 照发送时的处置进终态。
func (r *Runtime) SendTest(ctx context.Context) error {
	l := r.current()
	if l == nil {
		return notify.QQPassiveOnly()
	}
	st, err := r.loadActive(ctx, r.d.DB)
	if err != nil {
		return err
	}
	tgt, err := loadTarget(ctx, r.d.DB, l.appID)
	if err != nil {
		return err
	}
	if st.State == ActiveOff || tgt == nil || tgt.state != TargetConfirmed {
		return notify.QQPassiveOnly()
	}
	now := r.now()
	switch g := r.grantOf(l.appID, tgt); {
	case g.state == GrantDenied:
		return notify.QQPassiveOnly()
	case !g.settled || g.state != GrantAllowed:
		return &notify.SendError{Code: TestGrantUnchecked, Reason: "还没查到目标群的主动发言授权", Retry: true}
	case st.State == ActiveRestricted:
		return &notify.SendError{Code: TestActivePaused, Reason: "主动发送暂停中"}
	case st.State == ActiveBackoffing && now.Before(st.RetryAt):
		return &notify.SendError{Code: TestActiveBackoff, Reason: "主动发送退避中", Retry: true, After: st.RetryAt.Sub(now)}
	}
	if !r.takeActiveSlot() {
		return &notify.SendError{Code: "rate_limited", Reason: "QQ 主动消息每分钟最多 " + itoa(ActivePerMinute) + " 条", Retry: true}
	}
	gate := r.gated(ctx, l)
	_, err = l.client.SendGroup(gate, tgt.group, qqbot.Message{Content: testText})
	if act, ae := classify(err, true); act == actTerminal && tokenRejected(ae) {
		_, err = l.client.SendGroup(gate, tgt.group, qqbot.Message{Content: testText})
	}
	if err == nil {
		return nil
	}
	if errors.Is(err, errStaleLink) {
		return notify.QQPassiveOnly()
	}
	act, ae := classify(err, true)
	reason := reasonOf(act, ae)
	switch act {
	case actTerminal:
		r.terminate(l, reason, ae.Code)
		return &notify.SendError{Code: "rejected", Reason: reason}
	case actRetry:
		if ae != nil && ae.HTTPStatus != 0 {
			return &notify.SendError{Code: "http_status", Reason: reason, Retry: true}
		}
		if errors.Is(err, context.DeadlineExceeded) {
			return &notify.SendError{Code: "timeout", Reason: reason, Retry: true}
		}
		return &notify.SendError{Code: "network", Reason: reason, Retry: true}
	case actRetryLater, actActiveBackoff:
		return &notify.SendError{Code: "rate_limited", Reason: reason, Retry: true}
	}
	return &notify.SendError{Code: "rejected", Reason: reason}
}
