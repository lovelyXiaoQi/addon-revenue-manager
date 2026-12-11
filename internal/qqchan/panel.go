package qqchan

import (
	"context"
	"database/sql"
	"errors"
	"net"
	"net/http"
	"sort"
	"strconv"
	"time"

	"arris/internal/apperr"
	"arris/internal/audit"
	"arris/internal/db"
	"arris/internal/qqbot"
)

// 指令面板：群里 ＠机器人 时弹出的那一排可点的指令（内容见 panel_items.go，接口见 qqbot 的 panel.go）。官方文档只写了服务端调
// 接口这一种设置方式，所以由平台自己设。同一时刻只有一个同步在跑（panelSem），自动的在一个专门的 goroutine 里一个一个地做。
//
// 什么时候同步：
//
//  1. 目标群确认成功之后：确认的事务提交、回复发出之后排进去，不拖慢确认的回复；
//  2. 长连接上线（启动、重连）时：有目标群，而且腾讯那边不是现在这一版、不是现在的目标群（没同步成功过、成功的那次版本不同、
//     关联的群不是目标群）；
//  3. 设置页手动"重新同步"（SyncPanel，做完再返回）；
//  4. 每分钟看一眼：到了重试的时刻（临时失败，或者旧群还没 del 掉）；或者同 2 的条件成立（排不下、没赶上的时机由它补上）。
//
// 最近一次同步（这一版、这个目标群）永久失败了：2、4 不再试，等手动重新同步、确认目标群，或者面板内容（版本）、目标群变了。凭据
// 一类的失败（401、11243、AppSecret 不对、封禁……，见 qqbot.AuthFailure）例外：长连接上线（2）时再试一次——能上线说明凭证已经
// 能用了。机器人停用、AppSecret 用不了、长连接进了终态（封禁、下线、凭据不对……）、运行时没在跑：都不调（请求出门前核对连接还是
// 当前的，同发消息）。面板的接口不占消息的额度、不占建会话的配额。
//
// 排着的自动请求（2、4）在等的时候有同步记下了结果、或者确认了目标群，就作废（panelReq.stale）：同一版本、同一目标群刚同步过、刚
// 永久失败过，紧跟着的自动请求不再跑一遍；刚确认的由确认自己的那次做。确认（1）、手动（3）照做。"正在同步"（panelBusy，状态是
// PanelPending）从开始到这一次做完为止（结果落库、日志记完）：没在同步时库里的就是做完的结果。
//
// 怎么同步（每做成一步就存下，中途断了下一次接着来）：
//
//  1. 库里记着 panel_id：PUT 改面板项和备注。腾讯说不存在（40030006，改面板项、增删关联的群时都算）就清掉记录，从第 2 步重来；
//     一次同步里只重来一次，重来的那一遍又说不存在就算失败（不自动重试，记录照样清掉）；
//  2. 没有 panel_id：翻完列表（scope=group），找备注是 panelRemark、不是全局生效的面板接管（有几个时接管最早建的那个，别的不动），
//     改面板项；找不到才建（target_type specific，只关联目标群）。建之前先记下要关联的群；建的结果不明（超时、连接断了、5xx、
//     2xx 却没有面板编号）时这一次不再建，下一次从列表开始按备注接管、按记下的群对齐——不会建出重复的面板；
//  3. 关联的群不是目标群：先 add 目标群，再 del 旧群。目标群看得到面板就算同步成了，del 旧群只是尽力而为：临时失败的旧群记着、
//     按退避的时刻接着 del；永久失败的不再管（记一行日志）。接管来的面板不知道关联着哪些群时只 add 目标群。
//
// 不删任何面板（包括自己的），不碰备注不是 panelRemark 的面板。
//
// 失败的处置：超时、连接断了、5xx（带着下面列的永久的码时除外）、429、40030009（操作进行中）、2xx 却缺了该有的东西（含列表翻不完、
// 带平台备注的面板编号不能用：这两种不建）是临时的，退避重试（1 分钟、5 分钟、30 分钟，之后每小时；换了版本或目标群从头算）。
// 凭据一类的不按时间重试，长连接上线时再试（见上）。别的一律按永久的处理：官方列的 11253（应用没有这个接口的权限）、40030020（内容
// 有安全风险）、40030016、40030015、40030011、40030012、40030018、40030021、40030013（超出数量限制，如已经有 20 个面板），以及
// 文档没列到的码。腾讯说调用凭证失效时先换一个凭证再试一次（同发消息）。
//
// 状态存在 qq_panel（迁移 0043），不存腾讯的 message 原文。手动同步记一条审计 ActionPanelSynced（详情只有触发方式、版本号、
// 结果码）；自动的只在失败转成功、成功转失败时记。每次失败记一行日志，带码；回复解不出该有的东西（bad_reply）时还带回复的形状
// （shape：只有顶层的键名和 JSON 类型，见 qqbot.APIError.Shape）。

