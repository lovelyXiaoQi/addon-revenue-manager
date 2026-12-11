// Package estimate 是收益预估的计算：纯函数，不读库、不调网易。照参考实现（MCDevManager）的模型（常量和出处见 model.go），
// 从一个"网易账号 × 手机版"一段日子里各上架项的净钻石，估网易会给多少（分成、分成返还、模组激励、流水激励、税），以及从已出的
// 结算单反推那个月的生态费率（Reverse）、挑出本期用的费率（PickRate）、按目前的进度外推本期总流水（Project）。
//
// 钱全程用有理数（math/big）算，最后四舍五入到分（恰好一半时远离 0）；各上架项的所得先各自四舍五入，再按 internal/ledger 的
// 补差规矩一分一分补回去，所以各项之和恒等于合计（见 apportion）。1 钻 = 0.01 元 = 1 分。
//
// 和参考实现的公式只有一处不同：反推时从结算单的税前收益里减的是结算单上实际发的畅玩计划收益和激励收益，而不是模型自己估的
// 激励（真机核实过：结算单的 income 含 incentive_income）。
package estimate

import (
	"cmp"
	"math/big"
	"slices"
)

// Item 是一个上架项（组件 × 平台）本期的净钻石。负数按 0 算。
type Item struct {
	ID       int64
	Diamonds int64
}

// Options 是一次预估的参数。
type Options struct {
	EcoPPM   int64 // 生态费率（百万分之），0 ≤ EcoPPM < PPM
	Withhold bool  // 个人代扣代缴（PayTypeWithhold）：估税；别的（企业、个人自备税票、还不知道）不估
}

// ItemResult 是一个上架项的结果。
type ItemResult struct {
	ID           int64
	Diamonds     int64 // 算的时候用的（负数已按 0）
	SharePPM     int64 // 开发者分成比例 s（百万分之）
	IncomeFen    int64 // 所得 dev = D × (1 − e) × (s + (1 − s) × r)，分；各项之和等于 Result.ShareFen
	RebateFen    int64 // 其中分成返还 D × (1 − e) × (1 − s) × r；各项之和等于 Result.RebateFen
	Tier         int   // 模组激励的档位（降档之后；封顶时为 0）
	IncentiveFen int64 // 模组激励（分）
}

// Amounts 是一组税前、税、税后（分）。
type Amounts struct {
	PretaxFen   int64
	TaxFen      int64
	AfterTaxFen int64
}

// Result 是一个"网易账号 × 手机版"的预估。
type Result struct {
	S                  int64 // 本期总流水（钻石）= Σ D_i；也就是流水的分数
	RebatePPM          int64 // 分成返还比例 r（百万分之）
	Items              []ItemResult
	WFen               int64  // 零生态费时的分成 W = Σ D_i × (s_i + (1 − s_i) × r)（分，不含激励）
	ShareFen           int64  // 分成合计 = W × (1 − e)（分，含分成返还）
	RebateFen          int64  // 其中分成返还的部分 = Σ D_i × (1 − e) × (1 − s_i) × r
	TierCounts         [6]int // 模组激励各档（0–5，降档、封顶之后）的作品数；0 档是没有模组激励的
	ModuleIncentiveFen int64  // 模组激励合计
	FlowIncentiveFen   int64  // 流水激励
	Capped             bool   // S ≥ CapDiamonds：没有模组激励、流水激励
	With               Amounts
	Without            Amounts
}

// IncentivesFen 是模型估的激励合计（模组激励 + 流水激励）。
func (r Result) IncentivesFen() int64 { return r.ModuleIncentiveFen + r.FlowIncentiveFen }

