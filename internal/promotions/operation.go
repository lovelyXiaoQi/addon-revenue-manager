package promotions

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"arris/internal/apperr"
	"arris/internal/db"
)

const opColumns = `id,account_id,component_id,version,item_id,item_name,start_time,state,reason,attempt,remote_id,
	expires_at,created_at,updated_at,sent_at,developer,fingerprint,rule_version,recent,repeat_pending,image_url,request_digest,baseline_ids,receipt_conflict,automatic,
	CASE WHEN automatic=0 THEN COALESCE((SELECT run_at FROM promotion_slots WHERE operation_id=promotion_applications.id),0) ELSE 0 END`

func scanOperation(row interface{ Scan(...any) error }) (operation, error) {
	var op operation
	err := row.Scan(&op.ID, &op.AccountID, &op.ComponentID, &op.Version, &op.ItemID, &op.Name, &op.Start,
		&op.State, &op.Reason, &op.Attempt, &op.RemoteID, &op.Expires, &op.Created, &op.Updated, &op.Sent,
		&op.Developer, &op.Fingerprint, &op.RuleVersion, &op.Recent, &op.RepeatPending, &op.ImageURL, &op.RequestDigest, &op.Baseline, &op.Conflict, &op.Automatic, &op.ScheduledAt)
	if op.State == "unknown" && op.Sent > 0 && op.RemoteID == "" && !op.RepeatPending && !op.Conflict {
		op.ReleaseAt = op.Sent + int64(resolveDelay/time.Second)
	}
	return op, err
}

func operationIn(ctx context.Context, q db.Querier, account int64, id string) (operation, error) {
	op, err := scanOperation(q.QueryRowContext(ctx, `SELECT `+opColumns+` FROM promotion_applications WHERE account_id=? AND id=?`, account, id))
	if errors.Is(err, sql.ErrNoRows) {
		return op, apperr.NotFound("推广位申请")
	}
	return op, err
}

// List 只返回当前账号的操作摘要。未了结的排在前面，刷新页面后仍能继续核对。
func (s *Sender) List(ctx context.Context, account int64) ([]Operation, error) {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT `+opColumns+` FROM promotion_applications
		WHERE account_id=? ORDER BY state IN ('done','failed','cancelled'),created_at DESC,id DESC LIMIT 30`, account)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Operation{}
	for rows.Next() {
		op, err := scanOperation(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, op.Operation)
	}
	return out, rows.Err()
}

func (s *Sender) record(ctx context.Context, tx *sql.Tx, op operation, action string) error {
	detail := map[string]any{
		"account_id": op.AccountID, "component_id": op.ComponentID, "item_id": op.ItemID, "version": op.Version,
		"start_time": op.Start, "state": op.State, "attempt": op.Attempt, "application_id": op.RemoteID, "automatic": op.Automatic,
	}
	if op.ScheduledAt != 0 {
		detail["run_at"] = op.ScheduledAt
	}
	if op.retryOf != "" {
		detail["retry_of"] = op.retryOf
	}
	return s.store.Audit(ctx, tx, "promotions."+action, op.ID, detail)
}

func (s *Sender) checkTarget(ctx context.Context, tx *sql.Tx, op operation) error {
	d, err := developerOf(ctx, tx, op.AccountID)
	if err != nil {
		return err
	}
	if d.key != op.Developer || d.block != "" || op.Expires <= s.store.Now().Unix() {
		return expired()
	}
	rule, err := ruleFor(ctx, tx, op.AccountID)
	if err != nil {
		return err
	}
	m, err := one(ctx, tx, Editor{All: true}, op.AccountID, op.ComponentID, 0)
	if err != nil {
		return err
	}
	if rule.Version != op.RuleVersion || m.ItemID != op.ItemID || m.Version != op.Version || m.Image == nil || !m.ImageConfirmed {
		return expired()
	}
	return nil
}

// claim 的占位早于取文件凭证。相同核对单重放只返回之前的进度，不重复起任务。
func (s *Sender) claim(ctx context.Context, actor Operator, t ticket) (operation, bool, error) {
	op := t.Op
	launch := false
	err := db.Tx(ctx, s.store.DB, func(tx *sql.Tx) error {
		if err := actor.Authorize(ctx, tx); err != nil {
			return err
		}
		prev, err := operationIn(ctx, tx, op.AccountID, op.ID)
		if err != nil && !apperr.IsNotFound(err) {
			return err
		}
		if err == nil {
			if prev.Fingerprint != op.Fingerprint || prev.Developer != op.Developer {
				return expired()
			}
			op = prev
			if !t.Repeat || prev.State != "confirm" {
				return nil
			}
		} else if t.Repeat {
			return expired()
		}
		if err := s.checkTarget(ctx, tx, op); err != nil {
			return err
		}
		now := s.store.Now().Unix()
		op.State, op.Reason, op.Updated = "checking", "", now
		action := "application_started"
		if t.Repeat {
			if !prev.RepeatPending || prev.Attempt != 1 || prev.ImageURL == "" || prev.Expires != t.Op.Expires {
				return expired()
			}
			if prev.ScheduledAt != 0 {
				if err := s.checkLinkedSlot(ctx, tx, actor, prev); err != nil {
					return err
				}
			}
			op.RepeatPending = false
			action = "application_confirmed"
			_, err = tx.ExecContext(ctx, `UPDATE promotion_applications SET state='checking',reason='',repeat_pending=0,confirmed_by=?,updated_at=? WHERE id=? AND state='confirm'`, actor.UserID, now, op.ID)
		} else {
			var held bool
			err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM promotion_applications WHERE developer=? AND
				(state NOT IN ('done','failed','cancelled') OR (state='done' AND start_time=? AND (component_id=? OR item_id=?))))`, op.Developer, op.Start, op.ComponentID, op.ItemID).Scan(&held)
			if err != nil {
				return err
			}
			if held {
				return stopped("该开发者有未完成的申请，或该组件本周已经申请")
			}
			op.Created = now
			_, err = tx.ExecContext(ctx, `INSERT INTO promotion_applications
				(id,account_id,developer,component_id,version,item_id,item_name,start_time,rule_version,fingerprint,baseline_ids,state,recent,expires_at,started_by,created_at,updated_at,automatic)
				VALUES(?,?,?,?,?,?,?,?,?,?,?,'checking',?,?,?,?,?,?)`, op.ID, op.AccountID, op.Developer, op.ComponentID, op.Version, op.ItemID, op.Name, op.Start,
				op.RuleVersion, op.Fingerprint, op.Baseline, op.Recent, op.Expires, actor.UserID, now, now, op.Automatic)
			if err == nil && actor.job != nil {
				err = actor.job.link(ctx, tx, op, now)
			} else if err == nil && t.Slot != nil {
				err = s.linkPendingSlot(ctx, tx, actor, *t.Slot, op, now)
				action = "application_expedited"
				if t.Slot.RetryID != "" {
					action, op.retryOf = "application_retried", t.Slot.RetryID
				}
			}
		}
		if err != nil {
			return err
		}
		launch = true
		return s.record(ctx, tx, op, action)
	})
	return op, launch && err == nil, err
}

