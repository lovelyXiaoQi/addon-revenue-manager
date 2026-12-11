package ledger

// 扣除项的性质测试（扣除项评审 r6 的对拍，留作长期的回归）：
//
//   - TestSettleProperties：随机的到账、钻石、比例、扣除项（按比例 / 固定金额，三种范围，同一组件跨手机版和电脑版，多项叠加，极端
//     取整），逐行核对恒等式和各项的金额，用独立的算式（big.Rat 的精确值）对照，不调被测的取整函数；指向没在算的行、组件的不扣、
//     Applied 为假。
//   - TestFrozenDeductionsStayWhole：在一期上随机地计算、改到账、清到账、改回结算单、给没算过的行录到账、按结算单自动填、改扣除项、
//     中途改分成比例（含结算日之后才生效的）、中途改流水、重新计算，每一步之后定格的
//     扣除都是完整的一份：算过的行上，全部范围的固定金额合计正好是它、组件成本合计正好是它（或者那个组件不在算过
//     的行里），没有算过的行时一分定格的扣除都没有；除了计算和改、清、改回一个算过的行，别的步骤之后算过的行定格的一切原样。

import (
	"context"
	"errors"
	"fmt"
	"math/big"
	"math/rand/v2"
	"strings"
	"testing"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
)

type settleCase struct {
	rows        []SettleRow
	items       []Deduction
	componentOf map[int64]int64
}

func genSettleCase(r *rand.Rand) settleCase {
	var c settleCase
	c.componentOf = map[int64]int64{}
	nextListing := int64(1)
	// 每个账号的组件在两个平台上用同一个组件编号（同一组件跨手机版、电脑版）。
	for a := int64(1); a <= int64(1+r.IntN(3)); a++ {
		comps := 1 + r.IntN(4)
		for _, p := range []string{"pe", "pc"} {
			if r.IntN(4) == 0 {
				continue
			}
			row := SettleRow{AccountID: a, Platform: p}
			switch r.IntN(6) {
			case 0:
				row.BankFen = 0
			case 1:
				row.BankFen = 1 + r.Int64N(5)
			case 2:
				row.BankFen = r.Int64N(99_000_000_000)
			default:
				row.BankFen = r.Int64N(10_000_000)
			}
			var total int64
			for k := 0; k < comps; k++ {
				if r.IntN(5) == 0 {
					continue
				}
				d := r.Int64N(3_000_000) - 50_000
				if r.IntN(6) == 0 {
					d = r.Int64N(3)
				}
				it := Item{ListingID: nextListing, Diamonds: d}
				c.componentOf[nextListing] = a*100 + int64(k)
				nextListing++
				if r.IntN(5) > 0 {
					left := 10000
					for m := int64(1); left > 0; m++ {
						bps := left
						if m < 4 && r.IntN(2) == 0 {
							bps = 1 + r.IntN(left)
						}
						it.Ratios = append(it.Ratios, Ratio{MemberID: m, Bps: bps})
						left -= bps
					}
				}
				total += max(d, 0)
				row.Items = append(row.Items, it)
			}
			total += r.Int64N(200_000)
			row.TotalDiamonds = total
			c.rows = append(c.rows, row)
		}
	}
	for k := 0; k < r.IntN(7); k++ {
		d := Deduction{Name: string(rune('a' + k)), Stage: []string{StageTax, StageCost}[r.IntN(2)], Kind: []string{DeductionPercent, DeductionFixed}[r.IntN(2)]}
		if d.Kind == DeductionPercent {
			d.Value = []int64{0, 1, 100, 300, 600, 1300, 5000, 9999, 10000}[r.IntN(9)]
			if r.IntN(3) == 0 {
				d.Value = r.Int64N(10001)
			}
		} else {
			d.Value = []int64{1, 2, 3, 7, 100, 500_000, 3_000_000}[r.IntN(7)]
		}
		switch r.IntN(4) {
		case 1:
			if len(c.rows) > 0 {
				row := c.rows[r.IntN(len(c.rows))]
				d.AccountID, d.Platform = row.AccountID, row.Platform
			}
		case 2:
			if d.Stage == StageCost {
				d.ComponentID = int64(1+r.IntN(3))*100 + int64(r.IntN(4)) // 可能不在要算的行里
			}
		case 3:
			d.AccountID, d.Platform = int64(1+r.IntN(4)), []string{"pe", "pc"}[r.IntN(2)] // 可能不在要算的行里
		}
		c.items = append(c.items, d)
	}
	return c
}

