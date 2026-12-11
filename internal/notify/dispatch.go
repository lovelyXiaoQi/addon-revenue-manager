package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sync"
	"time"

	"arris/internal/db"
)

// 发送。
//
// 落了库的通知按送达记录（notify_deliveries）发：每个有到期记录的渠道一个 goroutine，按到期先后一条一条发（同一个渠道
// 两条之间隔 SendGap），所以一个慢的、连不上的渠道只耽误它自己。发之前把记录标成 sending（同一条不会被发两次），
// 发完按结果记下：
//
//   - 成功：sent；
//   - 失败、可以重试、还没到 MaxAttempts 次：回到 pending，隔 retryDelays（对方要求更久时按对方的）再发；
//   - 失败、重试也没用（签名不对、关键词不对……）或者次数用完：failed，可以手动重发；
//   - 渠道说先存着（以后的 QQ）：held。
//
// 安静时段里，到期的记录推迟到时段结束（手动重发的不推迟）；过了 expires_at 还没发出去的记成 expired。
// 渠道停用了，它的记录留在 pending、不发，过期为止（重新启用就接着发）。
// 退出时不再开始新的；正在发的那一条发完（发送有自己的超时，不随退出取消，免得"发出去了却没记下"），结果照常记下。
// 进程被强杀时正在发的那一条留在 sending，下次启动改回 pending 重发（可能重复一条，不会丢）。

// 送达记录里给人看的原因（last_error）和现状（note）。
const (
	reasonProgram    = "程序错误（见服务日志）"
	noteNoRetry      = "不可重试的错误，不再自动重试"
	noteHeld         = "暂存，渠道可发时带出"
	noteStaleSending = "上次发送未记下结果，重新发送"
	noteRestarted    = "服务重启时处于发送中，重新发送"
)

// dispatchState 记着哪些渠道正有 goroutine 在发。
type dispatchState struct {
	mu       sync.Mutex
	busy     map[int64]bool
	stopping bool
	wg       sync.WaitGroup
}

func (d *dispatchState) stop() {
	d.mu.Lock()
	d.stopping = true
	d.mu.Unlock()
}

func (d *dispatchState) isStopping() bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.stopping
}

// claimChannel 占住渠道（同一个渠道同时只有一个 goroutine 在发）。正在退出、已被占住时返回 false。
func (d *dispatchState) claimChannel(id int64) bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.stopping || d.busy[id] {
		return false
	}
	if d.busy == nil {
		d.busy = map[int64]bool{}
	}
	d.busy[id] = true
	d.wg.Add(1)
	return true
}

func (d *dispatchState) release(id int64) {
	d.mu.Lock()
	delete(d.busy, id)
	d.mu.Unlock()
	d.wg.Done()
}

// DeliverDue 把现在到期的通知发出去，等这一批发完再返回（后台的发送 goroutine 平时做的就是这件事；测试里直接调）。
func (s *Service) DeliverDue(ctx context.Context) {
	for _, done := range s.dispatchDue(ctx) {
		<-done
	}
}

// dispatchDue 处理过期和安静时段，给有到期记录、还没人在发的渠道各起一个 goroutine，返回它们结束的信号。
func (s *Service) dispatchDue(ctx context.Context) []<-chan struct{} {
	now := s.now()
	st, err := loadSettingsIn(ctx, s.DB)
	if err != nil {
		if ctx.Err() == nil {
			s.logs.error(s.log(), "dispatch", "通知：读取设置出错", err)
		}
		return nil
	}
	// QQ 渠道存着的（held）有效期另算（QQHeldTTL）；正被一条 QQ 回复占着的、结果待核的不在这里过期（回复的结果、人的核实说了算）。
	if _, err := s.DB.ExecContext(ctx,
		`UPDATE notify_deliveries SET status = 'expired', note = CASE WHEN status = 'held' THEN ? ELSE ? END
		 WHERE status IN ('pending', 'held') AND expires_at <= ? AND qq_reply_id IS NULL AND needs_review = 0`,
		noteQQExpired, fmt.Sprintf("超过 %d 小时未发出", int(DeliveryTTL/time.Hour)), now.Unix()); err != nil {
		if ctx.Err() == nil {
			s.logs.error(s.log(), "dispatch", "通知：整理送达记录出错", err)
		}
		return nil
	}
	// 不再往外发的种类升级前排着的：记成过期，不发（见 retireLeftovers）。
	if err := retireLeftovers(ctx, s.DB); err != nil {
		if ctx.Err() == nil {
			s.logs.error(s.log(), "dispatch", "通知：整理送达记录出错", err)
		}
		return nil
	}
	quietEnd, quiet := st.quietUntil(now)
	if quiet {
		note := fmt.Sprintf("安静时段 %02d:00–%02d:00，%s 发送", st.QuietFromHour, st.QuietToHour, hhmm(quietEnd.Unix()))
		if _, err := s.DB.ExecContext(ctx,
			`UPDATE notify_deliveries SET next_attempt_at = ?, note = ?
			 WHERE status = 'pending' AND manual = 0 AND next_attempt_at < ?`,
			quietEnd.Unix(), note, quietEnd.Unix()); err != nil {
			if ctx.Err() == nil {
				s.logs.error(s.log(), "dispatch", "通知：整理送达记录出错", err)
			}
			return nil
		}
	}
	query := `SELECT DISTINCT d.channel_id FROM notify_deliveries d JOIN notify_channels c ON c.id = d.channel_id
	          WHERE d.status = 'pending' AND d.next_attempt_at <= ? AND c.is_active = 1`
	if quiet {
		query += ` AND d.manual = 1`
	}
	rows, err := s.DB.QueryContext(ctx, query, now.Unix())
	if err != nil {
		if ctx.Err() == nil {
			s.logs.error(s.log(), "dispatch", "通知：读取送达记录出错", err)
		}
		return nil
	}
	var channels []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return nil
		}
		channels = append(channels, id)
	}
	rows.Close()
	var done []<-chan struct{}
	for _, id := range channels {
		if !s.disp.claimChannel(id) {
			continue
		}
		ch := make(chan struct{})
		done = append(done, ch)
		go func() {
			defer close(ch)
			defer s.disp.release(id)
			// 兜底：这个渠道这一轮不发了（正在发的那条留在 sending，下次启动改回 pending）；别的渠道、下一轮照常。
			s.guard("发送循环", func() { s.work(ctx, id) })
		}()
	}
	return done
}

