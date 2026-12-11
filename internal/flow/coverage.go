package flow

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"slices"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
)

// 这个文件管"拉全了没有"：一个"组件 × 平台"从哪天起才要拉全（ListingStarts：从未上架的不用，看见上架的从上架下限起）、
// 哪些日子还没拉全（firstGaps）、调度器这一轮最远往前补到哪天（catchUpFrom），以及哪些账号今天已经整段回补过
// （backfilledToday、markBackfilled）。
//
// "拉全了"只看 flow_daily：拉过的每一天都写一行（没有订单也写全 0 的一行），fetched_at 是开始向网易取这批数的时刻
// （调度器写的；SaveRange 写的是写库的时刻）。一天 D 拉全了 = 有这一行，并且是在 D 结束以后开始取的（见 CompleteDay）。
// D 当天取的只是到那一刻为止的一部分——例如中午拉完这一次账号就掉线了，下午的订单就一直没拉到——不算拉全；
// 23:59:58 开始取、过了零点才写进库的也不算。fetched_at 为 0 是"取数时刻不明"：订单数比库里少、保留了旧值的日子
// （见 saveFetched），不算拉全。
//
// 这个口径从 2026-12（账目与流水修复第三轮）起；之前的版本记的是写库的时刻，比开始取数晚几秒到几分钟。旧行不改。

// CatchUpLimitDays 是调度器自动补缺口最远往前看多少天（含今天）。第一次拉取、账号掉线后恢复、作品从网易列表里消失
// 又回来、连续拉取失败后恢复时没拉到的日子，在这个范围里的由调度器自动补上；更早的要人点"重新拉取这一期"。
// 与拉取计划里回补天数的上限（120 天）相同：再往前的日子，平时的每日回补也从不去拉。
const CatchUpLimitDays = 120

// recentPeriodsDays：今天往前这么多天（含今天）一定盖住本期和上一期。今天是本期结算日、两期都是 31 天左右时最长，
// 例如 1 月 22 日的上一期从 11 月 22 日开始，是 61 天前。
const recentPeriodsDays = 62

// CompleteDay 报告 day 这一天的流水行（fetchedAt 是开始取这批数的时刻，Unix 秒）是不是拉全了：在这一天结束以后才开始
// 取的才算。
func CompleteDay(day bjtime.Day, fetchedAt int64) bool {
	if fetchedAt == 0 {
		return false // 取数时刻不明（待核对的争议日、取数时刻没记下的历史数据），先判掉，不和别的比
	}
	if _, err := bjtime.Parse(string(day)); err != nil {
		return false
	}
	return fetchedAt >= day.AddDays(1).Start().Unix()
}

// RecentDays 是拉取状态里"最近一段"的天数（含今天）：同 recentPeriodsDays，一定盖住本期和上一期，也是调度器自动补
// 缺口至少会看的范围——这段里的缺口调度器会自己补，一直补不上（账号不可用、网易一直出错）的才要人管。
const RecentDays = recentPeriodsDays

// Coverage 是一个"组件 × 平台"最近 RecentDays 天（含今天）实际拉全了的情况。
type Coverage struct {
	// CoveredThrough：从这段的第一天起连续拉全到的日子；今天拉过（哪怕只拉到那一刻）就算到今天。第一天就没拉全的为空。
	CoveredThrough bjtime.Day
	// MissingDays：这段里没拉全的天数，不含今天（今天还没过完，还没拉不算缺）。
	MissingDays int
}

// ───────────────────────── 从哪天起要拉全 ─────────────────────────

// NeverListedUnsoldSQL 是"按从未上架处理"拼进 SQL 的写法：catalog.NeverListedSQL，并且库里没有过它的订单。alias 是
// listings 表的别名（规则同 catalog.NeverListedSQL）。
//
// 库里有过订单的不算从未上架：万一网易在下架时清空了上架时间，卖过的作品不能因此停拉、不查缺口——退款还会变。
// 拉取的选择（Syncer.loadTargets）、清失败（clearUnlisted）、覆盖检查（ListingStarts、ledger）都用它；catalog 的判断本身
// 不看流水（界面上的"从未上架"徽标照旧）。
func NeverListedUnsoldSQL(alias string) string {
	return "(" + catalog.NeverListedSQL(alias) + " AND NOT EXISTS (SELECT 1 FROM flow_daily sold WHERE sold.listing_id = " +
		alias + ".id AND sold.order_count > 0))"
}