// 指令面板的状态（PanelStatus.State）。
const (
	PanelOff     = "off"     // 没有目标群，或者机器人没在跑（没配置、停用、AppSecret 用不了、长连接终态、运行时没启动）
	PanelPending = "pending" // 正在同步；还没同步过；成功过而版本或目标群变了、还没同步上
	PanelOK      = "ok"      // 腾讯那边是这一版、关联着现在的目标群（旧群还没 del 掉不影响）
	PanelFailed  = "failed"  // 最近一次同步（这一版、这个目标群）失败了
)

// 同步失败的类别（PanelStatus.Error，qq_panel.error_kind）。
const (
	PanelErrRejected = "rejected"  // 腾讯回了错误码（Code）
	PanelErrHTTP     = "http"      // 腾讯回了 HTTP 错误、没有错误码（HTTPStatus）
	PanelErrTimeout  = "timeout"   // 超时
	PanelErrNetwork  = "network"   // 连接失败或断开
	PanelErrBadReply = "bad_reply" // 2xx 却缺了该有的东西（建面板没给编号、列表里没有 records……）
)

// ActionPanelSynced 是同步指令面板的审计动作（手动的每次一条；自动的只在失败转成功、成功转失败时）。
const ActionPanelSynced = "settings.notify_qq_panel_synced"

// 同步的触发方式（审计详情的 trigger、日志）。
const (
	panelManual    = "manual"    // 设置页的重新同步
	panelConfirmed = "confirmed" // 目标群刚确认
	panelStart     = "start"     // 长连接上线（启动、重连）
	panelRetry     = "retry"     // 临时失败之后到了重试的时刻
	panelCheck     = "check"     // 每分钟的检查发现不是最新的
)

const (
	panelTick           = time.Minute
	defaultPanelTimeout = 2 * time.Minute // 一次同步（连同翻列表、建、改、对齐群）最多多久
	panelMaxPages       = 20
	panelQueue          = 4
)

// panelBackoff：临时失败之后第 1、2、3 次等多久，之后都是最后一个。
var panelBackoff = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute, time.Hour}

// permanentPanelCodes 是官方列的、不自动重试的码（别的不认识的码也不自动重试，见 panelTemporary；列在这里是为了核对清楚）。
// 凭据一类的（11241、11243……）不在这里：长连接上线时再试，见 panelRow.due。
var permanentPanelCodes = map[int64]bool{
	11253:    true, // 这个应用没有该接口的权限
	40030020: true, // 内容有安全风险
	40030016: true, // 缺必填字段
	40030015: true, // 面板项类型不合法
	40030011: true, // 生效场景不合法
	40030012: true, // 生效范围不合法
	40030018: true, // 当前场景不支持
	40030021: true, // 全局面板不能加关联对象
	40030013: true, // 超出数量限制
}

// PanelStatus 是给设置页看的指令面板。时间的零值表示"没有"。
type PanelStatus struct {
	State      string    // PanelOff / PanelPending / PanelOK / PanelFailed
	Error      string    // failed：失败的类别（PanelErr…）；别的状态为空
	Code       int64     // failed：腾讯的错误码；0 = 没有
	HTTPStatus int       // failed：腾讯回的 HTTP 状态；0 = 没有
	OKAt       time.Time // 最近一次同步成功
	AttemptAt  time.Time // 最近一次同步（有结果的）
	// RetryAt 是 failed 时下一次按时间的自动重试（临时失败）；零值 = 不按时间重试：RetryOnOnline 时长连接下一次上线时再试，
	// 否则等手动重新同步，或者面板内容、目标群变了。
	RetryAt time.Time
	// RetryOnOnline：failed 而且是凭据一类的失败（401、11243、AppSecret 不对、封禁……）：长连接下一次上线时自动再试一次。
	RetryOnOnline bool
	Current       bool // 腾讯那边是这一版的面板项、关联着现在的目标群（旧群还没 del 掉不影响）
	Version       int  // 这一版的版本号（panelVersion）
	Items         []PanelItem
}

// errTargetUnconfirmed：没有目标群（没确认过、机器人被移出了群）。
func errTargetUnconfirmed() error {
	return apperr.New(http.StatusConflict, "qq_target_unconfirmed", "QQ 目标群未确认")
}

// ───────────────────────── 库里的一行 ─────────────────────────

// panelRow 是 qq_panel 的一行（没有这一行时是零值）。字符串的空值、数字的 0 对应库里的 NULL。
type panelRow struct {
	panelID, groupID, oldGroup string
	syncedVersion              int64
	result, errKind            string
	code, httpStatus           int64
	failures                   int64
	attemptVersion             int64
	attemptGroup               string
	attemptAt, okAt, retryAt   int64
}