func exactRat(a, b int64) *big.Rat { return new(big.Rat).SetFrac(big.NewInt(a), big.NewInt(b)) }

// withinOneFen：|v − exact| < 1。
func withinOneFen(v int64, exact *big.Rat) bool {
	d := new(big.Rat).Sub(new(big.Rat).SetInt64(v), exact)
	return d.Abs(d).Cmp(big.NewRat(1, 1)) < 0
}

// exactHalfUp 是 num / den 四舍五入（num ≥ 0，den > 0），用 big.Int 算，不调被测的取整函数。
func exactHalfUp(num, den int64) int64 {
	q := new(big.Int).Mul(big.NewInt(num), big.NewInt(2))
	q.Add(q, big.NewInt(den))
	q.Quo(q, new(big.Int).Mul(big.NewInt(den), big.NewInt(2)))
	return q.Int64()
}

func TestSettleProperties(t *testing.T) {
	r := rand.New(rand.NewPCG(6, 2026))
	n := 30_000
	if testing.Short() {
		n = 3_000
	}
	stats := map[string]int{}
	for k := 0; k < n; k++ {
		c := genSettleCase(r)
		lenient := r.IntN(5) == 0
		got, err := Settle(c.rows, c.items, SettleOptions{ComponentOf: c.componentOf, Lenient: lenient})
		if err != nil {
			var de *DeductionError
			if !errors.As(err, &de) || lenient {
				t.Fatalf("第 %d 组：意外的错误 %v（lenient=%v）", k, err, lenient)
			}
			stats["err:"+de.Code]++
			lg, lerr := Settle(c.rows, c.items, SettleOptions{ComponentOf: c.componentOf, Lenient: true})
			if lerr != nil {
				t.Fatalf("宽松模式也出错：%v", lerr)
			}
			capped := false
			for _, s := range lg.Rows {
				capped = capped || s.Capped
			}
			for _, cc := range lg.Components {
				capped = capped || cc.Capped
			}
			if !capped && de.Code != "deduction_unallocatable" {
				t.Fatalf("第 %d 组：严格模式报 %s，宽松模式却没有被截的", k, de.Code)
			}
			continue
		}
		stats["ok"]++
		checkSettled(t, k, c, got, lenient, stats)
	}
	t.Logf("%d 组：%v", n, stats)
}