// work 一条一条地发渠道 channelID 上到期的记录，直到发完、或者服务要退出。
func (s *Service) work(ctx context.Context, channelID int64) {
	keep := context.WithoutCancel(ctx)
	for {
		if ctx.Err() != nil || s.disp.isStopping() {
			return
		}
		d, ok, err := s.claim(keep, channelID)
		if err != nil {
			s.logs.error(s.log(), "claim", "通知：读取送达记录出错", err)
			return
		}
		if !ok {
			return
		}
		// 兜底：标成 sending 之后、发出去之前（读通知、读渠道、解开凭据……）panic 了，这一条记成失败、不再自动重试
		// （重试只会再 panic 一次），不能一直停在 sending；这个渠道接着发下一条。
		if !s.guard("处理一条送达记录", func() { s.deliver(keep, d) }) {
			s.abandon(keep, d)
		}
		if gap := s.sendGap(); gap > 0 {
			t := time.NewTimer(gap)
			select {
			case <-ctx.Done():
				t.Stop()
				return
			case <-t.C:
			}
		}
	}
}

// claimed 是标成 sending、轮到要发的一条送达记录。
type claimed struct {
	notificationID int64
	channelID      int64
	attempts       int
}

// claim 取渠道上最早到期的一条记录并标成 sending。安静时段里只取手动重发的。
//
// 同一个渠道同时只有一个 goroutine 在发（claimChannel），它取下一条时，这个渠道上不该还有 sending 的记录：有的话是
// 之前标成 sending 以后出了问题没能记下结果（记结果、放回去时库出错）留下的，改回 pending 重发（宁可重复一条，不丢），
// 不让它一直停在 sending。
func (s *Service) claim(ctx context.Context, channelID int64) (claimed, bool, error) {
	now := s.now()
	st, err := loadSettingsIn(ctx, s.DB)
	if err != nil {
		return claimed{}, false, err
	}
	_, quiet := st.quietUntil(now)
	var d claimed
	found := false
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var active bool
		err := tx.QueryRowContext(ctx, `SELECT is_active FROM notify_channels WHERE id = ?`, channelID).Scan(&active)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && !active) {
			return nil // 渠道刚被删掉或停用了
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx,
			`UPDATE notify_deliveries SET status = 'pending', next_attempt_at = MIN(COALESCE(next_attempt_at, ?), ?), note = ?
			 WHERE channel_id = ? AND status = 'sending'`, now.Unix(), now.Unix(), noteStaleSending, channelID); err != nil {
			return err
		}
		query := `SELECT notification_id, attempts FROM notify_deliveries
		          WHERE channel_id = ? AND status = 'pending' AND next_attempt_at <= ?`
		if quiet {
			query += ` AND manual = 1`
		}
		err = tx.QueryRowContext(ctx, query+` ORDER BY next_attempt_at, notification_id LIMIT 1`, channelID, now.Unix()).
			Scan(&d.notificationID, &d.attempts)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		d.channelID = channelID
		res, err := tx.ExecContext(ctx,
			`UPDATE notify_deliveries SET status = 'sending', last_attempt_at = ?
			 WHERE notification_id = ? AND channel_id = ? AND status = 'pending'`, now.Unix(), d.notificationID, channelID)
		if err != nil {
			return err
		}
		n, err := res.RowsAffected()
		found = err == nil && n == 1
		return err
	})
	return d, found, err
}

