package promotions

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"sort"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/db"
	"arris/internal/netease"
)

// PreviewSet 对同一份网易记录和本地素材生成各展示周的独立预演。任何一周都不会预占其他周的名额。
type PreviewSet struct {
	Rule      Rule   `json:"rule"`
	ThisStart int64  `json:"this_start" doc:"本周执行对应的展示周起点，北京周一 0 时的 Unix 秒"`
	NextStart int64  `json:"next_start"`
	Plans     []Plan `json:"plans"`
}

type Plan struct {
	Start    int64     `json:"start_time"`
	RunAt    int64     `json:"run_at"`
	Used     int       `json:"used"`
	Capacity *int      `json:"capacity" nullable:"true"`
	Selected int       `json:"selected"`
	Reserve  int       `json:"reserve"`
	Blocked  string    `json:"blocked"`
	Recent   bool      `json:"recent_records"`
	Rows     []PlanRow `json:"rows"`
}

type PlanRow struct {
	ComponentID int64    `json:"component_id" doc:"未同步的推广候选为 0"`
	ItemID      string   `json:"item_id"`
	Name        string   `json:"item_name"`
	Version     int64    `json:"version"`
	Mode        string   `json:"mode"`
	LastApplied int64    `json:"last_applied"`
	State       string   `json:"state" enum:"selected,reserve,applied,skipped,blocked"`
	Rank        int      `json:"rank"`
	Reasons     []string `json:"reasons"`
}

type developer struct {
	key, label, block string
}

func developerOf(ctx context.Context, q db.Querier, account int64) (developer, error) {
	var d developer
	var active, mismatch, duplicate bool
	var uid string
	err := q.QueryRowContext(ctx, `SELECT a.is_active,a.label,COALESCE(trim(a.netease_user_id),''),a.identity_mismatch_at IS NOT NULL,
		EXISTS(SELECT 1 FROM netease_accounts b WHERE b.id<>a.id AND b.is_active=1 AND trim(b.netease_user_id)=trim(a.netease_user_id))
		FROM netease_accounts a WHERE a.id=?`, account).Scan(&active, &d.label, &uid, &mismatch, &duplicate)
	if errors.Is(err, sql.ErrNoRows) {
		return d, apperr.NotFound("网易账号")
	}
	if err != nil {
		return d, err
	}
	if !active {
		return d, apperr.New(409, "netease_unavailable", "网易账号已停用")
	}
	d.key = digest([]byte(uid))
	switch {
	case uid == "" || mismatch:
		d.block = "开发者身份待核实"
	case duplicate:
		d.block = "同一开发者绑定了多个启用账号"
	}
	return d, nil
}

// Preview 在同一份库快照里核对账号、规则、素材以及发送中或尚未核实的申请。
func (s *Store) Preview(ctx context.Context, account int64, snapshot *Snapshot, now time.Time) (PreviewSet, error) {
	var preview PreviewSet
	err := db.ReadTx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		preview, _, _, err = plansIn(ctx, tx, account, snapshot, now, "")
		return err
	})
	return preview, err
}

