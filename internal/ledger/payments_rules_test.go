package ledger

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"arris/internal/bjtime"
)

// 带请求编号的打款：重复提交只记一次、两次回答一样、只写一行审计；同一个编号内容不一样时 409；不带的照旧每次都记。
// （审阅报告 F7：修之前连点、网络重试会记成两笔。）
func TestCreatePaymentWithRequestIDIsIdempotent(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditCapture{}
	w.svc.Audit = rec.hook
	in := PaymentInput{MemberID: w.member["甲"], AmountFen: 10_000, PaymentDate: "2026-12-01", Notes: "十二月", RequestID: "pay-2026-12-01:a"}
	first, err := w.svc.CreatePayment(ctx, in, nil)
	if err != nil {
		t.Fatal(err)
	}
	again, err := w.svc.CreatePayment(ctx, in, nil)
	if err != nil || !reflect.DeepEqual(first, again) {
		t.Fatalf("两次回答一样：%+v / %+v, %v", first, again, err)
	}
	if n := countRows(t, w.conn, `SELECT COUNT(*) FROM payments`); n != 1 || len(rec.details["payments.created"]) != 1 {
		t.Fatalf("只记一次：%d 行，审计 %v", n, rec.details)
	}
	changed := in
	changed.AmountFen = 20_000
	if _, err := w.svc.CreatePayment(ctx, changed, nil); codeOf(err) != "request_id_conflict" {
		t.Fatalf("同一个编号内容不一样：%v", err)
	}
	bad := in
	bad.RequestID = "有 空格"
	if _, err := w.svc.CreatePayment(ctx, bad, nil); codeOf(err) != "bad_request_id" {
		t.Fatalf("%v", err)
	}
	in.RequestID = ""
	for range 2 {
		if _, err := w.svc.CreatePayment(ctx, in, nil); err != nil {
			t.Fatal(err)
		}
	}
	if n := countRows(t, w.conn, `SELECT COUNT(*) FROM payments`); n != 3 {
		t.Fatalf("不带编号的照旧每次都记：%d", n)
	}
}

// 打款日期不早于 2000-01-01、不晚于今天之后 7 天（今天是 2026-12-07）。
func TestPaymentDateWindow(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	for day, ok := range map[string]bool{"1999-12-31": false, "2000-01-01": true, "2026-12-14": true, "2026-12-15": false, "2062-12-01": false} {
		_, err := w.svc.CreatePayment(ctx, PaymentInput{MemberID: w.member["甲"], AmountFen: 1, PaymentDate: bjtime.Day(day)}, nil)
		if ok != (err == nil) || (!ok && codeOf(err) != "bad_date") {
			t.Errorf("%s：%v", day, err)
		}
	}
}

// "上次打款"只看正数的打款：冲正不重置打款提醒。
func TestLastPaymentIgnoresReversals(t *testing.T) {
	w := newWorld(t) // 打款周期都是 15 天，今天 2026-12-07
	ctx := context.Background()
	jia := w.member["甲"]
	for _, p := range []PaymentInput{
		{MemberID: jia, AmountFen: 10_000, PaymentDate: "2026-11-20"},
		{MemberID: jia, AmountFen: -10_000, PaymentDate: "2026-12-06", Notes: "冲正"},
	} {
		if _, err := w.svc.CreatePayment(ctx, p, nil); err != nil {
			t.Fatal(err)
		}
	}
	b, err := w.svc.Balances(ctx, jia)
	if err != nil {
		t.Fatal(err)
	}
	if b[0].LastPaymentDate != "2026-11-20" || b[0].DaysSincePayment != 17 || !b[0].OverdueSoon || b[0].PaidFen != 0 {
		t.Fatalf("冲正不算打款：%+v", b[0])
	}
}

