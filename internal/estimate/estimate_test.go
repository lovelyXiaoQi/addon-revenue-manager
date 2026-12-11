package estimate

import (
	"math/big"
	"math/rand/v2"
	"testing"
)

// 算例（编的数）：甲 120 万、乙 30 万、丙 5 万钻，生态费 30%，个人代扣代缴 → 分成 5635.00、模组激励 1000 + 100、
// 流水激励 200、税前 6935.00、税 1109.60、税后 5825.40。
func TestComputeResearchExample(t *testing.T) {
	res := Compute([]Item{{ID: 3, Diamonds: 50_000}, {ID: 1, Diamonds: 1_200_000}, {ID: 2, Diamonds: 300_000}},
		Options{EcoPPM: DefaultEcoPPM, Withhold: true})
	if res.S != 1_550_000 || res.RebatePPM != 0 || res.WFen != 805_000 || res.ShareFen != 563_500 || res.ModuleIncentiveFen != 110_000 ||
		res.FlowIncentiveFen != 20_000 || res.Capped {
		t.Fatalf("%+v", res)
	}
	if res.With != (Amounts{PretaxFen: 693_500, TaxFen: 110_960, AfterTaxFen: 582_540}) {
		t.Fatalf("含激励：%+v", res.With)
	}
	if res.Without != (Amounts{PretaxFen: 563_500, TaxFen: 90_160, AfterTaxFen: 473_340}) {
		t.Fatalf("不含激励：%+v", res.Without)
	}
	want := []ItemResult{
		{ID: 1, Diamonds: 1_200_000, SharePPM: 525_000, IncomeFen: 441_000, Tier: 3, IncentiveFen: 100_000},
		{ID: 2, Diamonds: 300_000, SharePPM: 500_000, IncomeFen: 105_000, Tier: 1, IncentiveFen: 10_000},
		{ID: 3, Diamonds: 50_000, SharePPM: 500_000, IncomeFen: 17_500, Tier: 0, IncentiveFen: 0},
	}
	for i, w := range want {
		if res.Items[i] != w {
			t.Fatalf("第 %d 件：%+v，want %+v", i, res.Items[i], w)
		}
	}
	// 企业（不是个人代扣代缴）不算税。
	company := Compute([]Item{{ID: 1, Diamonds: 1_200_000}, {ID: 2, Diamonds: 300_000}, {ID: 3, Diamonds: 50_000}}, Options{EcoPPM: DefaultEcoPPM})
	if company.With != (Amounts{PretaxFen: 693_500, AfterTaxFen: 693_500}) || company.Without.TaxFen != 0 {
		t.Fatalf("企业：%+v %+v", company.With, company.Without)
	}
}

