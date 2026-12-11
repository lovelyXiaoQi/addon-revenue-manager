package qqchan

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"arris/internal/db"
	"arris/internal/notify"
	"arris/internal/qqbot"
)

// 目标群有没有授权机器人主动发言（"机器人主动在群聊内发言"那个开关），以查到的"机器人群内状态"为准
// （GET /v2/groups/{group_openid}/bot_state 的 allow_proactive_msg；真实探测里这个机器人查得到），试发只在查不到时兜底。
//
// 群里有两个容易混的开关：GROUP_MSG_RECEIVE / GROUP_MSG_REJECT 对应的是"机器人权限设置 → 允许主动发送消息"（电脑端是群消息
// 接收设置），管群主动发言的是另一个，有人实测切换它时长连接收不到事件。所以收到 GROUP_MSG_RECEIVE 不等于已授权，群主开对了
// 开关时也可能什么事件都没有。
//
// 三态：已授权（allow_proactive_msg = true）、未授权（false）、不明（这个目标群从来没查到过确定的结果）。查询失败、回复里没有
// 这一项、应用无权查（11253）时保留上一次确定的结果，只记下没查到的原因——"不明"不等于问题解决，不能让"目标群未授权"这条
// 问题因为一次查询失败就消失（通知会先发"已恢复"、再发一次"出问题"）。最近一次确定的结果（状态、时刻、未授权从什么时候开始）
// 存在 qq_target 上（迁移 0011），进程重启后先用它，查到新的再更新；换目标群时清空。只对已确认的目标群查。查询的时机：
//
//  1. 长连接上线、有目标群时；
//  2. 目标群刚确认时；
//  3. 设置页的手动重试（RetryActive）；
//  4. 收到目标群的 GROUP_MSG_RECEIVE、GROUP_MSG_REJECT；
//  5. 主动发送被 40034105 / 40034102 拒绝之后；
//  6. 兜底的定期复查：主动发送打开着、状态是未授权或不明、有存着等带出的通知、距上次查询满 GrantRecheck 时（开对开关时可能
//     没有任何事件）。没有通知要发时不查。本进程还没有过有结果（或失败）的查询时——上线时那次因为连接更换没出门、排不下
//     被丢了——不看这些条件，距上次满 GrantMinGap 就查；没出门的那次不算"查过"，不挡后面的时机。
//
// 两次查询之间至少隔 GrantMinGap（被限制掉的那次直接用已知的状态）；手动重试不受这个间隔限制。查询都在一个专门的 goroutine
// 里一个一个地做（不会并发），处理 @、被动回复不等它；查询失败、超时、限频只影响这个状态。11253 之后只在手动重试和重新上线时
// 再查。腾讯说调用凭证失效时换一个凭证再查一次；凭据、封禁、下线这类终态照发送时的处置走（terminate）。长连接进了终态、
// 停了就不再查（请求出门前核对连接还是当前的）。
//
// 对主动发送（选项开着时）：本进程第一次查询有结果（或者失败）之前不试（settled）；未授权时不做主动尝试（通知照旧存着走被动，
// 不占频率额度、不留被拒的发送记录）；已授权、不明照原来的规则（不明时试发，被拒记受限并暂停）；未授权或不明变成已授权时自动恢复尝试，马上看有没有要发的。收到 GROUP_MSG_RECEIVE 先查：
// 查到未授权不恢复（免得白撞一次 40034105），已授权、查不了、查失败照旧恢复。选项关着时 1–4 照查（设置页要显示"开了也发不出去"
// 还是"可以开"），不会有 5、6。

const (
	// GrantMinGap：两次查询之间至少隔这么久（官方这个接口每分钟 30 次；这里查的是一个群）。
	GrantMinGap = 60 * time.Second
	// GrantRecheck：未授权、不明时兜底复查的间隔。
	GrantRecheck = 30 * time.Minute
	grantTimeout = 15 * time.Second
	grantQueue   = 16
)

// 授权状态（GrantStatus.State）。
const (
	GrantUnknown = "unknown" // 这个目标群从来没查到过确定的结果
	GrantAllowed = "allowed" // allow_proactive_msg = true
	GrantDenied  = "denied"  // allow_proactive_msg = false
)

// ProblemProactiveDenied 是"主动发送打开着、目标群未授权机器人主动发言"这一类问题（Problems 里 QQProblem.ID 的取值；
// notify 里另外三类是 1 长连接终态、2 目标群不可用、3 长连接断开超过 2 分钟）。
const ProblemProactiveDenied = 4

