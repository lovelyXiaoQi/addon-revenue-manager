package works

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"arris/internal/db"
	"arris/internal/netease"
)

// 后台（cmd/arris 的 worksLoop 在启动时、被叫醒时、每隔一阵调 Run）：一个一个做排着的操作（pending）。第一次调用时先把上次
// 退出时停在 writing 的记成结果不明。一个操作：读列表（走账号的队列）→ 按读到的状态再判断 → pending → writing（比较并交换，
// 在发之前落库）→ 发一次 → 按结果收尾；网易接受的再读一次列表，确认生效了才算 done。

// Run 做排着的操作，返回做了几个。同一时间只跑一轮。
func (s *Store) Run(ctx context.Context) (int, error) {
	s.running.Lock()
	defer s.running.Unlock()
	if err := s.recoverWriting(ctx); err != nil {
		return 0, err
	}
	if err := s.expirePending(ctx); err != nil {
		return 0, err
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM work_operations WHERE state = 'pending' ORDER BY id`)
	if err != nil {
		return 0, err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return 0, err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}
	n := 0
	for _, id := range ids {
		if ctx.Err() != nil {
			break
		}
		s.runOne(ctx, id)
		n++
	}
	// 作品操作写完之后安排好的读审核反馈（b106）：到点了的读一读。
	s.readDueReviews(ctx)
	return n, nil
}

// expirePending 把排着超过 StaleAfter 还没开始发的收掉（stale_pending，见 expire）。每一轮开头做（启动后的第一轮就是"启动时
// 先清一遍"），runOne 开始做每一件之前再看一次（前面的几件可能等了很久）。
func (s *Store) expirePending(ctx context.Context) error {
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM work_operations WHERE state = 'pending' AND updated_at <= ? ORDER BY id`,
		s.now()-int64(StaleAfter/time.Second))
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, id := range ids {
		o, err := loadOp(ctx, s.DB, id)
		if err != nil {
			return err
		}
		if err := s.expire(ctx, o); err != nil {
			return err
		}
	}
	return nil
}

// stale：排着的这件已经过期了。
func (s *Store) stale(o *opRow) bool {
	return o.state == StatePending && s.now()-o.updatedAt >= int64(StaleAfter/time.Second)
}

// expire 收掉一件过期的排着的操作（没发）：第一次发起的记成 failed（要人重新发起），确认排队之后再发的回到等确认排队。
func (s *Store) expire(ctx context.Context, o *opRow) error {
	to, reason := StateFailed, fmt.Sprintf("排了超过 %d 分钟还没开始发（没发）：网易那边可能已经变了，要做就重新发起", int(StaleAfter/time.Minute))
	if o.checkApply && o.attempts > 0 {
		to, reason = StateQueueConfirm, fmt.Sprintf("确认排队之后排了超过 %d 分钟还没开始发（没发）：回到等确认排队", int(StaleAfter/time.Minute))
	}
	s.logOp("作品操作排着过期了", o.id, "kind", o.kind)
	return s.settle(ctx, o.id, StatePending, to, "stale_pending", reason, nil, after{})
}

