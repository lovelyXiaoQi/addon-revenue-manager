package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/apperr"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/ledger"
)

// 接口组「成员」：列表、详情、新建、修改（名称、启用停用、打款周期）。
// 名称长度、打款周期的范围、重名都由 catalog 检查（bad_name、bad_cycle、member_exists）。
// 审计（members.created、members.updated）由 catalog 在同一个事务里写。
const groupMembers = "成员"

// defaultPayoutCycleDays 是新建成员时没传打款周期的默认值。
const defaultPayoutCycleDays = 15

func (s *Server) routesMembers(api huma.API) {
	// 成员名单还给打款表单、分成比例编辑、给组件选负责人、绑定账号用，所以能做这几件事的人也能读。
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/members", Summary: "成员列表", Tags: []string{groupMembers},
		Description: "全部成员（含已停用），按 id 排序。有 admin.users 的人每位成员另带绑定到他的平台账号（accounts），" +
			"没有这个权限时响应里没有 accounts 这个字段。",
	}, needAny("members.view", "payments.manage", "items.manage", "admin.users")), s.listMembers)
	// 成员详情一次取全。能看全部的人（members.view，或者账目、打款、流水任一 .all）看任何一位；只有 .own 的人只能看
	// 自己绑定的那位，看别人的与成员不存在回答得一模一样（404）。每一块按各自的权限给，见 memberDetailView。
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/members/{member_id}", Summary: "成员详情", Tags: []string{groupMembers},
		Description: "基本信息、结余、各结算期的应得/已付/未付、他今天有份的组件和他负责的组件、最近的打款和打款合计、" +
			"绑定到他的平台账号。每一块按看的人各自的权限给，没有权限的那一块是 null（balance、periods 要 balance.view；" +
			"shares 要 items.view 或 income.view；payments 要 payments.view；accounts 要 admin.users）。" +
			"只有 .own 的人只能看自己绑定的那位，看别人的与成员不存在一样回答 404 not_found。停用的成员照样有结余。" +
			"整个回答读自同一个时刻（同一个只读事务）：基本信息、结余、各期、打款、组件和今天的比例、网易账号名、绑定的平台账号。",
	}, needAnyOrScope([]string{"members.view"}, "balance.view", "payments.view", "income.view")), s.getMemberDetail)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/members", Summary: "新建成员", Tags: []string{groupMembers},
		Description: "payout_cycle_days 不传时默认 15 天，传 null 是不提醒。",
	}, need("members.manage")), s.createMember)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPatch, Path: "/api/members/{member_id}", Summary: "修改成员", Tags: []string{groupMembers},
		Description: "只改带了的字段。payout_cycle_days 传 null 是不提醒、不传是不改；name、is_active 传 null 也当没传。",
	}, need("members.manage")), s.updateMember)
	// 权限同修改成员（停用），也同样不要身份确认。只接网页的会话。
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodDelete, Path: "/api/members/{member_id}", Summary: "删除成员", Tags: []string{groupMembers},
		Description: "永久删除账目上从没出现过的成员。在任何分成比例里、有应得、有打款的 409 member_in_use，reasons 列出是哪几样" +
			"（shares、earned、payments），这样的成员只能停用。删的时候绑定到他的平台账号解除绑定、他负责的组件不再有负责人。" +
			"审计 members.deleted。成员不存在 404。",
	}, need("members.manage")), s.deleteMember)
}

// memberDeletedView 是删除成员的回答。
type memberDeletedView struct {
	OK                bool                   `json:"ok"`
	UnboundAccounts   []catalog.BoundAccount `json:"unbound_accounts" doc:"原来绑定到他、已解除绑定的平台账号，按 id"`
	ClearedComponents []int64                `json:"cleared_components" doc:"原来他是负责人、现在没有负责人的组件 id"`
}

func (s *Server) deleteMember(ctx context.Context, in *memberIDInput) (*body[memberDeletedView], error) {
	d, err := s.deps.Catalog.DeleteMember(ctx, in.MemberID)
	if err != nil {
		return nil, err
	}
	return respond(memberDeletedView{OK: true, UnboundAccounts: d.UnboundAccounts, ClearedComponents: d.ClearedComponents}), nil
}

// memberView 是成员（web/src/types/members.ts 的 Member）。
type memberView struct {
	ID              int64  `json:"id"`
	Name            string `json:"name"`
	IsActive        bool   `json:"is_active"`
	PayoutCycleDays *int64 `json:"payout_cycle_days" doc:"两次打款最多隔几天；null = 不提醒"`
}

