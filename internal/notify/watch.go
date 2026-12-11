package notify

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strconv"
	"strings"
	"time"

	"arris/internal/accounts"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
	"arris/internal/netease"
	"arris/internal/pending"
)

// refreshFailuresToReport：一个账号的作品列表连续刷新失败这么多次才算"一直刷新失败"。失败后定时任务按 10、20、40 分钟
// 加倍地重试，3 次大约是半小时到一小时。
const refreshFailuresToReport = 3

// Evaluate 对照一次当前的数据：哪些要通知的事现在存在（与 notify_conditions 里记着的比，新出现的记下、解决了的标出、
// 一直在的只更新），作品列表有什么变化（与 notify_listings 比），外面报来的事（账号管理器的事件、空回复）；然后按
// 合并和间隔的规则把可以发的发出去（写进 notifications、按渠道建好送达记录），叫发送的 goroutine 去发。
//
// 后台每 WatchEvery 调一次，外面报来事时马上调一次；测试里直接调。读数据在事务外，改状态、发通知在一个事务里：
// 服务在中途退出，要么都记下了、要么都没记（下次重新对照），不会发了通知却没记、或者记了没发。
// 某一类数据读不出来（比如账本里有坏数据）时只跳过那几种，别的照常；跳过的那几种的状态不动（不会被当成"解决了"）。
func (s *Service) Evaluate(ctx context.Context) error {
	s.evalMu.Lock()
	defer s.evalMu.Unlock()
	in := s.takeInputs()
	if in.dropped > 0 {
		s.log().Warn("通知：报来的空回复太多，丢掉了一些", "dropped", in.dropped)
	}
	w, err := s.observe(ctx, s.now(), in)
	if err != nil {
		s.putBack(in)
		return err
	}
	created := 0
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		w.reasons = false // 事务重试时从头算
		created, err = s.apply(ctx, tx, w, in)
		return err
	})
	if err != nil {
		s.putBack(in)
		return err
	}
	if created > 0 {
		s.wakeDispatcher()
	}
	if w.reasons {
		s.kickInbox() // 有被驳回、系统下架的作品等着取原因
	}
	return nil
}

// world 是一轮对照读到的数据。
type world struct {
	now        int64
	today      bjtime.Day
	accounts   map[int64]accounts.Account
	inactive   map[int64]bool
	components []catalog.Component
	listings   map[int64]listingRef
	states     map[int64]flow.State         // nil = 没读出来
	sold       map[int64]bool               // 看上去从未上架、库里却有过订单的（照常在拉）
	streaks    map[int64]flow.RefreshStreak // nil = 没读出来
	mail       map[int64]mailAccount        // 各账号看站内消息的进度；nil = 没读出来
	obs        []observation
	evaluated  map[string]bool // 这一轮对照过的种类（读不出数据的种类不在里面）
	reasons    bool            // 这一轮记下了等着取原因的"审核未通过""系统下架"
	qq         *QQHealth       // QQ 机器人此刻的问题；nil = 没有 QQHealth
}

type listingRef struct {
	component *catalog.Component
	listing   catalog.Listing
}

// observation 是这一轮看到的一件状态型的事。
type observation struct {
	key       string
	kind      string
	item      Item
	confirmed bool // 有事件确认，马上可以发
}

func condKey(kind string, id int64) string { return kind + ":" + strconv.FormatInt(id, 10) }

// subjectID 是 condKey 里的对象编号；不是"种类:编号"的键（站内消息、新闻）返回 0。
func subjectID(key string) int64 {
	id, err := strconv.ParseInt(key[strings.LastIndexByte(key, ':')+1:], 10, 64)
	if err != nil {
		return 0
	}
	return id
}

func (w *world) add(kind string, id int64, it Item, confirmed bool) {
	w.obs = append(w.obs, observation{key: condKey(kind, id), kind: kind, item: it, confirmed: confirmed})
}

func (w *world) done(kinds ...string) {
	for _, k := range kinds {
		w.evaluated[k] = true
	}
}

func (w *world) label(accountID int64) string { return w.accounts[accountID].Label }

// listingItem 是关于组件 c 在平台 l 上的一件事的"关于谁"部分。
func (w *world) listingItem(c *catalog.Component, l catalog.Listing) Item {
	return Item{ComponentID: c.ID, ComponentName: c.Name, ItemID: l.ItemID, Platform: l.Platform, AccountID: c.AccountID,
		AccountLabel: w.label(c.AccountID)}
}

