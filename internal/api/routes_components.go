package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
	"arris/internal/works"
)

// 接口组「组件」。组件是平台从各网易账号下自动发现的作品（"网易账号 + item_id"），没有新建、删除、改名、关联；
// 能改的只有负责人、拉取间隔、备注、按平台跳过拉取，以及带生效日期的分成比例。组件在各平台的上架情况只是组件的
// 一个数组（platforms），对外没有独立的"上架项"：按平台的设置用"组件 + 平台代号"来指。
// 同一件作品在手机版和电脑版上是两个作品 ID（电脑版那件用关联字段指向手机版的），平台把它们合成一个组件：
// 组件的 item_id 是主 ID（有手机版时是手机版的），每个平台的 item_id 是这个平台上的作品自己的 ID。
// "立即拉取一个组件"在接口组「拉取」里（routes_sync.go）。
// 规则（比例合计 100%、同一天重设是覆盖、间隔范围、负责人存在……）都在 catalog 里，这一层原样传过去；
// 审计（items.updated、items.skip_sync_set、items.ratios_set、items.ratios_deleted）由 catalog 在同一个事务里写。
const groupComponents = "组件"

func (s *Server) routesComponents(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/components", Summary: "组件列表", Tags: []string{groupComponents},
		Description: "全部组件（按 id），每个带各平台的上架情况和拉取状态、负责人、今天生效的分成比例、从未上架（never_listed）、" +
			"免费（free）、要设分成比例（needs_shares，同待处理事项）。",
	}, need("items.view")), s.listComponents)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/components/{component_id}", Summary: "组件详情", Tags: []string{groupComponents},
	}, need("items.view")), s.getComponent)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPatch, Path: "/api/components/{component_id}", Summary: "修改组件", Tags: []string{groupComponents},
		Description: "只改带了的字段。owner_member_id、sync_interval_minutes 传 null 是清除（间隔清除后跟随全局默认），" +
			"不传是不改；notes 传空字符串是清空。名字跟随网易，不能改。",
	}, need("items.manage")), s.updateComponent)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPatch, Path: "/api/components/{component_id}/platforms/{platform}", Summary: "按平台设置是否跳过拉取",
		Tags:        []string{groupComponents},
		Description: "免费作品、前置模组等没有流水的平台设成跳过：不再拉它的流水、不查缺口；库里已有的流水照常计入结算。组件没有在这个平台上架时 404。",
	}, need("items.manage")), s.setComponentPlatform)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/components/{component_id}/shares", Summary: "分成比例历史", Tags: []string{groupComponents},
		Description: "全部分成比例，生效日期新的在前；第一项是当前（或将来）生效的那一套。每套带设置人的显示名（created_by_name）。",
	}, need("items.view")), s.listShares)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/components/{component_id}/shares", Summary: "设置一套分成比例", Tags: []string{groupComponents},
		Description: "从 effective_from 起生效，直到下一套开始；同一天已有一套时替换它。合计必须正好 10000（100%），每位成员只能出现一次。" +
			"要先完成身份确认（403 reauth_required，什么都没改）。",
	}, need("items.manage")), s.setShares)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodDelete, Path: "/api/components/{component_id}/shares/{set_id}", Summary: "删除一套分成比例",
		Tags:        []string{groupComponents},
		Description: "已经算过的结算期不受影响（那里存的是当时的快照）。要先完成身份确认（403 reauth_required，什么都没删）。",
	}, need("items.manage")), s.deleteShares)
}

