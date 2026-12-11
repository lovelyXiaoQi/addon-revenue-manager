package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"sort"
	"strings"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/apperr"
	"arris/internal/audit"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
	"arris/internal/ledger"
	"arris/internal/pending"
	"arris/internal/statements"
)

// 接口组「结算期」：列表、新建、详情、本期记录、录入到账金额、计算分成、改备注。
// 结算口径（结算日、比例取结算日当天生效的那一套、已计算的改了到账就在定格的数据上重新分配、清除到账就作废那一行
// 算好的分成……）都在 ledger 里，这一层把 ledger 的结构转成前端的形状（web/src/types/periods.ts），补上进度、
// 拉取情况、账号名、成员应得的来源明细和打款的分摊，再按数据范围过滤：
//
//   - income.view.all 看全部。
//   - 只有 income.view.own 的人只看与自己有关的：
//     结算期只列"打开能看到东西"的——绑定的成员在那一期有应得，或者他能看的组件（catalog.VisibleComponentIDs）
//     在那一期有流水；看不到的结算期和不存在的一样回答 404，靠响应的不同试探不出来。
//     详情里看不到各账号的到账金额和公账留存（accounts 为空数组，合计给 0 或 null），不直接给出别人的比例和应得：
//     每行的比例只留他自己那一项，每行分到的金额一律为 null，成员应得只有他自己。
//     但这挡不住一种推算，目前接受：他自己的应得明细（member_shares[].items）里同时有自己在某个"组件 × 平台"上的
//     比例和金额，金额 ÷ 比例就是这一行分到的总额（差在分的舍入），减去自己的就是这一行其他人应得的合计——只有一个
//     别人时就是那个人的。每行分到的金额给 null 只是不直接摆出来，不是算不出来。
//     没绑定成员、也没有单独授权组件的人什么都看不到（列表为空）。
//   - 成员应得里这一期的已付、未付（打款的分摊）不归收益的权限管，另按打款（payments.view）或账目（balance.view）的
//     查看范围给：对那位成员两样都没有的人为 null（只有收益权限的人看得到应得，看不到打款的情况）。
//
// 写操作的审计（income.period_created、income.bank_amounts_set、income.calculated、income.period_notes_set）
// 由 ledger 在同一个事务里写。"重新拉取这一期"（POST /api/periods/{id}/sync）在接口组「拉取」里（routes_sync.go）。
const groupPeriods = "结算期"

// maxPeriodEvents 是本期记录最多返回几条。
const maxPeriodEvents = 50

func (s *Server) routesPeriods(api huma.API) {
	s.routesDeductions(api)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/periods", Summary: "结算期列表", Tags: []string{groupPeriods},
		Description: "新的在前（按年、月倒序）。只有 income.view.own 时只列与自己有关的结算期，net_diamonds 只算自己能看的组件，" +
			"bank_total_fen 为 null。合计越界时 422 amount_overflow。",
	}, needScope("income.view")), s.listPeriods)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/periods", Summary: "新建结算期", Tags: []string{groupPeriods},
		Description: "起止日期按结算日规则算出：上个月结算日的次日到本月结算日（结算日 = 当月天数 − 9）。" +
			"照抄最近的上一期（按年月）里按比例的扣除项；固定金额、组件成本、指向已停用账号的不抄。",
	}, need("income.manage")), s.createPeriod)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/periods/{period_id}", Summary: "结算期详情", Tags: []string{groupPeriods},
		Description: "已计算的「账号 × 平台」用计算时定格的数字（records[].frozen 为 true），其余用当前的实时流水。" +
			"整个回答读自同一个时刻（同一个只读事务）：详情、成员应得的明细和已付未付，以及作品目录、可见的作品、拉取状态、网易账号。" +
			"confirm 是现在计算要确认的内容，确认照算时原样带回（POST /api/periods/{period_id}/calculate）。合计越界时 422 amount_overflow。" +
			"只有 income.view.own 时：accounts 为空、合计为 0，records 只含自己能看的组件、每行的比例只留自己、earned_fen 为 null，" +
			"member_shares 只含自己；与自己无关的结算期回答 404。member_shares 里的 paid_fen、unpaid_fen 是打款的情况，" +
			"只给对那位成员有 payments.view 或 balance.view 的人，否则为 null。",
	}, needScope("income.view")), s.getPeriod)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPatch, Path: "/api/periods/{period_id}", Summary: "修改结算期备注", Tags: []string{groupPeriods},
		Description: "空字符串是清空。返回改后的结算期。",
	}, need("income.manage")), s.updatePeriod)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/periods/{period_id}/events", Summary: "本期记录", Tags: []string{groupPeriods},
		Description: "这一期的操作记录（新建、录入到账、计算、改备注、重新拉取这一期）和最近一次覆盖到这一期日期的定时拉取，" +
			"新的在前，最多 50 条。里面有到账金额，所以要 income.view.all。重新拉取这一期每一次都列出（拉完的、有网易账号不可用" +
			"没拉的、出错的、被中止的），synced 带要拉几个（total）、成功、失败、没拉的个数（skipped）、不可用的账号和原因（unavailable）、" +
			"出错的原因（errors、error）和是否被中止（aborted）。",
	}, need("income.view.all")), s.listPeriodEvents)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPut, Path: "/api/periods/{period_id}/accounts/{account_id}/{platform}", Summary: "录入到账金额",
		Tags: []string{groupPeriods},
		Description: "录入、修改或清除（null）一个「网易账号 × 平台」的银行到账金额（整数分），成功时 204。" +
			"金额没变时什么都不做（不记审计）。已计算的改成另一个金额：在计算时定格的钻石和比例上按新金额重新分配，" +
			"不看现在的流水和比例（要换用现在的，重新计算）；清除（null）：这一行算好的分成一并作废。" +
			"这一期算的时候用了扣除项的（结算期详情里 deductions.frozen），改、清一个算过的行的到账，这一期所有算过的行的计算一并作废、要重新计算；" +
			"没算过的行只写这一行，别的行不动。" +
			"和按结算单填的金额一样时来源改成手动（之后不再按结算单自动改）。" +
			"定格的参与者解释不了登记的钻石（早期版本按到账 0 算过的行）" +
			"时 409 snapshot_incomplete。合计越界时 422 amount_overflow。要先完成身份确认（403 reauth_required，什么都没改）。",
	}, need("income.manage")), s.setBankAmount)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/periods/{period_id}/calculate", Summary: "计算分成", Tags: []string{groupPeriods},
		Description: "对所有已录入到账的「账号 × 平台」按当前流水和结算日当天生效的比例计算分成并定格，已算过的重新算。" +
			"设了跳过拉取的平台，库里已有的流水照常计入。按顺序把关：要算的「账号 × 平台」里有拦计算的缺口" +
			"（没拉全的日子；已经消失、卖过的作品在消失那天及之前的缺口）、没裁决的流水争议或关联日（所属那批争议还没裁决完），409 flow_incomplete；" +
			"这一期还没结束，409 period_not_ended；这一期结束之后没拿到过完整的作品列表，409 item_list_unverified。detail 是缺了什么，完整的看详情里的" +
			" accounts[].coverage、accounts[].item_list_after_end、confirm。确认照算：请求体带 confirm_incomplete: true 和 confirm（结算期详情里的 confirm 原样带回），" +
			"计算的事务里按此刻的库重算一份待确认内容比较，此刻有要确认的而和带来的不一样时不算，409 confirm_stale，响应体的 confirm 是此刻的；" +
			"一样时照算，确认了什么完整记进审计。此刻没有要确认的时照常计算。" +
			"合计越界时 422 amount_overflow，什么都不写。要先完成身份确认（403 reauth_required，在把关之前，什么都没算）。",
	}, need("income.manage")), s.calculatePeriod)
}

// periodView 是结算期（web/src/types/periods.ts 的 Period）。
type periodView struct {
	ID            int64  `json:"id"`
	Year          int    `json:"year"`
	Month         int    `json:"month"`
	StartDay      string `json:"start_day" doc:"北京日期，含"`
	EndDay        string `json:"end_day" doc:"北京日期，含，即结算日"`
	SettlementDay int    `json:"settlement_day"`
	Notes         string `json:"notes"`
	CreatedAt     int64  `json:"created_at"`
}

func toPeriodView(p ledger.Period) periodView {
	return periodView{ID: p.ID, Year: p.Year, Month: p.Month, StartDay: string(p.StartDay), EndDay: string(p.EndDay),
		SettlementDay: p.SettlementDay, Notes: p.Notes, CreatedAt: p.CreatedAt}
}

// periodProgressView 是结算进度的计数（PeriodProgress）。只有数量、没有金额，只有 .own 的人也照样给。
type periodProgressView struct {
	Rows            int   `json:"rows" doc:"要录入到账的「账号 × 平台」：有流水的，加上没流水但已经录了金额的，加上待核对的（unverified）"`
	Entered         int   `json:"entered" doc:"其中已录入到账的"`
	Calculated      int   `json:"calculated" doc:"其中已计算分成的"`
	Unverified      int   `json:"unverified" doc:"其中待核对的：没录到账、一钻流水都没有、又有拦计算的缺口或没裁决的争议（见 accounts[].unverified）；不是 0 时整期不算结清"`
	Accounts        int   `json:"accounts" doc:"上面那些「账号 × 平台」涉及几个网易账号"`
	AccountsEntered int   `json:"accounts_entered" doc:"其中各平台都已录入到账的账号数"`
	CalculatedAt    int64 `json:"calculated_at" doc:"最近一次计算分成的时间；没算过时为 0（算没算过看 calculated 是不是 0）"`
}

// progressOf 按 ledger 的"账号 × 平台"数出进度（与 ledger 的状态、待处理事项的"录入到账"同一口径，见
// ledger.AccountRow.MissingBank）；待核对的行（ledger.AccountRow.Unverified）算进 rows、单列个数，不算录入：于是"进度满格"
// 和"已结清"是一回事。
func progressOf(rows []ledger.AccountRow) periodProgressView {
	var p periodProgressView
	done := map[int64]bool{} // 网易账号 → 各平台都已录入
	for _, r := range rows {
		entered := r.BankAmountFen != nil
		if !entered && r.TotalDiamonds <= 0 && !r.Unverified {
			continue
		}
		p.Rows++
		if entered {
			p.Entered++
		}
		if r.Unverified {
			p.Unverified++
		}
		if r.Calculated() {
			p.Calculated++
		}
		p.CalculatedAt = max(p.CalculatedAt, r.CalculatedAt)
		prev, seen := done[r.AccountID]
		done[r.AccountID] = (!seen || prev) && entered
	}
	p.Accounts = len(done)
	for _, ok := range done {
		if ok {
			p.AccountsEntered++
		}
	}
	return p
}