// 各档的边界：单件的分成比例、模组激励档位；账号的分成返还、流水激励；税。
func TestModelBoundaries(t *testing.T) {
	for d, want := range map[int64]int64{0: 500_000, 999_999: 500_000, 1_000_000: 525_000, 9_999_999: 525_000, 10_000_000: 550_000,
		80_000_000: 550_000} {
		if got := pick(shareSteps, d, shareTop); got != want {
			t.Errorf("分成比例 D=%d：%d，want %d", d, got, want)
		}
	}
	for d, want := range map[int64]int{99_999: 0, 100_000: 1, 499_999: 1, 500_000: 2, 999_999: 2, 1_000_000: 3, 2_999_999: 3, 3_000_000: 4,
		4_999_999: 4, 5_000_000: 5, 49_999_999: 5, 50_000_000: 0} {
		res := Compute([]Item{{ID: 1, Diamonds: d}}, Options{EcoPPM: DefaultEcoPPM})
		if res.Items[0].Tier != want || res.Items[0].IncentiveFen != tierFen[want] {
			t.Errorf("档位 D=%d：%+v，want %d", d, res.Items[0], want)
		}
	}
	for s, want := range map[int64]int64{0: 500_000, 99_999: 500_000, 100_000: 300_000, 299_999: 300_000, 300_000: 200_000,
		499_999: 200_000, 500_000: 100_000, 999_999: 100_000, 1_000_000: 0} {
		if got := Compute([]Item{{ID: 1, Diamonds: s}}, Options{}).RebatePPM; got != want {
			t.Errorf("分成返还 S=%d：%d，want %d", s, got, want)
		}
	}
	for s, want := range map[int64]int64{999_999: 0, 1_000_000: 20_000, 4_999_999: 20_000, 5_000_000: 100_000, 9_999_999: 100_000,
		10_000_000: 0} {
		if got := Compute([]Item{{ID: 1, Diamonds: s}}, Options{}).FlowIncentiveFen; got != want {
			t.Errorf("流水激励 S=%d：%d，want %d", s, got, want)
		}
	}
	for pretax, want := range map[int64]int64{0: 0, 79_999: 0, 80_000: 0, 80_004: 1, 80_002: 0, 100_000: 4_000, 399_999: 64_000,
		400_000: 64_000, 693_500: 110_960, 1_000_003: 160_000} {
		if got := Tax(pretax); got != want {
			t.Errorf("税 %d：%d，want %d", pretax, got, want)
		}
	}
	// 分成返还：S 不到 10 万钻时 r = 50%，所得 = D × (1 − e) × (s + (1 − s) × r) = 80000 × 0.7 × 0.75 = 42000。
	small := Compute([]Item{{ID: 1, Diamonds: 80_000}}, Options{EcoPPM: DefaultEcoPPM})
	if small.RebatePPM != 500_000 || small.WFen != 60_000 || small.ShareFen != 42_000 || small.With.PretaxFen != 42_000 {
		t.Fatalf("%+v", small)
	}
	// 其中返还 = 80000 × 0.7 × (1 − 0.5) × 0.5 = 14000，不含返还的分成 28000；各档作品数。
	if small.RebateFen != 14_000 || small.Items[0].RebateFen != 14_000 || small.TierCounts != [6]int{1, 0, 0, 0, 0, 0} {
		t.Fatalf("%+v", small)
	}
}

// 每档最多 3 件：按流水从高到低，满了的降一档，直到有空位或为 0。
func TestTierDowngrade(t *testing.T) {
	var items []Item
	for i := range 7 {
		items = append(items, Item{ID: int64(i + 1), Diamonds: 150_000})
	}
	res := Compute(items, Options{EcoPPM: DefaultEcoPPM})
	tiers := ""
	for _, it := range res.Items {
		tiers += string(rune('0' + it.Tier))
	}
	if tiers != "1110000" || res.ModuleIncentiveFen != 30_000 {
		t.Fatalf("%s %d", tiers, res.ModuleIncentiveFen)
	}
	// 档 4 有 5 件：前 3 件档 4，后 2 件降到档 3；原本就在档 3 的两件排在它们后面：第一件占档 3 最后一个空位，第二件降到档 2。
	items = []Item{{1, 3_500_000}, {2, 3_400_000}, {3, 3_300_000}, {4, 3_200_000}, {5, 3_100_000}, {6, 2_000_000}, {7, 1_500_000}}
	res = Compute(items, Options{EcoPPM: DefaultEcoPPM})
	tiers = ""
	for _, it := range res.Items {
		tiers += string(rune('0' + it.Tier))
	}
	if tiers != "4443332" {
		t.Fatalf("%s", tiers)
	}
	if res.ModuleIncentiveFen != 3*300_000+3*100_000+50_000 {
		t.Fatalf("%d", res.ModuleIncentiveFen)
	}
}