func checkSettled(t *testing.T, k int, c settleCase, got *Settlement, lenient bool, stats map[string]int) {
	t.Helper()
	if len(got.Applied) != len(c.items) {
		t.Fatalf("第 %d 组：Applied 有 %d 项", k, len(got.Applied))
	}
	perItem := map[int]int64{}
	hasAmount := map[int]bool{}
	perItemRow := map[[2]int]int64{}
	for i, s := range got.Rows {
		var tax, cost, comp int64
		for _, a := range s.Amounts {
			if a.AmountFen < 0 {
				t.Fatalf("负的扣除：%+v", a)
			}
			perItem[a.Position] += a.AmountFen
			hasAmount[a.Position] = true
			perItemRow[[2]int{a.Position, i}] += a.AmountFen
			switch d := c.items[a.Position]; {
			case d.OfComponent():
				comp += a.AmountFen
			case d.Stage == StageTax:
				tax += a.AmountFen
			default:
				cost += a.AmountFen
			}
		}
		if tax != s.TaxFen || cost != s.CostFen || comp != s.ComponentCostFen {
			t.Fatalf("第 %d 组第 %d 行：各项之和对不上 %d/%d/%d vs %+v", k, i, tax, cost, comp, s)
		}
		// 恒等式：到账 = 税费 + 共有成本 + 成员应得 + 公账 + 组件成本
		var members int64
		for _, sh := range s.Dist.Shares {
			if sh.Fen < 0 {
				t.Fatalf("第 %d 组第 %d 行：负的应得 %+v", k, i, sh)
			}
			members += sh.Fen
		}
		if s.BankFen != s.TaxFen+s.CostFen+members+s.Dist.CompanyFen+s.ComponentCostFen {
			t.Fatalf("第 %d 组第 %d 行：恒等式不成立 bank=%d tax=%d cost=%d members=%d company=%d comp=%d", k, i, s.BankFen, s.TaxFen,
				s.CostFen, members, s.Dist.CompanyFen, s.ComponentCostFen)
		}
		if s.NetFen != s.BankFen-s.TaxFen-s.CostFen || s.NetFen < 0 || s.Dist.CompanyFen < 0 {
			t.Fatalf("第 %d 组第 %d 行：净额 %+v", k, i, s)
		}
		// 没有组件成本的"组件 × 平台"：和直接 distribute 一样
		want, _ := distribute(s.NetFen, c.rows[i].TotalDiamonds, c.rows[i].Items)
		if want.DistributableFen != s.Dist.DistributableFen || want.CompanyFen != s.Dist.CompanyFen {
			t.Fatalf("第 %d 组第 %d 行：分配和 distribute(净额) 不一样", k, i)
		}
		for j, sh := range s.Dist.Shares {
			if s.ComponentCosts[sh.ListingID] == 0 && sh != want.Shares[j] {
				t.Fatalf("第 %d 组第 %d 行：没有组件成本的一笔变了 %+v vs %+v", k, i, sh, want.Shares[j])
			}
		}
		// 扣了组件成本的：成员之间按比例重新分，合计 = 分到 − 成本，每笔离精确值不到 1 分
		for l, cst := range s.ComponentCosts {
			if cst == 0 {
				continue
			}
			if cst > s.Allotted[l] {
				t.Fatalf("第 %d 组：组件成本 %d 超过分到的 %d", k, cst, s.Allotted[l])
			}
			var sum, bps int64
			for _, sh := range s.Dist.Shares {
				if sh.ListingID == l {
					sum += sh.Fen
					bps += int64(sh.Bps)
				}
			}
			if sum != s.Allotted[l]-cst {
				t.Fatalf("第 %d 组：重新分的合计 %d ≠ %d − %d", k, sum, s.Allotted[l], cst)
			}
			for _, sh := range s.Dist.Shares {
				if sh.ListingID == l && !withinOneFen(sh.Fen, exactRat((s.Allotted[l]-cst)*int64(sh.Bps), bps)) {
					t.Fatalf("第 %d 组：重新分的一笔偏了 1 分以上", k)
				}
			}
		}
	}
	hitRow := func(d Deduction) bool {
		for _, row := range got.Rows {
			if row.AccountID == d.AccountID && row.Platform == d.Platform {
				return true
			}
		}
		return false
	}
	// 每一项：落没落上、合计
	for pos, d := range c.items {
		if hasAmount[pos] && !got.Applied[pos] {
			t.Fatalf("第 %d 组：「%s」扣了却标成没落上", k, d.Name)
		}
		switch {
		case d.OfComponent():
			present := false
			for _, row := range c.rows {
				for _, it := range row.Items {
					present = present || c.componentOf[it.ListingID] == d.ComponentID
				}
			}
			if present != got.Applied[pos] {
				t.Fatalf("第 %d 组：组件成本「%s」在不在要算的行里 %v，Applied %v", k, d.Name, present, got.Applied[pos])
			}
			if !present {
				stats["component_absent"]++
				if perItem[pos] != 0 {
					t.Fatalf("第 %d 组：不在要算的行里的组件扣了 %d", k, perItem[pos])
				}
				continue
			}
			var allotted int64
			for _, s := range got.Rows {
				for l, v := range s.Allotted {
					if c.componentOf[l] == d.ComponentID {
						allotted += v
					}
				}
			}
			want := d.Value
			if d.Kind == DeductionPercent {
				want = exactHalfUp(allotted*d.Value, 10000)
			}
			if !lenient && perItem[pos] != want {
				t.Fatalf("第 %d 组：组件成本「%s」扣了 %d，应为 %d", k, d.Name, perItem[pos], want)
			}
		case !d.Global():
			hit := hitRow(d)
			if hit != got.Applied[pos] {
				t.Fatalf("第 %d 组：「%s」的行在不在 %v，Applied %v", k, d.Name, hit, got.Applied[pos])
			}
			if !hit {
				stats["row_absent"]++
				if perItem[pos] != 0 {
					t.Fatalf("第 %d 组：不在要算的行上扣了 %d", k, perItem[pos])
				}
				continue
			}
			if d.Kind == DeductionFixed && !lenient && perItem[pos] != d.Value {
				t.Fatalf("第 %d 组：「%s」扣了 %d，应为 %d", k, d.Name, perItem[pos], d.Value)
			}
			if d.Kind == DeductionPercent {
				for i, row := range got.Rows {
					if row.AccountID != d.AccountID || row.Platform != d.Platform {
						continue
					}
					base := row.BankFen
					if d.Stage == StageCost {
						base = row.BankFen - row.TaxFen
					}
					if want := exactHalfUp(base*d.Value, 10000); !lenient && perItemRow[[2]int{pos, i}] != want {
						t.Fatalf("第 %d 组：按比例「%s」在第 %d 行扣了 %d，应为 %d", k, d.Name, i, perItemRow[[2]int{pos, i}], want)
					}
				}
			}
		case d.Kind == DeductionPercent:
			if got.Applied[pos] != (len(got.Rows) > 0) {
				t.Fatalf("第 %d 组：全部范围的「%s」Applied %v", k, d.Name, got.Applied[pos])
			}
			for i, row := range got.Rows {
				base := row.BankFen
				if d.Stage == StageCost {
					base = row.BankFen - row.TaxFen
				}
				if want := exactHalfUp(base*d.Value, 10000); !lenient && perItemRow[[2]int{pos, i}] != want {
					t.Fatalf("第 %d 组：按比例「%s」在第 %d 行扣了 %d，应为 %d", k, d.Name, i, perItemRow[[2]int{pos, i}], want)
				}
			}
		default: // 全部范围的固定金额：合计正好等于它，各行离按基数占比的精确值不到 1 分
			if lenient {
				continue
			}
			if got.Applied[pos] != (len(got.Rows) > 0) {
				t.Fatalf("第 %d 组：全部范围的「%s」Applied %v", k, d.Name, got.Applied[pos])
			}
			if len(got.Rows) == 0 {
				continue
			}
			if perItem[pos] != d.Value {
				t.Fatalf("第 %d 组：全部范围的固定「%s」合计 %d ≠ %d", k, d.Name, perItem[pos], d.Value)
			}
			var bases []int64
			var total int64
			for _, row := range got.Rows {
				b := row.BankFen
				if d.Stage == StageCost {
					b = row.BankFen - row.TaxFen
				}
				bases = append(bases, b)
				total += b
			}
			for i := range got.Rows {
				if total > 0 && !withinOneFen(perItemRow[[2]int{pos, i}], exactRat(d.Value*bases[i], total)) {
					t.Fatalf("第 %d 组：「%s」第 %d 行摊了 %d，偏离精确值 1 分以上", k, d.Name, i, perItemRow[[2]int{pos, i}])
				}
			}
		}
	}
}

