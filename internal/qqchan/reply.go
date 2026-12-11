package qqchan

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/db"
	"arris/internal/notify"
	"arris/internal/qqbot"
)

// 发送：唯一的出口。一条消息是对一条 @（锚点）的被动回复，或者（设置里打开了主动发送、又没有可用的锚点时）一条主动消息：
//
//  1. 一个事务里：被动回复重读锚点（没被停用、没过期、还有序号），占下一个序号；挑出这一条装得下的存着的通知（从旧到新）、
//     冻结报文（qq_replies.text，status sending）、在 notify_deliveries 上记下被这条消息占着；
//  2. 发（事务外，请求出门前核对连接还是当前的：重连了、进终态了就不发，通知放回去）。被动回复结果不明（网络、超时、5xx）时
//     等一会儿，用同一个锚点、同一个序号再发同一段文字，最多 len(RetryWaits) 次、不超过锚点的时效；主动消息结果不明时不重发
//     （可能已经发出去了），记结果待核。腾讯说调用凭证失效（tokenRejected）时 qqbot 已经扔掉了那个凭证：换一个再发一次（被拒的
//     那次没有发出去），还不行才算终态；
//  3. 一个事务里记结果（见 finish 和错误码的处置表 classify）。放回去的通知所在的群已经不是目标群了（换了目标群）时记过期，
//     不转到新的群。
//
// 记发送次数失败时不发、放回去。被动回复只要有一次尝试的结果不明（可能已经发出去了），之后除了明确成功一律记待核，不放回
// （放回去的话下一次 @ 又带出一遍，群里可能看到两遍）。进程在第 2 步中间退出、记结果失败：消息停在 sending，下次启动时、
// 或者停了 stuckAfter 之后按结果不明处理（recoverSending）。
//
// 内容被拒（违规、太长、带链接）：不能整批放回（下一次又带着它、又被拒，后面的通知全发不出去），也不能整批记失败（连累同一条
// 里别的通知）。只带了一条通知（没有指令的回答）的，这一条记失败、不再发；带了几条的放回去，由 deliver / activeSend 拆开逐条
// 发、逐条判定；指令的回答连同带出的通知被拒时，先去掉通知单独把回答发出去，带出的通知再逐条判定，序号不够时没判定到的存着。
// 一次发送里被拒最多 ContentRejectLimit 次，剩下的存着等下一次机会。内容被拒不算主动发送的故障（不退避、不暂停）。

// action 是一次发送的结果怎么处置。
type action int

const (
	actSent          action = iota // 有成功的回执：记已送达
	actRetry                       // 结果不明（网络、超时、5xx）：被动回复用同一个序号、同一段文字再发
	actReview                      // 结果待核（重复序号又没有成功的回执、2xx 却没有回执、重试也还不明）：不换锚点重发
	actAnchorDead                  // 锚点过期或超次（含被动回复报主动无权限）：停用这个锚点，通知留着等下一个 @
	actTargetDown                  // 机器人不在群里、被禁言：目标群标成不可用，通知留着
	actRetryLater                  // 限频（HTTP 429、频率类的码）：通知留着，下一次机会再带
	actFail                        // 内容被拒、不允许链接：这些通知记失败、不再自动带出（可以手动重发）
	actTerminal                    // 凭据不对、封禁、下线：长连接进终态（要人处理），通知留着
	actStop                        // 不认识的错误码、重定向：停（不重试），通知记失败，留下码和时间
	actActiveRefused               // 主动发送没有权限（40034105、40034102）：通知留着走被动，暂停后续的主动尝试
	actActiveBackoff               // 主动发送超频（40034100）：通知留着，ActiveBackoff 之后再试主动
	actNotSent                     // 没有发出去（连接已更换或停止、记发送次数失败）：通知放回去
)

// ContentRejectLimit：一次带出、一次主动发送（一次唤醒）里内容被拒最多几次；到了就停，剩下的存着、下一次机会再拆开判定。
const ContentRejectLimit = 3

// targetDownCodes：机器人不是群成员、被禁言。
var targetDownCodes = map[int64]bool{40034101: true, 40054003: true, 40054002: true}

// activeRefusedCodes：主动消息没有权限。
var activeRefusedCodes = map[int64]bool{40034105: true, 40034102: true}