func loadPanel(ctx context.Context, q db.Querier, appID string) (panelRow, error) {
	var p panelRow
	var panelID, groupID, oldGroup, result, errKind, attemptGroup sql.NullString
	var synced, code, status, attemptVersion, attemptAt, okAt, retryAt sql.NullInt64
	err := q.QueryRowContext(ctx, `SELECT panel_id, group_id, old_group_id, synced_version, result, error_kind, code, http_status,
		failures, attempt_version, attempt_group, attempt_at, ok_at, retry_at FROM qq_panel WHERE app_id = ?`, appID).
		Scan(&panelID, &groupID, &oldGroup, &synced, &result, &errKind, &code, &status, &p.failures, &attemptVersion, &attemptGroup,
			&attemptAt, &okAt, &retryAt)
	if errors.Is(err, sql.ErrNoRows) {
		return panelRow{}, nil
	}
	if err != nil {
		return panelRow{}, err
	}
	p.panelID, p.groupID, p.oldGroup, p.result, p.errKind = panelID.String, groupID.String, oldGroup.String, result.String, errKind.String
	p.syncedVersion, p.code, p.httpStatus = synced.Int64, code.Int64, status.Int64
	p.attemptVersion, p.attemptGroup, p.attemptAt, p.okAt, p.retryAt = attemptVersion.Int64, attemptGroup.String, attemptAt.Int64, okAt.Int64, retryAt.Int64
	return p, nil
}

// writePanel 存整行。机器人已经换了 AppID（forgetApp 删掉了旧的这一行）时不写：旧连接上迟到的同步不把它建回来。
func writePanel(ctx context.Context, q db.Querier, appID string, p panelRow, now time.Time) error {
	_, err := q.ExecContext(ctx, `INSERT INTO qq_panel (app_id, panel_id, group_id, old_group_id, synced_version, result, error_kind, code,
		http_status, failures, attempt_version, attempt_group, attempt_at, ok_at, retry_at, updated_at)
		SELECT ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ? WHERE EXISTS (SELECT 1 FROM qq_bot WHERE id = 1 AND app_id = ?)
		ON CONFLICT (app_id) DO UPDATE SET panel_id = excluded.panel_id, group_id = excluded.group_id, old_group_id = excluded.old_group_id,
		  synced_version = excluded.synced_version, result = excluded.result, error_kind = excluded.error_kind, code = excluded.code,
		  http_status = excluded.http_status, failures = excluded.failures, attempt_version = excluded.attempt_version,
		  attempt_group = excluded.attempt_group, attempt_at = excluded.attempt_at, ok_at = excluded.ok_at, retry_at = excluded.retry_at,
		  updated_at = excluded.updated_at`,
		appID, nullText(p.panelID), nullText(p.groupID), nullText(p.oldGroup), nullNum(p.syncedVersion), nullText(p.result),
		nullText(p.errKind), nullNum(p.code), nullNum(p.httpStatus), p.failures, nullNum(p.attemptVersion), nullText(p.attemptGroup),
		nullNum(p.attemptAt), nullNum(p.okAt), nullNum(p.retryAt), now.Unix(), appID)
	return err
}

func nullText(s string) sql.NullString { return sql.NullString{String: s, Valid: s != ""} }
func nullNum(n int64) sql.NullInt64    { return sql.NullInt64{Int64: n, Valid: n != 0} }

// current：腾讯那边是这一版的面板项、关联着群 group。还没 del 掉的旧群不算在内：del 旧群只是尽力而为。
func (p panelRow) current(group string) bool {
	return p.panelID != "" && p.syncedVersion == panelVersion && p.groupID == group
}

// triedNow：最近一次同步要同步成的就是这一版、群 group。
func (p panelRow) triedNow(group string) bool {
	return p.attemptAt > 0 && p.attemptVersion == panelVersion && p.attemptGroup == group
}

// authFailed：最近一次同步是凭据一类的失败（qqbot.AuthFailure：401、11243、AppSecret 不对、封禁……）。
func (p panelRow) authFailed() bool {
	return p.result == PanelFailed && qqbot.AuthFailure(p.code, int(p.httpStatus))
}

// due：自动同步（目标群刚确认的除外）做不做，trig 是这一次的时机。最近一次（这一版、这个群）失败了的：临时的到了重试的时刻做，
// 凭据一类的长连接上线（panelStart）时做，别的不做。腾讯那边已经是最新的：只差旧群还没 del 掉时到了重试的时刻做（没排时刻的
// 马上做）。别的看腾讯那边是不是最新的。
func (p panelRow) due(group string, now time.Time, trig string) bool {
	if p.triedNow(group) && p.result == PanelFailed {
		switch {
		case p.retryAt > 0:
			return now.Unix() >= p.retryAt
		case trig == panelStart:
			return p.authFailed()
		}
		return false
	}
	if !p.current(group) {
		return true
	}
	return p.oldGroup != "" && now.Unix() >= p.retryAt
}