// observe 读出这一轮要对照的数据，找出现在存在的状态型的事。网易账号、组件读不出来时整轮作罢；别的读不出来时只跳过那几种。
func (s *Service) observe(ctx context.Context, now time.Time, in inputs) (*world, error) {
	f := s.Finder
	list, err := f.Netease.List(ctx)
	if err != nil {
		return nil, err
	}
	components, err := f.Catalog.ListComponents(ctx)
	if err != nil {
		return nil, err
	}
	w := &world{now: now.Unix(), today: bjtime.Of(now), accounts: map[int64]accounts.Account{}, inactive: pending.Inactive(list),
		components: components, listings: map[int64]listingRef{}, evaluated: map[string]bool{}}
	for _, a := range list {
		w.accounts[a.ID] = a
	}
	for i := range components {
		c := &components[i]
		for _, l := range c.Platforms {
			w.listings[l.ID] = listingRef{component: c, listing: l}
		}
	}
	skip := func(part string, err error) {
		if ctx.Err() == nil {
			s.logs.error(s.log(), "observe:"+part, "通知：读取"+part+"出错，这一类先不对照", err)
		}
	}

	// 网易账号：判断同总览的待处理事项；登录失效的再按有没有保存密码分成两种（有密码的就是自动重新登录没成功）。
	for _, a := range pending.AccountsIn(list) {
		kind := KindAccountError
		if a.Kind == pending.KindAccountExpired {
			kind = KindAccountExpired
			if a.HasPassword {
				kind = KindAccountReloginFailed
			}
		}
		it := Item{AccountID: a.ID, AccountLabel: a.Label, Reason: a.LastError, HasPassword: a.HasPassword}
		if a.LastErrorAt != nil {
			it.Since = *a.LastErrorAt
		}
		w.add(kind, a.ID, it, in.confirmed[a.ID] && specs[kind].eventConfirms)
	}
	w.done(KindAccountExpired, KindAccountReloginFailed, KindAccountError)

	// 从网易作品列表里消失的作品（停用的账号不看：不再刷新它的作品列表）。
	for i := range components {
		c := &components[i]
		if w.inactive[c.AccountID] {
			continue
		}
		for _, l := range c.Platforms {
			if l.MissingSince != nil {
				it := w.listingItem(c, l)
				it.Since = *l.MissingSince
				w.add(KindListingMissing, l.ID, it, false)
			}
		}
	}
	w.done(KindListingMissing)

	// 拉取连续失败：判断同总览的待处理事项（看上去从未上架、库里却有过订单的照常在拉，见 pending.PulledSold）。
	sold, soldErr := f.SoldNeverListed(ctx, components)
	if states, err := f.Flow.States(ctx); err != nil || soldErr != nil {
		skip("拉取状态", errors.Join(err, soldErr))
	} else {
		w.states, w.sold = states, sold
		for _, x := range pending.SyncFailuresSold(components, w.inactive, states, sold) {
			ref := w.listings[x.ListingID]
			it := w.listingItem(ref.component, ref.listing)
			it.Failures, it.Reason = x.Failures, x.LastError
			w.add(KindSyncFailed, x.ListingID, it, false)
		}
		w.done(KindSyncFailed)
	}

	// 作品列表一直刷新失败：只看启用、登录正常的账号（登录失效、出错的另有账号那几种通知，刷新失败是它带来的）。
	var ready []int64
	for _, a := range list {
		if a.IsActive && a.SessionState == accounts.StateOK {
			ready = append(ready, a.ID)
		}
	}
	if streaks, err := f.Flow.RefreshStreaks(ctx, ready, refreshFailuresToReport); err != nil {
		skip("作品列表的刷新记录", err)
	} else {
		w.streaks = streaks
		for _, id := range ready {
			st, ok := streaks[id]
			if !ok || st.Failures < refreshFailuresToReport {
				continue
			}
			w.add(KindRefreshFailed, id, Item{AccountID: id, AccountLabel: w.label(id), Failures: st.Failures, Reason: st.LastError,
				Since: st.Since}, false)
		}
		w.done(KindRefreshFailed)
	}

	// 站内消息一直读取失败：同上，只看启用、登录正常的账号（账号不可用时本来就不读，不算失败）。
	if mail, err := loadMailAccounts(ctx, s.DB); err != nil {
		skip("站内消息的读取记录", err)
	} else {
		w.mail = mail
		for _, id := range ready {
			m, ok := mail[id]
			if !ok || m.failures < mailFailuresToReport {
				continue
			}
			it := Item{AccountID: id, AccountLabel: w.label(id), Failures: m.failures, Reason: m.lastError}
			if m.failingSince.Valid {
				it.Since = m.failingSince.Int64
			}
			w.add(KindMailboxFailed, id, it, false)
		}
		w.done(KindMailboxFailed)
	}

	// 结算期结束了还有到账没录（bank_missing）不再提醒（retired，见 kinds.go）：总览的待处理事项里照旧有。

	// 该打款了：判断同总览的待处理事项，每位成员一件。没有金额。
	if due, err := f.PayoutsDue(ctx, w.today); err != nil {
		skip("成员结余", err)
	} else {
		for _, d := range due {
			it := Item{MemberID: d.MemberID, MemberName: d.MemberName, CycleDays: d.PayoutCycleDays,
				LastPayment: string(d.LastPaymentDate), Deadline: string(d.NextDeadline)}
			if d.NextDeadline != "" {
				days := d.DaysLeft
				it.DaysLeft = &days
			}
			w.add(KindPayoutDue, d.MemberID, it, false)
		}
		w.done(KindPayoutDue)
	}

	// 有流水的组件没有分成比例：判断同总览的待处理事项，每个组件一件。
	if ids, err := f.SharesMissing(ctx, components, w.today); err != nil {
		skip("分成比例", err)
	} else {
		byID := map[int64]*catalog.Component{}
		for i := range components {
			byID[components[i].ID] = &components[i]
		}
		for _, id := range ids {
			it := Item{ComponentID: id}
			if c := byID[id]; c != nil {
				it.ComponentName, it.AccountID, it.AccountLabel = c.Name, c.AccountID, w.label(c.AccountID)
			}
			w.add(KindSharesMissing, id, it, false)
		}
		w.done(KindSharesMissing)
	}

	// 发往网易、作品操作停下来等人的几种（b97）：判断同总览的待处理事项（pending.Stops，只读库）。发往网易的按提交、未了结的新建按
	// 网易账号、作品操作按操作各一件；文件传完等确认的，最早的回执传完满 CommitWaitNotify 才算。
	if groups, err := pending.Stops(ctx, s.DB, now); err != nil {
		skip("发往网易与作品操作", err)
	} else {
		for _, g := range groups {
			for _, e := range g.Entries {
				switch g.Kind {
				case pending.KindSendUnknown:
					w.add(KindSendUnknown, e.SubmissionID, sendItem(e), false)
				case pending.KindSendFailed:
					it := sendItem(e)
					it.Code, it.Fields = e.Code, e.Fields
					w.add(KindSendFailed, e.SubmissionID, it, false)
				case pending.KindSendAwaitingCommit:
					if e.ReceiptsOldestAt > 0 && w.now >= e.ReceiptsOldestAt+int64(pending.CommitWaitNotify/time.Second) {
						it := sendItem(e)
						it.ValidUntil = e.ValidUntil
						w.add(KindSendCommitWaiting, e.SubmissionID, it, false)
					}
				case pending.KindUncertainCreates:
					w.add(KindUncertainCreateOpen, e.AccountID, Item{AccountID: e.AccountID, AccountLabel: e.AccountLabel, Count: e.Count,
						Title: e.Title, SubmissionID: e.SubmissionID, Since: e.At}, false)
				case pending.KindWorkOpUnknown:
					w.add(KindWorkOpUnknown, e.OperationID, Item{ComponentID: e.ComponentID, ComponentName: e.ComponentName, Platform: e.Platform,
						AccountID: e.AccountID, AccountLabel: e.AccountLabel, Operation: e.OpKind, OpKind: e.OpKind, OperationID: e.OperationID, Code: e.Code,
						Since: e.At}, false)
				}
			}
		}
		w.done(KindSendUnknown, KindSendFailed, KindSendCommitWaiting, KindUncertainCreateOpen, KindWorkOpUnknown)
	}

	// 通知自己的后台处理连续出程序错误（见 faults.go）：每一处一件。
	for _, f := range s.faults.list(faultsToReport) {
		w.obs = append(w.obs, observation{key: KindProgramFault + ":" + f.Where, kind: KindProgramFault,
			item: Item{Reason: f.Where, Failures: f.Count, Since: f.Since}})
	}
	w.done(KindProgramFault)

	// QQ 机器人的问题（运行时报来，见 qq.go）：每一类一件，只发到别的渠道。
	if s.QQHealth != nil {
		h := s.QQHealth()
		w.qq = &h
		for _, p := range h.Problems {
			w.add(KindQQDown, p.ID, Item{Problem: p.Problem, Reason: p.Reason, Since: p.Since}, false)
		}
		w.done(KindQQDown)
	}
	return w, nil
}

