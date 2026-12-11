package ledger

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"slices"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"arris/internal/apperr"
	"arris/internal/catalog"
	"arris/internal/db"
)

// 这个文件是结算期的扣除项：税费和共有成本。负责人的说法是"先从到账里扣除税费，再扣除共有成本，再分别出每个人的个人税前费用"，
// 宣传这类成本是按单个组件做的，只由这个组件的成员承担。一期的计算顺序（Settle），每个"账号 × 平台"：
//
//  1. 到账 B；
//  2. 扣税费（stage = tax）：按比例的 B × 比例；固定金额、范围是这个"账号 × 平台"的整笔记在它上面；固定金额、范围是全部的按各
//     "账号 × 平台"的 B 占比摊（分到分、补差同 Distribute，合计正好等于那一项）。税后 A = B − 税费合计，不能为负；
//  3. 扣范围是全部或某个"账号 × 平台"的共有成本（stage = cost）：同上，只是基数、占比都用 A。A2 = A − 这部分，不能为负；
//  4. A2 当成原来的"到账"交给 Distribute：分到各"组件 × 平台"、没登记比例的那部分留在公账——公式一个字不改；
//  5. 扣范围是某个组件的共有成本：这个组件本期分到的 E（它各平台的"组件 × 平台"分到的之和）；固定金额就是那个数，按比例的是
//     E × 比例；累计不能超过 E。成本按这个组件各"组件 × 平台"分到的占比摊（每一项按还剩下的占比摊，摊到的不会超过它剩下的）；
//  6. 每个"组件 × 平台"分到的 − 摊到它头上的组件成本，再按成员比例分（取整、补差同 Distribute）。没有组件成本的"组件 × 平台"
//     用 Distribute 原来分出的那几笔，一分不动。
//
// 逐"账号 × 平台"：到账 = 税费 + 共有成本（三种范围）+ 各成员应得 + 公账留存（组件成本记在它的"组件 × 平台"所在的那一行）。
// 没有任何扣除项时 A2 = B、没有组件成本，结果和没有这个功能时一分不差。
//
// 计算分成时把这一期用的扣除项（period_deduction_snapshot）和每一项在每一行（组件成本细到"组件 × 平台"）扣了多少定格下来，之后
// 改扣除项不影响已算的结果，重新计算才用新的。新建结算期时照抄最近的上一期的按比例的项（税费、范围不是组件的共有成本；固定金额
// 是一次性的，不抄；指向已停用账号的不抄）。

// 扣除项的阶段。
const (
	StageTax  = "tax"  // 税费：从到账里先扣
	StageCost = "cost" // 共有成本：从税后里扣；范围可以是某个组件
)

// 扣除项的种类。
const (
	DeductionPercent = "percent" // 按比例：Value 是万分比（0–10000）
	DeductionFixed   = "fixed"   // 固定金额：Value 是分（大于 0、小于 maxFen）
)

// MaxDeductions 是一期最多几项扣除。
const MaxDeductions = 40

// maxDeductionName 是扣除项名称最多几个字。
const maxDeductionName = 30

// Deduction 是一项扣除。范围：AccountID、ComponentID 都是 0 时是全部"账号 × 平台"；AccountID 不是 0 时只扣这个账号的 Platform
// 平台；ComponentID 不是 0 时只扣这个组件（只有共有成本能这样设）。
type Deduction struct {
	Name        string
	Stage       string // StageTax / StageCost
	Kind        string // DeductionPercent / DeductionFixed
	Value       int64  // 按比例：万分比；固定金额：分
	AccountID   int64
	Platform    string
	ComponentID int64
}

// Global 报告范围是不是全部"账号 × 平台"。
func (d Deduction) Global() bool { return d.AccountID == 0 && d.ComponentID == 0 }

// OfComponent 报告范围是不是某个组件。
func (d Deduction) OfComponent() bool { return d.ComponentID != 0 }

func (d Deduction) appliesToRow(accountID int64, platform string) bool {
	return d.Global() || (d.AccountID == accountID && d.Platform == platform)
}

// PeriodDeductions 是一期的扣除项和它们的版本（改一次加一）。
type PeriodDeductions struct {
	Revision int64
	Items    []Deduction
}

// SettleRow 是参与计算的一个"账号 × 平台"：到账，和交给 Distribute 的全部钻石、条目。
type SettleRow struct {
	AccountID     int64
	Platform      string
	BankFen       int64
	TotalDiamonds int64
	Items         []Item
}

// SettleOptions 是 Settle 的选项。
type SettleOptions struct {
	// ComponentOf 是"组件 × 平台"（listing）属于哪个组件；有组件成本时要。
	ComponentOf map[int64]int64
	// Lenient：预估用。扣不下去时不报错：税费、共有成本扣到 0 为止，组件成本最多扣到它分到的金额（这个组件的成员应得是 0），
	// 被截的标在结果里。
	Lenient bool
}