// GrantStatus 是目标群主动发言的授权（给设置页看）。
type GrantStatus struct {
	State       string    // GrantUnknown / GrantAllowed / GrantDenied：最近一次确定的结果（查询失败时不变）
	CheckedAt   time.Time // 查到这个结果的时刻；零值：没查到过
	DeniedSince time.Time // 未授权：从什么时候开始（连续查到未授权时不变）；不是未授权时为零值
	QueriedAt   time.Time // 这次运行里最近一次查询的时刻；零值：没查过
	Queryable   bool      // 应用能不能查：腾讯回 11253（无权查）之后为假，直到再次查到；没查过时为真
	Error       string    // 最近一次查询没查到结果的原因（固定的说法、错误码）；查到了为空
}

// grantWhy 是这次查询的时机。
type grantWhy int

const (
	grantOnline grantWhy = iota + 1
	grantConfirmed
	grantManual
	grantReceive
	grantReject
	grantRefused
	grantRecheck
)

type grantReq struct {
	why   grantWhy
	group string // 时机 4：事件的群（要是目标群才算）
}

// grantInfo 是内存里记的授权状态（r.mu 管着）。确定的结果同时存在 qq_target 上；换了群（或者刚启动）时从库里接过来（grantOf）。
type grantInfo struct {
	app         string // 哪个机器人的
	group       string // 这个状态是哪个群的；目标群换了就从头算
	state       string
	checkedAt   time.Time
	deniedSince time.Time
	queriedAt   time.Time
	settled     bool // 本进程对这个群查过一次（有结果或失败了）：之前不做主动尝试
	noAccess    bool // 11253
	errText     string
}

// grantOf 是目标群 tgt 现在的授权状态：内存里记的是别的群（或别的机器人、刚启动）时，从库里接过上一次确定的结果。
func (r *Runtime) grantOf(appID string, tgt *target) grantInfo {
	r.mu.Lock()
	defer r.mu.Unlock()
	return *r.grantLocked(appID, tgt)
}

func (r *Runtime) grantLocked(appID string, tgt *target) *grantInfo {
	g := &r.grant
	if g.app != appID || g.group != tgt.group {
		noAccess := g.app == appID && g.noAccess // 11253 是应用的，不是群的
		state := tgt.grantState
		if state == "" {
			state = GrantUnknown
		}
		*g = grantInfo{app: appID, group: tgt.group, state: state, checkedAt: unixTime(tgt.grantCheckedAt),
			deniedSince: unixTime(tgt.grantDeniedSince), noAccess: noAccess}
	}
	return g
}

// requestGrant 排一次查询，不阻塞（排不下就算了：下一个时机再查；GROUP_MSG_RECEIVE 的恢复决定跟着排不下的那次一起丢，
// 受限的主动发送等下一个时机）。
func (r *Runtime) requestGrant(why grantWhy, group string) {
	select {
	case r.grantCh <- grantReq{why: why, group: group}:
	default:
	}
}

// grantLoop 一个一个地做查询。
func (r *Runtime) grantLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case req := <-r.grantCh:
			r.safe("查机器人群内状态", func() { r.runGrant(ctx, req) })
		}
	}
}