// classify 是错误码的处置表（设计草稿第 9 节）。HTTP 401、429 不管业务码。active 为真是主动消息。
func classify(err error, active bool) (action, *qqbot.APIError) {
	if err == nil {
		return actSent, nil
	}
	var ae *qqbot.APIError
	if !errors.As(err, &ae) {
		return actRetry, nil
	}
	switch {
	case ae.HTTPStatus == http.StatusUnauthorized || ae.Kind == qqbot.KindAuth:
		return actTerminal, ae
	case active && ae.Kind == qqbot.KindQuota:
		return actActiveBackoff, ae
	case ae.HTTPStatus == http.StatusTooManyRequests || ae.Kind == qqbot.KindRateLimited || ae.Kind == qqbot.KindQuota:
		return actRetryLater, ae
	case ae.Kind == qqbot.KindNetwork, ae.Code == 0 && ae.HTTPStatus >= 500:
		return actRetry, ae
	case ae.Kind == qqbot.KindDuplicate, ae.Kind == qqbot.KindUnconfirmed:
		return actReview, ae
	case ae.Kind == qqbot.KindNoPermission && targetDownCodes[ae.Code]:
		return actTargetDown, ae
	case active && ae.Kind == qqbot.KindNoPermission && activeRefusedCodes[ae.Code]:
		return actActiveRefused, ae
	case active:
		// 主动消息碰到锚点类的码（不该有）、别的没权限的码：照不认识的处理（主动发送暂停、留下码）。内容被拒照内容被拒（主动的
		// 通知也只是放回去，见 finish）；5xx 带了不认识的码：结果不明。
		switch {
		case ae.Kind == qqbot.KindContent || ae.Kind == qqbot.KindURL:
			return actFail, ae
		case ae.HTTPStatus >= 500:
			return actRetry, ae
		}
		return actStop, ae
	case ae.Kind == qqbot.KindReplyExpired, ae.Kind == qqbot.KindNoPermission:
		return actAnchorDead, ae
	case ae.Kind == qqbot.KindContent, ae.Kind == qqbot.KindURL:
		return actFail, ae
	}
	return actStop, ae
}

// tokenRejected：腾讯说调用凭证不对或过期（HTTP 401 没有错误码，或 11241、11243、11244）。凭证正常轮换时也可能碰到：
// qqbot 已经扔掉了这个凭证，换一个新的再试一次；封禁、下线、AppID 不对这些码不算。
func tokenRejected(ae *qqbot.APIError) bool {
	if ae == nil {
		return false
	}
	switch ae.Code {
	case 11241, 11243, 11244:
		return true
	case 0:
		return ae.HTTPStatus == http.StatusUnauthorized
	}
	return false
}

// reasonOf 是给人看的原因：固定的说法加腾讯的错误码、HTTP 状态（不用对方的原文）。
func reasonOf(act action, ae *qqbot.APIError) string {
	text := map[action]string{
		actRetry: "QQ 消息的结果不明（网络）", actReview: "QQ 消息的结果待核", actAnchorDead: "QQ 回复锚点已过期或超次",
		actTargetDown: "机器人不在目标群或被禁言", actRetryLater: "QQ 接口限频", actFail: "QQ 拒绝了内容",
		actTerminal: "QQ 机器人凭据或状态异常", actStop: "QQ 返回未识别的错误", actActiveRefused: "QQ 主动消息无权限",
		actActiveBackoff: "QQ 主动消息超频", actNotSent: "QQ 消息没有发出",
	}[act]
	if act == actFail && ae != nil {
		text = "QQ 判定内容不合规"
		if ae.Kind == qqbot.KindURL {
			text = "QQ 不允许消息带链接"
		}
	}
	if ae == nil {
		return text
	}
	switch {
	case ae.Code != 0:
		return fmt.Sprintf("%s（%d）", text, ae.Code)
	case ae.HTTPStatus != 0:
		return fmt.Sprintf("%s（HTTP %d）", text, ae.HTTPStatus)
	case ae.Kind == qqbot.KindNetwork:
		return text + "（" + qqbot.NetworkClass(ae) + "）"
	}
	return text
}

