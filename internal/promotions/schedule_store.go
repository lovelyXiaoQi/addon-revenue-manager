package promotions

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strconv"
	"time"

	"arris/internal/bjtime"
	"arris/internal/db"
)

func loadSchedule(ctx context.Context, q db.Querier, account int64) (schedule, error) {
	var cfg schedule
	v := &cfg.view
	v.AccountID = account
	v.Materials = []VersionGrant{}
	v.Slots = []Slot{}
	var raw string
	err := q.QueryRowContext(ctx, `SELECT revision,developer,enabled,rule_version,end_time,through_day,materials,recent_hash,repeat_hash,
		coalesce(approved_by,0),approved_at,reason FROM promotion_schedules WHERE account_id=?`, account).
		Scan(&v.Revision, &cfg.developer, &v.Enabled, &cfg.ruleVersion, &v.EndTime, &v.Through, &raw, &cfg.recentHash, &cfg.repeatHash, &cfg.user, &v.ApprovedAt, &v.Reason)
	if err == nil {
		if err = json.Unmarshal([]byte(raw), &v.Materials); err != nil {
			return cfg, err
		}
		v.AcceptRecent = cfg.recentHash != ""
		v.AcceptRepeat = cfg.repeatHash != ""
	} else if !errors.Is(err, sql.ErrNoRows) {
		return cfg, err
	}
	v.Rule, err = ruleFor(ctx, q, account)
	return cfg, err
}

func scheduleBase(ctx context.Context, q db.Querier, account int64, in ScheduleInput) (Rule, developer, error) {
	dev, err := developerOf(ctx, q, account)
	if err != nil {
		return Rule{}, dev, err
	}
	if dev.block != "" {
		return Rule{}, dev, stopped(dev.block)
	}
	cfg, err := loadSchedule(ctx, q, account)
	if err != nil {
		return Rule{}, dev, err
	}
	if cfg.view.Revision != in.Revision || cfg.view.Rule.Version != in.Rule.Version {
		return Rule{}, dev, conflict()
	}
	var other bool
	if err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM promotion_schedules WHERE developer=? AND account_id<>? AND enabled=1)`, dev.key, account).Scan(&other); err != nil {
		return Rule{}, dev, err
	}
	if other {
		return Rule{}, dev, stopped("该开发者已有另一个启用的自动排期")
	}
	return cfg.view.Rule, dev, nil
}

// Schedule 返回本地排期及历史进度，查看页面不改变调度状态或重新抽签。
func (s *Sender) Schedule(ctx context.Context, account int64) (ScheduleView, error) {
	var out ScheduleView
	err := db.ReadTx(ctx, s.store.DB, func(tx *sql.Tx) error {
		cfg, err := loadSchedule(ctx, tx, account)
		if err != nil {
			return err
		}
		out = cfg.view
		if out.Revision == 0 {
			return nil
		}
		now := s.store.Now()
		monday := mondayOf(now)
		rows, err := tx.QueryContext(ctx, `SELECT s.execution_week,s.ordinal,s.display_week,s.run_at,s.end_at,
			COALESCE(o.state,s.state),COALESCE(o.reason,s.reason),COALESCE(o.id,''),COALESCE(o.component_id,0),COALESCE(o.item_name,''),COALESCE(o.version,0),
			COALESCE(o.automatic=0,0),COALESCE(o.sent_at,0),
			COALESCE(`+retryableSlot+` AND s.revision=? AND s.end_at>?,0)
			FROM promotion_slots s LEFT JOIN promotion_applications o ON o.id=s.operation_id
			WHERE s.account_id=? AND s.execution_week>=? AND (s.revision=? OR s.operation_id IS NOT NULL OR s.state IN ('skipped','missed'))
			ORDER BY s.run_at,s.ordinal`, out.Revision, now.Unix(), account, monday.AddDays(-7).Start().Unix(), out.Revision)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var v Slot
			if err = rows.Scan(&v.Week, &v.Ordinal, &v.Start, &v.RunAt, &v.EndAt, &v.State, &v.Reason, &v.OperationID, &v.ComponentID, &v.Name, &v.Version, &v.Manual, &v.SentAt, &v.Retryable); err != nil {
				return err
			}
			out.Slots = append(out.Slots, v)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Sender) Enable(ctx context.Context, a Operator, account int64, consent ScheduleApproval) (ScheduleView, error) {
	var t scheduleTicket
	if !consent.Confirmed {
		return ScheduleView{}, badInput("请核对自动申请范围")
	}
	raw, err := s.box.Decrypt(consent.Ticket, schedulePurpose)
	if err != nil || json.Unmarshal(raw, &t) != nil || t.Actor != a.UserID || t.Account != account || len(t.Slots) == 0 ||
		(consent.Recent && t.RecentHash == "") || (consent.Repeat && t.RepeatHash != digest([]byte(repeatWarning))) {
		return ScheduleView{}, expired()
	}
	if !consent.Recent {
		t.RecentHash = ""
	}
	if !consent.Repeat {
		t.RepeatHash = ""
	}
	err = db.Tx(ctx, s.store.DB, func(tx *sql.Tx) error {
		if err := a.Authorize(ctx, tx); err != nil {
			return err
		}
		now := s.store.Now()
		if t.Expires <= now.Unix() || t.Slots[0].RunAt <= now.Unix() {
			return expired()
		}
		in := t.Input
		if err := in.validate(now); err != nil {
			return err
		}
		current, d, err := scheduleBase(ctx, tx, account, in)
		if err != nil {
			return err
		}
		if d.key != t.Developer || d.label != t.Label {
			return expired()
		}
		list, err := entries(ctx, tx, Editor{All: true}, account, 0, 0)
		if err != nil {
			return err
		}
		if err = reviewMaterials(list, in, t.Slots); err != nil {
			return err
		}
		if current != in.Rule {
			if err = s.store.saveRuleIn(ctx, tx, a.UserID, account, &in.Rule); err != nil {
				return err
			}
		}
		revision := in.Revision + 1
		versions, err := json.Marshal(in.Materials)
		if err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO promotion_schedules(account_id,revision,developer,enabled,rule_version,end_time,through_day,materials,
			recent_hash,repeat_hash,approved_by,approved_at,updated_at,reason) VALUES(?,?,?,1,?,?,?,?,?,?,?,?,?,'')
			ON CONFLICT(account_id) DO UPDATE SET revision=excluded.revision,developer=excluded.developer,enabled=1,
			rule_version=excluded.rule_version,end_time=excluded.end_time,through_day=excluded.through_day,materials=excluded.materials,
			recent_hash=excluded.recent_hash,repeat_hash=excluded.repeat_hash,approved_by=excluded.approved_by,approved_at=excluded.approved_at,
			updated_at=excluded.updated_at,reason=''`, account, revision, d.key, in.Rule.Version, in.EndTime, in.Through, string(versions), t.RecentHash, t.RepeatHash, a.UserID, now.Unix(), now.Unix())
		if err != nil {
			return err
		}
		if err = cancelFuture(ctx, tx, account, now, "排期已更新"); err != nil {
			return err
		}
		add, err := tx.PrepareContext(ctx, `INSERT INTO promotion_slots(developer,execution_week,ordinal,account_id,revision,display_week,run_at,end_at,state,updated_at)
			VALUES(?,?,?,?,?,?,?,?,'scheduled',?) ON CONFLICT(developer,execution_week,ordinal) DO UPDATE SET
			account_id=excluded.account_id,revision=excluded.revision,display_week=excluded.display_week,run_at=excluded.run_at,end_at=excluded.end_at,
			state='scheduled',reason='',updated_at=excluded.updated_at WHERE promotion_slots.state IN ('cancelled','missed') AND promotion_slots.operation_id IS NULL`)
		if err != nil {
			return err
		}
		defer add.Close()
		for _, slot := range t.Slots {
			result, err := add.ExecContext(ctx, d.key, slot.Week, slot.Ordinal, account, revision, slot.Start, slot.RunAt, slot.EndAt, now.Unix())
			if err != nil {
				return err
			}
			if n, err := result.RowsAffected(); err != nil || n != 1 {
				return conflict()
			}
		}
		return s.store.Audit(ctx, tx, "promotions.schedule_enabled", strconv.FormatInt(account, 10), map[string]any{
			"version": revision, "weekly_cap": in.Rule.WeeklyCap, "lead_weeks": in.Rule.LeadWeeks, "weekday": in.Rule.Weekday,
			"run_time": in.Rule.RunTime, "end_time": in.EndTime, "through": in.Through, "grants": in.Materials,
			"accept_recent": consent.Recent, "accept_repeat": consent.Repeat,
		})
	})
	if err != nil {
		return ScheduleView{}, err
	}
	return s.Schedule(ctx, account)
}

