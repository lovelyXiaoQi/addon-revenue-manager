package api

import (
	"context"
	"database/sql"
	"errors"
	"net/http"
	"strconv"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/audit"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
	"arris/internal/ledger"
)

// 接口组「流水争议」：重拉时网易给的某一天比库里少（开头一段变成零单、整段为空、某天订单数变少），库里的值保留、这一天
// 算没拉全、记一条争议（规则在 internal/flow/disputes.go）。这里列出、裁决：
//
//   - 列出（GET /api/flow/disputes）：按结算期、网易账号、组件、平台、日期筛，默认只列没裁决的；
//   - 裁决（POST /api/flow/disputes/resolve）：保留库里的（keep）或采用上游的（accept），选法三种——给编号、给一次拉取的
//     编号（整组：一笔订单从 B 天挪到 C 天时，C 天的增加已经照常写进去了，B 天的减少要整组采用才不会重复计入）、给组件 +
//     平台 + 一段日期。
//
// 权限：裁决改的是流水，后果是结算结果（没裁决的争议拦着默认计算，采用上游的会改分母），和录到账、计算同一类，要
// income.manage，并且要先完成身份确认（账务类操作，同录到账、计算、打款）。列出要 income.manage 或 income.view.all：
// 争议里有每件作品每天的订单数和钻石，和看全部流水是一个范围。
//
// 版本：上游候选值每变一次、这批争议的关联日每变一次，争议的版本加一。裁决时带上预览时看到的每一条（编号和版本；按批次、
// 按日期段选的也带上整组的每一条），事务里核对（flow.Store.ResolveDisputesSeenIn）：选中的、此刻还没裁决的各条和带来的
// 一条不差才裁决，否则整组不做，回答 409 dispute_changed，current 是此刻的各条。界面同时显示候选值的取数时刻
// （upstream_fetched_at）。
//
// 保留之前要拉到能拉到的最后一天：keep 选中的争议所在的「组件 × 平台」要在候选值那一次之后拉到过它能拉到的最后一天（还在
// 列表里的：今天拉到今天；已消失的：消失之后拉到消失那天），否则 409 keep_needs_pull（什么都没改）——订单挪到了别的日子时，
// 那边的变多先被看见、挂成关联日，再由人决定。
//
// 审计：flow 不写，这一层和裁决在同一个事务里写，每个"组件 × 平台"一行，动作 flow.disputes_resolved，对象是组件 ID，
// 详情是裁决、平台、网易账号、作品 ID、每一天的前后值（订单数、退款数、钻石、取数时刻、算不算拉全）和裁决时核对的版本。
// 审计写不成时裁决一起回滚：不会出现"流水改了却没有审计"。
const groupDisputes = "流水争议"

// actionDisputesResolved 是裁决流水争议的审计动作。
const actionDisputesResolved = "flow.disputes_resolved"

func (s *Server) routesDisputes(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/flow/disputes", Summary: "流水争议", Tags: []string{groupDisputes},
		Description: "按网易账号、平台（手机版在前）、组件、日期排。默认只列没裁决的（status=open），status=all 连裁决过的一起列。" +
			"period_id 是这个结算期的日期（含两端），与 from、to 一起给时取交集。每条带版本（version，裁决时放进 seen）和上游候选值的取数时刻" +
			"（upstream_fetched_at）；没裁决的带这批争议的关联日（linked_days）。",
	}, needAny("income.manage", "income.view.all")), s.listDisputes)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/flow/disputes/resolve", Summary: "裁决流水争议", Tags: []string{groupDisputes},
		Description: "在一个事务里裁决选中的、还没裁决的争议。decision：keep 保留库里的（这一天按库里原来的取数时刻和上游那次的取数时刻里较晚的" +
			"重新判断拉全；上游以后再给同一个值不再报），accept 采用上游的（写进上游的值和它的取数时刻；库里没有这一天的新写一行）。" +
			"kind 为 untrusted 的只能 accept。选法：ids，或 batch（同一次拉取的全部），" +
			"或 component_id + platform 加可选的 from、to；给了几样就同时满足几样。seen 是预览时看到的每一条的编号和版本（按批次、按日期段选的" +
			"也要带上整组的每一条）：选中的、此刻还没裁决的各条要和它一条不差，否则整组不做，409 dispute_changed，current 是此刻的各条（可能为空）。" +
			"回答裁决了的每一条和那一天流水的前后值。" +
			"错误：400 bad_selection（什么都没选）、400 invalid_input（给了 component_id 没给 platform、seen 为空等）、" +
			"400 bad_decision（keep 选中了 untrusted 的）、" +
			"409 keep_needs_pull（keep 之前，选中的争议所在的「组件 × 平台」要在候选值那一次之后拉到过它能拉到的最后一天：还在作品列表里的，" +
			"今天拉到过今天（「立即拉取一个组件」）；已消失的，消失之后补拉到过消失那天（「补拉已消失的平台」）；账号已停用、设了跳过拉取的拉不了，" +
			"要先恢复拉取。detail 按差什么分开写；什么都没改。accept 不受限）、" +
			"404 not_found（给的组件在这个平台上没有作品）、409 dispute_changed（选中的已经全部了结时 current 是空数组）。" +
			"要先完成身份确认（403 reauth_required，什么都没改）。",
	}, need("income.manage")), s.resolveDisputes)
}