// recoverWriting：上次退出时停在 writing 的（请求可能已经发出去了）记成结果不明。只在这个进程第一次跑时做。
func (s *Store) recoverWriting(ctx context.Context) error {
	s.mu.Lock()
	done := s.recovered
	s.recovered = true
	s.mu.Unlock()
	if done {
		return nil
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT id FROM work_operations WHERE state = 'writing'`)
	if err != nil {
		return err
	}
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return err
		}
		ids = append(ids, id)
	}
	rows.Close()
	for _, id := range ids {
		if err := s.settle(ctx, id, StateWriting, StateUnknown, "interrupted", "服务在发的时候停了：不知道网易收到没有，先核对", nil,
			after{}); err != nil {
			return err
		}
		// 可能已经写成了：提审、撤回、自测这几种照样过一会儿读一次审核反馈（b117）。
		if o, err := loadOp(ctx, s.DB, id); err == nil {
			s.scheduleReview(ctx, o)
		}
	}
	return rows.Err()
}

// after 是收尾时另外记下的。
type after struct {
	queueLength        *int64
	status, reviewTime string
	// 挂到主包（r12）：list_before 里不见了的——写之前在作品列表里的（missing）、不在的残留（residue）；主包或原有副包变了的
	// （changed）。写完那一次三样都记（空的记成空数组）；别的收尾不改。
	missing []SlaveEntry
	residue []SlaveEntry
	changed []RelatedChange
	verify  bool // 这一次读过（三样都记）
	// appoint：预约 / 取消预约读到的 appoint_online_time（r15 F3）；空的不改。
	appoint string
	// price：改价写完读到的定价（b102）；nil 不改。
	price *PriceSet
}

// settle 把一次停在 from 的操作收成 to：记下网易的回复（res，没发时 nil）、代号和说明，审计 works.operation_result。状态已经
// 不是 from（被别人改了）时什么都不做。
func (s *Store) settle(ctx context.Context, id int64, from, to, code, reason string, res *netease.WriteResult, x after) error {
	wctx := context.WithoutCancel(ctx)
	return db.Tx(wctx, s.DB, func(tx *sql.Tx) error {
		var kind string
		var attempts int
		var realStatus sql.NullInt64
		var confirmName, priceNew, priceBefore sql.NullString
		err := tx.QueryRowContext(wctx, `SELECT kind, attempts, real_status_before, confirm_name, price_new, price_before FROM work_operations
			WHERE id = ? AND state = ?`, id, from).Scan(&kind, &attempts, &realStatus, &confirmName, &priceNew, &priceBefore)
		if err == sql.ErrNoRows {
			return nil
		}
		if err != nil {
			return err
		}
		now := s.now()
		var httpStatus any
		var status, msg, errs, reply string
		if res != nil {
			if res.HTTPStatus != 0 {
				httpStatus = res.HTTPStatus
			}
			status, msg, reply = res.Status, res.Msg, truncUTF8(string(res.Body), maxReplyBytes)
			if len(res.Errors) > 0 && json.Valid(res.Errors) {
				errs = string(res.Errors)
			}
		}
		final := to == StateDone || to == StateRejected || to == StateFailed || to == StateNotDone
		var finished any
		if final {
			finished = now
		}
		if _, err := tx.ExecContext(wctx, `UPDATE work_operations SET state = ?, error_code = NULLIF(?, ''), reason = NULLIF(?, ''),
			http_status = COALESCE(?, http_status), netease_status = COALESCE(NULLIF(?, ''), netease_status),
			netease_msg = COALESCE(NULLIF(?, ''), netease_msg), netease_errors = COALESCE(NULLIF(?, ''), netease_errors),
			reply = COALESCE(NULLIF(?, ''), reply), queue_length = COALESCE(?, queue_length),
			status_after = COALESCE(NULLIF(?, ''), status_after), review_time_after = COALESCE(NULLIF(?, ''), review_time_after),
			missing = COALESCE(?, missing), residue_dropped = COALESCE(?, residue_dropped), related_changed = COALESCE(?, related_changed),
			appoint_after = COALESCE(NULLIF(?, ''), appoint_after), price_after = COALESCE(?, price_after),
			finished_at = COALESCE(?, finished_at), updated_at = ? WHERE id = ? AND state = ?`,
			to, code, reason, httpStatus, status, msg, errs, reply, x.queueLength, x.status, x.reviewTime, x.json(x.missing), x.json(x.residue),
			x.json(x.changed), x.appoint, priceText(x.price), finished, now, id, from); err != nil {
			return err
		}
		detail := map[string]any{"kind": kind, "from": from, "to": to, "attempts": attempts}
		if kind == KindDelete {
			// 删除另带作品名的字数与写之前的 item_real_status（不带回复原文）。
			detail["confirm_name_runes"] = len([]rune(confirmName.String))
			if realStatus.Valid {
				detail["item_real_status"] = realStatus.Int64
			}
		}
		if kind == KindChangePrice {
			// 改价另带改价前后的钻石数、档位（不带回复原文）。
			priceAudit(detail, "price_new", priceOf(priceNew))
			priceAudit(detail, "price_before", priceOf(priceBefore))
			priceAudit(detail, "price_after", x.price)
		}
		if code != "" {
			detail["error_code"] = code
		}
		if httpStatus != nil {
			detail["http_status"] = httpStatus
		}
		if status != "" {
			detail["netease_status"] = status
		}
		if x.queueLength != nil {
			detail["queue_length"] = *x.queueLength
		}
		if len(x.missing) > 0 {
			auditMissing(detail, x.missing)
		}
		if len(x.residue) > 0 {
			detail["residue_dropped"] = len(x.residue)
		}
		if len(x.changed) > 0 {
			detail["related_changed"] = len(x.changed)
		}
		return s.audit(wctx, tx, ActionResult, id, detail)
	})
}

func (s *Store) logOp(msg string, id int64, args ...any) {
	s.logger().Warn(msg, append([]any{"operation", id}, args...)...)
}

// json 是库里 missing、residue_dropped、related_changed 列的写法：这一次读过的照记（空的记成 []），没读过的 NULL（不改）。
func (x after) json(v any) any {
	if !x.verify {
		return nil
	}
	return jsonText(v)
}

// runOne 做一次排着的操作。
func (s *Store) runOne(ctx context.Context, id int64) {
	o, err := loadOp(ctx, s.DB, id)
	if err != nil || o.state != StatePending {
		return
	}
	if s.stale(o) {
		_ = s.expire(ctx, o)
		return
	}
	if kinds[o.kind].update {
		s.runAttach(ctx, o)
		return
	}
	if kinds[o.kind].lifecycle {
		s.runLifecycle(ctx, o)
		return
	}
	// confirm：确认排队之后的再发（第一次已经发过、网易要求排队确认）。准备步骤不过时回到等确认排队（人可以再确认、核对或定
	// 结论），第一次发起的记成 failed。
	confirm := o.checkApply && o.attempts > 0
	stop := func(code, reason string) {
		to := StateFailed
		if confirm {
			to = StateQueueConfirm
		}
		s.logOp("作品操作没有发", o.id, "code", code)
		_ = s.settle(ctx, o.id, StatePending, to, code, reason, nil, after{})
	}
	if s.Writer == nil {
		stop("sender_unavailable", "服务没有接上网易（没发）")
		return
	}
	status, reviewTime, found, complete, err := s.readItem(ctx, o.accountID, o.platform, o.itemID)
	if err != nil {
		if ctx.Err() != nil {
			return // 服务退出：留在 pending，下次接着做
		}
		stop("list_failed", "读作品列表失败（没发）："+err.Error())
		return
	}
	defer s.changed()
	switch {
	case !found && !complete:
		stop("list_incomplete", "作品列表不完整，没看到这件作品（没发）：再发起一次")
		return
	case !found:
		stop("listing_missing", "网易的作品列表里没有这件作品（没发）")
		return
	}
	spec := kinds[o.kind]
	if confirm {
		if status != nullText(o.statusBefore) || reviewTime != "" && reviewTime != nullText(o.reviewBefore) {
			first := map[bool]string{true: "第一次自测申请", false: "第一次提审"}[o.kind == KindSelfTest]
			_ = s.settle(ctx, o.id, StatePending, StateUnknown, "changed_before_confirm",
				"确认排队之前作品的状态或 apply_review_time 变了（"+first+"可能已经生效）：没有再发，先核对", nil,
				after{status: status, reviewTime: reviewTime})
			return
		}
	} else if !slices.Contains(spec.allowed, status) {
		stop("status_not_allowed", fmt.Sprintf("网易上此刻是「%s」：%s只在「%s」时能做（没发）", statusLabel(status), spec.label, labels(spec.allowed)))
		return
	}
	body := requestBody(o.kind, nullText(o.note), o.checkApply, o.passCheck.Valid && o.passCheck.Int64 == 1)
	wctx := context.WithoutCancel(ctx)
	var blocked []Blocker
	marked := false
	err = db.Tx(wctx, s.DB, func(tx *sql.Tx) error {
		l, err := loadListing(wctx, tx, o.listingID)
		if err != nil {
			return err
		}
		if blocked, err = s.blockers(wctx, tx, l, o.kind, o.id); err != nil || len(blocked) > 0 {
			return err
		}
		now := s.now()
		res, err := tx.ExecContext(wctx, `UPDATE work_operations SET state = 'writing', attempts = attempts + 1, request = ?, written_at = ?,
			status_before = CASE WHEN attempts = 0 THEN ? ELSE status_before END,
			review_time_before = CASE WHEN attempts = 0 THEN NULLIF(?, '') ELSE review_time_before END, updated_at = ?
			WHERE id = ? AND state = 'pending'`, string(body), now, status, reviewTime, now, o.id)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		marked = n == 1
		return nil
	})
	if err != nil {
		s.logOp("作品操作落库失败（没发）", o.id, "error", err.Error())
		return
	}
	if len(blocked) > 0 {
		parts := make([]string, 0, len(blocked))
		for _, b := range blocked {
			parts = append(parts, b.Detail)
		}
		stop(blocked[0].Code, strings.Join(parts, "；")+"（没发）")
		return
	}
	if !marked {
		return
	}
	if o, err = loadOp(wctx, s.DB, o.id); err != nil {
		return
	}
	cctx, cancel := context.WithTimeout(wctx, netease.WriteTimeout)
	res, err := s.Writer.OperateWork(cctx, o.accountID, o.itemID, netOp(o.kind), body)
	cancel()
	if err != nil {
		_ = s.settle(wctx, o.id, StateWriting, StateFailed, "netease_unavailable", "没发出去："+err.Error(), nil, after{})
		return
	}
	// 写到了网易（done、结果不明）才过一会儿读一次审核反馈（b106）；要排队确认、被拒、没发出去的什么都没写成，不排（b117）。
	switch res.Outcome {
	case netease.WriteOK:
		if s.writeOK(wctx, o, res) {
			s.scheduleReview(wctx, o)
		}
	case netease.WriteRejected:
		_ = s.settle(wctx, o.id, StateWriting, StateRejected, "netease_rejected", "网易拒绝了（作品没被改动）", res, after{})
	case netease.WriteNotLoggedIn:
		_ = s.settle(wctx, o.id, StateWriting, StateFailed, "netease_no_login", "网易说没登录（没处理）：重新登录网易账号之后再发起", res, after{})
	case netease.WriteNotSent:
		_ = s.settle(wctx, o.id, StateWriting, StateFailed, "netease_unavailable", res.Reason, res, after{})
	default:
		s.logOp("作品操作的结果不明", o.id, "reason", res.Reason)
		_ = s.settle(wctx, o.id, StateWriting, StateUnknown, "write_unknown", "不知道网易生效没有（"+res.Reason+"）：没有自动重发，先核对", res, after{})
		s.scheduleReview(wctx, o) // 结果不明也可能已经写成
	}
}

// writeOK 收尾网易回 ok 的写：提审要排队确认的停在等确认排队（确认排队之后还要的按结果不明）；别的再读一次列表，确认生效了
// 才算 done，没看到变化（或读不了）按结果不明。返回这一次是不是写到了网易（要排队确认的什么都没写成：假）。
func (s *Store) writeOK(ctx context.Context, o *opRow, res *netease.WriteResult) bool {
	var d struct {
		NeedCheckApply json.RawMessage `json:"need_check_apply"`
		QueueLength    json.RawMessage `json:"queue_length"`
	}
	_ = json.Unmarshal(res.Data, &d)
	if need := strings.TrimSpace(string(d.NeedCheckApply)); (need == "true" || need == "1") && kinds[o.kind].queue {
		if o.checkApply {
			_ = s.settle(ctx, o.id, StateWriting, StateUnknown, "queue_again", "确认排队再发之后网易还要求确认排队：不知道生效没有，先核对", res, after{})
			return true
		}
		var queue *int64
		if n, err := strconv.ParseInt(strings.Trim(strings.TrimSpace(string(d.QueueLength)), `"`), 10, 64); err == nil {
			queue = &n
		}
		text := "网易要求确认排队"
		if queue != nil {
			text += fmt.Sprintf("（排队长度 %d）", *queue)
		}
		_ = s.settle(ctx, o.id, StateWriting, StateQueueConfirm, "need_check_apply", text+"：确认排队之后平台再发一次", res,
			after{queueLength: queue})
		return false
	}
	status, reviewTime, found, _, err := s.readItem(ctx, o.accountID, o.platform, o.itemID)
	if err != nil {
		_ = s.settle(ctx, o.id, StateWriting, StateUnknown, "not_reflected", "网易回了 ok，读作品列表核对失败（"+err.Error()+"）：先核对", res, after{})
		return true
	}
	outcome, why := effect(o.kind, nullText(o.statusBefore), nullText(o.reviewBefore), status, reviewTime, found)
	x := after{status: status, reviewTime: reviewTime}
	if outcome == OutcomeEffective {
		_ = s.settle(ctx, o.id, StateWriting, StateDone, "", why, res, x)
		return true
	}
	_ = s.settle(ctx, o.id, StateWriting, StateUnknown, "not_reflected", "网易回了 ok，但作品列表里还没看到变化（"+why+"）：先核对", res, x)
	return true
}

// truncUTF8 把 s 截到最多 n 个字节，不切在一个字的中间。
func truncUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