// componentPlatformView 是组件在一个平台上的上架情况（web/src/types/components.ts 的 ComponentPlatform），
// 多一个 sync：这个平台的拉取状态。
type componentPlatformView struct {
	ListingID    int64          `json:"listing_id" doc:"上架项的编号（作品操作 /api/works/{listing_id}/… 用它）"`
	Platform     string         `json:"platform" enum:"pe,pc"`
	ItemID       string         `json:"item_id" doc:"这个平台上的作品自己的 ID（拿去网易查这个平台用它）。同一件作品的电脑版和手机版是两个 ID，所以两个平台都上架时电脑版的和组件的 item_id 不同"`
	Status       string         `json:"status" doc:"网易侧的上架状态原文，如 online / reviewing"`
	PriceType    string         `json:"price_type" doc:"网易侧的计价方式原文，如 diamond / free"`
	Price        int64          `json:"price" doc:"售价（钻石）"`
	OnlineTime   string         `json:"online_time" doc:"网易返回的上架时间原文，只作显示：它会被后来的时间覆盖（下架再上架、平台侧的批量操作），不决定从哪天起要拉全（见 listed_from）"`
	ListedFrom   string         `json:"listed_from" doc:"上架下限（北京日期）：平台亲眼看见它从未上架变成上架的那一次，定格成那时最后一次确认它还没上架的那一天，之后不变；这一天之前的日子不要求拉全。空字符串 = 没有下限（第一次见到就已经上架的、升级之前就上架了的），每天都要拉全"`
	SkipSync     bool           `json:"skip_sync" doc:"这个平台不拉流水、不查缺口；库里已有的流水照常计入结算"`
	MissingSince *int64         `json:"missing_since" doc:"网易作品列表里已经看不到它的起始时间；null = 还在"`
	NeverListed  bool           `json:"never_listed" doc:"这个平台从未上架：没有上架时间、状态不是 online、也从没确认上架过（见过一次上架或卖过就永远不是）"`
	Free         bool           `json:"free" doc:"这个平台免费（price_type 是 free）"`
	Sync         *syncStateView `json:"sync" doc:"拉取状态；跳过拉取的平台为 null"`
	// DeletedOnNetease：b103。
	DeletedOnNetease *int64 `json:"deleted_on_netease" doc:"平台在网易上删掉了这件作品的那次作品操作（done 的删除）的编号；没有时 null（这时 missing_since 不为 null 是网易上找不到、不是平台删的）"`
}

// componentView 是组件（web/src/types/components.ts 的 Component），多出 account_label、owner_member_name、
// current_shares 三个字段（只有 items.view、没有 members.view 和 settings.netease 的人也要能看懂）。
type componentView struct {
	ID                  int64                   `json:"id"`
	AccountID           int64                   `json:"account_id"`
	AccountLabel        string                  `json:"account_label" doc:"网易账号在平台里的名字，如「账号 1」"`
	ItemID              string                  `json:"item_id" doc:"组件的主 ID（19 位数字，按字符串处理）：有手机版时是手机版的作品 ID，只在电脑版上架的是电脑版的。各平台自己的 ID 见 platforms[].item_id"`
	Name                string                  `json:"name" doc:"网易侧的作品名；可能为空，界面退回显示 item_id"`
	OwnerMemberID       *int64                  `json:"owner_member_id"`
	OwnerMemberName     *string                 `json:"owner_member_name"`
	SyncIntervalMinutes *int64                  `json:"sync_interval_minutes" doc:"null = 跟随全局默认"`
	Notes               string                  `json:"notes"`
	Platforms           []componentPlatformView `json:"platforms" doc:"上架了哪些平台，手机版（pe）在前"`
	CurrentShares       *shareSetView           `json:"current_shares" doc:"今天生效的分成比例；还没设过时为 null"`
	NeverListed         bool                    `json:"never_listed" doc:"每个平台都从未上架（platforms[].never_listed 都是 true；一个平台都没有的不算）"`
	Free                bool                    `json:"free" doc:"每个平台都免费（一个平台都没有的不算）"`
	NeedsShares         bool                    `json:"needs_shares" doc:"今天没有生效的分成比例、却有过流水（各平台净钻石合计大于 0，设了跳过拉取的平台库里已有的流水也算）：与待处理事项的 shares_missing 同一口径"`
}

// shareEntryView、shareSetView 是 web/src/types/components.ts 的 ShareEntry、ShareSet。
type shareEntryView struct {
	MemberID   int64  `json:"member_id"`
	MemberName string `json:"member_name"`
	RatioBps   int    `json:"ratio_bps" doc:"万分比，4000 = 40%"`
}

