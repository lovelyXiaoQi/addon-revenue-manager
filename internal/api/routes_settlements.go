package api

import (
	"context"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/ledger"
)

// 接口组「年终结算」：按自然年汇总每位成员的应得（这一年各结算期的）、已付（这一年打款日期内的，税前）和结余。
// 口径在 ledger.YearEnd：全部列出在职成员，以及这一年里有过应得行或打款记录的已停用成员；
// 年份范围由它检查（400 bad_year）。
//
// 数据范围：balance.view.all 看全部；只有 balance.view.own 的人只有自己那一行；没绑定成员的是空的。
const groupSettlements = "年终结算"

func (s *Server) routesSettlements(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/settlements/{year}", Summary: "年终结算", Tags: []string{groupSettlements},
		Description: "成员按 id 排：在职成员，以及这一年有过应得行（哪怕是 0 分）或打款记录的已停用成员；total_surplus_fen 是列出的各行结余之和。" +
			"只有 balance.view.own 时只有自己（停用了、这一年又没有记录的没有这一行）。年份是 2000–2100，有更早的数据时放宽到有数据的最早一年，" +
			"否则 400 bad_year。合计越界时 422 amount_overflow。",
	}, needScope("balance.view")), s.getSettlement)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/years", Summary: "有数据的年份", Tags: []string{groupSettlements},
		Description: "有结算期或打款的年份（结算期按它的年份，打款按打款日期），新的在前，给年终结算、打款记录的年份选择用。" +
			"两种各按各的权限：结算期的年份要 income.view 或 balance.view，打款的年份要 payments.view 或 balance.view；" +
			"有 .all 时看全部，只有 .own 时只看与自己绑定的那位有关的（他有应得记录的结算期、给他的打款）；没绑定成员的那一种没有。",
	}, needScope("balance.view", "payments.view", "income.view")), s.listYears)
}

// yearScopeOf 是"有数据的年份"里一种数据给当前用户看的范围：bases 里任一有 .all 就看全部，否则任一有 .own 就只看
// 自己绑定的那位（没绑定成员时 Member 为 0，等于不看）。
func yearScopeOf(ctx context.Context, bases ...string) ledger.YearScope {
	var out ledger.YearScope
	for _, b := range bases {
		sc := scopeOf(ctx, b)
		if sc.All {
			return ledger.YearScope{All: true}
		}
		if sc.MemberID != nil {
			out.Member = *sc.MemberID
		}
	}
	return out
}

// yearsView 是有数据的年份。
type yearsView struct {
	Years []int `json:"years" doc:"新的在前；没有数据时为空数组"`
}

// listYears：结算期的年份按收益或账目的范围给（看得到结算期或应得的人），打款的年份按打款或账目的范围给（看得到打款
// 或已付的人）。只有收益权限的人不会因此知道哪几年有打款，只有打款权限的也不会知道哪几年有结算期。
func (s *Server) listYears(ctx context.Context, _ *struct{}) (*body[yearsView], error) {
	years, err := s.deps.Ledger.Years(ctx, yearScopeOf(ctx, "income.view", "balance.view"), yearScopeOf(ctx, "payments.view", "balance.view"))
	if err != nil {
		return nil, err
	}
	return respond(yearsView{Years: years}), nil
}

// yearRowView 是年终结算里的一行（web/src/types/payments.ts 的 YearRow）。
type yearRowView struct {
	MemberID   int64  `json:"member_id"`
	Name       string `json:"name"`
	IsActive   bool   `json:"is_active"`
	EarnedFen  int64  `json:"earned_fen" doc:"这一年各结算期的应得"`
	PaidFen    int64  `json:"paid_fen" doc:"这一自然年内的税前打款"`
	SurplusFen int64  `json:"surplus_fen" doc:"earned_fen − paid_fen"`
}

// settlementView 是一年的年终结算（year、members、total_surplus_fen）。
type settlementView struct {
	Year            int           `json:"year"`
	Members         []yearRowView `json:"members"`
	TotalSurplusFen int64         `json:"total_surplus_fen"`
}

type settlementInput struct {
	Year int `path:"year" doc:"自然年，2000–2100"`
}

func (s *Server) getSettlement(ctx context.Context, in *settlementInput) (*body[settlementView], error) {
	out := settlementView{Year: in.Year, Members: []yearRowView{}}
	sc := scopeOf(ctx, "balance.view")
	var member int64 // 0 = 全部
	if !sc.All {
		if sc.MemberID == nil {
			return respond(out), nil
		}
		member = *sc.MemberID
	}
	rows, err := s.deps.Ledger.YearEnd(ctx, in.Year, member)
	if err != nil {
		return nil, err
	}
	for _, r := range rows {
		out.Members = append(out.Members, yearRowView{MemberID: r.MemberID, Name: r.Name, IsActive: r.IsActive,
			EarnedFen: r.EarnedFen, PaidFen: r.PaidFen, SurplusFen: r.SurplusFen})
		var ok bool
		if out.TotalSurplusFen, ok = ledger.AddChecked(out.TotalSurplusFen, r.SurplusFen); !ok {
			return nil, ledger.ErrOverflow()
		}
	}
	return respond(out), nil
}