// periodSummaryView 是列表里的一期（PeriodSummary）：Period 的全部字段，加上状态、进度和合计。
type periodSummaryView struct {
	ID            int64              `json:"id"`
	Year          int                `json:"year"`
	Month         int                `json:"month"`
	StartDay      string             `json:"start_day"`
	EndDay        string             `json:"end_day"`
	SettlementDay int                `json:"settlement_day"`
	Notes         string             `json:"notes"`
	CreatedAt     int64              `json:"created_at"`
	Status        string             `json:"status" enum:"pending,partial,settled"`
	Progress      periodProgressView `json:"progress"`
	NetDiamonds   int64              `json:"net_diamonds" doc:"净钻石合计（已计算的部分用定格的数字）；只有 .own 时只含自己能看的组件"`
	BankTotalFen  *int64             `json:"bank_total_fen" doc:"已录入的到账合计；只有 income.view.own 时为 null"`
	MyEarnedFen   *int64             `json:"my_earned_fen" doc:"当前账号绑定的成员在这一期已算出的应得；没绑定成员时为 null"`
}

// incomeScope 是当前用户在结算期接口上能看的范围。
type incomeScope struct {
	all     bool
	member  *int64         // 只有 .own 时能看谁的应得；nil = 谁的都看不到
	visible map[int64]bool // 只有 .own 时能看哪些组件的流水
	my      *int64         // 当前账号绑定的成员（"我的应得"用），与范围无关
}

func (s *Server) incomeScopeOf(ctx context.Context) (*incomeScope, error) {
	return s.incomeScopeIn(ctx, s.deps.Catalog.DB)
}

// incomeScopeIn 同 incomeScopeOf，在 q（例如一个回答的只读事务）里读可见的作品。
func (s *Server) incomeScopeIn(ctx context.Context, q db.Querier) (*incomeScope, error) {
	sc := scopeOf(ctx, "income.view")
	visible, err := s.visibleComponentsIn(ctx, q)
	if err != nil {
		return nil, err
	}
	return &incomeScope{all: sc.All, member: sc.MemberID, visible: visible, my: boundMember(principalOf(ctx))}, nil
}

// blind：只有 .own、没绑定成员、也没有能看的组件，什么都看不到。
func (sc *incomeScope) blind() bool {
	return !sc.all && sc.member == nil && len(sc.visible) == 0
}

func (sc *incomeScope) seesComponent(id int64) bool { return sc.all || sc.visible[id] }

// seesSummary 和 seesDetail 是同一条规则（与自己有关的结算期），一个看列表的汇总、一个看详情：
// 绑定的成员在这一期有应得，或者能看的组件在这一期有不全为 0 的流水。两者的数字口径相同（ledger 的测试逐期对照过）。
func (sc *incomeScope) seesSummary(sum ledger.Summary) bool {
	if sc.all {
		return true
	}
	if sc.member != nil {
		if _, ok := sum.Earned[*sc.member]; ok {
			return true
		}
	}
	for id := range sum.Components {
		if sc.visible[id] {
			return true
		}
	}
	return false
}

func (sc *incomeScope) seesDetail(d *ledger.Detail) bool {
	if sc.all {
		return true
	}
	if sc.member != nil {
		for _, m := range d.MemberShares {
			if m.MemberID == *sc.member {
				return true
			}
		}
	}
	for _, r := range d.Records {
		if sc.visible[r.ComponentID] && r.Totals != (flow.Totals{}) {
			return true
		}
	}
	return false
}

func (s *Server) listPeriods(ctx context.Context, _ *struct{}) (*body[[]periodSummaryView], error) {
	out := []periodSummaryView{}
	sc, err := s.incomeScopeOf(ctx)
	if err != nil {
		return nil, err
	}
	if sc.blind() {
		return respond(out), nil
	}
	sums, err := s.deps.Ledger.Summaries(ctx)
	if err != nil {
		return nil, err
	}
	for _, sum := range sums {
		if !sc.seesSummary(sum) {
			continue
		}
		p := sum.Period
		v := periodSummaryView{ID: p.ID, Year: p.Year, Month: p.Month, StartDay: string(p.StartDay), EndDay: string(p.EndDay),
			SettlementDay: p.SettlementDay, Notes: p.Notes, CreatedAt: p.CreatedAt, Status: sum.Status,
			Progress: progressOf(sum.Accounts)}
		for id, t := range sum.Components {
			if sc.seesComponent(id) {
				var ok bool
				if v.NetDiamonds, ok = ledger.AddChecked(v.NetDiamonds, t.NetDiamonds); !ok {
					return nil, ledger.ErrOverflow()
				}
			}
		}
		if sc.all {
			bank := sum.BankTotalFen
			v.BankTotalFen = &bank
		}
		if sc.my != nil {
			earned := sum.Earned[*sc.my]
			v.MyEarnedFen = &earned
		}
		out = append(out, v)
	}
	return respond(out), nil
}

type createPeriodInput struct {
	Body struct {
		Year  int `json:"year" doc:"2000–2100"`
		Month int `json:"month" doc:"1–12"`
	}
}

func (s *Server) createPeriod(ctx context.Context, in *createPeriodInput) (*body[periodView], error) {
	by := principalOf(ctx).UserID
	// 范围由 ledger 检查（400 bad_period），这里不预先校验，免得错误代号变成 invalid_input。
	p, err := s.deps.Ledger.CreatePeriod(ctx, in.Body.Year, in.Body.Month, &by)
	if err != nil {
		return nil, err
	}
	return respond(toPeriodView(*p)), nil
}

type periodIDInput struct {
	PeriodID int64 `path:"period_id"`
}

// accountRowView 是结算期里"网易账号 × 平台"的一行（AccountRow）。
type accountRowView struct {
	AccountID              int64                 `json:"account_id"`
	AccountLabel           string                `json:"account_label"`
	AccountActive          bool                  `json:"account_active" doc:"这个网易账号现在是不是启用的；停用的账号不再拉取，流水检查里的缺口由它而来时界面可以直接说明"`
	EmailMasked            string                `json:"email_masked" doc:"打码后的登录邮箱（取自网易账号管理器）；没用邮箱密码登录过（只导入了 Cookie）时为空字符串"`
	Platform               string                `json:"platform" enum:"pe,pc"`
	TotalDiamonds          int64                 `json:"total_diamonds" doc:"该账号该平台全部组件的净钻石"`
	RegisteredDiamonds     int64                 `json:"registered_diamonds" doc:"其中参与分成的（组件在结算期最后一天有生效的分成比例）"`
	BankAmountFen          *int64                `json:"bank_amount_fen" doc:"银行实际到账；null = 还没录入"`
	DistributableFen       *int64                `json:"distributable_fen" doc:"分给成员的部分；null = 还没计算"`
	CompanyFen             *int64                `json:"company_fen" doc:"留在公账的部分；null = 还没计算"`
	Calculated             bool                  `json:"calculated" doc:"算过没有（计算时间可能恰好是 0，不要按 calculated_at 判断）"`
	CalculatedAt           int64                 `json:"calculated_at" doc:"计算的时间；没算过时为 0（算没算过看 calculated）"`
	Unverified             bool                  `json:"unverified" doc:"待核对：没录到账、这一期按现在的流水一钻都没有，而要拉流水的作品有拦计算的缺口或没裁决的流水争议。有这样的行整期不算结清"`
	ItemListCompleteAt     int64                 `json:"item_list_complete_at" doc:"这个「账号 × 平台」最近一次拿到完整作品列表的时间；0 = 没拿到过"`
	ItemListAfterEnd       bool                  `json:"item_list_after_end" doc:"item_list_complete_at 在这一期结束之后。已经结束的期里录了到账、不是它的行，计算会被拒绝（409 item_list_unverified）"`
	Coverage               *coverageView         `json:"coverage" doc:"这一期已经过去的日子里流水拉全了没有、没裁决的流水争议"`
	Drift                  *driftView            `json:"drift" doc:"已经计算的：现在的流水和定格的比；没计算时为 null"`
	Statement              *periodStatementView  `json:"statement" doc:"网易这一期（同年月）的结算单，录到账时参照，不会自动填；还没出、或者同一个月网易还列着的不止一张（有歧义，见 statements）时为 null。网易已经不再列出的不算"`
	Statements             []periodStatementView `json:"statements" doc:"同一期网易还列着的结算单，按编号；通常 0 或 1 张，不止一张时是有歧义"`
	BankSource             *string               `json:"bank_source" enum:"manual,statement" doc:"到账从哪来：manual 管理员录的、statement 按网易结算单填的；没录到账时为 null"`
	BankStatementID        *int64                `json:"bank_statement_id" doc:"按结算单填的那一张；手动的、没录的为 null"`
	StatementCheck         statementCheckView    `json:"statement_check" doc:"和网易这一期结算单的对照"`
	TaxFen                 *int64                `json:"tax_fen" doc:"税费合计：算过的是定格的，没算的、录了到账的是按现在的扣除项预览的（deductions_preview）；没录到账、预览算不下去时为 null"`
	CostFen                *int64                `json:"cost_fen" doc:"共有成本合计（范围是全部或这一行的；组件的在 component_cost_fen）；同上"`
	AfterTaxFen            *int64                `json:"after_tax_fen" doc:"税后 = 到账 − 税费；同上"`
	NetFen                 *int64                `json:"net_fen" doc:"= 税后 − 共有成本：照原来的规则分到各组件的数（distributable_fen + company_fen）；同上"`
	ComponentCostFen       *int64                `json:"component_cost_fen" doc:"从这一行的各「组件 × 平台」分到的里扣的组件成本合计；成员应得之和 = distributable_fen − 它；同上"`
	Deductions             []rowDeductionView    `json:"deductions" doc:"这一行上各项扣了多少（按先后；组件成本合在一起）；没有时为空数组"`
	DeductionsPreview      bool                  `json:"deductions_preview" doc:"上面几项是按现在的扣除项预览的（还没算）；算过的是定格的，为 false"`
	UnregisteredComponents int                   `json:"unregistered_components" doc:"这一行里这一期有流水、没设分成比例的组件个数：它们不在 records 里一行一行列出，钱留在公账"`
	SharesDrift            *sharesDriftView      `json:"shares_drift" doc:"已经计算的：分成设置在计算之后变了的组件（比例往回填、改了比例）；没变、没算时为 null。不会自动重算"`
}

