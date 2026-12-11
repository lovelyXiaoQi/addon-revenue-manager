package ledger

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
)

// 性质测试（固定种子）：随机的定格数据——钻石为 0 的、净钻石为负的、没设比例的、只有一个成员的、很多成员的——
// 按随机的到账（含 0）计算，再随机改一串到账（0、1–3 分、接近上限的、改回计算时的、和现在一样的），计算之后还改了
// 现在的比例和流水。每一步之后库里的结果（到账、全部钻石、参与分成的钻石、可分配、公账、每一笔应得、定格记录里
// 每行的分得）都等于"用计算那一刻定格的钻石和比例，按当前金额调用 Distribute"的结果。
func TestRedistributeProperty(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261208, 99))
	conn := dbtest.New(t)
	now := bjtime.MustParse("2026-12-07").Start().Add(13 * time.Hour)
	clock := func() time.Time { return now }
	cat := catalog.New(conn)
	cat.Now = clock
	fl := flow.NewStore(conn)
	fl.Now = clock
	svc := NewService(conn, cat, fl)
	svc.Now = clock
	ctx := context.Background()

	members := make([]int64, 60)
	for i := range members {
		m, err := cat.CreateMember(ctx, fmt.Sprintf("成员 %02d", i), nil)
		if err != nil {
			t.Fatal(err)
		}
		members[i] = m.ID
	}
	// spread 返回 [0, 10^(e+1)) 里的数，e 在 0..maxExp 里随机挑，各个量级都会出现。
	spread := func(maxExp int) int64 {
		limit := int64(10)
		for range rng.IntN(maxExp + 1) {
			limit *= 10
		}
		return rng.Int64N(limit)
	}
	randomRatios := func() []catalog.ShareInput {
		n := 1 + rng.IntN(5)
		switch rng.IntN(8) {
		case 0:
			n = 1
		case 1:
			n = 20 + rng.IntN(31) // 很多成员
		}
		seen := map[int]bool{}
		var cuts []int
		for len(cuts) < n-1 { // 把 10000 随机切成 n 份正整数
			if c := 1 + rng.IntN(9999); !seen[c] {
				seen[c] = true
				cuts = append(cuts, c)
			}
		}
		slices.Sort(cuts)
		cuts = append(cuts, 10000)
		out := make([]catalog.ShareInput, n)
		prev := 0
		for i, m := range rng.Perm(len(members))[:n] {
			out[i] = catalog.ShareInput{MemberID: members[m], RatioBps: cuts[i] - prev}
			prev = cuts[i]
		}
		return out
	}
	randomBank := func() int64 {
		switch rng.IntN(6) {
		case 0:
			return 0
		case 1:
			return 1 + rng.Int64N(3) // 1–3 分
		case 2:
			return maxFen - 1 - rng.Int64N(1000) // 接近上限（10 亿元）
		default:
			return 1 + spread(9)
		}
	}
	setBank := func(periodID, acct, fen int64) {
		t.Helper()
		if err := svc.SetBankAmount(ctx, periodID, acct, catalog.PlatformPE, &fen, nil); err != nil {
			t.Fatal(err)
		}
	}

	type component struct {
		id, listing, net int64
		ratios           []catalog.ShareInput
	}
	// check 拿库里这个"账号 × 平台"的结果与 Distribute(bank, 定格的全部钻石, 定格的条目) 逐项比。
	check := func(periodID, acct, total int64, items []Item, bank int64, when string) {
		t.Helper()
		want := Distribute(bank, total, items)
		var gotBank, gotTotal, gotReg, gotDist, gotCompany sql.NullInt64
		if err := conn.QueryRow(`SELECT bank_amount_fen, total_diamonds, registered_diamonds, distributable_fen, company_fen
			FROM period_accounts WHERE period_id = ? AND account_id = ? AND platform = 'pe'`, periodID, acct).
			Scan(&gotBank, &gotTotal, &gotReg, &gotDist, &gotCompany); err != nil {
			t.Fatal(err)
		}
		if gotBank.Int64 != bank || gotTotal.Int64 != total || gotReg.Int64 != want.RegisteredDiamonds ||
			gotDist.Int64 != want.DistributableFen || gotCompany.Int64 != want.CompanyFen {
			t.Fatalf("%s：库里 到账 %d 全部 %d 参与 %d 可分配 %d 公账 %d；应为 %d %d %d %d %d", when,
				gotBank.Int64, gotTotal.Int64, gotReg.Int64, gotDist.Int64, gotCompany.Int64,
				bank, total, want.RegisteredDiamonds, want.DistributableFen, want.CompanyFen)
		}
		rows, err := conn.Query(`SELECT listing_id, member_id, ratio_bps, earned_fen FROM period_shares
			WHERE period_id = ? AND account_id = ? AND platform = 'pe' ORDER BY listing_id, member_id`, periodID, acct)
		if err != nil {
			t.Fatal(err)
		}
		var got []Share
		for rows.Next() {
			var s Share
			if err := rows.Scan(&s.ListingID, &s.MemberID, &s.Bps, &s.Fen); err != nil {
				t.Fatal(err)
			}
			got = append(got, s)
		}
		rows.Close()
		wantShares := slices.Clone(want.Shares)
		slices.SortFunc(wantShares, func(a, b Share) int {
			return cmp.Or(cmp.Compare(a.ListingID, b.ListingID), cmp.Compare(a.MemberID, b.MemberID))
		})
		if !slices.Equal(got, wantShares) {
			t.Fatalf("%s：库里的应得 %+v\n应为 %+v", when, got, wantShares)
		}
		byListing := ByListing(want.Shares)
		rows, err = conn.Query(`SELECT pr.listing_id, pr.earned_fen FROM period_records pr JOIN listings l ON l.id = pr.listing_id
			WHERE pr.period_id = ? AND l.account_id = ? AND l.platform = 'pe'`, periodID, acct)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		participating := 0
		for rows.Next() {
			var listing int64
			var earned sql.NullInt64
			if err := rows.Scan(&listing, &earned); err != nil {
				t.Fatal(err)
			}
			fen, ok := byListing[listing]
			if ok {
				participating++
			}
			if earned.Valid != ok || earned.Int64 != fen {
				t.Fatalf("%s：定格记录 listing %d 的分得 %v，应为 %d（参与分成：%v）", when, listing, earned, fen, ok)
			}
		}
		if participating != len(byListing) {
			t.Fatalf("%s：参与分成的 %d 个 listing 只有 %d 个有定格记录", when, len(byListing), participating)
		}
	}

	var calcAtZero, toZero, fromZero, noneRegistered, manyMembers, steps int
	for iter := range 100 {
		year, month := 2001+iter/12, 1+iter%12
		res, err := conn.Exec(`INSERT INTO netease_accounts (label, session_state, sort_order, created_at, updated_at)
			VALUES (?, 'ok', ?, 0, 0)`, fmt.Sprintf("账号 %d", iter), iter)
		if err != nil {
			t.Fatal(err)
		}
		acct, _ := res.LastInsertId()
		period, err := svc.CreatePeriod(ctx, year, month, nil)
		if err != nil {
			t.Fatal(err)
		}
		// 结算期结束之后拿到过完整的作品列表（计算前的检查不拦）。
		if _, err := conn.Exec(`INSERT INTO item_list_checks (account_id, platform, complete_at) VALUES (?, 'pe', ?)`,
			acct, period.EndDay.AddDays(1).Start().Unix()); err != nil {
			t.Fatal(err)
		}
		n := 1 + rng.IntN(5)
		if rng.IntN(8) == 0 {
			n = 8 + rng.IntN(13)
		}
		comps := make([]component, n)
		for j := range comps {
			item := catalog.RemoteItem{ItemID: fmt.Sprintf("46%05d%012d", iter, j), Name: fmt.Sprintf("作品 %d-%d", iter, j)}
			var got catalog.Ensured
			if err := db.Tx(ctx, conn, func(tx *sql.Tx) error {
				var err error
				got, err = cat.EnsureListing(ctx, tx, acct, catalog.PlatformPE, item)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			c := component{id: got.ComponentID, listing: got.ListingID}
			switch rng.IntN(10) {
			case 0: // 钻石为 0
			case 1:
				c.net = -1 - spread(4) // 退款比订单多，净钻石为负
			default:
				c.net = 1 + spread(8)
			}
			gross, refund := c.net, int64(0)
			if c.net < 0 {
				gross, refund = 0, -c.net
			}
			days := map[bjtime.Day]flow.Totals{period.StartDay: {OrderCount: 1, GrossDiamonds: gross, RefundDiamonds: refund, NetDiamonds: c.net}}
			if err := fl.SaveRange(ctx, c.listing, period.StartDay, period.EndDay, days); err != nil {
				t.Fatal(err)
			}
			if rng.IntN(5) > 0 { // 其余的没设比例
				c.ratios = randomRatios()
				if len(c.ratios) >= 20 {
					manyMembers++
				}
				if _, err := cat.SetShares(ctx, c.id, period.StartDay, c.ratios, "", nil); err != nil {
					t.Fatal(err)
				}
			}
			comps[j] = c
		}
		// 计算那一刻的输入，顺序与 CalculateWith 相同：组件 id，比例按成员 id。
		var total int64
		var items []Item
		for _, c := range comps {
			total += c.net
			if c.ratios == nil {
				continue
			}
			it := Item{ListingID: c.listing, Diamonds: c.net}
			for _, r := range c.ratios {
				it.Ratios = append(it.Ratios, Ratio{MemberID: r.MemberID, Bps: r.RatioBps})
			}
			slices.SortFunc(it.Ratios, func(a, b Ratio) int { return cmp.Compare(a.MemberID, b.MemberID) })
			items = append(items, it)
		}
		if Distribute(1, total, items).RegisteredDiamonds == 0 {
			noneRegistered++
		}

		bank := randomBank()
		if rng.IntN(4) == 0 {
			bank = 0
		}
		if bank == 0 {
			calcAtZero++
		}
		setBank(period.ID, acct, bank)
		if _, err := svc.Calculate(ctx, period.ID, nil); err != nil {
			t.Fatal(err)
		}
		check(period.ID, acct, total, items, bank, fmt.Sprintf("第 %d 组按 %d 计算", iter, bank))

		// 计算以后改了现在的比例和流水：重新分配只看定格的。
		if rng.IntN(2) == 0 {
			c := comps[rng.IntN(len(comps))]
			only := []catalog.ShareInput{{MemberID: members[rng.IntN(len(members))], RatioBps: 10000}}
			if _, err := cat.SetShares(ctx, c.id, period.StartDay, only, "", nil); err != nil {
				t.Fatal(err)
			}
			more := map[bjtime.Day]flow.Totals{period.StartDay: {OrderCount: 3, GrossDiamonds: 777_777, NetDiamonds: 777_777}}
			if err := fl.SaveRange(ctx, c.listing, period.StartDay, period.StartDay, more); err != nil {
				t.Fatal(err)
			}
		}

		current, original := bank, bank
		for range 1 + rng.IntN(6) {
			var next int64
			switch rng.IntN(6) {
			case 0:
				next = 0
			case 1:
				next = original // 改回计算时的金额
			case 2:
				next = current // 和现在一样：什么都不做
			default:
				next = randomBank()
			}
			switch {
			case next == 0 && current != 0:
				toZero++
			case current == 0 && next != 0:
				fromZero++
			}
			setBank(period.ID, acct, next)
			steps++
			check(period.ID, acct, total, items, next, fmt.Sprintf("第 %d 组从 %d 改成 %d", iter, current, next))
			current = next
		}
	}
	// 确认这些情况真的都出现过。
	if calcAtZero < 15 || toZero < 30 || fromZero < 30 || noneRegistered < 3 || manyMembers < 10 {
		t.Fatalf("覆盖不够：按 0 计算 %d 组，改成 0 %d 次，从 0 改起 %d 次，没有参与分成的 %d 组，很多成员的组件 %d 个",
			calcAtZero, toZero, fromZero, noneRegistered, manyMembers)
	}
	t.Logf("%d 步：按 0 计算 %d 组，改成 0 %d 次，从 0 改起 %d 次，没有参与分成的 %d 组，很多成员的组件 %d 个",
		steps, calcAtZero, toZero, fromZero, noneRegistered, manyMembers)
}
