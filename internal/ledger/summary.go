package ledger

import (
	"context"
	"database/sql"
	"math/big"
	"sort"

	"arris/internal/bjtime"
	"arris/internal/db"
	"arris/internal/flow"
)

// 这个文件是给 HTTP 层的只读查询：结算期列表的进度与合计（Summaries）、成员应得的来源明细（ShareItems）、
// 打款按结算期的分摊（Payouts）。都不改任何数据，也不记审计。

// Summary 是结算期列表里的一期：进度、合计，以及按组件、按成员的数字，不带逐行的明细。
// 口径与 Detail 完全相同（已计算的"账号 × 平台"用计算时定格的数字，其余用当前的实时流水）。
type Summary struct {
	Period       Period
	Status       string
	Accounts     []AccountRow // 与 Detail.Accounts 相同
	BankTotalFen int64        // 与 Detail.BankTotalFen 相同
	CompanyFen   int64        // 与 Detail.CompanyFen 相同
	// Components 是 Detail.Records 按组件相加的流水，键是组件 ID；只含有数字的组件（全是 0 的不在里面）。
	Components map[int64]flow.Totals
	// Earned 是 Detail.MemberShares 的应得，键是成员 ID；只含这一期有应得记录的成员。
	Earned map[int64]int64
}

// Summaries 汇总全部结算期，新的在前（与 ListPeriods 相同）。
//
// 查询次数固定，与结算期、组件的个数无关；实时流水只读还没计算的"账号 × 平台"那部分（已计算的用定格的数字，
// Detail 也不看它们的实时流水），所以全部算完的旧结算期几乎不读流水表。
//
// 各次查询在同一个只读事务里（同 Detail）。
func (s *Service) Summaries(ctx context.Context) ([]Summary, error) {
	var out []Summary
	err := db.ReadTx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		out, err = s.summariesIn(ctx, tx)
		return err
	})
	return out, mapSQLOverflow(err)
}

func (s *Service) summariesIn(ctx context.Context, q db.Querier) ([]Summary, error) {
	periods, err := listPeriodsIn(ctx, q)
	if err != nil || len(periods) == 0 {
		return nil, err
	}
	listings, err := s.loadListings(ctx, q)
	if err != nil {
		return nil, err
	}
	stored, err := s.loadAllStoredAccountRows(ctx, q)
	if err != nil {
		return nil, err
	}
	frozen, err := s.loadAllFrozenTotals(ctx, q)
	if err != nil {
		return nil, err
	}
	live, err := s.loadUncalculatedLiveTotals(ctx, q)
	if err != nil {
		return nil, err
	}
	sets, err := s.loadShareSetIndex(ctx, q)
	if err != nil {
		return nil, err
	}
	labels, accountOrder, err := s.accountLabels(ctx, q)
	if err != nil {
		return nil, err
	}
	earned, err := s.loadEarnedByPeriod(ctx, q)
	if err != nil {
		return nil, err
	}
	orderPos := make(map[int64]int, len(accountOrder))
	for i, id := range accountOrder {
		orderPos[id] = i
	}
	today := bjtime.Of(s.Now())
	out := make([]Summary, 0, len(periods))
	for _, p := range periods {
		sum, err := summarize(p, listings, stored[p.ID], frozen[p.ID], live[p.ID], sets, labels, orderPos, earned[p.ID])
		if err != nil {
			return nil, err
		}
		if err := markUnverified(ctx, q, &sum, listings, today); err != nil {
			return nil, err
		}
		out = append(out, sum)
	}
	return out, nil
}