// replyRow 是冻结好的一条消息。
type replyRow struct {
	id       int64
	anchorID int64 // 主动消息为 0
	msgID    string
	group    string
	seq      int
	text     string
	active   bool
	expires  time.Time // 被动回复：锚点的时效
	// head：带着指令的回答（purpose reply）；notifs：占着的通知（recoverSending 读出来的没有，finish 按库里的数）。
	head   bool
	notifs []int64
	// recovered：停在发出中、由 recoverSending 处理的（主动消息记待核时不算主动发送的故障，不退避）。
	recovered bool
	// uncertain：有一次尝试的结果不明（可能已经发出去了）：之后除了明确成功一律记待核（post 记）。
	uncertain bool
}

// freezeOpts 是冻结一条被动回复的参数。
type freezeOpts struct {
	head  string // 开头的文字（指令的回答）；马上带出时为空
	carry bool   // 带出存着的通知
	last  bool   // 这次能用的最后一个序号：还剩的通知写"另 N 条"
	push  bool   // 马上带出：只用可以马上带出的锚点
	quiet bool   // 安静时段（马上带出时不带通知）
	only  int64  // 拆开逐条判定：只带这一条通知（不带开头的文字、不写"另 N 条"）；这一条已经不能带出时不冻结
}

// deliver 对锚点 anchorID 发回复：head 是开头的文字（指令的回复；马上带出时为空），carry 为真时把存着的通知带出，最多用
// maxSeqs 个序号（还要看锚点剩多少）。内容被拒时按文件开头的规则拆开逐条判定；别的发不成就停（锚点停用、限频、结果不明……
// 都不再用这个锚点接着发）。
func (r *Runtime) deliver(ctx context.Context, l *link, anchorID int64, head string, carry bool, maxSeqs int) {
	push := head == ""
	quiet := push && r.quiet(ctx)
	var suspects []int64 // 被判不合规的那一条消息里的通知：一条一条地发、判定
	headOnly := false    // 指令的回答连同带出的通知被判不合规：先单独把回答发出去
	rejects := 0
	for i := 0; i < maxSeqs; {
		o := freezeOpts{head: head, carry: carry && !headOnly, last: i == maxSeqs-1, push: push, quiet: quiet}
		if !headOnly && len(suspects) > 0 {
			o.head, o.only, suspects = "", suspects[0], suspects[1:]
		}
		rep, more, err := r.freeze(ctx, l, anchorID, o)
		if err != nil {
			if ctx.Err() == nil {
				r.d.Log.Warn("QQ：准备回复出错", "err", err)
			}
			return
		}
		if rep == nil {
			if o.only != 0 {
				continue // 这一条已经不能带出了（别处带出、过期）：没占序号，看下一条
			}
			return
		}
		i++
		act := r.post(ctx, l, rep)
		if act == actFail {
			rejects++
			switch {
			case headOnly:
				headOnly, head = false, "" // 单独的回答也被拒：不再发它，接着判定带出的通知
			case rep.head && len(rep.notifs) > 0:
				headOnly, suspects = true, rep.notifs
			case rep.head:
				head = ""
			case len(rep.notifs) > 1:
				suspects = rep.notifs
			}
			if rejects >= ContentRejectLimit {
				return // 剩下的存着，下一次机会再判定
			}
			continue
		}
		if act != actSent {
			return
		}
		head = ""
		if headOnly {
			headOnly = false
			continue
		}
		if len(suspects) > 0 {
			continue
		}
		if !carry || !more {
			return
		}
	}
}

// quiet：现在在通知的安静时段里（马上带出、主动发送不在这时做；有人 @ 时照样带出：那是在回答他）。读不出设置时按不在。
func (r *Runtime) quiet(ctx context.Context) bool {
	st, err := r.d.Notify.Settings(ctx)
	return err == nil && st.InQuiet(r.now())
}

// heldIn 在事务里取群 group 在 now 这一刻能带出的通知：目标群是它、QQ 渠道启用着时才有。返回渠道、通知（最多 100 条）、
// 一共几条。领取（ClaimQQ）用同一个 now。
func (r *Runtime) heldIn(ctx context.Context, tx *sql.Tx, appID, group string, now time.Time) (int64, []notify.HeldQQ, int, error) {
	tgt, err := loadTarget(ctx, tx, appID)
	if err != nil {
		return 0, nil, 0, err
	}
	id, active, ok, err := notify.QQChannel(ctx, tx)
	if err != nil || !ok || !active || !tgt.routes(group) {
		return 0, nil, 0, err
	}
	held, _, err := r.d.Notify.CountHeldQQ(ctx, tx, id)
	if err != nil || held == 0 {
		return 0, nil, 0, err
	}
	items, err := r.d.Notify.HeldQQ(ctx, tx, id, 100, now)
	return id, items, held, err
}