// forget：面板在腾讯那边不存在了，连同它关联的群一起忘掉。
func (p *panelRow) forget() { p.panelID, p.groupID, p.oldGroup = "", "", "" }

// ───────────────────────── 状态 ─────────────────────────

// panelStatus 是给设置页看的指令面板：机器人 appID，目标群 tgt（没有时为 nil）。
func (r *Runtime) panelStatus(ctx context.Context, appID string, tgt *target) (PanelStatus, error) {
	st := PanelStatus{State: PanelOff, Version: panelVersion, Items: PanelItems()}
	p, err := loadPanel(ctx, r.d.DB, appID)
	if err != nil {
		return st, err
	}
	st.OKAt, st.AttemptAt = unixTime(p.okAt), unixTime(p.attemptAt)
	if tgt == nil || !tgt.routes(tgt.group) {
		return st, nil
	}
	st.Current = p.current(tgt.group)
	if l := r.current(); l == nil || l.appID != appID {
		return st, nil
	}
	switch {
	case r.panelBusy.Load():
		st.State = PanelPending
	case p.triedNow(tgt.group) && p.result == PanelFailed:
		st.State, st.Error, st.Code, st.HTTPStatus, st.RetryAt = PanelFailed, p.errKind, p.code, int(p.httpStatus), unixTime(p.retryAt)
		st.RetryOnOnline = p.authFailed()
	case st.Current:
		st.State = PanelOK
	default:
		st.State = PanelPending
	}
	return st, nil
}

// ───────────────────────── 触发 ─────────────────────────

// SyncPanel 是设置页的"重新同步"：马上同步一次指令面板（正在跑的同步先做完），做完再返回；不管腾讯那边是不是已经最新都照做一遍。
// 腾讯那边失败不算这里的错误：结果在 Status 的 Panel 里。审计 ActionPanelSynced（详情：触发方式 manual、版本号、结果码）。
// 错误：409 qq_not_configured、qq_not_running（停用了、AppSecret 用不了、长连接进了终态、运行时没在跑，或者同步途中重连了）、
// qq_target_unconfirmed（没有目标群）。
func (r *Runtime) SyncPanel(ctx context.Context, actor Actor) error {
	if _, _, err := r.panelReady(ctx); err != nil {
		return err
	}
	select {
	case r.panelSem <- struct{}{}:
	case <-ctx.Done():
		return ctx.Err()
	}
	defer func() { <-r.panelSem }()
	l, group, err := r.panelReady(ctx) // 等的时候可能重连了、换了目标群
	if err != nil {
		return err
	}
	// 请求发出去之后不随这次 HTTP 请求取消：做到一半丢下的话，已经做成的步骤照样存着，只是结果没记下。
	err = r.runPanel(context.WithoutCancel(ctx), l, group, panelManual, &actor)
	if errors.Is(err, errStaleLink) {
		return errNotRunning()
	}
	return err
}

// panelReady 是手动同步的前提：配置了、机器人在跑、有目标群。
func (r *Runtime) panelReady(ctx context.Context) (*link, string, error) {
	cfg, err := r.Config(ctx)
	if err != nil {
		return nil, "", err
	}
	if cfg == nil {
		return nil, "", errNotConfigured()
	}
	l := r.current()
	if l == nil || l.appID != cfg.AppID {
		return nil, "", errNotRunning()
	}
	tgt, err := loadTarget(ctx, r.d.DB, l.appID)
	if err != nil {
		return nil, "", err
	}
	if tgt == nil || !tgt.routes(tgt.group) {
		return nil, "", errTargetUnconfirmed()
	}
	return l, tgt.group, nil
}

// panelReq 是一次自动同步的请求：时机，和请求时的 panelGen。
type panelReq struct {
	trig string
	gen  int64
}

// panelRequest 是此刻的一次请求。
func (r *Runtime) panelRequest(trig string) panelReq {
	return panelReq{trig: trig, gen: r.panelGen.Load()}
}

// stale：请求之后有同步记下了结果、或者确认了目标群（panelGen 变了）。自动的时机（上线、检查、重试）这时作废——同一版本、同一
// 目标群刚同步过（成了、失败了，包括凭据一类的失败：上线在它之前，说明不了凭证已经能用），或者刚确认、确认自己的那次同步会做；
// 漏掉的由每分钟的检查补上。确认群是人的操作，照做（panelDue）。
func (q panelReq) stale(r *Runtime) bool {
	return q.trig != panelConfirmed && r.panelGen.Load() != q.gen
}

