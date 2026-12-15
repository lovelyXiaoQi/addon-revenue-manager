package promotions

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"strconv"
	"time"

	"arris/internal/apperr"
	"arris/internal/db"
)

// dispatch 绑定一个开发者、一个执行周的一个时段。占用和关联申请分别在短事务中完成。
type dispatch struct {
	cfg       schedule
	slot      Slot
	store     *Store
	check     GrantCheck
	opID      string
	component int64
	version   int64
}

func (j *dispatch) link(ctx context.Context, tx *sql.Tx, op operation, now int64) error {
	r, err := tx.ExecContext(ctx, `UPDATE promotion_slots SET state='linked',operation_id=?,updated_at=?
		WHERE developer=? AND execution_week=? AND ordinal=? AND state='checking' AND revision=? AND account_id=?`,
		op.ID, now, op.Developer, j.slot.Week, j.slot.Ordinal, j.cfg.view.Revision, op.AccountID)
	if err != nil {
		return err
	}
	if n, err := r.RowsAffected(); err != nil || n != 1 {
		return conflict()
	}
	return nil
}

func validateGrant(ctx context.Context, q db.Querier, cfg schedule, check GrantCheck, now time.Time) error {
	if !remainingGrant(cfg, now) {
		return stopped("授权已到期")
	}
	if cfg.ruleVersion != cfg.view.Rule.Version {
		return stopped("排期规则已变更")
	}
	if cfg.user == 0 || check == nil {
		return stopped("授权人已失效")
	}
	if err := check(ctx, q, cfg.user); err != nil {
		return err
	}
	d, err := developerOf(ctx, q, cfg.view.AccountID)
	if err != nil {
		return err
	}
	if d.block != "" || cfg.developer != d.key {
		return stopped("开发者身份已变化或重复绑定")
	}
	return nil
}

func lastSent(ctx context.Context, q db.Querier, dev, except string) (int64, error) {
	var sent int64
	// 立即申请也占用对应排期。下一件定时任务仍从实际发送时刻起留足间隔。
	err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(sent_at),0) FROM promotion_applications a
		WHERE developer=? AND id<>? AND (automatic=1 OR EXISTS(SELECT 1 FROM promotion_slots s WHERE s.operation_id=a.id))`, dev, except).Scan(&sent)
	return sent, err
}

func (j *dispatch) authorize(ctx context.Context, q db.Querier) error {
	now := j.store.Now()
	cfg, err := loadSchedule(ctx, q, j.cfg.view.AccountID)
	if err != nil {
		return err
	}
	if cfg.view.Revision != j.cfg.view.Revision || cfg.user != j.cfg.user || cfg.developer != j.cfg.developer ||
		now.Unix() < j.slot.RunAt || now.Unix() >= j.slot.EndAt || approvedVersions(cfg.view.Materials)[j.component] != j.version || j.version == 0 {
		return expired()
	}
	if err = validateGrant(ctx, q, cfg, j.check, now); err != nil {
		return err
	}
	var good bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM promotion_slots WHERE developer=? AND execution_week=? AND ordinal=?
		AND account_id=? AND revision=? AND display_week=? AND (state='checking' OR (state='linked' AND operation_id=?)))`,
		cfg.developer, j.slot.Week, j.slot.Ordinal, cfg.view.AccountID, cfg.view.Revision, j.slot.Start, j.opID).Scan(&good)
	if err != nil {
		return err
	}
	if !good {
		return expired()
	}
	last, err := lastSent(ctx, q, cfg.developer, j.opID)
	if err != nil {
		return err
	}
	if now.Unix()-last < int64(minimumGap/time.Second) {
		return stopped("与上一件排期申请间隔不足 15 分钟")
	}
	return nil
}