// memberListItemView 是成员列表的一项：成员本身，有 admin.users 的人另有绑定到他的平台账号（没有这个权限时不出现这个字段，
// 不是空数组）。
type memberListItemView struct {
	memberView
	Accounts *[]memberAccountView `json:"accounts,omitempty" doc:"绑定到这位成员的平台账号，按账号 id；没有绑定时是空数组。只给有 admin.users 的人，没有这个权限时没有这个字段"`
	// CanDelete、DeleteBlockers 只给有 members.manage 的人（能删成员的人），别人没有这两个字段。
	CanDelete      *bool     `json:"can_delete,omitempty" doc:"能不能永久删除（delete_blockers 为空）。只给有 members.manage 的人，没有这个权限时没有这个字段"`
	DeleteBlockers *[]string `json:"delete_blockers,omitempty" doc:"不能删的原因：shares（在分成比例里）、earned（有应得记录）、payments（有打款记录）；空数组是能删。只给有 members.manage 的人"`
}

func toMemberView(m catalog.Member) memberView {
	return memberView{ID: m.ID, Name: m.Name, IsActive: m.IsActive, PayoutCycleDays: m.PayoutCycleDays}
}

func (s *Server) listMembers(ctx context.Context, _ *struct{}) (*body[[]memberListItemView], error) {
	members, err := s.deps.Catalog.ListMembers(ctx)
	if err != nil {
		return nil, err
	}
	p := principalOf(ctx)
	var blockers map[int64][]string
	if p.Has("members.manage") {
		// 一次查询算全部成员的（不逐个成员查）。和名单不是同一个读事务：中间刚好有人记了打款时，删除接口照样按库里现在的再判断一次。
		if blockers, err = s.deps.Catalog.MemberDeleteBlockers(ctx, s.deps.Catalog.DB); err != nil {
			return nil, err
		}
	}
	out := make([]memberListItemView, 0, len(members))
	for _, m := range members {
		item := memberListItemView{memberView: toMemberView(m)}
		if blockers != nil {
			bs := blockers[m.ID]
			if bs == nil {
				bs = []string{}
			}
			can := len(bs) == 0
			item.CanDelete, item.DeleteBlockers = &can, &bs
		}
		if p.Has("admin.users") {
			bound, err := s.memberAccounts(ctx, m.ID)
			if err != nil {
				return nil, err
			}
			item.Accounts = &bound
		}
		out = append(out, item)
	}
	return respond(out), nil
}