// DeductionAmount 是一项扣除在一行上扣了多少：Position 是这一项在扣除项里的先后；ListingID 只有组件成本才有（摊到哪个
// "组件 × 平台"），别的为 0。
type DeductionAmount struct {
	Position  int
	ListingID int64
	AmountFen int64
}

// SettledRow 是一个"账号 × 平台"的结果。
type SettledRow struct {
	AccountID        int64
	Platform         string
	BankFen          int64
	TaxFen           int64 // 税费合计
	CostFen          int64 // 共有成本合计（范围是全部或这一行的）
	AfterTaxFen      int64 // A = B − 税费
	NetFen           int64 // A2 = A − 共有成本：交给 Distribute 的"到账"
	ComponentCostFen int64 // 记在这一行的"组件 × 平台"上的组件成本合计
	// Dist 是 A2 分出来的结果；Shares 已经扣过组件成本（各笔之和 = DistributableFen − ComponentCostFen）。
	Dist Distribution
	// Allotted、ComponentCosts：每个参与分成的"组件 × 平台"分到的（扣组件成本之前）和扣的组件成本。
	Allotted       map[int64]int64
	ComponentCosts map[int64]int64
	Amounts        []DeductionAmount // 这一行上各项扣了多少（扣它的才有，扣 0 也列）
	Capped         bool              // Lenient 时税费或共有成本被截过
}

// ComponentCost 是一个设了组件成本的组件：本期分到的、扣了多少；Capped 是 Lenient 时被截过（扣的就是分到的全部）。
type ComponentCost struct {
	ComponentID int64
	AllottedFen int64
	CostFen     int64
	Capped      bool
}

// Settlement 是 Settle 的结果：Rows 与输入一一对应。
type Settlement struct {
	Rows       []SettledRow
	Components []ComponentCost // 按组件成本第一次出现的先后（只含落到了行上的）
	// Applied 与扣除项一一对应：这一项有没有落到任何一行上（扣 0 也算落上了）。范围是某个"账号 × 平台"、而这一行不在要算的行里
	// （没录到账）的，范围是某个组件、而这个组件在要算的行里一个"组件 × 平台"都没有的，不扣、不报错，为 false。
	Applied []bool
}

// DeductionError 是扣除算不下去（Settle 的错误）：
//
//   - deduction_exceeds_bank：税费或共有成本扣完以后这个"账号 × 平台"是负数，Name 是让它变负的那一项；
//   - deduction_unallocatable：范围是全部的固定金额 Name 没有可以摊的（参与的到账、税后合计是 0）；
//   - component_cost_exceeds：组件 ComponentID 的成本超过了它本期分到的（AllottedFen），CostFen 是到 Name 为止要扣的合计；NoFlow：
//     这个组件在要算的行里有作品，但这一期一钻流水都没有（分到 0）。
//
// Position 是出错的那一项在扣除项里的先后（从 0 数起）。
type DeductionError struct {
	Code        string
	Name        string
	Stage       string
	Position    int
	AccountID   int64
	Platform    string
	ComponentID int64
	AllottedFen int64
	CostFen     int64
	NoFlow      bool
}

// ItemError 是指得出第几项的业务错误（扣除项从 0 数起）：接口层把 Index 放进错误体的 index，前端不用解析说明。
type ItemError struct {
	Err   *apperr.Error
	Index int
}

func (e *ItemError) Error() string  { return e.Err.Error() }
func (e *ItemError) Unwrap() error  { return e.Err }
func (e *ItemError) ItemIndex() int { return e.Index }

// itemError 是第 index 项（从 0 数起）的 400 错误。
func itemError(index int, code, message string) error {
	return &ItemError{Err: apperr.BadRequest(code, message), Index: index}
}

func (e *DeductionError) Error() string { return e.Code + "：" + e.Name }