// requestPanel 排一次自动同步，不阻塞（排不下就算了：每分钟的检查会补上）。
func (r *Runtime) requestPanel(trig string) {
	select {
	case r.panelCh <- r.panelRequest(trig):
	default:
	}
}

// panelLoop 一个一个地做自动同步：排进来的（目标群刚确认、长连接上线），和每分钟一次的检查。
func (r *Runtime) panelLoop(ctx context.Context) {
	t := time.NewTicker(panelTick)
	defer t.Stop()
	for {
		var req panelReq
		select {
		case <-ctx.Done():
			return
		case req = <-r.panelCh:
		case <-t.C:
			req = r.panelRequest(panelCheck)
		}
		r.safe("同步指令面板", func() { r.autoPanel(ctx, req) })
	}
}

// autoPanel 是一次自动同步：请求没作废（panelReq.stale）、机器人在跑、有目标群，而且该同步（panelDue）时同步。等 panelSem
// 的时候别的同步可能刚做完：拿到之后再看一遍。
func (r *Runtime) autoPanel(ctx context.Context, req panelReq) {
	l := r.current()
	if l == nil || req.stale(r) {
		return
	}
	if _, _, run, err := r.panelDue(ctx, l, req.trig); err != nil || !run {
		if err != nil && ctx.Err() == nil {
			r.d.Log.Warn("QQ：读指令面板的状态出错", "err", err)
		}
		return
	}
	select {
	case r.panelSem <- struct{}{}:
	case <-ctx.Done():
		return
	}
	defer func() { <-r.panelSem }()
	if l = r.current(); l == nil || req.stale(r) {
		return
	}
	group, label, run, err := r.panelDue(ctx, l, req.trig)
	if err != nil || !run {
		return
	}
	if err := r.runPanel(ctx, l, group, label, nil); err != nil && !errors.Is(err, errStaleLink) && ctx.Err() == nil {
		r.d.Log.Warn("QQ：同步指令面板时读写库出错", "err", err)
	}
}

// panelDue：这一次自动同步做不做、同步成哪个群。目标群刚确认的照做；别的看 panelRow.due。label 是审计、日志里的触发方式（到了
// 重试时刻的是 retry）。
func (r *Runtime) panelDue(ctx context.Context, l *link, trig string) (group, label string, run bool, err error) {
	tgt, err := loadTarget(ctx, r.d.DB, l.appID)
	if err != nil || tgt == nil || !tgt.routes(tgt.group) {
		return "", "", false, err
	}
	if trig == panelConfirmed {
		return tgt.group, trig, true, nil
	}
	p, err := loadPanel(ctx, r.d.DB, l.appID)
	if err != nil || !p.due(tgt.group, r.now(), trig) {
		return "", "", false, err
	}
	if p.triedNow(tgt.group) && p.retryAt > 0 {
		trig = panelRetry
	}
	return tgt.group, trig, true, nil
}

// ───────────────────────── 同步 ─────────────────────────

// storeError 是同步途中读写库出错（不是腾讯那边的失败：不记成同步失败）。
type storeError struct{ err error }

func (e storeError) Error() string { return e.err.Error() }
func (e storeError) Unwrap() error { return e.err }

// goneError 是腾讯说库里记着的面板不存在了（40030006）：清掉记录、重来一次。
type goneError struct{ err error }

func (e goneError) Error() string { return e.err.Error() }
func (e goneError) Unwrap() error { return e.err }

// gone 把改面板、增删关联对象时的 40030006 标成 goneError。
func gone(err error) error {
	var ae *qqbot.APIError
	if errors.As(err, &ae) && ae.Code == qqbot.CodePanelNotFound {
		return goneError{err}
	}
	return err
}

// runPanel 同步一次并记下结果（调用方拿着 panelSem）。actor 不为 nil 是手动的。请求没出门（连接换了、进了终态、停了）、运行时要
// 退出时不记结果（已经做成的步骤照样存着），返回 errStaleLink、ctx 的错误；读写库出错原样返回。腾讯那边失败不算错误：结果记在库里。
func (r *Runtime) runPanel(ctx context.Context, l *link, group, trig string, actor *Actor) error {
	r.panelBusy.Store(true)
	defer r.panelBusy.Store(false)
	p, err := loadPanel(ctx, r.d.DB, l.appID)
	if err != nil {
		return err
	}
	prev := p.result
	if !p.triedNow(group) {
		p.failures = 0 // 换了版本、换了目标群：退避从头算
	}
	timeout := r.d.PanelTimeout
	if timeout <= 0 {
		timeout = defaultPanelTimeout
	}
	sctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	save := func() error {
		if p.oldGroup == "" && p.result != PanelFailed {
			p.retryAt = 0 // 那是为 del 旧群排的重试：旧群已经没了（同表上的约束）
		}
		if err := writePanel(ctx, r.d.DB, l.appID, p, r.now()); err != nil {
			return storeError{err}
		}
		return nil
	}
	delErr, err := r.panelSteps(r.gated(sctx, l), l, &p, group, save)
	var se storeError
	switch {
	case errors.As(err, &se):
		return se.err
	case errors.Is(err, errStaleLink):
		return errStaleLink
	case (err != nil || delErr != nil) && ctx.Err() != nil:
		return ctx.Err()
	}
	return r.finishPanel(ctx, l.appID, &p, prev, group, trig, err, delErr, actor)
}