type shareSetView struct {
	ID               int64            `json:"id"`
	ComponentID      int64            `json:"component_id"`
	EffectiveFrom    string           `json:"effective_from" doc:"北京日期，从这天起生效"`
	Note             string           `json:"note"`
	CreatedAt        int64            `json:"created_at"`
	CreatedBy        *int64           `json:"created_by" doc:"设置它的账号 id；没记设置人（系统设置、旧数据）或账号已删除时为 null"`
	CreatedByName    *string          `json:"created_by_name" doc:"设置人现在的显示名；没记设置人（系统设置、旧数据）或账号已删除时为 null"`
	CreatedByDeleted bool             `json:"created_by_deleted" doc:"设置人的账号已删除（created_by、created_by_name 为 null）：界面显示「已删除的账号」（迁移 0027 之后删的才有）；没记设置人的为 false"`
	Entries          []shareEntryView `json:"entries"`
}

// toShareSetView 转换一套比例；creators 是 catalog.ShareCreatorNames 取来的设置人显示名（键是比例的 id）。
func toShareSetView(set *catalog.ShareSet, creators map[int64]string) *shareSetView {
	if set == nil {
		return nil
	}
	v := &shareSetView{ID: set.ID, ComponentID: set.ComponentID, EffectiveFrom: string(set.EffectiveFrom),
		Note: set.Note, CreatedAt: set.CreatedAt, CreatedBy: set.CreatedBy, CreatedByDeleted: set.CreatedByDeleted,
		Entries: make([]shareEntryView, 0, len(set.Entries))}
	if name, ok := creators[set.ID]; ok {
		v.CreatedByName = &name
	}
	for _, e := range set.Entries {
		v.Entries = append(v.Entries, shareEntryView{MemberID: e.MemberID, MemberName: e.MemberName, RatioBps: e.RatioBps})
	}
	return v
}

// shareCreators 一次取出这些比例的设置人显示名。
func (s *Server) shareCreators(ctx context.Context, sets ...*catalog.ShareSet) (map[int64]string, error) {
	ids := make([]int64, 0, len(sets))
	for _, set := range sets {
		if set != nil && set.CreatedBy != nil {
			ids = append(ids, set.ID)
		}
	}
	return s.deps.Catalog.ShareCreatorNames(ctx, ids)
}

// componentLookups 是拼组件视图要用的几张表，各一次查询，与组件个数无关。
type componentLookups struct {
	labels   map[int64]string             // 网易账号名
	members  map[int64]string             // 成员名
	shares   map[int64]*catalog.ShareSet  // 今天生效的分成比例，键是组件 ID
	creators map[int64]string             // 那些比例的设置人显示名，键是比例的 id
	states   map[int64]flow.State         // 拉取状态，键是 listing ID
	coverage map[int64]flow.CoverageApart // 最近 62 天实际拉全了的情况（争议日另算），键是 listing ID
	unshared map[int64]bool               // 要设分成比例的组件（pending.SharesMissing）
	deleted  map[int64]int64              // 平台在网易上删掉了的：listing ID → 那次删除操作（works.DeletedOps）
}

// loadComponentLookups 取拼 components 这些组件的视图要用的表。
func (s *Server) loadComponentLookups(ctx context.Context, components ...catalog.Component) (*componentLookups, error) {
	dir, err := s.accountDirectory(ctx)
	if err != nil {
		return nil, err
	}
	members, err := s.deps.Catalog.ListMembers(ctx)
	if err != nil {
		return nil, err
	}
	shares, err := s.deps.Catalog.AllSharesOn(ctx, s.deps.Catalog.DB, s.today())
	if err != nil {
		return nil, err
	}
	sets := make([]*catalog.ShareSet, 0, len(shares))
	for _, set := range shares {
		sets = append(sets, set)
	}
	creators, err := s.shareCreators(ctx, sets...)
	if err != nil {
		return nil, err
	}
	states, err := s.deps.Flow.States(ctx)
	if err != nil {
		return nil, err
	}
	coverage, err := s.recentCoverage(ctx, components...)
	if err != nil {
		return nil, err
	}
	missing, err := s.pendingFinder().SharesMissing(ctx, components, s.today())
	if err != nil {
		return nil, err
	}
	deleted, err := works.DeletedOps(ctx, s.deps.Catalog.DB)
	if err != nil {
		return nil, err
	}
	l := &componentLookups{labels: dir.labels, members: make(map[int64]string, len(members)), shares: shares,
		creators: creators, states: states, coverage: coverage, unshared: make(map[int64]bool, len(missing)), deleted: deleted}
	for _, id := range missing {
		l.unshared[id] = true
	}
	for _, m := range members {
		l.members[m.ID] = m.Name
	}
	return l, nil
}