// 5000 万钻封顶：S 刚好到线时没有模组激励和流水激励；差一钻时照算。
func TestCap(t *testing.T) {
	below := Compute([]Item{{1, 49_999_999 - 2_000_000}, {2, 2_000_000}}, Options{EcoPPM: DefaultEcoPPM})
	if below.S != 49_999_999 || below.Capped || below.ModuleIncentiveFen != 500_000+100_000 || below.FlowIncentiveFen != 0 {
		t.Fatalf("线下：%+v", below)
	}
	if below.With.PretaxFen != below.ShareFen+600_000 || below.Without.PretaxFen != below.ShareFen {
		t.Fatalf("%+v %+v", below.With, below.Without)
	}
	at := Compute([]Item{{1, 48_000_000}, {2, 2_000_000}}, Options{EcoPPM: DefaultEcoPPM})
	if at.S != 50_000_000 || !at.Capped || at.ModuleIncentiveFen != 0 || at.FlowIncentiveFen != 0 || at.With != at.Without {
		t.Fatalf("到线：%+v", at)
	}
	for _, it := range at.Items {
		if it.Tier != 0 || it.IncentiveFen != 0 {
			t.Fatalf("%+v", it)
		}
	}
	// 单件到 5000 万钻：这件本身档 0；账号也封顶。
	big1 := Compute([]Item{{1, 60_000_000}}, Options{EcoPPM: 350_000})
	if big1.WFen != 33_000_000 || big1.ShareFen != 21_450_000 || big1.With.PretaxFen != 21_450_000 {
		t.Fatalf("%+v", big1)
	}
}

// 取整与合计：各项所得之和恒等于分成合计，每一项与精确值相差不到 1 分；负的流水按 0。
func TestRoundingSumsMatch(t *testing.T) {
	r := rand.New(rand.NewPCG(20261209, 1))
	for i := range 800 {
		var items []Item
		for j := range 1 + r.IntN(12) {
			items = append(items, Item{ID: int64(j + 1), Diamonds: r.Int64N(3_000_000) - 1000})
		}
		e := r.Int64N(PPM)
		res := Compute(items, Options{EcoPPM: e, Withhold: r.IntN(2) == 0})
		var sum int64
		for _, it := range res.Items {
			sum += it.IncomeFen
			exact := new(big.Rat).Mul(big.NewRat(it.Diamonds, 1), factor(it.SharePPM, res.RebatePPM))
			exact.Mul(exact, big.NewRat(PPM-e, PPM))
			diff := new(big.Rat).Sub(big.NewRat(it.IncomeFen, 1), exact)
			if diff.Abs(diff).Cmp(big.NewRat(1, 1)) >= 0 || it.IncomeFen < 0 {
				t.Fatalf("第 %d 次：%+v 精确值 %s", i, it, exact.FloatString(4))
			}
		}
		if sum != res.ShareFen {
			t.Fatalf("第 %d 次：各项之和 %d ≠ 合计 %d", i, sum, res.ShareFen)
		}
		if res.With.PretaxFen != res.ShareFen+res.IncentivesFen() || res.With.AfterTaxFen != res.With.PretaxFen-res.With.TaxFen {
			t.Fatalf("第 %d 次：%+v", i, res)
		}
	}
	// 三件各 1 钻（分成返还 50%，系数 0.75）、费率 33.3333%：精确值各 0.50000025 分，各自舍入成 1、合计却是 2 分，多出的 1 分
	// 从并列的第一件扣。
	res := Compute([]Item{{1, 1}, {2, 1}, {3, 1}}, Options{EcoPPM: 333_333})
	if res.ShareFen != 2 || res.Items[0].IncomeFen != 0 || res.Items[1].IncomeFen != 1 || res.Items[2].IncomeFen != 1 {
		t.Fatalf("%+v", res)
	}
	if neg := Compute([]Item{{1, -500}, {2, 1000}}, Options{}); neg.S != 1000 || neg.Items[1].Diamonds != 0 {
		t.Fatalf("%+v", neg)
	}
}