// freeze 是被动回复的第 1 步（见文件开头和 freezeOpts）。返回 nil 表示没什么可发或锚点不能用了；more 为真表示发完这一条
// 还有存着的通知。
func (r *Runtime) freeze(ctx context.Context, l *link, anchorID int64, o freezeOpts) (*replyRow, bool, error) {
	if !r.alive(l) {
		return nil, false, nil // 重连了、进终态了、停了：这条连接上不再发
	}
	now := r.now()
	var rep *replyRow
	more := false
	err := db.Tx(ctx, r.d.DB, func(tx *sql.Tx) error {
		rep, more = nil, false
		var app, group, msg string
		var expires int64
		var maxSeq, nextSeq int
		var pushable bool
		var disabledAt sql.NullInt64
		err := tx.QueryRowContext(ctx,
			`SELECT app_id, group_id, msg_id, expires_at, max_seq, next_seq, disabled_at, pushable FROM qq_anchors WHERE id = ?`, anchorID).
			Scan(&app, &group, &msg, &expires, &maxSeq, &nextSeq, &disabledAt, &pushable)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if app != l.appID || disabledAt.Valid || expires <= now.Unix() || nextSeq > maxSeq || (o.push && !pushable) {
			return nil
		}
		var channelID int64
		var items []notify.HeldQQ
		held := 0
		if (o.carry || o.only != 0) && !(o.push && o.quiet) {
			if channelID, items, held, err = r.heldIn(ctx, tx, l.appID, group, now); err != nil {
				return err
			}
		}
		head, last := o.head, o.last || nextSeq == maxSeq
		if o.only != 0 {
			items, held, head, last = pickOne(items, o.only), 1, "", false
			if len(items) == 0 {
				return nil
			}
		}
		text, used := pack(head, items, held, last)
		if text == "" {
			return nil
		}
		purpose := "push"
		if strings.TrimSpace(head) != "" {
			purpose = "reply"
		}
		var id int64
		if err := tx.QueryRowContext(ctx,
			`INSERT INTO qq_replies (app_id, group_id, anchor_id, seq, purpose, text, status, created_at, updated_at)
			 VALUES (?, ?, ?, ?, ?, ?, 'sending', ?, ?) RETURNING id`,
			l.appID, group, anchorID, nextSeq, purpose, text, now.Unix(), now.Unix()).Scan(&id); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE qq_anchors SET next_seq = next_seq + 1 WHERE id = ?`, anchorID); err != nil {
			return err
		}
		if len(used) > 0 {
			if err := r.d.Notify.ClaimQQ(ctx, tx, channelID, id, used, now); err != nil {
				return err
			}
		}
		rep = &replyRow{id: id, anchorID: anchorID, msgID: msg, group: group, seq: nextSeq, text: text, expires: time.Unix(expires, 0),
			head: purpose == "reply", notifs: used}
		more = held > len(used)
		return nil
	})
	return rep, more, err
}

// pickOne 是 items 里编号为 id 的那一条（没有时为空）。
func pickOne(items []notify.HeldQQ, id int64) []notify.HeldQQ {
	for _, it := range items {
		if it.NotificationID == id {
			return []notify.HeldQQ{it}
		}
	}
	return nil
}

// pack 把开头的文字和能装下的通知排成一条消息（正文 MaxReplyRunes 个字符以内），返回文字和装进去的通知。held 是现在
// 一共有几条可以带出；last 为真且还有没装下的时，末尾写"另 N 条"。一条通知自己就超过预算时截短（从一条空的消息开始装时）。
func pack(head string, items []notify.HeldQQ, held int, last bool) (string, []int64) {
	const tailRoom = 16 // "另 N 条"留的位置
	budget := MaxReplyRunes - tailRoom
	var parts []string
	size := 0
	if h := strings.TrimSpace(head); h != "" {
		h = clipRunes(h, budget)
		parts, size = append(parts, h), utf8.RuneCountInString(h)
	}
	var used []int64
	for _, it := range items {
		block := it.Text
		need := utf8.RuneCountInString(block)
		if len(parts) > 0 {
			need += 2 // 空一行
		}
		if size+need > budget {
			if len(parts) > 0 {
				break
			}
			block = clipRunes(block, budget)
			need = utf8.RuneCountInString(block)
		}
		parts = append(parts, block)
		size += need
		used = append(used, it.NotificationID)
	}
	text := strings.Join(parts, "\n\n")
	if rest := held - len(used); last && rest > 0 && text != "" {
		text += fmt.Sprintf("\n另 %d 条", rest)
	}
	return text, used
}

func clipRunes(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n-1]) + "…"
}

// post 是发送的第 2、3 步：发、被动回复结果不明时同一个序号重发、凭证失效时换一个凭证再发一次，记下结果。发送不随运行时
// 退出取消（qqbot 的客户端有自己的超时），免得"发出去了却没记下"；连接不再是当前的（重连、终态、Stop）时请求不出门。返回
// 记下的结果（有一次结果不明之后没有明确成功的是 actReview；运行时要退出、停在发出中的是 actRetry）。
func (r *Runtime) post(ctx context.Context, l *link, rep *replyRow) action {
	keep := context.WithoutCancel(ctx)
	gate := r.gated(keep, l)
	renewed, retries := false, 0
	notSent := func() action {
		act := actNotSent
		if rep.uncertain {
			act = actReview
		}
		r.finish(keep, l, rep, act, nil, "")
		return act
	}
	for {
		if _, err := r.d.DB.ExecContext(keep, `UPDATE qq_replies SET attempts = attempts + 1, updated_at = ? WHERE id = ?`, r.now().Unix(), rep.id); err != nil {
			r.d.Log.Warn("QQ：记发送次数出错，不发", "err", err)
			return notSent() // 记不下来就不发：放回去（记结果也失败时停在 sending，过 stuckAfter 再处理）
		}
		m := qqbot.Message{Content: rep.text}
		if !rep.active {
			m.ReplyTo, m.Seq = rep.msgID, rep.seq
		}
		sent, err := l.client.SendGroup(gate, rep.group, m)
		if errors.Is(err, errStaleLink) {
			return notSent()
		}
		act, ae := classify(err, rep.active)
		if act == actTerminal && !renewed && tokenRejected(ae) {
			renewed = true
			continue
		}
		if act == actRetry {
			rep.uncertain = true
			if !rep.active && retries < len(r.d.RetryWaits) && ctx.Err() == nil && r.now().Add(r.d.RetryWaits[retries]).Before(rep.expires) {
				wait := r.d.RetryWaits[retries]
				retries++
				if !sleep(ctx, wait) {
					return actRetry // 运行时要退出：停在 sending，下次启动接着处理
				}
				continue
			}
			act = actReview
		}
		receipt := ""
		if sent != nil {
			receipt = sent.ID
		}
		r.finish(keep, l, rep, act, ae, receipt)
		if rep.uncertain && act != actSent {
			return actReview
		}
		return act
	}
}

func sleep(ctx context.Context, d time.Duration) bool {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	}
}

// finish 是发送的第 3 步：在一个事务里记消息的结果和它占着的通知。
func (r *Runtime) finish(ctx context.Context, l *link, rep *replyRow, act action, ae *qqbot.APIError, receipt string) {
	now := r.now()
	var code, httpStatus int64
	if ae != nil {
		code, httpStatus = ae.Code, int64(ae.HTTPStatus)
	}
	reason := reasonOf(act, ae)
	status := map[action]string{actSent: "sent", actReview: "unknown"}[act]
	if status == "" {
		status = "rejected"
	}
	if rep.uncertain && act != actSent && act != actReview {
		status = "unknown"
		reason = "QQ 消息的结果待核（之前一次结果不明，之后" + reason + "）"
	}
	backoff := time.Duration(0) // 主动消息：这次之后主动发送退避多久（0 = 不退避）
	if rep.active && !rep.recovered {
		backoff = r.activeBackoffFor(act)
	}
	err := db.Tx(ctx, r.d.DB, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx,
			`UPDATE qq_replies SET status = ?, receipt = ?, code = ?, http_status = ?, updated_at = ? WHERE id = ? AND status = 'sending'`,
			status, sql.NullString{String: receipt, Valid: receipt != ""}, sql.NullInt64{Int64: code, Valid: code != 0},
			sql.NullInt64{Int64: httpStatus, Valid: httpStatus != 0}, now.Unix(), rep.id); err != nil {
			return err
		}
		if rep.active {
			return r.finishActive(ctx, tx, l, rep, act, code, reason, backoff, now)
		}
		disp := dispRelease
		switch act {
		case actSent:
			disp = dispDelivered
		case actReview:
			disp = dispReview
		case actStop:
			disp = dispFail
		case actFail:
			var err error
			if disp, err = contentDisp(ctx, tx, rep); err != nil {
				return err
			}
		case actAnchorDead:
			if rep.anchorID != 0 {
				if _, err := tx.ExecContext(ctx, `UPDATE qq_anchors SET disabled_at = ?, disabled_code = ? WHERE id = ?`,
					now.Unix(), sql.NullInt64{Int64: code, Valid: code != 0}, rep.anchorID); err != nil {
					return err
				}
			}
		case actTargetDown:
			if err := r.setTargetProblem(ctx, tx, l.appID, rep.group, "机器人不在目标群或被禁言", code); err != nil {
				return err
			}
		}
		if rep.uncertain && disp != dispDelivered {
			disp = dispReview
		}
		return r.dispose(ctx, tx, l.appID, rep, disp, reason, code)
	})
	if err != nil {
		r.d.Log.Warn("QQ：记发送结果出错", "err", err)
	}
	switch act {
	case actSent:
		if rep.active {
			r.mu.Lock()
			r.activeFaults = 0
			r.mu.Unlock()
		}
	case actTerminal:
		r.terminate(l, reason, code)
	case actActiveRefused:
		r.requestGrant(grantRefused, "") // 时机 5：主动发送被拒之后查一次授权
		r.d.Log.Info("QQ：主动消息被拒", "code", code)
	case actStop:
		r.mu.Lock()
		r.lastErr = lastError{Code: code, Reason: reason, At: now}
		r.mu.Unlock()
		r.d.Log.Warn("QQ：发送被拒，错误码不在处置表里", "code", code, "http", httpStatus, "active", rep.active)
	case actNotSent:
		r.d.Log.Info("QQ：消息没有发出，放回去", "active", rep.active)
	default:
		r.d.Log.Info("QQ：消息没有发成", "action", int(act), "code", code, "http", httpStatus, "active", rep.active)
	}
}

// finishActive 是主动消息的结果：结果不明的记待核（可能已经发出去了）；内容被拒的按 contentDisp（只带一条的记失败，几条的
// 放回去拆开判定）；别的一律放回去存着（留给被动带出，不记失败）。主动发送的状态跟着改：成功 ok；没有权限受限；不认识的码
// 受限并留下码（进 Problems）；超频等 ActiveBackoff；结果不明、限频按连续的次数指数退避（activeBackoffFor）；内容被拒不算故障；
// 目标群不可用时之后不做主动尝试。
func (r *Runtime) finishActive(ctx context.Context, tx *sql.Tx, l *link, rep *replyRow, act action, code int64, reason string,
	backoff time.Duration, now time.Time) error {
	switch act {
	case actSent:
		if _, err := r.d.Notify.DeliveredQQ(ctx, tx, rep.id); err != nil {
			return err
		}
		if err := r.setActive(ctx, tx, l.appID, ActiveOK, 0, now, 0); err != nil {
			return err
		}
		return targetWorks(ctx, tx, l.appID, rep.group)
	case actNotSent, actTerminal:
	case actTargetDown:
		if err := r.setTargetProblem(ctx, tx, l.appID, rep.group, "机器人不在目标群或被禁言", code); err != nil {
			return err
		}
	case actActiveRefused, actStop, actAnchorDead:
		if err := r.setActive(ctx, tx, l.appID, ActiveRestricted, code, now, 0); err != nil {
			return err
		}
	default: // actReview、actActiveBackoff、actRetryLater、actFail
		if backoff > 0 {
			if err := r.setActive(ctx, tx, l.appID, ActiveBackoffing, code, now, backoff); err != nil {
				return err
			}
		}
	}
	disp := dispRelease
	switch act {
	case actReview:
		disp = dispReview
	case actFail:
		var err error
		if disp, err = contentDisp(ctx, tx, rep); err != nil {
			return err
		}
	}
	return r.dispose(ctx, tx, l.appID, rep, disp, reason, code)
}

// 消息占着的通知的去处。
type disposition int

const (
	dispRelease   disposition = iota // 放回去存着（目标群换了时记过期）
	dispDelivered                    // 已送达
	dispReview                       // 结果待核
	dispFail                         // 失败，不再自动带出
)

// dispose 在事务里把消息占着的通知按 disp 记下。
func (r *Runtime) dispose(ctx context.Context, tx *sql.Tx, appID string, rep *replyRow, disp disposition, reason string, code int64) error {
	switch disp {
	case dispDelivered:
		if _, err := r.d.Notify.DeliveredQQ(ctx, tx, rep.id); err != nil {
			return err
		}
		return targetWorks(ctx, tx, appID, rep.group)
	case dispReview:
		return r.d.Notify.ReviewQQ(ctx, tx, rep.id, reason, code)
	case dispFail:
		return r.d.Notify.FailQQ(ctx, tx, rep.id, reason, code)
	}
	return r.release(ctx, tx, appID, rep, reason, code)
}

// contentDisp 是内容被拒时通知的去处：只带了一条通知、没有指令的回答的，就是它不合规：记失败、不再发；带了几条的、带着
// 回答的放回去（没有被证明有问题），由调用方拆开逐条判定。
func contentDisp(ctx context.Context, tx *sql.Tx, rep *replyRow) (disposition, error) {
	if rep.head {
		return dispRelease, nil
	}
	var n int
	if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM notify_deliveries WHERE qq_reply_id = ? AND status = 'held' AND needs_review = 0`,
		rep.id).Scan(&n); err != nil {
		return 0, err
	}
	if n == 1 {
		return dispFail, nil
	}
	return dispRelease, nil
}

// release 把消息占着的通知放回去存着；它发往的群已经不是目标群了（换了目标群：旧积压不转到新的群）时记过期。
func (r *Runtime) release(ctx context.Context, tx *sql.Tx, appID string, rep *replyRow, reason string, code int64) error {
	tgt, err := loadTarget(ctx, tx, appID)
	if err != nil {
		return err
	}
	if tgt != nil && tgt.group != rep.group {
		return r.d.Notify.ExpireClaimedQQ(ctx, tx, rep.id, reason, code)
	}
	return r.d.Notify.ReleaseQQ(ctx, tx, rep.id, reason, code)
}

// pushLoop 在有新通知（Wake）时、每分钟看一次：有可用的回复锚点就把存着的通知马上作为对它的被动回复发出；没有锚点、
// 设置里打开了主动发送又没被判受限时，试主动发送。
func (r *Runtime) pushLoop(ctx context.Context) {
	t := time.NewTicker(pushEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-r.wake:
		case <-t.C:
		}
		r.safe("马上带出", func() { r.push(ctx) })
	}
}