// coverageView 是一个「账号 × 平台」在结算期里流水拉全了没有（ledger.Coverage）：只看已经过去的日子，今天和以后的
// 见 unfinished_days。一天拉全了 = 有这一天的流水、并且是这一天结束以后拉的。
type coverageView struct {
	Components          int              `json:"components" doc:"要拉流水的「组件 × 平台」个数：跳过拉取的、从未上架的、已经从网易作品列表消失的不算"`
	Incomplete          int              `json:"incomplete" doc:"有拦计算的缺口的「组件 × 平台」个数（含已经消失、卖过、消失那天及之前没拉全的）（有没裁决的流水争议的日子不算缺失，算在 disputed_days 里）；不是 0 时计算会被拒绝（409 flow_incomplete）"`
	MissingDays         int              `json:"missing_days" doc:"拦计算的缺失的「组件 × 平台 × 天」（有没裁决的流水争议的日子不算缺失，算在 disputed_days 里）"`
	FirstMissing        string           `json:"first_missing" doc:"最早一天拦计算的缺口（有没裁决的流水争议的日子不算缺失，算在 disputed_days 里）；没有时为空字符串"`
	Vanished            int              `json:"vanished" doc:"有只提醒的缺口的「组件 × 平台」个数：已经从网易作品列表消失的，没卖过的、或者消失那天以后的日子"`
	VanishedMissingDays int              `json:"vanished_missing_days" doc:"只提醒的「组件 × 平台 × 天」"`
	Gaps                []gapView        `json:"gaps" doc:"没拉全的「组件 × 平台」，拦计算的（blocking）在前；已经消失又卖过的作品可能有两项（消失那天及之前拦、之后只提醒）。最多 50 项（个数以 incomplete、vanished 为准）。有没裁决的争议的日子不在 ranges 里"`
	DisputedDays        int              `json:"disputed_days" doc:"这一期没裁决的流水争议的天数（不论设没设跳过拉取、消没消失）；这些日子不算在 missing_days、gaps 里。不是 0 时计算会被拒绝（409 flow_incomplete）"`
	Disputes            []disputeGapView `json:"disputes" doc:"没裁决的流水争议，按组件、日子；最多 50 条（条数以 disputed_days 为准）"`
	LinkedDays          int              `json:"linked_days" doc:"这一期里关联日的天数：同一个「组件 × 平台」在被争议的日子上一次核对无误之后订单变多过、照常写进了流水，而那批争议（可能在别的期）还没裁决完。不是 0 时计算会被拒绝（409 flow_incomplete）"`
	Links               []linkGapView    `json:"links" doc:"这一期里的关联日，按组件、日子；最多 50 条（条数以 linked_days 为准）"`
	// UnregisteredIncomplete 是没设分成比例、流水没拉全的组件个数：它们的钻石在分母里，缺口照样拦计算（gaps 里带 unregistered）。
	UnregisteredIncomplete int `json:"unregistered_incomplete" doc:"其中没设分成比例的组件有几个流水不齐（照样计入 incomplete、拦计算；在 gaps 里带 unregistered: true）"`
}

// linkGapView 是这一期里的一个关联日（ledger.LinkGap）：多出来的单记在这一天，对应的争议日可能在别的期。
type linkGapView struct {
	movedDayView
	Batch    string           `json:"batch" doc:"那批争议的编号（争议按它整组裁决）"`
	Disputes []disputeDayView `json:"disputes" doc:"那批争议里还没裁决的，从早到晚"`
}

// disputeDayView 是关联日所属批次里一条还没裁决的争议：编号、版本、日子和它所在的结算期。
type disputeDayView struct {
	ID      int64  `json:"id" doc:"争议的编号"`
	Version int64  `json:"version" doc:"争议的版本"`
	Day     string `json:"day"`
	Period  string `json:"period" doc:"所在的结算期（如 2026-11）；不在任何结算期里为空字符串"`
}

// gapView 是一个没拉全的「组件 × 平台」（ledger.ListingGap）。平台就是所在「账号 × 平台」的平台。
type gapView struct {
	ComponentID int64    `json:"component_id"`
	Name        string   `json:"name" doc:"网易侧的作品名，可能为空（界面退回显示 item_id）"`
	ItemID      string   `json:"item_id" doc:"这个平台上的作品自己的 ID"`
	Vanished    bool     `json:"vanished" doc:"已经从网易作品列表消失"`
	Blocking    bool     `json:"blocking" doc:"拦计算：还在列表里的都拦；已经消失的，卖过的在消失那天及之前的拦，别的只提醒"`
	MissingDays int      `json:"missing_days"`
	Ranges      []string `json:"ranges" doc:"没拉全的日子，连续的写成「开始~结束」，单独一天只写日期；从早到晚，最多 10 段"`
	// Unregistered：这个组件在这一期没设分成比例（不在 records 里列出），缺口照样拦计算。
	Unregistered bool `json:"unregistered" doc:"这个组件没设分成比例（钱留在公账，不在 records 里列出），缺口照样拦计算"`
}

// disputeGapView 是结算期详情里一条没裁决的流水争议（ledger.DisputeGap）。平台就是所在「账号 × 平台」的平台。
type disputeGapView struct {
	ID             int64          `json:"id" doc:"争议的编号（裁决时用）"`
	ComponentID    int64          `json:"component_id"`
	Name           string         `json:"name" doc:"网易侧的作品名，可能为空（界面退回显示 item_id）"`
	ItemID         string         `json:"item_id" doc:"这个平台上的作品自己的 ID"`
	Day            string         `json:"day"`
	Kind           string         `json:"kind" enum:"lead_zero,empty,shrunk,untrusted" doc:"lead_zero 开头一段变成零单、empty 整段为空、shrunk 这一天订单数变少、untrusted 这一天没拉全而同一段里相邻日的上游值被否过（上游给的未采信；只能采用上游的）"`
	Batch          string         `json:"batch" doc:"属于哪一次拉取（同一次的可以整组裁决）"`
	StoredMissing  bool           `json:"stored_missing" doc:"库里没有这一天（只有 untrusted），stored_orders、stored_net_diamonds 为 0"`
	StoredOrders   int64          `json:"stored_orders" doc:"库里的订单数"`
	UpstreamOrders int64          `json:"upstream_orders" doc:"上游最近一次给的订单数"`
	StoredNet      int64          `json:"stored_net_diamonds" doc:"库里的净钻石（计算按它）"`
	UpstreamNet    int64          `json:"upstream_net_diamonds" doc:"上游最近一次给的净钻石"`
	Version        int64          `json:"version" doc:"版本：上游候选值变了、或者这批争议的关联日变了都加一；裁决时放进 seen"`
	UpstreamAt     int64          `json:"upstream_fetched_at" doc:"上游候选值那一次的取数开始时刻（Unix 秒）"`
	LinkedDays     []movedDayView `json:"linked_days" doc:"这批争议的关联日：同一个「组件 × 平台」在被争议的日子上一次核对无误之后订单变多过的日子（可能在别的期，那一期裁决之前也可能多算）；没有时为空数组"`
}

// driftView 是已经计算的「账号 × 平台」现在的流水和计算时定格的数字的比较（ledger.Drift）。不会自动重算。
type driftView struct {
	LiveTotalDiamonds int64 `json:"live_total_diamonds" doc:"按现在的流水，这个「账号 × 平台」全部「组件 × 平台」的净钻石（设了跳过拉取的，库里已有的流水照算）"`
	DiffDiamonds      int64 `json:"diff_diamonds" doc:"live_total_diamonds − 定格的 total_diamonds"`
	Components        int   `json:"components" doc:"流水与定格时不一样的「组件 × 平台」个数；不是 0 就是算过之后流水变了，要不要重算由人决定"`
}

const (
	maxGapViews  = 50
	maxGapRanges = 10
)

func rangeView(r ledger.DayRange) string {
	if r.From == r.To {
		return string(r.From)
	}
	return string(r.From) + "~" + string(r.To)
}

