package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"math/big"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"time"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/estimate"
	"arris/internal/ledger"
	"arris/internal/netease"
	"arris/internal/statements"
)

// 接口组「收益预估」：本期收益预估、网易结算单（带两种时间窗的对照）、预估的设定。
//
// 预估照参考实现的模型（internal/estimate）算每个"网易账号 × 手机版"本期到昨天的流水，生态费率用最近一个能反推的月份的（反推
// 不出来 30%，管理员可以手动设），电脑版没有模型、只给流水。每人预估应得：把每个"账号 × 手机版"预估的主数字（税后；企业就是
// 税前，因为不估税）当成"到账"交给 ledger.Distribute，比例取今天生效的那套——公账留存、没登记组件的处理和正式结算完全一样。
// 不定格、不进结余、不写库。
//
// 权限照结算期：income.view.all 看全部；只有 income.view.own 时 accounts 为空、公账为 null，members 只有自己（绑定的成员）。
// 结算单列表要 income.view.all；设定要 income.manage，改要身份确认、记审计（income.estimate_settings_updated）。
const groupEstimate = "收益预估"

func (s *Server) routesEstimate(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/estimate", Summary: "本期收益预估", Tags: []string{groupEstimate},
		Description: "period 不带时是今天所在的结算期；格式不对 400 bad_period。只算到昨天（through_day），今天的流水不计入（today_synced_at 是它拉到了几点）。" +
			"手机版按参考实现的模型估（model），电脑版只给流水（supported 为 false，model 为 null）。进行中的期本期总流水外推会过 5000 万钻时" +
			"（projection.crosses_cap）主数字用不含激励的（main 为 without_incentives），否则用含激励的；已经结束的期不外推。每人预估应得（members）" +
			"跟着主数字走，比例取进行中的期今天生效的、已经结束的期结算日那天生效的。" +
			"只有 income.view.own 时 accounts 为空数组、company_fen 为 null，members 只有自己。算好的结果缓存几分钟（流水、争议、结算单、比例、设定变了马上失效）；" +
			"每人每分钟最多 30 次，超了 429 rate_limited（带 retry_after）。合计越界时 422 amount_overflow。",
	}, needScope("income.view")), s.getEstimate)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/statements", Summary: "网易结算单", Tags: []string{groupEstimate},
		Description: "金额是分。每张带对照（compare）：这个月按结算期（period）、自然月（natural）两种时间窗各自的平台钻石合计、和结算单 total_diamond 的差、" +
			"那段日子流水齐不齐、反推出的生态费率（无效时 reason 写明为什么）。listed 为假的是网易最近一次已经不再列出的。reads 是各「账号 × 平台」读结算单的进度。" +
			"platform 只能是 pe、pc（400 bad_platform）。结果缓存几分钟；每人每分钟最多 30 次，超了 429 rate_limited。",
	}, need("income.view.all")), s.listStatements)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/estimate/settings", Summary: "收益预估的设定", Tags: []string{groupEstimate},
	}, need("income.manage")), s.getEstimateSettings)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/estimate/history", Summary: "生态费率与预估的历史", Tags: []string{groupEstimate},
		Description: "按月份（新的在前）列出每个「账号 × 手机版」网易还列着的结算单：税前、总钻石，按现在的时间窗反推的生态费率（无效的带原因），" +
			"那段日子平台的净钻石、流水齐不齐，以及当时按 30% 会估成多少（模型的税前，含激励）与实际税前的差。画生态费率的曲线和「预估 vs 实际」用。" +
			"结果缓存几分钟；每人每分钟最多 30 次，超了 429 rate_limited。",
	}, need("income.view.all")), s.getEstimateHistory)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPut, Path: "/api/estimate/settings", Summary: "修改收益预估的设定", Tags: []string{groupEstimate},
		Description: "没带的项不改；eco_rate_ppm 带 null 是改回自动。时间窗不认识 400 bad_window，费率不在 0–999999 400 bad_eco_rate。" +
			"要先完成身份确认（403 reauth_required，什么都没改）。改了记审计 income.estimate_settings_updated；和现在一样时什么都不写。返回改后的设定。",
	}, need("income.manage")), s.putEstimateSettings)
}

// ───── 设定 ─────

type estimateSettingsView struct {
	Window     string `json:"window" enum:"period,natural" doc:"结算单的月份对哪段日子：period 结算期（上月结算日的次日到本月结算日），natural 自然月"`
	EcoRatePPM *int64 `json:"eco_rate_ppm" doc:"手动设的生态费率（百万分之，如 350000 = 35%）；null = 自动（最近 3 个月里能反推的，反推不出来 300000）"`
}

func toEstimateSettingsView(st statements.Settings) estimateSettingsView {
	return estimateSettingsView{Window: st.Window, EcoRatePPM: st.EcoPPM}
}

func (s *Server) getEstimateSettings(ctx context.Context, _ *struct{}) (*body[estimateSettingsView], error) {
	st, err := statements.LoadSettingsIn(ctx, s.deps.Statements.DB)
	if err != nil {
		return nil, err
	}
	return respond(toEstimateSettingsView(st)), nil
}

type estimateSettingsInput struct {
	Body struct {
		Window     *string         `json:"window,omitempty" doc:"period 或 natural；不带不改"`
		EcoRatePPM Nullable[int64] `json:"eco_rate_ppm,omitempty" doc:"百万分之，0 ≤ 值 < 1000000；null 改回自动；不带不改"`
	}
}

