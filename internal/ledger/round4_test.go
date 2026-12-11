package ledger

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
)

// 账本与接口的几处修复在账本这一层的样子。2026-11 结算期是 10-23 ~ 11-21，时钟在 12-07。

// H3：已经消失、卖过的作品在消失那天及之前没拉全的日子要确认才能算（修之前只是提醒，成员 0、公账 100；第五轮起消失那天
// 本身也拦：那天它在列表里待过一段）；消失那天以后的、没卖过的照旧只提醒。评审对照表"已消失，仍缺 11 月 1 日"和"停用账号且
// 作品已消失"两行。
func TestVanishedSoldGapsBeforeVanishingNeedConfirmation(t *testing.T) {
	for _, mode := range []string{"vanished", "disabled+vanished"} {
		t.Run(mode, func(t *testing.T) {
			w := newWorld(t)
			ctx := context.Background()
			rec := &auditCapture{}
			w.svc.Audit = rec.hook
			gear := w.listing["账号 1/pe/齿轮工坊"]
			w.setBank("账号 1", "pe", 100)
			w.dropFlow(gear, "2026-10-23", "2026-11-01")
			w.dropFlow(gear, "2026-11-20", "2026-11-21")
			// 11-20 记成消失：10-23 ~ 11-01 和 11-20 在那天及之前（拦），11-21 在那天以后（只提醒）。
			w.exec(`UPDATE listings SET missing_since = ? WHERE id = ?`, bjtime.MustParse("2026-11-20").Start().Add(time.Hour).Unix(), gear)
			if mode == "disabled+vanished" {
				w.exec(`UPDATE netease_accounts SET is_active = 0 WHERE id = ?`, w.account["账号 1"])
			}
			_, err := w.svc.Calculate(ctx, w.period.ID, nil)
			if codeOf(err) != "flow_incomplete" {
				t.Fatalf("卖过的、消失之前的缺口要拦：%v", err)
			}
			if e, _ := apperr.As(err); !strings.Contains(e.Message, "账号 1 手机版：1 个组件缺 11 天（齿轮工坊 2026-10-23 至 2026-11-01、2026-11-20）") {
				t.Fatalf("%s", e.Message)
			}
			c := w.check(w.detail(), "账号 1", "pe").Coverage
			if c.Components != 1 || c.Incomplete != 1 || c.MissingDays != 11 || c.FirstMissing != "2026-10-23" || c.Vanished != 1 ||
				c.VanishedMissingDays != 1 || len(c.Gaps) != 2 || !c.Gaps[0].Blocking || !c.Gaps[0].Vanished || c.Gaps[1].Blocking ||
				!c.Gaps[1].Vanished || c.Gaps[1].Ranges[0] != (DayRange{"2026-11-21", "2026-11-21"}) {
				t.Fatalf("覆盖：%+v", c)
			}
			res, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true})
			if err != nil || len(res.Incomplete) != 1 || len(res.Vanished) != 1 {
				t.Fatalf("%+v %v", res, err)
			}
			if a := rec.details["income.calculated"]; len(a) != 1 || !strings.Contains(a[0], `"vanished":true`) ||
				!strings.Contains(a[0], `"ranges":["2026-10-23~2026-11-01","2026-11-20~2026-11-20"]`) ||
				!strings.Contains(a[0], `"ranges":["2026-11-21~2026-11-21"]`) {
				t.Fatalf("审计：%v", rec.details["income.calculated"])
			}
		})
	}
}

// 没卖过的作品消失了，缺口只提醒，照旧不拦。
func TestVanishedUnsoldGapsOnlyRemind(t *testing.T) {
	w := newWorld(t)
	id := w.addItem("账号 1", "pe", catalog.RemoteItem{ItemID: "4600000000000000777", Name: "没卖过", Status: "online", OnlineTime: "2026-01-01"})
	w.saveFlow(id, "2026-10-23", "2026-11-05", 0)
	w.exec(`UPDATE listings SET missing_since = ? WHERE id = ?`, bjtime.MustParse("2026-11-20").Start().Unix(), id)
	w.setBank("账号 1", "pe", 100)
	res, err := w.svc.Calculate(context.Background(), w.period.ID, nil)
	if err != nil || len(res.Incomplete) != 0 || len(res.Vanished) != 1 || res.Vanished[0].VanishedMissingDays != 16 {
		t.Fatalf("%+v %v", res, err)
	}
}

