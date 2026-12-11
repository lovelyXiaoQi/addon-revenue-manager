package flow

import (
	"context"

	"arris/internal/bjtime"
)

// RangeFetch 是一个"组件 × 平台"在一段日子里拉到了没有，给只看汇总数字的查询（QQ 群里的流水查询）分清"拉到了是 0"和
// "还没拉到"、说出数据截至什么时候。口径同结算期的覆盖检查（ledger 的 loadCovers）：
//
//   - 拉到了 = 有这一天的流水行，并且是在这一天结束以后开始取的（CompleteDay）；今天的行拉过就算（今天还没过完）；
//   - 按从未上架处理的（NeverListedUnsoldSQL）不用拉，上架那天之前的日子不用拉（ListingStarts）；
//   - 有没裁决的流水争议的日子只算争议，不算没拉到（再拉一次上游还是给同一个值，只能裁决）。
//
// 和 RecentCoverage 不同的一处：今天还没拉过的，今天算没拉到——问的就是今天的数。
type RangeFetch struct {
	NeverListed bool         // 按从未上架处理：不拉，Missing 为空
	Missing     []bjtime.Day // 要拉却没拉到的日子，从早到晚
	Disputed    []bjtime.Day // 有没裁决的流水争议的日子，从早到晚
	Rows        int          // 有流水行的天数（不论什么时候取的、拉全了没有）
	// TodayAt 是今天那一行开始取数的时刻（Unix 秒）；今天不在范围里、今天还没拉过、取数时刻不明时为 0。
	TodayAt int64
}

// FetchedRange 返回 ids 里每个"组件 × 平台"在 [from, min(to, today)] 里拉到了没有（见 RangeFetch），每个 id 都有一项。
// 按主键（listing_id, day）只读这些"组件 × 平台"这段日子的行，不扫整张流水表。只读，不改任何数据。
func (s *Store) FetchedRange(ctx context.Context, ids []int64, from, to, today bjtime.Day) (map[int64]RangeFetch, error) {
	out := make(map[int64]RangeFetch, len(ids))
	last := min(to, today)
	if len(ids) == 0 || from > last {
		for _, id := range ids {
			out[id] = RangeFetch{}
		}
		return out, nil
	}
	starts, err := ListingStarts(ctx, s.DB, ids, from)
	if err != nil {
		return nil, err
	}
	fetched := make(map[int64]map[bjtime.Day]int64)
	const chunk = 500 // 一次 IN 里的 listing 个数；SQLite 对参数个数有上限
	for begin := 0; begin < len(ids); begin += chunk {
		part := ids[begin:min(begin+chunk, len(ids))]
		args := make([]any, 0, len(part)+2)
		for _, id := range part {
			args = append(args, id)
		}
		args = append(args, string(from), string(last))
		rows, err := s.DB.QueryContext(ctx, `SELECT listing_id, day, fetched_at FROM flow_daily
			WHERE listing_id IN (`+placeholders(len(part))+`) AND day >= ? AND day <= ?`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, at int64
			var day string
			if err := rows.Scan(&id, &day, &at); err != nil {
				rows.Close()
				return nil, err
			}
			if fetched[id] == nil {
				fetched[id] = make(map[bjtime.Day]int64)
			}
			fetched[id][bjtime.Day(day)] = at
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	disputed, err := s.openDisputeDays(ctx, from, last)
	if err != nil {
		return nil, err
	}
	days := bjtime.Range(from, last)
	for _, id := range ids {
		st := starts[id]
		f := RangeFetch{NeverListed: st.NeverListed}
		for _, d := range days {
			at, ok := fetched[id][d]
			if ok {
				f.Rows++
				if d == today {
					f.TodayAt = at
				}
			}
			switch {
			case disputed[id][d]:
				f.Disputed = append(f.Disputed, d)
			case st.exempt(d):
			case ok && ((d == today && at != 0) || CompleteDay(d, at)):
			default:
				f.Missing = append(f.Missing, d)
			}
		}
		out[id] = f
	}
	return out, nil
}
