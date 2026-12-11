package ledger

import (
	"context"
	"errors"
	"slices"

	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
)

// RowExtra 是结算期详情里一个"账号 × 平台"在 AccountRow 之外的东西（Detail.Extras，与 Accounts 一一对应）：到账的来源、和网易
// 结算单的对照、扣除，以及没设分成的组件有几个。
type RowExtra struct {
	AccountID int64
	Platform  string
	// BankSource 是到账从哪来（BankManual / BankStatement）；没录到账时为空。BankStatementID 是按结算单填的那一张（手动的为 0）。
	BankSource      string
	BankStatementID int64
	// Statement 是和网易这一期结算单的对照；StatementsRead：这个"账号 × 平台"读成功过结算单。
	Statement      StatementCheck
	StatementsRead bool
	// TaxFen、CostFen、ComponentCostFen、Deductions：算过的是计算时定格的（迁移 0020 之前算的是 0、空），没算过、录了到账的是按
	// 现在的扣除项预览的（Preview 为真；算不下去时都为 nil，原因在 Detail.DeductionsError），别的为 nil。
	TaxFen           *int64
	CostFen          *int64
	ComponentCostFen *int64
	Deductions       []FrozenAmount
	Preview          bool
	// UnregisteredComponents 是这一行里这一期有流水（或者定格了）、却没设分成比例的组件个数——它们不在结算期里一行一行列出，钱留在
	// 公账；UnregisteredIncomplete 是其中流水没拉全的个数（缺口照样拦计算）。
	UnregisteredComponents int
	UnregisteredIncomplete int
	// UnregisteredGapComponents 是这些流水没拉全的、没设分成的组件（按编号）：接口据此在缺口清单里把它们标成 unregistered。
	UnregisteredGapComponents []int64
}