func (s *Server) putEstimateSettings(ctx context.Context, in *estimateSettingsInput) (*body[estimateSettingsView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	by := principalOf(ctx).UserID
	// 读、合并、写在同一个事务里（statements.UpdateSettings）：两个人同时各改一项时不会把对方的改回去。
	st, err := s.deps.Statements.UpdateSettings(ctx, func(cur *statements.Settings) {
		if in.Body.Window != nil {
			cur.Window = *in.Body.Window
		}
		if in.Body.EcoRatePPM.Set {
			cur.EcoPPM = in.Body.EcoRatePPM.Value // 范围由 statements 检查（400 bad_eco_rate）
		}
	}, &by)
	if err != nil {
		return nil, err
	}
	return respond(toEstimateSettingsView(st)), nil
}

// ───── 本期预估 ─────

type estimateInput struct {
	Period string `query:"period" doc:"结算期，如 2026-12；不带时是今天所在的结算期"`
}

var periodLabelRe = regexp.MustCompile(`^(\d{4})-(\d{2})$`)

// parsePeriodLabel 认 YYYY-MM（年 2000–2100、月 1–12）；不认时 400 bad_period。空串是今天所在的结算期。
func parsePeriodLabel(label string, today bjtime.Day) (year, month int, err error) {
	if label == "" {
		t := today.Start()
		year, month = t.Year(), int(t.Month())
		if t.Day() > ledger.SettlementDay(year, month) {
			next := time.Date(year, time.Month(month)+1, 1, 0, 0, 0, 0, time.UTC)
			year, month = next.Year(), int(next.Month())
		}
		return year, month, nil
	}
	m := periodLabelRe.FindStringSubmatch(label)
	if m != nil {
		year, _ = strconv.Atoi(m[1])
		month, _ = strconv.Atoi(m[2])
	}
	if m == nil || year < 2000 || year > 2100 || month < 1 || month > 12 {
		return 0, 0, apperr.BadRequest("bad_period", "结算期应写成 YYYY-MM，如 2026-12")
	}
	return year, month, nil
}

type estimateView struct {
	Period        string                  `json:"period" doc:"如 2026-12"`
	StartDay      string                  `json:"start_day" doc:"北京日期，含"`
	EndDay        string                  `json:"end_day" doc:"北京日期，含，即结算日"`
	ThroughDay    *string                 `json:"through_day" doc:"算到哪天（含）：昨天，这一期已经结束的是结算日；这一期还没有过完的一天时为 null（全部是 0）"`
	DaysTotal     int                     `json:"days_total" doc:"这一期的天数"`
	DaysCounted   int                     `json:"days_counted" doc:"start_day 到 through_day 的天数"`
	TodaySyncedAt *int64                  `json:"today_synced_at" doc:"今天的流水最近一次拉到的时刻（Unix 秒，不计入预估）；今天不在这一期里、或者今天还没拉过时为 null"`
	Window        string                  `json:"window" enum:"period,natural" doc:"结算单的月份对哪段日子（反推费率时用，见 /api/estimate/settings）"`
	Accounts      []estimateAccountView   `json:"accounts" doc:"各「账号 × 平台」，手机版在前；只有 income.view.own 时为空数组"`
	Members       []estimateMemberView    `json:"members" doc:"每人预估应得（按成员编号）；只有 income.view.own 时只有自己（没有预估应得时 estimated_fen 为 0），没绑定成员时为空数组"`
	CompanyFen    *int64                  `json:"company_fen" doc:"各「账号 × 手机版」预估里留在公账的合计（没登记比例的组件那部分）；只有 income.view.own 时为 null"`
	Deductions    *estimateDeductionsView `json:"deductions" doc:"用的扣除项和各自扣了多少；只有 income.view.own 时为 null"`
}

type estimateAccountView struct {
	AccountID     int64              `json:"account_id"`
	AccountLabel  string             `json:"account_label"`
	Platform      string             `json:"platform" enum:"pe,pc"`
	Supported     bool               `json:"supported" doc:"有没有模型：手机版 true，电脑版 false（只给流水）"`
	PayType       *string            `json:"pay_type" doc:"网易的结算类型原文（company_owned、individual_withhold、individual_owned……）；还没读到时为 null"`
	Diamonds      int64              `json:"diamonds" doc:"本期到 through_day 的净钻石（flow_daily.net_diamonds 之和，设了跳过拉取的照算）"`
	GrossDiamonds int64              `json:"gross_diamonds" doc:"同上，含退款"`
	FlowFen       int64              `json:"flow_fen" doc:"流水（分）：净钻石 ÷ 100 元，即与 diamonds 相同"`
	Flow          estimateFlowView   `json:"flow"`
	Model         *estimateModelView `json:"model" doc:"手机版的模型预估；电脑版为 null"`
}

// estimateFlowView 是本期到 through_day 的流水齐不齐（同结算期详情的 coverage 口径）。不齐时预估偏低。
type estimateFlowView struct {
	Complete     bool              `json:"complete" doc:"没有拦计算的缺口、没裁决的流水争议、关联日"`
	Components   int               `json:"components" doc:"要拉流水的「组件 × 平台」个数"`
	Incomplete   int               `json:"incomplete" doc:"有缺口的「组件 × 平台」个数"`
	MissingDays  int               `json:"missing_days" doc:"缺的「组件 × 平台 × 天」"`
	DisputedDays int               `json:"disputed_days" doc:"没裁决的流水争议的天数"`
	LinkedDays   int               `json:"linked_days" doc:"关联日的天数"`
	BadDays      int               `json:"bad_days" doc:"有上面任何一样的日子数（外推时这些日子不算已过的天数）"`
	Gaps         []estimateGapView `json:"gaps" doc:"缺流水的「组件 × 平台」，最多 50 项"`
}

type estimateGapView struct {
	ComponentID int64    `json:"component_id"`
	Name        string   `json:"name"`
	ItemID      string   `json:"item_id"`
	MissingDays int      `json:"missing_days"`
	Ranges      []string `json:"ranges" doc:"连续的写成「开始~结束」，单独一天只写日期；最多 10 段"`
}

type estimateAmountsView struct {
	PretaxFen   int64 `json:"pretax_fen"`
	TaxFen      int64 `json:"tax_fen" doc:"只有 individual_withhold 才估税，别的为 0"`
	AfterTaxFen int64 `json:"after_tax_fen"`
}

type estimateModelView struct {
	SDiamonds          int64                    `json:"s_diamonds" doc:"模型用的本期总流水 S（单件是负数的按 0）"`
	EcoRatePPM         int64                    `json:"eco_rate_ppm" doc:"所用的生态费率（百万分之）"`
	EcoRateSource      string                   `json:"eco_rate_source" enum:"derived,default,manual" doc:"derived 从最近一个能反推的月份来，default 反推不出来用 30%，manual 管理员手动设的"`
	EcoRateDerived     *estimateReversalView    `json:"eco_rate_derived" doc:"eco_rate_source 为 derived 时：从哪个月反推的、那个月的 A、W"`
	Lookback           []estimateReversalView   `json:"lookback" doc:"往前找过的月份（最近的在前，最多 3 个）各自的反推结果；手动设了费率时为空数组"`
	RebateRatePPM      int64                    `json:"rebate_rate_ppm" doc:"分成返还比例 r（百万分之）"`
	WFen               int64                    `json:"w_fen" doc:"零生态费时的分成 W（不含激励）"`
	ShareFen           int64                    `json:"share_fen" doc:"分成合计 = W × (1 − 生态费率)"`
	ModuleIncentiveFen int64                    `json:"module_incentive_fen" doc:"模组激励合计（模型估的）"`
	FlowIncentiveFen   int64                    `json:"flow_incentive_fen" doc:"流水激励（模型估的）"`
	IncentivesFen      int64                    `json:"incentives_fen" doc:"两样激励合计"`
	Capped             bool                     `json:"capped" doc:"s_diamonds 已经到 5000 万钻：没有模组激励、流水激励"`
	Projection         estimateProjectionView   `json:"projection"`
	Main               string                   `json:"main" enum:"with_incentives,without_incentives" doc:"主数字用的是哪一组：外推会过 5000 万钻时 without_incentives，否则 with_incentives"`
	PretaxFen          int64                    `json:"pretax_fen" doc:"主数字：税前"`
	TaxFen             int64                    `json:"tax_fen" doc:"主数字：税"`
	AfterTaxFen        int64                    `json:"after_tax_fen" doc:"主数字：税后（交给分成的「到账」就是它）"`
	WithIncentives     estimateAmountsView      `json:"with_incentives" doc:"含激励的一组"`
	WithoutIncentives  estimateAmountsView      `json:"without_incentives" doc:"不含激励的一组"`
	DistributableFen   int64                    `json:"distributable_fen" doc:"主数字扣了税费、共有成本以后照正式结算的规则分出的可分配额（组件成本从这里面再扣）"`
	CompanyFen         int64                    `json:"company_fen" doc:"同上，留在公账的部分"`
	Deduction          estimateRowDeductionView `json:"deduction" doc:"这一行按扣除项扣了多少（同结算期：税费、共有成本、组件成本）"`
	DeductionFen       int64                    `json:"deduction_fen" doc:"扣除合计 = deduction.tax_fen + cost_fen + component_cost_fen"`
	NetFen             int64                    `json:"net_fen" doc:"净额 = after_tax_fen − deduction_fen：成员预估应得与公账的合计（members 是扣之后的数）"`
	RebateFen          int64                    `json:"return_fen" doc:"share_fen 里分成返还的部分"`
	BaseShareFen       int64                    `json:"base_share_fen" doc:"share_fen 里开发者分成（不含返还）的部分 = share_fen − return_fen"`
	PretaxAtBaseline   int64                    `json:"pretax_at_baseline_fen" doc:"同样的流水、生态费按 30% 算的税前（主数字那一组：含不含激励同 main）"`
	TierCounts         []int                    `json:"tier_counts" doc:"模组激励各档（下标 0–5，降档、封顶之后）的作品数；0 档是没有模组激励的"`
	FlowYuan           string                   `json:"flow_yuan" doc:"月总流水折合的元（s_diamonds ÷ 100，两位小数的字符串）"`
	UnregisteredItems  int                      `json:"unregistered_items" doc:"items 里没设分成比例的作品个数（registered 为 false）"`
	Items              []estimateItemView       `json:"items" doc:"本期有流水的上架项，按流水从高到低"`
}

type estimateReversalView struct {
	Month      string `json:"month" doc:"结算单的月份"`
	Window     string `json:"window" enum:"period,natural"`
	From       string `json:"from" doc:"那段日子的第一天"`
	To         string `json:"to" doc:"那段日子的最后一天"`
	Valid      bool   `json:"valid"`
	Reason     string `json:"reason" doc:"无效时为什么：no_statement 这个月还没有结算单（只看网易最近一次还列着的）、ambiguous 这个月还列着的不止一张、bad_status 结算单的状态是 fail 或 need_modify、flow_incomplete 那段日子流水不齐或还没过完、no_flow W 为 0、out_of_range 算出来不在 15%～50%；有效时为空字符串"`
	AFen       *int64 `json:"a_fen" doc:"A = 税前收益 − 畅玩计划收益 − 激励收益（结算单上的）；没有结算单时为 null"`
	WFen       *int64 `json:"w_fen" doc:"那段日子的 W；没有结算单时为 null"`
	EcoRatePPM *int64 `json:"eco_rate_ppm" doc:"反推出的费率（百万分之）；无效时为 null"`
}

type estimateProjectionView struct {
	ElapsedDays       int    `json:"elapsed_days" doc:"已过的天数：days_counted 里流水齐的日子"`
	TotalDays         int    `json:"total_days"`
	ProjectedDiamonds *int64 `json:"projected_diamonds" doc:"线性外推的本期总流水：流水齐的那些天的钻石 ÷ elapsed_days × total_days（分子分母同一批日子）；这一期已经结束、或 elapsed_days 不到 3 天时为 null。只外推钻石、不外推钱"`
	CrossesCap        bool   `json:"crosses_cap" doc:"现在没到 5000 万钻、外推会到；已经结束的期为 false"`
	CapDiamonds       int64  `json:"cap_diamonds" doc:"5000 万钻"`
}

type estimateItemView struct {
	ComponentID  int64  `json:"component_id"`
	Name         string `json:"name"`
	ItemID       string `json:"item_id"`
	Diamonds     int64  `json:"diamonds"`
	ShareRatePPM int64  `json:"share_rate_ppm" doc:"开发者分成比例 s（百万分之）"`
	IncomeFen    int64  `json:"income_fen" doc:"所得（分成，含返还）；各项之和等于 share_fen"`
	RebateFen    int64  `json:"return_fen" doc:"其中分成返还；各项之和等于账号的 return_fen"`
	BaseFen      int64  `json:"base_fen" doc:"其中开发者分成（不含返还）= income_fen − return_fen"`
	Tier         int    `json:"tier" doc:"模组激励档位（0–5，降档、封顶之后）"`
	IncentiveFen int64  `json:"incentive_fen"`
	SubtotalFen  int64  `json:"subtotal_fen" doc:"小计 = income_fen + incentive_fen"`
	Registered   bool   `json:"registered" doc:"这件作品的组件有生效的分成比例（进行中的期看今天的，结束了的看结算日的）；没有的钱留在公账，界面按结算期的口径可以不列"`
}

// estimateRowDeductionView 是预估里一个「账号 × 手机版」按扣除项扣了多少。
type estimateRowDeductionView struct {
	TaxFen           int64 `json:"tax_fen" doc:"税费合计"`
	CostFen          int64 `json:"cost_fen" doc:"共有成本合计（范围是全部或这一行的）"`
	NetFen           int64 `json:"net_fen" doc:"= 主数字 − 税费 − 共有成本：照正式结算的规则分的数"`
	ComponentCostFen int64 `json:"component_cost_fen" doc:"这一行的组件成本合计"`
	Capped           bool  `json:"capped" doc:"税费或共有成本比主数字还多，扣到 0 为止了"`
}

// estimateDeductionsView 是预估用的扣除项。
type estimateDeductionsView struct {
	Source         string                      `json:"source" enum:"period,previous,none" doc:"period 这一期的；previous 这一期还没建，沿用它建出来会抄到的那一份（最近的上一期里按比例的税费、范围不是组件的共有成本，不指向已停用账号；固定金额不抄）；none 没有"`
	From           string                      `json:"from" doc:"那一份来自哪一期（如 2026-11）；none 时为空字符串"`
	Items          []deductionView             `json:"items"`
	TaxFen         int64                       `json:"tax_fen" doc:"各「账号 × 手机版」税费合计"`
	CostFen        int64                       `json:"cost_fen" doc:"共有成本合计（范围是全部或某个「账号 × 平台」的）"`
	ComponentCosts []estimateComponentCostView `json:"component_costs" doc:"各组件的成本（只有这一期建了、设了组件成本时才有）"`
	NetFen         int64                       `json:"net_fen" doc:"扣完以后分给成员和公账的合计"`
}

// estimateComponentCostView 是预估里一个组件的成本。
type estimateComponentCostView struct {
	ComponentID int64  `json:"component_id"`
	AccountID   int64  `json:"account_id" doc:"这个组件所在的网易账号"`
	Name        string `json:"name"`
	AllottedFen int64  `json:"allotted_fen" doc:"这个组件预估分到的"`
	CostFen     int64  `json:"cost_fen" doc:"扣了多少"`
	Capped      bool   `json:"capped" doc:"成本超过了它预估分到的：只扣到分到的为止，它的成员预估应得是 0"`
}

// estimateDeductionsOf 拼预估的扣除项。
func estimateDeductionsOf(items []ledger.Deduction, from string, exists bool, settled *ledger.Settlement,
	listings map[int64]ledger.WindowListing, listAcct map[int64]*ledger.WindowAccount) estimateDeductionsView {
	componentNames := map[int64]string{}
	componentAccount := map[int64]int64{}
	for id, l := range listings {
		componentNames[l.ComponentID] = l.ComponentName
		if wa := listAcct[id]; wa != nil {
			componentAccount[l.ComponentID] = wa.AccountID
		}
	}
	v := estimateDeductionsView{Source: "none", From: from, Items: []deductionView{}, ComponentCosts: []estimateComponentCostView{}}
	switch {
	case exists:
		v.Source = "period"
	case from != "":
		v.Source = "previous"
	}
	if len(items) == 0 && !exists {
		v.Source, v.From = "none", ""
	}
	for _, d := range items {
		v.Items = append(v.Items, toDeductionView(d, componentNames))
	}
	for _, r := range settled.Rows {
		v.TaxFen += r.TaxFen
		v.CostFen += r.CostFen
		v.NetFen += r.NetFen - r.ComponentCostFen
	}
	for _, c := range settled.Components {
		v.ComponentCosts = append(v.ComponentCosts, estimateComponentCostView{ComponentID: c.ComponentID, AccountID: componentAccount[c.ComponentID],
			Name: componentNames[c.ComponentID], AllottedFen: c.AllottedFen, CostFen: c.CostFen, Capped: c.Capped})
	}
	return v
}

type estimateMemberView struct {
	MemberID     int64                    `json:"member_id"`
	MemberName   string                   `json:"member_name"`
	EstimatedFen int64                    `json:"estimated_fen"`
	Items        []estimateMemberItemView `json:"items" doc:"按「组件 × 平台」分开，合计等于 estimated_fen"`
}

type estimateMemberItemView struct {
	ComponentID  int64  `json:"component_id"`
	Name         string `json:"name"`
	ItemID       string `json:"item_id"`
	AccountID    int64  `json:"account_id"`
	AccountLabel string `json:"account_label"`
	Platform     string `json:"platform" enum:"pe,pc"`
	RatioBps     int    `json:"ratio_bps"`
	EstimatedFen int64  `json:"estimated_fen"`
}

// windowCache 是一次回答里读过的时间窗（同一段日子只读一次）。
type windowCache struct {
	r    *ledger.Reader
	byAt map[[3]bjtime.Day]*ledger.Window
}

func (c *windowCache) get(ctx context.Context, from, to, sharesOn bjtime.Day) (*ledger.Window, error) {
	key := [3]bjtime.Day{from, to, sharesOn}
	if w, ok := c.byAt[key]; ok {
		return w, nil
	}
	w, err := c.r.Window(ctx, from, to, sharesOn)
	if err != nil {
		return nil, err
	}
	c.byAt[key] = w
	return w, nil
}

// reversalOf 反推一个月：rows 是这个"账号 × 手机版"这个月的结算单。
func reversalOf(ctx context.Context, wc *windowCache, accountID int64, month, window string, rows []statements.Row) (estimate.Candidate,
	estimateReversalView, error) {
	from, to, err := statements.MonthRange(month, window)
	if err != nil {
		return estimate.Candidate{}, estimateReversalView{}, err
	}
	c := estimate.Candidate{Month: month, Window: window}
	v := estimateReversalView{Month: month, Window: window, From: string(from), To: string(to)}
	switch len(rows) {
	case 0:
		c.Reversal.Reason = estimate.ReasonNoStatement
	case 1:
		w, err := wc.get(ctx, from, to, "")
		if err != nil {
			return c, v, err
		}
		c.Reversal = reverseIn(w, accountID, rows[0].Statement)
		a, wf := c.Reversal.AFen, c.Reversal.WFen
		v.AFen, v.WFen = &a, &wf
	default:
		c.Reversal.Reason = estimate.ReasonAmbiguous
	}
	v.Valid, v.Reason = c.Reversal.Valid, c.Reversal.Reason
	if c.Reversal.Valid {
		r := c.Reversal.EcoPPM
		v.EcoRatePPM = &r
	}
	return c, v, nil
}

// reverseIn 在时间窗 w 里反推账号 accountID 手机版的一张结算单 st：那段日子要已经过完、流水齐，结算单的状态能用。
func reverseIn(w *ledger.Window, accountID int64, st netease.Statement) estimate.Reversal {
	wa := w.Account(accountID, catalog.PlatformPE)
	var items []estimate.Item
	complete := w.Ended()
	if wa != nil {
		complete = complete && wa.Complete()
		for _, l := range wa.Listings {
			items = append(items, estimate.Item{ID: l.ListingID, Diamonds: l.Totals.NetDiamonds})
		}
	}
	return estimate.Reverse(items, complete, estimate.Statement{IncomeFen: st.IncomeFen, PlayPlanFen: st.PlayPlanFen,
		IncentiveFen: st.IncentiveFen, Status: st.Status})
}

func toEstimateFlowView(wa *ledger.WindowAccount) estimateFlowView {
	c := wa.Coverage
	v := estimateFlowView{Complete: wa.Complete(), Components: c.Components, Incomplete: c.Incomplete, MissingDays: c.MissingDays,
		DisputedDays: len(c.Disputes), LinkedDays: len(c.Links), BadDays: len(wa.BadDays), Gaps: []estimateGapView{}}
	for _, g := range c.Gaps {
		if !g.Blocking {
			continue
		}
		if len(v.Gaps) == maxGapViews {
			break
		}
		gv := estimateGapView{ComponentID: g.ComponentID, Name: g.ComponentName, ItemID: g.ItemID, MissingDays: g.MissingDays, Ranges: []string{}}
		for _, r := range g.Ranges {
			if len(gv.Ranges) == maxGapRanges {
				break
			}
			gv.Ranges = append(gv.Ranges, rangeView(r))
		}
		v.Gaps = append(v.Gaps, gv)
	}
	return v
}

func (s *Server) getEstimate(ctx context.Context, in *estimateInput) (*body[estimateView], error) {
	p := principalOf(ctx)
	if err := s.reads.check(p.UserID, "estimate"); err != nil {
		return nil, err
	}
	today := s.today()
	year, month, err := parsePeriodLabel(in.Period, today)
	if err != nil {
		return nil, err
	}
	label := ledger.Period{Year: year, Month: month}.Label()
	key, err := s.estimateKey(ctx, label, today)
	if err != nil {
		return nil, err
	}
	full, err := s.results.get(ctx, key, s.now, func(cctx context.Context) (any, error) {
		return s.computeEstimate(cctx, year, month, today)
	})
	if err != nil {
		return nil, err
	}
	return respond(full.(*estimateFull).forScope(scopeOf(ctx, "income.view"))), nil
}

// estimateFull 是算好的整份预估（看全部的人看到的样子），缓存的就是它；按权限裁剪在出口做（forScope）。names 是全部成员的名字
// （只有 .own 的人这一期没有应得时，给他那一行用）。
type estimateFull struct {
	view  estimateView
	names map[int64]string
}

// forScope 按看的人的范围裁剪：income.view.all 原样；只有 .own 时 accounts 为空、公账为 null，members 只有绑定的成员（这一期
// 没有应得时给一行 0），没绑定成员时为空。返回的是一份新的值，不改缓存里的。
func (f *estimateFull) forScope(sc dataScope) estimateView {
	v := f.view
	if sc.All {
		return v
	}
	v.Accounts, v.CompanyFen, v.Members, v.Deductions = []estimateAccountView{}, nil, []estimateMemberView{}, nil
	if sc.MemberID == nil {
		return v
	}
	mine := estimateMemberView{MemberID: *sc.MemberID, MemberName: f.names[*sc.MemberID], Items: []estimateMemberItemView{}}
	for _, m := range f.view.Members {
		if m.MemberID == *sc.MemberID {
			mine = m
		}
	}
	v.Members = append(v.Members, mine)
	return v
}

// estimateKey 是预估缓存的键：结算期、今天、设定（时间窗与费率），加上会影响结果的几样数据的"版本"——用到的那些日子的流水
// （最近一次取数的时刻、行数、净钻石之和）、没裁决的流水争议、结算单和读结算单的进度、分成比例。都是便宜的聚合（流水按日子上的
// 索引只读这几个月的行）。账号名、结算类型、作品目录、成员名字的变化不在键里，等缓存到期（estimateCacheTTL）。
func (s *Server) estimateKey(ctx context.Context, label string, today bjtime.Day) (string, error) {
	var key string
	err := db.ReadTx(ctx, s.deps.Catalog.DB, func(tx *sql.Tx) error {
		settings, err := statements.LoadSettingsIn(ctx, tx)
		if err != nil {
			return err
		}
		first := statements.PrevMonth(label, estimate.MaxLookback)
		y, m, _ := parsePeriodLabel(first, today)
		from, _ := ledger.PeriodRange(y, m) // 往前找的最早那个月：按结算期的时间窗比按自然月的开始得早
		ver, err := dataVersion(ctx, tx, from)
		if err != nil {
			return err
		}
		key = fmt.Sprintf("estimate|%s|%s|%s|%s|%s", label, today, settings.Window, ppmKey(settings.EcoPPM), ver)
		return nil
	})
	return key, err
}

func ppmKey(p *int64) string {
	if p == nil {
		return "auto"
	}
	return strconv.FormatInt(*p, 10)
}

// dataVersion 是 from 起的流水、没裁决的争议、结算单和读结算单进度、分成比例的"版本"（几样聚合拼成的串）：这些数据变了它就变。
func dataVersion(ctx context.Context, q db.Querier, from bjtime.Day) (string, error) {
	var fAt, fN, fNet, dN, dVer, dMax, rOK, shSets, shMax, shEntries, shBps, pN, pRev int64
	var stmts string
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(fetched_at), 0), COUNT(*), COALESCE(SUM(net_diamonds), 0)
		FROM flow_daily WHERE day >= ?`, string(from)).Scan(&fAt, &fN, &fNet); err != nil {
		return "", err
	}
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(version), 0), COALESCE(MAX(id), 0) FROM flow_disputes
		WHERE resolution IS NULL`).Scan(&dN, &dVer, &dMax); err != nil {
		return "", err
	}
	// 结算单只有几百张：整张表要用到的几列拼起来取摘要（状态、金额、最近一次看到的时刻变了都算）。
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(group_concat(v, ';'), '') FROM (SELECT id || ',' || month || ',' || income_fen || ',' ||
		play_plan_fen || ',' || incentive_fen || ',' || total_diamond || ',' || status || ',' || last_seen_at AS v FROM netease_statements ORDER BY id)`).
		Scan(&stmts); err != nil {
		return "", err
	}
	sum := sha256.Sum256([]byte(stmts))
	if err := q.QueryRowContext(ctx, `SELECT COALESCE(MAX(last_ok_at), 0) FROM netease_statement_reads`).Scan(&rOK); err != nil {
		return "", err
	}
	if err := q.QueryRowContext(ctx, `SELECT (SELECT COUNT(*) FROM share_sets), (SELECT COALESCE(MAX(id), 0) FROM share_sets),
		(SELECT COUNT(*) FROM share_entries), (SELECT COALESCE(SUM(ratio_bps * member_id), 0) FROM share_entries)`).
		Scan(&shSets, &shMax, &shEntries, &shBps); err != nil {
		return "", err
	}
	// 结算期和扣除项（改一次版本加一，新建结算期时照抄上一期按比例的）。
	if err := q.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(deductions_revision), 0) FROM periods`).Scan(&pN, &pRev); err != nil {
		return "", err
	}
	return fmt.Sprintf("f%d.%d.%d|d%d.%d.%d|s%x.%d|r%d.%d.%d.%d|p%d.%d", fAt, fN, fNet, dN, dVer, dMax, sum[:8], rOK,
		shSets, shMax, shEntries, shBps, pN, pRev), nil
}