// ListingStart 说一个"组件 × 平台"的流水从哪天起才要拉全（见 ListingStarts）。
type ListingStart struct {
	// NeverListed：按从未上架处理（NeverListedUnsoldSQL：从未上架，库里也没有过它的订单）。不拉它的流水，它也不算缺；
	// 上架以后（或者库里有了它的订单）自然不再是。
	NeverListed bool
	// From：上架下限（listings.listed_from_day）。在它之前没有销售，那些天不拉、不算缺；空 = 不设下限（每天都要拉全）。
	From bjtime.Day
}

// salesBeforeQuery：这个 listing 在某天之前有没有过订单、退款（流水行里有任何不是 0 的数）。按主键（listing_id, day）取。
const salesBeforeQuery = `SELECT 1 FROM flow_daily WHERE listing_id = ? AND day < ?
	AND (order_count != 0 OR refund_count != 0 OR gross_diamonds != 0 OR refund_diamonds != 0 OR net_diamonds != 0) LIMIT 1`

// ListingStarts 返回 ids 里按从未上架处理的（NeverListedUnsoldSQL）、以及上架下限晚于 after 的"组件 × 平台"；别的不在
// 结果里（从 after 起每天都要拉全）。调度器挑拉哪段日子、拉取状态和结算期算缺了哪些天，都按它。
//
// 上架下限只信平台自己确认过的事实（listings.listed_from_day，见 catalog.Listing.ListedFrom）：平台最后一次在网易作品列表
// 里确认它还没上架的那一天，在亲眼看见它上架的那一次定格，之后不改。网易给的上架时间不参与——它会被后来的时间覆盖
// （下架再上架、平台侧的批量操作），拿它当下限会漏掉更早的销售。没有下限的（第一次见到就已经上架的、0007 之前就看见
// 上架了的）整段照常拉——上架之前的日子网易回零单，多几次请求而已。
//
// 另外，在那天之前库里有过订单或退款的，也不设下限（不该发生；万一发生，宁可多要求）。按"在那天之前有没有销售"判断要
// 读流水，只对下限晚于 after 的读（各读一次主键范围）：调用方给的 after 是它关心的最早一天，更早的不影响它。
// q 可以是调用方的事务。
func ListingStarts(ctx context.Context, q db.Querier, ids []int64, after bjtime.Day) (map[int64]ListingStart, error) {
	out := make(map[int64]ListingStart)
	type candidate struct {
		id  int64
		day bjtime.Day
	}
	var later []candidate
	const chunk = 500 // 一次 IN 里的 listing 个数；SQLite 对参数个数有上限
	for start := 0; start < len(ids); start += chunk {
		part := ids[start:min(start+chunk, len(ids))]
		args := make([]any, len(part))
		for i, id := range part {
			args[i] = id
		}
		rows, err := q.QueryContext(ctx, `SELECT l.id, COALESCE(l.listed_from_day, ''), `+
			NeverListedUnsoldSQL("l")+` FROM listings l WHERE l.id IN (`+placeholders(len(part))+`)`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id int64
			var from string
			var never bool
			if err := rows.Scan(&id, &from, &never); err != nil {
				rows.Close()
				return nil, err
			}
			if never {
				out[id] = ListingStart{NeverListed: true}
				continue
			}
			if from == "" {
				continue // 没有定格的下限
			}
			bound := bjtime.Day(from)
			if bound > after {
				later = append(later, candidate{id, bound})
			}
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	for _, c := range later {
		var one int
		switch err := q.QueryRowContext(ctx, salesBeforeQuery, c.id, string(c.day)).Scan(&one); {
		case errors.Is(err, sql.ErrNoRows):
			out[c.id] = ListingStart{From: c.day}
		case err != nil:
			return nil, err
		}
	}
	return out, nil
}

// exempt 报告 day 这一天是不是不用拉全：从未上架的每天都不用；上架下限之前的不用。
func (st ListingStart) exempt(day bjtime.Day) bool {
	return st.NeverListed || (st.From != "" && day < st.From)
}

// recentCoverageQuery 走 flow_daily(day) 上的索引（idx_flow_daily_day），只读这段日子的行。
const recentCoverageQuery = `SELECT listing_id, day, fetched_at FROM flow_daily WHERE day >= ? AND day <= ?`

// RecentCoverage 返回 ids 里每个 listing 最近 RecentDays 天（到 today 为止）的覆盖情况，每个 id 都有一项（一行流水
// 都没有的就是全缺）。按 day 上的索引一次取出这段日子的行，行数约为"listing 个数 × RecentDays"，不扫整张流水表。
//
// 不用拉全的日子（ListingStarts）不算缺：上架下限之前的日子算作拉全了（CoveredThrough 跨过它们接着往后数）；从未上架的
// 是零值（CoveredThrough 为空、MissingDays 为 0：不拉，也不缺）。
func (s *Store) RecentCoverage(ctx context.Context, ids []int64, today bjtime.Day) (map[int64]Coverage, error) {
	from := today.AddDays(-(RecentDays - 1))
	starts, err := ListingStarts(ctx, s.DB, ids, from)
	if err != nil {
		return nil, err
	}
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
		// 今天的行只要拉过就算（今天还没过完）；取数时刻为 0 的（待核对的争议日）不算，今天也一样。
		if d := bjtime.Day(day); (d == today && at != 0) || CompleteDay(d, at) {
			if good[id] == nil {
				good[id] = make(map[bjtime.Day]bool)
			}
			good[id][d] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	days := bjtime.Range(from, today)
	out := make(map[int64]Coverage, len(ids))
	for _, id := range ids {
		var c Coverage
		st := starts[id]
		if st.NeverListed {
			out[id] = c
			continue
		}
		run := true
		for _, d := range days {
			ok := good[id][d] || st.exempt(d)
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

// firstGaps 返回每个 listing 在 [from, to] 里第一天没拉全的日子；都拉全了的不在结果里。starts 是 ListingStarts 的结果：
// 不用拉全的日子（上架下限之前的）跳过——不然刚上架的作品会从 from 起算出一串缺口，调度器每轮都要往前补它们。
func (s *Store) firstGaps(ctx context.Context, listingIDs []int64, from, to bjtime.Day, starts map[int64]ListingStart) (map[int64]bjtime.Day, error) {
	out := make(map[int64]bjtime.Day)
	if len(listingIDs) == 0 || from > to {
		return out, nil
	}
	days := bjtime.Range(from, to)
	const chunk = 500 // 一次 IN 里的 listing 个数；SQLite 对参数个数有上限
	for start := 0; start < len(listingIDs); start += chunk {
		ids := listingIDs[start:min(start+chunk, len(listingIDs))]
		complete, err := completeDays(ctx, s.DB, ids, from, to)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			for _, d := range days {
				if !complete[id][d] && !starts[id].exempt(d) {
					out[id] = d
					break
				}
			}
		}
	}
	return out, nil
}

// completeDays 返回这些 listing 在 [from, to] 里拉全了的日子。按主键（listing_id, day）取，不扫整张表。
func completeDays(ctx context.Context, q db.Querier, ids []int64, from, to bjtime.Day) (map[int64]map[bjtime.Day]bool, error) {
	args := make([]any, 0, len(ids)+2)
	for _, id := range ids {
		args = append(args, id)
	}
	args = append(args, string(from), string(to))
	rows, err := q.QueryContext(ctx,
		`SELECT listing_id, day, fetched_at FROM flow_daily
		 WHERE listing_id IN (`+placeholders(len(ids))+`) AND day >= ? AND day <= ?`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]map[bjtime.Day]bool)
	for rows.Next() {
		var id, at int64
		var day string
		if err := rows.Scan(&id, &day, &at); err != nil {
			return nil, err
		}
		if !CompleteDay(bjtime.Day(day), at) {
			continue
		}
		if out[id] == nil {
			out[id] = make(map[bjtime.Day]bool)
		}
		out[id][bjtime.Day(day)] = true
	}
	return out, rows.Err()
}

// openPeriodsQuery 找出与 [?1, ?2]（自动补缺口的最远一天、今天）有交集、还没算完的结算期里最早的开始日（?3 是昨天）。
// 还没算完 =
//
//   - 一个"账号 × 平台"都还没算过（刚建、只录了到账）；或者
//   - 有录了到账、还没算的"账号 × 平台"；或者
//   - 有要拉流水的"组件 × 平台"（不跳过拉取、不按从未上架处理），它所在的"账号 × 平台"在这一期还没算，并且它在这一期
//     有流水，或者这一期已经过去的日子里有没拉全的（没录到账、没有流水、待核对的那种：不补拉就永远查不清）。
func openPeriodsQuery() string {
	return `
SELECT MIN(p.start_day) FROM periods p
WHERE p.end_day >= ?1 AND p.start_day <= ?2 AND (
    NOT EXISTS (SELECT 1 FROM period_accounts pa WHERE pa.period_id = p.id AND pa.calculated_at IS NOT NULL)
    OR EXISTS (SELECT 1 FROM period_accounts pa WHERE pa.period_id = p.id AND pa.calculated_at IS NULL)
    OR EXISTS (
        SELECT 1 FROM listings l JOIN components c ON c.id = l.component_id
        WHERE l.skip_sync = 0 AND NOT ` + NeverListedUnsoldSQL("l") + `
          AND NOT EXISTS (SELECT 1 FROM period_accounts pa
                          WHERE pa.period_id = p.id AND pa.account_id = c.account_id AND pa.platform = l.platform
                            AND pa.calculated_at IS NOT NULL)
          AND (EXISTS (SELECT 1 FROM flow_daily f
                       WHERE f.listing_id = l.id AND f.day >= p.start_day AND f.day <= p.end_day AND f.net_diamonds != 0)
               OR (SELECT COUNT(*) FROM flow_daily f
                   WHERE f.listing_id = l.id AND f.day >= p.start_day AND f.day <= min(p.end_day, ?3)
                     AND f.fetched_at >= CAST(strftime('%s', f.day, '+1 day') AS INTEGER) - 28800)
                  < CAST(julianday(min(p.end_day, ?3)) - julianday(p.start_day) AS INTEGER) + 1)))`
}

// catchUpFrom 返回这一轮自动补缺口最远补到哪一天：
//
//   - 至少盖住本期、上一期（recentPeriodsDays）和每日回补的窗口——结算期还没建也一样；
//   - 建了、还没算完的结算期（见 openPeriodsQuery）往前延到它的第一天；
//   - 最远不超过 CatchUpLimitDays。
func (s *Store) catchUpFrom(ctx context.Context, today, backfillFrom bjtime.Day) (bjtime.Day, error) {
	limit := today.AddDays(-(CatchUpLimitDays - 1))
	from := min(today.AddDays(-(recentPeriodsDays - 1)), backfillFrom)
	var open sql.NullString
	if err := s.DB.QueryRowContext(ctx, openPeriodsQuery(), string(limit), string(today), string(today.AddDays(-1))).Scan(&open); err != nil {
		return "", err
	}
	if open.Valid && bjtime.Day(open.String) < from {
		from = bjtime.Day(open.String)
	}
	return max(from, limit), nil
}

// ───────────────────────── 每日回补按账号记 ─────────────────────────

// backfilledKey 是"今天哪些账号已经整段回补过"：{"day": "2026-12-08", "accounts": [1, 3]}，只记当天。
// 按账号记：不可用、正忙而被跳过的账号不算回补过，它恢复、空出来以后当天还会补。
const backfilledKey = "sync.backfilled"

type backfilledValue struct {
	Day      bjtime.Day `json:"day"`
	Accounts []int64    `json:"accounts"`
}

func readBackfilled(ctx context.Context, q db.Querier) (backfilledValue, error) {
	var v backfilledValue
	raw, ok, err := getSettingIn(ctx, q, backfilledKey)
	if err != nil || !ok {
		return v, err
	}
	if json.Unmarshal([]byte(raw), &v) != nil {
		return backfilledValue{}, nil // 认不出来就当今天谁都还没回补：多补一次无妨
	}
	return v, nil
}

// backfilledToday 返回今天已经整段回补过的账号。
func (s *Store) backfilledToday(ctx context.Context, today bjtime.Day) (map[int64]bool, error) {
	v, err := readBackfilled(ctx, s.DB)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]bool)
	if v.Day == today {
		for _, id := range v.Accounts {
			out[id] = true
		}
	}
	return out, nil
}

// markBackfilled 记下这些账号今天已经整段回补过（与已记的合并；记的是前一天的就换成今天）。
func (s *Store) markBackfilled(ctx context.Context, today bjtime.Day, accounts []int64) error {
	if len(accounts) == 0 {
		return nil
	}
	return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		v, err := readBackfilled(ctx, tx)
		if err != nil {
			return err
		}
		if v.Day != today {
			v = backfilledValue{Day: today}
		}
		for _, id := range accounts {
			if !slices.Contains(v.Accounts, id) {
				v.Accounts = append(v.Accounts, id)
			}
		}
		slices.Sort(v.Accounts)
		raw, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return s.putSettingIn(ctx, tx, backfilledKey, string(raw), nil)
	})
}