// markUnverified 给一期的汇总标出"待核对"的行（AccountRow.Unverified）并重算进度，口径同 Detail。只看可能是的行
// （没录到账、没算过、按现在的流水一钻都没有的，见 unverifiedCandidate），只读它们下面要检查的作品、按主键读这一期的
// 日子：录了到账、有流水、算过的行（绝大多数）不读流水，列表不会每次都把所有期的覆盖算一遍。
func markUnverified(ctx context.Context, q db.Querier, sum *Summary, listings []listingInfo, today bjtime.Day) error {
	candidates := make(map[accountPlatform]bool)
	for _, r := range sum.Accounts {
		if r.unverifiedCandidate() {
			candidates[accountPlatform{r.AccountID, r.Platform}] = true
		}
	}
	if len(candidates) == 0 {
		return nil
	}
	var picked []listingInfo // 候选行下面的全部"组件 × 平台"（争议、关联日不论查不查缺口都算）
	var ids []int64          // 其中要查缺口的
	for _, l := range listings {
		if candidates[accountPlatform{l.AccountID, l.Platform}] {
			picked = append(picked, l)
			if l.checked() {
				ids = append(ids, l.ID)
			}
		}
	}
	if len(picked) == 0 {
		return nil
	}
	open, err := loadOpenFacts(ctx, q, sum.Period.StartDay, sum.Period.EndDay)
	if err != nil {
		return err
	}
	covers, err := loadCovers(ctx, q, ids, sum.Period.StartDay, sum.Period.EndDay, today, open.disputes)
	if err != nil {
		return err
	}
	coverage := coverageByKey(picked, covers, open)
	changed := false
	for i := range sum.Accounts {
		r := &sum.Accounts[i]
		if c := coverage[accountPlatform{r.AccountID, r.Platform}]; c != nil && c.Blocks() && r.unverifiedCandidate() {
			r.Unverified, changed = true, true
		}
	}
	if changed {
		sum.Status, sum.BankTotalFen, sum.CompanyFen, err = statusOf(sum.Accounts)
	}
	return err
}

// summarize 按 Detail 的规则拼出一期的汇总（"待核对"的行另由 markUnverified 标）。改 Detail 的口径时这里要一起改
// （summary_test.go 逐期对照两者）。合计越界时回答 errOverflow。
func summarize(p Period, listings []listingInfo, stored map[accountPlatform]storedAccountRow, frozen, live map[int64]flow.Totals,
	sets shareSetIndex, labels map[int64]string, orderPos map[int64]int, earned map[int64]int64) (Summary, error) {
	sum := Summary{Period: p, Components: make(map[int64]flow.Totals), Earned: earned}
	if sum.Earned == nil {
		sum.Earned = make(map[int64]int64)
	}
	rowIndex := make(map[accountPlatform]*AccountRow)
	ensureRow := func(key accountPlatform) *AccountRow {
		if r, ok := rowIndex[key]; ok {
			return r
		}
		r := &AccountRow{AccountID: key.AccountID, AccountLabel: labels[key.AccountID], Platform: key.Platform}
		if st, ok := stored[key]; ok {
			r.BankAmountFen = nullablePtr(st.Bank)
			if st.CalculatedAt.Valid {
				r.CalculatedAt, r.calculated = st.CalculatedAt.Int64, true
				r.TotalDiamonds, r.RegisteredDiamonds = st.Total.Int64, st.Registered.Int64
				r.DistributableFen, r.CompanyFen = nullablePtr(st.Distributable), nullablePtr(st.Company)
			}
		}
		rowIndex[key] = r
		return r
	}
	for key := range stored {
		ensureRow(key)
	}
	overflow := false
	addComponent := func(componentID int64, t flow.Totals) {
		if t != (flow.Totals{}) {
			var ok bool
			if sum.Components[componentID], ok = addTotals(sum.Components[componentID], t); !ok {
				overflow = true
			}
		}
	}
	for _, l := range listings {
		key := accountPlatform{l.AccountID, l.Platform}
		if t, ok := frozen[l.ID]; ok {
			ensureRow(key)
			addComponent(l.ComponentID, t)
			continue
		}
		t := live[l.ID]
		if l.SkipSync && t == (flow.Totals{}) {
			continue // 与 Detail 相同：跳过拉取、这一期又没有流水的不算
		}
		row := ensureRow(key)
		if row.Calculated() {
			continue // 与 Detail 相同：已计算的账号里当时没被定格的行（当时没有流水）不再用实时数字
		}
		addComponent(l.ComponentID, t)
		var ok bool
		if row.TotalDiamonds, ok = addInt64(row.TotalDiamonds, t.NetDiamonds); !ok {
			overflow = true
		}
		if sets.registered(l.ComponentID, p.EndDay) && t.NetDiamonds > 0 {
			if row.RegisteredDiamonds, ok = addInt64(row.RegisteredDiamonds, t.NetDiamonds); !ok {
				overflow = true
			}
		}
	}
	if overflow {
		return Summary{}, errOverflow()
	}

	for _, r := range rowIndex {
		sum.Accounts = append(sum.Accounts, *r)
	}
	sort.Slice(sum.Accounts, func(i, j int) bool {
		a, b := sum.Accounts[i], sum.Accounts[j]
		if a.AccountID != b.AccountID {
			return orderPos[a.AccountID] < orderPos[b.AccountID]
		}
		return a.Platform > b.Platform // 手游（pe）排在端游（pc）前面
	})
	var err error
	sum.Status, sum.BankTotalFen, sum.CompanyFen, err = statusOf(sum.Accounts)
	return sum, err
}