// Compute 按模型算一个"网易账号 × 手机版"一段日子的预估。With 含激励、Without 不含（S 在期中还没到 5000 万钻、期末多半会过线
// 时，激励到期末多半拿不到，见 Project）。
func Compute(items []Item, o Options) Result {
	var res Result
	sorted := normalized(items)
	for _, it := range sorted {
		res.S += it.Diamonds
	}
	res.RebatePPM = pick(rebateSteps, res.S, 0)
	res.Capped = res.S >= CapDiamonds
	keep := big.NewRat(PPM-o.EcoPPM, PPM)
	w := new(big.Rat)
	exact := make([]*big.Rat, len(sorted))
	rebates := make([]*big.Rat, len(sorted))
	rebateSum := new(big.Rat)
	var counts [6]int
	for i, it := range sorted {
		s := pick(shareSteps, it.Diamonds, shareTop)
		share := new(big.Rat).Mul(big.NewRat(it.Diamonds, 1), factor(s, res.RebatePPM))
		w.Add(w, share)
		exact[i] = share.Mul(share, keep)
		rest := new(big.Rat).Sub(big.NewRat(1, 1), big.NewRat(s, PPM))
		rebates[i] = rest.Mul(rest, big.NewRat(it.Diamonds*res.RebatePPM, PPM))
		rebates[i].Mul(rebates[i], keep)
		rebateSum.Add(rebateSum, rebates[i])
		tier := int(pick(tierSteps, it.Diamonds, 0))
		for tier > 0 && counts[tier] >= MaxPerTier {
			tier--
		}
		var incentive int64
		if res.Capped {
			tier = 0
		} else {
			incentive = tierFen[tier]
		}
		counts[tier]++
		res.ModuleIncentiveFen += incentive
		res.Items = append(res.Items, ItemResult{ID: it.ID, Diamonds: it.Diamonds, SharePPM: s, Tier: tier, IncentiveFen: incentive})
	}
	if !res.Capped {
		res.FlowIncentiveFen = pick(flowIncentiveSteps, res.S, 0)
	}
	res.WFen = roundFen(w)
	res.ShareFen = roundFen(new(big.Rat).Mul(w, keep))
	for i, fen := range apportion(exact, res.ShareFen) {
		res.Items[i].IncomeFen = fen
	}
	res.RebateFen = roundFen(rebateSum)
	for i, fen := range apportion(rebates, res.RebateFen) {
		res.Items[i].RebateFen = fen
	}
	res.TierCounts = counts
	res.Without = amounts(res.ShareFen, o.Withhold)
	res.With = amounts(res.ShareFen+res.IncentivesFen(), o.Withhold)
	return res
}

// normalized 返回按流水从高到低（一样多按 ID）排好的一份，负数按 0。
func normalized(items []Item) []Item {
	out := make([]Item, len(items))
	for i, it := range items {
		out[i] = Item{ID: it.ID, Diamonds: max(it.Diamonds, 0)}
	}
	slices.SortStableFunc(out, func(a, b Item) int { return cmp.Or(cmp.Compare(b.Diamonds, a.Diamonds), cmp.Compare(a.ID, b.ID)) })
	return out
}

// factor 是 s + (1 − s) × r。
func factor(sPPM, rPPM int64) *big.Rat {
	s := big.NewRat(sPPM, PPM)
	rest := new(big.Rat).Sub(big.NewRat(1, 1), s)
	return s.Add(s, rest.Mul(rest, big.NewRat(rPPM, PPM)))
}

// W 是零生态费时的分成（有理数，分）：Σ D_i × (s_i + (1 − s_i) × r)，r 按 Σ D_i 定。反推用。
func W(items []Item) *big.Rat {
	sorted := normalized(items)
	var s int64
	for _, it := range sorted {
		s += it.Diamonds
	}
	r := pick(rebateSteps, s, 0)
	w := new(big.Rat)
	for _, it := range sorted {
		w.Add(w, new(big.Rat).Mul(big.NewRat(it.Diamonds, 1), factor(pick(shareSteps, it.Diamonds, shareTop), r)))
	}
	return w
}

// amounts 是税前 pretax 的一组：个人代扣代缴才算税。
func amounts(pretax int64, withhold bool) Amounts {
	a := Amounts{PretaxFen: pretax}
	if withhold {
		a.TaxFen = Tax(pretax)
	}
	a.AfterTaxFen = pretax - a.TaxFen
	return a
}

// Tax 是税前 pretaxFen（分）的个人税（参考实现的公式，见 model.go）：不到 800 元 0；不到 4000 元 (T − 800) × 20%；以上 T × 16%。
// 四舍五入到分。
func Tax(pretaxFen int64) int64 {
	switch {
	case pretaxFen < taxFreeFen:
		return 0
	case pretaxFen < taxFlatFen:
		return roundFen(new(big.Rat).Mul(big.NewRat(pretaxFen-taxFreeFen, 1), taxLowRate))
	}
	return roundFen(new(big.Rat).Mul(big.NewRat(pretaxFen, 1), taxHighRate))
}