// Settle 按文件开头的顺序算一期（rows 是要算的各"账号 × 平台"）。合计越界时回答 errOverflow。
func Settle(rows []SettleRow, items []Deduction, o SettleOptions) (*Settlement, error) {
	out := &Settlement{Rows: make([]SettledRow, len(rows)), Applied: make([]bool, len(items))}
	for i, r := range rows {
		out.Rows[i] = SettledRow{AccountID: r.AccountID, Platform: r.Platform, BankFen: r.BankFen,
			Allotted: map[int64]int64{}, ComponentCosts: map[int64]int64{}}
	}
	// 2、3：税费以到账为基数，共有成本（不是组件的）以税后为基数。
	for _, stage := range []string{StageTax, StageCost} {
		base := make([]int64, len(rows))
		for i, r := range out.Rows {
			if stage == StageTax {
				base[i] = max(r.BankFen, 0)
			} else {
				base[i] = max(r.BankFen-r.TaxFen, 0)
			}
		}
		for pos, d := range items {
			if d.Stage != stage || d.OfComponent() {
				continue
			}
			if err := applyRowDeduction(out, pos, d, base, o.Lenient); err != nil {
				return nil, err
			}
		}
	}
	// 4：A2 照原来的规则分。
	for i, r := range rows {
		s := &out.Rows[i]
		s.AfterTaxFen = s.BankFen - s.TaxFen
		s.NetFen = s.AfterTaxFen - s.CostFen
		dist, err := distribute(s.NetFen, r.TotalDiamonds, r.Items)
		if err != nil {
			return nil, err
		}
		s.Dist = dist
		for _, sh := range dist.Shares {
			s.Allotted[sh.ListingID] += sh.Fen
		}
	}
	// 5：组件成本。
	if err := applyComponentCosts(out, rows, items, o); err != nil {
		return nil, err
	}
	// 6：扣了组件成本的"组件 × 平台"，剩下的按成员比例重新分。
	for i := range out.Rows {
		s := &out.Rows[i]
		for listing, cost := range s.ComponentCosts {
			if cost == 0 {
				continue
			}
			s.ComponentCostFen += cost
			var idx []int
			var weights []int64
			for j, sh := range s.Dist.Shares {
				if sh.ListingID == listing {
					idx = append(idx, j)
					weights = append(weights, int64(sh.Bps))
				}
			}
			parts, ok := apportion(s.Allotted[listing]-cost, weights)
			if !ok {
				continue // 比例合计不是正数的不会出现（参与分成的都有比例 > 0）
			}
			for k, j := range idx {
				s.Dist.Shares[j].Fen = parts[k]
			}
		}
	}
	return out, nil
}

// applyRowDeduction 把一项税费或范围不是组件的共有成本扣到各行（base 是这一阶段的基数：到账或税后）。
func applyRowDeduction(out *Settlement, pos int, d Deduction, base []int64, lenient bool) error {
	amounts := make([]int64, len(base))
	applies := make([]bool, len(base))
	switch {
	case d.Kind == DeductionPercent:
		for i, r := range out.Rows {
			if d.appliesToRow(r.AccountID, r.Platform) {
				applies[i], amounts[i] = true, percentOf(base[i], d.Value)
			}
		}
	case !d.Global():
		for i, r := range out.Rows {
			if d.appliesToRow(r.AccountID, r.Platform) {
				applies[i], amounts[i] = true, d.Value
			}
		}
	case len(base) == 0:
		return nil // 一行要算的都没有：落不到任何行上
	default:
		shares, ok := apportion(d.Value, base)
		if !ok {
			if lenient {
				return nil
			}
			return &DeductionError{Code: "deduction_unallocatable", Name: d.Name, Stage: d.Stage, Position: pos}
		}
		for i := range base {
			applies[i], amounts[i] = true, shares[i]
		}
	}
	for i := range base {
		if !applies[i] {
			continue
		}
		out.Applied[pos] = true
		s := &out.Rows[i]
		left := s.BankFen - s.TaxFen - s.CostFen
		if amounts[i] > left {
			if !lenient {
				return &DeductionError{Code: "deduction_exceeds_bank", Name: d.Name, Stage: d.Stage, Position: pos, AccountID: s.AccountID,
					Platform: s.Platform}
			}
			amounts[i], s.Capped = max(left, 0), true
		}
		if d.Stage == StageTax {
			s.TaxFen += amounts[i]
		} else {
			s.CostFen += amounts[i]
		}
		s.Amounts = append(s.Amounts, DeductionAmount{Position: pos, AmountFen: amounts[i]})
	}
	return nil
}