// detailExtras 补上 Detail 的扣除项、到账来源、结算单对照、没设分成的组件、分成设置的变化（同一个只读事务 q）。
func (s *Service) detailExtras(ctx context.Context, q db.Querier, d *Detail, stored map[accountPlatform]storedAccountRow,
	listings []listingInfo, live map[int64]flow.Totals, shares map[int64]*catalog.ShareSet, frozen map[int64]frozenRecord,
	frozenShares map[int64][]catalog.ShareEntry, labels map[int64]string) error {
	pd, err := loadDeductions(ctx, q, d.Period.ID)
	if err != nil {
		return err
	}
	d.Deductions = pd
	if d.DeductionsChanged, err = deductionsChangedIn(ctx, q, d.Period.ID); err != nil {
		return err
	}
	if d.DeductionsFrozen, err = periodHasFrozenDeductions(ctx, q, d.Period.ID); err != nil {
		return err
	}
	frozenRows, err := loadFrozenRows(ctx, q, d.Period.ID)
	if err != nil {
		return err
	}
	checks, err := loadStatementChecks(ctx, q, d.Period.Label())
	if err != nil {
		return err
	}
	byKey := make(map[accountPlatform][]listingInfo)
	componentOf := make(map[int64]int64, len(listings))
	componentNames := make(map[int64]string)
	for _, l := range listings {
		key := accountPlatform{l.AccountID, l.Platform}
		byKey[key] = append(byKey[key], l)
		componentOf[l.ID] = l.ComponentID
		componentNames[l.ComponentID] = l.ComponentName
	}

	// 没算过、录了到账的行：按现在的扣除项预览（和计算一样，以全部要算的行为准摊）。
	preview := map[accountPlatform]SettledRow{}
	d.DeductionsApplied = make([]bool, len(pd.Items))
	d.DeductionsAmounts = make([]*int64, len(pd.Items))
	if len(pd.Items) > 0 {
		sums := map[int]int64{} // 各项全期的合计：预览的，或者（见下）定格的
		var keys []accountPlatform
		var rows []SettleRow
		for _, r := range d.Accounts {
			key := accountPlatform{r.AccountID, r.Platform}
			st := stored[key]
			if !st.Bank.Valid {
				continue
			}
			total, items := itemsOf(byKey[key], live, shares)
			if total.over {
				return errOverflow()
			}
			keys = append(keys, key)
			rows = append(rows, SettleRow{AccountID: key.AccountID, Platform: key.Platform, BankFen: st.Bank.Int64, TotalDiamonds: total.v,
				Items: items})
		}
		settled, err := Settle(rows, pd.Items, SettleOptions{ComponentOf: componentOf})
		var de *DeductionError
		switch {
		case errors.As(err, &de):
			d.DeductionsError = deductionAPIError(de, labels, componentNames)
			pos := de.Position
			d.DeductionsErrorIndex = &pos
			if lenient, err := Settle(rows, pd.Items, SettleOptions{ComponentOf: componentOf, Lenient: true}); err == nil {
				copy(d.DeductionsApplied, lenient.Applied)
			}
		case err != nil:
			return err
		default:
			for i, key := range keys {
				preview[key] = settled.Rows[i]
				for _, a := range settled.Rows[i].Amounts {
					sums[a.Position] += a.AmountFen
				}
			}
			copy(d.DeductionsApplied, settled.Applied)
		}
		// 有算过的行、扣除项在计算之后没改过：看定格的（算过的行和预览用的流水、比例可能已经不一样）。
		calculated := false
		for _, st := range stored {
			calculated = calculated || st.CalculatedAt.Valid
		}
		if calculated && !d.DeductionsChanged {
			frozenSums, err := frozenItemSums(ctx, q, d.Period.ID)
			if err != nil {
				return err
			}
			for i := range d.DeductionsApplied {
				_, d.DeductionsApplied[i] = frozenSums[i]
			}
			sums = frozenSums
		}
		// 全期金额：没落上的、按现在的扣除项算不下去的为 nil。
		if d.DeductionsError == nil {
			for i := range d.DeductionsAmounts {
				if d.DeductionsApplied[i] {
					v := sums[i]
					d.DeductionsAmounts[i] = &v
				}
			}
		}
	}

	// 没设分成的组件：这一行列出的"组件 × 平台"里没有比例的（算过的看定格的、没算的看结算日生效的）。
	unregistered := map[accountPlatform]map[int64]bool{}
	registered := map[accountPlatform]map[int64]bool{}
	for _, rec := range d.Records {
		key := accountPlatform{rec.AccountID, rec.Platform}
		if len(rec.Shares) == 0 {
			if unregistered[key] == nil {
				unregistered[key] = map[int64]bool{}
			}
			unregistered[key][rec.ComponentID] = true
		} else {
			if registered[key] == nil {
				registered[key] = map[int64]bool{}
			}
			registered[key][rec.ComponentID] = true
		}
	}

	for i, r := range d.Accounts {
		key := accountPlatform{r.AccountID, r.Platform}
		st := stored[key]
		x := RowExtra{AccountID: r.AccountID, Platform: r.Platform, StatementsRead: checks.Read(r.AccountID, r.Platform)}
		if st.Bank.Valid {
			x.BankSource = st.BankSource
			if x.BankSource == "" {
				x.BankSource = BankManual
			}
			x.BankStatementID = st.StatementID.Int64
		}
		x.Statement = checks.Check(d.Period.Label(), r.AccountID, r.Platform, r.BankAmountFen)
		switch {
		case r.Calculated():
			tax, cost, comp := st.Tax.Int64, st.Cost.Int64, st.ComponentCost.Int64
			x.TaxFen, x.CostFen, x.ComponentCostFen = &tax, &cost, &comp
			x.Deductions = frozenRows[key].Items
		case !r.Calculated() && st.Bank.Valid:
			if len(pd.Items) == 0 {
				zero := int64(0)
				x.TaxFen, x.CostFen, x.ComponentCostFen = &zero, &zero, &zero
			} else if sr, ok := preview[key]; ok {
				tax, cost, comp := sr.TaxFen, sr.CostFen, sr.ComponentCostFen
				x.TaxFen, x.CostFen, x.ComponentCostFen = &tax, &cost, &comp
				x.Deductions = previewAmounts(sr, pd.Items)
			}
			x.Preview = true
		}
		x.UnregisteredComponents = len(unregistered[key])
		if i < len(d.Checks) {
			gapsSeen := map[int64]bool{}
			for _, g := range d.Checks[i].Coverage.Gaps {
				if g.Blocking && !registered[key][g.ComponentID] && !gapsSeen[g.ComponentID] &&
					(unregistered[key][g.ComponentID] || shares[g.ComponentID] == nil) {
					gapsSeen[g.ComponentID] = true
				}
			}
			x.UnregisteredIncomplete = len(gapsSeen)
			for id := range gapsSeen {
				x.UnregisteredGapComponents = append(x.UnregisteredGapComponents, id)
			}
			slices.Sort(x.UnregisteredGapComponents)
			if r.Calculated() {
				d.Checks[i].SharesDrift = sharesDrift(byKey[key], frozen, frozenShares, shares)
			}
		}
		d.Extras = append(d.Extras, x)
	}
	return nil
}