// runGrant 按时机决定查不查、查完记下，再做它带来的事（恢复主动尝试、马上看一眼）。
func (r *Runtime) runGrant(ctx context.Context, req grantReq) {
	l := r.current()
	if l == nil {
		return // 没连、终态、停了：不查
	}
	tgt, err := loadTarget(ctx, r.d.DB, l.appID)
	if err != nil || tgt == nil || !tgt.routes(tgt.group) {
		return
	}
	if (req.why == grantReceive || req.why == grantReject) && req.group != tgt.group {
		return // 别的群的开关事件
	}
	now := r.now()
	restricts := r.restricts.Load() // 查之前主动发送受限过几次（见下面的 resume）
	r.mu.Lock()
	g := r.grantLocked(l.appID, tgt)
	prev := g.state
	query := true
	switch {
	case req.why == grantManual:
	case req.why == grantOnline && !g.queriedAt.IsZero() && now.Sub(g.queriedAt) < GrantMinGap:
		query = false
	case req.why == grantOnline:
	case g.noAccess:
		query = false // 11253 之后只在手动重试、重新上线时再查
	case !g.queriedAt.IsZero() && now.Sub(g.queriedAt) < GrantMinGap:
		query = false
	}
	prevQueried := g.queriedAt
	if query {
		g.queriedAt = now
	}
	r.mu.Unlock()
	if query && !r.queryGrant(ctx, l, tgt.group, now) {
		// 请求没出门（连接换了、终态、停了）：这次不算查过，下一个时机不被 GrantMinGap 挡掉
		r.mu.Lock()
		if r.grant.group == tgt.group && r.grant.queriedAt.Equal(now) {
			r.grant.queriedAt = prevQueried
		}
		r.mu.Unlock()
	}
	r.mu.Lock()
	state := r.grant.state
	if r.grant.group != tgt.group {
		state = prev
	}
	r.mu.Unlock()
	// 查到"变成已授权"才恢复受限的主动发送；但查的那段时间里主动发送又受限了（被 40034105 之类拒发、记成 restricted）的不恢复：
	// 那次受限比这次查询新——是"已授权仍被拒"，按 ActiveRefusedRetry 再试。不这样的话，上线时那次查询刚把状态改成已授权、还没走到
	// 这里，一条主动消息就被拒了，这里又把它恢复、马上再撞一次（b96 查到的偶发：同一条通知 10 毫秒里发了两次，两次都被拒）。
	// GROUP_MSG_RECEIVE（群里刚打开了开关）照旧恢复。
	resume := (state == GrantAllowed && prev != GrantAllowed && r.restricts.Load() == restricts) ||
		(req.why == grantReceive && state != GrantDenied)
	if !resume {
		return
	}
	if _, err := resumeActive(ctx, r.d.DB, l.appID, false); err != nil {
		if ctx.Err() == nil {
			r.d.Log.Warn("QQ：恢复主动发送出错", "err", err)
		}
		return
	}
	r.Wake()
}

// queryGrant 查一次，记下结果：查到确定的结果时更新内存和库；没查到时只记原因（上一次确定的结果不变）。腾讯说调用凭证失效时
// 换一个凭证再查一次。连接不再是当前的（重连、终态、停）时请求不出门，什么都不记，返回假。
func (r *Runtime) queryGrant(ctx context.Context, l *link, group string, now time.Time) bool {
	qctx, cancel := context.WithTimeout(ctx, grantTimeout)
	defer cancel()
	gate := r.gated(qctx, l)
	st, err := l.client.GroupBotState(gate, group)
	var ae *qqbot.APIError
	if errors.As(err, &ae) && tokenRejected(ae) {
		st, err = l.client.GroupBotState(gate, group)
		ae = nil
		errors.As(err, &ae)
	}
	if errors.Is(err, errStaleLink) {
		return false
	}
	act, _ := classify(err, false)
	definite := err == nil && st.HasAllowProactiveMsg
	r.mu.Lock()
	g := &r.grant
	mine := g.app == l.appID && g.group == group
	first := mine && !g.settled
	if mine {
		g.settled = true
		switch {
		case definite:
			if st.AllowProactiveMsg {
				g.state, g.deniedSince = GrantAllowed, time.Time{}
			} else {
				if g.state != GrantDenied || g.deniedSince.IsZero() {
					g.deniedSince = now
				}
				g.state = GrantDenied
			}
			g.checkedAt, g.noAccess, g.errText = now, false, ""
		case err == nil:
			g.errText = "回复里没有 allow_proactive_msg"
		case ae != nil && ae.Code == qqbot.CodeNoAPIPermission:
			g.noAccess, g.errText = true, "应用无权查询（11253）"
		default:
			g.errText = "查询失败：" + reasonCode(ae, err)
		}
	}
	saved := *g
	r.mu.Unlock()
	if mine && definite {
		if err := saveGrant(ctx, r.d.DB, l.appID, saved); err != nil && ctx.Err() == nil {
			r.d.Log.Warn("QQ：记授权状态出错", "err", err)
		}
	}
	if act == actTerminal && ae != nil && ae.Code != qqbot.CodeNoAPIPermission {
		r.terminate(l, reasonOf(actTerminal, ae), ae.Code) // 凭据、封禁、下线：照发送时的处置
		return true
	}
	if first {
		r.Wake() // 本进程第一次查完：之前挡着的主动尝试可以看一眼了
	}
	return true
}

