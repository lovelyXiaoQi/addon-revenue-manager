package ledger

import (
	"context"
	"errors"
	"math/big"
	"math/rand/v2"
	"reflect"
	"strings"
	"testing"

	"arris/internal/apperr"
	"arris/internal/catalog"
)

// 没有扣除项时，Settle 的每一行和直接交给 distribute 一模一样（逐笔对拍，随机若干万组）。
func TestSettleWithoutDeductionsMatchesDistribute(t *testing.T) {
	r := rand.New(rand.NewPCG(20261209, 53))
	for i := range 20000 {
		var rows []SettleRow
		for a := range 1 + r.IntN(3) {
			var items []Item
			var total int64
			for l := range r.IntN(6) {
				d := r.Int64N(2_000_000) - 1000
				total += max(d, 0)
				it := Item{ListingID: int64(a*10 + l + 1), Diamonds: d}
				if r.IntN(4) > 0 {
					left := 10000
					for m := 1; left > 0; m++ {
						bps := left
						if m < 3 && r.IntN(2) == 0 {
							bps = 1 + r.IntN(left)
						}
						it.Ratios = append(it.Ratios, Ratio{MemberID: int64(m), Bps: bps})
						left -= bps
					}
				}
				items = append(items, it)
			}
			total += r.Int64N(500_000)
			rows = append(rows, SettleRow{AccountID: int64(a + 1), Platform: "pe", BankFen: r.Int64N(100_000_000), TotalDiamonds: total,
				Items: items})
		}
		got, err := Settle(rows, nil, SettleOptions{})
		if err != nil {
			t.Fatal(err)
		}
		for k, row := range rows {
			want, err := distribute(row.BankFen, row.TotalDiamonds, row.Items)
			if err != nil {
				t.Fatal(err)
			}
			s := got.Rows[k]
			if !reflect.DeepEqual(s.Dist, want) || s.TaxFen != 0 || s.CostFen != 0 || s.ComponentCostFen != 0 || s.NetFen != row.BankFen ||
				len(s.Amounts) != 0 {
				t.Fatalf("第 %d 组第 %d 行：\n%+v\nwant %+v", i, k, s, want)
			}
		}
	}
}

// settleWorld 是三行：账号 1 手机版（到账 100 万分：组件 X 600 钻、组件 Y 400 钻）、账号 1 电脑版（50 万分：组件 X 100 钻，
// 另有 100 钻没登记）、账号 2 手机版（30 万分：组件 Z 300 钻）。成员 1、2 分 X 各一半，3 拿 Y，4 拿 Z。
func settleRows() ([]SettleRow, map[int64]int64) {
	half := []Ratio{{MemberID: 1, Bps: 5000}, {MemberID: 2, Bps: 5000}}
	rows := []SettleRow{
		{AccountID: 1, Platform: "pe", BankFen: 1_000_000, TotalDiamonds: 1000,
			Items: []Item{{ListingID: 11, Diamonds: 600, Ratios: half}, {ListingID: 13, Diamonds: 400, Ratios: []Ratio{{MemberID: 3, Bps: 10000}}}}},
		{AccountID: 1, Platform: "pc", BankFen: 500_000, TotalDiamonds: 200, Items: []Item{{ListingID: 12, Diamonds: 100, Ratios: half}}},
		{AccountID: 2, Platform: "pe", BankFen: 300_000, TotalDiamonds: 300, Items: []Item{{ListingID: 31, Diamonds: 300, Ratios: []Ratio{{MemberID: 4, Bps: 10000}}}}},
	}
	componentOf := map[int64]int64{11: 100, 12: 100, 13: 200, 31: 300} // X = 100、Y = 200、Z = 300
	return rows, componentOf
}

func sharesOfListing(s SettledRow, listing int64) []Share {
	var out []Share
	for _, sh := range s.Dist.Shares {
		if sh.ListingID == listing {
			out = append(out, sh)
		}
	}
	return out
}

func sumFen(shares []Share) int64 {
	var n int64
	for _, s := range shares {
		n += s.Fen
	}
	return n
}