// memberAccountsIn 是绑定到成员 id 的平台账号，在 q（成员详情的只读事务）里读；调用方已经核对过 admin.users。
// 和 iam.Service.MemberAccounts 同一条查询（那一个用自己的连接，放不进这个事务）。
func memberAccountsIn(ctx context.Context, q db.Querier, id int64) ([]memberAccountView, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, username, display_name, is_active FROM users WHERE member_id = ? ORDER BY id`, id)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []memberAccountView{}
	for rows.Next() {
		var a memberAccountView
		if err := rows.Scan(&a.ID, &a.Username, &a.DisplayName, &a.IsActive); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// memberAccounts 是绑定到成员 id 的平台账号（iam 自己再核对一次 admin.users）。
func (s *Server) memberAccounts(ctx context.Context, id int64) ([]memberAccountView, error) {
	accounts, err := s.deps.IAM.MemberAccounts(ctx, principalOf(ctx), id)
	if err != nil {
		return nil, err
	}
	out := make([]memberAccountView, 0, len(accounts))
	for _, a := range accounts {
		out = append(out, memberAccountView{ID: a.ID, Username: a.Username, DisplayName: a.DisplayName, IsActive: a.IsActive})
	}
	return out, nil
}

type createMemberInput struct {
	Body struct {
		Name            string          `json:"name" doc:"1–64 个字符，不能和已有成员重名"`
		PayoutCycleDays Nullable[int64] `json:"payout_cycle_days,omitempty" doc:"两次打款最多隔几天（1–365）；null 是不提醒；不传默认 15"`
	}
}

func (s *Server) createMember(ctx context.Context, in *createMemberInput) (*body[memberView], error) {
	cycle := ptr64(defaultPayoutCycleDays)
	if in.Body.PayoutCycleDays.Set {
		cycle = in.Body.PayoutCycleDays.Value
	}
	m, err := s.deps.Catalog.CreateMember(ctx, in.Body.Name, cycle)
	if err != nil {
		return nil, err
	}
	return respond(toMemberView(*m)), nil
}

type updateMemberInput struct {
	MemberID int64 `path:"member_id"`
	Body     struct {
		Name            *string         `json:"name,omitempty" nullable:"true"`
		IsActive        *bool           `json:"is_active,omitempty" nullable:"true"`
		PayoutCycleDays Nullable[int64] `json:"payout_cycle_days,omitempty" doc:"传 null 是不提醒，不传是不改"`
	}
}

func (s *Server) updateMember(ctx context.Context, in *updateMemberInput) (*body[memberView], error) {
	m, err := s.deps.Catalog.UpdateMember(ctx, in.MemberID, catalog.MemberPatch{
		Name:            in.Body.Name,
		IsActive:        in.Body.IsActive,
		SetCycle:        in.Body.PayoutCycleDays.Set,
		PayoutCycleDays: in.Body.PayoutCycleDays.Value,
	})
	if err != nil {
		return nil, err
	}
	return respond(toMemberView(*m)), nil
}

func ptr64(v int64) *int64 { return &v }

// ───────────────────────── 成员详情 ─────────────────────────

// memberRecentPayments 是成员详情里列出的最近几笔打款。
const memberRecentPayments = 20

type memberIDInput struct {
	MemberID int64 `path:"member_id"`
}

// memberDetailView 是成员详情，一次取全。基本信息总有；别的每一块按看的人各自的权限给，没有权限的那一块是 null：
//
//   - balance、periods：balance.view（.own 只看自己绑定的那位）；
//   - shares：items.view，或者 income.view 看得到这位（.own 只看自己）；
//   - payments：payments.view（.own 只看自己）；
//   - accounts：admin.users。
type memberDetailView struct {
	Member   memberView           `json:"member"`
	Balance  *balanceView         `json:"balance" doc:"结余（停用的成员也有）；要 balance.view，没有时为 null"`
	Periods  []memberPeriodView   `json:"periods" nullable:"true" doc:"他有应得记录的各结算期，新的在前；已付、未付按打款合计依次抵扣各期应得（先抵最早的）。要 balance.view，没有时为 null"`
	Shares   []memberShareRowView `json:"shares" nullable:"true" doc:"他今天有份的组件（比例）和他负责的组件，按组件 id。要 items.view 或看得到他的 income.view，没有时为 null"`
	Payments *memberPaymentsView  `json:"payments" doc:"最近的打款和合计；要 payments.view，没有时为 null"`
	Accounts []memberAccountView  `json:"accounts" nullable:"true" doc:"绑定到他的平台账号；要 admin.users，没有时为 null"`
	// CanDelete、DeleteBlockers 同成员列表：只给有 members.manage 的人，别人是 null。
	CanDelete      *bool    `json:"can_delete" doc:"能不能永久删除（delete_blockers 为空）；要 members.manage，没有时为 null"`
	DeleteBlockers []string `json:"delete_blockers" nullable:"true" doc:"不能删的原因：shares、earned、payments；空数组是能删。要 members.manage，没有时为 null"`
}

// memberPeriodView 是成员在一个结算期的应得、已付、未付（ledger.Payouts）。
type memberPeriodView struct {
	PeriodID  int64  `json:"period_id"`
	Label     string `json:"label" doc:"如 2026-11"`
	Year      int    `json:"year"`
	Month     int    `json:"month"`
	EarnedFen int64  `json:"earned_fen"`
	PaidFen   int64  `json:"paid_fen"`
	UnpaidFen int64  `json:"unpaid_fen" doc:"earned_fen − paid_fen"`
}

// memberShareRowView 是成员在一个组件上的份额。
type memberShareRowView struct {
	ComponentID   int64   `json:"component_id"`
	Name          string  `json:"name" doc:"网易侧的作品名，可能为空（界面退回显示 item_id）"`
	ItemID        string  `json:"item_id" doc:"组件的主 ID"`
	AccountID     int64   `json:"account_id"`
	AccountLabel  string  `json:"account_label"`
	RatioBps      *int    `json:"ratio_bps" doc:"他在今天生效的那一套比例里的万分比；只是负责、没有份额时为 null"`
	EffectiveFrom *string `json:"effective_from" doc:"那一套比例的生效日期；没有份额时为 null"`
	IsOwner       bool    `json:"is_owner" doc:"他是这个组件的负责人"`
}

// memberPaymentsView 是成员详情里的打款：最近几笔和全部打款的合计。
type memberPaymentsView struct {
	Recent []paymentView     `json:"recent" doc:"最近 20 笔，新的在前"`
	Totals paymentTotalsView `json:"totals" doc:"他的全部打款"`
}

// memberAccountView 是绑定到成员的平台账号。
type memberAccountView struct {
	ID          int64  `json:"id"`
	Username    string `json:"username"`
	DisplayName string `json:"display_name"`
	IsActive    bool   `json:"is_active"`
}

// seesAnyMember：能看全部成员的人（成员列表，或者账目、打款、流水任一能看全部）。只有 .own 的人只能看自己绑定的那位。
func seesAnyMember(ctx context.Context) bool {
	p := principalOf(ctx)
	return p.Has("members.view") || scopeOf(ctx, "balance.view").All || scopeOf(ctx, "payments.view").All ||
		scopeOf(ctx, "income.view").All
}

func (s *Server) getMemberDetail(ctx context.Context, in *memberIDInput) (*body[memberDetailView], error) {
	p := principalOf(ctx)
	id := in.MemberID
	if mine := boundMember(p); !seesAnyMember(ctx) && (mine == nil || *mine != id) {
		return nil, apperr.NotFound("成员") // 与不存在的成员回答得一模一样
	}
	var v memberDetailView
	// 整个回答读自同一个时刻（中途有人停用成员、记打款、改到账、改比例、改绑定也对得上）：成员资料是事务里的第一条读。
	err := s.deps.Ledger.Read(ctx, func(r *ledger.Reader) error {
		q := r.Querier()
		m, err := s.deps.Catalog.GetMemberIn(ctx, q, id)
		if err != nil {
			return err
		}
		v.Member = toMemberView(*m)
		if scopeOf(ctx, "balance.view").Sees(id) {
			if v.Balance, v.Periods, err = memberLedger(ctx, r, id); err != nil {
				return err
			}
		}
		if scopeOf(ctx, "payments.view").Sees(id) {
			if v.Payments, err = memberPayments(ctx, r, id); err != nil {
				return err
			}
		}
		if p.Has("items.view") || scopeOf(ctx, "income.view").Sees(id) {
			if v.Shares, err = s.memberShares(ctx, q, id); err != nil {
				return err
			}
		}
		if p.Has("admin.users") {
			if v.Accounts, err = memberAccountsIn(ctx, q, id); err != nil {
				return err
			}
		}
		if p.Has("members.manage") {
			if v.DeleteBlockers, err = s.deps.Catalog.MemberDeleteBlockersOf(ctx, q, id); err != nil {
				return err
			}
			can := len(v.DeleteBlockers) == 0
			v.CanDelete = &can
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return respond(v), nil
}

// memberLedger 是成员的结余和各结算期的应得、已付、未付（新的在前）。
func memberLedger(ctx context.Context, r *ledger.Reader, id int64) (*balanceView, []memberPeriodView, error) {
	balances, err := r.Balances(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	var balance *balanceView
	if len(balances) > 0 {
		b := toBalanceView(balances[0])
		balance = &b
	}
	payouts, err := r.Payouts(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	list := payouts[id]
	periods := make([]memberPeriodView, 0, len(list))
	for i := len(list) - 1; i >= 0; i-- {
		pp := list[i]
		periods = append(periods, memberPeriodView{PeriodID: pp.PeriodID, Label: fmt.Sprintf("%04d-%02d", pp.Year, pp.Month),
			Year: pp.Year, Month: pp.Month, EarnedFen: pp.EarnedFen, PaidFen: pp.PaidFen, UnpaidFen: pp.UnpaidFen})
	}
	return balance, periods, nil
}

// memberShares 是成员今天有份的组件和他负责的组件（各一次查询：全部组件、今天生效的比例、账号名），在 q 里读。
func (s *Server) memberShares(ctx context.Context, q db.Querier, id int64) ([]memberShareRowView, error) {
	components, err := s.deps.Catalog.ListComponentsIn(ctx, q)
	if err != nil {
		return nil, err
	}
	shares, err := s.deps.Catalog.AllSharesOn(ctx, q, s.today())
	if err != nil {
		return nil, err
	}
	dir, err := s.accountDirectoryIn(ctx, q)
	if err != nil {
		return nil, err
	}
	out := []memberShareRowView{}
	for _, c := range components {
		row := memberShareRowView{ComponentID: c.ID, Name: c.Name, ItemID: c.ItemID, AccountID: c.AccountID,
			AccountLabel: dir.labels[c.AccountID], IsOwner: c.OwnerMemberID != nil && *c.OwnerMemberID == id}
		if set := shares[c.ID]; set != nil {
			for _, e := range set.Entries {
				if e.MemberID == id {
					bps, from := e.RatioBps, string(set.EffectiveFrom)
					row.RatioBps, row.EffectiveFrom = &bps, &from
				}
			}
		}
		if row.IsOwner || row.RatioBps != nil {
			out = append(out, row)
		}
	}
	return out, nil
}

// memberPayments 是成员最近的打款和全部打款的合计。
func memberPayments(ctx context.Context, r *ledger.Reader, id int64) (*memberPaymentsView, error) {
	filter := ledger.PaymentFilter{MemberID: id, Limit: memberRecentPayments}
	payments, _, err := r.ListPayments(ctx, filter)
	if err != nil {
		return nil, err
	}
	sums, err := r.SumPayments(ctx, filter)
	if err != nil {
		return nil, err
	}
	v := &memberPaymentsView{Recent: make([]paymentView, 0, len(payments)), Totals: toPaymentTotalsView(sums)}
	for _, p := range payments {
		v.Recent = append(v.Recent, toPaymentView(p))
	}
	return v, nil
}