// loadAllStoredAccountRows 是 loadStoredAccountRows 的全部结算期版，键是结算期 ID。
func (s *Service) loadAllStoredAccountRows(ctx context.Context, q db.Querier) (map[int64]map[accountPlatform]storedAccountRow, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT pa.period_id, pa.account_id, pa.platform, pa.bank_amount_fen, pa.total_diamonds, pa.registered_diamonds,
		        pa.distributable_fen, pa.company_fen, pa.calculated_at, `+storedExtraColumns+`
		 FROM period_accounts pa`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]map[accountPlatform]storedAccountRow)
	for rows.Next() {
		var periodID int64
		var key accountPlatform
		var r storedAccountRow
		if err := rows.Scan(&periodID, &key.AccountID, &key.Platform, &r.Bank, &r.Total, &r.Registered, &r.Distributable,
			&r.Company, &r.CalculatedAt, &r.BankSource, &r.StatementID, &r.Tax, &r.Cost, &r.ComponentCost,
			&r.DeductionsRevision); err != nil {
			return nil, err
		}
		if out[periodID] == nil {
			out[periodID] = make(map[accountPlatform]storedAccountRow)
		}
		out[periodID][key] = r
	}
	return out, rows.Err()
}

// loadAllFrozenTotals 取出全部结算期计算时定格的流水：结算期 ID → listing → 流水。
func (s *Service) loadAllFrozenTotals(ctx context.Context, q db.Querier) (map[int64]map[int64]flow.Totals, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT period_id, listing_id, order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds
		 FROM period_records`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]map[int64]flow.Totals)
	for rows.Next() {
		var periodID, listingID int64
		var t flow.Totals
		if err := rows.Scan(&periodID, &listingID, &t.OrderCount, &t.RefundCount, &t.GrossDiamonds, &t.RefundDiamonds,
			&t.NetDiamonds); err != nil {
			return nil, err
		}
		if out[periodID] == nil {
			out[periodID] = make(map[int64]flow.Totals)
		}
		out[periodID][listingID] = t
	}
	return out, rows.Err()
}

// loadUncalculatedLiveTotals 按结算期的日期汇总实时流水：结算期 ID → listing → 合计，只含所在"账号 × 平台"在那一期
// 还没计算的（其余 Detail 用不到实时数字）；设了跳过拉取的照算（库里已有的流水照常计入）。
//
// CROSS JOIN 让 SQLite 按写出来的顺序连接：先"结算期 × listing"，排除已计算的，再按主键（listing_id, day）
// 取这一期日期里的流水。换了顺序（拿流水表做外层）就是整张流水表和每个结算期逐一比较日期。
func (s *Service) loadUncalculatedLiveTotals(ctx context.Context, q db.Querier) (map[int64]map[int64]flow.Totals, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT p.id, l.id, SUM(f.order_count), SUM(f.refund_count), SUM(f.gross_diamonds), SUM(f.refund_diamonds),
		        SUM(f.net_diamonds)
		 FROM periods p
		 CROSS JOIN listings l
		 CROSS JOIN components c
		 CROSS JOIN flow_daily f
		 WHERE c.id = l.component_id
		   AND NOT EXISTS (
		       SELECT 1 FROM period_accounts pa
		       WHERE pa.period_id = p.id AND pa.account_id = c.account_id AND pa.platform = l.platform
		         AND pa.calculated_at IS NOT NULL)
		   AND f.listing_id = l.id AND f.day >= p.start_day AND f.day <= p.end_day
		 GROUP BY p.id, l.id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]map[int64]flow.Totals)
	for rows.Next() {
		var periodID, listingID int64
		var t flow.Totals
		if err := rows.Scan(&periodID, &listingID, &t.OrderCount, &t.RefundCount, &t.GrossDiamonds, &t.RefundDiamonds,
			&t.NetDiamonds); err != nil {
			return nil, err
		}
		if out[periodID] == nil {
			out[periodID] = make(map[int64]flow.Totals)
		}
		out[periodID][listingID] = t
	}
	return out, rows.Err()
}

// shareSetIndex 记着每个组件各套比例的生效日期（从早到晚）和那一套里有没有成员，用来判断某一天有没有生效的比例。
type shareSetIndex map[int64][]shareSetMark

type shareSetMark struct {
	from       bjtime.Day
	hasEntries bool
}