func cancelFuture(ctx context.Context, tx *sql.Tx, account int64, now time.Time, why string) error {
	_, err := tx.ExecContext(ctx, `UPDATE promotion_slots SET state='cancelled',reason=?,updated_at=?
		WHERE account_id=? AND state IN ('scheduled','checking')`, why, now.Unix(), account)
	return err
}

func (s *Store) pauseIn(ctx context.Context, tx *sql.Tx, account int64, why string) error {
	now := s.Now()
	r, err := tx.ExecContext(ctx, `UPDATE promotion_schedules SET enabled=0,revision=revision+1,reason=?,updated_at=? WHERE account_id=? AND enabled=1`, why, now.Unix(), account)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n == 0 {
		return err
	}
	if err = cancelFuture(ctx, tx, account, now, why); err != nil {
		return err
	}
	return s.Audit(ctx, tx, "promotions.schedule_paused", strconv.FormatInt(account, 10), map[string]any{"reason": why})
}

// Pause 的 account=0 只由专门的全局停用接口传入。
func (s *Sender) Pause(ctx context.Context, account int64) error {
	return db.Tx(ctx, s.store.DB, func(tx *sql.Tx) error {
		if account > 0 {
			return s.store.pauseIn(ctx, tx, account, "已手动暂停")
		}
		ids, err := enabledAccounts(ctx, tx)
		if err != nil {
			return err
		}
		for _, id := range ids {
			if err = s.store.pauseIn(ctx, tx, id, "已暂停全部账号"); err != nil {
				return err
			}
		}
		return nil
	})
}

func enabledAccounts(ctx context.Context, q db.Querier) ([]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT account_id FROM promotion_schedules WHERE enabled=1 ORDER BY account_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err = rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

func remainingGrant(cfg schedule, now time.Time) bool {
	return cfg.view.Enabled && cfg.view.Through >= string(bjtime.Of(now))
}