// panelSteps 是同步的几步（见文件开头），gate 是请求出门前核对连接的 ctx，save 存下做到哪了。返回的 err 是同步失败；delErr 是同步
// 成了、只是 del 旧群临时失败（尽力而为，见 alignPanel）。面板不见了（40030006）时清掉记录重来一次；重来的那一遍又不见了就算
// 失败（记录照样清掉，下一次从列表开始）。
func (r *Runtime) panelSteps(gate context.Context, l *link, p *panelRow, group string, save func() error) (delErr, err error) {
	content := panelContent()
	for round := 1; ; round++ {
		delErr, err := r.panelRound(gate, l, p, group, content, save)
		var g goneError
		if !errors.As(err, &g) {
			return delErr, err
		}
		p.forget()
		if err := save(); err != nil {
			return nil, err
		}
		if round == 2 {
			return nil, g.err
		}
		r.d.Log.Info("QQ：指令面板在腾讯那边不存在了，清掉记录重来")
	}
}

// panelRound 是一遍：没有面板编号时按备注接管或者新建，有了就改面板项，再对齐关联的群。
func (r *Runtime) panelRound(gate context.Context, l *link, p *panelRow, group string, content qqbot.Panel, save func() error) (delErr, err error) {
	if p.panelID == "" {
		id, err := r.findPanel(gate, l)
		if err != nil {
			return nil, err
		}
		if id == "" {
			// 没有我们的面板：建，只关联目标群。先记下要关联的群：结果不明时下一次按备注接管、按它对齐。
			p.groupID, p.oldGroup = group, ""
			if err := save(); err != nil {
				return nil, err
			}
			id, err := retryToken(func() (string, error) { return l.client.CreatePanel(gate, []string{group}, content) })
			if err != nil {
				return nil, err
			}
			p.panelID = id
			return nil, save()
		}
		p.panelID = id
		if err := save(); err != nil {
			return nil, err
		}
		r.d.Log.Info("QQ：按备注接管了已有的指令面板")
	}
	if _, err := retryToken(func() (int64, error) { return l.client.UpdatePanel(gate, p.panelID, content) }); err != nil {
		return nil, gone(err)
	}
	return r.alignPanel(gate, l, p, group, save)
}

// alignPanel 把关联的群对齐到目标群：先 add 目标群，再 del 旧群。目标群看得到面板才是要紧的，del 旧群只是尽力而为：临时失败的
// 旧群记着、作为 delErr 返回（同步照样算成，按退避的时刻接着 del）；永久失败的不再管，清掉、记一行日志。
func (r *Runtime) alignPanel(gate context.Context, l *link, p *panelRow, group string, save func() error) (delErr, err error) {
	targets := func(op, g string) error {
		_, err := retryToken(func() (struct{}, error) {
			return struct{}{}, l.client.UpdatePanelTargets(gate, p.panelID, op, []string{g})
		})
		return gone(err)
	}
	if p.groupID != group {
		if p.oldGroup == group {
			// 目标群换回了还没 del 掉的旧群：它本来就关联着，不再 add；刚才关联着的变成要 del 的。
			p.groupID, p.oldGroup = group, p.groupID
		} else {
			if err := targets(qqbot.PanelOpAdd, group); err != nil {
				return nil, err
			}
			if p.groupID != "" {
				if p.oldGroup != "" {
					r.d.Log.Warn("QQ：指令面板还有一个旧群没 del 掉，目标群又换了：那个旧群不再管")
				}
				p.oldGroup = p.groupID
			}
			p.groupID = group
		}
		if err := save(); err != nil {
			return nil, err
		}
	}
	if p.oldGroup == group {
		p.oldGroup = "" // 不能把目标群 del 掉
	}
	if p.oldGroup == "" {
		return nil, nil
	}
	err = targets(qqbot.PanelOpDel, p.oldGroup)
	var g goneError
	switch {
	case err == nil:
	case errors.As(err, &g), errors.Is(err, errStaleLink):
		return nil, err // 面板不见了：重来；连接换了：这一次不记
	case panelFailureOf(err).temporary:
		return err, nil
	default:
		r.d.Log.Warn("QQ：指令面板 del 旧群失败，不再重试", panelFailureOf(err).logArgs()...)
	}
	p.oldGroup = ""
	return nil, save()
}