// 按结算期抵扣打款遇到负的应得（-1 分）：那一期算作已付等于它的应得、未付为 0，并拿去抵别的期；
// 各期已付之和 = 打款合计（不是正数时当作 0）与应得合计中较小的那个；没有一期的未付是负数。
// （修之前那一期"已付 0、未付 −1"，多付的人各期已付之和多出 1 分。）
func TestAllocateWithNegativeEarnings(t *testing.T) {
	for _, tc := range []struct {
		name   string
		earned []int64
		paid   int64
		want   []int64
	}{
		{"多付", []int64{-1, 100}, 200, []int64{-1, 100}},
		{"少付", []int64{100, -1, 50}, 120, []int64{100, -1, 21}},
		{"没打款", []int64{-1, 100}, 0, []int64{-1, 1}},
		{"打款合计为负", []int64{100, -1}, -50, []int64{1, -1}},
		{"只有负的", []int64{-1}, 0, []int64{-1}},
	} {
		got := allocate(tc.earned, tc.paid)
		if !reflect.DeepEqual(got, tc.want) {
			t.Errorf("%s：%v, want %v", tc.name, got, tc.want)
		}
		var sum, earnedSum int64
		for i, p := range got {
			sum += p
			earnedSum += tc.earned[i]
			if tc.earned[i]-p < 0 {
				t.Errorf("%s：第 %d 期未付为负", tc.name, i)
			}
		}
		if want := min(max(tc.paid, 0), earnedSum); sum != want {
			t.Errorf("%s：各期已付之和 %d ≠ %d", tc.name, sum, want)
		}
	}

	w := newWorld(t)
	ctx := context.Background()
	sep, err := w.svc.CreatePeriod(ctx, 2026, 9, nil)
	if err != nil {
		t.Fatal(err)
	}
	yi := w.member["乙"]
	for _, r := range []struct {
		period int64
		fen    int64
	}{{sep.ID, -1}, {w.period.ID, 5_000}} {
		if _, err := w.conn.Exec(`INSERT INTO period_shares (period_id, member_id, account_id, platform, earned_fen) VALUES (?, ?, ?, 'pe', ?)`,
			r.period, yi, w.account["账号 1"], r.fen); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.svc.CreatePayment(ctx, PaymentInput{MemberID: yi, AmountFen: 10_000, PaymentDate: "2026-12-01"}, nil); err != nil {
		t.Fatal(err)
	}
	got, err := w.svc.Payouts(ctx, yi)
	if err != nil {
		t.Fatal(err)
	}
	if len(got[yi]) != 2 || got[yi][0].PaidFen != -1 || got[yi][0].UnpaidFen != 0 || got[yi][1].PaidFen != 5_000 || got[yi][1].UnpaidFen != 0 {
		t.Fatalf("%+v", got[yi])
	}
}

// 打款合计：按成员、日期筛，不看分页；冲正的负数照减；没填税后金额的单独计数。
func TestSumPayments(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	post := int64(9_000)
	for _, in := range []PaymentInput{
		{MemberID: w.member["甲"], AmountFen: 10_000, PostTaxFen: &post, PaymentDate: "2026-11-01"},
		{MemberID: w.member["甲"], AmountFen: -2_000, PaymentDate: "2026-11-05"},
		{MemberID: w.member["乙"], AmountFen: 5_000, PaymentDate: "2026-12-01"},
	} {
		if _, err := w.svc.CreatePayment(ctx, in, nil); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		f    PaymentFilter
		want PaymentSums
	}{
		{PaymentFilter{}, PaymentSums{Count: 3, AmountFen: 13_000, PostTaxFen: 9_000, PostTaxMissing: 2}},
		{PaymentFilter{Limit: 1, Offset: 2}, PaymentSums{Count: 3, AmountFen: 13_000, PostTaxFen: 9_000, PostTaxMissing: 2}},
		{PaymentFilter{MemberID: w.member["甲"]}, PaymentSums{Count: 2, AmountFen: 8_000, PostTaxFen: 9_000, PostTaxMissing: 1}},
		{PaymentFilter{From: "2026-11-03"}, PaymentSums{Count: 2, AmountFen: 3_000, PostTaxMissing: 2}},
		{PaymentFilter{To: "2026-11-01"}, PaymentSums{Count: 1, AmountFen: 10_000, PostTaxFen: 9_000}},
		{PaymentFilter{MemberID: 999}, PaymentSums{}},
	} {
		got, err := w.svc.SumPayments(ctx, tc.f)
		if err != nil || got != tc.want {
			t.Errorf("%+v：%+v, want %+v（%v）", tc.f, got, tc.want, err)
		}
	}
}

// 有数据的年份：结算期按它的年份、打款按打款日期的年份，新的在前；按成员时只看他有应得记录的结算期和给他的打款。
// 两种数据各按各的范围：只给结算期的范围就只有结算期的年份，只给打款的就只有打款的。
func TestYears(t *testing.T) {
	w := newWorld(t) // 已有 2026-11 结算期，还没算
	ctx := context.Background()
	scope := func(member int64) YearScope { return YearScope{All: member == 0, Member: member} }
	yearsOf := func(periods, payments YearScope) string {
		t.Helper()
		ys, err := w.svc.Years(ctx, periods, payments)
		if err != nil || ys == nil {
			t.Fatalf("%v %v", ys, err)
		}
		return fmt.Sprint(ys)
	}
	years := func(member int64) string { return yearsOf(scope(member), scope(member)) }
	if got := years(0); got != "[2026]" {
		t.Fatalf("只有一期：%s", got)
	}
	if got := years(w.member["甲"]); got != "[]" {
		t.Fatalf("还没算，甲没有应得记录：%s", got)
	}
	old, err := w.svc.CreatePeriod(ctx, 2023, 5, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := w.conn.Exec(`INSERT INTO period_shares (period_id, member_id, platform, earned_fen) VALUES (?, ?, 'pe', 100)`,
		old.ID, w.member["乙"]); err != nil {
		t.Fatal(err)
	}
	for member, day := range map[string]bjtime.Day{"甲": "2024-05-01", "乙": "2025-12-31"} {
		if _, err := w.svc.CreatePayment(ctx, PaymentInput{MemberID: w.member[member], AmountFen: 1, PaymentDate: day}, nil); err != nil {
			t.Fatal(err)
		}
	}
	for member, want := range map[int64]string{0: "[2026 2025 2024 2023]", w.member["甲"]: "[2024]",
		w.member["乙"]: "[2025 2023]", w.member["丙"]: "[]"} {
		if got := years(member); got != want {
			t.Errorf("成员 %d：%s, want %s", member, got, want)
		}
	}
	for _, c := range []struct {
		periods, payments YearScope
		want              string
	}{
		{YearScope{All: true}, YearScope{}, "[2026 2023]"},                           // 只有结算期
		{YearScope{}, YearScope{All: true}, "[2025 2024]"},                           // 只有打款
		{YearScope{All: true}, YearScope{Member: w.member["乙"]}, "[2026 2025 2023]"}, // 结算期全部、乙的打款
		{YearScope{Member: w.member["乙"]}, YearScope{}, "[2023]"},                    // 乙有应得的结算期
		{YearScope{}, YearScope{}, "[]"},                                             // 两种都看不了
	} {
		if got := yearsOf(c.periods, c.payments); got != c.want {
			t.Errorf("%+v / %+v：%s, want %s", c.periods, c.payments, got, c.want)
		}
	}
}
