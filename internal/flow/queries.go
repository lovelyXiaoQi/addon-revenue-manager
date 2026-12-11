package flow

import (
	"context"

	"arris/internal/bjtime"
	"arris/internal/db"
)

// 这个文件是给 HTTP 层的只读查询（总览的待处理事项、结算期的本期记录、导出流水），不改任何数据。

// SumListings 与 SumByListing 相同，只是只算 listingIDs 这些"组件 × 平台"：按主键（listing_id, day）取，
// 不扫整张流水表。没有任何流水行的不在结果里；listingIDs 为空时返回空。
func (s *Store) SumListings(ctx context.Context, listingIDs []int64, from, to bjtime.Day) (map[int64]Totals, error) {
	out := make(map[int64]Totals)
	if len(listingIDs) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(listingIDs)+2)
	for _, id := range listingIDs {
		args = append(args, id)
	}
	args = append(args, string(from), string(to))
	rows, err := s.DB.QueryContext(ctx,
		`SELECT listing_id, SUM(order_count), SUM(refund_count), SUM(gross_diamonds), SUM(refund_diamonds), SUM(net_diamonds)
		 FROM flow_daily WHERE listing_id IN (`+placeholders(len(listingIDs))+`) AND day >= ? AND day <= ?
		 GROUP BY listing_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id int64
		var t Totals
		if err := rows.Scan(&id, &t.OrderCount, &t.RefundCount, &t.GrossDiamonds, &t.RefundDiamonds, &t.NetDiamonds); err != nil {
			return nil, err
		}
		out[id] = t
	}
	return out, rows.Err()
}

// ListingDay 是一个"组件 × 平台"在一天里的流水（flow_daily 的一行）。
type ListingDay struct {
	ListingID int64
	Day       bjtime.Day
	Totals
}

// DailyRows 返回 listingIDs 这些"组件 × 平台"在 [from, to] 内逐天的流水，按日期、listing ID 排；只含有数字的日子：
// SaveRange 给拉过、没有订单的日子也写了一行 0，这样的行不列。listingIDs 为空时返回空。导出 CSV 用。
func (s *Store) DailyRows(ctx context.Context, listingIDs []int64, from, to bjtime.Day) ([]ListingDay, error) {
	if len(listingIDs) == 0 {
		return nil, nil
	}
	args := make([]any, 0, len(listingIDs)+2)
	args = append(args, string(from), string(to))
	for _, id := range listingIDs {
		args = append(args, id)
	}
	rows, err := s.DB.QueryContext(ctx,
		`SELECT listing_id, day, order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds
		 FROM flow_daily
		 WHERE day >= ? AND day <= ? AND listing_id IN (`+placeholders(len(listingIDs))+`)
		   AND (order_count != 0 OR refund_count != 0 OR gross_diamonds != 0 OR refund_diamonds != 0 OR net_diamonds != 0)
		 ORDER BY day, listing_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ListingDay
	for rows.Next() {
		var r ListingDay
		var day string
		if err := rows.Scan(&r.ListingID, &day, &r.OrderCount, &r.RefundCount, &r.GrossDiamonds, &r.RefundDiamonds, &r.NetDiamonds); err != nil {
			return nil, err
		}
		r.Day = bjtime.Day(day)
		out = append(out, r)
	}
	return out, rows.Err()
}

// FinishedRuns 返回 kind 这一种拉取里已经结束、开始时间在 [from, before)（Unix 秒）之内的记录，新的在前，
// 最多 limit 条（1–200，超出时按 50）。
func (s *Store) FinishedRuns(ctx context.Context, kind string, from, before int64, limit int) ([]Run, error) {
	if limit < 1 || limit > 200 {
		limit = 50
	}
	rows, err := s.DB.QueryContext(ctx, `SELECT `+runColumns+runFrom+`
		 WHERE r.kind = ? AND r.finished_at IS NOT NULL AND r.started_at >= ? AND r.started_at < ?
		 ORDER BY r.started_at DESC, r.id DESC LIMIT ?`, kind, from, before, limit)
	if err != nil {
		return nil, err
	}
	return scanRuns(rows)
}

// SoldListings 返回 ids 里库里有过订单（某一天 order_count 大于 0）的"组件 × 平台"。按主键读它们的行，给少数几个用
// （比如看上去从未上架的：有过订单的不按从未上架处理，见 NeverListedUnsoldSQL）。ids 为空时返回空。
func (s *Store) SoldListings(ctx context.Context, ids []int64) (map[int64]bool, error) {
	return SoldListingsIn(ctx, s.DB, ids)
}

// SoldListingsIn 同 Store.SoldListings，在 q（例如调用方的只读事务）里查。
func SoldListingsIn(ctx context.Context, q db.Querier, ids []int64) (map[int64]bool, error) {
	out := make(map[int64]bool)
	const chunk = 500 // 一次 IN 里的 listing 个数；SQLite 对参数个数有上限
	for start := 0; start < len(ids); start += chunk {
		part := ids[start:min(start+chunk, len(ids))]
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		rows, err := q.QueryContext(ctx, `SELECT DISTINCT listing_id FROM flow_daily
			WHERE listing_id IN (`+placeholders(len(part))+`) AND order_count > 0`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return nil, err
			}
			out[id] = true
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}