// findPanel 翻完列表，找我们的面板：备注是 panelRemark、不是全局生效的。有几个时取最早建的（别的不动）；没有时返回空。带着
// 平台备注、编号却不能用的面板也算"有"：宁可这次失败，也不再建一个。
func (r *Runtime) findPanel(gate context.Context, l *link) (string, error) {
	var mine []qqbot.PanelRecord
	unusable := 0
	shape := "" // 最后一页回复的形状：下面自己判回复不对时带进错误
	cursor, seen := "", map[string]bool{}
	for page := 1; ; page++ {
		pg, err := retryToken(func() (*qqbot.PanelPage, error) { return l.client.ListPanels(gate, cursor, qqbot.MaxPanelPageSize) })
		if err != nil {
			return "", err
		}
		shape = pg.Shape
		for _, rec := range pg.Records {
			switch {
			case rec.Panel.Remark != panelRemark || rec.TargetType == qqbot.PanelTargetAll:
			case qqbot.ValidPanelID(rec.ID):
				mine = append(mine, rec)
			default:
				unusable++
			}
		}
		if pg.IsEnd || pg.NextCursor == "" {
			break
		}
		if seen[pg.NextCursor] || page >= panelMaxPages {
			// 翻不完（游标绕回来了）：宁可这次失败，也不能当成没有、再建一个。
			return "", &qqbot.APIError{HTTPStatus: http.StatusOK, Kind: qqbot.KindOther, Message: "面板列表翻不完", Shape: shape}
		}
		seen[pg.NextCursor] = true
		cursor = pg.NextCursor
	}
	if len(mine) == 0 && unusable > 0 {
		return "", &qqbot.APIError{HTTPStatus: http.StatusOK, Kind: qqbot.KindOther, Message: "带平台备注的面板编号不能用", Shape: shape}
	}
	if len(mine) == 0 {
		return "", nil
	}
	sort.SliceStable(mine, func(i, j int) bool {
		a, b := mine[i].CreatedAt, mine[j].CreatedAt
		switch {
		case a.IsZero() != b.IsZero():
			return !a.IsZero() // 有建立时间的排前面
		case !a.Equal(b):
			return a.Before(b)
		}
		return mine[i].ID < mine[j].ID
	})
	if len(mine) > 1 {
		r.d.Log.Warn("QQ：有几个带平台备注的指令面板，接管最早建的那个，别的不动", "count", len(mine))
	}
	return mine[0].ID, nil
}

// retryToken 调一次面板接口；腾讯说调用凭证不对或过期（qqbot 已经扔掉了它）时换一个凭证再调一次——凭证正常轮换时也会碰到，同
// 发消息。被拒的那次没有执行，建面板也可以这样再调。
func retryToken[T any](call func() (T, error)) (T, error) {
	v, err := call()
	var ae *qqbot.APIError
	if errors.As(err, &ae) && tokenRejected(ae) {
		return call()
	}
	return v, err
}

// ───────────────────────── 结果 ─────────────────────────

// panelFailure 是一次同步失败的样子：类别、码、HTTP 状态，回复解不出该有的东西时还有回复的形状（只有键名和类型）。
type panelFailure struct {
	kind      string
	code      int64
	status    int
	shape     string
	temporary bool
}

// logArgs 是日志里的这几项（形状只在有时才写）。
func (f panelFailure) logArgs() []any {
	args := []any{"error", f.kind, "code", f.code, "http", f.status}
	if f.shape != "" {
		args = append(args, "shape", f.shape)
	}
	return args
}

// panelFailureOf 把同步失败归类。
func panelFailureOf(err error) panelFailure {
	var ae *qqbot.APIError
	if !errors.As(err, &ae) {
		return panelFailure{kind: PanelErrNetwork, temporary: true}
	}
	f := panelFailure{code: ae.Code, status: ae.HTTPStatus, shape: ae.Shape, temporary: panelTemporary(ae)}
	switch {
	case ae.Kind == qqbot.KindNetwork && isTimeout(ae):
		f.kind = PanelErrTimeout
	case ae.Kind == qqbot.KindNetwork:
		f.kind = PanelErrNetwork
	case ae.Code != 0:
		f.kind = PanelErrRejected
	case ae.HTTPStatus >= 300:
		f.kind = PanelErrHTTP
	default:
		f.kind = PanelErrBadReply // 2xx 却缺东西，或者回复里的编号不能用
	}
	return f
}