// disputeView 是一条流水争议（flow.Dispute）。
type disputeView struct {
	ID                int64          `json:"id"`
	ComponentID       int64          `json:"component_id"`
	ComponentName     string         `json:"component_name" doc:"网易侧的作品名，可能为空（界面退回显示 item_id）"`
	ItemID            string         `json:"item_id" doc:"这个平台上的作品自己的 ID"`
	AccountID         int64          `json:"account_id"`
	AccountLabel      string         `json:"account_label"`
	Platform          string         `json:"platform" enum:"pe,pc"`
	Day               string         `json:"day"`
	Kind              string         `json:"kind" enum:"lead_zero,empty,shrunk,untrusted" doc:"lead_zero 开头一段变成零单、empty 整段为空、shrunk 这一天订单数变少、untrusted 这一天没拉全而同一段里相邻日的上游值被否过（上游给的未采信；只能采用上游的）"`
	Batch             string         `json:"batch" doc:"属于哪一次拉取（同一次的可以整组裁决）"`
	Version           int64          `json:"version" doc:"版本：上游候选值变了、或者这批争议的关联日变了（新挂上、量变了、不再是）都加一；裁决时放进 seen"`
	StoredMissing     bool           `json:"stored_missing" doc:"库里没有这一天（只有 untrusted）：stored 为全 0、stored_fetched_at 为 0"`
	Stored            totalsView     `json:"stored" doc:"库里的值（计算按它）"`
	StoredFetchedAt   int64          `json:"stored_fetched_at" doc:"库里那一行原来的取数时刻；0 = 不明"`
	Upstream          totalsView     `json:"upstream" doc:"上游最近一次给的值"`
	UpstreamFetchedAt int64          `json:"upstream_fetched_at" doc:"上游候选值那一次的取数开始时刻（Unix 秒）；之后上游的变化要重拉才看得到"`
	FirstSeenAt       int64          `json:"first_seen_at"`
	LastSeenAt        int64          `json:"last_seen_at"`
	Resolution        *string        `json:"resolution" enum:"keep,accept,superseded" doc:"null = 没裁决；keep 保留库里的、accept 采用上游的、superseded 没裁决之前上游又给了不少于库里的数（系统了结）"`
	ResolvedBy        *int64         `json:"resolved_by" doc:"裁决人；没裁决的、系统了结的、裁决人的账号已删除的为 null"`
	ResolvedByName    *string        `json:"resolved_by_name" doc:"裁决人现在的显示名；resolved_by 为 null 或账号已删除时为 null"`
	ResolvedByDeleted bool           `json:"resolved_by_deleted" doc:"裁决人的账号已删除（resolved_by 为 null）：界面显示「已删除的账号」（迁移 0027 之后删的才有）；没裁决的、系统了结的为 false"`
	ResolvedAt        *int64         `json:"resolved_at" doc:"null = 没裁决"`
	LinkedDays        []movedDayView `json:"linked_days" doc:"没裁决的：同一个「组件 × 平台」在这批争议的日子上一次核对无误之后订单变多过的日子（关联日，可能在别的结算期），裁决之前那些日子所在的期也可能多算；已裁决的、没有时为空数组"`
}

