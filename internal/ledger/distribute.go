package ledger

import (
	"math/big"
	"sort"
)

// Ratio 是一个成员在某个组件上的分成比例。
type Ratio struct {
	MemberID int64
	Bps      int // 万分比
}

// Item 是参与分成的一个"组件 × 平台"（listing）。同一个组件的两个平台在各自的"账号 × 平台"里分别分配，
// 用的是同一套比例。
type Item struct {
	ListingID int64
	Diamonds  int64   // 结算期内的净钻石
	Ratios    []Ratio // 合计应为 10000（不是时的做法见 Distribute）；没有比例 > 0 的不参与分成
}

// Share 是算出来的一笔应得。
type Share struct {
	ListingID int64
	MemberID  int64
	Bps       int
	Fen       int64
}

// Distribution 是一个"账号 × 平台"的分成结果。DistributableFen + CompanyFen 等于到账金额，
// Shares 的金额合计等于 DistributableFen。
//
// Shares 列出参与分成的每一个"组件 × 平台 × 成员"（钻石 > 0、比例 > 0），与金额无关：到账为 0（或不是正数）时
// 也一笔不少，金额都是 0。计算时据此把当时的比例连同应得一起定格下来，以后改到账（包括从 0 改起）才能在定格的
// 数据上重新分配（见 SetBankAmount）。没有参与分成的（没有一件设了比例、钻石都是 0）时 Shares 为空。
type Distribution struct {
	RegisteredDiamonds int64
	DistributableFen   int64
	CompanyFen         int64
	Shares             []Share
}

// Distribute 把一笔到账金额分给成员。公式：
//
//	可分配额 = 到账金额 × 参与分成的钻石 ÷ 全部作品的钻石（四舍五入到分，其余留在公账）
//	每笔精确值 = 可分配额 × 该组件在这个平台的钻石 ÷ 参与分成的钻石 × 成员比例
//
// 每笔先四舍五入到分（恰好一半时进位），再把合计与可分配额的差一分一分补回去，所以各笔之和恒等于可分配额。
// 计算全程用有理数，没有浮点误差。
//
// 补差不按"舍入误差的绝对值"从大到小挑条目加减 1 分：那样不管那一笔当初是向上还是向下舍入的，多发了时可能从
// 一笔本来就向下舍了的里再扣 1 分，使它比精确值少 1 分以上，极端时扣成负数（例如可分配 3 分、精确值 0.6、0.6、0.6、
// 0.6、0.49、0.11：舍入成 1、1、1、1、0、0，多出的 1 分从 0.49 那一笔扣，得 −1 分）；少发了时同理可能给一笔本来就
// 向上舍了的再加 1 分。所以：
//
//   - 多发了，只从向上舍入的条目里扣，"舍入值 − 精确值"大的先扣；
//   - 少发了，只给向下舍入的条目补，"精确值 − 舍入值"大的先补；
//   - 并列时保持原顺序（items 的顺序，同一个 item 里按 Ratios 的顺序），结果是确定的。
//
// 各笔精确值之和恰好等于可分配额，所以这样的候选条目总是够用（多发 k 分时，向上舍入的条目每笔最多多出
// 半分，至少有 2k 笔；少发同理），每一笔最多调 1 分：结果没有负数，每一笔与精确值相差不到 1 分。
//
// 比例不合规的输入（catalog 保证每个组件的比例都大于 0、合计正好 10000，正常不会出现）的做法，目的是
// 不出错、不出负数、各笔之和仍等于可分配额：
//
//   - 比例 ≤ 0 的条目忽略；一个组件没有比例 > 0 的条目时，按没设比例处理（不参与分成，它那部分留在公账）。
//   - 一个组件的比例合计不是 10000 时，这个组件的那一份按各人比例占合计的份额分，即公式里的"成员比例"取
//     "比例 ÷ 该组件比例合计"（合计正好 10000 时就是原公式）。多出或缺少的部分只在这个组件的成员之间
//     按比例摊开，不会挪到别的组件的成员身上；各笔精确值之和仍等于可分配额，上面的补差规则照样成立。
//
// totalDiamonds 是该账号该平台全部作品的净钻石；如果它比参与分成的钻石还小
// （数据缺失），按"全部作品都参与分成"处理。
//
// 参与分成的钻石合计、某个组件的比例合计、各笔应得的合计超出 int64 时（单笔上亿亿，只有数据出了大错才会碰到）不分：
// 整笔留在公账，Shares 为空。计算、改到账用的是会报错的 distribute，碰到这种情况整笔拒绝。
func Distribute(bankFen, totalDiamonds int64, items []Item) Distribution {
	out, err := distribute(bankFen, totalDiamonds, items)
	if err != nil {
		return Distribution{CompanyFen: bankFen}
	}
	return out
}