// 没裁决的流水争议：详情里带出是哪件作品、哪天、库里和上游各几单；默认计算被拦（409 flow_incomplete，说明里写上）；
// 确认照算时争议列进审计。设了跳过拉取的平台上的争议一样拦（它的流水照常计入）。
func TestOpenDisputesShowInDetailAndBlockCalculation(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditCapture{}
	w.svc.Audit = rec.hook
	gear := w.listing["账号 1/pe/齿轮工坊"]
	a := bjtime.Day("2026-11-01")
	if sum := w.pull(gear, a, a, map[bjtime.Day]flow.Totals{a: {OrderCount: 1, GrossDiamonds: 1, NetDiamonds: 1}}); sum.Failed != 1 {
		t.Fatalf("%+v", sum)
	}
	w.setBank("账号 1", "pe", 100)
	d := w.detail()
	c := w.check(d, "账号 1", "pe").Coverage
	if len(c.Disputes) != 1 || c.Disputes[0].Day != a || c.Disputes[0].Stored.OrderCount != 10 || c.Disputes[0].Upstream.OrderCount != 1 ||
		c.Disputes[0].ComponentName != "齿轮工坊" || c.Disputes[0].Kind != flow.DisputeShrunk || c.Disputes[0].Batch == "" || !c.Blocks() ||
		c.Incomplete != 0 || c.MissingDays != 0 || len(c.Gaps) != 0 {
		t.Fatalf("争议（只算争议、不算缺失）：%+v", c)
	}
	if l := listingCheck(d, gear); l.Disputed != 1 || l.MissingDays != 0 || l.CoveredThrough != w.period.EndDay {
		t.Fatalf("%+v", l)
	}
	_, err := w.svc.Calculate(ctx, w.period.ID, nil)
	e, _ := apperr.As(err)
	if e == nil || e.Code != "flow_incomplete" || !strings.Contains(e.Message, "1 天流水有争议（齿轮工坊 2026-11-01 库里 10 单、上游 1 单）") {
		t.Fatalf("%v", err)
	}
	if _, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true}); err != nil {
		t.Fatal(err)
	}
	if got := rec.details["income.calculated"]; len(got) != 1 || !strings.Contains(got[0], `"disputed_days":1`) ||
		!strings.Contains(got[0], `"day":"2026-11-01","dispute_id":`) || !strings.Contains(got[0], `"stored_orders":10`) ||
		!strings.Contains(got[0], `"upstream_orders":1`) {
		t.Fatalf("审计：%v", got)
	}

	// 跳过拉取的电脑版上的争议：照样拦。
	pc := w.listing["账号 1/pc/齿轮工坊"]
	if err := w.cat.SetSkipSync(ctx, w.component["账号 1/齿轮工坊"], "pc", true); err != nil {
		t.Fatal(err)
	}
	w.exec(`INSERT INTO flow_disputes (listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds,
		old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds,
		new_refund_diamonds, new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
		VALUES (?, '2026-11-01', 'shrunk', 'b2', 10, 0, 412800, 0, 412800, 1, 2, 0, 3, 0, 3, 2, 3, 3)`, pc)
	w.setBank("账号 1", "pc", 100)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "flow_incomplete" {
		t.Fatalf("跳过拉取的平台上的争议也拦：%v", err)
	}
	if c := w.check(w.detail(), "账号 1", "pc").Coverage; len(c.Disputes) != 1 || c.Incomplete != 0 || !c.Blocks() {
		t.Fatalf("%+v", c)
	}
}