// 反推：A = income − play_plan_income − incentive_income；W 按那段日子的 D_i 算；e = 1 − A ÷ W。
func TestReverse(t *testing.T) {
	items := []Item{{1, 1_200_000}} // W = 1200000 × 0.525 = 630000 分
	// 有效：含畅玩计划和激励的月份，减的是结算单上的两项。
	rv := Reverse(items, true, Statement{IncomeFen: 450_000, PlayPlanFen: 10_500, IncentiveFen: 30_000})
	if !rv.Valid || rv.AFen != 409_500 || rv.WFen != 630_000 || rv.EcoPPM != 350_000 || rv.Reason != "" {
		t.Fatalf("%+v", rv)
	}
	// 流水不齐：照样给出 A、W，无效。
	if rv := Reverse(items, false, Statement{IncomeFen: 409_500}); rv.Valid || rv.Reason != ReasonFlowIncomplete || rv.AFen != 409_500 ||
		rv.WFen != 630_000 {
		t.Fatalf("%+v", rv)
	}
	// W 为 0。
	if rv := Reverse(nil, true, Statement{IncomeFen: 1}); rv.Valid || rv.Reason != ReasonNoFlow {
		t.Fatalf("%+v", rv)
	}
	if rv := Reverse([]Item{{1, 0}, {2, -10}}, true, Statement{IncomeFen: 1}); rv.Valid || rv.Reason != ReasonNoFlow {
		t.Fatalf("%+v", rv)
	}
	// 不在合理区间（15%～50%，含两端）：A ≥ W（e ≤ 0）、A ≤ 0（e ≥ 1）、e 是 14.9999% 或 50.0001% 这种的都无效。W = 630000：
	// e = 15% 时 A = 535500，e = 50% 时 A = 315000。
	for _, income := range []int64{630_000, 700_000, 0, -5, 535_501, 314_999, 600_000, 100_000} {
		if rv := Reverse(items, true, Statement{IncomeFen: income}); rv.Valid || rv.Reason != ReasonOutOfRange {
			t.Fatalf("income %d：%+v", income, rv)
		}
	}
	for income, want := range map[int64]int64{535_500: 150_000, 315_000: 500_000} {
		if rv := Reverse(items, true, Statement{IncomeFen: income}); !rv.Valid || rv.EcoPPM != want {
			t.Fatalf("边界 income %d：%+v", income, rv)
		}
	}
	// 结算单的状态是 fail、need_modify 的不用（金额可能要改）；别的状态照用。
	for status, valid := range map[string]bool{"fail": false, "need_modify": false, "pay_success": true, "applying": true, "pay_fail": true,
		"init": true, "some_new": true} {
		rv := Reverse(items, true, Statement{IncomeFen: 450_000, PlayPlanFen: 10_500, IncentiveFen: 30_000, Status: status})
		if rv.Valid != valid || (!valid && (rv.Reason != ReasonBadStatus || rv.AFen != 409_500 || rv.WFen != 630_000)) {
			t.Fatalf("状态 %s：%+v", status, rv)
		}
	}
	// 分成返还也算进 W（小账号）：80000 钻 → W = 80000 × 0.75 = 60000；A = 42000 → e = 30%。
	if rv := Reverse([]Item{{1, 80_000}}, true, Statement{IncomeFen: 42_000}); !rv.Valid || rv.EcoPPM != 300_000 {
		t.Fatalf("%+v", rv)
	}
}

// 本期用的费率：手动设了用手动的；否则最近的月份起往前找第一个反推有效的（最多 3 个月）；都没有时 30%。
func TestPickRate(t *testing.T) {
	valid := func(ppm int64) Reversal { return Reversal{Valid: true, EcoPPM: ppm, AFen: 1, WFen: 2} }
	bad := Reversal{Reason: ReasonFlowIncomplete}
	cands := []Candidate{{Month: "2026-11", Window: "period", Reversal: bad}, {Month: "2026-10", Window: "period", Reversal: valid(352_000)},
		{Month: "2026-09", Window: "period", Reversal: valid(340_000)}}
	r := PickRate(nil, cands)
	if r.Source != SourceDerived || r.PPM != 352_000 || r.Derived == nil || r.Derived.Month != "2026-10" || r.Derived.Window != "period" {
		t.Fatalf("%+v", r)
	}
	manual := int64(280_000)
	if r := PickRate(&manual, cands); r.Source != SourceManual || r.PPM != 280_000 || r.Derived != nil {
		t.Fatalf("%+v", r)
	}
	far := []Candidate{{Month: "2026-11", Reversal: bad}, {Month: "2026-10", Reversal: bad}, {Month: "2026-09", Reversal: bad},
		{Month: "2026-08", Reversal: valid(330_000)}}
	if r := PickRate(nil, far); r.Source != SourceDefault || r.PPM != DefaultEcoPPM || r.Derived != nil {
		t.Fatalf("只往前找 3 个月：%+v", r)
	}
	if r := PickRate(nil, nil); r.Source != SourceDefault || r.PPM != DefaultEcoPPM {
		t.Fatalf("%+v", r)
	}
}