// TestFrozenDeductionsStayWhole：见文件开头。
func TestFrozenDeductionsStayWhole(t *testing.T) {
	seqs, steps := 24, 40
	if testing.Short() {
		seqs, steps = 4, 20
	}
	for seq := 0; seq < seqs; seq++ {
		t.Run(fmt.Sprint(seq), func(t *testing.T) {
			runFrozenSequence(t, uint64(seq), steps)
		})
	}
}

type bankKey struct{ account, platform string }

func runFrozenSequence(t *testing.T, seed uint64, steps int) {
	w := newWorld(t)
	ctx := context.Background()
	rng := rand.New(rand.NewPCG(seed, 59))
	keys := []bankKey{{"账号 1", "pe"}, {"账号 1", "pc"}, {"账号 2", "pe"}, {"账号 3", "pe"}, {"账号 2", "pc"}}
	components := []string{"账号 1/齿轮工坊", "账号 2/田园厨房", "账号 2/旅行背包", "账号 3/星辉矿业", "账号 3/方块家具"}
	listings := []string{"账号 1/pe/齿轮工坊", "账号 1/pc/齿轮工坊", "账号 2/pe/田园厨房", "账号 2/pe/旅行背包", "账号 2/pe/没登记的作品",
		"账号 3/pe/方块家具"}
	statements := map[bankKey]int64{}
	for _, k := range keys {
		w.statementRead(k.account, k.platform, 10)
		statements[k] = w.stmt(k.account, k.platform, "2026-11", k.account+k.platform, 100+rng.Int64N(2_000_000), 0, "applying", 10)
	}
	amount := func() int64 {
		switch rng.IntN(6) {
		case 0:
			return 0
		case 1:
			return 1 + rng.Int64N(3)
		}
		return rng.Int64N(3_000_000)
	}
	expected := func(err error) {
		t.Helper()
		if err == nil {
			return
		}
		if _, ok := apperr.As(err); !ok {
			t.Fatalf("意外的错误：%v", err)
		}
	}
	calculated := func(k bankKey) bool {
		return w.count(`SELECT COUNT(*) FROM period_accounts WHERE period_id = ? AND account_id = ? AND platform = ? AND calculated_at IS NOT NULL`,
			w.period.ID, w.account[k.account], k.platform) > 0
	}
	checked := 0 // 有算过的行、定格了扣除项的步数
	for step := 0; step < steps; step++ {
		k := keys[rng.IntN(len(keys))]
		before := w.frozenFingerprint()
		keep := !calculated(k) // 碰的是没算过的行（或者不碰到账）：算过的行定格的要原样
		var what string
		switch rng.IntN(12) {
		case 0, 1:
			what, keep = "计算", false
			_, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true})
			expected(err)
		case 10:
			c := components[rng.IntN(len(components))]
			from := []bjtime.Day{"2026-03-01", "2026-11-21", "2026-11-22"}[rng.IntN(3)] // 最后一个在结算日之后才生效
			what, keep = "改比例 "+c+" 从 "+string(from), true
			ins := []catalog.ShareInput{{MemberID: w.member["甲"], RatioBps: 3000}, {MemberID: w.member["丙"], RatioBps: 7000}}
			if rng.IntN(2) == 0 {
				ins = []catalog.ShareInput{{MemberID: w.member["丁"], RatioBps: 10000}}
			}
			if _, err := w.cat.SetShares(ctx, w.component[c], from, ins, "", nil); err != nil {
				t.Fatal(err)
			}
		case 11:
			l := listings[rng.IntN(len(listings))]
			net := rng.Int64N(3_000_000)
			what, keep = fmt.Sprintf("改流水 %s %d", l, net), true
			if err := w.fl.SaveRange(ctx, w.listing[l], "2026-11-01", "2026-11-01",
				map[bjtime.Day]flow.Totals{"2026-11-01": {OrderCount: 1, GrossDiamonds: net, NetDiamonds: net}}); err != nil {
				t.Fatal(err)
			}
		case 9:
			what, keep = "给没算过的行录到账（没有这样的行）", true
			for _, i := range rng.Perm(len(keys)) {
				if u := keys[i]; !calculated(u) {
					v := amount()
					what = fmt.Sprintf("给没算过的 %s %s 录 %d", u.account, u.platform, v)
					expected(w.svc.SetBankAmount(ctx, w.period.ID, w.account[u.account], u.platform, &v, nil))
					break
				}
			}
		case 2:
			v := amount()
			what = fmt.Sprintf("录 %s %s %d", k.account, k.platform, v)
			expected(w.svc.SetBankAmount(ctx, w.period.ID, w.account[k.account], k.platform, &v, nil))
		case 3:
			what = "清 " + k.account + " " + k.platform
			expected(w.svc.SetBankAmount(ctx, w.period.ID, w.account[k.account], k.platform, nil, nil))
		case 4:
			what = "改回结算单 " + k.account + " " + k.platform
			expected(w.svc.SetBankFromStatement(ctx, w.period.ID, w.account[k.account], k.platform, nil))
		case 5:
			what, keep = "结算单变了、自动填 "+k.account+" "+k.platform, true
			w.exec(`UPDATE netease_statements SET income_fen = ? WHERE id = ?`, 100+rng.Int64N(2_000_000), statements[k])
			_, err := w.svc.FillFromStatements(ctx)
			expected(err)
		case 6:
			what, keep = "自动填", true
			_, err := w.svc.FillFromStatements(ctx)
			expected(err)
		default:
			keep = true
			var items []Deduction
			for i := 0; i < rng.IntN(5); i++ {
				d := Deduction{Name: fmt.Sprintf("项%d", i), Stage: []string{StageTax, StageCost}[rng.IntN(2)],
					Kind: []string{DeductionPercent, DeductionFixed}[rng.IntN(2)]}
				if d.Kind == DeductionPercent {
					d.Value = rng.Int64N(2001)
				} else {
					d.Value = 1 + rng.Int64N(100_000)
				}
				switch rng.IntN(3) {
				case 1:
					s := keys[rng.IntN(len(keys))]
					d.AccountID, d.Platform = w.account[s.account], s.platform
				case 2:
					d.Stage, d.ComponentID = StageCost, w.component[components[rng.IntN(len(components))]]
				}
				items = append(items, d)
			}
			what = fmt.Sprintf("改扣除项 %d 项", len(items))
			pd, err := w.svc.Deductions(ctx, w.period.ID)
			if err != nil {
				t.Fatal(err)
			}
			_, err = w.svc.SetDeductions(ctx, w.period.ID, pd.Revision, items)
			expected(err)
		}
		label := fmt.Sprintf("第 %d 步（%s）", step, what)
		if w.checkFrozenWhole(label) {
			checked++
		}
		if after := w.frozenFingerprint(); keep && after != before {
			t.Fatalf("%s：算过的行定格的变了\n之前：%s\n之后：%s", label, before, after)
		}
	}
	t.Logf("%d 步里 %d 步有定格的扣除项", steps, checked)
}