// roundFen 四舍五入到整数（恰好一半时远离 0）。超出 int64 的不会出现（钻石、比例都有界）。
func roundFen(v *big.Rat) int64 {
	num, den := new(big.Int).Set(v.Num()), v.Denom()
	neg := num.Sign() < 0
	num.Abs(num)
	q, r := new(big.Int).QuoRem(num, den, new(big.Int))
	if r.Lsh(r, 1).Cmp(den) >= 0 {
		q.Add(q, big.NewInt(1))
	}
	if neg {
		q.Neg(q)
	}
	return q.Int64()
}

// apportion 把合计 total（exact 之和四舍五入的结果）分给各项：各项先四舍五入，再照 internal/ledger.Distribute 的补差规矩把差
// 一分一分补回去——多了只从向上舍入的项里扣、"舍入值 − 精确值"大的先扣；少了只给向下舍入的项补、"精确值 − 舍入值"大的先补；
// 并列时按原顺序。每一项最多调 1 分，结果与精确值相差不到 1 分，各项之和恒等于 total。exact 都不是负数。
func apportion(exact []*big.Rat, total int64) []int64 {
	out := make([]int64, len(exact))
	diffs := make([]*big.Rat, len(exact)) // 舍入值 − 精确值
	var sum int64
	for i, v := range exact {
		out[i] = roundFen(v)
		sum += out[i]
		diffs[i] = new(big.Rat).Sub(big.NewRat(out[i], 1), v)
	}
	if sum == total {
		return out
	}
	idx := make([]int, len(exact))
	for i := range idx {
		idx[i] = i
	}
	if sum > total {
		slices.SortStableFunc(idx, func(a, b int) int { return diffs[b].Cmp(diffs[a]) })
		for _, i := range idx {
			if sum == total || diffs[i].Sign() <= 0 {
				break
			}
			out[i]--
			sum--
		}
	} else {
		slices.SortStableFunc(idx, func(a, b int) int { return diffs[a].Cmp(diffs[b]) })
		for _, i := range idx {
			if sum == total || diffs[i].Sign() >= 0 {
				break
			}
			out[i]++
			sum++
		}
	}
	return out
}

// ───── 外推 ─────

// Projection 是"照目前的进度，本期总流水会不会过 CapDiamonds"：只对钻石线性外推，不外推钱。分子、分母是同一批日子：流水齐的
// 那些天的钻石 ÷ 那些天的天数 × 本期总天数。
type Projection struct {
	ElapsedDays int    // 已过的天数：本期到"算到哪天"为止流水齐的天数
	TotalDays   int    // 本期总天数
	Projected   *int64 // 外推的 S；这一期已经结束、或者 ElapsedDays 不到 MinProjectDays 时为 nil（不外推）
	// CrossesCap：现在没过线、外推会过线。为真时本期预估的主数字用不含激励的（到期末多半拿不到激励）。已经结束的期为假：S 就是
	// 最终的数，过没过线看 S 本身（过了线模型里本来就没有激励）。
	CrossesCap bool
}

// Project 外推本期总流水：s 是到"算到哪天"为止的总流水（模型用的 S），good 是其中流水齐的那 elapsed 天的钻石，total 是本期
// 总天数；ended 为真（这一期已经结束）时不外推。
func Project(s, good int64, elapsed, total int, ended bool) Projection {
	p := Projection{ElapsedDays: elapsed, TotalDays: total}
	if ended || elapsed < MinProjectDays || total <= 0 {
		return p
	}
	v := new(big.Int).Mul(big.NewInt(max(good, 0)), big.NewInt(int64(total)))
	v.Quo(v, big.NewInt(int64(elapsed)))
	n := v.Int64()
	if !v.IsInt64() {
		n = 1<<63 - 1
	}
	p.Projected = &n
	p.CrossesCap = s < CapDiamonds && n >= CapDiamonds
	return p
}

// 本期预估的主数字用哪一个（MainOf 的结果）。
const (
	MainWithIncentives    = "with_incentives"
	MainWithoutIncentives = "without_incentives"
)

// MainOf 是主数字用哪一个：外推会过线时不含激励，否则含激励。
func MainOf(p Projection) string {
	if p.CrossesCap {
		return MainWithoutIncentives
	}
	return MainWithIncentives
}

// Main 是 r 里主数字的那一组。
func (r Result) Main(p Projection) Amounts {
	if MainOf(p) == MainWithoutIncentives {
		return r.Without
	}
	return r.With
}

// ───── 反推生态费率 ─────

