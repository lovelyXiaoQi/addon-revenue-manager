package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/ledger"
)

// 接口组「结余」：每位成员的应得、已付（税前）、结余、上次打款，以及是否该打款了。口径都在 ledger.Balances
// （结余 = 应得 − 已付；设了打款周期的成员，从未打款或距上次打款 ≥ 周期 − 2 天就提醒）。
//
// 数据范围：balance.view.all 看在职成员，以及结余不为 0、或还在某个组件今天生效的比例里的已停用成员（停用的人不能从账上
// 消失，is_active 为 false）；只有 balance.view.own 的人只看绑定的那位（停用了也照样看得到）；
// 没绑定成员的是空列表。
const groupBalances = "结余"

func (s *Server) routesBalances(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/balances", Summary: "成员结余", Tags: []string{groupBalances},
		Description: "按成员 id 排：在职成员，以及结余不为 0 或还在某个组件今天生效的比例里的已停用成员（is_active 为 false）。" +
			"「上次打款」只看正数的打款（冲正不算）。只有 balance.view.own 时只有自己。",
	}, needScope("balance.view")), s.listBalances)
}

// balanceView 是一位成员的账目（web/src/types/members.ts 的 Balance）。
type balanceView struct {
	MemberID         int64  `json:"member_id"`
	Name             string `json:"name"`
	IsActive         bool   `json:"is_active"`
	EarnedFen        int64  `json:"earned_fen" doc:"各结算期已计算的应得合计"`
	PaidFen          int64  `json:"paid_fen" doc:"打款合计（税前）"`
	BalanceFen       int64  `json:"balance_fen" doc:"earned_fen − paid_fen"`
	LastPaymentDate  string `json:"last_payment_date" doc:"上次打款日；空字符串 = 从未打款"`
	DaysSincePayment int    `json:"days_since_payment" doc:"距上次打款的天数，只在 last_payment_date 非空时有意义"`
	NextDeadline     string `json:"next_deadline" doc:"上次打款日 + 周期；从未打款或不提醒时为空字符串"`
	PayoutCycleDays  *int64 `json:"payout_cycle_days" doc:"两次打款最多隔几天；null = 不提醒"`
	OverdueSoon      bool   `json:"overdue_soon" doc:"该提醒了：设了周期，并且从未打款或距上次打款 ≥ 周期 − 2 天"`
	InCurrentShares  bool   `json:"in_current_shares" doc:"还在某个组件今天生效的分成比例里（停用了也照样在分钱）"`
}

func toBalanceView(b ledger.Balance) balanceView {
	return balanceView{MemberID: b.MemberID, Name: b.Name, IsActive: b.IsActive, EarnedFen: b.EarnedFen, PaidFen: b.PaidFen,
		BalanceFen: b.BalanceFen, LastPaymentDate: string(b.LastPaymentDate), DaysSincePayment: b.DaysSincePayment,
		NextDeadline: string(b.NextDeadline), PayoutCycleDays: b.PayoutCycleDays, OverdueSoon: b.OverdueSoon,
		InCurrentShares: b.InCurrentShares}
}

func (s *Server) listBalances(ctx context.Context, _ *struct{}) (*body[[]balanceView], error) {
	out := []balanceView{}
	sc := scopeOf(ctx, "balance.view")
	var member int64 // 0 = 全部在职成员
	if !sc.All {
		if sc.MemberID == nil {
			return respond(out), nil
		}
		member = *sc.MemberID
	}
	balances, err := s.deps.Ledger.Balances(ctx, member)
	if err != nil {
		return nil, err
	}
	for _, b := range balances {
		out = append(out, toBalanceView(b))
	}
	return respond(out), nil
}