// takeSlot 不在事务内访问网易。错过截止时间的时段直接结束，其他账号可以同时推进。
func (s *Sender) takeSlot(ctx context.Context, account int64, check GrantCheck) (*dispatch, error) {
	var job *dispatch
	err := db.Tx(ctx, s.store.DB, func(tx *sql.Tx) error {
		cfg, err := loadSchedule(ctx, tx, account)
		if err != nil || !cfg.view.Enabled {
			return err
		}
		now := s.store.Now()
		if err := validateGrant(ctx, tx, cfg, check, now); err != nil {
			if e, ok := apperr.As(err); ok {
				reason := "授权人或开发者账号已失效"
				if e.Code == "promotion_not_ready" {
					reason = e.Message
				}
				return s.store.pauseIn(ctx, tx, account, reason)
			}
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE promotion_slots SET state='missed',reason='已错过时段，不补发',updated_at=?
			WHERE account_id=? AND state='scheduled' AND end_at<=?`, now.Unix(), account, now.Unix())
		if err != nil {
			return err
		}
		var slot Slot
		err = tx.QueryRowContext(ctx, `SELECT execution_week,ordinal,display_week,run_at,end_at FROM promotion_slots
			WHERE account_id=? AND revision=? AND state='scheduled' AND run_at<=? AND end_at>? ORDER BY run_at LIMIT 1`,
			account, cfg.view.Revision, now.Unix(), now.Unix()).Scan(&slot.Week, &slot.Ordinal, &slot.Start, &slot.RunAt, &slot.EndAt)
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		var held bool
		err = tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM promotion_applications WHERE developer=? AND state NOT IN ('failed','done','cancelled'))
			OR EXISTS(SELECT 1 FROM promotion_slots WHERE developer=? AND state='checking')`, cfg.developer, cfg.developer).Scan(&held)
		if err != nil || held {
			return err
		}
		last, err := lastSent(ctx, tx, cfg.developer, "")
		if err != nil {
			return err
		}
		if now.Unix()-last < int64(minimumGap/time.Second) {
			return nil
		}
		r, err := tx.ExecContext(ctx, `UPDATE promotion_slots SET state='checking',updated_at=? WHERE developer=? AND execution_week=? AND ordinal=? AND state='scheduled' AND revision=? AND account_id=?`,
			now.Unix(), cfg.developer, slot.Week, slot.Ordinal, cfg.view.Revision, account)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return conflict()
		}
		job = &dispatch{cfg: cfg, slot: slot, store: s.store, check: check}
		return nil
	})
	return job, err
}

func (j *dispatch) skip(ctx context.Context, reason string) error {
	return db.Tx(ctx, j.store.DB, func(tx *sql.Tx) error {
		r, err := tx.ExecContext(ctx, `UPDATE promotion_slots SET state='skipped',reason=?,updated_at=? WHERE developer=? AND execution_week=?
			AND ordinal=? AND state='checking' AND revision=? AND account_id=?`, reason, j.store.Now().Unix(), j.cfg.developer, j.slot.Week, j.slot.Ordinal, j.cfg.view.Revision, j.cfg.view.AccountID)
		if err != nil {
			return err
		}
		if n, err := r.RowsAffected(); err != nil || n != 1 {
			return err
		}
		return j.store.Audit(ctx, tx, "promotions.slot_skipped", strconv.FormatInt(j.cfg.view.AccountID, 10),
			map[string]any{"reason": reason, "start_time": j.slot.Start, "run_at": j.slot.RunAt})
	})
}

