package promotions

import (
	"context"
	"database/sql"
	"encoding/json"
	"math/rand/v2"
	"slices"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/db"
)

const (
	schedulePurpose = "promotion-schedule-review"
	minimumGap      = 15 * time.Minute
)

// GrantCheck 在占位和两次外部写之前都查询授权人的当前权限。
type GrantCheck func(context.Context, db.Querier, int64) error
type scheduledKey struct{}

func IsScheduled(ctx context.Context) bool { v, _ := ctx.Value(scheduledKey{}).(bool); return v }

type VersionGrant struct {
	ComponentID int64 `json:"component_id" minimum:"1"`
	Version     int64 `json:"version" minimum:"1"`
}

type ScheduleInput struct {
	Revision  int64          `json:"revision" minimum:"0"`
	Rule      Rule           `json:"rule"`
	EndTime   string         `json:"end_time"`
	Through   string         `json:"through" doc:"授权截止日，含当天，按北京时间的执行日判断"`
	Materials []VersionGrant `json:"materials" minItems:"1" maxItems:"4000"`
}

type Slot struct {
	Week        int64  `json:"execution_week"`
	Ordinal     int    `json:"ordinal"`
	Start       int64  `json:"start_time"`
	RunAt       int64  `json:"run_at"`
	EndAt       int64  `json:"end_at"`
	State       string `json:"state"`
	Reason      string `json:"reason"`
	OperationID string `json:"operation_id"`
	Manual      bool   `json:"manual,omitempty"`
	Retryable   bool   `json:"retryable" doc:"上次未发出申请，可以手动重新核对"`
	SentAt      int64  `json:"sent_at,omitempty"`
	ComponentID int64  `json:"component_id"`
	Name        string `json:"item_name"`
	Version     int64  `json:"version"`
}

type ScheduleView struct {
	ScheduleInput
	AccountID    int64  `json:"account_id"`
	Enabled      bool   `json:"enabled"`
	Reason       string `json:"reason"`
	AcceptRecent bool   `json:"accept_recent"`
	AcceptRepeat bool   `json:"accept_repeat"`
	ApprovedAt   int64  `json:"approved_at"`
	Slots        []Slot `json:"slots"`
}

type schedule struct {
	view                              ScheduleView
	developer, recentHash, repeatHash string
	user, ruleVersion                 int64
}

type ScheduleReview struct {
	AccountID int64          `json:"account_id"`
	Label     string         `json:"label"`
	RecentTip string         `json:"recent_tip"`
	RepeatTip string         `json:"repeat_tip"`
	Expires   int64          `json:"expires_at"`
	Slots     []Slot         `json:"slots"`
	Dates     []ScheduleDate `json:"dates"`
	Ticket    string         `json:"ticket"`
}

type ScheduleDate struct {
	RunAt int64 `json:"run_at"`
	Start int64 `json:"start_time"`
	Slots int   `json:"slots"`
}

type ScheduleApproval struct {
	Ticket    string `json:"ticket" minLength:"1" maxLength:"524288"`
	Confirmed bool   `json:"confirmed"`
	Recent    bool   `json:"accept_recent"`
	Repeat    bool   `json:"accept_repeat"`
}

// 日程只在授权时生成一次。票据与账号、操作者、规则、全部目标素材版本及每个执行时刻绑定。
type scheduleTicket struct {
	Input                                    ScheduleInput
	Account, Actor, Expires                  int64
	Developer, Label, RecentHash, RepeatHash string
	Slots                                    []Slot
}

func mondayOf(now time.Time) bjtime.Day {
	d := bjtime.Of(now)
	return d.AddDays(-((int(d.Start().Weekday()) + 6) % 7))
}

func clockMinutes(v string) int {
	t, err := time.Parse("15:04", v)
	if err != nil || t.Format("15:04") != v {
		return -1
	}
	return t.Hour()*60 + t.Minute()
}

func (in ScheduleInput) validate(now time.Time) error {
	if err := in.Rule.validate(); err != nil {
		return err
	}
	if in.Revision < 0 || len(in.Materials) == 0 || len(in.Materials) > 4000 {
		return badInput("请至少选择一件参与排期的组件")
	}
	if clockMinutes(in.EndTime)-clockMinutes(in.Rule.RunTime) < 30*in.Rule.WeeklyCap {
		return badInput("结束时间须晚于开始时间，每个名额至少预留 30 分钟")
	}
	end, err := bjtime.Parse(in.Through)
	if err != nil || end < bjtime.Of(now) || end > bjtime.Of(now).AddDays(365) {
		return badInput("授权截止日应在今天至未来 365 天内")
	}
	seen := make(map[int64]bool)
	for _, v := range in.Materials {
		if v.ComponentID <= 0 || v.Version <= 0 || seen[v.ComponentID] {
			return badInput("组件或素材版本重复、无效")
		}
		seen[v.ComponentID] = true
	}
	return nil
}

