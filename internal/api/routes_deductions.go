package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/catalog"
	"arris/internal/ledger"
)

// 结算期的扣除项（税费、共有成本）和"改回结算单的数"。算法在 ledger（deductions.go、statements.go）：先扣税费、再扣范围是全部或
// 某个"账号 × 平台"的共有成本，剩下的照原来的规则分到各"组件 × 平台"，再从组件分到的里扣它自己的共有成本，剩下的按成员比例分。
// 改扣除项、改回结算单的数要 income.manage 和身份确认，审计由 ledger 在同一个事务里写（income.deductions_set、income.bank_amounts_set）。

func (s *Server) routesDeductions(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPut, Path: "/api/periods/{period_id}/deductions", Summary: "修改结算期的扣除项", Tags: []string{groupPeriods},
		Description: "整表替换：items 的顺序就是先后，带上结算期详情里 deductions.revision（不一样时 409 deductions_stale，什么都没改）。" +
			"和现在完全一样时什么都不做。已经算过的行不受影响（定格的扣除不变），详情里标出 deductions.changed_after_calculation，重新计算才用新的。" +
			"400：too_many_deductions（一期最多 40 项）、bad_deduction_name（1–30 个字）、duplicate_deduction_name（同一阶段内重名）、" +
			"bad_deduction_stage、bad_deduction_kind、bad_deduction_value（比例 0–10000 万分比；金额大于 0、小于 10 亿元）、" +
			"bad_deduction_scope（范围：全部、一个账号 + 平台，或者只有共有成本能设的一个组件；账号、组件要存在）、" +
			"component_not_registered（组件在这一期的结算日没有生效的分成比例）；这几种错误体另有 index：出错的是 items 的第几项（从 0 数起）。" +
			"要先完成身份确认（403 reauth_required，什么都没改）。回复同结算期详情里的 deductions。",
	}, need("income.manage")), s.setDeductions)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/periods/{period_id}/accounts/{account_id}/{platform}/statement", Summary: "改回结算单的数",
		Tags: []string{groupPeriods},
		Description: "把这一行的到账改成网易这一期结算单的数（税前 − 税 − 技术服务费 − 使用费），来源变回「结算单」，成功时 204。" +
			"同月网易还列着的没有、不止一张、状态或金额用不了时 409 statement_missing、statement_ambiguous、statement_unusable。" +
			"之后同录入到账：没算过的只改金额（别的行不动）；算过的行，这一期算的时候没用扣除项的在定格的数据上重新分配，用了扣除项的这一期所有算过的行的计算作废、要重新计算。" +
			"要先完成身份确认（403 reauth_required，什么都没改）。",
	}, need("income.manage")), s.setBankFromStatement)
}

// deductionView 是一项扣除（PUT 的请求体也是这个形状，component_name 不用带）。
type deductionView struct {
	Name          string  `json:"name" doc:"1–30 个字，同一阶段内不重名"`
	Stage         string  `json:"stage" enum:"tax,cost" doc:"tax 税费（从到账里先扣）、cost 共有成本（从税后里扣；可以只扣某个组件）"`
	Kind          string  `json:"kind" enum:"percent,fixed" doc:"percent 按比例、fixed 固定金额"`
	Value         int64   `json:"value" doc:"按比例：万分比（600 = 6%，0–10000）；固定金额：分（大于 0、小于 10 亿元）"`
	AccountID     *int64  `json:"account_id" doc:"范围是某个「账号 × 平台」时的账号；全部、组件时为 null"`
	Platform      *string `json:"platform" enum:"pe,pc" doc:"范围是某个「账号 × 平台」时的平台；别的为 null"`
	ComponentID   *int64  `json:"component_id" doc:"范围是某个组件时的组件（只有共有成本能设；手机版、电脑版一起算）；别的为 null"`
	ComponentName *string `json:"component_name" doc:"组件名（网易侧的作品名，可能为空字符串）；范围不是组件时为 null。请求里不用带"`
}

// deductionsView 是一期的扣除项。
type deductionsView struct {
	Revision                int64                 `json:"revision" doc:"版本：改一次加一；PUT 时原样带回"`
	Items                   []periodDeductionView `json:"items" doc:"按先后"`
	ChangedAfterCalculation bool                  `json:"changed_after_calculation" doc:"有算过的行定格时用的扣除项和现在的不一样：重新计算才生效"`
	Error                   *errorBriefView       `json:"error" doc:"按现在的扣除项算不下去（扣完是负数、组件成本超过它分到的、范围是全部的固定金额没有可以摊的）：计算会以同样的错误拒绝；算得下去时为 null"`
	Frozen                  bool                  `json:"frozen" doc:"这一期算的时候用了扣除项（有定格的扣除）：改、清一个算过的行的到账（含改回结算单），这一期所有算过的行都作废、要重新计算。没算过的行录到账、按结算单自动填只写那一行，别的行不动（这一期进待计算）"`
}