// Statement 是反推要用的结算单上的三个数（分）和状态。
type Statement struct {
	IncomeFen    int64  // income：税前收益（含激励收益）
	PlayPlanFen  int64  // play_plan_income
	IncentiveFen int64  // incentive_income
	Status       string // 网易的原文；UnusableStatuses 里的不拿来反推
}

// 反推无效的原因。
const (
	ReasonFlowIncomplete = "flow_incomplete" // 那段日子的流水不齐（有没拉全的日子、没裁决的争议，或者还没过完）
	ReasonNoFlow         = "no_flow"         // W 是 0（那段日子没有流水）
	ReasonOutOfRange     = "out_of_range"    // 算出来的费率不在合理区间（MinDerivedPPM～MaxDerivedPPM）里
	ReasonBadStatus      = "bad_status"      // 结算单的状态是 fail、need_modify（金额可能要改），不拿来反推
	// 下面两种由调用方判断（不经过 Reverse）。
	ReasonNoStatement = "no_statement" // 那个月还没有结算单
	ReasonAmbiguous   = "ambiguous"    // 那个月有不止一张结算单，说不准用哪张
)

// Reversal 是一个月的反推：A = income − play_plan_income − incentive_income；W 按那段日子的 D_i 算（不含激励）；e = 1 − A ÷ W。
type Reversal struct {
	AFen   int64
	WFen   int64 // W 四舍五入到分（e 用的是精确值）
	Valid  bool
	Reason string // 无效时的原因（Reason*）；有效时为空
	EcoPPM int64  // 有效时的费率（百万分之，四舍五入）
}

// Reverse 反推一个月的生态费率。complete 是那段日子的流水齐不齐（调用方按 internal/flow 的覆盖判断，并且那段日子已经过完）。
// 结算单的状态不能用、流水不齐时照样给出 A 和 W（给人对照），只是无效；算出来的费率要在 MinDerivedPPM～MaxDerivedPPM 之间（含
// 两端）才有效。
func Reverse(items []Item, complete bool, st Statement) Reversal {
	w := W(items)
	rv := Reversal{AFen: st.IncomeFen - st.PlayPlanFen - st.IncentiveFen, WFen: roundFen(w)}
	switch {
	case UnusableStatuses[st.Status]:
		rv.Reason = ReasonBadStatus
		return rv
	case !complete:
		rv.Reason = ReasonFlowIncomplete
		return rv
	case w.Sign() <= 0:
		rv.Reason = ReasonNoFlow
		return rv
	}
	e := new(big.Rat).Sub(big.NewRat(1, 1), new(big.Rat).Quo(big.NewRat(rv.AFen, 1), w))
	ppm := roundFen(new(big.Rat).Mul(e, big.NewRat(PPM, 1)))
	if e.Sign() <= 0 || e.Cmp(big.NewRat(1, 1)) >= 0 || ppm < MinDerivedPPM || ppm > MaxDerivedPPM {
		rv.Reason = ReasonOutOfRange
		return rv
	}
	rv.Valid, rv.EcoPPM = true, ppm
	return rv
}

// 本期用的费率从哪来（Rate.Source）。
const (
	SourceDerived = "derived" // 从最近一个反推有效的月份来
	SourceDefault = "default" // 反推不出来：DefaultEcoPPM
	SourceManual  = "manual"  // 管理员手动设的
)

// MaxLookback 是往前找几个月的结算单（从最近的月份起）。
const MaxLookback = 3

// Candidate 是往前找时的一个月（最近的在前）。
type Candidate struct {
	Month    string // YYYY-MM
	Window   string // 那个月对的哪段日子：period / natural（见 internal/statements）
	Reversal Reversal
}

// Rate 是本期用的生态费率。
type Rate struct {
	PPM     int64
	Source  string
	Derived *Candidate // Source 为 derived 时：从哪个月反推的
}

// PickRate 挑本期用的费率：管理员手动设了（manualPPM 不为 nil）就用它；否则在最多 MaxLookback 个月里（candidates，最近的在前）
// 找第一个反推有效的；都没有时用 DefaultEcoPPM。
func PickRate(manualPPM *int64, candidates []Candidate) Rate {
	if manualPPM != nil {
		return Rate{PPM: *manualPPM, Source: SourceManual}
	}
	for i, c := range candidates {
		if i >= MaxLookback {
			break
		}
		if c.Reversal.Valid {
			c := c
			return Rate{PPM: c.Reversal.EcoPPM, Source: SourceDerived, Derived: &c}
		}
	}
	return Rate{PPM: DefaultEcoPPM, Source: SourceDefault}
}