// 周一为 1。将整个区间均分，末尾留出最短间隔，然后在每段的可用分钟内独立抽签。
// 已错过的时段不前移、不补投。错过本周时，明确展示下一执行周的日期。
func (in ScheduleInput) slots(now time.Time, pick func(int) int, list []entry) []Slot {
	start := clockMinutes(in.Rule.RunTime)
	duration := clockMinutes(in.EndTime) - start
	scope := approvedVersions(in.Materials)
	out := []Slot{}
	for d := mondayOf(now); string(d.AddDays(in.Rule.Weekday-1)) <= in.Through; d = d.AddDays(7) {
		display := d.AddDays(in.Rule.LeadWeeks * 7)
		// 只在有授权素材参加的周安排时段。单周仅有两件时，将整个窗口分成两段。
		n := 0
		for i := range list {
			r := &list[i]
			if r.Version == 0 || scope[r.ComponentID] != r.Version || r.Mode == "off" || r.absent {
				continue
			}
			if _, missing := r.forWeek(display); len(missing) == 0 {
				n++
				if n == in.Rule.WeeklyCap {
					break
				}
			}
		}
		day := d.AddDays(in.Rule.Weekday - 1).Start().Unix()
		for i := 0; i < n; i++ {
			left := day + int64(start+duration*i/n)*60
			right := day + int64(start+duration*(i+1)/n)*60
			// 即时启用时给操作者保留核对时间，不能把过去的时刻当成应当补跑。
			left = max(left, (now.Unix()/60+2)*60)
			last := right - int64(minimumGap/time.Second)
			if last < left {
				continue
			}
			at := left + 60*int64(pick(int((last-left)/60)+1))
			out = append(out, Slot{Week: d.Start().Unix(), Ordinal: i + 1, Start: display.Start().Unix(), RunAt: at, EndAt: right, State: "scheduled"})
		}
	}
	return out
}

func approvedVersions(grants []VersionGrant) map[int64]int64 {
	m := make(map[int64]int64, len(grants))
	for _, g := range grants {
		m[g.ComponentID] = g.Version
	}
	return m
}

func reviewMaterials(list []entry, in ScheduleInput, slots []Slot) error {
	need := approvedVersions(in.Materials)
	for _, r := range list {
		v, ok := need[r.ComponentID]
		if !ok {
			continue
		}
		if r.Version != v || r.Mode == "off" || r.absent || r.Image == nil || len(r.basicMissing()) > 0 {
			return stopped("「" + r.Name + "」版本变化、已停用或图文待补，请重新核对")
		}
		ready := false
		for _, slot := range slots {
			if _, missing := r.forWeek(bjtime.Of(time.Unix(slot.Start, 0))); len(missing) == 0 {
				ready = true
				break
			}
		}
		if !ready {
			return stopped("「" + r.Name + "」未覆盖授权期内的展示周，请检查选周和文案")
		}
		delete(need, r.ComponentID)
	}
	if len(need) > 0 {
		return expired()
	}
	return nil
}

// legacyGrants：授权的版本里，宣传图是旧版本原样存下、放不进现在上限的（或者字节坏了），当场说是哪一件，不等到点了才在
// 上传那一步失败。
func legacyGrants(ctx context.Context, q db.Querier, list []entry, in ScheduleInput) error {
	need := approvedVersions(in.Materials)
	for _, r := range list {
		if v, ok := need[r.ComponentID]; !ok || r.Version != v || r.Image == nil {
			continue
		}
		if err := checkLegacy(ctx, q, *r.Image); err != nil {
			if ae, ok := apperr.As(err); ok && ae.Code == "bad_promotion_image" {
				return stopped("「" + r.Name + "」" + ae.Message)
			}
			return err
		}
	}
	return nil
}

func chooseRow(p Plan, scope map[int64]int64, tried map[int64]bool) (PlanRow, bool) {
	if p.Blocked != "" || p.Capacity == nil || *p.Capacity == 0 {
		return PlanRow{}, false
	}
	for _, r := range p.Rows {
		if (r.State == "selected" || r.State == "reserve") && scope[r.ComponentID] == r.Version && r.Version > 0 && !tried[r.ComponentID] {
			return r, true
		}
	}
	return PlanRow{}, false
}