// applyComponentCosts 扣范围是某个组件的共有成本（第 5 步）。
func applyComponentCosts(out *Settlement, rows []SettleRow, items []Deduction, o SettleOptions) error {
	type spot struct{ row, listing int64 }
	// 在要算的行里有"组件 × 平台"（登记了比例的条目，不管分没分到钱）的组件。一个都没有的组件成本不扣、不报错（Applied 为假）。
	present := map[int64]bool{}
	flowing := map[int64]bool{} // 这一期有流水（钻石大于 0）的
	for _, r := range rows {
		for _, it := range r.Items {
			present[o.ComponentOf[it.ListingID]] = true
			flowing[o.ComponentOf[it.ListingID]] = flowing[o.ComponentOf[it.ListingID]] || it.Diamonds > 0
		}
	}
	byComponent := map[int64]*ComponentCost{}
	for pos, d := range items {
		if !d.OfComponent() || !present[d.ComponentID] {
			continue
		}
		out.Applied[pos] = true
		c := byComponent[d.ComponentID]
		// 这个组件的各"组件 × 平台"：按行、按 listing 的先后，带着还剩下的。
		var spots []spot
		var left []int64
		var allotted int64
		for i, r := range out.Rows {
			listings := make([]int64, 0)
			for l := range r.Allotted {
				if o.ComponentOf[l] == d.ComponentID {
					listings = append(listings, l)
				}
			}
			slices.Sort(listings)
			for _, l := range listings {
				spots = append(spots, spot{int64(i), l})
				left = append(left, r.Allotted[l]-r.ComponentCosts[l])
				allotted += r.Allotted[l]
			}
		}
		if c == nil {
			c = &ComponentCost{ComponentID: d.ComponentID, AllottedFen: allotted}
			byComponent[d.ComponentID] = c
			out.Components = append(out.Components, ComponentCost{}) // 占位，最后按 byComponent 填
		}
		amount := d.Value
		if d.Kind == DeductionPercent {
			amount = percentOf(allotted, d.Value)
		}
		if remaining := allotted - c.CostFen; amount > remaining {
			if !o.Lenient {
				return &DeductionError{Code: "component_cost_exceeds", Name: d.Name, Stage: d.Stage, Position: pos, ComponentID: d.ComponentID,
					AllottedFen: allotted, CostFen: c.CostFen + amount, NoFlow: !flowing[d.ComponentID]}
			}
			amount, c.Capped = max(remaining, 0), true
		}
		c.CostFen += amount
		parts := make([]int64, len(spots))
		if amount > 0 {
			var ok bool
			if parts, ok = apportion(amount, left); !ok {
				return &DeductionError{Code: "component_cost_exceeds", Name: d.Name, Stage: d.Stage, Position: pos, ComponentID: d.ComponentID,
					AllottedFen: allotted, CostFen: c.CostFen, NoFlow: !flowing[d.ComponentID]}
			}
		}
		for k, sp := range spots {
			r := &out.Rows[sp.row]
			r.ComponentCosts[sp.listing] += parts[k]
			r.Amounts = append(r.Amounts, DeductionAmount{Position: pos, ListingID: sp.listing, AmountFen: parts[k]})
		}
	}
	// 按组件成本第一次出现的先后填好。
	out.Components = out.Components[:0]
	seen := map[int64]bool{}
	for _, d := range items {
		if d.OfComponent() && present[d.ComponentID] && !seen[d.ComponentID] {
			seen[d.ComponentID] = true
			out.Components = append(out.Components, *byComponent[d.ComponentID])
		}
	}
	return nil
}

// percentOf 是 base × 万分比 bps，四舍五入到分。
func percentOf(base, bps int64) int64 {
	return roundHalfUp(new(big.Rat).SetFrac(new(big.Int).Mul(big.NewInt(max(base, 0)), big.NewInt(bps)), big.NewInt(10000)))
}

// apportion 把 amount 按 weights 的占比分开，各份先四舍五入，再照 Distribute 的补差规矩一分一分补回去：多了只从向上舍入的里扣、
// 偏得多的先扣；少了只给向下舍入的补；并列保持原顺序。各份之和恒等于 amount；amount 不超过权重合计时每一份都不超过它的权重。
// 权重合计不是正数时 ok 为假。
func apportion(amount int64, weights []int64) ([]int64, bool) {
	total := new(big.Int)
	for _, w := range weights {
		total.Add(total, big.NewInt(max(w, 0)))
	}
	if total.Sign() <= 0 {
		return nil, false
	}
	out := make([]int64, len(weights))
	gaps := make([]*big.Rat, len(weights))
	var sum int64
	for i, w := range weights {
		raw := new(big.Rat).SetFrac(new(big.Int).Mul(big.NewInt(amount), big.NewInt(max(w, 0))), total)
		out[i] = roundHalfUp(raw)
		gaps[i] = new(big.Rat).Sub(new(big.Rat).SetInt64(out[i]), raw)
		sum += out[i]
	}
	if diff := amount - sum; diff != 0 {
		var candidates []int
		for i, g := range gaps {
			if s := g.Sign(); (diff < 0 && s > 0) || (diff > 0 && s < 0) {
				candidates = append(candidates, i)
			}
		}
		sort.SliceStable(candidates, func(a, b int) bool {
			c := gaps[candidates[a]].Cmp(gaps[candidates[b]])
			if diff < 0 {
				return c > 0
			}
			return c < 0
		})
		step := int64(1)
		if diff < 0 {
			step = -1
		}
		for _, i := range candidates {
			if diff == 0 {
				break
			}
			out[i] += step
			diff -= step
		}
	}
	return out, true
}