func listingCheck(d *Detail, listing int64) ListingCheck {
	for _, l := range d.Listings {
		if l.ListingID == listing {
			return l
		}
	}
	return ListingCheck{}
}

// 没录到账、按现在的流水一钻都没有、又有没裁决的争议的行：标"待核对"，整期不算结清（详情、列表同一口径）。
func TestDisputeMakesUnbankedRowUnverified(t *testing.T) {
	w := newWorld(t)
	other := w.listing["账号 3/pe/没登记的作品"]
	for _, l := range []string{"账号 3/pe/星辉矿业", "账号 3/pe/方块家具"} {
		w.exec(`UPDATE flow_daily SET order_count = 0, gross_diamonds = 0, net_diamonds = 0 WHERE listing_id = ?`, w.listing[l])
	}
	w.exec(`UPDATE flow_daily SET order_count = 0, gross_diamonds = 0, net_diamonds = 0 WHERE listing_id = ?`, other)
	w.exec(`INSERT INTO flow_disputes (listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds,
		old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds,
		new_refund_diamonds, new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
		VALUES (?, '2026-11-03', 'shrunk', 'b3', 1, 1, 5, 5, 0, 1, 0, 0, 0, 0, 0, 2, 3, 3)`, other)
	w.setBank("账号 1", "pc", 100)
	if _, err := w.svc.Calculate(context.Background(), w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	d := w.detail()
	if r := w.row(d, "账号 3", "pe"); !r.Unverified || d.Status != StatusPartial {
		t.Fatalf("%+v %s", r, d.Status)
	}
	wantSummaryMatchesDetail(t, w)
}

// H5（账本）：某个"账号 × 平台"在结算期结束之后一次完整的作品列表都没拿到过（一直只拿到不完整的），可能有没发现的作品：
// 默认计算要确认（409 item_list_unverified），确认照算时记进审计；拿到一次完整列表（新作品镜像进来）之后照常算。
// 结算期结束之前拿到的完整列表不算。（修之前直接算，成员拿 100，发现另一件卖了一样多的作品后应是 50。）
func TestItemListAfterPeriodEndIsRequired(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditCapture{}
	w.svc.Audit = rec.hook
	acct := w.account["账号 1"]
	w.exec(`DELETE FROM item_list_checks WHERE account_id = ? AND platform = 'pc'`, acct)
	w.setBank("账号 1", "pc", 100)
	var key string
	if err := w.conn.QueryRow(`SELECT item_id FROM listings WHERE account_id = ? AND platform = 'pc'`, acct).Scan(&key); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := w.cat.MirrorPartial(ctx, acct, "pc", []catalog.RemoteItem{{ItemID: key, Status: "online", OnlineTime: "2026-01-01"}}); err != nil {
			t.Fatal(err)
		}
	}
	_, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if e, _ := apperr.As(err); e == nil || e.Code != "item_list_unverified" || e.Status != 409 ||
		e.Message != "这一期结束之后没有拿到过完整的作品列表：账号 1 电脑版。" {
		t.Fatalf("%v", err)
	}
	if c := w.check(w.detail(), "账号 1", "pc"); c.ItemListAt != 0 || c.ItemListAfterEnd {
		t.Fatalf("%+v", c)
	}
	// 结算日当天拿到的完整列表：不在结算期结束之后。
	w.exec(`INSERT INTO item_list_checks (account_id, platform, complete_at) VALUES (?, 'pc', ?)`, acct,
		bjtime.MustParse("2026-11-21").Start().Add(23*time.Hour).Unix())
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "item_list_unverified" {
		t.Fatalf("%v", err)
	}
	res, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true})
	if err != nil || len(res.ItemListUnverified) != 1 || res.DistributableFen != 100 {
		t.Fatalf("%+v %v", res, err)
	}
	if a := rec.details["income.calculated"]; len(a) != 1 || !strings.Contains(a[0], `"item_list_unverified":[{"account_id":`) {
		t.Fatalf("审计：%v", a)
	}

	// 一次完整的列表：另一件作品出现了（同样卖了 412,800 钻），之后照常算，分母里有它。
	other := "4690000000099999999"
	if _, err := w.cat.MirrorListings(ctx, acct, "pc", []catalog.RemoteItem{
		{ItemID: key, Status: "online", OnlineTime: "2026-01-01"}, {ItemID: other, Status: "online", OnlineTime: "2026-01-01"},
	}); err != nil {
		t.Fatal(err)
	}
	var otherID int64
	if err := w.conn.QueryRow(`SELECT id FROM listings WHERE item_id = ?`, other).Scan(&otherID); err != nil {
		t.Fatal(err)
	}
	w.saveFlow(otherID, "2026-10-23", "2026-11-21", 412_800)
	c := w.check(w.detail(), "账号 1", "pc")
	if c.ItemListAt != w.now.Unix() || !c.ItemListAfterEnd {
		t.Fatalf("%+v", c)
	}
	res, err = w.svc.Calculate(ctx, w.period.ID, nil)
	if err != nil || res.DistributableFen != 50 || len(res.ItemListUnverified) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