// 扣除的各种情况：按比例的税费、固定金额（单个 / 全部分摊、补差）、以税后为基数的共有成本、组件成本（固定、按比例，跨两个平台），
// 逐行的恒等式；组件成本不影响别的组件、不影响公账。
func TestSettleDeductions(t *testing.T) {
	rows, componentOf := settleRows()
	items := []Deduction{
		{Name: "增值税", Stage: StageTax, Kind: DeductionPercent, Value: 600},                                // 6%
		{Name: "手续费", Stage: StageTax, Kind: DeductionFixed, Value: 1_000, AccountID: 1, Platform: "pe"},  // 只扣账号 1 手机版
		{Name: "服务器", Stage: StageCost, Kind: DeductionFixed, Value: 10_001},                              // 按税后占比摊
		{Name: "广告", Stage: StageCost, Kind: DeductionPercent, Value: 1000, AccountID: 2, Platform: "pe"}, // 税后的 10%
		{Name: "宣传", Stage: StageCost, Kind: DeductionFixed, Value: 50_000, ComponentID: 100},             // 组件 X
		{Name: "美术", Stage: StageCost, Kind: DeductionPercent, Value: 1000, ComponentID: 300},             // 组件 Z 的 10%
	}
	got, err := Settle(rows, items, SettleOptions{ComponentOf: componentOf})
	if err != nil {
		t.Fatal(err)
	}
	// 税费：6% 以到账为基数；手续费只在账号 1 手机版。
	if got.Rows[0].TaxFen != 61_000 || got.Rows[1].TaxFen != 30_000 || got.Rows[2].TaxFen != 18_000 {
		t.Fatalf("税费：%d %d %d", got.Rows[0].TaxFen, got.Rows[1].TaxFen, got.Rows[2].TaxFen)
	}
	// 服务器 10001 分按税后 939000 : 470000 : 282000 摊（精确值 5553.48、2779.70、1667.82，各自舍入正好 10001）。
	server := []int64{}
	for _, row := range got.Rows {
		for _, a := range row.Amounts {
			if a.Position == 2 {
				server = append(server, a.AmountFen)
			}
		}
	}
	if !reflect.DeepEqual(server, []int64{5553, 2780, 1668}) {
		t.Fatalf("服务器：%v", server)
	}
	// 补差同 Distribute：少了给向下舍入得最多的补，多了从向上舍入得最多的扣，并列按原顺序。
	if got, _ := apportion(10, []int64{1, 1, 1}); !reflect.DeepEqual(got, []int64{4, 3, 3}) {
		t.Fatalf("%v", got)
	}
	if got, _ := apportion(2, []int64{1, 1, 1}); !reflect.DeepEqual(got, []int64{0, 1, 1}) {
		t.Fatalf("%v", got)
	}
	if got, _ := apportion(7, []int64{0, 5, 0}); !reflect.DeepEqual(got, []int64{0, 7, 0}) {
		t.Fatalf("%v", got)
	}
	// 广告 10%：账号 2 税后 282000 → 28200。
	if got.Rows[2].CostFen != 1668+28_200 || got.Rows[0].CostFen != 5553 || got.Rows[1].CostFen != 2780 {
		t.Fatalf("共有成本：%d %d %d", got.Rows[0].CostFen, got.Rows[1].CostFen, got.Rows[2].CostFen)
	}
	// 恒等式：到账 = 税费 + 共有成本 + 组件成本 + 成员应得 + 公账。
	for i, row := range got.Rows {
		if row.BankFen != row.TaxFen+row.CostFen+row.ComponentCostFen+sumFen(row.Dist.Shares)+row.Dist.CompanyFen ||
			row.Dist.DistributableFen-row.ComponentCostFen != sumFen(row.Dist.Shares) {
			t.Fatalf("第 %d 行恒等式：%+v", i, row)
		}
	}
	// 组件 X 的宣传 50000 摊在两个平台的"组件 × 平台"上（按分到的占比），合计正好 50000；X 的成员按比例承担。
	x := got.Rows[0].ComponentCosts[11] + got.Rows[1].ComponentCosts[12]
	if x != 50_000 || got.Components[0].ComponentID != 100 || got.Components[0].CostFen != 50_000 ||
		got.Components[0].AllottedFen != got.Rows[0].Allotted[11]+got.Rows[1].Allotted[12] {
		t.Fatalf("组件 X：%d %+v", x, got.Components)
	}
	for _, sh := range sharesOfListing(got.Rows[0], 11) {
		if sh.Fen*2 != got.Rows[0].Allotted[11]-got.Rows[0].ComponentCosts[11] && sh.Fen*2 != got.Rows[0].Allotted[11]-got.Rows[0].ComponentCosts[11]+1 &&
			sh.Fen*2 != got.Rows[0].Allotted[11]-got.Rows[0].ComponentCosts[11]-1 {
			t.Fatalf("X 的成员各一半：%+v %d %d", sh, got.Rows[0].Allotted[11], got.Rows[0].ComponentCosts[11])
		}
	}
	// 组件 Z 的美术是它分到的 10%。
	if z := got.Rows[2].Allotted[31]; got.Rows[2].ComponentCosts[31] != percentOf(z, 1000) {
		t.Fatalf("组件 Z：%d %d", z, got.Rows[2].ComponentCosts[31])
	}
	// 组件成本不影响别的组件、不影响公账：去掉两项组件成本重算，Y 的成员和各行公账一分不变。
	plain, err := Settle(rows, items[:4], SettleOptions{ComponentOf: componentOf})
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(sharesOfListing(plain.Rows[0], 13), sharesOfListing(got.Rows[0], 13)) {
		t.Fatalf("Y 不该变：%+v / %+v", sharesOfListing(plain.Rows[0], 13), sharesOfListing(got.Rows[0], 13))
	}
	for i := range rows {
		if plain.Rows[i].Dist.CompanyFen != got.Rows[i].Dist.CompanyFen || plain.Rows[i].Allotted[11] != got.Rows[i].Allotted[11] {
			t.Fatalf("第 %d 行公账、分到的不该变", i)
		}
	}
}

