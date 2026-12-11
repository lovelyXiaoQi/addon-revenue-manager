package ledger

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
)

// wantSummaryMatchesDetail 逐期对照 Summaries 和 Detail：进度、各"账号 × 平台"、合计必须完全相同，
// 按组件、按成员的数字必须等于 Detail 的明细相加。
func wantSummaryMatchesDetail(t *testing.T, w *world) {
	t.Helper()
	ctx := context.Background()
	sums, err := w.svc.Summaries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	periods, err := w.svc.ListPeriods(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if len(sums) != len(periods) {
		t.Fatalf("Summaries 有 %d 期，ListPeriods 有 %d 期", len(sums), len(periods))
	}
	for i, sum := range sums {
		if sum.Period != periods[i] {
			t.Fatalf("第 %d 期应与 ListPeriods 同序：%+v / %+v", i, sum.Period, periods[i])
		}
		d, err := w.svc.Detail(ctx, sum.Period.ID)
		if err != nil {
			t.Fatal(err)
		}
		label := sum.Period.Label()
		if sum.Status != d.Status || sum.BankTotalFen != d.BankTotalFen || sum.CompanyFen != d.CompanyFen {
			t.Errorf("%s：status %s/%s bank %d/%d company %d/%d", label, sum.Status, d.Status,
				sum.BankTotalFen, d.BankTotalFen, sum.CompanyFen, d.CompanyFen)
		}
		if !reflect.DeepEqual(sum.Accounts, d.Accounts) {
			t.Errorf("%s 的「账号 × 平台」：\n%+v\nDetail：\n%+v", label, sum.Accounts, d.Accounts)
		}
		components := map[int64]flow.Totals{}
		for _, r := range d.Records {
			if r.Totals != (flow.Totals{}) {
				components[r.ComponentID] = components[r.ComponentID].Add(r.Totals)
			}
		}
		if !reflect.DeepEqual(sum.Components, components) {
			t.Errorf("%s 按组件：%v\nDetail：%v", label, sum.Components, components)
		}
		earned := map[int64]int64{}
		for _, m := range d.MemberShares {
			earned[m.MemberID] = m.EarnedFen
		}
		if !reflect.DeepEqual(sum.Earned, earned) {
			t.Errorf("%s 按成员：%v\nDetail：%v", label, sum.Earned, earned)
		}
	}
}

func TestSummariesWithoutPeriods(t *testing.T) {
	w := newWorld(t)
	if _, err := w.conn.Exec(`DELETE FROM periods`); err != nil {
		t.Fatal(err)
	}
	sums, err := w.svc.Summaries(context.Background())
	if err != nil || len(sums) != 0 {
		t.Fatalf("%+v, %v", sums, err)
	}
}

// Summaries 与 Detail 一期一期对得上：没录到账、录了没算、算了一部分、算完以后流水又变了、跳过拉取的平台
// 带着定格记录、没有流水的"账号 × 平台"录了到账、结算日当天才生效的比例、最近一套比例没有成员、
// 只有定格记录没有到账的旧数据。
func TestSummariesMatchDetail(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	wantSummaryMatchesDetail(t, w) // 只有 2026-11，还没录到账

	oct, err := w.svc.CreatePeriod(ctx, 2026, 10, nil) // 没有流水
	if err != nil {
		t.Fatal(err)
	}
	dec, err := w.svc.CreatePeriod(ctx, 2026, 12, nil) // 11-22 那笔"结算期之外"的流水落在这一期
	if err != nil {
		t.Fatal(err)
	}
	// save 写入某个"组件 × 平台"一天的流水；net 为 0 时是拉过、确实是 0 的一天（全 0 的一行）。
	save := func(listing int64, day string, net int64) {
		t.Helper()
		d := bjtime.MustParse(day)
		days := map[bjtime.Day]flow.Totals{}
		if net != 0 {
			days[d] = flow.Totals{OrderCount: 3, RefundCount: 1, GrossDiamonds: net + 100, RefundDiamonds: 100, NetDiamonds: net}
		}
		if err := w.fl.SaveRange(ctx, listing, d, d, days); err != nil {
			t.Fatal(err)
		}
	}
	save(w.listing["账号 2/pe/田园厨房"], "2026-12-05", 50_000)
	save(w.listing["账号 3/pe/没登记的作品"], "2026-12-06", 7_000)
	save(w.listing["账号 1/pc/齿轮工坊"], "2026-12-07", 0) // 拉过、确实是 0 的一天
	wantSummaryMatchesDetail(t, w)

	// 2026-11：账号 1 两个平台、账号 2 录入并计算；账号 3 没录。
	w.setBank("账号 1", "pe", 663_432)
	w.setBank("账号 1", "pc", 136_224)
	w.setBank("账号 2", "pe", 528_561)
	wantSummaryMatchesDetail(t, w) // 录了还没算
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	wantSummaryMatchesDetail(t, w)

	// 算完以后：回补改了已定格的流水；旅行背包手机版设成跳过拉取（它带着定格记录）；
	// 没有任何组件的"账号 3 × 电脑版"录了一笔到账。
	save(w.listing["账号 1/pc/齿轮工坊"], "2026-11-01", 400_000)
	if err := w.cat.SetSkipSync(ctx, w.component["账号 2/旅行背包"], "pe", true); err != nil {
		t.Fatal(err)
	}
	fen := int64(5_000)
	if err := w.svc.SetBankAmount(ctx, w.period.ID, w.account["账号 3"], "pc", &fen, nil); err != nil {
		t.Fatal(err)
	}
	wantSummaryMatchesDetail(t, w)

	// 2026-12：结算日当天才生效的比例算登记；田园厨房最近的一套（12-01 起）没有成员，就算没登记，
	// 不往前找 3 月那一套。
	if _, err := w.cat.SetShares(ctx, w.component["账号 1/没登记的作品"], "2026-12-22",
		[]catalog.ShareInput{{MemberID: w.member["丁"], RatioBps: 10000}}, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.conn.Exec(`INSERT INTO share_sets (component_id, effective_from, created_at) VALUES (?, '2026-12-01', 0)`,
		w.component["账号 2/田园厨房"]); err != nil {
		t.Fatal(err)
	}
	save(w.listing["账号 1/pe/没登记的作品"], "2026-12-10", 9_000)
	sums, err := w.svc.Summaries(ctx)
	if err != nil {
		t.Fatal(err)
	}
	checked := 0
	for _, sum := range sums {
		if sum.Period.ID != dec.ID {
			continue
		}
		for _, r := range sum.Accounts {
			switch {
			case r.AccountID == w.account["账号 1"] && r.Platform == "pe":
				checked++
				if r.TotalDiamonds != 999_999+9_000 || r.RegisteredDiamonds != 999_999+9_000 {
					t.Fatalf("账号 1 手机版（齿轮工坊 + 结算日生效的没登记的作品）：%+v", r)
				}
			case r.AccountID == w.account["账号 2"] && r.Platform == "pe":
				checked++
				if r.TotalDiamonds != 50_000 || r.RegisteredDiamonds != 0 {
					t.Fatalf("田园厨房最近一套比例没有成员，不算登记：%+v", r)
				}
			}
		}
	}
	if checked != 2 {
		t.Fatalf("2026-12 应有账号 1、账号 2 的手机版两行：%d", checked)
	}
	wantSummaryMatchesDetail(t, w)

	// 2026-10 只有定格记录，没有到账那一行。
	if _, err := w.conn.Exec(`INSERT INTO period_records (period_id, listing_id, order_count, net_diamonds, earned_fen)
		VALUES (?, ?, 4, 12000, NULL)`, oct.ID, w.listing["账号 3/pe/星辉矿业"]); err != nil {
		t.Fatal(err)
	}
	wantSummaryMatchesDetail(t, w)

	// 2026-12 也录入并计算。今天（12-07）这一期还没结束、流水也没拉全，要确认照算。
	if err := w.svc.SetBankAmount(ctx, dec.ID, w.account["账号 1"], "pe", &fen, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.CalculateWith(ctx, dec.ID, CalcOptions{AcceptIncomplete: true}); err != nil {
		t.Fatal(err)
	}
	wantSummaryMatchesDetail(t, w)
}

// 一个具体的例子，数字与 TestCalculateDistributesPerAccountAndPlatform 相同。
func TestSummaryNumbers(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pe", 663_432)
	w.setBank("账号 1", "pc", 136_224)
	w.setBank("账号 2", "pe", 528_561)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	sums, err := w.svc.Summaries(ctx)
	if err != nil || len(sums) != 1 {
		t.Fatalf("%+v, %v", sums, err)
	}
	sum := sums[0]
	if sum.Status != StatusPartial || sum.BankTotalFen != 1_328_217 || sum.CompanyFen != 55_605 || len(sum.Accounts) != 4 {
		t.Fatalf("%+v", sum)
	}
	want := map[string]int64{"甲": 309_566, "乙": 504_854, "丙": 328_000, "丁": 130_192}
	for name, fen := range want {
		if sum.Earned[w.member[name]] != fen {
			t.Errorf("%s = %d, want %d", name, sum.Earned[w.member[name]], fen)
		}
	}
	gear := sum.Components[w.component["账号 1/齿轮工坊"]]
	if gear.NetDiamonds != 1_932_400+412_800 || gear.OrderCount != 20 {
		t.Fatalf("齿轮工坊两个平台合计：%+v", gear)
	}
	if _, ok := sum.Components[w.component["账号 3/星辉矿业"]]; !ok {
		t.Fatal("账号 3 没录到账，用实时流水")
	}
}

func TestShareItems(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pe", 663_432)
	w.setBank("账号 1", "pc", 136_224)
	w.setBank("账号 2", "pe", 528_561)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	// 没有组件的一笔应得：只有"成员 × 平台"。
	if _, err := w.conn.Exec(`INSERT INTO period_shares (period_id, member_id, account_id, platform, earned_fen)
		VALUES (?, ?, NULL, 'pc', 1000)`, w.period.ID, w.member["乙"]); err != nil {
		t.Fatal(err)
	}

	items, err := w.svc.ShareItems(ctx, w.period.ID, w.member["乙"])
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		component, account, platform string
		ratio                        string
		fen                          int64
	}
	var got []row
	for _, it := range items {
		if it.MemberID != w.member["乙"] || it.MemberName != "乙" {
			t.Fatalf("只要乙的：%+v", it)
		}
		r := row{component: it.ComponentName, account: it.AccountLabel, platform: it.Platform, fen: it.EarnedFen, ratio: "null"}
		if it.RatioBps != nil {
			r.ratio = fmt.Sprint(*it.RatioBps)
		}
		if (it.ComponentID == nil) != (it.ComponentName == "") || (it.AccountID == nil) != (it.AccountLabel == "") {
			t.Fatalf("组件、账号要么都有要么都没有：%+v", it)
		}
		if it.ComponentID != nil && (*it.ComponentID != w.component[it.AccountLabel+"/"+it.ComponentName] || it.ItemID == "") {
			t.Fatalf("组件对不上：%+v", it)
		}
		got = append(got, r)
	}
	// 账号、平台（手机版在前）、组件；没有账号的旧数据在最后。
	want := []row{
		{"齿轮工坊", "账号 1", "pe", "4000", 255_077},
		{"齿轮工坊", "账号 1", "pc", "4000", 54_490},
		{"田园厨房", "账号 2", "pe", "6000", 195_287},
		{"", "", "pc", "null", 1_000},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("乙的明细：\n%+v\nwant\n%+v", got, want)
	}

	// 不限成员：每位成员各笔之和等于 Detail 里他的应得。
	all, err := w.svc.ShareItems(ctx, w.period.ID, 0)
	if err != nil {
		t.Fatal(err)
	}
	sums := map[int64]int64{}
	for i, it := range all {
		sums[it.MemberID] += it.EarnedFen
		if i > 0 && all[i-1].MemberID > it.MemberID {
			t.Fatal("应按成员排")
		}
	}
	for _, m := range w.detail().MemberShares {
		if sums[m.MemberID] != m.EarnedFen {
			t.Fatalf("成员 %s：明细合计 %d，应得 %d", m.MemberName, sums[m.MemberID], m.EarnedFen)
		}
	}
	if none, err := w.svc.ShareItems(ctx, 404, 0); err != nil || len(none) != 0 {
		t.Fatalf("不存在的结算期：%+v, %v", none, err)
	}
}

func TestAllocate(t *testing.T) {
	for _, tc := range []struct {
		name   string
		earned []int64
		paid   int64
		want   []int64
	}{
		{"正好付清前两期", []int64{100, 200, 300}, 300, []int64{100, 200, 0}},
		{"付到一期的中间", []int64{100, 200, 300}, 250, []int64{100, 150, 0}},
		{"多付", []int64{100, 200}, 1_000, []int64{100, 200}},
		{"没有打款", []int64{100, 200}, 0, []int64{0, 0}},
		{"打款合计为负", []int64{100}, -50, []int64{0}},
		{"没有应得", nil, 500, []int64{}},
		{"应得为 0 的一期不占打款", []int64{0, 100}, 60, []int64{0, 60}},
	} {
		got := allocate(tc.earned, tc.paid)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s：%v, want %v", tc.name, got, tc.want)
		}
	}
}

// Payouts 按结算期的年月先后（不是建立的先后）分摊；各期已付之和 = 打款合计与应得合计中较小的那个。
func TestPayouts(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	// 2026-11 已经有了（world 建的），后建 9、10 月：结算期 ID 的顺序和年月的顺序不同。
	sep, err := w.svc.CreatePeriod(ctx, 2026, 9, nil)
	if err != nil {
		t.Fatal(err)
	}
	oct, err := w.svc.CreatePeriod(ctx, 2026, 10, nil)
	if err != nil {
		t.Fatal(err)
	}
	nov := w.period
	earn := func(period *Period, member string, fen int64) {
		t.Helper()
		if _, err := w.conn.Exec(`INSERT INTO period_shares (period_id, member_id, platform, earned_fen) VALUES (?, ?, 'pe', ?)`,
			period.ID, w.member[member], fen); err != nil {
			t.Fatal(err)
		}
	}
	pay := func(member string, fen int64) {
		t.Helper()
		if _, err := w.svc.CreatePayment(ctx, PaymentInput{MemberID: w.member[member], AmountFen: fen, PaymentDate: "2026-12-01"}, nil); err != nil {
			t.Fatal(err)
		}
	}
	// 甲：打款正好付清 9、10 两期。
	earn(sep, "甲", 10_000)
	earn(oct, "甲", 20_000)
	earn(nov, "甲", 12_000)
	earn(nov, "甲", 18_000) // 同一期的两笔合在一起
	pay("甲", 30_000)
	// 乙：付到 11 月那一期的中间（中间有一笔冲正）；10 月没有应得。
	earn(sep, "乙", 10_000)
	earn(nov, "乙", 5_000)
	pay("乙", 15_000)
	pay("乙", -3_000)
	// 丙：多付。
	earn(oct, "丙", 8_000)
	pay("丙", 10_000)
	// 丁：没有打款。
	earn(nov, "丁", 7_000)

	got, err := w.svc.Payouts(ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	type cell struct {
		period               string
		earned, paid, unpaid int64
	}
	flatten := func(list []PeriodPayout) []cell {
		var out []cell
		for _, pp := range list {
			out = append(out, cell{fmt.Sprintf("%d-%02d", pp.Year, pp.Month), pp.EarnedFen, pp.PaidFen, pp.UnpaidFen})
		}
		return out
	}
	want := map[string][]cell{
		"甲": {{"2026-09", 10_000, 10_000, 0}, {"2026-10", 20_000, 20_000, 0}, {"2026-11", 30_000, 0, 30_000}},
		"乙": {{"2026-09", 10_000, 10_000, 0}, {"2026-11", 5_000, 2_000, 3_000}},
		"丙": {{"2026-10", 8_000, 8_000, 0}},
		"丁": {{"2026-11", 7_000, 0, 7_000}},
	}
	if len(got) != len(want) {
		t.Fatalf("成员数：%+v", got)
	}
	for name, cells := range want {
		if g := flatten(got[w.member[name]]); !reflect.DeepEqual(g, cells) {
			t.Errorf("%s：%+v\nwant %+v", name, g, cells)
		}
		if got[w.member[name]][0].PeriodID == 0 {
			t.Fatal("要带结算期 ID")
		}
	}
	if got[w.member["甲"]][2].PeriodID != nov.ID || got[w.member["甲"]][0].PeriodID != sep.ID {
		t.Fatalf("结算期 ID：%+v", got[w.member["甲"]])
	}
	// 各期已付之和 = min(打款合计, 应得合计)：丙多付的 2,000 不记到任何一期上。
	for name, paid := range map[string]int64{"甲": 30_000, "乙": 12_000, "丙": 8_000, "丁": 0} {
		var sum int64
		for _, pp := range got[w.member[name]] {
			sum += pp.PaidFen
		}
		if sum != paid {
			t.Errorf("%s 各期已付合计 %d, want %d", name, sum, paid)
		}
	}

	// 只算一位；没有应得的成员不在结果里（哪怕打过款）。
	one, err := w.svc.Payouts(ctx, w.member["乙"])
	if err != nil || len(one) != 1 || !reflect.DeepEqual(flatten(one[w.member["乙"]]), want["乙"]) {
		t.Fatalf("只算乙：%+v, %v", one, err)
	}
	newcomer, err := w.cat.CreateMember(ctx, "戊", nil)
	if err != nil {
		t.Fatal(err)
	}
	w.member["戊"] = newcomer.ID
	pay("戊", 1_000)
	if none, err := w.svc.Payouts(ctx, newcomer.ID); err != nil || len(none) != 0 {
		t.Fatalf("没有应得的成员：%+v, %v", none, err)
	}
}
