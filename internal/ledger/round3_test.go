package ledger

import (
	"context"
	"math"
	"testing"

	"arris/internal/bjtime"
	"arris/internal/flow"
)

// 结算的几处边界情况（快照、溢出、回绕、没拉全、跨年的打款）。2026-11 结算期是 10-23 ~ 11-21，时钟在 12-07。

func (w *world) exec(q string, args ...any) {
	w.t.Helper()
	if _, err := w.conn.Exec(q, args...); err != nil {
		w.t.Fatal(err)
	}
}

// H1：9f4474a 之前到账为 0 时算的行没有定格参与者（period_shares 是空的），登记的钻石却有数。在它上面改到账会把钱
// 整笔留在公账：拒绝（409 snapshot_incomplete），什么都不改；重新计算以后照常能改。（修之前成员 0、公账 100。）
func TestOldZeroSnapshotRefusesBankChange(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pc", 0)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	// 9f4474a 之前算出来的样子：登记的钻石、定格的流水都在，参与者一笔都没写。
	w.exec("DELETE FROM period_shares")
	w.exec("UPDATE period_records SET earned_fen = NULL")
	fen := int64(100)
	err := w.svc.SetBankAmount(ctx, w.period.ID, w.account["账号 1"], "pc", &fen, nil)
	if codeOf(err) != "snapshot_incomplete" || err.Error() != "这一行算的时候登记了 412800 钻参与分成，定格下来的参与者只有 0 钻，改到账前要重新计算" {
		t.Fatalf("%v", err)
	}
	if r := w.row(w.detail(), "账号 1", "pc"); *r.BankAmountFen != 0 || *r.CompanyFen != 0 {
		t.Fatalf("什么都不改：%+v", r)
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	w.setBank("账号 1", "pc", 100)
	if r := w.row(w.detail(), "账号 1", "pc"); *r.DistributableFen != 100 || *r.CompanyFen != 0 {
		t.Fatalf("重新计算以后：%+v", r)
	}
}

// H3：两件作品各 2^62 钻（一件登记），合计越界：整笔拒绝（422 amount_overflow），什么都不写。
// （修之前合计回绕成负数，100 分全给了成员，应各一半。）
func TestDiamondOverflowIsRefused(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	for _, k := range []string{"账号 1/pe/齿轮工坊", "账号 1/pe/没登记的作品"} {
		huge := map[bjtime.Day]flow.Totals{"2026-11-01": {OrderCount: 1, GrossDiamonds: 1 << 62, NetDiamonds: 1 << 62}}
		if err := w.fl.SaveRange(ctx, w.listing[k], "2026-11-01", "2026-11-01", huge); err != nil {
			t.Fatal(err)
		}
	}
	w.setBank("账号 1", "pe", 100)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "amount_overflow" {
		t.Fatalf("%v", err)
	}
	var n int
	w.conn.QueryRow(`SELECT COUNT(*) FROM period_accounts WHERE calculated_at IS NOT NULL`).Scan(&n)
	if n != 0 {
		t.Fatalf("不该写：%d", n)
	}
	if _, err := w.svc.Detail(ctx, w.period.ID); codeOf(err) != "amount_overflow" {
		t.Fatalf("详情不给出回绕的数：%v", err)
	}
	if _, err := w.svc.Summaries(ctx); codeOf(err) != "amount_overflow" {
		t.Fatalf("列表不给出回绕的数：%v", err)
	}
}

// H3：分配函数本身越界时不分（整笔留在公账，守恒、没有负数），比例合计越界不再除以 0；按期抵扣的可用额度不回绕。
// （修之前得两笔 −50、合计 −100；比例合计回绕成 0 时 panic；打款合计 MaxInt64 时第二期已付成了 0。）
func TestDistributeAndAllocateDoNotWrap(t *testing.T) {
	items := []Item{{1, 1 << 62, []Ratio{{1, 10000}}}, {2, 1 << 62, []Ratio{{2, 10000}}}}
	r := Distribute(100, math.MinInt64, items)
	sum := r.CompanyFen
	for _, s := range r.Shares {
		if s.Fen < 0 {
			t.Fatalf("负数：%+v", r)
		}
		sum += s.Fen
	}
	if sum != 100 {
		t.Fatalf("不守恒：%+v", r)
	}
	big := int64(math.MaxInt64)
	r = Distribute(100, 1, []Item{{1, 1, []Ratio{{1, int(big)}, {2, int(big)}, {3, 2}}}})
	if r.CompanyFen != 100 || len(r.Shares) != 0 {
		t.Fatalf("比例合计越界：%+v", r)
	}
	if got := allocate([]int64{-1, 100}, math.MaxInt64); got[0] != -1 || got[1] != 100 {
		t.Fatalf("按期抵扣：%v", got)
	}
}

// F1：只录了电脑版并算完；手机版没录到账、这一期一天流水都没拉到——分不清是真没有还是没拉到：标"待核对"，整期不算结清
// （详情、列表同一口径）。补拉全以后，没有流水的平台不用录到账，整期结清。（修之前直接显示已结清。）
func TestUncoveredUnbankedPlatformIsNotSettled(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.exec("DELETE FROM flow_daily WHERE listing_id IN (SELECT id FROM listings WHERE platform = 'pe')")
	w.setBank("账号 1", "pc", 100)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	d := w.detail()
	if r := w.row(d, "账号 2", "pe"); !r.Unverified || r.MissingBank() || d.Status != StatusPartial {
		t.Fatalf("%s %+v", d.Status, r)
	}
	if r := w.row(d, "账号 1", "pc"); r.Unverified {
		t.Fatalf("算过的不是：%+v", r)
	}
	sums, err := w.svc.Summaries(ctx)
	if err != nil || sums[0].Status != StatusPartial {
		t.Fatalf("列表：%v %v", sums, err)
	}
	w.exec("UPDATE flow_daily SET net_diamonds = 0, gross_diamonds = 0, order_count = 0")
	for _, l := range w.listing {
		if err := w.fl.SaveRange(ctx, l, "2026-10-23", "2026-11-21", nil); err != nil {
			t.Fatal(err)
		}
	}
	w.setBank("账号 1", "pc", 0) // 重新拉过以后电脑版也是 0：照样是录了到账、算过的
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	if d := w.detail(); d.Status != StatusSettled || w.row(d, "账号 2", "pe").Unverified {
		t.Fatalf("拉全了、确实没有流水：%s %+v", d.Status, d.Accounts)
	}
	if sums, _ := w.svc.Summaries(ctx); sums[0].Status != StatusSettled {
		t.Fatalf("列表：%s", sums[0].Status)
	}
}

// F2：结算日当天、唯一的电脑版作品已经从网易列表消失：这一期还没结束，照样要确认，照算时记下还剩几天。
// （修之前没有在列作品就不看结束日，直接算了。）
func TestUnfinishedPeriodNeedsConfirmWithoutActiveListing(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.now = w.period.EndDay.Start()
	w.setBank("账号 1", "pc", 100)
	w.exec("UPDATE listings SET missing_since = 1 WHERE platform = 'pc'")
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "period_not_ended" {
		t.Fatalf("%v", err)
	}
	res, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true})
	if err != nil || res.Unfinished != 1 {
		t.Fatalf("%+v %v", res, err)
	}
}

// F4：停用成员同一年一正一负两笔打款相抵：年终结算照样列出他（按有没有记录，不按合计是不是 0）。
// （修之前管理员的全年表里没有他，他自己的年报里却有。）
func TestYearEndKeepsOffsettingPayments(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.member["乙"]
	for _, in := range []PaymentInput{{MemberID: id, AmountFen: 125, PaymentDate: "2026-10-01"}, {MemberID: id, AmountFen: -125, PaymentDate: "2026-08-01"}} {
		if _, err := w.svc.CreatePayment(ctx, in, nil); err != nil {
			t.Fatal(err)
		}
	}
	w.deactivate("乙")
	rows, err := w.svc.YearEnd(ctx, 2026, 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range rows {
		if r.MemberID == id {
			if r.PaidFen != 0 || r.IsActive {
				t.Fatalf("%+v", r)
			}
			return
		}
	}
	t.Fatalf("没有乙：%+v", rows)
}