// 算不下去的几种：扣完是负数（写明哪一项、哪个账号）；范围是全部的固定金额没有可以摊的；组件成本超过它分到的（写明组件、分到、
// 成本）；组件在要算的行里有作品、这一期分到 0 却设了固定成本。指向不在要算的行里的"账号 × 平台"、在要算的行里没有作品的组件的
// 不扣、不报错（Applied 为假）。预估用的宽松模式不报错，扣到 0 为止、标出来。
func TestSettleDeductionErrors(t *testing.T) {
	rows, componentOf := settleRows()
	var de *DeductionError
	_, err := Settle(rows, []Deduction{{Name: "全扣", Stage: StageTax, Kind: DeductionPercent, Value: 10000},
		{Name: "多一分", Stage: StageCost, Kind: DeductionFixed, Value: 1, AccountID: 2, Platform: "pe"}}, SettleOptions{ComponentOf: componentOf})
	if !errors.As(err, &de) || de.Code != "deduction_exceeds_bank" || de.Name != "多一分" || de.Position != 1 || de.AccountID != 2 || de.Platform != "pe" {
		t.Fatalf("%v %+v", err, de)
	}
	zero := []SettleRow{{AccountID: 1, Platform: "pe", BankFen: 0}, {AccountID: 2, Platform: "pe", BankFen: 0}}
	if _, err := Settle(zero, []Deduction{{Name: "房租", Stage: StageTax, Kind: DeductionFixed, Value: 100}}, SettleOptions{}); !errors.As(err, &de) ||
		de.Code != "deduction_unallocatable" || de.Name != "房租" {
		t.Fatalf("%v", err)
	}
	_, err = Settle(rows, []Deduction{{Name: "宣传", Stage: StageCost, Kind: DeductionFixed, Value: 99_000_000, ComponentID: 100}},
		SettleOptions{ComponentOf: componentOf})
	if !errors.As(err, &de) || de.Code != "component_cost_exceeds" || de.ComponentID != 100 || de.CostFen != 99_000_000 || de.AllottedFen == 0 {
		t.Fatalf("%v %+v", err, de)
	}
	// 组件 100 有作品、到账都是 0（分到 0）：固定成本照样算不下去；它有流水（NoFlow 为假）。
	broke, _ := settleRows()
	broke[0].BankFen, broke[1].BankFen = 0, 0
	if _, err := Settle(broke, []Deduction{{Name: "宣传", Stage: StageCost, Kind: DeductionFixed, Value: 1, ComponentID: 100}},
		SettleOptions{ComponentOf: componentOf}); !errors.As(err, &de) || de.Code != "component_cost_exceeds" || de.AllottedFen != 0 || de.NoFlow {
		t.Fatalf("分到 0：%v %+v", err, de)
	}
	// 组件 100 有作品、这一期一钻流水都没有：一样拒绝，标出 NoFlow，说明里写明没有流水。
	dry, _ := settleRows()
	dry[0].Items[0].Diamonds, dry[1].Items[0].Diamonds = 0, 0
	if _, err := Settle(dry, []Deduction{{Name: "增值税", Stage: StageTax, Kind: DeductionPercent, Value: 600},
		{Name: "宣传", Stage: StageCost, Kind: DeductionFixed, Value: 1000, ComponentID: 100}},
		SettleOptions{ComponentOf: componentOf}); !errors.As(err, &de) || de.Code != "component_cost_exceeds" || !de.NoFlow || de.Position != 1 ||
		!strings.Contains(deductionAPIError(de, nil, map[int64]string{100: "齿轮工坊"}).Message, "组件「齿轮工坊」本期没有流水") {
		t.Fatalf("没有流水：%v %+v", err, de)
	}
	// 指向没在算的：组件 999 在要算的行里没有作品、账号 3 手机版不在要算的行里——不扣、不报错，别的项照扣。
	got, err := Settle(rows, []Deduction{
		{Name: "宣传", Stage: StageCost, Kind: DeductionFixed, Value: 1, ComponentID: 999},
		{Name: "推广", Stage: StageCost, Kind: DeductionFixed, Value: 50_000, AccountID: 3, Platform: "pe"},
		{Name: "推广", Stage: StageTax, Kind: DeductionPercent, Value: 600, AccountID: 3, Platform: "pe"},
		{Name: "增值税", Stage: StageCost, Kind: DeductionPercent, Value: 0},
		{Name: "房租", Stage: StageCost, Kind: DeductionFixed, Value: 100},
	}, SettleOptions{ComponentOf: componentOf})
	if err != nil || !reflect.DeepEqual(got.Applied, []bool{false, false, false, true, true}) || len(got.Components) != 0 {
		t.Fatalf("没在算的：%v %+v", err, got)
	}
	var cost int64
	for _, r := range got.Rows {
		cost += r.CostFen + r.TaxFen + r.ComponentCostFen
	}
	if cost != 100 {
		t.Fatalf("只扣了房租：%d", cost)
	}
	// 一行要算的都没有：全部范围的固定金额也落不到行上，不报错。
	if none, err := Settle(nil, []Deduction{{Name: "房租", Stage: StageTax, Kind: DeductionFixed, Value: 100}}, SettleOptions{}); err != nil ||
		none.Applied[0] {
		t.Fatalf("没有行：%v %+v", err, none)
	}
	// 两项加起来超过：第二项才报。
	if _, err := Settle(rows, []Deduction{{Name: "一", Stage: StageCost, Kind: DeductionPercent, Value: 6000, ComponentID: 100},
		{Name: "二", Stage: StageCost, Kind: DeductionPercent, Value: 5000, ComponentID: 100}}, SettleOptions{ComponentOf: componentOf}); !errors.As(err, &de) ||
		de.Name != "二" {
		t.Fatalf("%v", err)
	}
	lenient, err := Settle(rows, []Deduction{{Name: "全扣", Stage: StageTax, Kind: DeductionPercent, Value: 10000},
		{Name: "多一分", Stage: StageCost, Kind: DeductionFixed, Value: 1, AccountID: 2, Platform: "pe"},
		{Name: "宣传", Stage: StageCost, Kind: DeductionFixed, Value: 1, ComponentID: 100}}, SettleOptions{ComponentOf: componentOf, Lenient: true})
	if err != nil || !lenient.Rows[2].Capped || lenient.Rows[2].NetFen != 0 || !lenient.Components[0].Capped || lenient.Components[0].CostFen != 0 {
		t.Fatalf("宽松：%v %+v", err, lenient)
	}
}

