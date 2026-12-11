package ledger

import (
	"context"
	"slices"
	"testing"

	"arris/internal/bjtime"
)

// 一段日子的流水（收益预估、结算单对照用）：和结算期详情同一套口径——各"账号 × 平台"的钻石合计、按账号顺序手机版在前；交给
// Distribute 的条目和正式计算一模一样（没设比例的不是条目）；齐不齐、不齐的日子；没过完的日子不算缺。
func TestWindow(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	var win *Window
	read := func(from, to, sharesOn bjtime.Day) {
		t.Helper()
		if err := w.svc.Read(ctx, func(r *Reader) error {
			var err error
			win, err = r.Window(ctx, from, to, sharesOn)
			return err
		}); err != nil {
			t.Fatal(err)
		}
	}
	read("2026-10-23", "2026-11-21", "2026-11-21")
	var keys []string
	for _, a := range win.Accounts {
		keys = append(keys, a.AccountLabel+"/"+a.Platform)
	}
	if !slices.Equal(keys, []string{"账号 1/pe", "账号 1/pc", "账号 2/pe", "账号 3/pe"}) || !win.Ended() {
		t.Fatalf("%v %v", keys, win.Ended())
	}
	a1 := win.Account(w.account["账号 1"], "pe")
	if a1.Totals.NetDiamonds != 1_932_400+78_000 || len(a1.Listings) != 2 || !a1.Complete() || len(a1.BadDays) != 0 || len(a1.Items) != 1 ||
		a1.Items[0].ListingID != w.listing["账号 1/pe/齿轮工坊"] || len(a1.Items[0].Ratios) != 3 {
		t.Fatalf("%+v", a1)
	}
	// 交给 Distribute 和正式计算得到同样的分配（账号 1 手机版录 663432 分，见 service_test 的数）。
	dist := Distribute(663_432, a1.Totals.NetDiamonds, a1.Items)
	if err := w.svc.SetBankAmount(ctx, w.period.ID, w.account["账号 1"], "pe", p64(663_432), nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	d, err := w.svc.Detail(ctx, w.period.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range d.Accounts {
		if r.AccountID == w.account["账号 1"] && r.Platform == "pe" && (*r.DistributableFen != dist.DistributableFen || *r.CompanyFen != dist.CompanyFen) {
			t.Fatalf("正式计算 %d/%d，窗口 %d/%d", *r.DistributableFen, *r.CompanyFen, dist.DistributableFen, dist.CompanyFen)
		}
	}
	// 不给比例的日子：没有条目。
	read("2026-10-23", "2026-11-21", "")
	if a := win.Account(w.account["账号 1"], "pe"); len(a.Items) != 0 || a.Totals.NetDiamonds != 1_932_400+78_000 {
		t.Fatalf("%+v", a)
	}
	// 缺两天：不齐，不齐的日子从早到晚。
	w.dropFlow(w.listing["账号 2/pe/旅行背包"], "2026-11-03", "2026-11-04")
	read("2026-10-23", "2026-11-21", "")
	if a := win.Account(w.account["账号 2"], "pe"); a.Complete() || !slices.Equal(a.BadDays, []bjtime.Day{"2026-11-03", "2026-11-04"}) ||
		a.Coverage.MissingDays != 2 {
		t.Fatalf("%+v", a)
	}
	if !win.Account(w.account["账号 3"], "pe").Complete() {
		t.Fatal("别的账号照样齐")
	}
	if a := win.Account(w.account["账号 2"], "pe"); a.GoodNet != a.Totals.NetDiamonds {
		t.Fatalf("不齐的日子没有流水：%+v", a)
	}
	// 不齐的那天有别的作品的流水：齐的日子里的钻石不含它们。
	w.dropFlow(w.listing["账号 2/pe/旅行背包"], "2026-11-01", "2026-11-01")
	read("2026-10-23", "2026-11-21", "")
	if a := win.Account(w.account["账号 2"], "pe"); a.Totals.NetDiamonds != 986_300+90_500 || a.GoodNet != 0 ||
		!slices.Equal(a.BadDays, []bjtime.Day{"2026-11-01", "2026-11-03", "2026-11-04"}) {
		t.Fatalf("%+v", a)
	}
	if a := win.Account(w.account["账号 1"], "pe"); a.GoodNet != a.Totals.NetDiamonds {
		t.Fatalf("%+v", a)
	}
	// 没过完（今天 2026-12-07）：今天以后的日子不算缺，但没过完。
	read("2026-11-22", "2026-12-21", "")
	if win.Ended() || win.Account(w.account["账号 1"], "pe").Totals.NetDiamonds != 999_999 {
		t.Fatalf("%+v", win)
	}
}