// selectAutomatic 仅从批准过的版本中选一件。人工申请、过期、换版及同周已尝试的组件都不会再排。
func (s *Sender) selectAutomatic(ctx context.Context, j *dispatch, e evidence) (operation, string, error) {
	var chosen operation
	var reason string
	err := db.ReadTx(ctx, s.store.DB, func(tx *sql.Tx) error {
		account := j.cfg.view.AccountID
		plans, _, _, err := plansIn(ctx, tx, account, e.snapshot, s.store.Now(), "")
		if err != nil {
			return err
		}
		tried := map[int64]bool{}
		rows, err := tx.QueryContext(ctx, `SELECT o.component_id FROM promotion_slots slot JOIN promotion_applications o ON o.id=slot.operation_id
			WHERE slot.developer=? AND (slot.execution_week=? OR slot.display_week=?)`, j.cfg.developer, j.slot.Week, j.slot.Start)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id int64
			if err = rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			tried[id] = true
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		for _, plan := range plans.Plans {
			if plan.Start != j.slot.Start {
				continue
			}
			if plan.Blocked != "" {
				reason = "该展示周尚未开放或资格待核实"
				return nil
			}
			if plan.Capacity == nil || *plan.Capacity <= 0 || len(tried) >= j.cfg.view.Rule.WeeklyCap {
				reason = "本周名额已用完"
				return nil
			}
			if plan.Recent && (e.gate.Tip == "" || j.cfg.recentHash != digest([]byte(e.gate.Tip))) {
				reason = "近期申请提示尚未授权或有变化，请重新核对"
				return nil
			}
			row, ok := chooseRow(plan, approvedVersions(j.cfg.view.Materials), tried)
			if !ok {
				reason = "没有符合条件且已授权的素材版本"
				return nil
			}
			target := Target{ComponentID: row.ComponentID, Version: row.Version, Start: j.slot.Start}
			p, err := s.assess(ctx, tx, account, target, e, "", true)
			if err != nil {
				return err
			}
			chosen = p.op
			chosen.Automatic = true
			var id [16]byte
			_, _ = rand.Read(id[:])
			chosen.ID = hex.EncodeToString(id[:])
			chosen.Expires = min(j.slot.EndAt, s.store.Now().Add(reviewTTL).Unix())
			j.opID, j.component, j.version = chosen.ID, chosen.ComponentID, chosen.Version
			return nil
		}
		reason = "目标展示周尚未开放"
		return nil
	})
	return chosen, reason, err
}

func (s *Sender) dispatch(ctx context.Context, j *dispatch, remote Gateway) {
	defer s.wg.Done()
	ctx, cancel := context.WithTimeout(context.WithValue(ctx, scheduledKey{}, true), 8*time.Minute)
	stop := context.AfterFunc(s.life, cancel)
	defer stop()
	defer cancel()
	var op operation
	reason := "申请条件核对失败"
	var err error
	s.guard.Run(s.log, "每周推广位", func() {
		var e evidence
		e, err = s.read(ctx, remote, j.cfg.view.AccountID, j.slot.Start)
		if err != nil {
			reason = stopReason(err)
			return
		}
		var candidate operation
		candidate, reason, err = s.selectAutomatic(ctx, j, e)
		if err != nil || reason != "" {
			return
		}
		a := Operator{UserID: j.cfg.user, Authorize: j.authorize, Remote: remote, job: j}
		var launch bool
		op, launch, err = s.claim(ctx, a, ticket{Actor: a.UserID, Op: candidate})
		if err != nil || !launch {
			op = operation{}
			return
		}
		err = s.execute(ctx, a, &op)
	})
	save, done := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer done()
	if op.ID != "" {
		err = s.interrupt(save, &op)
	} else {
		if reason == "" {
			reason = stopReason(err)
		}
		err = j.skip(save, reason)
	}
	if err != nil {
		s.log.Error("自动推广位进度未能保存", "account_id", j.cfg.view.AccountID)
	}
}

// RunDue 每个开发者一次只派发一个时段。全程使用现有 Sender 的等待与关停机制。
func (s *Sender) RunDue(ctx context.Context, remote Gateway, check GrantCheck) error {
	ids, err := enabledAccounts(ctx, s.store.DB)
	if err != nil {
		return err
	}
	var result error
	for _, id := range ids {
		if err := s.begin(); err != nil {
			return err
		}
		j, err := s.takeSlot(ctx, id, check)
		if err != nil || j == nil {
			s.wg.Done()
			result = errors.Join(result, err)
			continue
		}
		go s.dispatch(ctx, j, remote)
	}
	return result
}

func (s *Sender) RunSchedules(ctx context.Context, remote Gateway, check GrantCheck) {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil || s.life.Err() != nil {
			return
		}
		s.guard.Run(s.log, "检查每周推广位排期", func() {
			if err := s.RunDue(ctx, remote, check); err != nil && ctx.Err() == nil && s.life.Err() == nil {
				s.log.Error("检查推广位排期失败")
			}
		})
		select {
		case <-ctx.Done():
			return
		case <-s.life.Done():
			return
		case <-ticker.C:
		}
	}
}