func toCoverageView(c ledger.Coverage) *coverageView {
	v := &coverageView{Components: c.Components, Incomplete: c.Incomplete, MissingDays: c.MissingDays, FirstMissing: string(c.FirstMissing),
		Vanished: c.Vanished, VanishedMissingDays: c.VanishedMissingDays, Gaps: []gapView{}, DisputedDays: len(c.Disputes),
		Disputes: []disputeGapView{}, LinkedDays: len(c.Links), Links: []linkGapView{}}
	for _, d := range c.Disputes {
		if len(v.Disputes) == maxGapViews {
			break
		}
		dv := disputeGapView{ID: d.ID, ComponentID: d.ComponentID, Name: d.ComponentName, ItemID: d.ItemID,
			Day: string(d.Day), Kind: d.Kind, Batch: d.Batch, StoredMissing: d.StoredMissing, StoredOrders: d.Stored.OrderCount,
			UpstreamOrders: d.Upstream.OrderCount, StoredNet: d.Stored.NetDiamonds, UpstreamNet: d.Upstream.NetDiamonds,
			Version: d.Version, UpstreamAt: d.UpstreamAt, LinkedDays: []movedDayView{}}
		for _, m := range d.LinkedDays {
			dv.LinkedDays = append(dv.LinkedDays, toMovedDayView(m))
		}
		v.Disputes = append(v.Disputes, dv)
	}
	for _, k := range c.Links {
		if len(v.Links) == maxGapViews {
			break
		}
		lv := linkGapView{movedDayView: toMovedDayView(k.MovedDay), Batch: k.Batch, Disputes: []disputeDayView{}}
		for _, d := range k.Disputes {
			lv.Disputes = append(lv.Disputes, disputeDayView{ID: d.ID, Version: d.Version, Day: string(d.Day), Period: d.Period})
		}
		v.Links = append(v.Links, lv)
	}
	for _, g := range c.Gaps {
		if len(v.Gaps) == maxGapViews {
			break
		}
		gv := gapView{ComponentID: g.ComponentID, Name: g.ComponentName, ItemID: g.ItemID, Vanished: g.Vanished, Blocking: g.Blocking,
			MissingDays: g.MissingDays, Ranges: []string{}}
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

func toDriftView(d *ledger.Drift) *driftView {
	if d == nil {
		return nil
	}
	return &driftView{LiveTotalDiamonds: d.LiveTotalDiamonds, DiffDiamonds: d.DiffDiamonds, Components: d.Components}
}

// recordRowView 是结算期里一个组件在一个平台上的流水和分成（RecordRow）。没有"上架项"的 id：用组件 + 平台来指。
type recordRowView struct {
	ComponentID      int64            `json:"component_id"`
	AccountID        int64            `json:"account_id"`
	AccountLabel     string           `json:"account_label"`
	Platform         string           `json:"platform" enum:"pe,pc"`
	ItemID           string           `json:"item_id" doc:"这个平台上的作品自己的 ID（拿去网易对这一行的账用它）：电脑版的和手机版的不同"`
	Name             string           `json:"name" doc:"网易侧的作品名，可能为空（界面退回显示 item_id）"`
	SkipSync         bool             `json:"skip_sync" doc:"这个平台设了跳过拉取：不拉、不查缺口，库里已有的流水照常计入（这一期没有流水的不列）"`
	Totals           totalsView       `json:"totals"`
	Shares           []shareEntryView `json:"shares" doc:"结算期最后一天生效的比例（已计算的是计算时定格的那套）；只有 .own 时只含自己那一项"`
	EarnedFen        *int64           `json:"earned_fen" doc:"这一行分到的金额；还没计算或不参与分成时为 null；只有 .own 时一律为 null"`
	Frozen           bool             `json:"frozen" doc:"数字来自计算时的定格，而不是当前的实时流水"`
	MissingDays      int              `json:"missing_days" doc:"这一期已经过去的日子里没拉全的天数（有没裁决的流水争议的日子不算缺失，算在 disputed_days 里）"`
	CoveredThrough   string           `json:"covered_through" doc:"从这一期第一天起连续拉全到哪一天（今天拉过就算到今天；有没裁决的争议的日子不打断它）；第一天就没拉全时为空字符串"`
	LiveNetDiamonds  *int64           `json:"live_net_diamonds" doc:"所在「账号 × 平台」已经计算时，这一行现在的净钻石（与定格的 totals 比）；没计算时为 null"`
	AllottedFen      *int64           `json:"allotted_fen" doc:"已经计算时，这一行分到的（扣组件成本之前）；没计算时为 null；只有 .own 时一律为 null"`
	ComponentCostFen *int64           `json:"component_cost_fen" doc:"已经计算时，从这一行分到的里扣的组件成本（没有为 0）；earned_fen = allotted_fen − 它；没计算时为 null；只有 .own 时一律为 null"`
}

// memberShareItemView 是一个成员的应得里来自某个"组件 × 平台"的那一笔（MemberShareItem）。
type memberShareItemView struct {
	ComponentID  *int64 `json:"component_id" doc:"这一笔没有对应的组件时为 null（库里只有「成员 × 平台」的历史数据）"`
	Name         string `json:"name"`
	ItemID       string `json:"item_id" doc:"这个平台上的作品自己的 ID；旧数据为空字符串"`
	AccountID    *int64 `json:"account_id"`
	AccountLabel string `json:"account_label"`
	Platform     string `json:"platform" enum:"pe,pc"`
	RatioBps     *int   `json:"ratio_bps" doc:"计算时用的比例；旧数据为 null"`
	EarnedFen    int64  `json:"earned_fen"`
}

// memberShareView 是一个成员在结算期里的应得（MemberShare），多出 paid_fen、unpaid_fen：
// 按"先打的款先抵最早的应得"分摊（ledger.Payouts），这一期的应得里已付和未付的部分。已付、未付是打款的情况，
// 看的人对这位成员有打款（payments.view）或账目（balance.view）的查看权限才给，否则为 null（见 paidScope）。
type memberShareView struct {
	MemberID   int64                 `json:"member_id"`
	MemberName string                `json:"member_name"`
	EarnedFen  int64                 `json:"earned_fen"`
	PaidFen    *int64                `json:"paid_fen" doc:"这一期的应得里已付的部分（打款合计按结算期先后依次抵扣各期应得）；看的人对这位成员既没有 payments.view 也没有 balance.view 时为 null"`
	UnpaidFen  *int64                `json:"unpaid_fen" doc:"这一期的应得里还没付的部分；给的时候 earned_fen = paid_fen + unpaid_fen，不给时同 paid_fen 为 null"`
	Items      []memberShareItemView `json:"items" doc:"按「组件 × 平台」分开的明细，合计等于 earned_fen；顺序：账号、平台（手机版在前）、组件"`
}

// paidScope 是当前用户能看哪些成员的已付、未付：打款（payments.view）或账目（balance.view）的查看范围。
// 账目本来就给这位成员的已付合计和各期应得（"按结算期抵扣"只是把已付合计按先后分到各期），所以两者任一都行；
// 只有收益（income.view）权限的人看得到应得，看不到已付。
type paidScope struct{ payments, balance dataScope }

func paidScopeOf(ctx context.Context) paidScope {
	return paidScope{payments: scopeOf(ctx, "payments.view"), balance: scopeOf(ctx, "balance.view")}
}

func (s paidScope) sees(memberID int64) bool {
	return s.payments.Sees(memberID) || s.balance.Sees(memberID)
}

// payoutsFor 是要算哪些成员的分摊（ledger.Payouts 的参数）：0 是全部；ok 为假时谁的都不用算。
func (s paidScope) payoutsFor() (member int64, ok bool) {
	switch {
	case s.payments.All || s.balance.All:
		return 0, true
	case s.payments.MemberID != nil:
		return *s.payments.MemberID, true
	case s.balance.MemberID != nil:
		return *s.balance.MemberID, true
	}
	return 0, false
}

// periodSyncView 是这一期涉及的"组件 × 平台"的拉取情况（PeriodSyncState）：还在拉取的（pending.PulledSold：没跳过、
// 作品列表里还在、上过架或者卖过、账号没停用）、看的人看得到的组件。与 accounts[].coverage
// 同一口径（同一份逐个"组件 × 平台"的检查），只是不算停用账号下的、已经消失的。
type periodSyncView struct {
	LastSuccessAt int64  `json:"last_success_at" doc:"最近一次拉取成功的时间；0 = 还没拉取过"`
	SyncedTo      string `json:"synced_to" doc:"各「组件 × 平台」从这一期第一天起都已连续拉全到的日期（最小值，最晚是结算日；今天拉过就算到今天；有没裁决的争议的日子不打断它）；有从第一天就没拉全的是空字符串"`
	Failing       int    `json:"failing" doc:"连续失败了 2 次以上的「组件 × 平台」个数（与待处理事项的「拉取失败」同一口径；偶尔一次失败会自动重试，不算）"`
	Incomplete    int    `json:"incomplete" doc:"这一期已经过去的日子里有没拉全的「组件 × 平台」个数（含算完之后才新增的作品）"`
	MissingDays   int    `json:"missing_days" doc:"它们没拉全的「组件 × 平台 × 天」（有没裁决的流水争议的日子不算缺失，算在 disputed_days 里）"`
	DisputedDays  int    `json:"disputed_days" doc:"它们这一期没裁决的流水争议的天数"`
	LinkedDays    int    `json:"linked_days" doc:"它们这一期里关联日的天数（所属那批争议还没裁决完）"`
}

// periodDetailView 是结算期详情（PeriodDetail）。
type periodDetailView struct {
	Period         periodView         `json:"period"`
	Status         string             `json:"status" enum:"pending,partial,settled"`
	Progress       periodProgressView `json:"progress"`
	Sync           periodSyncView     `json:"sync"`
	Accounts       []accountRowView   `json:"accounts" doc:"只有 income.view.own 时为空数组"`
	Records        []recordRowView    `json:"records" doc:"只有 income.view.own 时只含自己能看的组件"`
	MemberShares   []memberShareView  `json:"member_shares" doc:"只有 income.view.own 时只含自己"`
	BankTotalFen   int64              `json:"bank_total_fen" doc:"已录入的到账合计；只有 income.view.own 时为 0"`
	CompanyFen     int64              `json:"company_fen" doc:"已计算部分留在公账的合计；只有 income.view.own 时为 0"`
	UnfinishedDays int                `json:"unfinished_days" doc:"这一期里今天和以后的天数（还没过完，流水不可能拉全）；已经结束的为 0。不是 0 时计算会被拒绝（409 period_not_ended）"`
	Confirm        *confirmView       `json:"confirm" doc:"现在计算要确认的内容（录了到账的「账号 × 平台」），确认照算时原样放进请求体的 confirm；empty 为 true 时不用确认。既没有 income.manage 也没有 income.view.all 时为 null"`
	Deductions     *deductionsView    `json:"deductions" doc:"这一期的扣除项（税费、共有成本）：能看全部收益（income.view.all）或有 income.manage 时给，别的为 null"`
}

// confirmView 是计算要确认的内容（ledger.Confirmation）：确认照算时原样带回，计算的事务里比较。
type confirmView struct {
	Empty          bool                  `json:"empty" doc:"没有要确认的（下面都为空、unfinished_days 为 0）；带回时不看它"`
	Gaps           []confirmGapView      `json:"gaps" doc:"拦计算的缺口：哪个「组件 × 平台」、哪几段日子（全部，不截断）"`
	Disputes       []confirmDisputeView  `json:"disputes" doc:"没裁决的流水争议：编号和版本"`
	Links          []confirmLinkView     `json:"links" doc:"关联日：批次、「组件 × 平台」、日子、变多之前和此刻的订单数与净钻石、那批没裁决的争议的编号和版本"`
	UnfinishedDays int                   `json:"unfinished_days" doc:"这一期还没到的天数"`
	ItemLists      []confirmItemListView `json:"item_lists" doc:"这一期结束之后没拿到过完整作品列表的「账号 × 平台」"`
}

type confirmGapView struct {
	ComponentID int64    `json:"component_id"`
	Platform    string   `json:"platform" enum:"pe,pc"`
	Ranges      []string `json:"ranges" doc:"连续的写成「开始~结束」，单独一天只写日期；从早到晚"`
}

type confirmDisputeView struct {
	ID      int64 `json:"id"`
	Version int64 `json:"version"`
}

type confirmLinkView struct {
	Batch          string               `json:"batch"`
	ComponentID    int64                `json:"component_id"`
	Platform       string               `json:"platform" enum:"pe,pc"`
	Day            string               `json:"day" format:"date"`
	OldOrders      int64                `json:"old_orders" doc:"变多之前的订单数"`
	NewOrders      int64                `json:"new_orders" doc:"此刻的订单数"`
	OldNetDiamonds int64                `json:"old_net_diamonds"`
	NewNetDiamonds int64                `json:"new_net_diamonds"`
	Disputes       []confirmDisputeView `json:"disputes" doc:"那批争议里还没裁决的：编号和版本"`
}

// confirmLinkInput 是请求体里带回的一个关联日（confirmLinkView 原样带回）。量和争议可以不给：当成 0 和空，和此刻的对不上时
// 回答 409 confirm_stale。
type confirmLinkInput struct {
	Batch          string               `json:"batch"`
	ComponentID    int64                `json:"component_id"`
	Platform       string               `json:"platform" enum:"pe,pc"`
	Day            string               `json:"day" format:"date"`
	OldOrders      int64                `json:"old_orders,omitempty"`
	NewOrders      int64                `json:"new_orders,omitempty"`
	OldNetDiamonds int64                `json:"old_net_diamonds,omitempty"`
	NewNetDiamonds int64                `json:"new_net_diamonds,omitempty"`
	Disputes       []confirmDisputeView `json:"disputes,omitempty" maxItems:"10000"`
}

type confirmItemListView struct {
	AccountID int64  `json:"account_id"`
	Platform  string `json:"platform" enum:"pe,pc"`
}

// confirmInput 是请求体里带回的待确认内容：结算期详情的 confirm 原样放进来（empty 不看）；各项都可以不给（当成空）。
type confirmInput struct {
	Empty          bool                  `json:"empty,omitempty" doc:"不看"`
	Gaps           []confirmGapView      `json:"gaps,omitempty" maxItems:"10000"`
	Disputes       []confirmDisputeView  `json:"disputes,omitempty" maxItems:"10000"`
	Links          []confirmLinkInput    `json:"links,omitempty" maxItems:"10000"`
	UnfinishedDays int                   `json:"unfinished_days,omitempty"`
	ItemLists      []confirmItemListView `json:"item_lists,omitempty" maxItems:"1000"`
}

// listingKeys 是"组件 × 平台"和上架项编号的对照（待确认内容在接口里用组件 + 平台指上架项）。
type listingKeys struct {
	byListing map[int64]componentPlatform
	byKey     map[componentPlatform]int64
}

func listingKeysOf(components []catalog.Component) listingKeys {
	k := listingKeys{byListing: map[int64]componentPlatform{}, byKey: map[componentPlatform]int64{}}
	for _, c := range components {
		for _, l := range c.Platforms {
			key := componentPlatform{c.ID, l.Platform}
			k.byListing[l.ID], k.byKey[key] = key, l.ID
		}
	}
	return k
}

func toConfirmView(c ledger.Confirmation, keys listingKeys) *confirmView {
	c = c.Normalize()
	v := &confirmView{Empty: c.Empty(), Gaps: []confirmGapView{}, Disputes: []confirmDisputeView{}, Links: []confirmLinkView{},
		UnfinishedDays: c.Unfinished, ItemLists: []confirmItemListView{}}
	for _, g := range c.Gaps {
		key := keys.byListing[g.ListingID]
		gv := confirmGapView{ComponentID: key.componentID, Platform: key.platform, Ranges: []string{}}
		for _, r := range g.Ranges {
			gv.Ranges = append(gv.Ranges, rangeView(r))
		}
		v.Gaps = append(v.Gaps, gv)
	}
	for _, d := range c.Disputes {
		v.Disputes = append(v.Disputes, confirmDisputeView{ID: d.ID, Version: d.Version})
	}
	for _, k := range c.Links {
		key := keys.byListing[k.ListingID]
		lv := confirmLinkView{Batch: k.Batch, ComponentID: key.componentID, Platform: key.platform, Day: string(k.Day),
			OldOrders: k.OldOrders, NewOrders: k.NewOrders, OldNetDiamonds: k.OldNet, NewNetDiamonds: k.NewNet, Disputes: []confirmDisputeView{}}
		for _, d := range k.Disputes {
			lv.Disputes = append(lv.Disputes, confirmDisputeView{ID: d.ID, Version: d.Version})
		}
		v.Links = append(v.Links, lv)
	}
	for _, l := range c.ItemLists {
		v.ItemLists = append(v.ItemLists, confirmItemListView{AccountID: l.AccountID, Platform: l.Platform})
	}
	return v
}

// confirmationOf 把请求体里的待确认内容换回 ledger.Confirmation。认不出的（不存在的组件、写错的日期）原样换成对不上的值：
// 比较时一定不一样，回答 409 confirm_stale 和此刻的内容，而不是 400。
func confirmationOf(v *confirmInput, keys listingKeys) ledger.Confirmation {
	var c ledger.Confirmation
	if v == nil {
		return c
	}
	c.Unfinished = v.UnfinishedDays
	for _, g := range v.Gaps {
		gap := ledger.ConfirmGap{ListingID: keys.byKey[componentPlatform{g.ComponentID, g.Platform}]}
		for _, r := range g.Ranges {
			from, to, ok := strings.Cut(r, "~")
			if !ok {
				to = from
			}
			gap.Ranges = append(gap.Ranges, ledger.DayRange{From: bjtime.Day(from), To: bjtime.Day(to)})
		}
		c.Gaps = append(c.Gaps, gap)
	}
	for _, d := range v.Disputes {
		c.Disputes = append(c.Disputes, ledger.ConfirmDispute{ID: d.ID, Version: d.Version})
	}
	for _, k := range v.Links {
		link := ledger.ConfirmLink{Batch: k.Batch, ListingID: keys.byKey[componentPlatform{k.ComponentID, k.Platform}],
			Day: bjtime.Day(k.Day), OldOrders: k.OldOrders, NewOrders: k.NewOrders, OldNet: k.OldNetDiamonds, NewNet: k.NewNetDiamonds}
		for _, d := range k.Disputes {
			link.Disputes = append(link.Disputes, ledger.ConfirmDispute{ID: d.ID, Version: d.Version})
		}
		c.Links = append(c.Links, link)
	}
	for _, l := range v.ItemLists {
		c.ItemLists = append(c.ItemLists, ledger.ConfirmItemList{AccountID: l.AccountID, Platform: l.Platform})
	}
	return c
}

// periodSnapshot 是拼一份结算期详情要读的东西，全部读自同一个只读事务（ledger.Reader）：中途有人改到账、计算、记打款、
// 重拉流水、改跳过拉取、停用账号，应得、来源明细、已付未付、账号行的覆盖、页头的拉取情况、作品目录也对得上。
type periodSnapshot struct {
	detail     *ledger.Detail
	items      []ledger.ShareItem              // 成员应得的来源明细（只有要给成员应得时才读）
	payouts    map[int64][]ledger.PeriodPayout // 打款按期的分摊（只有看的人看得到已付时才读）
	scope      *incomeScope
	dir        *accountDirectory
	components []catalog.Component
	sync       periodSyncView
	statements map[acctPlatform][]periodStatementView // 这一期网易还列着的结算单（只有 income.view.all 时才读）
}

func (s *Server) getPeriod(ctx context.Context, in *periodIDInput) (*body[periodDetailView], error) {
	paid := paidScopeOf(ctx)
	var snap periodSnapshot
	err := s.deps.Ledger.Read(ctx, func(r *ledger.Reader) error {
		q := r.Querier()
		var err error
		// 第一条读就定下了这个事务看到的时刻：可见的作品、网易账号、作品目录、账本、拉取状态都是那一刻的。
		if snap.scope, err = s.incomeScopeIn(ctx, q); err != nil {
			return err
		}
		if snap.dir, err = s.accountDirectoryIn(ctx, q); err != nil {
			return err
		}
		if snap.components, err = s.deps.Catalog.ListComponentsIn(ctx, q); err != nil {
			return err
		}
		if snap.detail, err = r.Detail(ctx, in.PeriodID); err != nil {
			return err
		}
		if !snap.scope.seesDetail(snap.detail) {
			return apperr.NotFound("结算期") // 与不存在的结算期回答得一模一样
		}
		if snap.sync, err = s.periodSync(ctx, q, snap.detail, snap.scope, snap.components, snap.dir.inactive); err != nil {
			return err
		}
		if snap.scope.all {
			rows, err := statements.ListIn(ctx, q, statements.Filter{Months: []string{snap.detail.Period.Label()}, OnlyListed: true})
			if err != nil {
				return err
			}
			snap.statements = periodStatementsOf(rows)
		}
		only, ok := snap.scope.sharesFor()
		if !ok {
			return nil
		}
		if snap.items, err = r.ShareItems(ctx, in.PeriodID, only); err != nil {
			return err
		}
		if member, ok := paid.payoutsFor(); ok {
			snap.payouts, err = r.Payouts(ctx, member)
		}
		return err
	})
	if err != nil {
		return nil, err
	}
	d, sc, dir, components := snap.detail, snap.scope, snap.dir, snap.components
	items := platformItemIDsOf(components)
	names := componentNamesOf(components)
	v := periodDetailView{
		Period: toPeriodView(d.Period), Status: d.Status, Progress: progressOf(d.Accounts),
		Accounts: []accountRowView{}, Records: []recordRowView{}, UnfinishedDays: d.Unfinished,
	}
	if sc.all || principalOf(ctx).Has("income.manage") {
		v.Confirm = toConfirmView(d.Confirm, listingKeysOf(components))
	}
	if sc.all {
		v.BankTotalFen, v.CompanyFen = d.BankTotalFen, d.CompanyFen
		for i, r := range d.Accounts {
			row := accountRowView{
				AccountID: r.AccountID, AccountLabel: r.AccountLabel, AccountActive: !dir.inactive[r.AccountID],
				EmailMasked: dir.emails[r.AccountID], Platform: r.Platform,
				TotalDiamonds: r.TotalDiamonds, RegisteredDiamonds: r.RegisteredDiamonds, BankAmountFen: r.BankAmountFen,
				DistributableFen: r.DistributableFen, CompanyFen: r.CompanyFen, Calculated: r.Calculated(), CalculatedAt: r.CalculatedAt,
				Unverified: r.Unverified,
			}
			row.Statement, row.Statements = periodStatementFields(snap.statements[acctPlatform{r.AccountID, r.Platform}])
			var check *ledger.FlowCheck
			if i < len(d.Checks) { // ledger 保证与 Accounts 一一对应
				check = &d.Checks[i]
				row.Coverage, row.Drift = toCoverageView(check.Coverage), toDriftView(check.Drift)
				row.ItemListCompleteAt, row.ItemListAfterEnd = check.ItemListAt, check.ItemListAfterEnd
			}
			if i < len(d.Extras) {
				fillAccountExtras(&row, d.Extras[i], check, names)
			}
			v.Accounts = append(v.Accounts, row)
		}
	}
	if sc.all || principalOf(ctx).Has("income.manage") {
		v.Deductions = toDeductionsView(d, names)
	}
	for _, r := range d.Records {
		// 没设分成比例的组件不一行一行列出（钱留在公账；个数见 accounts[].unregistered_components）。
		if len(r.Shares) == 0 {
			continue
		}
		if sc.seesComponent(r.ComponentID) {
			v.Records = append(v.Records, sc.recordView(r, dir.labels, items))
		}
	}
	v.Sync = snap.sync
	v.MemberShares = memberShareViews(d, snap, sc, paid, items)
	return respond(v), nil
}

// platformItemIDs 是各"组件 × 平台"在这个平台上的作品自己的 ID。ledger 给的 item_id 是组件的主 ID（有手机版时是
// 手机版的），可电脑版那一行要拿去网易对账，得用电脑版自己的 ID。两种键：listing ID，以及组件 + 平台。
type platformItemIDs struct {
	byListing   map[int64]string
	byComponent map[componentPlatform]string
}

type componentPlatform struct {
	componentID int64
	platform    string
}

func platformItemIDsOf(components []catalog.Component) platformItemIDs {
	out := platformItemIDs{byListing: map[int64]string{}, byComponent: map[componentPlatform]string{}}
	for _, c := range components {
		for _, l := range c.Platforms {
			out.byListing[l.ID] = l.ItemID
			out.byComponent[componentPlatform{c.ID, l.Platform}] = l.ItemID
		}
	}
	return out
}

func (sc *incomeScope) recordView(r ledger.RecordRow, labels map[int64]string, items platformItemIDs) recordRowView {
	itemID, ok := items.byListing[r.ListingID]
	if !ok {
		itemID = r.ItemID
	}
	v := recordRowView{
		ComponentID: r.ComponentID, AccountID: r.AccountID, AccountLabel: labels[r.AccountID], Platform: r.Platform,
		ItemID: itemID, Name: r.ComponentName, SkipSync: r.SkipSync, Totals: toTotalsView(r.Totals), Shares: []shareEntryView{}, Frozen: r.Frozen,
		MissingDays: r.MissingDays, CoveredThrough: string(r.CoveredThrough),
	}
	if r.LiveTotals != nil {
		net := r.LiveTotals.NetDiamonds
		v.LiveNetDiamonds = &net
	}
	for _, e := range r.Shares {
		if sc.all || (sc.member != nil && e.MemberID == *sc.member) {
			v.Shares = append(v.Shares, shareEntryView{MemberID: e.MemberID, MemberName: e.MemberName, RatioBps: e.RatioBps})
		}
	}
	if sc.all {
		v.EarnedFen = r.EarnedFen
		v.AllottedFen = r.AllottedFen
		if r.AllottedFen != nil {
			cost := int64(0)
			if r.ComponentCostFen != nil {
				cost = *r.ComponentCostFen
			}
			v.ComponentCostFen = &cost
		}
	}
	return v
}

// sharesFor 是这个人能看哪些成员的应得（ledger.ShareItems 的参数）：0 是全部；ok 为假时谁的都看不到（只有 .own、没绑定成员）。
func (sc *incomeScope) sharesFor() (member int64, ok bool) {
	switch {
	case sc.all:
		return 0, true
	case sc.member != nil:
		return *sc.member, true
	}
	return 0, false
}

// memberShareViews 拼出成员应得：来源明细取自计算时定格的数据（snap.items），已付、未付按 snap.payouts 分摊、只给看得到
// 这位成员已付的人（paidScope）。只有 .own 的人只有他自己的（没绑定成员就是空的）。明细的作品 ID 换成这个平台上的作品自己的 ID。
func memberShareViews(d *ledger.Detail, snap periodSnapshot, sc *incomeScope, paid paidScope, ids platformItemIDs) []memberShareView {
	out := []memberShareView{}
	only, ok := sc.sharesFor()
	if !ok {
		return out
	}
	byMember := map[int64][]memberShareItemView{}
	for _, it := range snap.items {
		itemID := it.ItemID
		if it.ComponentID != nil {
			if own, ok := ids.byComponent[componentPlatform{*it.ComponentID, it.Platform}]; ok {
				itemID = own
			}
		}
		byMember[it.MemberID] = append(byMember[it.MemberID], memberShareItemView{
			ComponentID: it.ComponentID, Name: it.ComponentName, ItemID: itemID, AccountID: it.AccountID,
			AccountLabel: it.AccountLabel, Platform: it.Platform, RatioBps: it.RatioBps, EarnedFen: it.EarnedFen,
		})
	}
	for _, m := range d.MemberShares {
		if only != 0 && m.MemberID != only {
			continue
		}
		v := memberShareView{MemberID: m.MemberID, MemberName: m.MemberName, EarnedFen: m.EarnedFen, Items: byMember[m.MemberID]}
		if v.Items == nil {
			v.Items = []memberShareItemView{}
		}
		if paid.sees(m.MemberID) {
			p, u := int64(0), m.EarnedFen // Payouts 里一定有这一期（他有应得记录）；以防万一按"一分没付"给
			for _, pp := range snap.payouts[m.MemberID] {
				if pp.PeriodID == d.Period.ID {
					p, u = pp.PaidFen, pp.UnpaidFen
				}
			}
			v.PaidFen, v.UnpaidFen = &p, &u
		}
		out = append(out, v)
	}
	return out
}

// periodSync 汇总这一期还在拉取的"组件 × 平台"的拉取状态（见 periodSyncView）。按 ledger 逐个"组件 × 平台"的检查
// （Detail.Listings，与 accounts[].coverage 同一份）数，不按组件明细：算完之后才新增的作品不在明细里，缺口照样要数。
// 还在拉取的按 pending.PulledSold（卖过的、看上去从未上架的也在拉），连续失败够 pending.SyncFailuresToReport 次才算
// "失败"：与待处理事项的"拉取失败"同一口径。
//
// synced_to 按这一期实际拉全了的日子算（ListingCheck.CoveredThrough），不看拉取状态里"拉到过的最晚一天"：中间缺了几天
// （账号掉线、作品消失又回来）时，那个日期照样是今天，会让人以为这一期齐了。
// q 是详情的只读事务（与 d 同一个时刻）。
func (s *Server) periodSync(ctx context.Context, q db.Querier, d *ledger.Detail, sc *incomeScope, components []catalog.Component,
	inactive map[int64]bool) (periodSyncView, error) {
	var v periodSyncView
	var checks []ledger.ListingCheck
	for _, l := range d.Listings {
		if sc.seesComponent(l.ComponentID) {
			checks = append(checks, l)
		}
	}
	if len(checks) == 0 {
		return v, nil
	}
	sold, err := s.pendingFinder().SoldNeverListedIn(ctx, q, components)
	if err != nil {
		return v, err
	}
	pulled := pending.PulledSold(components, inactive, sold)
	states, err := flow.StatesIn(ctx, q)
	if err != nil {
		return v, err
	}
	uncovered, haveMin := false, false
	for _, l := range checks {
		if _, ok := pulled[l.ListingID]; !ok {
			continue
		}
		st := states[l.ListingID]
		v.LastSuccessAt = max(v.LastSuccessAt, st.LastSuccessAt)
		if st.Failures >= pending.SyncFailuresToReport {
			v.Failing++
		}
		if l.MissingDays > 0 {
			v.Incomplete++
			v.MissingDays += l.MissingDays
		}
		v.DisputedDays += l.Disputed
		v.LinkedDays += l.Linked
		switch {
		case l.CoveredThrough == "":
			uncovered = true
		case !haveMin || string(l.CoveredThrough) < v.SyncedTo:
			v.SyncedTo, haveMin = string(l.CoveredThrough), true
		}
	}
	if uncovered {
		v.SyncedTo = ""
	}
	return v, nil
}

type updatePeriodInput struct {
	PeriodID int64 `path:"period_id"`
	Body     struct {
		Notes string `json:"notes" doc:"备注，最多 500 个字符；空字符串是清空"`
	}
}

func (s *Server) updatePeriod(ctx context.Context, in *updatePeriodInput) (*body[periodView], error) {
	if err := s.deps.Ledger.SetNotes(ctx, in.PeriodID, in.Body.Notes); err != nil {
		return nil, err
	}
	p, err := s.deps.Ledger.GetPeriod(ctx, in.PeriodID)
	if err != nil {
		return nil, err
	}
	return respond(toPeriodView(*p)), nil
}

type bankAmountInput struct {
	PeriodID  int64  `path:"period_id"`
	AccountID int64  `path:"account_id"`
	Platform  string `path:"platform" doc:"pe 手机版，pc 电脑版"`
	Body      struct {
		BankAmountFen *int64 `json:"bank_amount_fen" doc:"银行实际到账（整数分，不小于 0、小于 10 亿元）；null 是清除"`
	}
}

// setBankAmount 成功时没有响应体（204）。平台、金额的检查都在 ledger（bad_platform、bad_amount），
// 结算期、网易账号不存在时是 ledger 的 404。
func (s *Server) setBankAmount(ctx context.Context, in *bankAmountInput) (*struct{}, error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	by := principalOf(ctx).UserID
	if err := s.deps.Ledger.SetBankAmount(ctx, in.PeriodID, in.AccountID, in.Platform, in.Body.BankAmountFen, &by); err != nil {
		return nil, err
	}
	return nil, nil
}

// calcResultView 是一次计算的摘要（CalcResult）：by_member 由 map 换成按成员 id 排的数组、带上名字。
type calcResultView struct {
	Rows               int                 `json:"rows" doc:"计算了几个「账号 × 平台」"`
	DistributableFen   int64               `json:"distributable_fen" doc:"分给成员的合计；没有 income.view.all 时为 0"`
	CompanyFen         int64               `json:"company_fen" doc:"留在公账的合计；没有 income.view.all 时为 0"`
	ByMember           []memberEarnedView  `json:"by_member" doc:"各成员这次算出的应得；没有 income.view.all 时只含自己"`
	Incomplete         []rowCoverageView   `json:"incomplete" doc:"确认照算时有拦计算的缺口或没裁决的流水争议的「账号 × 平台」；没有时是空数组"`
	Vanished           []rowCoverageView   `json:"vanished" doc:"有只提醒的缺口（已经从网易作品列表消失的）的「账号 × 平台」；没有时是空数组"`
	ItemListUnverified []itemListCheckView `json:"item_list_unverified" doc:"确认照算时这一期结束之后没拿到过完整作品列表的「账号 × 平台」；没有时是空数组"`
	UnfinishedDays     int                 `json:"unfinished_days" doc:"确认照算时这一期还有几天没到；否则为 0"`
}

// itemListCheckView 是一个「账号 × 平台」最近一次拿到完整作品列表的时间（ledger.ItemListCheck）。
type itemListCheckView struct {
	AccountID    int64  `json:"account_id"`
	AccountLabel string `json:"account_label"`
	Platform     string `json:"platform" enum:"pe,pc"`
	CompleteAt   int64  `json:"complete_at" doc:"最近一次拿到完整作品列表的时间；0 = 没拿到过"`
}

// rowCoverageView 是计算结果里一个「账号 × 平台」缺了多少（ledger.RowCoverage 的概要）。
type rowCoverageView struct {
	AccountID    int64  `json:"account_id"`
	AccountLabel string `json:"account_label"`
	Platform     string `json:"platform" enum:"pe,pc"`
	Components   int    `json:"components" doc:"有缺失的「组件 × 平台」个数（只有争议的不算）"`
	MissingDays  int    `json:"missing_days" doc:"它们缺失的「组件 × 平台 × 天」（有没裁决的流水争议的日子不算缺失，算在 disputed_days 里）"`
	FirstMissing string `json:"first_missing" doc:"最早没拉全的一天"`
	DisputedDays int    `json:"disputed_days" doc:"没裁决的流水争议的天数（incomplete 里才有；vanished 里为 0）"`
	LinkedDays   int    `json:"linked_days" doc:"关联日的天数（incomplete 里才有；vanished 里为 0）"`
}

// rowCoverageViews 转换计算结果里的覆盖情况；vanished 为真时取已经消失的那部分。
func rowCoverageViews(rows []ledger.RowCoverage, labels map[int64]string, vanished bool) []rowCoverageView {
	out := []rowCoverageView{}
	for _, r := range rows {
		v := rowCoverageView{AccountID: r.AccountID, AccountLabel: labels[r.AccountID], Platform: r.Platform,
			Components: r.Incomplete, MissingDays: r.MissingDays, FirstMissing: string(r.FirstMissing), DisputedDays: len(r.Disputes),
			LinkedDays: len(r.Links)}
		if vanished {
			v.Components, v.MissingDays, v.FirstMissing, v.DisputedDays, v.LinkedDays = r.Vanished, r.VanishedMissingDays, "", 0, 0
			for _, g := range r.Gaps {
				if !g.Blocking && len(g.Ranges) > 0 && (v.FirstMissing == "" || string(g.Ranges[0].From) < v.FirstMissing) {
					v.FirstMissing = string(g.Ranges[0].From)
				}
			}
		}
		out = append(out, v)
	}
	return out
}

// calculateInput 是计算分成的请求：请求体可以不带。
type calculateInput struct {
	PeriodID int64 `path:"period_id"`
	Body     *struct {
		ConfirmIncomplete bool          `json:"confirm_incomplete,omitempty" doc:"流水没拉全、有没裁决的流水争议或关联日、结算期结束之后没拿到过完整的作品列表、这一期还没结束时也照算；要和 confirm 一起给"`
		Confirm           *confirmInput `json:"confirm,omitempty" doc:"confirm_incomplete 为 true 时：确认的人看到的待确认内容（结算期详情的 confirm 原样带回）。不给、或者和此刻的不一样时 409 confirm_stale"`
	}
}

type memberEarnedView struct {
	MemberID   int64  `json:"member_id"`
	MemberName string `json:"member_name"`
	EarnedFen  int64  `json:"earned_fen"`
}

// calculatePeriod 返回的摘要同样按数据范围过滤：能计算（income.manage）不等于能看全部流水和到账，
// 只有 income.view.own 的人只拿到自己的应得。
func (s *Server) calculatePeriod(ctx context.Context, in *calculateInput) (*body[calcResultView], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	by := principalOf(ctx).UserID
	opt := ledger.CalcOptions{By: &by, AcceptIncomplete: in.Body != nil && in.Body.ConfirmIncomplete}
	components, err := s.deps.Catalog.ListComponents(ctx)
	if err != nil {
		return nil, err
	}
	keys := listingKeysOf(components)
	if opt.AcceptIncomplete {
		// 确认照算一律比较：没带待确认内容的按"什么都没看到"比较（此刻有要确认的就是 409 confirm_stale）。
		seen := confirmationOf(in.Body.Confirm, keys)
		opt.Confirmed = &seen
	}
	res, err := s.deps.Ledger.CalculateWith(ctx, in.PeriodID, opt)
	var stale *ledger.ConfirmStaleError
	if errors.As(err, &stale) {
		he := toHTTPError(ctx, err)
		he.Confirm = toConfirmView(stale.Current, keys)
		if in.Body.Confirm == nil {
			he.Detail = "请求里没有带待确认的内容（confirm），没有计算"
		}
		return nil, he
	}
	if err != nil {
		return nil, err
	}
	members, err := s.deps.Catalog.ListMembers(ctx)
	if err != nil {
		return nil, err
	}
	names := make(map[int64]string, len(members))
	for _, m := range members {
		names[m.ID] = m.Name
	}
	dir, err := s.accountDirectory(ctx)
	if err != nil {
		return nil, err
	}
	sc := scopeOf(ctx, "income.view")
	v := calcResultView{Rows: res.Rows, ByMember: []memberEarnedView{}, UnfinishedDays: res.Unfinished,
		Incomplete: rowCoverageViews(res.Incomplete, dir.labels, false), Vanished: rowCoverageViews(res.Vanished, dir.labels, true),
		ItemListUnverified: []itemListCheckView{}}
	for _, c := range res.ItemListUnverified {
		v.ItemListUnverified = append(v.ItemListUnverified, itemListCheckView{AccountID: c.AccountID, AccountLabel: dir.labels[c.AccountID],
			Platform: c.Platform, CompleteAt: c.CompleteAt})
	}
	if sc.All {
		v.DistributableFen, v.CompanyFen = res.DistributableFen, res.CompanyFen
	}
	ids := make([]int64, 0, len(res.ByMember))
	for id := range res.ByMember {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	for _, id := range ids {
		if sc.Sees(id) {
			v.ByMember = append(v.ByMember, memberEarnedView{MemberID: id, MemberName: names[id], EarnedFen: res.ByMember[id]})
		}
	}
	return respond(v), nil
}

// periodEventView 是本期记录里的一条（PeriodEvent）：按 kind 带不同的字段，JSON 里只出现这一种 kind 的字段
// （见 MarshalJSON；结构上的 omitempty 只是让接口文档把它们标成可选）。
type periodEventView struct {
	ID           int64   `json:"id" doc:"操作记录（含有人点的「重新拉取这一期」）是审计记录的 id；定时拉取是拉取记录 id 的相反数，两者不会相撞"`
	At           int64   `json:"at"`
	Actor        *string `json:"actor" doc:"操作人的显示名（账号已删除时是他当时的用户名，见 actor_deleted）；定时拉取为 null（synced 的 actor 不为 null 就是有人点了「重新拉取这一期」）"`
	ActorDeleted bool    `json:"actor_deleted" doc:"操作人的账号已删除：界面显示「已删除的账号」（迁移 0027 之后删的才有）；定时拉取、系统操作为 false"`
	Kind         string  `json:"kind" enum:"created,bank_set,calculated,notes_updated,synced"`
	// bank_set
	AccountID    int64  `json:"account_id,omitempty"`
	AccountLabel string `json:"account_label,omitempty"`
	Platform     string `json:"platform,omitempty" enum:"pe,pc"`
	AmountFen    *int64 `json:"amount_fen,omitempty" nullable:"true" doc:"bank_set：录入的金额；null 是清除"`
	// calculated
	Rows             int   `json:"rows,omitempty"`
	DistributableFen int64 `json:"distributable_fen,omitempty"`
	CompanyFen       int64 `json:"company_fen,omitempty"`
	// synced
	Components  int                   `json:"components,omitempty" doc:"synced：拉取成功的「组件 × 平台」个数"`
	Failed      int                   `json:"failed,omitempty" doc:"synced：拉取失败的「组件 × 平台」个数"`
	Total       int                   `json:"total,omitempty" doc:"synced：要拉的「组件 × 平台」个数；0 是没有要拉的（停用的网易账号、设成跳过拉取的、已经从网易作品列表消失的都不拉）"`
	Skipped     int                   `json:"skipped,omitempty" doc:"synced：没拉的个数（total − components − failed）：网易账号不可用的（见 unavailable）、被中止或出错时剩下的"`
	Unavailable []syncUnavailableView `json:"unavailable,omitempty" doc:"synced：因为网易账号不可用而没拉的账号、原因和没拉的个数；没有时为空数组（定时拉取只拉会话正常的账号，那一条总是空数组）"`
	Errors      []string              `json:"errors,omitempty" doc:"synced：失败、没拉的原因（每个账号最多一条有代表性的）；没有时为空数组"`
	Aborted     bool                  `json:"aborted,omitempty" doc:"synced：服务退出、任务被取消，没拉完（已经拉了的算数）"`
	Error       string                `json:"error,omitempty" doc:"synced：整个任务没能做下去的原因（业务错误的说明；别的只说「服务器内部错误」）；没有时为空字符串"`
}

type eventBase struct {
	ID           int64   `json:"id"`
	At           int64   `json:"at"`
	Actor        *string `json:"actor"`
	ActorDeleted bool    `json:"actor_deleted"`
	Kind         string  `json:"kind"`
}

func (e periodEventView) MarshalJSON() ([]byte, error) {
	base := eventBase{ID: e.ID, At: e.At, Actor: e.Actor, ActorDeleted: e.ActorDeleted, Kind: e.Kind}
	var v any = base
	switch e.Kind {
	case "bank_set":
		v = struct {
			eventBase
			AccountID    int64  `json:"account_id"`
			AccountLabel string `json:"account_label"`
			Platform     string `json:"platform"`
			AmountFen    *int64 `json:"amount_fen"`
		}{base, e.AccountID, e.AccountLabel, e.Platform, e.AmountFen}
	case "calculated":
		v = struct {
			eventBase
			Rows             int   `json:"rows"`
			DistributableFen int64 `json:"distributable_fen"`
			CompanyFen       int64 `json:"company_fen"`
		}{base, e.Rows, e.DistributableFen, e.CompanyFen}
	case "synced":
		unavailable, errs := e.Unavailable, e.Errors
		if unavailable == nil {
			unavailable = []syncUnavailableView{}
		}
		if errs == nil {
			errs = []string{}
		}
		v = struct {
			eventBase
			Components  int                   `json:"components"`
			Failed      int                   `json:"failed"`
			Total       int                   `json:"total"`
			Skipped     int                   `json:"skipped"`
			Unavailable []syncUnavailableView `json:"unavailable"`
			Errors      []string              `json:"errors"`
			Aborted     bool                  `json:"aborted"`
			Error       string                `json:"error"`
		}{base, e.Components, e.Failed, e.Total, max(e.Total-e.Components-e.Failed, 0), unavailable, errs, e.Aborted, e.Error}
	}
	return marshalCompact(v)
}

// marshalCompact 与响应用同一种写法（不转义 <>&），去掉末尾的换行，给自定义的 MarshalJSON 用。
func marshalCompact(v any) ([]byte, error) {
	var buf bytes.Buffer
	if err := writeJSON(&buf, v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

func (s *Server) listPeriodEvents(ctx context.Context, in *periodIDInput) (*body[[]periodEventView], error) {
	p, err := s.deps.Ledger.GetPeriod(ctx, in.PeriodID)
	if err != nil {
		return nil, err
	}
	rows, err := s.periodAuditRows(ctx, p.ID, p.Label(), maxPeriodEvents)
	if err != nil {
		return nil, err
	}
	dir, err := s.accountDirectory(ctx)
	if err != nil {
		return nil, err
	}
	out := []periodEventView{}
	for _, r := range rows {
		if ev, ok := auditEvent(r, dir.labels); ok {
			out = append(out, ev)
		}
	}
	// 定时拉取的那一条是按日期推断的"拉到了这一期"：这一期的流水还有没拉全的，就不列它，免得让人以为齐了。
	complete, err := s.periodFlowComplete(ctx, p.ID)
	if err != nil {
		return nil, err
	}
	ev, ok, err := s.latestAutoSync(ctx, *p)
	if err != nil {
		return nil, err
	}
	if ok && complete {
		out = append(out, ev)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if out[i].At != out[j].At {
			return out[i].At > out[j].At
		}
		return out[i].ID > out[j].ID
	})
	if len(out) > maxPeriodEvents {
		out = out[:maxPeriodEvents]
	}
	return respond(out), nil
}

// auditEvent 把一行审计转成本期记录。详情对不上"账号 × 平台"（格式不认识）的录入和计算记录不列出来。"重新拉取这一期"一律列出：拉完的、有账号不可用
// 没拉的、出错的、服务退出时被中止的都列，带上要拉几个、没拉几个、哪个账号不可用、出错的原因（人点了"重新拉取"，
// 这里要看得到结果）；账号名取现在的，账号已删除时退回记录时的名字。
func auditEvent(r periodAuditRow, labels map[int64]string) (periodEventView, bool) {
	ev := periodEventView{ID: r.ID, At: r.At, Actor: auditActor(r), ActorDeleted: r.UserDeleted}
	var d struct {
		AccountID        *int64 `json:"account_id"`
		Platform         string `json:"platform"`
		AmountFen        *int64 `json:"amount_fen"`
		Rows             *int   `json:"rows"`
		DistributableFen int64  `json:"distributable_fen"`
		CompanyFen       int64  `json:"company_fen"`
		Total            int    `json:"total"`
		Succeeded        *int   `json:"succeeded"`
		Failed           int    `json:"failed"`
		Unavailable      []struct {
			AccountID int64  `json:"account_id"`
			Label     string `json:"label"`
			Reason    string `json:"reason"`
			Skipped   int    `json:"skipped"`
		} `json:"unavailable"`
		Errors  []string `json:"errors"`
		Aborted bool     `json:"aborted"`
		Error   string   `json:"error"`
	}
	if r.Detail != "" && json.Unmarshal([]byte(r.Detail), &d) != nil {
		return ev, false
	}
	switch r.Action {
	case actionPeriodCreated:
		ev.Kind = "created"
	case actionNotesSet:
		ev.Kind = "notes_updated"
	case actionBankSet:
		if d.AccountID == nil || d.Platform == "" {
			return ev, false
		}
		ev.Kind, ev.AccountID, ev.AccountLabel, ev.Platform, ev.AmountFen = "bank_set", *d.AccountID, labels[*d.AccountID], d.Platform, d.AmountFen
	case actionCalculated:
		if d.Rows == nil {
			return ev, false
		}
		ev.Kind, ev.Rows, ev.DistributableFen, ev.CompanyFen = "calculated", *d.Rows, d.DistributableFen, d.CompanyFen
	case actionSyncPeriod:
		if d.Succeeded == nil {
			return ev, false // 认不出来的格式
		}
		ev.Kind, ev.Components, ev.Failed, ev.Total = "synced", *d.Succeeded, d.Failed, d.Total
		ev.Errors, ev.Aborted, ev.Error = d.Errors, d.Aborted, d.Error
		for _, u := range d.Unavailable {
			label, ok := labels[u.AccountID]
			if !ok {
				label = u.Label
			}
			ev.Unavailable = append(ev.Unavailable, syncUnavailableView{AccountID: u.AccountID, AccountLabel: label, Reason: u.Reason,
				Skipped: u.Skipped})
		}
	default:
		return ev, false
	}
	return ev, true
}

// auditActor 是操作人的显示名：取账号现在的显示名；账号已删除时退回记录时的用户名；系统操作为 null。
func auditActor(r periodAuditRow) *string {
	switch {
	case r.DisplayName != "":
		return &r.DisplayName
	case r.Username == "" || (r.UserID == nil && r.Username == audit.SystemUsername):
		return nil
	}
	return &r.Username
}

// periodFlowComplete 报告结算期里已经过去的日子，要拉流水的"组件 × 平台"是不是都拉全了、也没有没裁决的流水争议。
func (s *Server) periodFlowComplete(ctx context.Context, periodID int64) (bool, error) {
	d, err := s.deps.Ledger.Detail(ctx, periodID)
	if err != nil {
		return false, err
	}
	for _, c := range d.Checks {
		if c.Coverage.Blocks() {
			return false, nil
		}
	}
	return true, nil
}

// syncRoundWindow：同一轮定时拉取里各账号的运行记录几乎同时开始（各账号并行），相差在这个秒数之内的算同一轮。
const syncRoundWindow = 60

// latestAutoSync 是最近一次拉到了这一期日期的定时拉取（同一轮各账号的记录合成一条）。
//
// 拉取记录没有存它拉的是哪段日期，只能按种类推断：平时（schedule）拉运行那天和前一天，每日回补（backfill）拉
// 运行那天往前"回补天数"那么长（按现在的设置）。所以运行那天 d 满足 start ≤ d ≤ end + 往前的天数，就算拉到了
// 这一期。手动拉取（manual）的范围推断不出来，不在这里列；其中"重新拉取这一期"有自己的审计（sync.period_synced），
// 由 auditEvent 列出。
// 拉取记录只按"组件 × 平台"计数，total、components、failed 也是按"组件 × 平台"数的，不是按组件去重；errors 是这一轮
// 各账号记录里的出错说明（去重）。定时拉取只拉会话正常的账号，unavailable 总是空的。
func (s *Server) latestAutoSync(ctx context.Context, p ledger.Period) (periodEventView, bool, error) {
	settings, err := s.deps.Flow.LoadSettings(ctx)
	if err != nil {
		return periodEventView{}, false, err
	}
	from := p.StartDay.Start().Unix()
	var round []flow.Run
	for _, k := range []struct {
		kind string
		back int
	}{{"schedule", 1}, {"backfill", settings.BackfillDays - 1}} {
		runs, err := s.deps.Flow.FinishedRuns(ctx, k.kind, from, p.EndDay.AddDays(k.back+1).Start().Unix(), 20)
		if err != nil {
			return periodEventView{}, false, err
		}
		if len(runs) > 0 && (len(round) == 0 || runs[0].StartedAt > round[0].StartedAt) {
			round = runs
		}
	}
	if len(round) == 0 {
		return periodEventView{}, false, nil
	}
	first := round[0]
	ev := periodEventView{ID: -first.ID, Kind: "synced"}
	seen := map[int64]bool{}
	for _, r := range round {
		if first.StartedAt-r.StartedAt > syncRoundWindow {
			break
		}
		if seen[r.AccountID] {
			continue // 同一个账号的上一轮
		}
		seen[r.AccountID] = true
		ev.At = max(ev.At, r.FinishedAt)
		ev.Components += r.Succeeded
		ev.Failed += r.Failed
		ev.Total += r.Total
		if r.Error != "" && !slices.Contains(ev.Errors, r.Error) {
			ev.Errors = append(ev.Errors, r.Error)
		}
	}
	return ev, true, nil
}
