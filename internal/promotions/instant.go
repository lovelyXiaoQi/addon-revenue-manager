package promotions

import (
	"context"
	"database/sql"
	"errors"

	"arris/internal/db"
)

// SlotRef 标识用户点中的原排期。核对后随账号、组件、版本和目标周一起封入票据。
type SlotRef struct {
	Week     int64
	Ordinal  int
	Revision int64
	RunAt    int64
	RetryID  string
}

// 只允许重试确定没发过申请的记录。回执未知、网易拒绝或已进入二次确认都不能重试。
// 此条件同时用于展示按钮、生成核对单和提交时的写事务，不依赖历史提示文案。
const retryableSlot = `s.state='linked' AND o.state='failed' AND o.attempt=0 AND o.sent_at=0
	AND o.remote_id='' AND o.request_digest='' AND o.receipt_conflict=0 AND o.repeat_pending=0
	AND o.account_id=s.account_id AND o.developer=s.developer AND o.start_time=s.display_week`

// retrySlotEnd 绑定原作品、版本和展示周。未发送的失败记录保留，不能拿旧票据覆盖后来的操作。
func retrySlotEnd(ctx context.Context, tx *sql.Tx, ref SlotRef, op operation, now int64) (int64, error) {
	var end int64
	err := tx.QueryRowContext(ctx, `SELECT s.end_at FROM promotion_slots s JOIN promotion_applications o ON o.id=s.operation_id
		WHERE `+retryableSlot+` AND s.operation_id=? AND s.developer=? AND s.account_id=? AND s.revision=? AND s.execution_week=?
		AND s.ordinal=? AND s.run_at=? AND s.display_week=? AND s.end_at>?
		AND o.component_id=? AND o.version=? AND o.item_id=? AND o.rule_version=?`,
		ref.RetryID, op.Developer, op.AccountID, ref.Revision, ref.Week, ref.Ordinal, ref.RunAt, op.Start, now,
		op.ComponentID, op.Version, op.ItemID, op.RuleVersion).Scan(&end)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, slotChanged()
	}
	return end, err
}

func slotChanged() error {
	return stopped("时段或预计作品已变化，请刷新排期后重新核对")
}

// 提前申请只放宽开始时间。原排期及操作者的权限、网易账号和素材版本仍须有效。
func (s *Sender) manualSchedule(ctx context.Context, q db.Querier, actor Operator, op operation) (schedule, error) {
	cfg, err := loadSchedule(ctx, q, op.AccountID)
	if err != nil {
		return cfg, err
	}
	if !cfg.view.Enabled || cfg.developer != op.Developer || cfg.ruleVersion != op.RuleVersion ||
		approvedVersions(cfg.view.Materials)[op.ComponentID] != op.Version {
		return cfg, slotChanged()
	}
	if err = validateGrant(ctx, q, cfg, actor.CheckGrant, s.store.Now()); err != nil {
		return cfg, err
	}
	return cfg, nil
}