// deductionAPIError 把 DeductionError 换成给接口的错误（409），说明里写明哪一项、哪个账号或组件。labels 是账号名，components 是组件名。
func deductionAPIError(e *DeductionError, labels, components map[int64]string) *apperr.Error {
	switch e.Code {
	case "deduction_unallocatable":
		return apperr.New(http.StatusConflict, e.Code, fmt.Sprintf("扣除项「%s」是范围为全部的固定金额，没有可以摊的到账", e.Name))
	case "component_cost_exceeds":
		if e.NoFlow {
			return apperr.New(http.StatusConflict, e.Code, fmt.Sprintf("组件「%s」本期没有流水，分不到钱，扣不了「%s」的 %s 元",
				components[e.ComponentID], e.Name, yuan(e.CostFen)))
		}
		return apperr.New(http.StatusConflict, e.Code, fmt.Sprintf("组件「%s」本期分到 %s 元，共有成本要扣 %s 元（到「%s」为止），超过了分到的",
			components[e.ComponentID], yuan(e.AllottedFen), yuan(e.CostFen), e.Name))
	}
	return apperr.New(http.StatusConflict, e.Code, fmt.Sprintf("扣除项「%s」扣完以后 %s %s是负数", e.Name, labels[e.AccountID],
		platformName(e.Platform)))
}

// yuan 是分写成元（两位小数）。
func yuan(fen int64) string {
	sign := ""
	if fen < 0 {
		sign, fen = "-", -fen
	}
	return fmt.Sprintf("%s%d.%02d", sign, fen/100, fen%100)
}

// ───── 存取 ─────

const deductionColumns = `name, stage, kind, value, COALESCE(account_id, 0), COALESCE(platform, ''), COALESCE(component_id, 0)`

func scanDeductions(rows *sql.Rows) ([]Deduction, error) {
	defer rows.Close()
	out := []Deduction{}
	for rows.Next() {
		var d Deduction
		if err := rows.Scan(&d.Name, &d.Stage, &d.Kind, &d.Value, &d.AccountID, &d.Platform, &d.ComponentID); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// loadDeductions 读一期的扣除项（按先后）和版本。结算期不存在时 404。
func loadDeductions(ctx context.Context, q db.Querier, periodID int64) (PeriodDeductions, error) {
	var out PeriodDeductions
	if err := q.QueryRowContext(ctx, `SELECT deductions_revision FROM periods WHERE id = ?`, periodID).Scan(&out.Revision); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return out, apperr.NotFound("结算期")
		}
		return out, err
	}
	rows, err := q.QueryContext(ctx, `SELECT `+deductionColumns+` FROM period_deductions WHERE period_id = ? ORDER BY position`, periodID)
	if err != nil {
		return out, err
	}
	out.Items, err = scanDeductions(rows)
	return out, err
}

// loadSnapshot 读一期最近一次计算时用的扣除项（按先后）。
func loadSnapshot(ctx context.Context, q db.Querier, periodID int64) ([]Deduction, error) {
	rows, err := q.QueryContext(ctx, `SELECT `+deductionColumns+` FROM period_deduction_snapshot WHERE period_id = ? ORDER BY position`, periodID)
	if err != nil {
		return nil, err
	}
	return scanDeductions(rows)
}

// Deductions 读一期的扣除项。结算期不存在时 404。
func (s *Service) Deductions(ctx context.Context, periodID int64) (PeriodDeductions, error) {
	return loadDeductions(ctx, s.DB, periodID)
}

// DeductionsFor 是年月 year-month 那一期的扣除项；这一期还没建时是它建出来会照抄的那一份（最近的上一期里 copyable 的：按比例的
// 税费、范围不是组件的共有成本，不指向已停用账号）。exists 报告这一期建了没有，from 是那一份来自哪一期（都没有时为空、Items 为空）。q 可以是调用方的只读事务。
func DeductionsFor(ctx context.Context, q db.Querier, year, month int) (items []Deduction, from string, exists bool, err error) {
	var id int64
	var y, m int
	err = q.QueryRowContext(ctx, `SELECT id, year, month FROM periods WHERE year * 12 + month <= ? ORDER BY year DESC, month DESC LIMIT 1`,
		year*12+month).Scan(&id, &y, &m)
	if errors.Is(err, sql.ErrNoRows) {
		return []Deduction{}, "", false, nil
	}
	if err != nil {
		return nil, "", false, err
	}
	pd, err := loadDeductions(ctx, q, id)
	if err != nil {
		return nil, "", false, err
	}
	exists = y == year && m == month
	if !exists {
		inactive, err := inactiveAccounts(ctx, q)
		if err != nil {
			return nil, "", false, err
		}
		items = []Deduction{}
		for _, d := range pd.Items {
			if copyable(d, inactive) {
				items = append(items, d)
			}
		}
		return items, Period{Year: y, Month: m}.Label(), false, nil
	}
	return pd.Items, Period{Year: y, Month: m}.Label(), true, nil
}