// frozenItemSums 是这一期定格的各项扣除在全部行上的合计（按先后的位置；没有定格金额的项不在里面）。
func frozenItemSums(ctx context.Context, q db.Querier, periodID int64) (map[int]int64, error) {
	rows, err := q.QueryContext(ctx, `SELECT position, SUM(amount_fen) FROM period_deduction_amounts WHERE period_id = ? GROUP BY position`, periodID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int]int64{}
	for rows.Next() {
		var p int
		var sum int64
		if err := rows.Scan(&p, &sum); err != nil {
			return nil, err
		}
		out[p] = sum
	}
	return out, rows.Err()
}

// previewAmounts 把一行预览的扣除按扣除项合成各项（组件成本合在一起）。
func previewAmounts(sr SettledRow, items []Deduction) []FrozenAmount {
	sums := map[int]int64{}
	var order []int
	for _, a := range sr.Amounts {
		if _, ok := sums[a.Position]; !ok {
			order = append(order, a.Position)
		}
		sums[a.Position] += a.AmountFen
	}
	slices.Sort(order)
	out := []FrozenAmount{}
	for _, p := range order {
		out = append(out, FrozenAmount{Deduction: items[p], AmountFen: sums[p]})
	}
	return out
}

// sharesDrift 比较一个已经计算的"账号 × 平台"定格时的分成比例和现在按结算日生效的：只看定格了、净钻石大于 0 的"组件 × 平台"
// （没有流水的不参与分成，比例变了也不影响钱）。
func sharesDrift(listings []listingInfo, frozen map[int64]frozenRecord, frozenShares map[int64][]catalog.ShareEntry,
	shares map[int64]*catalog.ShareSet) *SharesDrift {
	changed := map[int64]bool{}
	for _, l := range listings {
		fr, ok := frozen[l.ID]
		if !ok || fr.Totals.NetDiamonds <= 0 {
			continue
		}
		then := map[int64]int{}
		for _, e := range frozenShares[l.ID] {
			then[e.MemberID] = e.RatioBps
		}
		now := map[int64]int{}
		if set := shares[l.ComponentID]; set != nil {
			for _, e := range set.Entries {
				now[e.MemberID] = e.RatioBps
			}
		}
		if len(then) != len(now) {
			changed[l.ComponentID] = true
			continue
		}
		for m, bps := range then {
			if now[m] != bps {
				changed[l.ComponentID] = true
				break
			}
		}
	}
	if len(changed) == 0 {
		return nil
	}
	out := &SharesDrift{}
	for id := range changed {
		out.ComponentIDs = append(out.ComponentIDs, id)
	}
	slices.Sort(out.ComponentIDs)
	out.Components = len(out.ComponentIDs)
	return out
}