func (l *componentLookups) view(c catalog.Component) componentView {
	v := componentView{
		ID: c.ID, AccountID: c.AccountID, AccountLabel: l.labels[c.AccountID], ItemID: c.ItemID, Name: c.Name,
		OwnerMemberID: c.OwnerMemberID, SyncIntervalMinutes: c.SyncIntervalMinutes, Notes: c.Notes,
		Platforms:     make([]componentPlatformView, 0, len(c.Platforms)),
		CurrentShares: toShareSetView(l.shares[c.ID], l.creators),
		NeverListed:   c.NeverListed(),
		Free:          len(c.Platforms) > 0,
		NeedsShares:   l.unshared[c.ID],
	}
	if c.OwnerMemberID != nil {
		if name, ok := l.members[*c.OwnerMemberID]; ok {
			v.OwnerMemberName = &name
		}
	}
	for _, p := range c.Platforms {
		v.Free = v.Free && p.Free()
		v.Platforms = append(v.Platforms, componentPlatformView{
			ListingID: p.ID, Platform: p.Platform, ItemID: p.ItemID, Status: p.Status, PriceType: p.PriceType, Price: p.Price, OnlineTime: p.OnlineTime,
			ListedFrom: string(p.ListedFrom), SkipSync: p.SkipSync, MissingSince: p.MissingSince, NeverListed: p.NeverListed(), Free: p.Free(),
			Sync: syncView(c.ID, p, l.states, l.coverage),
		})
		if op, ok := l.deleted[p.ID]; ok {
			v.Platforms[len(v.Platforms)-1].DeletedOnNetease = &op
		}
	}
	return v
}

func (s *Server) listComponents(ctx context.Context, _ *struct{}) (*body[[]componentView], error) {
	components, err := s.deps.Catalog.ListComponents(ctx)
	if err != nil {
		return nil, err
	}
	l, err := s.loadComponentLookups(ctx, components...)
	if err != nil {
		return nil, err
	}
	out := make([]componentView, 0, len(components))
	for _, c := range components {
		out = append(out, l.view(c))
	}
	return respond(out), nil
}

type componentIDInput struct {
	ComponentID int64 `path:"component_id"`
}

// componentDetail 返回一个组件的完整视图；不存在时是 catalog 的 404「组件不存在」。
func (s *Server) componentDetail(ctx context.Context, id int64) (*body[componentView], error) {
	c, err := s.deps.Catalog.GetComponent(ctx, id)
	if err != nil {
		return nil, err
	}
	l, err := s.loadComponentLookups(ctx, *c)
	if err != nil {
		return nil, err
	}
	return respond(l.view(*c)), nil
}

func (s *Server) getComponent(ctx context.Context, in *componentIDInput) (*body[componentView], error) {
	return s.componentDetail(ctx, in.ComponentID)
}

type updateComponentInput struct {
	ComponentID int64 `path:"component_id"`
	Body        struct {
		OwnerMemberID       Nullable[int64] `json:"owner_member_id,omitempty" doc:"负责人；传 null 是清除，不传是不改"`
		SyncIntervalMinutes Nullable[int64] `json:"sync_interval_minutes,omitempty" doc:"拉取间隔（分钟，5–1440）；传 null 是跟随全局默认，不传是不改"`
		Notes               *string         `json:"notes,omitempty" nullable:"true" doc:"备注，最多 500 字；传空字符串是清空，不传或 null 是不改"`
	}
}