func nullableScope(d Deduction) (account sql.NullInt64, platform sql.NullString, component sql.NullInt64) {
	if d.AccountID != 0 {
		account = sql.NullInt64{Int64: d.AccountID, Valid: true}
		platform = sql.NullString{String: d.Platform, Valid: true}
	}
	if d.ComponentID != 0 {
		component = sql.NullInt64{Int64: d.ComponentID, Valid: true}
	}
	return
}

// writeDeductions 把一期的扣除项（table 是 period_deductions 或 period_deduction_snapshot）换成 items（整表替换）。
func writeDeductions(ctx context.Context, tx *sql.Tx, table string, periodID int64, items []Deduction) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM `+table+` WHERE period_id = ?`, periodID); err != nil {
		return err
	}
	for i, d := range items {
		account, platform, component := nullableScope(d)
		if _, err := tx.ExecContext(ctx, `INSERT INTO `+table+` (period_id, position, name, stage, kind, value, account_id, platform,
			component_id) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)`, periodID, i, d.Name, d.Stage, d.Kind, d.Value, account, platform, component); err != nil {
			return err
		}
	}
	return nil
}

// copyDeductions 把最近的上一期（年月在 year-month 之前的里最近的）的扣除项照抄到 periodID（新建结算期时），只抄 copyable 的。
// 没有上一期时什么都不做。
func copyDeductions(ctx context.Context, tx *sql.Tx, periodID int64, year, month int) error {
	var prev int64
	err := tx.QueryRowContext(ctx, `SELECT id FROM periods WHERE year * 12 + month < ? ORDER BY year DESC, month DESC LIMIT 1`,
		year*12+month).Scan(&prev)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	pd, err := loadDeductions(ctx, tx, prev)
	if err != nil {
		return err
	}
	inactive, err := inactiveAccounts(ctx, tx)
	if err != nil {
		return err
	}
	var keep []Deduction
	for _, d := range pd.Items {
		if copyable(d, inactive) {
			keep = append(keep, d)
		}
	}
	return writeDeductions(ctx, tx, "period_deductions", periodID, keep)
}

// copyable 报告新建结算期时照不照抄上一期的这一项：只抄按比例的（税费，范围是全部或某个"账号 × 平台"的共有成本）。固定金额多半是
// 一次性的费用，下个月不该自动再扣一次；组件的成本（宣传费这类）也是；指向已停用账号的不抄。
func copyable(d Deduction, inactive map[int64]bool) bool {
	return d.Kind == DeductionPercent && !d.OfComponent() && !inactive[d.AccountID]
}

// inactiveAccounts 是已停用的网易账号。
func inactiveAccounts(ctx context.Context, q db.Querier) (map[int64]bool, error) {
	rows, err := q.QueryContext(ctx, `SELECT id FROM netease_accounts WHERE is_active = 0`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]bool{}
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		out[id] = true
	}
	return out, rows.Err()
}

// normalizeDeductions 检查并整理要存的扣除项（名称去掉首尾空白）。错误都是 400：too_many_deductions、bad_deduction_name、
// duplicate_deduction_name、bad_deduction_stage、bad_deduction_kind、bad_deduction_value、bad_deduction_scope。账号、组件在不在、
// 组件有没有登记比例由调用方在事务里查。
func normalizeDeductions(items []Deduction) ([]Deduction, error) {
	if len(items) > MaxDeductions {
		return nil, apperr.BadRequest("too_many_deductions", fmt.Sprintf("一期最多 %d 项扣除", MaxDeductions))
	}
	out := make([]Deduction, 0, len(items))
	seen := map[string]bool{}
	for i, d := range items {
		d.Name = strings.TrimSpace(d.Name)
		n := utf8.RuneCountInString(d.Name)
		if n == 0 || n > maxDeductionName || !utf8.ValidString(d.Name) ||
			strings.ContainsFunc(d.Name, func(r rune) bool { return unicode.IsControl(r) || unicode.Is(unicode.Cf, r) }) {
			return nil, itemError(i, "bad_deduction_name", fmt.Sprintf("第 %d 项的名称应是 1–%d 个字", i+1, maxDeductionName))
		}
		if d.Stage != StageTax && d.Stage != StageCost {
			return nil, itemError(i, "bad_deduction_stage", fmt.Sprintf("扣除项「%s」的阶段只能是 tax（税费）或 cost（共有成本）", d.Name))
		}
		if seen[d.Stage+"\x00"+d.Name] {
			return nil, itemError(i, "duplicate_deduction_name", fmt.Sprintf("扣除项「%s」重名", d.Name))
		}
		seen[d.Stage+"\x00"+d.Name] = true
		switch d.Kind {
		case DeductionPercent:
			if d.Value < 0 || d.Value > 10000 {
				return nil, itemError(i, "bad_deduction_value", fmt.Sprintf("扣除项「%s」的比例应在 0–100%% 之间", d.Name))
			}
		case DeductionFixed:
			if d.Value <= 0 || d.Value >= maxFen {
				return nil, itemError(i, "bad_deduction_value", fmt.Sprintf("扣除项「%s」的金额应大于 0、小于 10 亿元", d.Name))
			}
		default:
			return nil, itemError(i, "bad_deduction_kind", fmt.Sprintf("扣除项「%s」的种类只能是 percent 或 fixed", d.Name))
		}
		switch {
		case d.AccountID == 0 && d.Platform == "" && d.ComponentID == 0:
		case d.AccountID > 0 && catalog.ValidPlatform(d.Platform) && d.ComponentID == 0:
		case d.ComponentID > 0 && d.AccountID == 0 && d.Platform == "" && d.Stage == StageCost:
		default:
			return nil, itemError(i, "bad_deduction_scope", fmt.Sprintf(
				"扣除项「%s」的范围应是全部、一个网易账号和平台（pe / pc），或者（只有共有成本）一个组件", d.Name))
		}
		out = append(out, d)
	}
	return out, nil
}

// SetDeductions 把一期的扣除项整个换成 items（顺序就是先后）。revision 是调用方看到的版本（结算期详情里的
// deductions.revision），和现在的不一样时不改，回答 409 deductions_stale。和现在的完全一样时什么都不做、不记审计、版本不变。
// 改了版本加一；这一期已经算过的行不受影响（定格的扣除不变），详情里标出"计算之后改过"，重新计算才用新的。
//
// 范围是网易账号的，账号要存在；范围是组件的，组件要存在、在这一期的结算日有生效的分成比例（没登记比例的组件分不到钱，设了成本
// 只会在计算时报错），否则 400 bad_deduction_scope、component_not_registered。
//
// 审计动作是 income.deductions_set，target 是结算期 ID，详情是这一期的名字、新的版本、新旧两份扣除项。
func (s *Service) SetDeductions(ctx context.Context, periodID, revision int64, items []Deduction) (PeriodDeductions, error) {
	norm, err := normalizeDeductions(items)
	if err != nil {
		return PeriodDeductions{}, err
	}
	var out PeriodDeductions
	err = db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		period, err := getPeriodIn(ctx, tx, periodID)
		if err != nil {
			return err
		}
		cur, err := loadDeductions(ctx, tx, periodID)
		if err != nil {
			return err
		}
		if cur.Revision != revision {
			return apperr.New(http.StatusConflict, "deductions_stale", fmt.Sprintf("扣除项已被改过（现在的版本是 %d）", cur.Revision))
		}
		var shares map[int64]*catalog.ShareSet
		for i, d := range norm {
			switch {
			case d.AccountID != 0:
				if err := mustExist(ctx, tx, "网易账号", `SELECT 1 FROM netease_accounts WHERE id = ?`, d.AccountID); err != nil {
					return itemError(i, "bad_deduction_scope", fmt.Sprintf("扣除项「%s」的网易账号不存在", d.Name))
				}
			case d.ComponentID != 0:
				if err := mustExist(ctx, tx, "组件", `SELECT 1 FROM components WHERE id = ?`, d.ComponentID); err != nil {
					return itemError(i, "bad_deduction_scope", fmt.Sprintf("扣除项「%s」的组件不存在", d.Name))
				}
				if shares == nil {
					if shares, err = s.Catalog.AllSharesOn(ctx, tx, period.EndDay); err != nil {
						return err
					}
				}
				if shares[d.ComponentID] == nil {
					return itemError(i, "component_not_registered", fmt.Sprintf("扣除项「%s」的组件在这一期的结算日（%s）没有生效的分成比例",
						d.Name, period.EndDay))
				}
			}
		}
		if slices.Equal(cur.Items, norm) {
			out = cur
			return nil
		}
		if err := writeDeductions(ctx, tx, "period_deductions", periodID, norm); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE periods SET deductions_revision = deductions_revision + 1 WHERE id = ?`, periodID); err != nil {
			return err
		}
		out = PeriodDeductions{Revision: cur.Revision + 1, Items: norm}
		return s.audit(ctx, tx, "income.deductions_set", periodTarget(periodID), map[string]any{
			"period": period.Label(), "revision": out.Revision, "items": deductionsDetail(norm), "previous": deductionsDetail(cur.Items),
		})
	})
	if err != nil {
		return PeriodDeductions{}, err
	}
	return out, nil
}