// 扣除项的增改：整表替换、版本、并发保护、校验、审计；组件范围只给登记了比例的组件；和现在一样时不写。
func TestSetDeductions(t *testing.T) {
	w := newWorld(t)
	rec := &auditRecorder{t: t}
	w.svc.Audit = rec.hook
	ctx := context.Background()
	gear := w.component["账号 1/齿轮工坊"]
	items := []Deduction{
		{Name: "增值税", Stage: StageTax, Kind: DeductionPercent, Value: 600},
		{Name: "广告", Stage: StageCost, Kind: DeductionFixed, Value: 500_000, AccountID: w.account["账号 2"], Platform: "pe"},
		{Name: "宣传", Stage: StageCost, Kind: DeductionFixed, Value: 20_000, ComponentID: gear},
		{Name: "增值税", Stage: StageCost, Kind: DeductionPercent, Value: 100}, // 不同阶段可以重名
	}
	pd, err := w.svc.SetDeductions(ctx, w.period.ID, 0, items)
	if err != nil || pd.Revision != 1 || len(pd.Items) != 4 {
		t.Fatalf("%+v %v", pd, err)
	}
	if len(rec.calls) != 1 || !strings.HasPrefix(rec.calls[0], "income.deductions_set|") || !strings.Contains(rec.calls[0], `"revision":1`) {
		t.Fatalf("%v", rec.calls)
	}
	rec.calls = nil
	if _, err := w.svc.SetDeductions(ctx, w.period.ID, 0, items); codeOf(err) != "deductions_stale" {
		t.Fatalf("版本不对：%v", err)
	}
	if pd, err := w.svc.SetDeductions(ctx, w.period.ID, 1, items); err != nil || pd.Revision != 1 || len(rec.calls) != 0 {
		t.Fatalf("一样时不写：%+v %v %v", pd, err, rec.calls)
	}
	for code, bad := range map[string][]Deduction{
		"duplicate_deduction_name": {{Name: "税", Stage: StageTax, Kind: DeductionPercent, Value: 1}, {Name: " 税 ", Stage: StageTax, Kind: DeductionPercent, Value: 2}},
		"bad_deduction_name":       {{Name: strings.Repeat("长", 31), Stage: StageTax, Kind: DeductionPercent, Value: 1}},
		"bad_deduction_stage":      {{Name: "税", Stage: "x", Kind: DeductionPercent, Value: 1}},
		"bad_deduction_kind":       {{Name: "税", Stage: StageTax, Kind: "x", Value: 1}},
		"bad_deduction_value":      {{Name: "税", Stage: StageTax, Kind: DeductionPercent, Value: 10001}},
		"bad_deduction_scope":      {{Name: "税", Stage: StageTax, Kind: DeductionFixed, Value: 1, ComponentID: gear}},
		"component_not_registered": {{Name: "宣传", Stage: StageCost, Kind: DeductionFixed, Value: 1, ComponentID: w.component["账号 2/没登记的作品"]}},
	} {
		if _, err := w.svc.SetDeductions(ctx, w.period.ID, 1, bad); codeOf(err) != code {
			t.Errorf("%s：%v", code, err)
		}
	}
	many := make([]Deduction, MaxDeductions+1)
	for i := range many {
		many[i] = Deduction{Name: "税" + string(rune('A'+i)), Stage: StageTax, Kind: DeductionPercent, Value: 1}
	}
	if _, err := w.svc.SetDeductions(ctx, w.period.ID, 1, many); codeOf(err) != "too_many_deductions" {
		t.Fatalf("%v", err)
	}
	if got, err := w.svc.Deductions(ctx, w.period.ID); err != nil || got.Revision != 1 || !reflect.DeepEqual(got.Items, items) {
		t.Fatalf("没改：%+v %v", got, err)
	}

	// 新建下一期：只抄按比例的（税费、范围不是组件的共有成本）；固定金额、组件成本不抄。
	dec, err := w.svc.CreatePeriod(ctx, 2026, 12, nil)
	if err != nil {
		t.Fatal(err)
	}
	copied, _ := w.svc.Deductions(ctx, dec.ID)
	if want := []Deduction{items[0], items[3]}; copied.Revision != 0 || !reflect.DeepEqual(copied.Items, want) {
		t.Fatalf("抄过来的：%+v", copied)
	}
	if items, from, exists, err := DeductionsFor(ctx, w.conn, 2027, 1); err != nil || exists || from != "2026-12" || len(items) != 2 {
		t.Fatalf("还没建的期：%v %s %v %v", items, from, exists, err)
	}
}