func (s *Sender) ReviewSchedule(ctx context.Context, a Operator, account int64, in ScheduleInput) (ScheduleReview, error) {
	var out ScheduleReview
	now := s.store.Now()
	if err := in.validate(now); err != nil {
		return out, err
	}
	snap, err := a.Remote.ReadPromotions(ctx, account)
	if err != nil {
		return out, err
	}
	if !snap.ResourcePosition || snap.AgreementRequired == nil || *snap.AgreementRequired {
		return out, stopped("请先在网易核实推广协议和资源中心申请位")
	}
	gate, err := a.Remote.ReadPromotionGate(ctx, account, true)
	if err != nil {
		return out, err
	}
	if gate.Limited {
		return out, stopped("网易限制了该账号的手机版推广申请")
	}
	var proof scheduleTicket
	err = db.ReadTx(ctx, s.store.DB, func(tx *sql.Tx) error {
		_, dev, err := scheduleBase(ctx, tx, account, in)
		if err != nil {
			return err
		}
		now = s.store.Now()
		list, err := entries(ctx, tx, Editor{All: true}, account, 0, 0)
		if err != nil {
			return err
		}
		slots := in.slots(now, rand.IntN, list)
		if err := removeUsedSlots(ctx, tx, dev.key, &slots); err != nil {
			return err
		}
		if len(slots) == 0 {
			return badInput("授权截止日前已无可用时段，请调整执行时间或截止日")
		}
		if err := reviewMaterials(list, in, slots); err != nil {
			return err
		}
		if err := legacyGrants(ctx, tx, list, in); err != nil {
			return err
		}
		until := now.Add(reviewTTL).Unix()
		proof = scheduleTicket{Input: in, Account: account, Actor: a.UserID, Developer: dev.key, Label: dev.label, Expires: until, Slots: slots, RepeatHash: digest([]byte(repeatWarning))}
		if gate.Tip != "" {
			proof.RecentHash = digest([]byte(gate.Tip))
		}
		out = ScheduleReview{AccountID: account, Label: dev.label, RecentTip: gate.Tip, RepeatTip: repeatWarning, Expires: until, Slots: []Slot{}}
		plans := buildPlans(snap, list, in.Rule, "", now)
		for _, slot := range slots {
			if len(out.Dates) == 0 || out.Dates[len(out.Dates)-1].Start != slot.Start {
				out.Dates = append(out.Dates, ScheduleDate{RunAt: slot.RunAt, Start: slot.Start})
			}
			out.Dates[len(out.Dates)-1].Slots++
		}
		scope := approvedVersions(in.Materials)
		tried := map[int64]bool{}
		for _, slot := range slots {
			if slot.Week != slots[0].Week {
				break
			}
			slot.Reason = "展示周尚未开放，到时重查"
			for _, plan := range plans.Plans {
				if plan.Start != slot.Start {
					continue
				}
				slot.Reason = plan.Blocked
				if slot.Reason == "" {
					slot.Reason = "暂无合格组件或名额"
					if r, ok := chooseRow(plan, scope, tried); ok && len(tried) < *plan.Capacity {
						slot.ComponentID, slot.Name, slot.Version, slot.Reason = r.ComponentID, r.Name, r.Version, ""
						tried[r.ComponentID] = true
					}
				}
				break
			}
			out.Slots = append(out.Slots, slot)
		}
		return nil
	})
	if err != nil {
		return ScheduleReview{}, err
	}
	raw, err := json.Marshal(proof)
	if err != nil {
		return ScheduleReview{}, err
	}
	out.Ticket, err = s.box.Encrypt(raw, schedulePurpose)
	return out, err
}

func removeUsedSlots(ctx context.Context, q db.Querier, key string, slots *[]Slot) error {
	rows, err := q.QueryContext(ctx, `SELECT execution_week,ordinal FROM promotion_slots WHERE developer=? AND state IN ('checking','linked','skipped')`, key)
	if err != nil {
		return err
	}
	defer rows.Close()
	used := map[[2]int64]bool{}
	for rows.Next() {
		var week, ordinal int64
		if err := rows.Scan(&week, &ordinal); err != nil {
			return err
		}
		used[[2]int64{week, ordinal}] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	*slots = slices.DeleteFunc(*slots, func(v Slot) bool { return used[[2]int64{v.Week, int64(v.Ordinal)}] })
	return nil
}