// deductionsDetail 是审计详情里的一份扣除项。
func deductionsDetail(items []Deduction) []map[string]any {
	out := []map[string]any{}
	for _, d := range items {
		m := map[string]any{"name": d.Name, "stage": d.Stage, "kind": d.Kind, "value": d.Value}
		switch {
		case d.AccountID != 0:
			m["account_id"], m["platform"] = d.AccountID, d.Platform
		case d.ComponentID != 0:
			m["component_id"] = d.ComponentID
		}
		out = append(out, m)
	}
	return out
}

// FrozenRow 是一个"账号 × 平台"计算时定格的扣除：各项（按先后）扣了多少，组件成本合在一起（它在这一行的各"组件 × 平台"上的合计）。
type FrozenRow struct {
	Items []FrozenAmount
}

// FrozenAmount 是定格的一项：当时的扣除项和在这一行扣了多少。
type FrozenAmount struct {
	Deduction
	AmountFen int64
}

// loadFrozenRows 读一期定格的扣除（"账号 × 平台" → 各项），和各"组件 × 平台"的组件成本（listing → 合计）。
func loadFrozenRows(ctx context.Context, q db.Querier, periodID int64) (map[accountPlatform]FrozenRow, error) {
	snap, err := loadSnapshot(ctx, q, periodID)
	if err != nil {
		return nil, err
	}
	rows, err := q.QueryContext(ctx, `SELECT account_id, platform, position, SUM(amount_fen) FROM period_deduction_amounts
		WHERE period_id = ? GROUP BY account_id, platform, position ORDER BY account_id, platform, position`, periodID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[accountPlatform]FrozenRow{}
	for rows.Next() {
		var key accountPlatform
		var pos int
		var amount int64
		if err := rows.Scan(&key.AccountID, &key.Platform, &pos, &amount); err != nil {
			return nil, err
		}
		if pos < 0 || pos >= len(snap) {
			continue // 不该有：定格的扣除项和金额一起写
		}
		r := out[key]
		r.Items = append(r.Items, FrozenAmount{Deduction: snap[pos], AmountFen: amount})
		out[key] = r
	}
	return out, rows.Err()
}

// deductionsChangedIn 报告这一期有没有"扣除项在计算之后改过"：有算过的行定格时的版本和现在的不一样。
func deductionsChangedIn(ctx context.Context, q db.Querier, periodID int64) (bool, error) {
	var n int
	err := q.QueryRowContext(ctx, `SELECT COUNT(*) FROM period_accounts pa JOIN periods p ON p.id = pa.period_id
		WHERE pa.period_id = ? AND pa.calculated_at IS NOT NULL
		  AND COALESCE(pa.deductions_revision, 0) <> p.deductions_revision`, periodID).Scan(&n)
	return n > 0, err
}

// earnedOfRows 是这一期 keys 这几个"账号 × 平台"现在各成员的应得合计（新版算的，带 listing 的；重新计算前记下来给审计）。
func earnedOfRows(ctx context.Context, q db.Querier, periodID int64, keys []accountPlatform) (map[int64]int64, error) {
	want := map[accountPlatform]bool{}
	for _, k := range keys {
		want[k] = true
	}
	rows, err := q.QueryContext(ctx, `SELECT account_id, platform, member_id, SUM(earned_fen) FROM period_shares
		WHERE period_id = ? AND listing_id IS NOT NULL GROUP BY account_id, platform, member_id`, periodID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[int64]int64{}
	for rows.Next() {
		var key accountPlatform
		var member, fen int64
		if err := rows.Scan(&key.AccountID, &key.Platform, &member, &fen); err != nil {
			return nil, err
		}
		if want[key] {
			out[member] += fen
		}
	}
	return out, rows.Err()
}

// memberChanges 是重新计算前后各成员应得的差（只列变了的，按成员编号）：member_id、before_fen、after_fen、diff_fen。
func memberChanges(before, after map[int64]int64) []map[string]any {
	ids := map[int64]bool{}
	for id := range before {
		ids[id] = true
	}
	for id := range after {
		ids[id] = true
	}
	var list []int64
	for id := range ids {
		if before[id] != after[id] {
			list = append(list, id)
		}
	}
	slices.Sort(list)
	out := []map[string]any{}
	for _, id := range list {
		out = append(out, map[string]any{"member_id": id, "before_fen": before[id], "after_fen": after[id], "diff_fen": after[id] - before[id]})
	}
	return out
}
