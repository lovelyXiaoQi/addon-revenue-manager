package ledger

import (
	"math/big"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
)

func TestSettlementDay(t *testing.T) {
	cases := []struct{ year, month, want int }{
		{2026, 1, 22}, {2026, 2, 19}, {2026, 4, 21}, {2026, 11, 21}, {2026, 12, 22},
		{2028, 2, 20}, // 闰年 2 月 29 天
	}
	for _, c := range cases {
		if got := SettlementDay(c.year, c.month); got != c.want {
			t.Errorf("SettlementDay(%d, %d) = %d, want %d", c.year, c.month, got, c.want)
		}
	}
}

func TestPeriodRange(t *testing.T) {
	cases := []struct {
		year, month int
		start, end  string
	}{
		{2026, 11, "2026-10-23", "2026-11-21"},
		{2026, 3, "2026-02-20", "2026-03-22"},  // 旧脚本的例子：2 月 28 天 → 19 日结算，次日 20 日起
		{2026, 1, "2025-12-23", "2026-01-22"},  // 跨年
		{2028, 3, "2028-02-21", "2028-03-22"},  // 闰年
		{2026, 12, "2026-11-22", "2026-12-22"}, // 与 11 月的结束日首尾相接
	}
	for _, c := range cases {
		start, end := PeriodRange(c.year, c.month)
		if string(start) != c.start || string(end) != c.end {
			t.Errorf("PeriodRange(%d, %d) = %s ~ %s, want %s ~ %s", c.year, c.month, start, end, c.start, c.end)
		}
	}
}

func TestPeriodsAreContiguous(t *testing.T) {
	year, month := 2025, 1
	_, prevEnd := PeriodRange(year, month)
	for i := 0; i < 48; i++ {
		month++
		if month == 13 {
			year, month = year+1, 1
		}
		start, end := PeriodRange(year, month)
		if start != prevEnd.AddDays(1) {
			t.Fatalf("%d-%02d 的开始 %s 没有紧接上一期的结束 %s", year, month, start, prevEnd)
		}
		prevEnd = end
	}
}

func sumShares(shares []Share) int64 {
	var s int64
	for _, sh := range shares {
		s += sh.Fen
	}
	return s
}

func TestDistributeMatchesHandCalculation(t *testing.T) {
	// 账号 2 · PE 的例子：全部作品 1,601,700 钻石，其中参与分成 1,511,200，到账 5285.61 元。
	items := []Item{
		{ListingID: 1, Diamonds: 986300, Ratios: []Ratio{{MemberID: 2, Bps: 6000}, {MemberID: 4, Bps: 4000}}},
		{ListingID: 2, Diamonds: 524900, Ratios: []Ratio{{MemberID: 3, Bps: 10000}}},
	}
	d := Distribute(528561, 1601700, items)
	if d.RegisteredDiamonds != 1511200 {
		t.Fatalf("RegisteredDiamonds = %d", d.RegisteredDiamonds)
	}
	if d.DistributableFen != 498696 || d.CompanyFen != 29865 {
		t.Fatalf("可分配 %d，公账 %d；应为 498696 / 29865", d.DistributableFen, d.CompanyFen)
	}
	if got := sumShares(d.Shares); got != d.DistributableFen {
		t.Fatalf("各笔合计 %d ≠ 可分配 %d", got, d.DistributableFen)
	}
	byListing := ByListing(d.Shares)
	if byListing[1] != 325479 || byListing[2] != 173217 {
		t.Fatalf("按组件 × 平台: %v", byListing)
	}
	byMember := ByMember(d.Shares)
	// 第 1 行的 3254.79 元按 60/40 分：1952.874 → 1952.87，1301.916 → 1301.92
	if byMember[2] != 195287 || byMember[4] != 130192 || byMember[3] != 173217 {
		t.Fatalf("按成员: %v", byMember)
	}
}

func TestDistributeWholeAmountWhenEverythingIsRegistered(t *testing.T) {
	items := []Item{{ListingID: 1, Diamonds: 412800, Ratios: []Ratio{{1, 4000}, {2, 4000}, {3, 2000}}}}
	d := Distribute(136224, 412800, items)
	if d.DistributableFen != 136224 || d.CompanyFen != 0 {
		t.Fatalf("可分配 %d，公账 %d", d.DistributableFen, d.CompanyFen)
	}
	if got := sumShares(d.Shares); got != 136224 {
		t.Fatalf("合计 %d", got)
	}
}