// periodDeductionView 是一期扣除项里的一项和它落没落到行上。
type periodDeductionView struct {
	deductionView
	Applied   bool   `json:"applied" doc:"落到了至少一行上（扣 0 也算）：有算过的行、扣除项在计算之后没改过时看定格的，别的看按现在的预览。范围是某个「账号 × 平台」而那一行没录到账、范围是某个组件而它在要算的行里没有设了分成的作品的，不扣、不报错，为 false"`
	AmountFen *int64 `json:"amount_fen" doc:"这一项全期扣了多少（各行合计，组件成本是各「组件 × 平台」合计）：有算过的行、扣除项在计算之后没改过时是定格的合计，别的是按现在的扣除项预览的合计；applied 为 false、或者算不下去（error 不为 null）时为 null"`
}

// errorBriefView 是一个错误的代号和说明（同接口出错时的 code、detail）；index 是出错的那一项。
type errorBriefView struct {
	Code   string `json:"code"`
	Detail string `json:"detail"`
	Index  *int   `json:"index" doc:"出错的是 items 的第几项（从 0 数起）"`
}

func toDeductionView(d ledger.Deduction, names map[int64]string) deductionView {
	v := deductionView{Name: d.Name, Stage: d.Stage, Kind: d.Kind, Value: d.Value}
	switch {
	case d.AccountID != 0:
		id, p := d.AccountID, d.Platform
		v.AccountID, v.Platform = &id, &p
	case d.ComponentID != 0:
		id, name := d.ComponentID, names[d.ComponentID]
		v.ComponentID, v.ComponentName = &id, &name
	}
	return v
}

// toDeductionsView 是结算期详情 d 里的扣除项（项、落没落上、全期金额、算不下去的原因）。
func toDeductionsView(d *ledger.Detail, names map[int64]string) *deductionsView {
	pd := d.Deductions
	v := &deductionsView{Revision: pd.Revision, Items: []periodDeductionView{}, ChangedAfterCalculation: d.DeductionsChanged, Frozen: d.DeductionsFrozen}
	for i, it := range pd.Items {
		item := periodDeductionView{deductionView: toDeductionView(it, names)}
		if i < len(d.DeductionsApplied) {
			item.Applied = d.DeductionsApplied[i]
		}
		if i < len(d.DeductionsAmounts) {
			item.AmountFen = d.DeductionsAmounts[i]
		}
		v.Items = append(v.Items, item)
	}
	if e := d.DeductionsError; e != nil {
		v.Error = &errorBriefView{Code: e.Code, Detail: e.Message, Index: d.DeductionsErrorIndex}
	}
	return v
}

// componentNamesOf 是组件编号 → 组件名。
func componentNamesOf(components []catalog.Component) map[int64]string {
	out := make(map[int64]string, len(components))
	for _, c := range components {
		out[c.ID] = c.Name
	}
	return out
}

type setDeductionsInput struct {
	PeriodID int64 `path:"period_id"`
	Body     struct {
		Revision int64            `json:"revision" doc:"结算期详情里 deductions.revision"`
		Items    []deductionInput `json:"items" maxItems:"40"`
	}
}

// deductionInput 是请求里的一项扣除（同 deductionView，范围的三个字段可以不带或带 null）。
type deductionInput struct {
	Name        string  `json:"name" doc:"1–30 个字，同一阶段内不重名"`
	Stage       string  `json:"stage" doc:"tax 税费、cost 共有成本"`
	Kind        string  `json:"kind" doc:"percent 按比例、fixed 固定金额"`
	Value       int64   `json:"value" doc:"按比例：万分比（0–10000）；固定金额：分（大于 0、小于 10 亿元）"`
	AccountID   *int64  `json:"account_id,omitempty" doc:"范围是某个「账号 × 平台」时的账号"`
	Platform    *string `json:"platform,omitempty" doc:"范围是某个「账号 × 平台」时的平台（pe / pc）"`
	ComponentID *int64  `json:"component_id,omitempty" doc:"范围是某个组件时的组件（只有共有成本能设）"`
}