// checkPendingSlot 按刚读取的两端申请和当前授权版本重算卡片，不能把排序变化后的另一件作品直接发出去。
// 只读核对不会占用任务。确认提交时再在写事务中检查该时段仍可领取。
func (s *Sender) checkPendingSlot(ctx context.Context, tx *sql.Tx, actor Operator, ref SlotRef, p *proposal) error {
	cfg, err := s.manualSchedule(ctx, tx, actor, p.op)
	if err != nil {
		return err
	}
	if ref.Revision != cfg.view.Revision {
		return slotChanged()
	}
	if ref.RetryID != "" {
		// 失败的作品已经绑定，不按其他待执行时段的顺序重新挑选。assess 已复核当前资格、名额和图文。
		p.op.ScheduledAt = ref.RunAt
		p.op.Expires, err = retrySlotEnd(ctx, tx, ref, p.op, s.store.Now().Unix())
		return err
	}
	rows, err := tx.QueryContext(ctx, `SELECT s.execution_week,s.ordinal,s.run_at,s.end_at,s.state,s.display_week,s.revision,s.account_id,
		COALESCE(o.component_id,0) FROM promotion_slots s LEFT JOIN promotion_applications o ON s.operation_id=o.id
		WHERE s.developer=? AND (s.execution_week=? OR s.display_week=?) ORDER BY s.run_at,s.ordinal`, cfg.developer, ref.Week, p.op.Start)
	if err != nil {
		return err
	}
	defer rows.Close()
	now := s.store.Now().Unix()
	tried := map[int64]bool{}
	index := -1
	count := 0
	for rows.Next() {
		var slot Slot
		var revision, account int64
		if err := rows.Scan(&slot.Week, &slot.Ordinal, &slot.RunAt, &slot.EndAt, &slot.State, &slot.Start, &revision, &account, &slot.ComponentID); err != nil {
			return err
		}
		if slot.State == "checking" {
			return stopped("排期正在执行，请稍后刷新")
		}
		if slot.ComponentID > 0 {
			tried[slot.ComponentID] = true
		}
		if account != p.op.AccountID || revision != ref.Revision || slot.Week != ref.Week || slot.Start != p.op.Start || slot.State != "scheduled" || slot.EndAt <= now {
			continue
		}
		if slot.Ordinal == ref.Ordinal && slot.RunAt == ref.RunAt {
			index = count
			p.op.ScheduledAt = slot.RunAt
			p.op.Expires = slot.EndAt
		}
		count++
	}
	if err := rows.Err(); err != nil {
		return err
	}
	if index < 0 || p.plan.Capacity == nil || index >= *p.plan.Capacity || len(tried)+index >= cfg.view.Rule.WeeklyCap {
		return slotChanged()
	}
	scope := approvedVersions(cfg.view.Materials)
	for i := 0; i <= index; i++ {
		row, ok := chooseRow(*p.plan, scope, tried)
		if !ok {
			return slotChanged()
		}
		if i == index && (row.ComponentID != p.op.ComponentID || row.Version != p.op.Version) {
			return slotChanged()
		}
		tried[row.ComponentID] = true
	}
	return nil
}

// linkPendingSlot 与插入申请和审计共用写事务。定时任务、旧页面、双击同时到达时只能有一个领取者。
func (s *Sender) linkPendingSlot(ctx context.Context, tx *sql.Tx, actor Operator, ref SlotRef, op operation, now int64) error {
	cfg, err := s.manualSchedule(ctx, tx, actor, op)
	if err != nil {
		return err
	}
	if op.Automatic || ref.Revision != cfg.view.Revision || ref.RunAt != op.ScheduledAt {
		return slotChanged()
	}
	state := "scheduled"
	var previous any
	if ref.RetryID != "" {
		if _, err := retrySlotEnd(ctx, tx, ref, op, now); err != nil {
			return err
		}
		state, previous = "linked", ref.RetryID
	}
	res, err := tx.ExecContext(ctx, `UPDATE promotion_slots SET state='linked',operation_id=?,updated_at=?
		WHERE developer=? AND account_id=? AND revision=? AND execution_week=? AND ordinal=? AND run_at=? AND display_week=?
		AND end_at>? AND state=? AND operation_id IS ?
		AND NOT EXISTS(SELECT 1 FROM promotion_slots WHERE developer=? AND state='checking')`,
		op.ID, now, op.Developer, op.AccountID, ref.Revision, ref.Week, ref.Ordinal, ref.RunAt, op.Start, now, state, previous, op.Developer)
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil || n != 1 {
		return slotChanged()
	}
	return nil
}

// 领取后若暂停、改授权或撤权，真正上传和写出前仍会停下。已发送的操作仍可独立回查。
func (s *Sender) checkLinkedSlot(ctx context.Context, q db.Querier, actor Operator, op operation) error {
	cfg, err := s.manualSchedule(ctx, q, actor, op)
	if err != nil {
		return err
	}
	var valid bool
	err = q.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM promotion_slots WHERE operation_id=? AND account_id=? AND developer=?
		AND state='linked' AND revision=? AND display_week=? AND run_at=? AND end_at>?)`,
		op.ID, op.AccountID, op.Developer, cfg.view.Revision, op.Start, op.ScheduledAt, s.store.Now().Unix()).Scan(&valid)
	if err != nil {
		return err
	}
	if !valid {
		return slotChanged()
	}
	return nil
}