// movedDayView 是一批争议的一个关联日（ledger.MovedDay、flow.DisputeLink）：多出来的订单记在了哪个「组件 × 平台」的哪一天。
type movedDayView struct {
	ComponentID    int64  `json:"component_id"`
	Name           string `json:"name" doc:"网易侧的作品名，可能为空（界面退回显示 item_id）"`
	ItemID         string `json:"item_id" doc:"这个平台上的作品自己的 ID"`
	Platform       string `json:"platform" enum:"pe,pc"`
	Day            string `json:"day"`
	Period         string `json:"period" doc:"这一天所在的结算期（如 2026-12）；不在任何结算期里为空字符串"`
	OldOrders      int64  `json:"old_orders" doc:"这一天变多之前（被争议的日子上一次核对无误之后第一次变多之前）的订单数"`
	NewOrders      int64  `json:"new_orders" doc:"这一天此刻的订单数（比 old_orders 多）"`
	OldNetDiamonds int64  `json:"old_net_diamonds"`
	NewNetDiamonds int64  `json:"new_net_diamonds"`
}

func toMovedDayView(m ledger.MovedDay) movedDayView {
	return movedDayView{ComponentID: m.ComponentID, Name: m.ComponentName, ItemID: m.ItemID, Platform: m.Platform, Day: string(m.Day),
		Period: m.Period, OldOrders: m.OldOrders, NewOrders: m.NewOrders, OldNetDiamonds: m.OldNet, NewNetDiamonds: m.NewNet}
}

// disputeLookups 是拼争议视图要用的：每个上架项所属的组件、它在这个平台上的作品 ID，网易账号名，全部结算期（关联日在哪一期）。
type disputeLookups struct {
	listings map[int64]disputeListing
	labels   map[int64]string
	periods  []ledger.Period
}

type disputeListing struct {
	component *catalog.Component
	itemID    string
	platform  string
}

func (s *Server) loadDisputeLookups(ctx context.Context) (*disputeLookups, []catalog.Component, error) {
	components, err := s.deps.Catalog.ListComponents(ctx)
	if err != nil {
		return nil, nil, err
	}
	dir, err := s.accountDirectory(ctx)
	if err != nil {
		return nil, nil, err
	}
	periods, err := s.deps.Ledger.ListPeriods(ctx)
	if err != nil {
		return nil, nil, err
	}
	l := &disputeLookups{listings: map[int64]disputeListing{}, labels: dir.labels, periods: periods}
	for i := range components {
		c := &components[i]
		for _, p := range c.Platforms {
			l.listings[p.ID] = disputeListing{component: c, itemID: p.ItemID, platform: p.Platform}
		}
	}
	return l, components, nil
}

// periodOf 是 day 所在的结算期（"2026-11"）；不在任何结算期里为空。
func (l *disputeLookups) periodOf(day bjtime.Day) string {
	for _, p := range l.periods {
		if p.StartDay <= day && day <= p.EndDay {
			return p.Label()
		}
	}
	return ""
}

// loadBatchLinks 取这些争议里没裁决的各批次的关联日（flow.DisputeLinksOf；批次里已经没有没裁决的争议时为空）。
func (s *Server) loadBatchLinks(ctx context.Context, list []flow.Dispute) (map[string][]flow.DisputeLink, error) {
	out := map[string][]flow.DisputeLink{}
	for _, d := range list {
		if _, ok := out[d.Batch]; ok || d.Resolution != "" {
			continue
		}
		links, err := flow.DisputeLinksOf(ctx, s.deps.Flow.DB, d.Batch)
		if err != nil {
			return nil, err
		}
		out[d.Batch] = links
	}
	return out, nil
}

// disputeViews 转换一组争议（带上各批次的关联日）。
func (s *Server) disputeViews(ctx context.Context, look *disputeLookups, list []flow.Dispute, names map[int64]string) ([]disputeView, error) {
	links, err := s.loadBatchLinks(ctx, list)
	if err != nil {
		return nil, err
	}
	out := make([]disputeView, 0, len(list))
	for _, d := range list {
		out = append(out, look.view(d, names, links))
	}
	return out, nil
}

