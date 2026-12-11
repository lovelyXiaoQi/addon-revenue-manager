package api

import (
	"context"
	"fmt"
	"net/http"

	"github.com/danielgtaylor/huma/v2"

	"arris/internal/bjtime"
	"arris/internal/ledger"
)

// 接口组「打款」：列表（按成员、年份、日期筛选，分页）、新建、删除。
// 金额、日期、备注的检查和"成员不存在"都在 ledger（bad_amount、bad_date、bad_notes、not_found），
// 审计（payments.created、payments.deleted）也由 ledger 在同一个事务里写。
//
// 数据范围：payments.view.all 看全部；只有 payments.view.own 的人只看绑定的那位成员的。他按别的成员筛选时，
// 回答和筛一个没有任何记录的成员完全一样（空列表、总数 0），试探不出别人有没有打款记录；没绑定成员的人什么都看不到。
const groupPayments = "打款"

func (s *Server) routesPayments(api huma.API) {
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodGet, Path: "/api/payments", Summary: "打款记录", Tags: []string{groupPayments},
		Description: "新的在前（按打款日期、id 倒序），带符合条件的总条数和金额合计（totals，不受分页影响）。" +
			"year 与 from/to 可以一起给，取它们的交集。列表、总条数和合计读自同一个时刻。合计越界时 422 amount_overflow。",
	}, needScope("payments.view")), s.listPayments)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodPost, Path: "/api/payments", Summary: "记一笔打款", Tags: []string{groupPayments},
		Description: "金额是整数分（税前），不能为 0（负数是冲正）；税后金额可不填；打款日期在 2000-01-01 到今天之后 7 天之间。" +
			"带 request_id 时同一个编号重复提交只记一次，回答第一次记下的那一笔；同一个编号内容不一样时 409 request_id_conflict；" +
			"这个编号记过的那一笔已经删除时 409 payment_deleted（不再记）。要先完成身份确认（403 reauth_required，什么都没记、编号没有用掉）。",
	}, need("payments.manage")), s.createPayment)
	huma.Register(api, s.op(huma.Operation{
		Method: http.MethodDelete, Path: "/api/payments/{payment_id}", Summary: "删除一笔打款", Tags: []string{groupPayments},
		Description: "审计日志里留下被删记录的内容。要先完成身份确认（403 reauth_required，什么都没删）。",
	}, need("payments.manage")), s.deletePayment)
}

// paymentView 是一笔打款（web/src/types/payments.ts 的 Payment）。
type paymentView struct {
	ID          int64  `json:"id"`
	MemberID    int64  `json:"member_id"`
	MemberName  string `json:"member_name"`
	AmountFen   int64  `json:"amount_fen" doc:"税前，结余按它算"`
	PostTaxFen  *int64 `json:"post_tax_fen" doc:"税后，可不填"`
	PaymentDate string `json:"payment_date"`
	Notes       string `json:"notes"`
	CreatedAt   int64  `json:"created_at"`
}

func toPaymentView(p ledger.Payment) paymentView {
	return paymentView{ID: p.ID, MemberID: p.MemberID, MemberName: p.MemberName, AmountFen: p.AmountFen,
		PostTaxFen: p.PostTaxFen, PaymentDate: string(p.PaymentDate), Notes: p.Notes, CreatedAt: p.CreatedAt}
}

// paymentPageView 是一页打款记录（web/src/api/endpoints/payments.ts 的 PaymentPage）。
type paymentPageView struct {
	Items  []paymentView     `json:"items"`
	Total  int               `json:"total" doc:"符合条件的总条数（不受分页影响）"`
	Totals paymentTotalsView `json:"totals" doc:"符合条件的全部打款的金额合计（不受分页影响）"`
}

// paymentTotalsView 是一组打款的合计。
type paymentTotalsView struct {
	Count          int   `json:"count" doc:"笔数"`
	AmountFen      int64 `json:"amount_fen" doc:"税前合计，整数分（冲正的负数照减）"`
	PostTaxFen     int64 `json:"post_tax_fen" doc:"填了税后金额的那些笔的税后合计，整数分"`
	PostTaxMissing int   `json:"post_tax_missing" doc:"没填税后金额的笔数（它们不在 post_tax_fen 里）；不为 0 时税后合计不完整"`
}

func toPaymentTotalsView(s ledger.PaymentSums) paymentTotalsView {
	return paymentTotalsView{Count: s.Count, AmountFen: s.AmountFen, PostTaxFen: s.PostTaxFen, PostTaxMissing: s.PostTaxMissing}
}