// computeEstimate 算整份预估（看全部的人看到的样子：各账号、每一位成员、公账），不看是谁在看。
func (s *Server) computeEstimate(ctx context.Context, year, month int, today bjtime.Day) (*estimateFull, error) {
	start, end := ledger.PeriodRange(year, month)
	label := ledger.Period{Year: year, Month: month}.Label()
	through := min(end, today.AddDays(-1))
	ended := end < today
	// 比例：进行中的期用今天生效的，已经结束的期用结算日那天生效的（和正式结算一样）。
	sharesOn := min(today, end)
	v := estimateView{Period: label, StartDay: string(start), EndDay: string(end), DaysTotal: start.DaysUntil(end) + 1,
		Accounts: []estimateAccountView{}, Members: []estimateMemberView{}}
	if through >= start {
		t := string(through)
		v.ThroughDay = &t
		v.DaysCounted = start.DaysUntil(through) + 1
	}
	s.results.computes.Add(1)

	type memberKey struct{ member, listing int64 }
	var (
		names    map[int64]string
		earned   = map[memberKey]int64{}
		bps      = map[memberKey]int{}
		listings = map[int64]ledger.WindowListing{}
		listAcct = map[int64]*ledger.WindowAccount{}
		company  int64
		peRows   []ledger.SettleRow
		peIndex  []int // peRows[i] 是 v.Accounts 的第几项
	)
	err := s.deps.Ledger.Read(ctx, func(r *ledger.Reader) error {
		q := r.Querier()
		settings, err := statements.LoadSettingsIn(ctx, q)
		if err != nil {
			return err
		}
		v.Window = settings.Window
		if start <= today && today <= end {
			var at *int64
			if err := q.QueryRowContext(ctx, `SELECT MAX(fetched_at) FROM flow_daily WHERE day = ?`, string(today)).Scan(&at); err != nil {
				return err
			}
			v.TodaySyncedAt = at
		}
		payTypes, err := statements.PayTypesIn(ctx, q)
		if err != nil {
			return err
		}
		if names, err = memberNamesIn(ctx, q); err != nil {
			return err
		}
		wc := &windowCache{r: r, byAt: map[[3]bjtime.Day]*ledger.Window{}}
		cur, err := wc.get(ctx, start, through, sharesOn)
		if err != nil {
			return err
		}
		var months []string
		for i := 1; i <= estimate.MaxLookback; i++ {
			months = append(months, statements.PrevMonth(label, i))
		}
		// 只认网易最近一次还列着的结算单（不再列出的留在库里，不拿来反推）。
		rows, err := statements.ListIn(ctx, q, statements.Filter{Platform: catalog.PlatformPE, Months: months, OnlyListed: true})
		if err != nil {
			return err
		}
		for i := range cur.Accounts {
			wa := &cur.Accounts[i]
			av := estimateAccountView{AccountID: wa.AccountID, AccountLabel: wa.AccountLabel, Platform: wa.Platform,
				Supported: wa.Platform == catalog.PlatformPE, Diamonds: wa.Totals.NetDiamonds, GrossDiamonds: wa.Totals.GrossDiamonds,
				FlowFen: wa.Totals.NetDiamonds, Flow: toEstimateFlowView(wa)}
			if pt, ok := payTypes[wa.AccountID]; ok {
				av.PayType = &pt
			}
			for _, l := range wa.Listings {
				listings[l.ListingID], listAcct[l.ListingID] = l, wa
			}
			if av.Supported {
				m, err := s.estimateModel(ctx, wc, wa, settings, rows, months, payTypes[wa.AccountID], v.DaysCounted, v.DaysTotal, ended)
				if err != nil {
					return err
				}
				av.Model = m
				// 交给分配的"到账"：预估的主数字（税后；企业不估税，就是税前）。
				peRows = append(peRows, ledger.SettleRow{AccountID: wa.AccountID, Platform: wa.Platform, BankFen: m.AfterTaxFen,
					TotalDiamonds: wa.Totals.NetDiamonds, Items: wa.Items})
				peIndex = append(peIndex, len(v.Accounts))
			}
			v.Accounts = append(v.Accounts, av)
		}
		// 扣除项：这一期的（还没建就用它建出来会抄到的那一份：上一期按比例的项，固定金额不抄）先扣税费、共有成本，A2 照正式结算
		// 的规则分，再扣组件成本（只有这一期建了、设了组件成本时才有）。预估里扣不下去不报错：扣到 0 为止、组件成本最多扣到它分到
		// 的，标出来。预估只有手机版的模型（peRows）：有电脑版到账时，全部范围的固定金额在预估里全落在手机版上，比正式结算扣得多。
		items, from, exists, err := ledger.DeductionsFor(ctx, q, year, month)
		if err != nil {
			return err
		}
		componentOf := map[int64]int64{}
		for _, wa := range cur.Accounts {
			for _, l := range wa.Listings {
				componentOf[l.ListingID] = l.ComponentID
			}
		}
		settled, err := ledger.Settle(peRows, items, ledger.SettleOptions{ComponentOf: componentOf, Lenient: true})
		if err != nil {
			return err
		}
		ded := estimateDeductionsOf(items, from, exists, settled, listings, listAcct)
		v.Deductions = &ded
		for i, sr := range settled.Rows {
			m := v.Accounts[peIndex[i]].Model
			m.DistributableFen, m.CompanyFen = sr.Dist.DistributableFen, sr.Dist.CompanyFen
			m.Deduction = estimateRowDeductionView{TaxFen: sr.TaxFen, CostFen: sr.CostFen, NetFen: sr.NetFen,
				ComponentCostFen: sr.ComponentCostFen, Capped: sr.Capped}
			m.DeductionFen = sr.TaxFen + sr.CostFen + sr.ComponentCostFen
			m.NetFen = m.AfterTaxFen - m.DeductionFen
			company += sr.Dist.CompanyFen
			for _, sh := range sr.Dist.Shares {
				k := memberKey{sh.MemberID, sh.ListingID}
				earned[k] += sh.Fen
				bps[k] = sh.Bps
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}

	// 每人预估应得：按成员汇总，按"组件 × 平台"列出（顺序同结算期详情：账号、平台、组件）。
	byMember := map[int64]*estimateMemberView{}
	keys := make([]memberKey, 0, len(earned))
	for k := range earned {
		keys = append(keys, k)
	}
	order := map[acctPlatform]int{}
	for i, a := range v.Accounts {
		order[acctPlatform{a.AccountID, a.Platform}] = i
	}
	slices.SortFunc(keys, func(a, b memberKey) int {
		la, lb := listAcct[a.listing], listAcct[b.listing]
		return cmp.Or(cmp.Compare(a.member, b.member),
			cmp.Compare(order[acctPlatform{la.AccountID, la.Platform}], order[acctPlatform{lb.AccountID, lb.Platform}]),
			cmp.Compare(listings[a.listing].ComponentID, listings[b.listing].ComponentID))
	})
	for _, k := range keys {
		m := byMember[k.member]
		if m == nil {
			m = &estimateMemberView{MemberID: k.member, MemberName: names[k.member], Items: []estimateMemberItemView{}}
			byMember[k.member] = m
		}
		l, wa := listings[k.listing], listAcct[k.listing]
		m.EstimatedFen += earned[k]
		m.Items = append(m.Items, estimateMemberItemView{ComponentID: l.ComponentID, Name: l.ComponentName, ItemID: l.ItemID,
			AccountID: wa.AccountID, AccountLabel: wa.AccountLabel, Platform: wa.Platform, RatioBps: bps[k], EstimatedFen: earned[k]})
	}
	ids := make([]int64, 0, len(byMember))
	for id := range byMember {
		ids = append(ids, id)
	}
	slices.Sort(ids)
	for _, id := range ids {
		v.Members = append(v.Members, *byMember[id])
	}
	v.CompanyFen = &company
	return &estimateFull{view: v, names: names}, nil
}

// ───── 缓存 ─────

// estimateCacheTTL 是算好的预估、结算单列表在缓存里最多留多久（键里的数据变了马上失效，见 estimateKey、statementsKey）。
const estimateCacheTTL = 3 * time.Minute

// estimateCacheMax 是缓存最多几份（不同的结算期、设定、时刻）。
const estimateCacheMax = 64

// resultCache 缓存算好的整份结果（裁剪之前的），同一个键并发时只算一次（后到的等先到的算完，各自按自己的范围裁剪）。
type resultCache struct {
	mu       sync.Mutex
	entries  map[string]*cacheEntry
	computes atomic.Int64 // 真正算了几次（测试用）
}

type cacheEntry struct {
	done chan struct{}
	val  any
	err  error
	at   time.Time
}

// get 取键 key 的结果：缓存里有、没过期就用；正有人在算就等它；否则自己算（用不随请求取消的 ctx，免得先到的人断开连接害得等着的人
// 一起失败）。算出错的不留。
func (c *resultCache) get(ctx context.Context, key string, now func() time.Time, compute func(context.Context) (any, error)) (any, error) {
	c.mu.Lock()
	if c.entries == nil {
		c.entries = map[string]*cacheEntry{}
	}
	if e, ok := c.entries[key]; ok {
		select {
		case <-e.done:
			if e.err == nil && now().Sub(e.at) < estimateCacheTTL {
				c.mu.Unlock()
				return e.val, nil
			}
		default:
			c.mu.Unlock()
			select {
			case <-e.done:
				return e.val, e.err
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}
	}
	if len(c.entries) >= estimateCacheMax {
		for k, e := range c.entries {
			select {
			case <-e.done:
				if e.err != nil || now().Sub(e.at) >= estimateCacheTTL || len(c.entries) >= estimateCacheMax {
					delete(c.entries, k)
				}
			default:
			}
		}
	}
	e := &cacheEntry{done: make(chan struct{})}
	c.entries[key] = e
	c.mu.Unlock()

	e.val, e.err = compute(context.WithoutCancel(ctx))
	e.at = now()
	close(e.done)
	if e.err != nil {
		c.mu.Lock()
		if c.entries[key] == e {
			delete(c.entries, key)
		}
		c.mu.Unlock()
	}
	return e.val, e.err
}

// acctPlatform 是一个"网易账号 × 平台"。
type acctPlatform struct {
	accountID int64
	platform  string
}

// estimateModel 算一个"账号 × 手机版"的模型预估（不含分配）：费率（手动的，或者往前找最多 3 个月反推的，都没有时 30%）、模型、外推、
// 主数字。rows 是前 3 个月的手机版结算单（各账号），months 是那 3 个月（最近的在前）。
func (s *Server) estimateModel(ctx context.Context, wc *windowCache, wa *ledger.WindowAccount, settings statements.Settings,
	rows []statements.Row, months []string, payType string, counted, total int, ended bool) (*estimateModelView, error) {
	m := &estimateModelView{Lookback: []estimateReversalView{}, Items: []estimateItemView{}}
	var cands []estimate.Candidate
	if settings.EcoPPM == nil {
		for _, month := range months {
			var mine []statements.Row
			for _, r := range rows {
				if r.AccountID == wa.AccountID && r.Statement.Month == month {
					mine = append(mine, r)
				}
			}
			c, rv, err := reversalOf(ctx, wc, wa.AccountID, month, settings.Window, mine)
			if err != nil {
				return nil, err
			}
			cands = append(cands, c)
			m.Lookback = append(m.Lookback, rv)
		}
	}
	rate := estimate.PickRate(settings.EcoPPM, cands)
	m.EcoRatePPM, m.EcoRateSource = rate.PPM, rate.Source
	if rate.Derived != nil {
		for i := range m.Lookback {
			if m.Lookback[i].Month == rate.Derived.Month {
				d := m.Lookback[i]
				m.EcoRateDerived = &d
				break
			}
		}
	}
	var items []estimate.Item
	byID := map[int64]ledger.WindowListing{}
	for _, l := range wa.Listings {
		items = append(items, estimate.Item{ID: l.ListingID, Diamonds: l.Totals.NetDiamonds})
		byID[l.ListingID] = l
	}
	res := estimate.Compute(items, estimate.Options{EcoPPM: rate.PPM, Withhold: payType == estimate.PayTypeWithhold})
	// 外推：分子、分母是同一批日子（流水齐的那些天）；已经结束的期不外推。
	proj := estimate.Project(res.S, wa.GoodNet, max(counted-len(wa.BadDays), 0), total, ended)
	main := res.Main(proj)
	m.SDiamonds, m.RebateRatePPM = res.S, res.RebatePPM
	m.WFen, m.ShareFen, m.ModuleIncentiveFen, m.FlowIncentiveFen = res.WFen, res.ShareFen, res.ModuleIncentiveFen, res.FlowIncentiveFen
	m.IncentivesFen, m.Capped = res.IncentivesFen(), res.Capped
	m.Projection = estimateProjectionView{ElapsedDays: proj.ElapsedDays, TotalDays: proj.TotalDays, ProjectedDiamonds: proj.Projected,
		CrossesCap: proj.CrossesCap, CapDiamonds: estimate.CapDiamonds}
	m.Main = estimate.MainOf(proj)
	m.PretaxFen, m.TaxFen, m.AfterTaxFen = main.PretaxFen, main.TaxFen, main.AfterTaxFen
	m.WithIncentives = estimateAmountsView(res.With)
	m.WithoutIncentives = estimateAmountsView(res.Without)
	registered := map[int64]bool{}
	for _, it := range wa.Items {
		registered[it.ListingID] = true
	}
	m.RebateFen, m.BaseShareFen = res.RebateFen, res.ShareFen-res.RebateFen
	baseline := estimate.Compute(items, estimate.Options{EcoPPM: estimate.DefaultEcoPPM, Withhold: payType == estimate.PayTypeWithhold})
	m.PretaxAtBaseline = baseline.Main(proj).PretaxFen
	m.TierCounts = res.TierCounts[:]
	m.FlowYuan = fmt.Sprintf("%d.%02d", res.S/100, res.S%100)
	for _, it := range res.Items {
		if it.Diamonds <= 0 {
			continue
		}
		l := byID[it.ID]
		m.Items = append(m.Items, estimateItemView{ComponentID: l.ComponentID, Name: l.ComponentName, ItemID: l.ItemID, Diamonds: it.Diamonds,
			ShareRatePPM: it.SharePPM, IncomeFen: it.IncomeFen, RebateFen: it.RebateFen, BaseFen: it.IncomeFen - it.RebateFen, Tier: it.Tier,
			IncentiveFen: it.IncentiveFen, SubtotalFen: it.IncomeFen + it.IncentiveFen, Registered: registered[it.ID]})
		if !registered[it.ID] {
			m.UnregisteredItems++
		}
	}
	return m, nil
}

// memberNamesIn 读成员的名字。
func memberNamesIn(ctx context.Context, q db.Querier) (map[int64]string, error) {
	rows, err := q.QueryContext(ctx, `SELECT id, name FROM members`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]string{}
	for rows.Next() {
		var id int64
		var name string
		if err := rows.Scan(&id, &name); err != nil {
			return nil, err
		}
		out[id] = name
	}
	return out, rows.Err()
}

// ───── 结算单列表 ─────

type statementsInput struct {
	AccountID int64  `query:"account_id" doc:"只看这个网易账号；不带是全部"`
	Platform  string `query:"platform" doc:"pe 或 pc；不带是两个平台"`
}

type statementsView struct {
	Window     string              `json:"window" enum:"period,natural" doc:"现在的设定：预估反推费率用哪种时间窗"`
	Statements []statementView     `json:"statements" doc:"按账号、平台（手机版在前）、月份（新的在前）"`
	Reads      []statementReadView `json:"reads" doc:"各「账号 × 平台」读结算单的进度（还没读过的不在里面）"`
}

type statementView struct {
	ID                int64                `json:"id"`
	AccountID         int64                `json:"account_id"`
	AccountLabel      string               `json:"account_label"`
	Platform          string               `json:"platform" enum:"pe,pc"`
	NeteaseID         string               `json:"netease_id" doc:"网易的编号（_id）"`
	Month             string               `json:"month" doc:"YYYY-MM"`
	IncomeFen         int64                `json:"income_fen" doc:"税前收益（含激励收益）"`
	TaxFen            int64                `json:"tax_fen"`
	PlayPlanFen       int64                `json:"play_plan_fen" doc:"畅玩计划收益"`
	IncentiveFen      int64                `json:"incentive_fen" doc:"激励收益"`
	AvailableFen      int64                `json:"available_fen"`
	TechServiceFeeFen int64                `json:"tech_service_fee_fen"`
	TotalUsageFen     int64                `json:"total_usage_fen"`
	TotalDiamond      int64                `json:"total_diamond"`
	AdjustDiamond     int64                `json:"adjust_diamond"`
	Status            string               `json:"status" doc:"网易的原文：init、applying、pay_success、pay_fail、fail、need_modify……不认识的原样"`
	Type              string               `json:"type" doc:"网易的原文：company_owned、individual_withhold、individual_owned……"`
	OpTime            string               `json:"op_time" doc:"网易的原文"`
	FirstSeenAt       int64                `json:"first_seen_at"`
	LastSeenAt        int64                `json:"last_seen_at" doc:"最近一次在网易的列表里看到它；早于最近一次读成功的，网易已经不再列出"`
	Listed            bool                 `json:"listed" doc:"网易最近一次（读成功的那次）还列着它；不再列出的留着，不拿来反推，结算期详情里也不出现"`
	Compare           statementCompareView `json:"compare"`
}

type statementCompareView struct {
	Period  statementWindowView `json:"period" doc:"按结算期（上月结算日的次日到本月结算日）"`
	Natural statementWindowView `json:"natural" doc:"按自然月"`
}

type statementWindowView struct {
	From          string `json:"from"`
	To            string `json:"to"`
	NetDiamonds   int64  `json:"net_diamonds" doc:"平台这段日子的净钻石合计（这个「账号 × 平台」）"`
	GrossDiamonds int64  `json:"gross_diamonds" doc:"同上，含退款"`
	NetDiffBps    *int64 `json:"net_diff_bps" doc:"(net_diamonds − total_diamond) ÷ total_diamond，万分比（四舍五入，-99 即 -0.99%）；total_diamond 为 0 时为 null"`
	GrossDiffBps  *int64 `json:"gross_diff_bps" doc:"同上，用 gross_diamonds"`
	Ended         bool   `json:"ended" doc:"这段日子已经过完"`
	FlowComplete  bool   `json:"flow_complete" doc:"这段日子已经过完、流水齐（没有拦计算的缺口、没裁决的争议、关联日）"`
	Valid         bool   `json:"valid" doc:"反推有效"`
	Reason        string `json:"reason" doc:"反推无效时为什么：pc_unsupported 电脑版没有模型、not_listed 网易已经不再列出、ambiguous 同一个月还列着的不止一张、bad_status、flow_incomplete、no_flow、out_of_range（不在 15%～50%）；有效时为空字符串"`
	AFen          *int64 `json:"a_fen" doc:"A = income − play_plan − incentive；电脑版为 null"`
	WFen          *int64 `json:"w_fen" doc:"这段日子的 W；电脑版为 null"`
	EcoRatePPM    *int64 `json:"eco_rate_ppm" doc:"反推出的生态费率（百万分之）；无效时为 null"`
}

type statementReadView struct {
	AccountID    int64  `json:"account_id"`
	AccountLabel string `json:"account_label"`
	Platform     string `json:"platform" enum:"pe,pc"`
	FirstOKAt    *int64 `json:"first_ok_at" doc:"第一次读成功（那一批算底数、不通知）"`
	LastOKAt     *int64 `json:"last_ok_at"`
	Failures     int    `json:"failures" doc:"连续失败的次数"`
	LastError    string `json:"last_error"`
	LastErrorAt  *int64 `json:"last_error_at"`
	Skipped      int    `json:"skipped" doc:"最近一次读成功时解析不了而跳过的张数"`
}

// diffBps 是 (v − base) ÷ base 的万分比（四舍五入，恰好一半时远离 0）；base 为 0 时 nil。
func diffBps(v, base int64) *int64 {
	if base == 0 {
		return nil
	}
	num := new(big.Int).Mul(new(big.Int).Sub(big.NewInt(v), big.NewInt(base)), big.NewInt(10000))
	den := big.NewInt(base)
	if den.Sign() < 0 {
		num.Neg(num)
		den.Neg(den)
	}
	neg := num.Sign() < 0
	num.Abs(num)
	q, r := new(big.Int).QuoRem(num, den, new(big.Int))
	if r.Lsh(r, 1).Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if neg {
		q.Neg(q)
	}
	n := q.Int64()
	return &n
}

func (s *Server) listStatements(ctx context.Context, in *statementsInput) (*body[statementsView], error) {
	if in.Platform != "" && in.Platform != catalog.PlatformPE && in.Platform != catalog.PlatformPC {
		return nil, apperr.BadRequest("bad_platform", "平台只能是 pe 或 pc")
	}
	if err := s.reads.check(principalOf(ctx).UserID, "statements"); err != nil {
		return nil, err
	}
	today := s.today()
	key, err := s.statementsKey(ctx, "statements", today)
	if err != nil {
		return nil, err
	}
	full, err := s.results.get(ctx, key, s.now, func(cctx context.Context) (any, error) { return s.computeStatements(cctx) })
	if err != nil {
		return nil, err
	}
	all := full.(*statementsView)
	v := statementsView{Window: all.Window, Statements: []statementView{}, Reads: []statementReadView{}}
	for _, sv := range all.Statements {
		if (in.AccountID == 0 || sv.AccountID == in.AccountID) && (in.Platform == "" || sv.Platform == in.Platform) {
			v.Statements = append(v.Statements, sv)
		}
	}
	for _, rv := range all.Reads {
		if (in.AccountID == 0 || rv.AccountID == in.AccountID) && (in.Platform == "" || rv.Platform == in.Platform) {
			v.Reads = append(v.Reads, rv)
		}
	}
	return respond(v), nil
}

// statementsKey 是结算单列表缓存的键：今天、时间窗的设定，加上最早那张结算单的月份起的流水、争议、结算单的"版本"（dataVersion）。
func (s *Server) statementsKey(ctx context.Context, prefix string, today bjtime.Day) (string, error) {
	var key string
	err := db.ReadTx(ctx, s.deps.Catalog.DB, func(tx *sql.Tx) error {
		settings, err := statements.LoadSettingsIn(ctx, tx)
		if err != nil {
			return err
		}
		var first sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT MIN(month) FROM netease_statements`).Scan(&first); err != nil {
			return err
		}
		from := today
		if first.Valid {
			if y, m, err := parsePeriodLabel(first.String, today); err == nil {
				from, _ = ledger.PeriodRange(y, m)
			}
		}
		ver, err := dataVersion(ctx, tx, from)
		if err != nil {
			return err
		}
		key = fmt.Sprintf("%s|%s|%s|%s", prefix, today, settings.Window, ver)
		return nil
	})
	return key, err
}

// computeStatements 算整份结算单列表（全部账号、两个平台）和对照；按账号、平台筛在出口做。
func (s *Server) computeStatements(ctx context.Context) (*statementsView, error) {
	s.results.computes.Add(1)
	v := &statementsView{Statements: []statementView{}, Reads: []statementReadView{}}
	err := s.deps.Ledger.Read(ctx, func(r *ledger.Reader) error {
		q := r.Querier()
		settings, err := statements.LoadSettingsIn(ctx, q)
		if err != nil {
			return err
		}
		v.Window = settings.Window
		dir, err := s.accountDirectoryIn(ctx, q)
		if err != nil {
			return err
		}
		rows, err := statements.ListIn(ctx, q, statements.Filter{})
		if err != nil {
			return err
		}
		// 同一个"账号 × 平台 × 月"还列着的有几张：不止一张时有歧义，都不拿来反推。
		type monthKey struct {
			acct  acctPlatform
			month string
		}
		listed := map[monthKey]int{}
		for _, row := range rows {
			if row.Listed {
				listed[monthKey{acctPlatform{row.AccountID, row.Platform}, row.Statement.Month}]++
			}
		}
		wc := &windowCache{r: r, byAt: map[[3]bjtime.Day]*ledger.Window{}}
		for _, row := range rows {
			st := row.Statement
			sv := statementView{ID: row.ID, AccountID: row.AccountID, AccountLabel: dir.labels[row.AccountID], Platform: row.Platform,
				NeteaseID: st.ID, Month: st.Month, IncomeFen: st.IncomeFen, TaxFen: st.TaxFen, PlayPlanFen: st.PlayPlanFen,
				IncentiveFen: st.IncentiveFen, AvailableFen: st.AvailableFen, TechServiceFeeFen: st.TechServiceFeeFen,
				TotalUsageFen: st.TotalUsageFen, TotalDiamond: st.TotalDiamond, AdjustDiamond: st.AdjustDiamond, Status: st.Status,
				Type: st.Type, OpTime: st.OpTime, FirstSeenAt: row.FirstSeenAt, LastSeenAt: row.LastSeenAt, Listed: row.Listed}
			for _, kind := range []string{statements.WindowPeriod, statements.WindowNatural} {
				from, to, err := statements.MonthRange(st.Month, kind)
				if err != nil {
					return err
				}
				w, err := wc.get(ctx, from, to, "")
				if err != nil {
					return err
				}
				wv := statementWindowView{From: string(from), To: string(to), Ended: w.Ended()}
				wa := w.Account(row.AccountID, row.Platform)
				wv.FlowComplete = w.Ended()
				if wa != nil {
					wv.NetDiamonds, wv.GrossDiamonds = wa.Totals.NetDiamonds, wa.Totals.GrossDiamonds
					wv.FlowComplete = wv.FlowComplete && wa.Complete()
				}
				wv.NetDiffBps, wv.GrossDiffBps = diffBps(wv.NetDiamonds, st.TotalDiamond), diffBps(wv.GrossDiamonds, st.TotalDiamond)
				if row.Platform == catalog.PlatformPE {
					rv := reverseIn(w, row.AccountID, st)
					switch {
					case !row.Listed:
						rv.Valid, rv.Reason = false, reasonNotListed
					case listed[monthKey{acctPlatform{row.AccountID, row.Platform}, st.Month}] > 1:
						rv.Valid, rv.Reason = false, estimate.ReasonAmbiguous
					}
					a, wf := rv.AFen, rv.WFen
					wv.AFen, wv.WFen, wv.Valid, wv.Reason = &a, &wf, rv.Valid, rv.Reason
					if rv.Valid {
						e := rv.EcoPPM
						wv.EcoRatePPM = &e
					}
				} else {
					wv.Reason = "pc_unsupported"
				}
				if kind == statements.WindowPeriod {
					sv.Compare.Period = wv
				} else {
					sv.Compare.Natural = wv
				}
			}
			v.Statements = append(v.Statements, sv)
		}
		reads, err := statements.ReadStatesIn(ctx, q)
		if err != nil {
			return err
		}
		for _, rs := range reads {
			v.Reads = append(v.Reads, statementReadView{AccountID: rs.AccountID, AccountLabel: dir.labels[rs.AccountID], Platform: rs.Platform,
				FirstOKAt: rs.FirstOKAt, LastOKAt: rs.LastOKAt, Failures: rs.Failures, LastError: rs.LastError, LastErrorAt: rs.LastErrorAt,
				Skipped: rs.Skipped})
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return v, nil
}

// reasonNotListed：结算单列表里，网易最近一次已经不再列出的那张不拿来反推。
const reasonNotListed = "not_listed"

// ───── 结算期详情里的结算单 ─────

// periodStatementView 是结算期详情里一个「账号 × 平台」这一期对应的网易结算单（月份 = 结算期的年月）。只带出，不自动填到账。
type periodStatementView struct {
	ID           int64  `json:"id"`
	Month        string `json:"month"`
	IncomeFen    int64  `json:"income_fen" doc:"税前收益（含激励收益）"`
	TaxFen       int64  `json:"tax_fen"`
	PlayPlanFen  int64  `json:"play_plan_fen" doc:"畅玩计划收益"`
	IncentiveFen int64  `json:"incentive_fen" doc:"激励收益"`
	Status       string `json:"status" doc:"网易的原文"`
	Type         string `json:"type" doc:"网易的原文"`
}

// periodStatementsOf 把这一期的结算单（只有网易最近一次还列着的）按"账号 × 平台"放好，按编号排。
func periodStatementsOf(rows []statements.Row) map[acctPlatform][]periodStatementView {
	out := map[acctPlatform][]periodStatementView{}
	for _, r := range rows {
		if !r.Listed {
			continue
		}
		key := acctPlatform{r.AccountID, r.Platform}
		st := r.Statement
		out[key] = append(out[key], periodStatementView{ID: r.ID, Month: st.Month, IncomeFen: st.IncomeFen, TaxFen: st.TaxFen,
			PlayPlanFen: st.PlayPlanFen, IncentiveFen: st.IncentiveFen, Status: st.Status, Type: st.Type})
	}
	for _, list := range out {
		slices.SortFunc(list, func(a, b periodStatementView) int { return cmp.Compare(a.ID, b.ID) })
	}
	return out
}

// periodStatementFields 是结算期详情一行的 statement、statements：只有一张时 statement 就是它；没有、或者不止一张（有歧义）时
// statement 为 null，statements 列出全部。
func periodStatementFields(list []periodStatementView) (*periodStatementView, []periodStatementView) {
	if list == nil {
		list = []periodStatementView{}
	}
	if len(list) == 1 {
		one := list[0]
		return &one, list
	}
	return nil, list
}

// ───── 历史 ─────

// maxHistoryMonths：历史最多往前列多少个月（每个月要读一段流水）。
const maxHistoryMonths = 48

type estimateHistoryView struct {
	Window string                    `json:"window" enum:"period,natural" doc:"反推用的时间窗（现在的设定）"`
	Items  []estimateHistoryItemView `json:"items" doc:"按月份（新的在前）、账号的顺序"`
}

type estimateHistoryItemView struct {
	Month              string               `json:"month"`
	AccountID          int64                `json:"account_id"`
	AccountLabel       string               `json:"account_label"`
	StatementID        *int64               `json:"statement_id" doc:"用来反推的那张结算单；没有网易还列着的、同月不止一张时为 null"`
	IncomeFen          *int64               `json:"income_fen" doc:"实际税前（结算单的 income，含激励收益）；没有可用的结算单时为 null"`
	PlayPlanFen        *int64               `json:"play_plan_fen"`
	IncentiveFen       *int64               `json:"incentive_fen"`
	TotalDiamond       *int64               `json:"total_diamond" doc:"结算单的总钻石"`
	Status             *string              `json:"status" doc:"结算单的状态（网易的原文）"`
	FlowDiamonds       int64                `json:"flow_diamonds" doc:"那段日子（现在的时间窗）平台的净钻石"`
	FlowComplete       bool                 `json:"flow_complete" doc:"那段日子已经过完、流水齐"`
	Eco                estimateReversalView `json:"eco" doc:"反推的生态费率；无效时 reason：no_statement 网易没有这个月的、not_listed 有过但网易已经不再列出、ambiguous 同月列着不止一张、bad_status、flow_incomplete、no_flow、out_of_range"`
	EcoFeeFen          *int64               `json:"eco_fee_fen" doc:"生态费金额 = 流水（分）× 反推的费率，四舍五入；反推无效时为 null"`
	DefaultEstimateFen int64                `json:"default_estimate_fen" doc:"按 30% 会估成多少：模型的税前（含激励），用那段日子的流水"`
	DiffFen            *int64               `json:"diff_fen" doc:"default_estimate_fen − income_fen：正数是估高了；没有实际税前时为 null"`
}

func (s *Server) getEstimateHistory(ctx context.Context, _ *struct{}) (*body[estimateHistoryView], error) {
	if err := s.reads.check(principalOf(ctx).UserID, "history"); err != nil {
		return nil, err
	}
	today := s.today()
	key, err := s.statementsKey(ctx, "history", today)
	if err != nil {
		return nil, err
	}
	full, err := s.results.get(ctx, key, s.now, func(cctx context.Context) (any, error) { return s.computeHistory(cctx, today) })
	if err != nil {
		return nil, err
	}
	return respond(*full.(*estimateHistoryView)), nil
}

// computeHistory 算生态费率与预估的历史：每个有手机版作品或手机版结算单的账号，从它最早的结算单或手机版流水所在的月起（最多往前
// maxHistoryMonths 个月），到已经结束的最近一期为止，每个月一行——网易没出、不再列出、同月多张的也列，写明为什么不能反推。
func (s *Server) computeHistory(ctx context.Context, today bjtime.Day) (*estimateHistoryView, error) {
	s.results.computes.Add(1)
	v := &estimateHistoryView{Items: []estimateHistoryItemView{}}
	cy, cm, _ := parsePeriodLabel("", today)
	endMonth := statements.PrevMonth(ledger.Period{Year: cy, Month: cm}.Label(), 1) // 已经结束的最近一期
	floor := statements.PrevMonth(endMonth, maxHistoryMonths-1)
	err := s.deps.Ledger.Read(ctx, func(r *ledger.Reader) error {
		q := r.Querier()
		settings, err := statements.LoadSettingsIn(ctx, q)
		if err != nil {
			return err
		}
		v.Window = settings.Window
		dir, err := s.accountDirectoryIn(ctx, q)
		if err != nil {
			return err
		}
		rows, err := statements.ListIn(ctx, q, statements.Filter{Platform: catalog.PlatformPE})
		if err != nil {
			return err
		}
		type key struct {
			account int64
			month   string
		}
		listed := map[key][]statements.Row{}
		gone := map[key]bool{}
		first := map[int64]string{} // 账号 → 最早的月
		note := func(account int64, month string) {
			if f, ok := first[account]; !ok || month < f {
				first[account] = month
			}
		}
		for _, row := range rows {
			k := key{row.AccountID, row.Statement.Month}
			if row.Listed {
				listed[k] = append(listed[k], row)
			} else {
				gone[k] = true
			}
			note(row.AccountID, row.Statement.Month)
		}
		// 各账号手机版最早有流水（不是全 0 的行）的那一天所在的期。
		flowRows, err := q.QueryContext(ctx, `SELECT c.account_id, MIN(f.day) FROM flow_daily f
			JOIN listings l ON l.id = f.listing_id JOIN components c ON c.id = l.component_id
			WHERE l.platform = 'pe' AND (f.order_count <> 0 OR f.net_diamonds <> 0) GROUP BY c.account_id`)
		if err != nil {
			return err
		}
		for flowRows.Next() {
			var account int64
			var day string
			if err := flowRows.Scan(&account, &day); err != nil {
				flowRows.Close()
				return err
			}
			if d, err := bjtime.Parse(day); err == nil {
				y, m, _ := parsePeriodLabel("", d)
				note(account, ledger.Period{Year: y, Month: m}.Label())
			}
		}
		if err := flowRows.Close(); err != nil {
			return err
		}
		accounts := make([]int64, 0, len(first))
		for id := range first {
			accounts = append(accounts, id)
		}
		slices.SortFunc(accounts, func(a, b int64) int { return cmp.Compare(dir.order[a], dir.order[b]) })
		wc := &windowCache{r: r, byAt: map[[3]bjtime.Day]*ledger.Window{}}
		for month := endMonth; month >= floor; month = statements.PrevMonth(month, 1) {
			from, to, err := statements.MonthRange(month, settings.Window)
			if err != nil {
				return err
			}
			var w *ledger.Window
			for _, account := range accounts {
				if month < first[account] {
					continue
				}
				if w == nil {
					if w, err = wc.get(ctx, from, to, ""); err != nil {
						return err
					}
				}
				it := estimateHistoryItemView{Month: month, AccountID: account, AccountLabel: dir.labels[account], FlowComplete: w.Ended()}
				var items []estimate.Item
				if wa := w.Account(account, catalog.PlatformPE); wa != nil {
					it.FlowDiamonds = wa.Totals.NetDiamonds
					it.FlowComplete = it.FlowComplete && wa.Complete()
					for _, l := range wa.Listings {
						items = append(items, estimate.Item{ID: l.ListingID, Diamonds: l.Totals.NetDiamonds})
					}
				}
				it.Eco = estimateReversalView{Month: month, Window: settings.Window, From: string(from), To: string(to)}
				k := key{account, month}
				switch list := listed[k]; {
				case len(list) == 1:
					st := list[0].Statement
					id, income, play, incentive, total, status := list[0].ID, st.IncomeFen, st.PlayPlanFen, st.IncentiveFen, st.TotalDiamond, st.Status
					it.StatementID, it.IncomeFen, it.PlayPlanFen, it.IncentiveFen, it.TotalDiamond, it.Status = &id, &income, &play, &incentive, &total, &status
					rv := reverseIn(w, account, st)
					a, wf := rv.AFen, rv.WFen
					it.Eco.Valid, it.Eco.Reason, it.Eco.AFen, it.Eco.WFen = rv.Valid, rv.Reason, &a, &wf
					if rv.Valid {
						e := rv.EcoPPM
						it.Eco.EcoRatePPM = &e
						fee := roundHalf(max(it.FlowDiamonds, 0)*e, estimate.PPM)
						it.EcoFeeFen = &fee
					}
				case len(list) > 1:
					it.Eco.Reason = estimate.ReasonAmbiguous
				case gone[k]:
					it.Eco.Reason = reasonNotListed
				default:
					it.Eco.Reason = estimate.ReasonNoStatement
				}
				res := estimate.Compute(items, estimate.Options{EcoPPM: estimate.DefaultEcoPPM})
				it.DefaultEstimateFen = res.With.PretaxFen
				if it.IncomeFen != nil {
					diff := it.DefaultEstimateFen - *it.IncomeFen
					it.DiffFen = &diff
				}
				v.Items = append(v.Items, it)
			}
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	return v, nil
}

// roundHalf 是 num ÷ den 四舍五入（恰好一半时远离 0；den > 0）。
func roundHalf(num, den int64) int64 {
	q := new(big.Rat).SetFrac64(num, den)
	n := new(big.Int).Quo(new(big.Int).Add(new(big.Int).Mul(q.Num(), big.NewInt(2)), q.Denom()), new(big.Int).Mul(q.Denom(), big.NewInt(2)))
	if num < 0 {
		n = new(big.Int).Neg(new(big.Int).Quo(new(big.Int).Add(new(big.Int).Mul(new(big.Int).Neg(q.Num()), big.NewInt(2)), q.Denom()),
			new(big.Int).Mul(q.Denom(), big.NewInt(2))))
	}
	return n.Int64()
}