// saveGrant 把确定的结果记在目标群那一行上（还是这个群时）。
func saveGrant(ctx context.Context, q db.Querier, appID string, g grantInfo) error {
	var denied sql.NullInt64
	if g.state == GrantDenied && !g.deniedSince.IsZero() {
		denied = sql.NullInt64{Int64: g.deniedSince.Unix(), Valid: true}
	}
	_, err := q.ExecContext(ctx, `UPDATE qq_target SET grant_state = ?, grant_checked_at = ?, grant_denied_since = ? WHERE app_id = ? AND group_id = ?`,
		g.state, g.checkedAt.Unix(), denied, appID, g.group)
	return err
}

// reasonCode 是查询失败的类别：错误码、HTTP 状态或网络的类别（不用对方的原文）。
func reasonCode(ae *qqbot.APIError, err error) string {
	switch {
	case ae == nil:
		return "网络"
	case ae.Code != 0:
		return itoa(ae.Code)
	case ae.HTTPStatus != 0:
		return "HTTP " + itoa(int64(ae.HTTPStatus))
	case ae.Kind == qqbot.KindNetwork:
		return qqbot.NetworkClass(err)
	}
	return string(ae.Kind)
}

// online：l 是当前连接、长连接在线。
func (r *Runtime) online(l *link) bool {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.cur == l && r.status.State == qqbot.StateOnline
}

// grantStatus 是给设置页看的授权状态（目标群 tgt 的；没有目标群时是不明）。
func (r *Runtime) grantStatus(appID string, tgt *target) GrantStatus {
	if tgt == nil {
		r.mu.Lock()
		defer r.mu.Unlock()
		return GrantStatus{State: GrantUnknown, Queryable: !(r.grant.app == appID && r.grant.noAccess)}
	}
	g := r.grantOf(appID, tgt)
	return GrantStatus{State: g.state, CheckedAt: g.checkedAt, DeniedSince: g.deniedSince, QueriedAt: g.queriedAt, Queryable: !g.noAccess,
		Error: g.errText}
}

// maybeRecheck 是时机 6：主动发送打开着、目标群未授权或不明、应用查得了、有存着等带出的通知、距上次查询满 GrantRecheck。
func (r *Runtime) maybeRecheck(ctx context.Context, l *link) {
	tgt, err := loadTarget(ctx, r.d.DB, l.appID)
	if err != nil || tgt == nil || !tgt.routes(tgt.group) {
		return
	}
	now := r.now()
	g := r.grantOf(l.appID, tgt)
	if !g.settled {
		// 本进程还没有过有结果的查询（上线时的那次没出门、排不下被丢了）：不等 30 分钟，在线时过了 GrantMinGap 就查——不能让
		// 库里存着"已授权"、这个进程却一直不做主动尝试。还没上线时不查（上线就查，见时机 1）。
		if r.online(l) && (g.queriedAt.IsZero() || now.Sub(g.queriedAt) >= GrantMinGap) {
			r.requestGrant(grantRecheck, "")
		}
		return
	}
	if g.state == GrantAllowed || g.noAccess || (!g.queriedAt.IsZero() && now.Sub(g.queriedAt) < GrantRecheck) {
		return
	}
	act, err := r.loadActive(ctx, r.d.DB)
	if err != nil || act.State == ActiveOff {
		return
	}
	chID, active, ok, err := notify.QQChannel(ctx, r.d.DB)
	if err != nil || !ok || !active {
		return
	}
	if held, _, err := r.d.Notify.CountHeldQQ(ctx, r.d.DB, chID); err != nil || held == 0 {
		return
	}
	r.requestGrant(grantRecheck, "")
}

// proactiveProblem 是"主动发送打开着、目标群未授权"的问题（目标群 tgt、主动发送 act 由调用方读好）；没有时 ok 为假。
func (r *Runtime) proactiveProblem(appID string, tgt *target, act ActiveStatus) (notify.QQProblem, bool) {
	if tgt == nil || !tgt.routes(tgt.group) || act.State == ActiveOff {
		return notify.QQProblem{}, false
	}
	g := r.grantOf(appID, tgt)
	if g.state != GrantDenied {
		return notify.QQProblem{}, false
	}
	since := g.deniedSince
	if since.IsZero() {
		since = g.checkedAt
	}
	return notify.QQProblem{ID: ProblemProactiveDenied, Problem: "目标群未授权机器人主动发言", Since: since.Unix()}, true
}