// panelTemporary：过一会儿按时间自动再试。超时、连接断了、5xx、429（含频率类的码）、40030009、2xx 却缺了该有的东西（建面板的
// 结果不明：下一次先翻列表）是临时的；官方列的永久的码、别的 4xx、文档没列的码不按时间再试；凭据一类的（KindAuth、401）也不按
// 时间再试，长连接上线时再试（panelRow.due）。
func panelTemporary(ae *qqbot.APIError) bool {
	switch {
	case ae.Kind == qqbot.KindNetwork, ae.Kind == qqbot.KindUnconfirmed, ae.Code == qqbot.CodePanelBusy:
		return true
	case permanentPanelCodes[ae.Code], ae.Kind == qqbot.KindAuth, ae.HTTPStatus == http.StatusUnauthorized:
		return false
	case ae.HTTPStatus == http.StatusTooManyRequests, ae.Kind == qqbot.KindRateLimited, ae.HTTPStatus >= 500:
		return true
	case ae.Code == 0 && ae.HTTPStatus >= 200 && ae.HTTPStatus <= 299:
		return true
	}
	return false
}

func isTimeout(err error) bool {
	var ne net.Error
	return errors.Is(err, context.DeadlineExceeded) || errors.As(err, &ne) && ne.Timeout()
}

// panelBackoffFor 是连续第 n 次失败之后等多久。
func panelBackoffFor(n int64) time.Duration {
	switch {
	case n < 1:
		n = 1
	case n > int64(len(panelBackoff)):
		n = int64(len(panelBackoff))
	}
	return panelBackoff[n-1]
}

// panelResultCode 是审计里的结果码：ok，或者失败的码——腾讯的错误码、http_<状态>、timeout、network、bad_reply。
func panelResultCode(p *panelRow) string {
	switch {
	case p.result == PanelOK:
		return "ok"
	case p.errKind == PanelErrRejected:
		return strconv.FormatInt(p.code, 10)
	case p.errKind == PanelErrHTTP:
		return "http_" + strconv.FormatInt(p.httpStatus, 10)
	}
	return p.errKind
}

// finishPanel 记下一次同步的结果（failure 为 nil 是成功；delErr 不为 nil 是成功了、只是 del 旧群临时失败：旧群记着，按退避的
// 时刻接着 del），连同要记的审计在一个事务里；失败、旧群没 del 掉各记一行日志，带码。
func (r *Runtime) finishPanel(ctx context.Context, appID string, p *panelRow, prev, group, trig string, failure, delErr error,
	actor *Actor) error {
	now := r.now()
	p.attemptVersion, p.attemptGroup, p.attemptAt = panelVersion, group, now.Unix()
	var f panelFailure
	if failure == nil {
		p.result, p.errKind, p.code, p.httpStatus, p.retryAt = PanelOK, "", 0, 0, 0
		p.syncedVersion, p.okAt = panelVersion, now.Unix()
		if delErr == nil {
			p.failures = 0
		} else {
			p.failures++
			p.retryAt = now.Add(panelBackoffFor(p.failures)).Unix()
		}
	} else {
		f = panelFailureOf(failure)
		p.result, p.errKind, p.code, p.httpStatus = PanelFailed, f.kind, f.code, int64(f.status)
		p.failures++
		p.retryAt = 0
		if f.temporary {
			p.retryAt = now.Add(panelBackoffFor(p.failures)).Unix()
		}
	}
	detail := map[string]any{"trigger": trig, "version": panelVersion, "result": panelResultCode(p)}
	err := db.Tx(ctx, r.d.DB, func(tx *sql.Tx) error {
		if err := writePanel(ctx, tx, appID, *p, now); err != nil {
			return err
		}
		switch {
		case actor != nil:
			return audit.Record(ctx, tx, audit.Entry{UserID: nullable(actor.UserID), Username: actor.Username, Action: ActionPanelSynced,
				Detail: detail, IP: actor.IP, At: now})
		case prev != "" && prev != p.result:
			return audit.Record(ctx, tx, audit.System(ActionPanelSynced, "", detail, now))
		}
		return nil
	})
	if err != nil {
		return err
	}
	r.panelGen.Add(1) // 结果落了库：在这之前排下的自动请求作废（panelReq.stale）
	retry := "manual"
	switch {
	case p.retryAt > 0:
		retry = time.Unix(p.retryAt, 0).Sub(now).String()
	case p.authFailed():
		retry = "online" // 长连接下一次上线时
	}
	switch {
	case failure != nil:
		r.d.Log.Warn("QQ：同步指令面板失败", append(append([]any{"trigger", trig}, f.logArgs()...), "retry_in", retry)...)
	case delErr != nil:
		r.d.Log.Info("QQ：指令面板已同步", "trigger", trig, "version", panelVersion)
		r.d.Log.Warn("QQ：指令面板的旧群没 del 掉，按时接着 del", append(panelFailureOf(delErr).logArgs(), "retry_in", retry)...)
	default:
		r.d.Log.Info("QQ：指令面板已同步", "trigger", trig, "version", panelVersion)
	}
	return nil
}