// view 转换一条争议。links 是各批次的关联日（loadBatchLinks）；没裁决的才带。
func (l *disputeLookups) view(d flow.Dispute, names map[int64]string, links map[string][]flow.DisputeLink) disputeView {
	v := disputeView{
		ID: d.ID, ComponentID: d.ComponentID, AccountID: d.AccountID, AccountLabel: l.labels[d.AccountID], Platform: d.Platform,
		Day: string(d.Day), Kind: d.Kind, Batch: d.Batch, Version: d.Version, StoredMissing: d.StoredMissing,
		Stored: toTotalsView(d.Stored), StoredFetchedAt: d.StoredAt, Upstream: toTotalsView(d.Upstream), UpstreamFetchedAt: d.UpstreamAt,
		FirstSeenAt: d.FirstSeenAt, LastSeenAt: d.LastSeenAt, ResolvedBy: d.ResolvedBy, ResolvedByDeleted: d.ResolvedByDeleted,
		LinkedDays: []movedDayView{},
	}
	if d.Resolution == "" {
		for _, k := range links[d.Batch] {
			m := ledger.MovedDay{ListingID: k.ListingID, Day: k.Day, Period: l.periodOf(k.Day), OldOrders: k.OldOrderCount,
				NewOrders: k.NewOrderCount, OldNet: k.OldNetDiamonds, NewNet: k.NewNetDiamonds}
			if li, ok := l.listings[k.ListingID]; ok {
				m.ComponentID, m.ComponentName, m.ItemID, m.Platform = li.component.ID, li.component.Name, li.itemID, li.platform
			}
			v.LinkedDays = append(v.LinkedDays, toMovedDayView(m))
		}
	}
	if li, ok := l.listings[d.ListingID]; ok {
		v.ComponentName, v.ItemID = li.component.Name, li.itemID
	}
	if d.Resolution != "" {
		r, at := d.Resolution, d.ResolvedAt
		v.Resolution, v.ResolvedAt = &r, &at
	}
	if d.ResolvedBy != nil {
		if name, ok := names[*d.ResolvedBy]; ok {
			v.ResolvedByName = &name
		}
	}
	return v
}