// frozenFingerprint 是这一期算过的行定格的一切（行上的计算结果、定格的记录、应得、扣除金额和扣除项）：到账不在里面。
func (w *world) frozenFingerprint() string {
	w.t.Helper()
	var b strings.Builder
	for _, q := range []string{
		`SELECT account_id, platform, total_diamonds, registered_diamonds, distributable_fen, company_fen, calculated_at, tax_fen, cost_fen,
			component_cost_fen, deductions_revision FROM period_accounts WHERE period_id = ? AND calculated_at IS NOT NULL ORDER BY account_id, platform`,
		`SELECT listing_id, net_diamonds, earned_fen, allotted_fen, component_cost_fen FROM period_records WHERE period_id = ? ORDER BY listing_id`,
		`SELECT account_id, platform, listing_id, member_id, ratio_bps, earned_fen FROM period_shares WHERE period_id = ?
			ORDER BY account_id, platform, listing_id, member_id`,
		`SELECT position, account_id, platform, listing_id, amount_fen FROM period_deduction_amounts WHERE period_id = ?
			ORDER BY position, account_id, platform, listing_id`,
		`SELECT position, name, value FROM period_deduction_snapshot WHERE period_id = ? ORDER BY position`,
	} {
		rows, err := w.conn.Query(q, w.period.ID)
		if err != nil {
			w.t.Fatal(err)
		}
		cols, _ := rows.Columns()
		for rows.Next() {
			vals := make([]any, len(cols))
			ptrs := make([]any, len(cols))
			for i := range vals {
				ptrs[i] = &vals[i]
			}
			if err := rows.Scan(ptrs...); err != nil {
				w.t.Fatal(err)
			}
			fmt.Fprintln(&b, vals...)
		}
		rows.Close()
		b.WriteString("|")
	}
	return b.String()
}