func TestDistributeFixesRoundingSoSharesAddUp(t *testing.T) {
	// 100 分三人平分：每人 33.33… → 33，差的 1 分要补给其中一人。
	items := []Item{{ListingID: 1, Diamonds: 300, Ratios: []Ratio{{1, 3333}, {2, 3333}, {3, 3334}}}}
	d := Distribute(100, 300, items)
	if got := sumShares(d.Shares); got != 100 {
		t.Fatalf("合计 %d，应为 100", got)
	}
	for _, s := range d.Shares {
		if s.Fen < 33 || s.Fen > 34 {
			t.Fatalf("成员 %d 分到 %d，偏离太多", s.MemberID, s.Fen)
		}
	}
}

func TestDistributeRoundingGoesToLargestError(t *testing.T) {
	// 可分配 10 分，三个组件各 1 钻、各归一人：每人 3.33… → 3，合计 9，差 1 分。
	// 三笔都是向下舍入、少得一样多，按原顺序补给第一笔。
	items := []Item{
		{ListingID: 1, Diamonds: 1, Ratios: []Ratio{{1, 10000}}},
		{ListingID: 2, Diamonds: 1, Ratios: []Ratio{{2, 10000}}},
		{ListingID: 3, Diamonds: 1, Ratios: []Ratio{{3, 10000}}},
	}
	d := Distribute(10, 3, items)
	got := []int64{d.Shares[0].Fen, d.Shares[1].Fen, d.Shares[2].Fen}
	if got[0] != 4 || got[1] != 3 || got[2] != 3 {
		t.Fatalf("got %v, want [4 3 3]", got)
	}
}

func TestDistributeSkipsUnregisteredAndEmpty(t *testing.T) {
	items := []Item{
		{ListingID: 1, Diamonds: 600, Ratios: []Ratio{{1, 10000}}},
		{ListingID: 2, Diamonds: 400},                            // 没设比例：不参与
		{ListingID: 3, Diamonds: 0, Ratios: []Ratio{{2, 10000}}}, // 没有流水：不参与
	}
	d := Distribute(1000, 1000, items)
	if d.RegisteredDiamonds != 600 || d.DistributableFen != 600 || d.CompanyFen != 400 {
		t.Fatalf("%+v", d)
	}
	if len(d.Shares) != 1 || d.Shares[0].MemberID != 1 || d.Shares[0].Fen != 600 {
		t.Fatalf("Shares = %+v", d.Shares)
	}
}

func TestDistributeNothingToShare(t *testing.T) {
	items := []Item{{ListingID: 1, Diamonds: 100, Ratios: []Ratio{{1, 10000}}}}
	// 到账为 0：没有钱可分，但参与分成的每一笔照样列出、金额 0——计算时据此把比例定格下来，以后改成别的金额才能
	// 在定格的数据上重新分配。
	if d := Distribute(0, 100, items); d.DistributableFen != 0 || d.CompanyFen != 0 ||
		!reflect.DeepEqual(d.Shares, []Share{{ListingID: 1, MemberID: 1, Bps: 10000}}) {
		t.Errorf("到账为 0: %+v", d)
	}
	// 没有参与分成的：整笔留在公账，一笔应得都没有。
	if d := Distribute(500, 100, nil); d.DistributableFen != 0 || d.CompanyFen != 500 || len(d.Shares) != 0 {
		t.Errorf("没有参与分成的: %+v", d)
	}
}

func TestDistributeToleratesTotalSmallerThanRegistered(t *testing.T) {
	items := []Item{{ListingID: 1, Diamonds: 1000, Ratios: []Ratio{{1, 10000}}}}
	d := Distribute(999, 10, items) // 全量数字缺失或偏小
	if d.DistributableFen != 999 || d.CompanyFen != 0 {
		t.Fatalf("%+v", d)
	}
}

// fens 取出各笔金额，方便整体比较。
func fens(shares []Share) []int64 {
	out := make([]int64, len(shares))
	for i, s := range shares {
		out[i] = s.Fen
	}
	return out
}

// oneEach 给每个钻石数建一个组件，各归一人（成员 ID 与组件 ID 相同），比例 100%。
func oneEach(diamonds ...int64) []Item {
	var items []Item
	for i, d := range diamonds {
		items = append(items, Item{ListingID: int64(i + 1), Diamonds: d, Ratios: []Ratio{{MemberID: int64(i + 1), Bps: 10000}}})
	}
	return items
}