func (s *Server) updateComponent(ctx context.Context, in *updateComponentInput) (*body[componentView], error) {
	_, err := s.deps.Catalog.UpdateComponent(ctx, in.ComponentID, catalog.ComponentPatch{
		Notes:       in.Body.Notes,
		SetOwner:    in.Body.OwnerMemberID.Set,
		Owner:       in.Body.OwnerMemberID.Value,
		SetInterval: in.Body.SyncIntervalMinutes.Set,
		Interval:    in.Body.SyncIntervalMinutes.Value,
	})
	if err != nil {
		return nil, err
	}
	return s.componentDetail(ctx, in.ComponentID)
}

type componentPlatformInput struct {
	ComponentID int64  `path:"component_id"`
	Platform    string `path:"platform" enum:"pe,pc" doc:"pe 手机版，pc 电脑版"`
	Body        struct {
		SkipSync bool `json:"skip_sync" doc:"true = 这个平台不拉流水、不参与结算"`
	}
}

func (s *Server) setComponentPlatform(ctx context.Context, in *componentPlatformInput) (*body[componentView], error) {
	if err := s.deps.Catalog.SetSkipSync(ctx, in.ComponentID, in.Platform, in.Body.SkipSync); err != nil {
		return nil, err
	}
	return s.componentDetail(ctx, in.ComponentID)
}

func (s *Server) listShares(ctx context.Context, in *componentIDInput) (*body[[]shareSetView], error) {
	// 组件不存在时 404（ShareHistory 本身对不存在的组件返回空）。
	if _, err := s.deps.Catalog.GetComponent(ctx, in.ComponentID); err != nil {
		return nil, err
	}
	sets, err := s.deps.Catalog.ShareHistory(ctx, in.ComponentID)
	if err != nil {
		return nil, err
	}
	ptrs := make([]*catalog.ShareSet, len(sets))
	for i := range sets {
		ptrs[i] = &sets[i]
	}
	creators, err := s.shareCreators(ctx, ptrs...)
	if err != nil {
		return nil, err
	}
	out := make([]shareSetView, 0, len(sets))
	for _, set := range ptrs {
		out = append(out, *toShareSetView(set, creators))
	}
	return respond(out), nil
}

type shareInputView struct {
	MemberID int64 `json:"member_id"`
	RatioBps int   `json:"ratio_bps" doc:"万分比，4000 = 40%"`
}

type setSharesInput struct {
	ComponentID int64 `path:"component_id"`
	Body        struct {
		EffectiveFrom string           `json:"effective_from" doc:"生效日期（北京日期 YYYY-MM-DD）"`
		Note          string           `json:"note,omitempty" doc:"说明，最多 200 字"`
		Entries       []shareInputView `json:"entries" doc:"各成员的比例，合计必须是 10000"`
	}
}

func (s *Server) setShares(ctx context.Context, in *setSharesInput) (*body[*shareSetView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	entries := make([]catalog.ShareInput, 0, len(in.Body.Entries))
	for _, e := range in.Body.Entries {
		entries = append(entries, catalog.ShareInput{MemberID: e.MemberID, RatioBps: e.RatioBps})
	}
	by := principalOf(ctx).UserID
	// 日期格式由 catalog 检查（400 bad_date），这里不预先校验，免得错误代号变成 invalid_input。
	set, err := s.deps.Catalog.SetShares(ctx, in.ComponentID, bjtime.Day(in.Body.EffectiveFrom), entries, in.Body.Note, &by)
	if err != nil {
		return nil, err
	}
	creators, err := s.shareCreators(ctx, set)
	if err != nil {
		return nil, err
	}
	return respond(toShareSetView(set, creators)), nil
}

type shareSetIDInput struct {
	ComponentID int64 `path:"component_id"`
	SetID       int64 `path:"set_id"`
}

func (s *Server) deleteShares(ctx context.Context, in *shareSetIDInput) (*body[okBody], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	if err := s.deps.Catalog.DeleteShareSet(ctx, in.ComponentID, in.SetID); err != nil {
		return nil, err
	}
	return okResponse(), nil
}