// checkFrozenWhole 核对这一期定格的扣除是完整的一份（见文件开头）；有算过的行、定格了扣除项时返回真。
func (w *world) checkFrozenWhole(step string) bool {
	w.t.Helper()
	ctx := context.Background()
	type rowKey struct {
		account  int64
		platform string
	}
	calculated := map[rowKey]bool{}
	rows, err := w.conn.Query(`SELECT pa.account_id, pa.platform FROM period_accounts pa WHERE pa.period_id = ? AND pa.calculated_at IS NOT NULL`,
		w.period.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	for rows.Next() {
		var k rowKey
		if err := rows.Scan(&k.account, &k.platform); err != nil {
			w.t.Fatal(err)
		}
		calculated[k] = true
	}
	rows.Close()
	type amountRow struct {
		pos    int
		key    rowKey
		amount int64
	}
	var amounts []amountRow
	rows, err = w.conn.Query(`SELECT position, account_id, platform, amount_fen FROM period_deduction_amounts WHERE period_id = ?`, w.period.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	for rows.Next() {
		var a amountRow
		if err := rows.Scan(&a.pos, &a.key.account, &a.key.platform, &a.amount); err != nil {
			w.t.Fatal(err)
		}
		if !calculated[a.key] {
			w.t.Fatalf("%s：没算过的行上有定格的扣除 %+v", step, a)
		}
		amounts = append(amounts, a)
	}
	rows.Close()
	if len(calculated) == 0 {
		if len(amounts) != 0 {
			w.t.Fatalf("%s：没有算过的行，却有定格的扣除", step)
		}
		return false
	}
	w.assertSettleIdentity()
	if n := w.count(`SELECT COUNT(DISTINCT COALESCE(pa.deductions_revision, -1)) FROM period_accounts pa WHERE pa.period_id = ?
		AND pa.calculated_at IS NOT NULL`, w.period.ID); n != 1 {
		w.t.Fatalf("%s：算过的行不是同一次算的（扣除项版本 %d 种）", step, n)
	}
	snapshot, err := loadSnapshot(ctx, w.conn, w.period.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	for pos, d := range snapshot {
		var sum int64
		var n int
		for _, a := range amounts {
			if a.pos == pos {
				sum += a.amount
				n++
			}
		}
		switch {
		case d.OfComponent():
			// 这个组件在算过的行里有没有作品（世界里的组件都设了分成）。
			present := false
			for k := range calculated {
				present = present || w.count(`SELECT COUNT(*) FROM listings WHERE component_id = ? AND platform = ? AND component_id IN
					(SELECT id FROM components WHERE account_id = ?)`, d.ComponentID, k.platform, k.account) > 0
			}
			if !present {
				if n != 0 {
					w.t.Fatalf("%s：「%s」的组件不在算过的行里，却扣了", step, d.Name)
				}
				continue
			}
			want := d.Value
			if d.Kind == DeductionPercent {
				allotted := w.count(`SELECT COALESCE(SUM(pr.allotted_fen), 0) FROM period_records pr JOIN listings l ON l.id = pr.listing_id
					WHERE pr.period_id = ? AND l.component_id = ?`, w.period.ID, d.ComponentID)
				want = exactHalfUp(allotted*d.Value, 10000)
			}
			if sum != want {
				w.t.Fatalf("%s：组件成本「%s」定格的合计 %d ≠ %d", step, d.Name, sum, want)
			}
		case d.Global():
			if n != len(calculated) {
				w.t.Fatalf("%s：全部范围的「%s」只落在 %d / %d 行上", step, d.Name, n, len(calculated))
			}
			if d.Kind == DeductionFixed && sum != d.Value {
				w.t.Fatalf("%s：全部范围的固定「%s」定格的合计 %d ≠ %d", step, d.Name, sum, d.Value)
			}
		default:
			want := 0
			if calculated[rowKey{d.AccountID, d.Platform}] {
				want = 1
			}
			if n != want || (want == 1 && d.Kind == DeductionFixed && sum != d.Value) {
				w.t.Fatalf("%s：「%s」落在 %d 行上、合计 %d", step, d.Name, n, sum)
			}
		}
	}
	return len(snapshot) > 0
}
