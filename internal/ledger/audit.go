package ledger

import (
	"context"
	"database/sql"
	"errors"
	"sort"
	"strconv"

	"arris/internal/apperr"
	"arris/internal/db"
)

// AuditFunc 记一行审计日志。实现由 HTTP 层提供（internal/api 的 AuditHook），操作人、来源和时间由它决定，
// 本包不依赖 internal/audit。
//
// 由人发起的写操作（建结算期、录到账金额、计算分成、改备注、打款）在自己的事务里、写成功之后调用它恰好一次，
// q 就是这个事务：审计行和它记录的修改一起提交、一起回滚；它返回错误时整个操作失败，什么都不改。
//
// action 形如 income.calculated；target 是操作对象（结算期、成员名称）；detail 是能转成 JSON 的"改了什么"。
type AuditFunc func(ctx context.Context, q db.Querier, action, target string, detail any) error

// audit 调用审计回调；没设置回调时什么都不做。
func (s *Service) audit(ctx context.Context, q db.Querier, action, target string, detail any) error {
	if s.Audit == nil {
		return nil
	}
	return s.Audit(ctx, q, action, target, detail)
}

// periodTarget 是已有结算期的审计对象：结算期 ID。详情里另带 "2026-11" 这样的名字方便阅读。
func periodTarget(id int64) string { return strconv.FormatInt(id, 10) }

// periodLabelIn 在 q 里取结算期的名字（如 "2026-11"）；不存在时返回 404「结算期不存在」。
func periodLabelIn(ctx context.Context, q db.Querier, periodID int64) (string, error) {
	var p Period
	err := q.QueryRowContext(ctx, `SELECT year, month FROM periods WHERE id = ?`, periodID).Scan(&p.Year, &p.Month)
	if errors.Is(err, sql.ErrNoRows) {
		return "", apperr.NotFound("结算期")
	}
	if err != nil {
		return "", err
	}
	return p.Label(), nil
}

// membersDetail 把各成员的应得转成按成员 ID 排好的 [{member_id, earned_fen}, ...]。
func membersDetail(byMember map[int64]int64) []map[string]any {
	ids := make([]int64, 0, len(byMember))
	for id := range byMember {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(i, j int) bool { return ids[i] < ids[j] })
	out := make([]map[string]any, 0, len(ids))
	for _, id := range ids {
		out = append(out, map[string]any{"member_id": id, "earned_fen": byMember[id]})
	}
	return out
}

// paymentDetail 是打款审计的详情（记金额和日期）。
func paymentDetail(p *Payment) map[string]any {
	return map[string]any{
		"id": p.ID, "member_id": p.MemberID, "amount_fen": p.AmountFen, "post_tax_fen": p.PostTaxFen,
		"payment_date": string(p.PaymentDate),
	}
}