func plansIn(ctx context.Context, q db.Querier, account int64, snapshot *Snapshot, now time.Time, own string) (PreviewSet, []entry, developer, error) {
	d, err := developerOf(ctx, q, account)
	if err != nil {
		return PreviewSet{}, nil, d, err
	}
	rule, err := ruleFor(ctx, q, account)
	if err != nil {
		return PreviewSet{}, nil, d, err
	}
	list, err := entries(ctx, q, Editor{All: true}, account, 0, 0)
	if err != nil {
		return PreviewSet{}, nil, d, err
	}
	// 已回读的申请由网易记录统一计数。若回执消失或与原作品不符，停止这一周，避免多报余量。
	seen := make(map[string]netease.PromotionApplication, len(snapshot.Applications))
	for _, a := range snapshot.Applications {
		seen[a.ID] = a
	}
	rows, err := q.QueryContext(ctx, `SELECT state,remote_id,start_time,item_id FROM promotion_applications
		WHERE developer=? AND id<>? AND state NOT IN ('failed','cancelled')`, d.key, own)
	if err != nil {
		return PreviewSet{}, nil, d, err
	}
	defer rows.Close()
	missing := map[int64]bool{}
	for rows.Next() {
		var state, id, item string
		var start int64
		if err := rows.Scan(&state, &id, &start, &item); err != nil {
			return PreviewSet{}, nil, d, err
		}
		if state != "done" {
			if d.block == "" {
				d.block = "该开发者有未了结的申请"
			}
		} else if a := seen[id]; a.Start != start || a.Platform != netease.PlatformPE || a.ItemID != item || a.PositionID != "6" {
			missing[start] = true
		}
	}
	if err := rows.Err(); err != nil {
		return PreviewSet{}, nil, d, err
	}
	out := buildPlans(snapshot, list, rule, d.block, now)
	for i := range out.Plans {
		p := &out.Plans[i]
		if !missing[p.Start] || p.Blocked != "" {
			continue
		}
		p.Blocked = "本地回执与网易申请记录不符"
		p.Capacity, p.Selected, p.Reserve = nil, 0, 0
		for j := range p.Rows {
			row := &p.Rows[j]
			if row.State == "selected" || row.State == "reserve" {
				row.State, row.Rank, row.Reasons = "blocked", 0, []string{p.Blocked}
			}
		}
	}
	return out, list, d, nil
}

// 关系只用同一账号下 listings 里确实属于同一组件的两端作品号。申请次数用申请号，轮换和去重用组件。
type candidate struct {
	local  *entry
	remote *netease.PromotionItem
	last   int64
}

func buildPlans(s *Snapshot, local []entry, r Rule, identityBlock string, now time.Time) PreviewSet {
	today := bjtime.Of(now)
	monday := today.AddDays(-(int(today.Start().Weekday()) + 6) % 7)
	first := monday.AddDays(r.LeadWeeks * 7)
	result := PreviewSet{Rule: r, ThisStart: first.Start().Unix(), NextStart: first.AddDays(7).Start().Unix(), Plans: []Plan{}}
	weeks := map[int64]*Week{result.ThisStart: nil, result.NextStart: nil}
	for i := range s.Weeks {
		w := &s.Weeks[i]
		weeks[w.Start] = w
	}
	pe := map[string]*candidate{}
	pc := map[string]*candidate{}
	for i := range local {
		l := &local[i]
		c := &candidate{local: l}
		pe[l.ItemID] = c
		if l.pc != "" {
			pc[l.pc] = c
		}
	}
	for i := range s.Items {
		item := &s.Items[i]
		if pe[item.ItemID] == nil {
			pe[item.ItemID] = &candidate{}
		}
		pe[item.ItemID].remote = item
	}
	applied := map[int64]map[*candidate]bool{}
	unknown := map[int64]bool{}
	for _, a := range s.Applications {
		c := pe[a.ItemID]
		if a.Platform == netease.PlatformPC {
			c = pc[a.ItemID]
		}
		if c == nil {
			// 手机版的其他作品已有独立编号，照扣次数。未关联电脑版、缺作品号的记录不能安全排除重复。
			if a.ItemID == "" || a.Platform == netease.PlatformPC {
				unknown[a.Start] = true
			}
			continue
		}
		c.last = max(c.last, a.Applied)
		if applied[a.Start] == nil {
			applied[a.Start] = map[*candidate]bool{}
		}
		applied[a.Start][c] = true
	}
	for start, w := range weeks {
		display := bjtime.Of(time.Unix(start, 0))
		exec := display.AddDays(-7*r.LeadWeeks + r.Weekday - 1)
		run, _ := time.ParseInLocation("2006-01-02 15:04", string(exec)+" "+r.RunTime, bjtime.Zone)
		p := Plan{Start: start, RunAt: run.Unix(), Rows: []PlanRow{}}
		p.check(s, w, r, identityBlock, unknown[start])
		for item, c := range pe {
			p.Rows = append(p.Rows, c.row(item, display, applied[start][c]))
		}
		p.order()
		result.Plans = append(result.Plans, p)
	}
	sort.Slice(result.Plans, func(i, j int) bool { return result.Plans[i].Start < result.Plans[j].Start })
	return result
}

