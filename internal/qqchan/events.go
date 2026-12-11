package qqchan

import (
	"context"
	"database/sql"
	"time"

	"arris/internal/db"
	"arris/internal/qqbot"
	"arris/internal/qqcmd"
)

// task 是工作队列里的一件事：一条要处理的群 @（只带处理要用的几样，不带原文以外的东西）。
type task struct {
	appID    string
	msgID    string // d.id：被动回复用它
	group    string
	sender   string // member_openid
	nickname string
	role     string // owner / admin / member
	fromBot  bool
	text     string
	sentAt   time.Time // 消息时间（零值：没有）
	received time.Time
}

// onEvent 是长连接的处理函数，按收到的次序一次一个地调用。只做快事：按 d.id 去重、存恢复点（一个小事务），把 @ 放进工作队列；
// 查询和发送在工作 goroutine 里。不认识的、别的场景的只计数。
func (r *Runtime) onEvent(ctx context.Context, l *link, ev *qqbot.Event) error {
	now := r.now()
	switch ev.Type {
	case qqbot.EventGroupAtMessage:
		m := ev.Message
		if m == nil || m.ID == "" || m.GroupOpenID == "" {
			return r.savePoint(ctx, r.d.DB, l.appID, ev.Session, ev.Seq, now)
		}
		t := task{appID: l.appID, msgID: m.ID, group: m.GroupOpenID, sender: m.SenderID(), nickname: m.Author.MemberNickname,
			role: m.Author.MemberRole, fromBot: m.Author.MaybeBot(), text: m.Content, sentAt: m.Timestamp, received: now}
		// 处理函数只有一个 goroutine 在调、只有它往队列里放：先看有没有空位，放得下才记"收到了"。放不下（发送接口很慢、
		// 两个工作 goroutine 都卡着）：丢下这一条、计数、限频地记一行日志，提交恢复点、连接保持——断开重来时腾讯不补发，
		// 只会白花一次拨号。
		if len(r.tasks) >= cap(r.tasks) {
			r.mu.Lock()
			r.counts.Busy++
			logIt := now.Sub(r.busyLogAt) >= busyLogEvery || r.busyLogAt.IsZero()
			if logIt {
				r.busyLogAt = now
			}
			busy := r.counts.Busy
			r.mu.Unlock()
			if logIt {
				r.d.Log.Warn("QQ：工作队列已满，丢下了 @（没有回复）", "dropped_total", busy)
			}
			return r.savePoint(ctx, r.d.DB, l.appID, ev.Session, ev.Seq, now)
		}
		fresh := false
		err := db.Tx(ctx, r.d.DB, func(tx *sql.Tx) error {
			var err error
			if fresh, err = seen(ctx, tx, l.appID, m.ID, now); err != nil {
				return err
			}
			return r.savePoint(ctx, tx, l.appID, ev.Session, ev.Seq, now)
		})
		if err != nil {
			return err
		}
		if !fresh {
			r.count(func(c *Counts) { c.Duplicate++ })
			return nil
		}
		r.tasks <- t
		return nil
	case qqbot.EventGroupDelRobot:
		if ev.Group == nil || ev.Group.GroupOpenID == "" {
			break
		}
		return db.Tx(ctx, r.d.DB, func(tx *sql.Tx) error {
			if err := r.removed(ctx, tx, l.appID, ev.Group.GroupOpenID); err != nil {
				return err
			}
			return r.savePoint(ctx, tx, l.appID, ev.Session, ev.Seq, now)
		})
	case qqbot.EventGroupMsgReceive, qqbot.EventGroupMsgReject:
		// 时机 4：这两个事件对应的是"允许主动发送消息"（群消息接收设置），不是管群主动发言的那个开关：查一次机器人群内状态
		// 再说（grant.go，不阻塞）。GROUP_MSG_RECEIVE 查到未授权不恢复受限的主动发送，已授权、查不了、查失败照旧恢复。
		if err := r.savePoint(ctx, r.d.DB, l.appID, ev.Session, ev.Seq, now); err != nil {
			return err
		}
		if ev.Group != nil && ev.Group.GroupOpenID != "" {
			why := grantReject
			if ev.Type == qqbot.EventGroupMsgReceive {
				why = grantReceive
			}
			r.requestGrant(why, ev.Group.GroupOpenID)
		}
		return nil
	case qqbot.EventC2CMessage:
		r.count(func(c *Counts) { c.C2C++ })
	}
	return r.savePoint(ctx, r.d.DB, l.appID, ev.Session, ev.Seq, now)
}

func (r *Runtime) count(fn func(c *Counts)) {
	r.mu.Lock()
	fn(&r.counts)
	r.mu.Unlock()
}

// workLoop 是一个工作 goroutine：一件一件地处理队列里的 @。
func (r *Runtime) workLoop(ctx context.Context) {
	for {
		select {
		case <-ctx.Done():
			return
		case t := <-r.tasks:
			r.safe("处理一条 @", func() { r.process(ctx, t) })
		}
	}
}