func (s *Server) setDeductions(ctx context.Context, in *setDeductionsInput) (*body[deductionsView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	items := make([]ledger.Deduction, 0, len(in.Body.Items))
	for _, it := range in.Body.Items {
		d := ledger.Deduction{Name: it.Name, Stage: it.Stage, Kind: it.Kind, Value: it.Value}
		if it.AccountID != nil {
			d.AccountID = *it.AccountID
		}
		if it.Platform != nil {
			d.Platform = *it.Platform
		}
		if it.ComponentID != nil {
			d.ComponentID = *it.ComponentID
		}
		items = append(items, d)
	}
	if _, err := s.deps.Ledger.SetDeductions(ctx, in.PeriodID, in.Body.Revision, items); err != nil {
		return nil, err
	}
	components, err := s.deps.Catalog.ListComponents(ctx)
	if err != nil {
		return nil, err
	}
	d, err := s.deps.Ledger.Detail(ctx, in.PeriodID)
	if err != nil {
		return nil, err
	}
	// 回复用改完之后重新读的详情（扣除项和 applied、amount_fen 同一个时刻）。
	return respond(*toDeductionsView(d, componentNamesOf(components))), nil
}

func (s *Server) setBankFromStatement(ctx context.Context, in *bankStatementInput) (*struct{}, error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	by := principalOf(ctx).UserID
	if err := s.deps.Ledger.SetBankFromStatement(ctx, in.PeriodID, in.AccountID, in.Platform, &by); err != nil {
		return nil, err
	}
	return nil, nil
}

type bankStatementInput struct {
	PeriodID  int64  `path:"period_id"`
	AccountID int64  `path:"account_id"`
	Platform  string `path:"platform" doc:"pe 手机版，pc 电脑版"`
}

// ───── 结算期详情的新字段 ─────

// statementCheckView 是一行到账和网易这一期结算单的对照。
type statementCheckView struct {
	State       string  `json:"state" enum:"none,ambiguous,unusable,unfilled,match,mismatch" doc:"none 网易还没出（或这个账号这个平台没有）；ambiguous 同月网易还列着不止一张；unusable 状态是 fail、need_modify，或到账算出来是负数、超出上限（见 reason）；unfilled 有一张用得了的、这一行还没录到账；match 到账和它一样；mismatch 不一样（手动录的不同，或者算过之后结算单变了）"`
	StatementID *int64  `json:"statement_id" doc:"同月只有一张时是它（netease_statements 的编号）"`
	AmountFen   *int64  `json:"amount_fen" doc:"那一张算出来的到账（税前 − 税 − 技术服务费 − 使用费）；用不了、没有、不止一张时为 null"`
	Count       int     `json:"count" doc:"同月网易还列着几张"`
	Reason      *string `json:"reason" enum:"bad_status,negative,too_large" doc:"state 是 unusable 时为什么用不了：bad_status 状态是 fail、need_modify，negative 到账算出来是负数，too_large 超出上限；别的 state 为 null"`
}

// rowDeductionView 是一行上一项扣除扣了多少（算过的是定格的，没算的是预览的）。组件成本合在一起：这一行的各「组件 × 平台」上的合计。
type rowDeductionView struct {
	deductionView
	AmountFen int64 `json:"amount_fen"`
}

// sharesDriftView 是分成设置在计算之后变了的组件。
type sharesDriftView struct {
	Components   int     `json:"components" doc:"变了几个组件"`
	ComponentIDs []int64 `json:"component_ids" doc:"按编号"`
}

// fillAccountExtras 把 ledger 的 RowExtra 填进结算期详情的一行。
func fillAccountExtras(row *accountRowView, x ledger.RowExtra, check *ledger.FlowCheck, names map[int64]string) {
	if x.BankSource != "" {
		src := x.BankSource
		row.BankSource = &src
		if x.BankStatementID != 0 {
			id := x.BankStatementID
			row.BankStatementID = &id
		}
	}
	sc := statementCheckView{State: x.Statement.State, AmountFen: x.Statement.AmountFen, Count: x.Statement.Count}
	if sc.State == "" {
		sc.State = ledger.StatementNone
	}
	if x.Statement.StatementID != 0 {
		id := x.Statement.StatementID
		sc.StatementID = &id
	}
	if x.Statement.Reason != "" {
		reason := x.Statement.Reason
		sc.Reason = &reason
	}
	row.StatementCheck = sc
	row.TaxFen, row.CostFen, row.ComponentCostFen = x.TaxFen, x.CostFen, x.ComponentCostFen
	if row.BankAmountFen != nil && x.TaxFen != nil && x.CostFen != nil {
		a := *row.BankAmountFen - *x.TaxFen
		a2 := a - *x.CostFen
		row.AfterTaxFen, row.NetFen = &a, &a2
	}
	row.Deductions = []rowDeductionView{}
	for _, d := range x.Deductions {
		row.Deductions = append(row.Deductions, rowDeductionView{deductionView: toDeductionView(d.Deduction, names), AmountFen: d.AmountFen})
	}
	row.DeductionsPreview = x.Preview
	row.UnregisteredComponents = x.UnregisteredComponents
	if row.Coverage != nil {
		row.Coverage.UnregisteredIncomplete = x.UnregisteredIncomplete
		unregistered := map[int64]bool{}
		for _, id := range x.UnregisteredGapComponents {
			unregistered[id] = true
		}
		for i := range row.Coverage.Gaps {
			row.Coverage.Gaps[i].Unregistered = unregistered[row.Coverage.Gaps[i].ComponentID]
		}
	}
	if check != nil && check.SharesDrift != nil {
		row.SharesDrift = &sharesDriftView{Components: check.SharesDrift.Components, ComponentIDs: check.SharesDrift.ComponentIDs}
	}
}