func (s *Service) loadShareSetIndex(ctx context.Context, q db.Querier) (shareSetIndex, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT s.component_id, s.effective_from,
		        EXISTS (SELECT 1 FROM share_entries e JOIN members m ON m.id = e.member_id WHERE e.set_id = s.id)
		 FROM share_sets s ORDER BY s.component_id, s.effective_from`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(shareSetIndex)
	for rows.Next() {
		var componentID int64
		var from string
		var m shareSetMark
		if err := rows.Scan(&componentID, &from, &m.hasEntries); err != nil {
			return nil, err
		}
		m.from = bjtime.Day(from)
		out[componentID] = append(out[componentID], m)
	}
	return out, rows.Err()
}

// registered 与 catalog.AllSharesOn 同一口径：取 day 当天或之前最近生效的那一套，它里面有成员才算有比例
// （不往前找更早的一套）。
func (idx shareSetIndex) registered(componentID int64, day bjtime.Day) bool {
	var latest *shareSetMark
	for i, m := range idx[componentID] {
		if m.from > day {
			break
		}
		latest = &idx[componentID][i]
	}
	return latest != nil && latest.hasEntries
}

// loadEarnedByPeriod 取出各结算期各成员的应得：结算期 ID → 成员 ID → 金额（与 memberShares 同一口径）。
func (s *Service) loadEarnedByPeriod(ctx context.Context, q db.Querier) (map[int64]map[int64]int64, error) {
	rows, err := q.QueryContext(ctx,
		`SELECT ps.period_id, ps.member_id, SUM(ps.earned_fen)
		 FROM period_shares ps JOIN members m ON m.id = ps.member_id
		 GROUP BY ps.period_id, ps.member_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]map[int64]int64)
	for rows.Next() {
		var periodID, memberID, fen int64
		if err := rows.Scan(&periodID, &memberID, &fen); err != nil {
			return nil, err
		}
		if out[periodID] == nil {
			out[periodID] = make(map[int64]int64)
		}
		out[periodID][memberID] = fen
	}
	return out, rows.Err()
}

// ShareItem 是一个成员在一个结算期的应得里，来自某个"组件 × 平台"的那一笔（period_shares 的一行）。
// 没有对应组件的一笔（库里只有"成员 × 平台"的历史数据）ComponentID、RatioBps 为 nil，组件名和作品 ID 为空。
type ShareItem struct {
	MemberID      int64
	MemberName    string
	ComponentID   *int64
	ComponentName string
	ItemID        string
	AccountID     *int64
	AccountLabel  string
	Platform      string
	RatioBps      *int
	EarnedFen     int64
}

// ShareItems 返回结算期里各成员应得的来源明细，按成员、账号（平台里的顺序）、平台（手机版在前）、组件排；
// memberID 非 0 时只返回这一位的。每位成员各笔之和等于 Detail.MemberShares 里他的应得。
func (s *Service) ShareItems(ctx context.Context, periodID, memberID int64) ([]ShareItem, error) {
	items, err := shareItemsIn(ctx, s.DB, periodID, memberID)
	return items, mapSQLOverflow(err)
}

func shareItemsIn(ctx context.Context, q db.Querier, periodID, memberID int64) ([]ShareItem, error) {
	query := `SELECT ps.member_id, m.name, ps.component_id, COALESCE(c.name, ''), COALESCE(c.item_id, ''),
	                 ps.account_id, COALESCE(a.label, ''), ps.platform, ps.ratio_bps, ps.earned_fen
	          FROM period_shares ps
	          JOIN members m ON m.id = ps.member_id
	          LEFT JOIN components c ON c.id = ps.component_id
	          LEFT JOIN netease_accounts a ON a.id = ps.account_id
	          WHERE ps.period_id = ?`
	args := []any{periodID}
	if memberID != 0 {
		query += ` AND ps.member_id = ?`
		args = append(args, memberID)
	}
	// 没有账号的旧数据排在最后；同一账号手机版（'pe' > 'pc'）在前。
	query += ` ORDER BY ps.member_id, a.id IS NULL, a.sort_order, a.id, ps.platform DESC, ps.component_id IS NULL,
	                    ps.component_id, ps.id`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []ShareItem
	for rows.Next() {
		var it ShareItem
		var component, account, ratio sql.NullInt64
		if err := rows.Scan(&it.MemberID, &it.MemberName, &component, &it.ComponentName, &it.ItemID,
			&account, &it.AccountLabel, &it.Platform, &ratio, &it.EarnedFen); err != nil {
			return nil, err
		}
		it.ComponentID, it.AccountID = nullablePtr(component), nullablePtr(account)
		if ratio.Valid {
			bps := int(ratio.Int64)
			it.RatioBps = &bps
		}
		out = append(out, it)
	}
	return out, rows.Err()
}