// push：被动优先（不占主动的额度）——用最近一个可用的回复锚点（目标群里、来自已绑定且账号可用的人、没过期、序号还有余量）
// 把存着的通知发出去；没有可用的锚点时才试主动（activeSend）。安静时段里都不做。
func (r *Runtime) push(ctx context.Context) {
	if !r.pushMu.TryLock() {
		return
	}
	defer r.pushMu.Unlock()
	l := r.current()
	if l == nil {
		return
	}
	r.sweepStuck(ctx, l)
	r.maybeRecheck(ctx, l) // 时机 6：兜底的定期复查
	id, left, err := r.usableAnchor(ctx, l.appID)
	if err != nil {
		return
	}
	if id != 0 {
		r.deliver(ctx, l, id, "", true, left)
		return
	}
	r.activeSend(ctx, l)
}

// usableAnchor 是最近一个可以拿来马上带出的锚点和它还剩几个序号；没有时编号为 0。
func (r *Runtime) usableAnchor(ctx context.Context, appID string) (int64, int, error) {
	var id int64
	var left int
	err := r.d.DB.QueryRowContext(ctx,
		`SELECT a.id, a.max_seq - a.next_seq + 1 FROM qq_anchors a JOIN qq_target t ON t.app_id = a.app_id AND t.group_id = a.group_id
		 WHERE a.app_id = ? AND a.pushable = 1 AND a.disabled_at IS NULL AND a.expires_at > ? AND a.next_seq <= a.max_seq
		   AND t.state IN ('confirmed', 'unavailable')
		 ORDER BY a.base_at DESC, a.id DESC LIMIT 1`, appID, r.now().Unix()).Scan(&id, &left)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, 0, nil
	}
	return id, left, err
}