// userNames 是这些账号现在的显示名（账号已删除的不在结果里）。
func (s *Server) userNames(ctx context.Context, ids []int64) (map[int64]string, error) {
	out := map[int64]string{}
	for _, id := range ids {
		if _, ok := out[id]; ok {
			continue
		}
		var name string
		err := s.deps.Catalog.DB.QueryRowContext(ctx, `SELECT display_name FROM users WHERE id = ?`, id).Scan(&name)
		if errors.Is(err, sql.ErrNoRows) {
			continue
		}
		if err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, nil
}

type disputesQueryInput struct {
	PeriodID    int64  `query:"period_id" minimum:"1" doc:"只看这个结算期的日期"`
	AccountID   int64  `query:"account_id" minimum:"1" doc:"只看这个网易账号下的"`
	ComponentID int64  `query:"component_id" minimum:"1" doc:"只看这个组件的"`
	Platform    string `query:"platform" enum:"pe,pc" doc:"只看这个平台的"`
	From        string `query:"from" format:"date" doc:"争议日不早于这一天（北京日期，含）"`
	To          string `query:"to" format:"date" doc:"争议日不晚于这一天（含）"`
	Status      string `query:"status" enum:"open,all" default:"open" doc:"open 只列没裁决的（默认），all 连裁决过的一起列"`
}

func (s *Server) listDisputes(ctx context.Context, in *disputesQueryInput) (*body[[]disputeView], error) {
	out := []disputeView{}
	f := flow.DisputeFilter{AccountID: in.AccountID, Platform: in.Platform, OpenOnly: in.Status != "all"}
	var err error
	if in.From != "" {
		if f.From, err = bjtime.Parse(in.From); err != nil {
			return nil, errInvalidParam("query.from")
		}
	}
	if in.To != "" {
		if f.To, err = bjtime.Parse(in.To); err != nil {
			return nil, errInvalidParam("query.to")
		}
	}
	if in.PeriodID != 0 {
		p, err := s.deps.Ledger.GetPeriod(ctx, in.PeriodID)
		if err != nil {
			return nil, err
		}
		if f.From == "" || f.From < p.StartDay {
			f.From = p.StartDay
		}
		if f.To == "" || f.To > p.EndDay {
			f.To = p.EndDay
		}
	}
	if f.From != "" && f.To != "" && f.From > f.To {
		return respond(out), nil
	}
	look, components, err := s.loadDisputeLookups(ctx)
	if err != nil {
		return nil, err
	}
	if in.ComponentID != 0 {
		for _, c := range components {
			if c.ID != in.ComponentID {
				continue
			}
			for _, p := range c.Platforms {
				f.ListingIDs = append(f.ListingIDs, p.ID)
			}
		}
		if len(f.ListingIDs) == 0 {
			return respond(out), nil // 不存在的组件：和没有争议一样
		}
	}
	list, err := s.deps.Flow.Disputes(ctx, f)
	if err != nil {
		return nil, err
	}
	var by []int64
	for _, d := range list {
		if d.ResolvedBy != nil {
			by = append(by, *d.ResolvedBy)
		}
	}
	names, err := s.userNames(ctx, by)
	if err != nil {
		return nil, err
	}
	if out, err = s.disputeViews(ctx, look, list, names); err != nil {
		return nil, err
	}
	return respond(out), nil
}

type resolveDisputesInput struct {
	Body struct {
		Decision    string            `json:"decision" enum:"keep,accept" doc:"keep 保留库里的，accept 采用上游的"`
		IDs         []int64           `json:"ids,omitempty" maxItems:"500" doc:"争议的编号"`
		Batch       string            `json:"batch,omitempty" maxLength:"64" doc:"一次拉取的编号：这一次的争议整组裁决"`
		ComponentID int64             `json:"component_id,omitempty" minimum:"1" doc:"组件；要和 platform 一起给"`
		Platform    string            `json:"platform,omitempty" enum:"pe,pc" doc:"平台；要和 component_id 一起给"`
		From        string            `json:"from,omitempty" format:"date" doc:"和 component_id 一起给：争议日不早于这一天"`
		To          string            `json:"to,omitempty" format:"date" doc:"和 component_id 一起给：争议日不晚于这一天"`
		Seen        []seenDisputeView `json:"seen" minItems:"1" maxItems:"500" doc:"预览时看到的每一条争议的编号和版本（按批次、按日期段选的也要带上整组的每一条）"`
	}
}

// seenDisputeView 是裁决的人看到的一条争议：编号和版本。
type seenDisputeView struct {
	ID      int64 `json:"id" minimum:"1"`
	Version int64 `json:"version" minimum:"1"`
}

// disputeResolutionView 是裁决了的一条争议：裁决之后的样子，和那一天的流水裁决前后的值。
type disputeResolutionView struct {
	disputeView
	Before         totalsView `json:"before" doc:"那一天的流水，裁决之前"`
	After          totalsView `json:"after" doc:"那一天的流水，裁决之后"`
	CompleteBefore bool       `json:"complete_before" doc:"裁决之前那一天算不算拉全"`
	CompleteAfter  bool       `json:"complete_after" doc:"裁决之后那一天算不算拉全"`
}

type resolveDisputesView struct {
	Resolved []disputeResolutionView `json:"resolved" doc:"裁决了的争议，按组件 × 平台、日子"`
}

func (s *Server) resolveDisputes(ctx context.Context, in *resolveDisputesInput) (*body[resolveDisputesView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	b := in.Body
	sel := flow.DisputeSelection{IDs: b.IDs, Batch: b.Batch}
	if (b.ComponentID != 0) != (b.Platform != "") {
		return nil, errInvalidInput("组件和平台要一起给")
	}
	if b.ComponentID == 0 && (b.From != "" || b.To != "") {
		return nil, errInvalidInput("日期要和组件、平台一起给")
	}
	var err error
	if b.From != "" {
		if sel.From, err = bjtime.Parse(b.From); err != nil {
			return nil, errInvalidParam("body.from")
		}
	}
	if b.To != "" {
		if sel.To, err = bjtime.Parse(b.To); err != nil {
			return nil, errInvalidParam("body.to")
		}
	}
	look, components, err := s.loadDisputeLookups(ctx)
	if err != nil {
		return nil, err
	}
	if b.ComponentID != 0 {
		for _, c := range components {
			for _, p := range c.Platforms {
				if c.ID == b.ComponentID && p.Platform == b.Platform {
					sel.ListingID = p.ID
				}
			}
		}
		if sel.ListingID == 0 {
			return nil, errNoSuchDispute()
		}
	}
	seen := make(map[int64]int64, len(b.Seen))
	for _, v := range b.Seen {
		if _, dup := seen[v.ID]; dup {
			return nil, errInvalidInput("seen 里的编号重复")
		}
		seen[v.ID] = v.Version
	}
	p := principalOf(ctx)
	by := p.UserID
	var resolved []flow.DisputeResolution
	err = db.Tx(ctx, s.deps.Flow.DB, func(tx *sql.Tx) error {
		var err error
		if resolved, err = s.deps.Flow.ResolveDisputesSeenIn(ctx, tx, sel, seen, b.Decision, &by); err != nil {
			return err
		}
		return s.recordResolutions(ctx, tx, resolved, b.Decision, look)
	})
	var changed *flow.DisputesChangedError
	if errors.As(err, &changed) {
		return nil, s.errDisputesChanged(ctx, look, changed)
	}
	var behind *flow.KeepNeedsPullError
	if errors.As(err, &behind) {
		return nil, errKeepNeedsPull(look, behind)
	}
	if err != nil {
		return nil, err
	}
	names := map[int64]string{by: p.DisplayName}
	out := resolveDisputesView{Resolved: make([]disputeResolutionView, 0, len(resolved))}
	for _, r := range resolved {
		out.Resolved = append(out.Resolved, disputeResolutionView{
			disputeView: look.view(r.Dispute, names, nil), Before: toTotalsView(r.Before), After: toTotalsView(r.After),
			CompleteBefore: r.CompleteBefore, CompleteAfter: r.CompleteAfter,
		})
	}
	return respond(out), nil
}

// errDisputesChanged 是 409 dispute_changed：带上选中的、此刻还没裁决的各条（current）。
func (s *Server) errDisputesChanged(ctx context.Context, look *disputeLookups, e *flow.DisputesChangedError) error {
	var by []int64
	for _, d := range e.Current {
		if d.ResolvedBy != nil {
			by = append(by, *d.ResolvedBy)
		}
	}
	names, err := s.userNames(ctx, by)
	if err != nil {
		return err
	}
	current, err := s.disputeViews(ctx, look, e.Current, names)
	if err != nil {
		return err
	}
	he := toHTTPError(ctx, e)
	he.Current = &current
	return he
}

func errNoSuchDispute() error {
	return newHTTPError(http.StatusNotFound, "not_found", "待裁决的流水争议不存在")
}

// errKeepNeedsPull 是 409 keep_needs_pull：这几条所在的「组件 × 平台」在候选值那一次之后还没拉到过它能拉到的最后一天，不能
// 保留。说明按差什么分开写（flow.KeepNeedsPullError.Describe），每条写哪件作品、哪个平台、哪天。
func errKeepNeedsPull(look *disputeLookups, e *flow.KeepNeedsPullError) error {
	return newHTTPError(http.StatusConflict, "keep_needs_pull", e.Describe(func(d flow.Dispute) string {
		name := ""
		if li, ok := look.listings[d.ListingID]; ok {
			name = li.component.Name
			if name == "" {
				name = li.itemID
			}
		}
		return strings.TrimSpace(name + " " + platformName(d.Platform) + " " + string(d.Day))
	}))
}

// recordResolutions 在裁决的事务 tx 里写审计：每个"组件 × 平台"一行（动作 flow.disputes_resolved，对象是组件 ID），详情是
// 裁决、平台、网易账号、作品 ID、每一天的前后值（裁决之前库里没有这一天的带 "stored_missing": true）。
func (s *Server) recordResolutions(ctx context.Context, tx *sql.Tx, list []flow.DisputeResolution, decision string, look *disputeLookups) error {
	type group struct {
		d    flow.Dispute
		days []map[string]any
	}
	var order []int64
	groups := map[int64]*group{}
	for _, r := range list {
		g := groups[r.ListingID]
		if g == nil {
			g = &group{d: r.Dispute}
			groups[r.ListingID] = g
			order = append(order, r.ListingID)
		}
		day := map[string]any{
			"dispute_id": r.ID, "version": r.Version, "day": string(r.Day), "kind": r.Kind, "batch": r.Batch,
			"before": totalsDetail(r.Before, r.BeforeAt), "after": totalsDetail(r.After, r.AfterAt),
			"complete_before": r.CompleteBefore, "complete_after": r.CompleteAfter,
		}
		if r.StoredMissing {
			day["stored_missing"] = true // 裁决之前库里没有这一天，before 是全 0
		}
		g.days = append(g.days, day)
	}
	p := principalOf(ctx)
	for _, id := range order {
		g := groups[id]
		itemID := ""
		if li, ok := look.listings[id]; ok {
			itemID = li.itemID
		}
		detail := map[string]any{"decision": decision, "platform": g.d.Platform, "account_id": g.d.AccountID,
			"item_id": itemID, "days": g.days}
		if err := audit.Record(ctx, tx, auditEntryOf(p, actionDisputesResolved, strconv.FormatInt(g.d.ComponentID, 10), detail,
			s.now())); err != nil {
			return err
		}
	}
	return nil
}

// totalsDetail 是审计详情里一天的流水：订单数、退款数、钻石和取数时刻。
func totalsDetail(t flow.Totals, fetchedAt int64) map[string]any {
	return map[string]any{"order_count": t.OrderCount, "refund_count": t.RefundCount, "gross_diamonds": t.GrossDiamonds,
		"refund_diamonds": t.RefundDiamonds, "net_diamonds": t.NetDiamonds, "fetched_at": fetchedAt}
}