// deliver 发一条标成 sending 的记录，记下结果。发送用自己的超时，不随服务退出取消。
func (s *Service) deliver(ctx context.Context, d claimed) {
	var n Notification
	var payload string
	err := s.DB.QueryRowContext(ctx, `SELECT id, kind, category, audience, payload, created_at FROM notifications WHERE id = ?`,
		d.notificationID).Scan(&n.ID, &n.Kind, &n.Category, &n.Audience, &payload, &n.CreatedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return // 通知刚被清理掉了，送达记录跟着没了
	}
	if err != nil {
		s.unclaim(ctx, d)
		s.logs.error(s.log(), "deliver", "通知：读取通知出错", err)
		return
	}
	ch, err := loadChannel(ctx, s.DB, d.channelID)
	if err != nil {
		s.unclaim(ctx, d)
		return
	}
	var sendErr error
	if n.Items, err = decodePayload(payload); err != nil {
		sendErr = &SendError{Code: "bad_request", Reason: "通知内容无法解析"}
	} else if snd, err := s.sender(ch); err != nil {
		sendErr = err
	} else if !snd.Supports(n.Audience) {
		sendErr = &SendError{Code: "unsupported_audience", Reason: "渠道不支持此收件人"}
	} else {
		sctx, cancel := context.WithTimeout(ctx, s.sendTimeout()+5*time.Second)
		// 排版、发送这一条时 panic（多半是哪段外部文字触发了 bug）：这一条在这个渠道上记成失败、不再自动重试
		// （重试只会再 panic 一次），可以手动重发；别的照常发。
		if !s.guard("发送一条通知", func() { sendErr = snd.Send(sctx, Render(n, s.PublicOrigin), n.Audience) }) {
			sendErr = &SendError{Code: "bad_request", Reason: reasonProgram}
		}
		cancel()
	}
	s.record(ctx, d, n.Kind, ch.name, sendErr)
}

// unclaim 把没发成（本地出了问题）的记录放回去，下一轮再发。放回去也失败时，下次取这个渠道的记录时改回 pending（见 claim）。
func (s *Service) unclaim(ctx context.Context, d claimed) {
	_, _ = s.DB.ExecContext(ctx, `UPDATE notify_deliveries SET status = 'pending' WHERE notification_id = ? AND channel_id = ? AND status = 'sending'`,
		d.notificationID, d.channelID)
}

// abandon 把处理时 panic 了的那一条（还停在 sending）记成失败、不再自动重试，可以手动重发。
func (s *Service) abandon(ctx context.Context, d claimed) {
	_, err := s.DB.ExecContext(ctx,
		`UPDATE notify_deliveries SET status = 'failed', attempts = attempts + 1, last_attempt_at = ?, last_error = ?, note = ?, manual = 0
		 WHERE notification_id = ? AND channel_id = ? AND status = 'sending'`,
		s.now().Unix(), reasonProgram, noteNoRetry, d.notificationID, d.channelID)
	if err != nil {
		s.logs.error(s.log(), "record", "通知：记录发送结果出错", err)
	}
}

// record 记下一次发送的结果（见文件开头）。
func (s *Service) record(ctx context.Context, d claimed, kind, channelName string, sendErr error) {
	now := s.now().Unix()
	attempts := d.attempts + 1
	var err error
	if sendErr == nil {
		_, err = s.DB.ExecContext(ctx,
			`UPDATE notify_deliveries SET status = 'sent', attempts = ?, sent_at = ?, last_error = NULL, note = NULL, manual = 0
			 WHERE notification_id = ? AND channel_id = ?`, attempts, now, d.notificationID, d.channelID)
	} else {
		se := asSendError(sendErr)
		status, next, note := "failed", sql.NullInt64{}, sql.NullString{}
		switch {
		case se.Hold:
			status, note = "held", sql.NullString{String: noteHeld, Valid: true}
		case se.Retry && attempts < MaxAttempts:
			wait := max(retryDelay(attempts), se.After)
			status, next = "pending", sql.NullInt64{Int64: now + int64(wait/time.Second), Valid: true}
		case se.Retry:
			note = sql.NullString{String: fmt.Sprintf("发送 %d 次未成功，不再自动重试", attempts), Valid: true}
		default:
			note = sql.NullString{String: noteNoRetry, Valid: true}
		}
		_, err = s.DB.ExecContext(ctx,
			`UPDATE notify_deliveries SET status = ?, attempts = ?, next_attempt_at = COALESCE(?, next_attempt_at), last_error = ?,
			        note = ?, manual = 0
			 WHERE notification_id = ? AND channel_id = ?`, status, attempts, next, se.Reason, note, d.notificationID, d.channelID)
		s.log().Warn("通知发送失败", "channel", channelName, "kind", kind, "notification", d.notificationID, "attempt", attempts,
			"status", status, "reason", se.Reason)
	}
	if err != nil {
		s.logs.error(s.log(), "record", "通知：记录发送结果出错", err)
	}
}

// resetSending 把上次进程退出时还标着 sending 的记录改回 pending（不知道发没发出去，宁可重发一次也不丢）。
func (s *Service) resetSending(ctx context.Context) (int64, error) {
	res, err := s.DB.ExecContext(ctx,
		`UPDATE notify_deliveries SET status = 'pending', next_attempt_at = ?, note = ? WHERE status = 'sending'`,
		s.now().Unix(), noteRestarted)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}