// sendItem 是发往网易停下来的那一份提交的"关于谁"部分（不带作品编号）。
func sendItem(e pending.Entry) Item {
	it := Item{SubmissionID: e.SubmissionID, SubmissionKind: e.SubmissionKind, Title: e.Title, AccountID: e.AccountID,
		AccountLabel: e.AccountLabel, Platform: e.Platform, Since: e.At}
	if e.SubmissionKind == "update" {
		it.ComponentID, it.ComponentName = e.ComponentID, e.ComponentName
	}
	return it
}

// recovered 判断一件已经看不到了的事是不是真的好了（要发"恢复"），而不是因为别的原因不再算数（账号停用了、
// 作品设成跳过拉取了、作品从未上架所以不再拉了、账号又坏成了别的样子）——那样的不发。
func (w *world) recovered(c *condRow) bool {
	id := subjectID(c.key)
	switch c.kind {
	case KindAccountExpired, KindAccountReloginFailed, KindAccountError, KindRefreshFailed:
		a, ok := w.accounts[id]
		return ok && a.IsActive && a.SessionState == accounts.StateOK
	case KindSyncFailed:
		ref, ok := w.listings[id]
		if !ok || w.states == nil || w.inactive[ref.component.AccountID] || ref.listing.SkipSync || ref.listing.MissingSince != nil ||
			(ref.listing.NeverListed() && !w.sold[id]) {
			return false
		}
		return w.states[id].Failures < pending.SyncFailuresToReport
	case KindListingMissing:
		ref, ok := w.listings[id]
		return ok && ref.listing.MissingSince == nil && !w.inactive[ref.component.AccountID]
	case KindQQDown:
		// 机器人还启用着、这一类问题不在了才算好了；停用了、删掉了配置的不算（停用不产生故障告警，也不发恢复）。
		if w.qq == nil || !w.qq.Enabled {
			return false
		}
		for _, p := range w.qq.Problems {
			if p.ID == id {
				return false
			}
		}
		return true
	case KindMailboxFailed:
		// 真的读成功过一次（失败次数清零了）才算好了；只是变得不可用了（停用、登录失效）的不算。
		a, ok := w.accounts[id]
		return ok && a.IsActive && a.SessionState == accounts.StateOK && w.mail != nil && w.mail[id].failures == 0
	}
	return false
}

