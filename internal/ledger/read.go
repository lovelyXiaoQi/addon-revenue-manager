package ledger

import (
	"context"
	"database/sql"

	"arris/internal/db"
)

// Reader 是同一个只读事务里的读（见 Service.Read）：一次回答里要拼在一起的几样（结算期详情、成员应得的来源明细、打款按期
// 的分摊、打款列表和合计、结余）读自同一个时刻的库，中途有人改到账、计算、记打款，也不会出现应得、已付、未付对不上的一份。
// 只在 fn 里用，fn 返回以后不能再用。
type Reader struct {
	s *Service
	q db.Querier
}

// Read 在一个只读事务里调用 fn。fn 返回的错误原样返回；SQLite 求和越界换成 422 amount_overflow。
func (s *Service) Read(ctx context.Context, fn func(r *Reader) error) error {
	return mapSQLOverflow(db.ReadTx(ctx, s.DB, func(tx *sql.Tx) error {
		return fn(&Reader{s: s, q: tx})
	}))
}

// Querier 是这个只读事务：同一个回答里别的包的读（作品目录、可见的作品、拉取状态、网易账号、成员资料……）也放进来，
// 和账本的数字读自同一个时刻。
func (r *Reader) Querier() db.Querier { return r.q }

// Detail 同 Service.Detail。
func (r *Reader) Detail(ctx context.Context, periodID int64) (*Detail, error) {
	return r.s.detailIn(ctx, r.q, periodID)
}

// ShareItems 同 Service.ShareItems。
func (r *Reader) ShareItems(ctx context.Context, periodID, memberID int64) ([]ShareItem, error) {
	return shareItemsIn(ctx, r.q, periodID, memberID)
}

// Payouts 同 Service.Payouts。
func (r *Reader) Payouts(ctx context.Context, memberID int64) (map[int64][]PeriodPayout, error) {
	return payoutsIn(ctx, r.q, memberID)
}

// ListPayments 同 Service.ListPayments。
func (r *Reader) ListPayments(ctx context.Context, f PaymentFilter) ([]Payment, int, error) {
	return listPaymentsIn(ctx, r.q, f)
}

// SumPayments 同 Service.SumPayments。
func (r *Reader) SumPayments(ctx context.Context, f PaymentFilter) (PaymentSums, error) {
	return sumPaymentsIn(ctx, r.q, f)
}

// Balances 同 Service.Balances。
func (r *Reader) Balances(ctx context.Context, memberID int64) ([]Balance, error) {
	return r.s.balancesIn(ctx, r.q, memberID)
}