// 没结束的期只回答 period_not_ended（结束之后的作品列表不可能有，不另外要求），确认照算时也不记作品列表。
func TestUnfinishedPeriodDoesNotAskForItemList(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	dec, err := w.svc.CreatePeriod(ctx, 2026, 12, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, l := range w.listing {
		w.saveFlow(l, "2026-11-22", "2026-12-06", 0)
	}
	fen := int64(10)
	if err := w.svc.SetBankAmount(ctx, dec.ID, w.account["账号 3"], "pe", &fen, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Calculate(ctx, dec.ID, nil); codeOf(err) != "period_not_ended" {
		t.Fatalf("%v", err)
	}
	if res, err := w.svc.CalculateWith(ctx, dec.ID, CalcOptions{AcceptIncomplete: true}); err != nil || len(res.ItemListUnverified) != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

// H7（报表）：单件作品跨两天各 2^62 钻，SQLite 求和越界：回答 422 amount_overflow，什么都不写；详情、列表同样。
// （修之前是 SQL logic error: integer overflow，500。）
func TestSQLSumOverflowIsAmountOverflow(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.listing["账号 1/pc/齿轮工坊"]
	w.setBank("账号 1", "pc", 100)
	for _, day := range []bjtime.Day{"2026-11-01", "2026-11-02"} {
		if err := w.fl.SaveRange(ctx, id, day, day, map[bjtime.Day]flow.Totals{day: {OrderCount: 1, GrossDiamonds: 1 << 62, NetDiamonds: 1 << 62}}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "amount_overflow" {
		t.Fatalf("%v", err)
	}
	if n := countRows(t, w.conn, `SELECT COUNT(*) FROM period_accounts WHERE calculated_at IS NOT NULL`); n != 0 {
		t.Fatalf("什么都不写：%d", n)
	}
	if _, err := w.svc.Detail(ctx, w.period.ID); codeOf(err) != "amount_overflow" {
		t.Fatalf("%v", err)
	}
	if _, err := w.svc.Summaries(ctx); codeOf(err) != "amount_overflow" {
		t.Fatalf("%v", err)
	}
}

// L1：到账 1 分、丙 20% 舍入后定格了一行 0 分的应得，之后停用：管理员的全年表和丙自己的年报都列出他（有过应得行）。
// 一条记录都没有的停用成员两边都不列。（修之前管理员表里没有他，个人表里有。）
func TestYearEndListsZeroShareRowsConsistently(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pc", 1)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	w.deactivate("丙")
	w.deactivate("丁")
	if n := countRows(t, w.conn, `SELECT COUNT(*) FROM period_shares WHERE member_id = ? AND earned_fen = 0`, w.member["丙"]); n != 1 {
		t.Fatalf("0 分的应得行：%d", n)
	}
	all, err := w.svc.YearEnd(ctx, 2026, 0)
	if err != nil {
		t.Fatal(err)
	}
	listed := map[int64]bool{}
	for _, r := range all {
		listed[r.MemberID] = true
	}
	if !listed[w.member["丙"]] || listed[w.member["丁"]] {
		t.Fatalf("管理员的全年表：%+v", all)
	}
	for name, want := range map[string]int{"丙": 1, "丁": 0} {
		own, err := w.svc.YearEnd(ctx, 2026, w.member[name])
		if err != nil || len(own) != want {
			t.Fatalf("%s 自己的年报：%+v %v", name, own, err)
		}
	}
}

// H9：带请求编号的打款删掉以后，迟到的同一个请求不再记一笔（409 payment_deleted），余额不变；同一个编号内容不一样仍是
// request_id_conflict；30 个并发只记一笔。（修之前删掉 #1 再送同一个请求，记成 #2，余额又少 125 分。）
func TestDeletedPaymentRequestIsNotReplayed(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.member["乙"]
	in := PaymentInput{MemberID: id, AmountFen: 125, PaymentDate: "2026-10-01", RequestID: "one"}
	var wg sync.WaitGroup
	for range 30 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := w.svc.CreatePayment(ctx, in, nil); err != nil {
				t.Error(err)
			}
		}()
	}
	wg.Wait()
	ps, n, err := w.svc.ListPayments(ctx, PaymentFilter{MemberID: id})
	if err != nil || n != 1 || len(ps) != 1 {
		t.Fatalf("%d %v", n, err)
	}
	again, err := w.svc.CreatePayment(ctx, in, nil)
	if err != nil || again.ID != ps[0].ID {
		t.Fatalf("重复提交回答第一次那一笔：%+v %v", again, err)
	}
	if _, err := w.svc.DeletePayment(ctx, ps[0].ID); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.CreatePayment(ctx, in, nil); codeOf(err) != "payment_deleted" {
		t.Fatalf("删掉之后的迟到请求：%v", err)
	}
	other := in
	other.AmountFen = 126
	if _, err := w.svc.CreatePayment(ctx, other, nil); codeOf(err) != "request_id_conflict" {
		t.Fatalf("%v", err)
	}
	if n := countRows(t, w.conn, `SELECT COUNT(*) FROM payments WHERE member_id = ?`, id); n != 0 {
		t.Fatalf("不该再记：%d", n)
	}
	// 0004 之前记下、只在 payments 里有编号的：照样认得。
	w.exec(`INSERT INTO payments (member_id, amount_fen, payment_date, request_id, created_at) VALUES (?, 300, '2026-10-02', 'old', 0)`, id)
	if p, err := w.svc.CreatePayment(ctx, PaymentInput{MemberID: id, AmountFen: 300, PaymentDate: "2026-10-02", RequestID: "old"}, nil); err != nil || p.AmountFen != 300 {
		t.Fatalf("%+v %v", p, err)
	}
	if n := countRows(t, w.conn, `SELECT COUNT(*) FROM payments WHERE member_id = ?`, id); n != 1 {
		t.Fatalf("%d", n)
	}
}

// F5：库里有 1999 年的历史打款：有数据的年份里有 1999，那一年的年终结算能打开；没有数据的更早年份照旧 400 bad_year。
// （修之前年份列表里有 1999，打开却是"年份应在 2000–2100 之间"。）
func TestYearEndOpensTheEarliestYearWithData(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if _, err := w.svc.YearEnd(ctx, 1999, 0); codeOf(err) != "bad_year" {
		t.Fatalf("没有数据的年份：%v", err)
	}
	w.exec(`INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (?, 77, '1999-12-31', 0)`, w.member["甲"])
	years, err := w.svc.Years(ctx, YearScope{All: true}, YearScope{All: true})
	if err != nil || years[len(years)-1] != 1999 {
		t.Fatalf("%v %v", years, err)
	}
	rows, err := w.svc.YearEnd(ctx, 1999, 0)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, r := range rows {
		if r.MemberID == w.member["甲"] {
			found = r.PaidFen == 77
		}
	}
	if !found {
		t.Fatalf("%+v", rows)
	}
	if _, err := w.svc.YearEnd(ctx, 1998, 0); codeOf(err) != "bad_year" {
		t.Fatalf("%v", err)
	}
	if e, _ := apperr.As(func() error { _, err := w.svc.YearEnd(ctx, 2101, 0); return err }()); e == nil || e.Message != "年份应在 1999–2100 之间" {
		t.Fatalf("%+v", e)
	}
}

// H10：同一个 Reader 里的几次读是同一个时刻的库：读完详情之后有人改了到账，同一个 Reader 读到的应得明细和打款分摊仍是改之前的。
func TestReaderSeesOneSnapshot(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pc", 100)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	jia := w.member["甲"]
	err := w.svc.Read(ctx, func(r *Reader) error {
		d, err := r.Detail(ctx, w.period.ID)
		if err != nil {
			return err
		}
		w.setBank("账号 1", "pc", 1000) // 另一个连接里提交
		items, err := r.ShareItems(ctx, w.period.ID, jia)
		if err != nil {
			return err
		}
		payouts, err := r.Payouts(ctx, jia)
		if err != nil {
			return err
		}
		var earned, sum int64
		for _, m := range d.MemberShares {
			if m.MemberID == jia {
				earned = m.EarnedFen
			}
		}
		for _, it := range items {
			sum += it.EarnedFen
		}
		if earned != 40 || sum != 40 || len(payouts[jia]) != 1 || payouts[jia][0].UnpaidFen != 40 {
			t.Fatalf("同一个时刻：%d %d %+v", earned, sum, payouts[jia])
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if got := w.memberTotals(w.detail()); got["甲"] != 400 {
		t.Fatalf("改完以后：%v", got)
	}
}

// 有没裁决的争议的日子只算争议、不算缺失（它的取数时刻被清成了 0，但再拉一次上游还是给同一个值，只能裁决）：同一个"账号 ×
// 平台"里 11-10 真没拉到、11-01 有争议——缺失 1 天、争议 1 天，缺口清单只有 11-10，争议清单只有 11-01，互不重复；默认计算
// 被拦，说明里各写各的；确认照算的结果和审计里缺失和争议也各算各的。裁决（保留库里的）之后争议清零、缺失照旧，计算照样被拦，
// 说明里只剩缺失。
func TestDisputedDaysAreNotCountedAsMissing(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditCapture{}
	w.svc.Audit = rec.hook
	gear := w.listing["账号 1/pe/齿轮工坊"]
	a := bjtime.Day("2026-11-01")
	if sum := w.pull(gear, a, a, map[bjtime.Day]flow.Totals{a: {OrderCount: 1, GrossDiamonds: 1, NetDiamonds: 1}}); sum.Failed != 1 {
		t.Fatalf("%+v", sum)
	}
	w.dropFlow(gear, "2026-11-10", "2026-11-10")
	w.setBank("账号 1", "pe", 100)

	d := w.detail()
	c := w.check(d, "账号 1", "pe").Coverage
	if c.Incomplete != 1 || c.MissingDays != 1 || c.FirstMissing != "2026-11-10" || len(c.Gaps) != 1 ||
		c.Gaps[0].Ranges[0] != (DayRange{"2026-11-10", "2026-11-10"}) || len(c.Disputes) != 1 || c.Disputes[0].Day != a {
		t.Fatalf("缺失 1 天、争议 1 天：%+v", c)
	}
	if l := listingCheck(d, gear); l.MissingDays != 1 || l.Disputed != 1 || l.CoveredThrough != "2026-11-09" {
		t.Fatalf("%+v", l)
	}
	if r := w.record(d, gear); r.MissingDays != 1 || r.CoveredThrough != "2026-11-09" {
		t.Fatalf("组件明细：%+v", r)
	}
	_, err := w.svc.Calculate(ctx, w.period.ID, nil)
	e, _ := apperr.As(err)
	if e == nil || e.Code != "flow_incomplete" || e.Message != "流水没拉全，有没裁决的流水争议：账号 1 手机版：1 个组件缺 1 天（齿轮工坊 2026-11-10），"+
		"1 天流水有争议（齿轮工坊 2026-11-01 库里 10 单、上游 1 单）。" {
		t.Fatalf("%v", err)
	}
	res, err := w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true})
	if err != nil || len(res.Incomplete) != 1 || res.Incomplete[0].MissingDays != 1 || len(res.Incomplete[0].Disputes) != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	if got := rec.details["income.calculated"]; len(got) != 1 || !strings.Contains(got[0], `"missing_days":1`) ||
		!strings.Contains(got[0], `"disputed_days":1`) || !strings.Contains(got[0], `"ranges":["2026-11-10~2026-11-10"]`) {
		t.Fatalf("审计：%v", got)
	}

	// 11-10 还缺着（争议日之后的日子没全拉过）：保留先挡下；采用上游的照常。
	if _, err := w.fl.ResolveDisputes(ctx, flow.DisputeSelection{ListingID: gear, From: a, To: a}, flow.ResolveKeep, nil); codeOf(err) != "keep_needs_pull" ||
		err.Error() != "先拉到今天再保留：2026-11-01（2026-11-10 没重新拉过）" {
		t.Fatalf("%v", err)
	}
	if _, err := w.fl.ResolveDisputes(ctx, flow.DisputeSelection{ListingID: gear, From: a, To: a}, flow.ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	d = w.detail()
	if c := w.check(d, "账号 1", "pe").Coverage; c.MissingDays != 1 || len(c.Disputes) != 0 || c.FirstMissing != "2026-11-10" {
		t.Fatalf("裁决之后：%+v", c)
	}
	if l := listingCheck(d, gear); l.MissingDays != 1 || l.Disputed != 0 {
		t.Fatalf("%+v", l)
	}
	_, err = w.svc.Calculate(ctx, w.period.ID, nil)
	if e, _ := apperr.As(err); e == nil || e.Code != "flow_incomplete" || e.Message != "流水没拉全：账号 1 手机版：1 个组件缺 1 天（齿轮工坊 2026-11-10）。" {
		t.Fatalf("%v", err)
	}
}

// 争议采用了上游的、而上游那次是在当天取的（没过完那一天）：裁决之后这一天按它的取数时刻判断，算缺失。
func TestResolvedDisputeDayIsJudgedByItsFetchTime(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	gear := w.listing["账号 1/pe/齿轮工坊"]
	w.exec(`INSERT INTO flow_disputes (listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds,
		old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds,
		new_refund_diamonds, new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
		SELECT listing_id, day, 'shrunk', 'b1', order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds, fetched_at,
		       1, 0, 1, 0, 1, ?, 1, 1 FROM flow_daily WHERE listing_id = ? AND day = '2026-11-01'`,
		bjtime.MustParse("2026-11-01").Start().Add(12*time.Hour).Unix(), gear)
	w.exec(`UPDATE flow_daily SET fetched_at = 0 WHERE listing_id = ? AND day = '2026-11-01'`, gear)
	if c := w.check(w.detail(), "账号 1", "pe").Coverage; c.MissingDays != 0 || len(c.Disputes) != 1 {
		t.Fatalf("裁决之前只算争议：%+v", c)
	}
	if _, err := w.fl.ResolveDisputes(ctx, flow.DisputeSelection{Batch: "b1"}, flow.ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	if c := w.check(w.detail(), "账号 1", "pe").Coverage; c.MissingDays != 1 || c.FirstMissing != "2026-11-01" || len(c.Disputes) != 0 {
		t.Fatalf("裁决之后按取数时刻判断：%+v", c)
	}
}