// process 处理一条 @：确认群、交给群内指令、回复并带出存着的通知。
func (r *Runtime) process(ctx context.Context, t task) {
	l := r.current()
	if l == nil || l.appID != t.appID {
		return // 换了机器人或断开了：旧机器人收到的不再处理
	}
	if t.fromBot {
		r.count(func(c *Counts) { c.FromBot++ })
		return
	}
	if code, ok := parseConfirm(t.text); ok {
		// 确认之前先让排着的指令面板自动请求作废（panelReq.stale）：要在确认的事务提交之前——不然一个排在前面的"上线"刚好在提交之后
		// 才轮到，会看见新的目标群、先同步一遍，确认自己的那次再来一遍。码不对时作废了也无妨：每分钟的检查会补上。
		r.panelGen.Add(1)
		reply, confirmed, created, err := r.confirmTarget(ctx, t.appID, t, code)
		if err != nil {
			r.d.Log.Warn("QQ：处理确认群出错", "err", err)
			return
		}
		if confirmed {
			r.requestGrant(grantConfirmed, "") // 时机 2：目标群刚确认
		}
		if a, err := r.anchor(ctx, l, t, false); err == nil && a != 0 {
			r.deliver(ctx, l, a, reply, false, 1)
		}
		if confirmed {
			r.requestPanel(panelConfirmed) // 回复发出之后再排指令面板的同步（不拖慢确认的回复，panel.go）
		}
		if created {
			r.d.Log.Info("QQ：确认目标群时自动建了 QQ 渠道")
			r.Wake() // 新渠道补上的最近通知：有机会就带出
		}
		return
	}
	tgt, err := loadTarget(ctx, r.d.DB, t.appID)
	if err != nil {
		r.d.Log.Warn("QQ：读目标群出错", "err", err)
		return
	}
	if !tgt.routes(t.group) {
		r.count(func(c *Counts) { c.OtherGroup++ })
		return
	}
	res, err := r.d.Commands.Handle(ctx, qqcmd.Message{AppID: t.appID, Scene: qqcmd.SceneGroup, GroupID: t.group, SenderID: t.sender,
		Nickname: t.nickname, Text: t.text, At: t.received})
	if err != nil {
		r.d.Log.Warn("QQ：群内指令出错", "outcome", res.Outcome, "err", err)
	}
	if res.Reply == "" {
		return
	}
	carry := err == nil && carries(res)
	seqs := 1
	if carry {
		seqs = int(l.maxReplies.Load())
		// 带出存着的通知的回复和"马上带出"排开（pushMu，从记锚点起；马上带出拿不到就跳过这一次）：不然马上带出会拿这条 @ 刚记的
		// 锚点去用它的序号——内容被拒、拆开逐条判定的过程里插进来，会把单独发的回答挤掉、多发一次带着违规内容的消息。
		r.pushMu.Lock()
		defer r.pushMu.Unlock()
	}
	a, err := r.anchor(ctx, l, t, carry)
	if err != nil {
		r.d.Log.Warn("QQ：记回复锚点出错", "err", err)
		return
	}
	if a == 0 {
		return // 消息早就过了回复时效
	}
	r.deliver(ctx, l, a, res.Reply, carry, seqs)
}

// carries：这条 @ 能不能带出存着的通知——发问人已绑定、账号可用（任何指令，包括不认识的话和只 @ 不说话）；没绑定的
// （只有帮助、绑定）、绑定码、限次挡掉的、出错的不带。
func carries(res qqcmd.Result) bool {
	if res.UserID == 0 {
		return false
	}
	switch res.Outcome {
	case qqcmd.OutcomeUnusable, qqcmd.OutcomeNotBound, qqcmd.OutcomeRateLimited, qqcmd.OutcomeThrottled, qqcmd.OutcomeIgnored,
		qqcmd.OutcomeError, qqcmd.OutcomeBound, qqcmd.OutcomeAlreadyBound, qqcmd.OutcomeBadCode, qqcmd.OutcomeSenderTaken,
		qqcmd.OutcomeUserTaken, qqcmd.OutcomeBindLocked, qqcmd.OutcomeBindThrottled:
		return false
	}
	return res.Command != qqcmd.KindBind
}

// anchor 给这条 @ 记一个回复锚点，返回它的编号；已经记过的返回原来的；消息早就过了回复时效时返回 0。pushable：之后可以
// 拿它马上带出新通知（来自目标群里已绑定、账号可用的人）。
func (r *Runtime) anchor(ctx context.Context, l *link, t task, pushable bool) (int64, error) {
	base := t.received
	if !t.sentAt.IsZero() && t.sentAt.Before(base) {
		base = t.sentAt // 回复时效按消息时间算更保守（消息到达比消息时间晚 1–6 秒）
	}
	now := r.now()
	expires := base.Add(AnchorTTL)
	if !expires.After(now) {
		return 0, nil
	}
	var id int64
	err := r.d.DB.QueryRowContext(ctx,
		`INSERT INTO qq_anchors (app_id, group_id, msg_id, base_at, expires_at, max_seq, pushable, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		 ON CONFLICT (app_id, msg_id) DO UPDATE SET pushable = MAX(pushable, excluded.pushable) RETURNING id`,
		t.appID, t.group, t.msgID, base.Unix(), expires.Unix(), l.maxReplies.Load(), pushable, now.Unix()).Scan(&id)
	return id, err
}