// distribute 是 Distribute 的实现；合计越界时回答 errOverflow。
func distribute(bankFen, totalDiamonds int64, items []Item) (Distribution, error) {
	type part struct {
		item   Item
		ratios []Ratio // 比例 > 0 的
		bpsSum int64   // 这些比例的合计；合规时是 10000
	}
	var participating []part
	var registered int64
	for _, it := range items {
		if it.Diamonds <= 0 {
			continue
		}
		p := part{item: it}
		for _, r := range it.Ratios {
			if r.Bps > 0 {
				p.ratios = append(p.ratios, r)
				var ok bool
				if p.bpsSum, ok = addInt64(p.bpsSum, int64(r.Bps)); !ok {
					return Distribution{}, errOverflow()
				}
			}
		}
		if len(p.ratios) == 0 {
			continue
		}
		participating = append(participating, p)
		var ok bool
		if registered, ok = addInt64(registered, it.Diamonds); !ok {
			return Distribution{}, errOverflow()
		}
	}
	out := Distribution{RegisteredDiamonds: registered, CompanyFen: bankFen}
	if registered == 0 {
		return out, nil // 没有参与分成的：整笔留在公账
	}
	if bankFen <= 0 {
		// 没有钱可分：参与分成的每一笔照样列出，金额 0（见 Distribution 的注释）。顺序同下面。
		for _, p := range participating {
			for _, r := range p.ratios {
				out.Shares = append(out.Shares, Share{ListingID: p.item.ListingID, MemberID: r.MemberID, Bps: r.Bps})
			}
		}
		return out, nil
	}
	if totalDiamonds < registered {
		totalDiamonds = registered
	}

	distributable := roundHalfUp(new(big.Rat).SetFrac(
		new(big.Int).Mul(big.NewInt(bankFen), big.NewInt(registered)),
		big.NewInt(totalDiamonds),
	))
	out.DistributableFen = distributable
	out.CompanyFen = bankFen - distributable

	type entry struct {
		share Share
		gap   *big.Rat // 四舍五入值 − 精确值：正 = 向上舍入，负 = 向下舍入
	}
	var entries []entry
	var sum int64
	for _, p := range participating {
		for _, r := range p.ratios {
			// 精确值 = distributable × diamonds × bps ÷ (registered × 比例合计)；比例合计合规时就是 10000。
			num := new(big.Int).Mul(big.NewInt(distributable), big.NewInt(p.item.Diamonds))
			num.Mul(num, big.NewInt(int64(r.Bps)))
			den := new(big.Int).Mul(big.NewInt(registered), big.NewInt(p.bpsSum))
			raw := new(big.Rat).SetFrac(num, den)
			fen := roundHalfUp(raw)
			entries = append(entries, entry{
				share: Share{ListingID: p.item.ListingID, MemberID: r.MemberID, Bps: r.Bps, Fen: fen},
				gap:   new(big.Rat).Sub(new(big.Rat).SetInt64(fen), raw),
			})
			var ok bool
			if sum, ok = addInt64(sum, fen); !ok {
				return Distribution{}, errOverflow()
			}
		}
	}

	// 补差：多发了只从向上舍入的里扣，少发了只给向下舍入的补，偏得多的先调，并列保持原顺序。
	if diff := distributable - sum; diff != 0 {
		var candidates []int
		for i, e := range entries {
			if s := e.gap.Sign(); (diff < 0 && s > 0) || (diff > 0 && s < 0) {
				candidates = append(candidates, i)
			}
		}
		sort.SliceStable(candidates, func(a, b int) bool {
			c := entries[candidates[a]].gap.Cmp(entries[candidates[b]].gap)
			if diff < 0 {
				return c > 0 // 向上舍入得多的先扣
			}
			return c < 0 // 向下舍入得多的先补
		})
		step := int64(1)
		if diff < 0 {
			step = -1
		}
		// 候选条目总是够用（见函数注释），每一笔最多调一次。
		for _, i := range candidates {
			if diff == 0 {
				break
			}
			entries[i].share.Fen += step
			diff -= step
		}
	}

	out.Shares = make([]Share, len(entries))
	for i, e := range entries {
		out.Shares[i] = e.share
	}
	return out, nil
}

// ByMember 把一组应得按成员汇总。
func ByMember(shares []Share) map[int64]int64 {
	totals := make(map[int64]int64)
	for _, s := range shares {
		totals[s.MemberID] += s.Fen
	}
	return totals
}

// ByListing 把一组应得按"组件 × 平台"（listing）汇总。
func ByListing(shares []Share) map[int64]int64 {
	totals := make(map[int64]int64)
	for _, s := range shares {
		totals[s.ListingID] += s.Fen
	}
	return totals
}

// roundHalfUp 把有理数四舍五入到整数，恰好一半时远离零。
func roundHalfUp(r *big.Rat) int64 {
	num := new(big.Int).Set(r.Num())
	den := r.Denom()
	neg := num.Sign() < 0
	if neg {
		num.Neg(num)
	}
	// floor((2·num + den) / (2·den))
	num.Mul(num, big.NewInt(2)).Add(num, den)
	q := new(big.Int).Quo(num, new(big.Int).Mul(den, big.NewInt(2)))
	if neg {
		q.Neg(q)
	}
	return q.Int64()
}
