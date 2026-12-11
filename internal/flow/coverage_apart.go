package flow

import (
	"context"

	"arris/internal/bjtime"
)

// CoverageApart 是一个"组件 × 平台"最近 RecentDays 天的覆盖情况，有没裁决的流水争议的日子另算：
// CoveredThrough、MissingDays 同 Coverage，只是争议日不算缺（CoveredThrough 跨过它接着往后数）；DisputedDays 是这段日子里
// 有没裁决的争议的天数（含今天）。
type CoverageApart struct {
	Coverage
	DisputedDays int
}

// RecentCoverageDisputesApart 同 RecentCoverage，只是有没裁决的流水争议的日子只算争议、不算缺失：争议日的取数时刻被清成了
// 0，按取数时刻判断会被当成没拉全，可它再拉一次上游还是给同一个值，只能裁决，不是"再拉就能补上"。争议裁决或自动了结之后，
// 那一天按它的取数时刻正常判断。给界面看拉取状态用；调度器挑要补的日子（firstGaps）照旧把争议日当成没拉全、接着去拉。
func (s *Store) RecentCoverageDisputesApart(ctx context.Context, ids []int64, today bjtime.Day) (map[int64]CoverageApart, error) {
	from := today.AddDays(-(RecentDays - 1))
	starts, err := ListingStarts(ctx, s.DB, ids, from)
	if err != nil {
		return nil, err
	}
	good, err := s.recentGoodDays(ctx, from, today)
	if err != nil {
		return nil, err
	}
	disputed, err := s.openDisputeDays(ctx, from, today)
	if err != nil {
		return nil, err
	}
	days := bjtime.Range(from, today)
	out := make(map[int64]CoverageApart, len(ids))
	for _, id := range ids {
		var c CoverageApart
		c.DisputedDays = len(disputed[id])
		st := starts[id]
		if st.NeverListed {
			out[id] = c
			continue
		}
		run := true
		for _, d := range days {
			ok := good[id][d] || st.exempt(d) || disputed[id][d]
			if run = run && ok; run {
				c.CoveredThrough = d
			}
			if !ok && d != today {
				c.MissingDays++
			}
		}
		out[id] = c
	}
	return out, nil
}

// recentGoodDays 是 [from, today] 里拉全了的日子（判断同 RecentCoverage：今天拉过就算，取数时刻为 0 的不算）。
func (s *Store) recentGoodDays(ctx context.Context, from, today bjtime.Day) (map[int64]map[bjtime.Day]bool, error) {
	rows, err := s.DB.QueryContext(ctx, recentCoverageQuery, string(from), string(today))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	good := make(map[int64]map[bjtime.Day]bool)
	for rows.Next() {
		var id, at int64
		var day string
		if err := rows.Scan(&id, &day, &at); err != nil {
			return nil, err
		}
		if d := bjtime.Day(day); (d == today && at != 0) || CompleteDay(d, at) {
			if good[id] == nil {
				good[id] = make(map[bjtime.Day]bool)
			}
			good[id][d] = true
		}
	}
	return good, rows.Err()
}

// openDisputeDays 是 [from, to] 里有没裁决的流水争议的日子，按 listing 分开。
func (s *Store) openDisputeDays(ctx context.Context, from, to bjtime.Day) (map[int64]map[bjtime.Day]bool, error) {
	rows, err := s.DB.QueryContext(ctx,
		`SELECT listing_id, day FROM flow_disputes WHERE resolution IS NULL AND day >= ? AND day <= ?`, string(from), string(to))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]map[bjtime.Day]bool)
	for rows.Next() {
		var id int64
		var day string
		if err := rows.Scan(&id, &day); err != nil {
			return nil, err
		}
		if out[id] == nil {
			out[id] = make(map[bjtime.Day]bool)
		}
		out[id][bjtime.Day(day)] = true
	}
	return out, rows.Err()
}