func TestDistributeNeverGoesNegative(t *testing.T) {
	// 按"误差绝对值"补差的反例：可分配 3 分，精确值 0.6、0.6、0.6、0.6、0.49、0.11，舍入成 1、1、1、1、0、0，多出 1 分。
	// 按误差绝对值会挑中 0.49 那一笔，扣成 −1 分；这里只从向上舍入的 0.6 里扣，并列取第一笔。
	d := Distribute(3, 300, oneEach(60, 60, 60, 60, 49, 11))
	if d.DistributableFen != 3 || d.CompanyFen != 0 {
		t.Fatalf("%+v", d)
	}
	if got := fens(d.Shares); !slices.Equal(got, []int64{0, 1, 1, 1, 0, 0}) {
		t.Fatalf("got %v, want [0 1 1 1 0 0]", got)
	}
}

func TestDistributeOverpaidTakesFromRoundedUpOnly(t *testing.T) {
	// 可分配 10 分，七个组件各归一人，精确值 = 钻石 ÷ 100：
	//   1.45  1.50  0.60  0.70  0.65  0.55  4.55
	//   → 1    2     1     1     1     1     5     合计 12，多出 2 分。
	// 只从向上舍入的里扣，多得最多的先扣：1.50（多 0.50），然后 0.55 与 4.55 并列（多 0.45）取前面的 0.55。
	// 1.45 是向下舍入的，不动（按误差绝对值会扣它，扣成 0，比精确值少 1.45 分）。
	d := Distribute(10, 1000, oneEach(145, 150, 60, 70, 65, 55, 455))
	if d.DistributableFen != 10 {
		t.Fatalf("%+v", d)
	}
	if got := fens(d.Shares); !slices.Equal(got, []int64{1, 1, 1, 1, 1, 0, 5}) {
		t.Fatalf("got %v, want [1 1 1 1 1 0 5]", got)
	}
}

func TestDistributeUnderpaidGivesToRoundedDownOnly(t *testing.T) {
	// 可分配 10 分，一个组件八个成员，精确值 = 比例 ÷ 1000：
	//   1.50  1.45  0.40  2.30  0.45  0.35  0.25  3.30
	//   → 2    1     0     2     0     0     0     3     合计 8，少了 2 分。
	// 只给向下舍入的补，少得最多的先补：1.45 与 0.45 并列（少 0.45），两笔各补 1 分；0.40 那一笔轮不到。
	// 1.50 是向上舍入的，不动（按误差绝对值会先补它，补成 3，比精确值多 1.5 分）。
	ratios := []Ratio{{1, 1500}, {2, 1450}, {3, 400}, {4, 2300}, {5, 450}, {6, 350}, {7, 250}, {8, 3300}}
	d := Distribute(10, 5, []Item{{ListingID: 1, Diamonds: 5, Ratios: ratios}})
	if d.DistributableFen != 10 {
		t.Fatalf("%+v", d)
	}
	if got := fens(d.Shares); !slices.Equal(got, []int64{2, 2, 0, 2, 1, 0, 0, 3}) {
		t.Fatalf("got %v, want [2 2 0 2 1 0 0 3]", got)
	}
}

func TestDistributeRatiosNotSummingTo10000(t *testing.T) {
	// 组件 1 的比例合计只有 9000、组件 2 的是 12000（catalog 不允许，这里只看函数怎么兜底）：
	// 每个组件的那一份 300 分仍只在它自己的成员之间按比例分，组件 3 的成员照样拿满 300。
	items := []Item{
		{ListingID: 1, Diamonds: 100, Ratios: []Ratio{{1, 6000}, {2, 3000}}},
		{ListingID: 2, Diamonds: 100, Ratios: []Ratio{{3, 8000}, {4, 4000}}},
		{ListingID: 3, Diamonds: 100, Ratios: []Ratio{{5, 10000}}},
	}
	d := Distribute(900, 300, items)
	if d.DistributableFen != 900 || !slices.Equal(fens(d.Shares), []int64{200, 100, 200, 100, 300}) {
		t.Fatalf("%+v", d)
	}

	// 合计远超 10000、到账只有 2 分：精确值 1.993… 和 0.006…，不会出负数（按误差绝对值补差时这里会给第二个人 −2 分）。
	d = Distribute(2, 1, []Item{{ListingID: 1, Diamonds: 1, Ratios: []Ratio{{1, 30000}, {2, 100}}}})
	if d.DistributableFen != 2 || !slices.Equal(fens(d.Shares), []int64{2, 0}) {
		t.Fatalf("%+v", d)
	}

	// 比例 ≤ 0 的条目忽略；组件 2 一条正比例都没有，按没设比例处理，它那部分留在公账。
	d = Distribute(1000, 200, []Item{
		{ListingID: 1, Diamonds: 100, Ratios: []Ratio{{1, 10000}, {2, 0}, {3, -5000}}},
		{ListingID: 2, Diamonds: 100, Ratios: []Ratio{{4, 0}, {5, -10000}}},
	})
	if d.RegisteredDiamonds != 100 || d.DistributableFen != 500 || d.CompanyFen != 500 ||
		len(d.Shares) != 1 || d.Shares[0] != (Share{ListingID: 1, MemberID: 1, Bps: 10000, Fen: 500}) {
		t.Fatalf("%+v", d)
	}
}