// PeriodPayout 是一个成员在一个结算期的应得，以及按"先打的款先抵最早的应得"分摊出的已付、未付。
type PeriodPayout struct {
	PeriodID  int64
	Year      int
	Month     int
	EarnedFen int64
	PaidFen   int64
	UnpaidFen int64 // EarnedFen − PaidFen
}

// Payouts 把每个成员的打款合计（税前）按结算期从早到晚依次抵扣各期的应得：先抵最早的一期，抵满了再抵下一期。
// 键是成员 ID，值按结算期从早到晚，只含他有应得记录的结算期；memberID 非 0 时只算这一位。
//
// 打款记录按成员记、不挂在某一期上，这只是一种分摊口径。各期已付之和 = 打款合计与应得合计中较小的那个，
// 多付的部分不记到任何一期上；打款合计不是正数（只有冲正的负数记录）时一律当作没付；应得为负的一期（例如补差在金额极小时留下的
// -1 分）算作已付等于它的应得、未付为 0，并拿去抵其它期（规则见 allocate）。全程整数分。
func (s *Service) Payouts(ctx context.Context, memberID int64) (map[int64][]PeriodPayout, error) {
	var out map[int64][]PeriodPayout
	err := s.Read(ctx, func(r *Reader) error { // 应得和打款读自同一个快照
		var err error
		out, err = r.Payouts(ctx, memberID)
		return err
	})
	return out, err
}

func payoutsIn(ctx context.Context, q db.Querier, memberID int64) (map[int64][]PeriodPayout, error) {
	query := `SELECT ps.member_id, p.id, p.year, p.month, SUM(ps.earned_fen)
	          FROM period_shares ps JOIN periods p ON p.id = ps.period_id`
	var args []any
	if memberID != 0 {
		query += ` WHERE ps.member_id = ?`
		args = append(args, memberID)
	}
	query += ` GROUP BY ps.member_id, p.id ORDER BY ps.member_id, p.year, p.month`
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	out := make(map[int64][]PeriodPayout)
	for rows.Next() {
		var member int64
		var pp PeriodPayout
		if err := rows.Scan(&member, &pp.PeriodID, &pp.Year, &pp.Month, &pp.EarnedFen); err != nil {
			rows.Close()
			return nil, err
		}
		out[member] = append(out[member], pp)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}

	paid := make(map[int64]int64)
	query = `SELECT member_id, SUM(amount_fen) FROM payments`
	if memberID != 0 {
		query += ` WHERE member_id = ?`
	}
	rows, err = q.QueryContext(ctx, query+` GROUP BY member_id`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var member, fen int64
		if err := rows.Scan(&member, &fen); err != nil {
			return nil, err
		}
		paid[member] = fen
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	for member, periods := range out {
		earned := make([]int64, len(periods))
		for i, pp := range periods {
			earned[i] = pp.EarnedFen
		}
		for i, fen := range allocate(earned, paid[member]) {
			periods[i].PaidFen = fen
			periods[i].UnpaidFen = periods[i].EarnedFen - fen
		}
	}
	return out, nil
}

// allocate 把打款合计 paid 依次抵扣到各期的应得 earned 上（从早到晚），返回每一期算作已付的金额：
//
//   - 应得为负的一期（例如补差在金额极小时留下的 -1 分）：它本身就是成员该退回的钱，这一期算作已付等于
//     它的应得、未付为 0；这笔钱和打款一样，拿去抵其它期的应得；
//   - 应得为正的一期：从早到晚，用"打款合计（不是正数时当作 0）+ 各负数期的绝对值"依次抵，抵满了再抵下一期；
//   - 应得为 0 的一期：已付 0。
//
// 于是各期已付之和 = 打款合计（不是正数时当作 0）与应得合计中较小的那个，没有一期的未付是负数，多付的部分不记到
// 任何一期上。可用来抵的钱（打款合计加各负数期）用大整数记：打款合计接近 int64 上限时再加上负数期也不会回绕。
func allocate(earned []int64, paid int64) []int64 {
	out := make([]int64, len(earned))
	left := big.NewInt(max(paid, 0))
	for _, e := range earned {
		if e < 0 {
			left.Sub(left, big.NewInt(e))
		}
	}
	for i, e := range earned {
		switch {
		case e < 0:
			out[i] = e
		case e > 0 && left.Sign() > 0:
			out[i] = e
			if left.IsInt64() && left.Int64() < e {
				out[i] = left.Int64()
			}
			left.Sub(left, big.NewInt(out[i]))
		}
	}
	return out
}