// 外推：只对钻石线性外推，分子分母是同一批日子（流水齐的那些天）；已过的天数不到 3 天不外推；已经结束的期不外推；现在没过线、
// 外推会过线时主数字不含激励。
func TestProjection(t *testing.T) {
	p := Project(30_000_000, 30_000_000, 15, 31, false) // 62,000,000
	if p.Projected == nil || *p.Projected != 62_000_000 || !p.CrossesCap || MainOf(p) != MainWithoutIncentives {
		t.Fatalf("%+v", p)
	}
	p = Project(20_000_000, 20_000_000, 15, 31, false) // 41,333,333
	if p.Projected == nil || *p.Projected != 41_333_333 || p.CrossesCap || MainOf(p) != MainWithIncentives {
		t.Fatalf("%+v", p)
	}
	if p := Project(49_000_000, 49_000_000, 2, 31, false); p.Projected != nil || p.CrossesCap || MainOf(p) != MainWithIncentives {
		t.Fatalf("不到 3 天不外推：%+v", p)
	}
	if p := Project(30_000_000, 30_000_000, 3, 5, false); p.Projected == nil || *p.Projected != 50_000_000 || !p.CrossesCap {
		t.Fatalf("外推刚好到线：%+v", p)
	}
	if p := Project(29_999_999, 29_999_999, 3, 5, false); p.CrossesCap {
		t.Fatalf("外推差一点：%+v", p)
	}
	if p := Project(50_000_000, 50_000_000, 10, 31, false); p.CrossesCap {
		t.Fatalf("已经过线不算'会过线'：%+v", p)
	}
	// 不齐的日子：钻石和天数都不算它们。S 4000 万，其中齐的 22 天里 3000 万 → 3000 万 ÷ 22 × 31 = 42,272,727，不过线
	// （只扣天数、不扣钻石会是 5636 万、误判成过线）。
	if p := Project(40_000_000, 30_000_000, 22, 31, false); p.Projected == nil || *p.Projected != 42_272_727 || p.CrossesCap {
		t.Fatalf("不齐的日子：%+v", p)
	}
	// 已经结束的期（评审 L1 的例子：4700 万钻、缺 3 天）：不外推，主数字含激励。
	if p := Project(47_000_000, 40_000_000, 28, 31, true); p.Projected != nil || p.CrossesCap || MainOf(p) != MainWithIncentives ||
		p.ElapsedDays != 28 {
		t.Fatalf("已经结束：%+v", p)
	}
	// 主数字跟着走：期中没过线、外推过线时用不含激励的那组。
	res := Compute([]Item{{1, 30_000_000}}, Options{EcoPPM: DefaultEcoPPM, Withhold: true})
	if res.Capped || res.IncentivesFen() == 0 {
		t.Fatalf("%+v", res)
	}
	if got := res.Main(Project(res.S, res.S, 15, 31, false)); got != res.Without {
		t.Fatalf("%+v", got)
	}
	if got := res.Main(Project(res.S, res.S, 28, 31, false)); got != res.With {
		t.Fatalf("%+v", got)
	}
	if got := res.Main(Project(res.S, res.S, 15, 31, true)); got != res.With {
		t.Fatalf("结束了的期：%+v", got)
	}
}