func (p *Plan) check(s *Snapshot, w *Week, r Rule, identityBlock string, unknown bool) {
	if w == nil {
		// 预设目标周尚未开放也保留在列表里，不改投其他周。
		for _, a := range s.Applications {
			if a.Start == p.Start {
				p.Used++
			}
		}
		p.Blocked = "网易未开放该展示周"
		return
	}
	p.Used = w.Used
	p.Recent = w.Recent != nil && *w.Recent
	switch {
	case identityBlock != "":
		p.Blocked = identityBlock
	case !w.Permit:
		p.Blocked = "网易不允许该周申请"
		if w.Reason != "" {
			p.Blocked = w.Reason
		}
	case !s.ResourcePosition:
		p.Blocked = "未找到资源中心申请位"
	case s.AgreementRequired == nil:
		p.Blocked = "推广协议状态待核实"
	case *s.AgreementRequired:
		p.Blocked = "推广协议待确认"
	case w.Remaining == nil:
		p.Blocked = "特殊档期归属待核实"
	case w.Recent == nil:
		p.Blocked = "近期申请提示待核实"
	case unknown:
		p.Blocked = "已有申请无法关联组件，需核对两端作品"
	default:
		n := max(0, min(WeeklyLimit-w.Used, r.WeeklyCap-w.Used, *w.Remaining))
		p.Capacity = &n
	}
}

func (c candidate) row(item string, day bjtime.Day, applied bool) PlanRow {
	row := PlanRow{ItemID: item, Mode: "off", LastApplied: c.last, State: "skipped", Reasons: []string{}}
	if c.local != nil {
		row.ComponentID, row.Mode, row.Version = c.local.ComponentID, c.local.Mode, c.local.Version
		row.Name = c.local.Name
	}
	if c.remote != nil && c.remote.Name != "" {
		row.Name = c.remote.Name
	}
	switch {
	case applied:
		row.State = "applied"
		row.Reasons = append(row.Reasons, "该组件在目标展示周已有申请")
	case c.local == nil:
		row.Reasons = append(row.Reasons, "尚未同步到组件库")
	case c.remote == nil:
		row.Reasons = append(row.Reasons, "不在网易推广候选中")
	case c.remote.RejectReason != "":
		row.Reasons = append(row.Reasons, c.remote.RejectReason)
	case c.local.absent:
		row.Reasons = append(row.Reasons, "手机版上架项已失联")
	case c.local.Version == 0:
		row.Reasons = append(row.Reasons, "尚未配置素材")
	case c.local.Mode == "off":
		row.Reasons = append(row.Reasons, "不参与")
	default:
		_, missing := c.local.forWeek(day)
		row.Reasons = missing
		if len(missing) == 0 {
			row.State = "candidate"
		}
	}
	return row
}

func (p *Plan) order() {
	group := func(row PlanRow) int {
		switch row.State {
		case "candidate":
			if row.Mode == "priority" {
				return 0
			}
			return 1
		case "applied":
			return 2
		default:
			return 3
		}
	}
	sort.Slice(p.Rows, func(i, j int) bool {
		a, b := p.Rows[i], p.Rows[j]
		if group(a) != group(b) {
			return group(a) < group(b)
		}
		if a.State == "candidate" && a.LastApplied != b.LastApplied {
			return a.LastApplied < b.LastApplied
		}
		if a.ComponentID != b.ComponentID {
			return a.ComponentID < b.ComponentID
		}
		return a.ItemID < b.ItemID
	})
	for i := range p.Rows {
		row := &p.Rows[i]
		if row.State != "candidate" {
			break
		}
		if p.Blocked != "" || p.Capacity == nil {
			row.State = "blocked"
			row.Reasons = []string{p.Blocked}
			continue
		}
		row.Rank = i + 1
		if row.LastApplied == 0 {
			row.Reasons = append(row.Reasons, "从未申请")
		} else {
			row.Reasons = append(row.Reasons, "按上次申请时间轮换")
		}
		if row.Rank <= *p.Capacity {
			row.State = "selected"
			p.Selected++
		} else {
			row.State = "reserve"
			p.Reserve++
			row.Reasons = append(row.Reasons, fmt.Sprintf("本周可新增 %d 件", *p.Capacity))
		}
	}
}