// 计算时扣：定格每一行的税费、共有成本、组件成本和各项；改扣除项不影响已算的结果、标出"计算之后改过"；重新计算才生效；没有扣除项
// 的期和原来一分不差；用了扣除项的期改任何一行的到账，整期算过的行都作废。
func TestCalculateWithDeductions(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pe", 663_432)
	w.setBank("账号 1", "pc", 136_224)
	w.setBank("账号 2", "pe", 528_561)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	before := w.memberTotals(w.detail())
	gear := w.component["账号 1/齿轮工坊"]
	if _, err := w.svc.SetDeductions(ctx, w.period.ID, 0, []Deduction{
		{Name: "增值税", Stage: StageTax, Kind: DeductionPercent, Value: 600},
		{Name: "宣传", Stage: StageCost, Kind: DeductionFixed, Value: 20_000, ComponentID: gear},
	}); err != nil {
		t.Fatal(err)
	}
	d := w.detail()
	if !d.DeductionsChanged || !reflect.DeepEqual(w.memberTotals(d), before) {
		t.Fatalf("改了扣除项、没重算：%v %v", d.DeductionsChanged, w.memberTotals(d))
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	d = w.detail()
	if d.DeductionsChanged {
		t.Fatal("重新计算之后不再标")
	}
	var earned int64
	for _, m := range d.MemberShares {
		earned += m.EarnedFen
	}
	var tax, comp, company int64
	for i, r := range d.Accounts {
		x := d.Extras[i]
		if r.Calculated() {
			tax += *x.TaxFen
			comp += *x.ComponentCostFen
			company += *r.CompanyFen
			if *r.BankAmountFen != *x.TaxFen+*x.CostFen+*r.DistributableFen+*r.CompanyFen {
				t.Fatalf("%s：到账 ≠ 税费 + 共有成本 + 可分配 + 公账：%+v %+v", r.AccountLabel, r, x)
			}
		}
	}
	if tax != 39_806+8_173+31_714 || comp != 20_000 || 663_432+136_224+528_561 != tax+comp+earned+company {
		t.Fatalf("税费 %d、组件成本 %d、应得 %d、公账 %d", tax, comp, earned, company)
	}
	// 组件成本只落在齿轮工坊的人头上：丁（不在齿轮工坊）的应得只因税费变。
	frozen, _ := loadFrozenRows(ctx, w.conn, w.period.ID)
	if items := frozen[accountPlatform{w.account["账号 1"], "pe"}].Items; len(items) != 2 || items[0].Name != "增值税" || items[0].AmountFen != 39_806 ||
		items[1].Name != "宣传" {
		t.Fatalf("定格的：%+v", items)
	}
	// 用了扣除项的期改一行的到账：整期算过的行都作废（回到录了到账、没算），定格的扣除一起清掉，要重新计算。
	w.setBank("账号 1", "pc", 140_000)
	for _, r := range w.detail().Accounts {
		if r.Calculated() {
			t.Fatalf("整期作废：%+v", r)
		}
	}
	if r := w.row(w.detail(), "账号 1", "pe"); *r.BankAmountFen != 663_432 {
		t.Fatalf("别的行到账不动：%+v", r)
	}
	if n := w.count(`SELECT COUNT(*) FROM period_deduction_amounts WHERE period_id = ?`, w.period.ID); n != 0 {
		t.Fatalf("定格的扣除没清：%d", n)
	}
	// 去掉扣除项、重新计算：和一开始一分不差。
	if _, err := w.svc.SetDeductions(ctx, w.period.ID, 1, nil); err != nil {
		t.Fatal(err)
	}
	w.setBank("账号 1", "pc", 136_224)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := w.memberTotals(w.detail()); !reflect.DeepEqual(got, before) {
		t.Fatalf("没有扣除项时：%v want %v", got, before)
	}
	// 算不下去：409，什么都不写。
	if _, err := w.svc.SetDeductions(ctx, w.period.ID, 2, []Deduction{{Name: "宣传", Stage: StageCost, Kind: DeductionFixed,
		Value: 90_000_000, ComponentID: gear}}); err != nil {
		t.Fatal(err)
	}
	_, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if e, ok := apperr.As(err); !ok || e.Code != "component_cost_exceeds" || !strings.Contains(e.Message, "齿轮工坊") {
		t.Fatalf("%v", err)
	}
	if got := w.memberTotals(w.detail()); !reflect.DeepEqual(got, before) {
		t.Fatal("算不下去时不该改")
	}
}

// 分成设置在计算之后变了（比例往回填）：详情标出；重新计算后这个组件的成员拿到应得、公账相应减少、别的组件的人一分不变；标记消失；
// 审计里有前后的差。
func TestSharesBackfilledAfterCalculation(t *testing.T) {
	w := newWorld(t)
	rec := &auditRecorder{t: t}
	ctx := context.Background()
	w.setBank("账号 2", "pe", 528_561)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	d := w.detail()
	if w.check(d, "账号 2", "pe").SharesDrift != nil {
		t.Fatal("比例没变时没有标记")
	}
	before, beforeCompany := w.memberTotals(d), *w.row(d, "账号 2", "pe").CompanyFen
	misc := w.component["账号 2/没登记的作品"]
	if _, err := w.cat.SetShares(ctx, misc, "2026-01-01", []catalog.ShareInput{{MemberID: w.member["甲"], RatioBps: 10000}}, "", nil); err != nil {
		t.Fatal(err)
	}
	d = w.detail()
	if sd := w.check(d, "账号 2", "pe").SharesDrift; sd == nil || sd.Components != 1 || sd.ComponentIDs[0] != misc {
		t.Fatalf("应标出：%+v", sd)
	}
	notes, err := w.svc.PeriodNotes(ctx, "2026-12-07")
	if err != nil || len(notes) != 1 || len(notes[0].SharesChanged) != 1 || notes[0].SharesChanged[0].Components != 1 {
		t.Fatalf("待处理：%+v %v", notes, err)
	}
	w.svc.Audit = rec.hook
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	d = w.detail()
	after := w.memberTotals(d)
	gain := after["甲"]
	if gain <= 0 || *w.row(d, "账号 2", "pe").CompanyFen != beforeCompany-gain || after["乙"] != before["乙"] || after["丙"] != before["丙"] ||
		after["丁"] != before["丁"] {
		t.Fatalf("重新计算：%v → %v，公账 %d → %d", before, after, beforeCompany, *w.row(d, "账号 2", "pe").CompanyFen)
	}
	if w.check(d, "账号 2", "pe").SharesDrift != nil {
		t.Fatal("重算后标记消失")
	}
	if len(rec.calls) != 1 || !strings.Contains(rec.calls[0], `"member_changes":[{"after_fen":`+itoa64(gain)+`,"before_fen":0,"diff_fen":`+itoa64(gain)) {
		t.Fatalf("审计：%v", rec.calls)
	}
}

func itoa64(n int64) string { return new(big.Int).SetInt64(n).String() }