type beforeChange func(*sql.Tx, *operation) error

func (s *Sender) change(ctx context.Context, op *operation, next, reason string, before beforeChange) error {
	var v operation
	err := db.Tx(ctx, s.store.DB, func(tx *sql.Tx) error {
		var err error
		v, err = operationIn(ctx, tx, op.AccountID, op.ID)
		if err != nil {
			return err
		}
		if v.State != op.State || v.Attempt != op.Attempt {
			return stopped("申请进度已更新，请刷新")
		}
		if before != nil {
			if err := before(tx, &v); err != nil {
				return err
			}
		}
		v.State, v.Reason, v.Updated = next, reason, s.store.Now().Unix()
		if next == "failed" || next == "cancelled" || next == "done" || (next == "unknown" && !v.RepeatPending) {
			v.ImageURL = ""
			v.RepeatPending = false
		}
		if next == "done" {
			v.Conflict = false
		}
		_, err = tx.ExecContext(ctx, `UPDATE promotion_applications SET state=?,reason=?,image_url=?,request_digest=?,attempt=?,repeat_pending=?,remote_id=?,
			expires_at=?,sent_at=?,updated_at=?,receipt_conflict=? WHERE id=?`, v.State, v.Reason, v.ImageURL, v.RequestDigest, v.Attempt, v.RepeatPending, v.RemoteID, v.Expires, v.Sent, v.Updated, v.Conflict, v.ID)
		if err != nil {
			return err
		}
		action := "application_progress"
		if next == "checking" && op.State == "verifying" {
			action = "application_confirmed"
		}
		if next == "cancelled" {
			action = "application_cancelled"
		}
		if next == "failed" && op.State == "verifying" {
			action = "application_resolved"
		}
		if v.matchedManually {
			action = "application_matched"
		}
		return s.record(ctx, tx, v, action)
	})
	if err == nil {
		*op = v
	}
	return err
}

// Recover 不会恢复执行。提交意图已落库时只能回查，上传中断时没有发过有效申请。
func (s *Sender) Recover(ctx context.Context) error {
	rows, err := s.store.DB.QueryContext(ctx, `SELECT `+opColumns+` FROM promotion_applications WHERE state IN ('checking','uploading','submitting','verifying')`)
	if err != nil {
		return err
	}
	var todo []operation
	for rows.Next() {
		v, err := scanOperation(rows)
		if err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, v)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return err
	}
	for i := range todo {
		if err := s.interrupt(ctx, &todo[i]); err != nil {
			return err
		}
	}
	_, err = s.store.DB.ExecContext(ctx, `UPDATE promotion_slots SET state='skipped',reason='服务中断，未提交',updated_at=? WHERE state='checking'`, s.store.Now().Unix())
	return err
}

func (s *Sender) interrupt(ctx context.Context, op *operation) error {
	switch op.State {
	case "checking", "uploading":
		return s.change(ctx, op, "failed", "处理已中断，未提交本次申请", nil)
	case "submitting", "verifying":
		return s.change(ctx, op, "unknown", "处理已中断，需核对网易记录", nil)
	}
	return nil
}

func (s *Sender) Cancel(ctx context.Context, a Operator, account int64, id string) (Operation, error) {
	op, err := operationIn(ctx, s.store.DB, account, id)
	if err != nil {
		return Operation{}, err
	}
	if op.State != "confirm" {
		return Operation{}, stopped("只有等待二次确认的申请可以取消")
	}
	err = s.change(ctx, &op, "cancelled", "已取消继续申请", func(tx *sql.Tx, _ *operation) error { return a.Authorize(ctx, tx) })
	return op.Operation, err
}

const resolveDelay = 10 * time.Minute