type paymentsQueryInput struct {
	MemberID int64  `query:"member_id" minimum:"1" doc:"只看这位成员的"`
	Year     int    `query:"year" minimum:"1" maximum:"2100" doc:"只看这一年（按打款日期）"`
	From     string `query:"from" format:"date" doc:"打款日期不早于这一天（北京日期 YYYY-MM-DD，含）"`
	To       string `query:"to" format:"date" doc:"打款日期不晚于这一天（含）"`
	Limit    int    `query:"limit" minimum:"1" maximum:"500" default:"50" doc:"每页条数，1–500，默认 50"`
	Offset   int    `query:"offset" minimum:"0" maximum:"1000000" doc:"跳过前多少条"`
}

// paymentRange 把 year、from、to 合成一段打款日期（空串表示不限）。
func paymentRange(in *paymentsQueryInput) (from, to bjtime.Day, err error) {
	if in.From != "" {
		if from, err = bjtime.Parse(in.From); err != nil {
			return "", "", errInvalidParam("query.from")
		}
	}
	if in.To != "" {
		if to, err = bjtime.Parse(in.To); err != nil {
			return "", "", errInvalidParam("query.to")
		}
	}
	if from != "" && to != "" && from > to {
		return "", "", errInvalidInput("开始日期不能晚于结束日期")
	}
	if in.Year != 0 {
		first, last := bjtime.Day(fmt.Sprintf("%04d-01-01", in.Year)), bjtime.Day(fmt.Sprintf("%04d-12-31", in.Year))
		if from == "" || from < first {
			from = first
		}
		if to == "" || to > last {
			to = last
		}
	}
	return from, to, nil
}

func (s *Server) listPayments(ctx context.Context, in *paymentsQueryInput) (*body[paymentPageView], error) {
	from, to, err := paymentRange(in)
	if err != nil {
		return nil, err
	}
	empty := paymentPageView{Items: []paymentView{}}
	filter := ledger.PaymentFilter{MemberID: in.MemberID, From: from, To: to, Limit: in.Limit, Offset: in.Offset}
	if sc := scopeOf(ctx, "payments.view"); !sc.All {
		if sc.MemberID == nil || (in.MemberID != 0 && in.MemberID != *sc.MemberID) {
			return respond(empty), nil
		}
		filter.MemberID = *sc.MemberID
	}
	var payments []ledger.Payment
	var total int
	var sums ledger.PaymentSums
	err = s.deps.Ledger.Read(ctx, func(r *ledger.Reader) error { // 列表、条数、合计读自同一个时刻
		var err error
		if payments, total, err = r.ListPayments(ctx, filter); err != nil {
			return err
		}
		sums, err = r.SumPayments(ctx, filter)
		return err
	})
	if err != nil {
		return nil, err
	}
	page := paymentPageView{Items: make([]paymentView, 0, len(payments)), Total: total, Totals: toPaymentTotalsView(sums)}
	for _, p := range payments {
		page.Items = append(page.Items, toPaymentView(p))
	}
	return respond(page), nil
}

type createPaymentInput struct {
	Body struct {
		MemberID    int64  `json:"member_id"`
		AmountFen   int64  `json:"amount_fen" doc:"税前金额，整数分；不能为 0，绝对值小于 10 亿元"`
		PostTaxFen  *int64 `json:"post_tax_fen,omitempty" nullable:"true" doc:"税后金额，整数分；不传或 null 是不填"`
		PaymentDate string `json:"payment_date" doc:"打款日期（北京日期 YYYY-MM-DD）"`
		Notes       string `json:"notes,omitempty" doc:"最多 500 个字符"`
		RequestID   string `json:"request_id,omitempty" doc:"调用方生成的请求编号（1–64 个字母、数字或 -_.:），防重复提交；不带的照常每次都记"`
	}
}

func (s *Server) createPayment(ctx context.Context, in *createPaymentInput) (*body[paymentView], error) {
	// 身份确认在任何写入之前：被要求确认时请求编号没有记下，前端确认后原样重发不会被当成重复。
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	by := principalOf(ctx).UserID
	// 日期格式由 ledger 检查（400 bad_date），这里不预先校验，免得错误代号变成 invalid_input。
	p, err := s.deps.Ledger.CreatePayment(ctx, ledger.PaymentInput{
		MemberID: in.Body.MemberID, AmountFen: in.Body.AmountFen, PostTaxFen: in.Body.PostTaxFen,
		PaymentDate: bjtime.Day(in.Body.PaymentDate), Notes: in.Body.Notes, RequestID: in.Body.RequestID,
	}, &by)
	if err != nil {
		return nil, err
	}
	return respond(toPaymentView(*p)), nil
}

type paymentIDInput struct {
	PaymentID int64 `path:"payment_id"`
}

func (s *Server) deletePayment(ctx context.Context, in *paymentIDInput) (*body[okBody], error) {
	if err := s.requireStepUp(ctx); err != nil {
		return nil, err
	}
	if _, err := s.deps.Ledger.DeletePayment(ctx, in.PaymentID); err != nil {
		return nil, err
	}
	return okResponse(), nil
}