// condRow 是 notify_conditions 的一行。
type condRow struct {
	key            string
	kind           string
	payload        string
	firstSeen      int64
	lastSeen       int64
	readyAt        int64
	notifiedAt     sql.NullInt64
	notificationID sql.NullInt64
	resolvedAt     sql.NullInt64
}

func loadConditions(ctx context.Context, q db.Querier) (map[string]*condRow, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT key, kind, payload, first_seen_at, last_seen_at, ready_at, notified_at, notification_id, resolved_at
		 FROM notify_conditions`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[string]*condRow{}
	for rows.Next() {
		var c condRow
		if err := rows.Scan(&c.key, &c.kind, &c.payload, &c.firstSeen, &c.lastSeen, &c.readyAt, &c.notifiedAt, &c.notificationID,
			&c.resolvedAt); err != nil {
			return nil, err
		}
		out[c.key] = &c
	}
	return out, rows.Err()
}

// apply 在事务 tx 里按这一轮读到的数据改状态表、发通知，返回发了几条。
func (s *Service) apply(ctx context.Context, tx *sql.Tx, w *world, in inputs) (int, error) {
	st, err := loadSettingsIn(ctx, tx)
	if err != nil {
		return 0, err
	}
	// 0. 不再往外发的种类（spec.retired）升级前记下的状态：删掉，不发、不发恢复、不进每日汇总。
	if err := retireLeftovers(ctx, tx); err != nil {
		return 0, err
	}
	conds, err := loadConditions(ctx, tx)
	if err != nil {
		return 0, err
	}
	// 1. 现在看得到的状态型的事：新出现的记下（持续 confirm 之后才可以发，有事件确认的马上可以发）；一直在的更新内容；
	//    刚标成"解决了"、还没来得及发恢复通知又出现了的，当作没解决过（不发恢复，也不重发开始）。
	seen := map[string]bool{}
	for _, o := range w.obs {
		seen[o.key] = true
		payload, err := encodeItem(o.item)
		if err != nil {
			return 0, err
		}
		if c := conds[o.key]; c == nil {
			ready := w.now + int64(specs[o.kind].confirm/time.Second)
			if o.confirmed {
				ready = w.now
			}
			_, err = tx.ExecContext(ctx,
				`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at) VALUES (?, ?, ?, ?, ?, ?)`,
				o.key, o.kind, payload, w.now, w.now, ready)
		} else {
			ready := c.readyAt
			if o.confirmed && ready > w.now {
				ready = w.now
			}
			_, err = tx.ExecContext(ctx,
				`UPDATE notify_conditions SET payload = ?, last_seen_at = ?, ready_at = ?, resolved_at = NULL WHERE key = ?`,
				payload, w.now, ready, o.key)
		}
		if err != nil {
			return 0, err
		}
	}
	// 2. 这一轮对照过、却看不到了的：还没发过的悄悄删掉（一闪而过，不打扰人）；发过的、真的好了的等着发恢复；
	//    别的（停用了、设成跳过了……）删掉，不发。
	for key, c := range conds {
		sp, ok := specs[c.kind] // 不在 specs 里的（kindUnlisted）不是通知，不碰
		if !ok || seen[key] || sp.shape != condition || !w.evaluated[c.kind] || c.resolvedAt.Valid {
			continue
		}
		if c.notifiedAt.Valid && sp.recovery != "" && w.recovered(c) {
			_, err = tx.ExecContext(ctx, `UPDATE notify_conditions SET resolved_at = ? WHERE key = ?`, w.now, key)
		} else {
			_, err = tx.ExecContext(ctx, `DELETE FROM notify_conditions WHERE key = ?`, key)
		}
		if err != nil {
			return 0, err
		}
	}
	// 3. 作品列表的变化：新出现的作品、状态的变化。
	if err := s.diffListings(ctx, tx, w, conds); err != nil {
		return 0, err
	}
	// 4. 报来的空回复：同一个"组件 × 平台"suppressFor 之内只发一次。
	for _, r := range in.empties {
		it := Item{AccountID: r.AccountID, AccountLabel: w.label(r.AccountID)}
		if ref, ok := w.listings[r.ListingID]; ok {
			it = w.listingItem(ref.component, ref.listing)
		}
		it.From, it.To, it.Orders = string(r.From), string(r.To), r.Orders
		if err := putSuppressed(ctx, tx, condKey(KindEmptyReply, r.ListingID), KindEmptyReply, it, w.now); err != nil {
			return 0, err
		}
	}
	// 发过、之后 suppressFor 里没再碰到的空回复、站内消息数量异常，删掉：再碰到算新的一次。
	if _, err := tx.ExecContext(ctx,
		`DELETE FROM notify_conditions WHERE kind IN (?, ?) AND notified_at IS NOT NULL AND last_seen_at < ?`,
		KindEmptyReply, KindMailboxFlood, w.now-int64(suppressFor/time.Second)); err != nil {
		return 0, err
	}
	// 5. 发。
	return s.emit(ctx, tx, w.now, st)
}

// kindUnlisted 不是通知，是作品列表对照的底的一部分：这个"组件 × 平台"上一轮看到时还没上过架（catalog.NeverListed）。
// notify_listings 只存状态，看不出上一轮有没有上过架，就记在 notify_conditions 里（键是 listing_unlisted:<listing id>，
// 不在 specs 里，发通知、排着的通知、每日汇总、解决了的判断都不看它）。上架了就删掉，同时发"发现新作品"。
const kindUnlisted = "listing_unlisted"

// diffListings 把现在的作品列表和上一轮看到的比：新出现的作品（发通知之后才出现的才算"新发现"，第一次比较时只记下、
// 不发），状态变了的。都是单次的事，同一次变化只发一条：
//
//   - 新发现的作品还没上过架（catalog.NeverListed：待提交、审核中、驳回……）的先不发，等它第一次上架时再发"发现新作品"：
//     那时才要人去设负责人和分成比例。通知开始工作之前就有、一直没上过架的，第一次上架时同样发。第一次上架这一次的
//     状态变化（如审核通过 → 已上架）由"发现新作品"那一行说了，不再另发"作品状态变了"；
//   - 变成审核通过（accept）、审核未通过（reject）、系统下架（system_offline）的是审核结果（reviewKind），归「作品审核」，
//     上没上过架都照发。被驳回、系统下架的先不发，等读网易的 goroutine 取原因（审核反馈，见 review.go），最多等 ReasonWait；
//     这期间又被驳回一次的换成新的那次。审核结果发生过就发，之后状态又变了也不撤回；
//   - 别的变化归「作品上架情况」（listing_status）。还没发出去又变了的（审核中→已上架→审核中），按最终的变化算，
//     变回原样就不发；
//   - 状态没变、提审时间（catalog.Listing.ApplyReviewTime，网易作品列表的 apply_review_time 原文）变了：又审了一轮。
//     两轮都是审核未通过（reject）或都是审核通过（accept）的，当作一次新的审核结果，照上面审核结果的路发（等原因、同一个
//     去重的键，"审核中 → 审核未通过"）——提审后几秒就被机审驳回，两次刷新之间状态走一圈回到原样，只看状态发现不了。别的状态
//     只是提审时间变了（撤回再提审……）不发。上一轮没记过提审时间的（0014 之前就有的行、之前网易没给的）只记下、不发（底数）。
//     网易这一轮没给提审时间时不拿它判断，也不把记下的冲掉（有 → 没有 → 有同一个值不算又审了一轮）。状态变了的照上面，同时
//     记下新的提审时间。
//
// "新组件"（Item.NewComponent）：这个组件别的平台在这一轮之前都没上过架（或者没有别的平台）。
func (s *Service) diffListings(ctx context.Context, tx *sql.Tx, w *world, conds map[string]*condRow) error {
	var since int64
	baseline := false
	switch raw, ok, err := getSetting(ctx, tx, watchSinceKey); {
	case err != nil:
		return err
	case !ok || json.Unmarshal([]byte(raw), &since) != nil:
		baseline, since = true, w.now
		if err := putJSONSetting(ctx, tx, watchSinceKey, since, w.now); err != nil {
			return err
		}
	}
	snap := map[int64]string{}
	applied := map[int64]string{} // 上一轮记下的提审时间原文；没记过是空串
	rows, err := tx.QueryContext(ctx, `SELECT listing_id, status, COALESCE(apply_review_time, '') FROM notify_listings`)
	if err != nil {
		return err
	}
	for rows.Next() {
		var id int64
		var status, apply string
		if err := rows.Scan(&id, &status, &apply); err != nil {
			rows.Close()
			return err
		}
		snap[id], applied[id] = status, apply
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return err
	}
	rows.Close()
	unlisted := map[int64]bool{}
	for key, c := range conds {
		if c.kind == kindUnlisted {
			unlisted[subjectID(key)] = true
		}
	}
	listedBefore := map[int64]bool{} // 组件在这一轮之前就有上过架的平台
	for id := range snap {
		if ref, ok := w.listings[id]; ok && !unlisted[id] && !ref.listing.NeverListed() {
			listedBefore[ref.component.ID] = true
		}
	}
	newListing := func(c *catalog.Component, l catalog.Listing) error {
		it := w.listingItem(c, l)
		it.Status, it.NewComponent, it.Free = l.Status, !listedBefore[c.ID], l.Free()
		return putOccurrence(ctx, tx, KindListingNew, l.ID, it, w.now)
	}
	quiet, err := trackPauses(ctx, tx, w, conds)
	if err != nil {
		return err
	}
	for i := range w.components {
		c := &w.components[i]
		for _, l := range c.Platforms {
			old, known := snap[l.ID]
			never := l.NeverListed()
			// 停用很久后重新启用的账号：这一轮的状态差异只记不发（见 pause.go）。
			silent := quiet[c.AccountID].silent(l.ID, l.LastSeenAt)
			if !known {
				if _, err := tx.ExecContext(ctx, `INSERT INTO notify_listings (listing_id, status, apply_review_time) VALUES (?, ?, NULLIF(?, ''))`,
					l.ID, l.Status, l.ApplyReviewTime); err != nil {
					return err
				}
				if never {
					if err := putUnlisted(ctx, tx, l.ID, w.now); err != nil {
						return err
					}
					continue
				}
				if baseline || l.FirstSeenAt < since || w.inactive[c.AccountID] {
					continue
				}
				if err := newListing(c, l); err != nil {
					return err
				}
				continue
			}
			firstListed := false
			switch {
			case never && !unlisted[l.ID]:
				if err := putUnlisted(ctx, tx, l.ID, w.now); err != nil {
					return err
				}
			case !never && unlisted[l.ID]:
				if _, err := tx.ExecContext(ctx, `DELETE FROM notify_conditions WHERE key = ?`, condKey(kindUnlisted, l.ID)); err != nil {
					return err
				}
				if !w.inactive[c.AccountID] {
					firstListed = true
					if err := newListing(c, l); err != nil {
						return err
					}
				}
			}
			// 一次审核结果：照审核结果的路记（被驳回、系统下架的先等原因）。
			review := func(kind string, it Item) error {
				ready := w.now
				if kind != KindReviewApproved && s.Netease != nil {
					ready = w.now + int64(s.reasonWait()/time.Second)
					w.reasons = true
				}
				return putOccurrenceKey(ctx, tx, condKey(kind, l.ID), kind, it, w.now, ready)
			}
			if old == l.Status {
				// 状态没变：提审时间变了就是又审了一轮（见上）。这一轮没给提审时间、和记下的一样：什么都不做。
				prevApply := applied[l.ID]
				if l.ApplyReviewTime == "" || l.ApplyReviewTime == prevApply {
					continue
				}
				if _, err := tx.ExecContext(ctx, `UPDATE notify_listings SET apply_review_time = ? WHERE listing_id = ?`,
					l.ApplyReviewTime, l.ID); err != nil {
					return err
				}
				kind := roundKind(l.Status)
				if prevApply == "" || kind == "" || w.inactive[c.AccountID] || silent {
					continue // 底数、不是审核结果、不在用的账号、刚重新启用的账号：只记下
				}
				it := w.listingItem(c, l)
				it.StatusFrom, it.Status = netease.ItemStatusReviewing, l.Status // 提审过：中间审核了一轮
				if err := review(kind, it); err != nil {
					return err
				}
				continue
			}
			if _, err := tx.ExecContext(ctx,
				`UPDATE notify_listings SET status = ?, apply_review_time = COALESCE(NULLIF(?, ''), apply_review_time) WHERE listing_id = ?`,
				l.Status, l.ApplyReviewTime, l.ID); err != nil {
				return err
			}
			if w.inactive[c.AccountID] || silent {
				continue
			}
			it := w.listingItem(c, l)
			it.StatusFrom, it.Status = old, l.Status
			if kind := reviewKind(l.Status); kind != "" {
				if err := review(kind, it); err != nil {
					return err
				}
				continue
			}
			prev := conds[condKey(KindListingStatus, l.ID)]
			if firstListed {
				// 第一次上架：这次变化由"发现新作品"说了；之前还没发出去的状态变化（待提交 → 审核中……）也不用再说。
				if prev != nil && !prev.notifiedAt.Valid {
					if _, err := tx.ExecContext(ctx, `DELETE FROM notify_conditions WHERE key = ?`, prev.key); err != nil {
						return err
					}
				}
				continue
			}
			if prev != nil && !prev.notifiedAt.Valid {
				if p, err := decodeItem(prev.payload); err == nil {
					it.StatusFrom = p.StatusFrom // 还没发出去：从最早的那个状态算起
				}
				if it.StatusFrom == it.Status {
					if _, err := tx.ExecContext(ctx, `DELETE FROM notify_conditions WHERE key = ?`, prev.key); err != nil {
						return err
					}
					continue
				}
			}
			if err := putOccurrence(ctx, tx, KindListingStatus, l.ID, it, w.now); err != nil {
				return err
			}
		}
	}
	return finishPauses(ctx, tx, w, quiet)
}

// putUnlisted 记下这个"组件 × 平台"这一轮看到时还没上过架（见 kindUnlisted）。
func putUnlisted(ctx context.Context, tx *sql.Tx, listingID, now int64) error {
	_, err := tx.ExecContext(ctx,
		`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at) VALUES (?, ?, '{}', ?, ?, 0)
		 ON CONFLICT (key) DO NOTHING`, condKey(kindUnlisted, listingID), kindUnlisted, now, now)
	return err
}

// reviewKind：作品状态变成 status 是不是审核结果，是的话归哪一种通知；不是时为空。
func reviewKind(status string) string {
	switch status {
	case netease.ItemStatusAccept:
		return KindReviewApproved
	case netease.ItemStatusReject:
		return KindReviewRejected
	case netease.ItemStatusSystemOffline:
		return KindReviewSystemOffline
	}
	return ""
}

// roundKind：状态没变、提审时间变了（又审了一轮）时，status 这个结果算哪一种通知：审核未通过、审核通过；别的状态（审核中、
// 已上架、系统下架、待提交……）不算一次新的审核结果，为空。
func roundKind(status string) string {
	switch status {
	case netease.ItemStatusAccept:
		return KindReviewApproved
	case netease.ItemStatusReject:
		return KindReviewRejected
	}
	return ""
}

// putOccurrence 记下一件单次的事（马上可以发）；同一个对象已经有一件还没发的，换成这一件。
func putOccurrence(ctx context.Context, tx db.Querier, kind string, id int64, it Item, now int64) error {
	return putOccurrenceKey(ctx, tx, condKey(kind, id), kind, it, now, now)
}

// putOccurrenceKey 记下一件单次的事，从 ready 起可以发；键 key 已经有一件还没发的，换成这一件。tx 是调用方的事务
// （提交单记"上传审批"的事时是它自己改状态的那个事务，见 submission.go）。
func putOccurrenceKey(ctx context.Context, tx db.Querier, key, kind string, it Item, now, ready int64) error {
	payload, err := encodeItem(it)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx,
		`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT (key) DO UPDATE SET payload = excluded.payload, last_seen_at = excluded.last_seen_at,
		     ready_at = excluded.ready_at, notified_at = NULL, notification_id = NULL, resolved_at = NULL`,
		key, kind, payload, now, now, ready)
	return err
}

// putSuppressed 记下一件"同一个对象 suppressFor 之内只发一次"的单次的事（shape 为 suppressed）：没有记过、或者上次发出
// 已经超过 suppressFor 的，马上可以发；还没发出去的只更新内容；发出去不到 suppressFor 的只更新内容和 last_seen_at，不再发。
func putSuppressed(ctx context.Context, tx *sql.Tx, key, kind string, it Item, now int64) error {
	payload, err := encodeItem(it)
	if err != nil {
		return err
	}
	stale := now - int64(suppressFor/time.Second)
	_, err = tx.ExecContext(ctx,
		`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at) VALUES (?, ?, ?, ?, ?, ?)
		 ON CONFLICT (key) DO UPDATE SET
		     payload = excluded.payload,
		     last_seen_at = excluded.last_seen_at,
		     first_seen_at = CASE WHEN notified_at <= ? THEN excluded.first_seen_at ELSE first_seen_at END,
		     ready_at = CASE WHEN notified_at <= ? THEN excluded.ready_at ELSE ready_at END,
		     notification_id = CASE WHEN notified_at <= ? THEN NULL ELSE notification_id END,
		     notified_at = CASE WHEN notified_at <= ? THEN NULL ELSE notified_at END`,
		key, kind, payload, now, now, now, stale, stale, stale, stale)
	return err
}

func putJSONSetting(ctx context.Context, q db.Querier, key string, v any, at int64) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	return putSetting(ctx, q, key, string(raw), at, nil)
}

// emit 按合并和间隔的规则发通知：
//
//   - 可以发了的事（ready_at 到了、还没发过）按种类归到一起；同一种里最早可以发的那件等满 Gather，再看离上一条同种通知
//     有没有隔满 Cooldown，都满足了就把这一种所有可以发的合成一条发出去；
//   - 解决了、等着发恢复的同样处理（按恢复的那一种算间隔）；
//   - 到了每日汇总的钟点、今天还没汇总过：把提醒过至少 12 小时、还没处理的事列成一条。
//
// 单次的事发出去就从状态表删掉；状态型的事记下发过了（之后只在解决、再出现时才再发）。返回发了几条。
func (s *Service) emit(ctx context.Context, tx *sql.Tx, now int64, st Settings) (int, error) {
	conds, err := loadConditions(ctx, tx)
	if err != nil {
		return 0, err
	}
	opening := map[string][]*condRow{}
	closing := map[string][]*condRow{}
	for _, c := range conds {
		sp, ok := specs[c.kind]
		if !ok || sp.retired {
			continue
		}
		switch {
		case c.notifiedAt.Valid && c.resolvedAt.Valid && sp.recovery != "":
			closing[sp.recovery] = append(closing[sp.recovery], c)
		case !c.notifiedAt.Valid && !c.resolvedAt.Valid && c.readyAt <= now:
			opening[c.kind] = append(opening[c.kind], c)
		}
	}
	created := 0
	for _, kind := range kindOrder {
		if rows := opening[kind]; len(rows) > 0 {
			sortConds(rows)
			ok, err := s.due(ctx, tx, kind, minOf(rows, func(c *condRow) int64 { return c.readyAt }), now)
			if err != nil {
				return 0, err
			}
			if ok {
				id, err := s.createNotification(ctx, tx, kind, itemsOf(rows, false), now)
				if err != nil {
					return 0, err
				}
				for _, c := range rows {
					if specs[kind].shape == occurrence {
						_, err = tx.ExecContext(ctx, `DELETE FROM notify_conditions WHERE key = ?`, c.key)
					} else {
						_, err = tx.ExecContext(ctx, `UPDATE notify_conditions SET notified_at = ?, notification_id = ? WHERE key = ?`,
							now, id, c.key)
					}
					if err != nil {
						return 0, err
					}
				}
				created++
			}
		}
		if rows := closing[kind]; len(rows) > 0 {
			sortConds(rows)
			ok, err := s.due(ctx, tx, kind, minOf(rows, func(c *condRow) int64 { return c.resolvedAt.Int64 }), now)
			if err != nil {
				return 0, err
			}
			if ok {
				if _, err := s.createNotification(ctx, tx, kind, itemsOf(rows, false), now); err != nil {
					return 0, err
				}
				for _, c := range rows {
					if _, err := tx.ExecContext(ctx, `DELETE FROM notify_conditions WHERE key = ?`, c.key); err != nil {
						return 0, err
					}
				}
				created++
			}
		}
	}
	if st.DigestEnabled {
		n, err := s.digest(ctx, tx, conds, now, st)
		if err != nil {
			return 0, err
		}
		created += n
	}
	return created, nil
}

// due：同一种通知最早可以发的那件已经等满 Gather，并且离上一条同种通知已经隔满 Cooldown。
func (s *Service) due(ctx context.Context, tx *sql.Tx, kind string, earliest, now int64) (bool, error) {
	if now < earliest+int64(s.gather()/time.Second) {
		return false, nil
	}
	var last sql.NullInt64
	if err := tx.QueryRowContext(ctx, `SELECT MAX(created_at) FROM notifications WHERE kind = ?`, kind).Scan(&last); err != nil {
		return false, err
	}
	return !last.Valid || now >= last.Int64+int64(s.cooldownFor(kind)/time.Second), nil
}

// digest 发每日汇总（见 emit）。今天已经看过的（发了或者没什么可汇总）不再看。
func (s *Service) digest(ctx context.Context, tx *sql.Tx, conds map[string]*condRow, now int64, st Settings) (int, error) {
	t := time.Unix(now, 0).In(bjtime.Zone)
	if t.Hour() < st.DigestHour {
		return 0, nil
	}
	day := string(bjtime.Of(t))
	var last string
	if raw, ok, err := getSetting(ctx, tx, digestDayKey); err != nil {
		return 0, err
	} else if ok {
		_ = json.Unmarshal([]byte(raw), &last)
	}
	if last == day {
		return 0, nil
	}
	if err := putJSONSetting(ctx, tx, digestDayKey, day, now); err != nil {
		return 0, err
	}
	cutoff := now - int64(digestMinAge/time.Second)
	var rows []*condRow
	for _, c := range conds {
		// QQ 机器人自己的问题不进每日汇总（汇总也发给 QQ 渠道；它的状态在设置页和待处理事项里）。
		if sp, ok := specs[c.kind]; !ok || sp.retired || sp.shape != condition || !c.notifiedAt.Valid || c.resolvedAt.Valid ||
			c.notifiedAt.Int64 > cutoff || qqOnlyElsewhere(c.kind) {
			continue
		}
		rows = append(rows, c)
	}
	if len(rows) == 0 {
		return 0, nil
	}
	order := map[string]int{}
	for i, k := range kindOrder {
		order[k] = i
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if a, b := order[rows[i].kind], order[rows[j].kind]; a != b {
			return a < b
		}
		return condLess(rows[i], rows[j])
	})
	if _, err := s.createNotification(ctx, tx, KindDigest, itemsOf(rows, true), now); err != nil {
		return 0, err
	}
	return 1, nil
}

// createNotification 写一条通知，并给现在启用、订了这一类、发得了的渠道各建一条"等着发"的送达记录。
func (s *Service) createNotification(ctx context.Context, tx *sql.Tx, kind string, items []Item, now int64) (int64, error) {
	payload, err := encodePayload(items)
	if err != nil {
		return 0, err
	}
	category := specs[kind].category
	res, err := tx.ExecContext(ctx,
		`INSERT INTO notifications (kind, category, audience, payload, created_at) VALUES (?, ?, ?, ?, ?)`,
		kind, category, AudienceGroup, payload, now)
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	rows, err := tx.QueryContext(ctx, `SELECT `+channelColumns+` FROM notify_channels WHERE is_active = 1 ORDER BY id`)
	if err != nil {
		return 0, err
	}
	var targets, qqTargets []int64
	for rows.Next() {
		c, err := scanChannel(rows)
		if err != nil {
			rows.Close()
			return 0, err
		}
		switch {
		case !c.subscribes(category) || !channelSupports(c.typ, AudienceGroup):
		case c.typ == ChannelQQ:
			if !qqOnlyElsewhere(kind) { // QQ 机器人自己的问题不发给 QQ 自己
				qqTargets = append(qqTargets, c.id)
			}
		default:
			targets = append(targets, c.id)
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()
	for _, ch := range targets {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO notify_deliveries (notification_id, channel_id, status, next_attempt_at, expires_at) VALUES (?, ?, 'pending', ?, ?)`,
			id, ch, now, now+int64(DeliveryTTL/time.Second)); err != nil {
			return 0, err
		}
	}
	// QQ 只能被动回复：先存着，等群里有人 @机器人 时（或最近一小时有可用的回复锚点时）由 QQ 的运行时带出。
	for _, ch := range qqTargets {
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO notify_deliveries (notification_id, channel_id, status, note, expires_at) VALUES (?, ?, 'held', ?, ?)`,
			id, ch, noteQQHeld, now+int64(QQHeldTTL/time.Second)); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// itemsOf 取出这些状态行的内容；digest 为真时每一项带上原来的种类和第一次发现的时间。
func itemsOf(rows []*condRow, digest bool) []Item {
	out := make([]Item, 0, len(rows))
	for _, c := range rows {
		it, err := decodeItem(c.payload)
		if err != nil {
			continue
		}
		if digest {
			it.Kind, it.Since = c.kind, c.firstSeen
		}
		out = append(out, it)
	}
	return out
}

func minOf(rows []*condRow, f func(*condRow) int64) int64 {
	m := f(rows[0])
	for _, c := range rows[1:] {
		m = min(m, f(c))
	}
	return m
}

// sortConds 按第一次发现的先后、再按对象编号排：合并成一条时的先后。
func sortConds(rows []*condRow) {
	sort.SliceStable(rows, func(i, j int) bool { return condLess(rows[i], rows[j]) })
}

func condLess(a, b *condRow) bool {
	if a.firstSeen != b.firstSeen {
		return a.firstSeen < b.firstSeen
	}
	if x, y := subjectID(a.key), subjectID(b.key); x != y {
		return x < y
	}
	return a.key < b.key // 站内消息、新闻的键不是"种类:编号"
}