// TestDistributeProperties 用固定种子的随机输入检查：参与分成的每一笔都在、按顺序（到账为 0 时也在，金额 0）；
// 没有负数；各笔之和等于可分配额；每一笔与它的精确值相差不到 1 分；同样的输入两次结果相同。输入跨几个量级（条目数、成员数、钻石数、到账金额），含到账极小、
// 钻石为 0、没设比例、只有一个成员、很多成员，偶尔还有比例合计不是 10000 或比例 ≤ 0 的
// （精确值按 Distribute 注释里的做法算：比例取"比例 ÷ 该组件正比例的合计"）。
func TestDistributeProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 7))
	// spread 返回 [0, 10^(e+1)) 里的数，e 在 0..maxExp 里随机挑，所以各个量级都会出现。
	spread := func(maxExp int) int64 {
		limit := int64(10)
		for range rng.IntN(maxExp + 1) {
			limit *= 10
		}
		return rng.Int64N(limit)
	}
	invalid := 0
	randomRatios := func() []Ratio {
		n := 1 + rng.IntN(5)
		switch rng.IntN(10) {
		case 0:
			n = 1
		case 1:
			n = 20 + rng.IntN(41) // 很多成员
		}
		members := rng.Perm(100)[:n]
		out := make([]Ratio, n)
		if rng.IntN(15) == 0 {
			invalid++
			for i, m := range members {
				out[i] = Ratio{MemberID: int64(m + 1), Bps: rng.IntN(20001) - 2000}
			}
			return out
		}
		// 把 10000 随机切成 n 份正整数。
		seen := map[int]bool{}
		var cuts []int
		for len(cuts) < n-1 {
			if c := 1 + rng.IntN(9999); !seen[c] {
				seen[c] = true
				cuts = append(cuts, c)
			}
		}
		slices.Sort(cuts)
		cuts = append(cuts, 10000)
		prev := 0
		for i, m := range members {
			out[i] = Ratio{MemberID: int64(m + 1), Bps: cuts[i] - prev}
			prev = cuts[i]
		}
		return out
	}
	positive := func(rs []Ratio) (pos []Ratio, sum int64) {
		for _, r := range rs {
			if r.Bps > 0 {
				pos = append(pos, r)
				sum += int64(r.Bps)
			}
		}
		return pos, sum
	}

	over, under, zeroBank := 0, 0, 0
	for iter := range 3000 {
		n := 1 + rng.IntN(6)
		if rng.IntN(10) == 0 {
			n = 10 + rng.IntN(21)
		}
		items := make([]Item, n)
		var registered int64
		for i := range items {
			items[i].ListingID = int64(i + 1)
			if rng.IntN(8) > 0 { // 其余的钻石为 0
				items[i].Diamonds = spread(8)
			}
			if rng.IntN(5) > 0 { // 其余的没设比例
				items[i].Ratios = randomRatios()
			}
			if pos, _ := positive(items[i].Ratios); items[i].Diamonds > 0 && len(pos) > 0 {
				registered += items[i].Diamonds
			}
		}
		var bank int64
		switch rng.IntN(4) {
		case 0:
			bank = rng.Int64N(4) // 0–3 分
		case 1:
			bank = 1 + rng.Int64N(100)
		default:
			bank = 1 + spread(9) // 最多约 1 亿元
		}
		total := registered + spread(9)
		if rng.IntN(10) == 0 {
			total = rng.Int64N(registered + 1) // 全量数字缺失或偏小
		}

		d := Distribute(bank, total, items)
		clone := make([]Item, len(items))
		for i, it := range items {
			clone[i] = it
			clone[i].Ratios = slices.Clone(it.Ratios)
		}
		if again := Distribute(bank, total, clone); !reflect.DeepEqual(d, again) {
			t.Fatalf("第 %d 组：同样的输入两次结果不同\n%+v\n%+v", iter, d, again)
		}

		// 可分配额的算法没变，这里独立再算一遍。
		var wantD int64
		if bank > 0 && registered > 0 {
			wantD = roundHalfUp(new(big.Rat).SetFrac(
				new(big.Int).Mul(big.NewInt(bank), big.NewInt(registered)), big.NewInt(max(total, registered))))
		}
		if d.RegisteredDiamonds != registered || d.DistributableFen != wantD || d.DistributableFen+d.CompanyFen != bank {
			t.Fatalf("第 %d 组：到账 %d、全部 %d 钻、参与 %d 钻，得到 %+v", iter, bank, total, registered, d)
		}
		if registered == 0 {
			if len(d.Shares) != 0 {
				t.Fatalf("第 %d 组：没有参与分成的却有应得 %+v", iter, d.Shares)
			}
			continue
		}
		if bank == 0 {
			zeroBank++ // 照样往下查：参与分成的每一笔都在，金额都是 0（精确值为 0）
		}

		k := 0
		var sum, roundedSum int64
		for _, it := range items {
			pos, bpsSum := positive(it.Ratios)
			if it.Diamonds <= 0 || len(pos) == 0 {
				continue
			}
			for _, r := range pos {
				if k >= len(d.Shares) {
					t.Fatalf("第 %d 组：应得条数不够", iter)
				}
				s := d.Shares[k]
				k++
				if s.ListingID != it.ListingID || s.MemberID != r.MemberID || s.Bps != r.Bps {
					t.Fatalf("第 %d 组：第 %d 笔对不上 %+v，应是组件 %d 成员 %d", iter, k, s, it.ListingID, r.MemberID)
				}
				if s.Fen < 0 {
					t.Fatalf("第 %d 组：出现负数 %+v", iter, s)
				}
				num := new(big.Int).Mul(big.NewInt(wantD), big.NewInt(it.Diamonds))
				num.Mul(num, big.NewInt(int64(r.Bps)))
				exact := new(big.Rat).SetFrac(num, new(big.Int).Mul(big.NewInt(registered), big.NewInt(bpsSum)))
				off := new(big.Rat).Sub(new(big.Rat).SetInt64(s.Fen), exact)
				if off.Abs(off).Cmp(big.NewRat(1, 1)) >= 0 {
					t.Fatalf("第 %d 组：%+v 与精确值 %s 相差 1 分以上", iter, s, exact.FloatString(4))
				}
				sum += s.Fen
				roundedSum += roundHalfUp(exact)
			}
		}
		if k != len(d.Shares) || sum != wantD {
			t.Fatalf("第 %d 组：%d 笔合计 %d，可分配 %d", iter, len(d.Shares), sum, wantD)
		}
		switch {
		case roundedSum > wantD:
			over++
		case roundedSum < wantD:
			under++
		}
	}
	// 确认随机输入真的经常要补差（两个方向都有），也真的出现过不合规的比例和到账为 0 的。
	if over < 100 || under < 100 || invalid < 20 || zeroBank < 50 {
		t.Fatalf("覆盖不够：多发 %d 组，少发 %d 组，不合规比例 %d 个，到账为 0 %d 组", over, under, invalid, zeroBank)
	}
	t.Logf("多发 %d 组，少发 %d 组，不合规比例 %d 个，到账为 0 %d 组", over, under, invalid, zeroBank)
}

func TestRoundHalfUp(t *testing.T) {
	cases := []struct {
		num, den, want int64
	}{
		{5, 2, 3}, {3, 2, 2}, {1, 2, 1}, {49, 100, 0}, {-5, 2, -3}, {-1, 2, -1}, {7, 1, 7}, {0, 1, 0},
	}
	for _, c := range cases {
		if got := roundHalfUp(big.NewRat(c.num, c.den)); got != c.want {
			t.Errorf("roundHalfUp(%d/%d) = %d, want %d", c.num, c.den, got, c.want)
		}
	}
}