// goRecover 在后台处理上次进程退出时还停在发出中的消息（只在进程启动时）：被动回复的锚点还能用的，用同一个序号重发同一段
// 文字；不能用的、主动消息（可能已经发出去了）记结果待核。
func (r *Runtime) goRecover(appID string) {
	r.loops.Add(1)
	go func() {
		defer r.loops.Done()
		r.safe("处理上次没记下结果的消息", func() { r.recoverSending(r.ctx, appID, time.Time{}) })
	}()
}

// sweepStuck 每 sweepEvery 处理一遍这次运行里停在发出中超过 stuckAfter 的消息（记发送次数和记结果都失败了、处理时 panic），
// 规则同进程启动时：不处理的话它占着的通知哪里都看不见（不带出、不过期、不算待核），直到重启。
func (r *Runtime) sweepStuck(ctx context.Context, l *link) {
	now := r.now()
	r.mu.Lock()
	due := now.Sub(r.lastSweep) >= sweepEvery
	if due {
		r.lastSweep = now
	}
	r.mu.Unlock()
	if due {
		r.recoverSending(ctx, l.appID, now.Add(-stuckAfter))
	}
}

// recoverSending 处理 appID 停在发出中的消息：before 不为零时只处理 updated_at 早于它的。一次只有一个在做（启动时和定期的
// 不会同时处理同一条）。
func (r *Runtime) recoverSending(ctx context.Context, appID string, before time.Time) {
	r.recoverMu.Lock()
	defer r.recoverMu.Unlock()
	cutoff := int64(1<<62 - 1)
	if !before.IsZero() {
		cutoff = before.Unix()
	}
	rows, err := r.d.DB.QueryContext(ctx,
		`SELECT p.id, COALESCE(p.anchor_id, 0), COALESCE(a.msg_id, ''), p.group_id, p.seq, p.text, COALESCE(a.expires_at, 0), p.purpose
		 FROM qq_replies p LEFT JOIN qq_anchors a ON a.id = p.anchor_id
		 WHERE p.status = 'sending' AND p.app_id = ? AND p.updated_at < ? ORDER BY p.id`, appID, cutoff)
	if err != nil {
		return
	}
	var list []replyRow
	for rows.Next() {
		var x replyRow
		var exp int64
		var purpose string
		if err := rows.Scan(&x.id, &x.anchorID, &x.msgID, &x.group, &x.seq, &x.text, &exp, &purpose); err != nil {
			rows.Close()
			return
		}
		x.expires, x.active, x.recovered, x.head = time.Unix(exp, 0), x.anchorID == 0, true, purpose == "reply"
		list = append(list, x)
	}
	rows.Close()
	if len(list) > 0 && !before.IsZero() {
		r.d.Log.Warn("QQ：有消息停在发出中，按结果不明处理", "count", len(list))
	}
	for i := range list {
		rep := &list[i]
		l := r.waitLink(ctx, appID)
		if l == nil || rep.active || !r.now().Before(rep.expires) {
			r.finish(context.WithoutCancel(ctx), &link{appID: appID}, rep, actReview, nil, "")
			continue
		}
		r.post(ctx, l, rep)
	}
}

// waitLink 等当前连接是 appID 的（启动时 Reload 还没走完的那一小会儿）；没有就返回 nil。
func (r *Runtime) waitLink(ctx context.Context, appID string) *link {
	for range 50 {
		if l := r.current(); l != nil && l.appID == appID {
			return l
		}
		if !sleep(ctx, 20*time.Millisecond) {
			return nil
		}
	}
	return nil
}
