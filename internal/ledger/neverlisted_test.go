package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/flow"
)

// 这个文件测结算期的流水检查怎么看待从未上架的、结算期中途才上架的作品。2026-11 结算期是 10-23 ~ 11-21，时钟在 12-07。

// addItem 让账号 account 在 platform 上多一件作品 item（网易状态、上架时间照 item 写），返回它的 listing ID。
func (w *world) addItem(account, platform string, item catalog.RemoteItem) int64 {
	w.t.Helper()
	var got catalog.Ensured
	err := db.Tx(context.Background(), w.conn, func(tx *sql.Tx) error {
		var err error
		got, err = w.cat.EnsureListing(context.Background(), tx, w.account[account], platform, item)
		return err
	})
	if err != nil {
		w.t.Fatal(err)
	}
	return got.ListingID
}

// observe 让平台在 at 这一刻的网易作品列表（不完整的）里看到 account 在 platform 上的作品 item，返回它的 listing ID；时钟回到原处。
func (w *world) observe(account, platform string, at time.Time, item catalog.RemoteItem) int64 {
	w.t.Helper()
	orig := w.now
	defer func() { w.now = orig }()
	w.now = at
	if _, err := w.cat.MirrorPartial(context.Background(), w.account[account], platform, []catalog.RemoteItem{item}); err != nil {
		w.t.Fatal(err)
	}
	var id int64
	if err := w.conn.QueryRow(`SELECT id FROM listings WHERE account_id = ? AND platform = ? AND item_id = ?`,
		w.account[account], platform, item.ItemID).Scan(&id); err != nil {
		w.t.Fatal(err)
	}
	return id
}

// bj 是北京日期 day 的 hour 点。
func bj(day string, hour int) time.Time {
	return bjtime.MustParse(day).Start().Add(time.Duration(hour) * time.Hour)
}

// saveFlow 在 w.now 写入 listing 在 [from, to] 的流水（net 记在 from 那天，别的日子是 0）：在这些日子结束以后写的，都算拉全了。
func (w *world) saveFlow(listing int64, from, to string, net int64) {
	w.t.Helper()
	days := map[bjtime.Day]flow.Totals{bjtime.Day(from): {OrderCount: 1, GrossDiamonds: net, NetDiamonds: net}}
	if net == 0 {
		days = nil
	}
	if err := w.fl.SaveRange(context.Background(), listing, bjtime.Day(from), bjtime.Day(to), days); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) record(d *Detail, listing int64) RecordRow {
	w.t.Helper()
	for _, r := range d.Records {
		if r.ListingID == listing {
			return r
		}
	}
	w.t.Fatalf("详情里没有 listing %d", listing)
	return RecordRow{}
}

// 从未上架的作品一天流水都没有：流水检查不算它（不算"要拉流水的组件"，不算缺），计算不拦，算后也没有差异。
// （负责人看到的：7 个从未上架的作品各缺 16 天，"流水没拉全"拦着计算。修之前这里回答 flow_incomplete。）
func TestCoverageIgnoresNeverListed(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	never := w.addItem("账号 1", "pe", catalog.RemoteItem{ItemID: "4690000000000000001", Name: "还在审核", Status: "reviewing"})
	w.addItem("账号 1", "pe", catalog.RemoteItem{ItemID: "4690000000000000002", Name: "待提交", Status: "init", OnlineTime: " "})

	d := w.detail()
	c := w.check(d, "账号 1", "pe")
	if c.Coverage.Components != 2 || !c.Coverage.Complete() || len(c.Coverage.Gaps) != 0 {
		t.Fatalf("从未上架的不算：%+v", c.Coverage)
	}
	if r := w.record(d, never); r.MissingDays != 0 || r.CoveredThrough != "" || r.Totals != (flow.Totals{}) {
		t.Fatalf("从未上架的那一行：%+v", r)
	}
	w.setBank("账号 1", "pe", 663_432)
	w.setBank("账号 1", "pc", 136_224)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatalf("不该拦：%v", err)
	}
	if drift := w.check(w.detail(), "账号 1", "pe").Drift; drift == nil || drift.Changed() || drift.DiffDiamonds != 0 {
		t.Fatalf("算后没有差异：%+v", drift)
	}
}

// 结算期还没结束、某个"账号 × 平台"下只有从未上架的作品：它的流水检查没有缺口，但"这一期还没结束"是单独的事实，
// 照样要确认（F2），照算时记下还剩几天。
func TestUnfinishedPeriodWithOnlyNeverListed(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	dec, err := w.svc.CreatePeriod(ctx, 2026, 12, nil) // 11-22 ~ 12-22
	if err != nil {
		t.Fatal(err)
	}
	w.addItem("账号 3", "pc", catalog.RemoteItem{ItemID: "4690000000000000003", Name: "电脑版新作", Status: "self_test"})
	fen := int64(0)
	if err := w.svc.SetBankAmount(ctx, dec.ID, w.account["账号 3"], "pc", &fen, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Calculate(ctx, dec.ID, nil); codeOf(err) != "period_not_ended" {
		t.Fatalf("没结束要确认：%v", err)
	}
	if res, err := w.svc.CalculateWith(ctx, dec.ID, CalcOptions{AcceptIncomplete: true}); err != nil || res.Rows != 1 ||
		res.Unfinished != 16 || len(res.Incomplete) != 0 {
		t.Fatalf("%+v, %v", res, err)
	}
}

// 结算期中途才上架（11-01 15:00 上架）：上架那天之前的 10-23 ~ 10-31 没有销售，不算没拉全；上架那天和之后的缺口照样拦。
// （修之前这 9 天算缺，计算被拦，而这几天永远拉不出东西来。）
func TestListedMidPeriodCountsFromListingDay(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	// 平台在网易作品列表里确认过它还没上架（11-01 上午），后来亲眼看见它上架（第五轮起下限是确认没上架的那一天）。
	mid := w.observe("账号 2", "pe", bj("2026-11-01", 10), catalog.RemoteItem{ItemID: "4690000000000000004", Name: "中途上架", Status: "reviewing"})
	w.observe("账号 2", "pe", bj("2026-11-02", 10), catalog.RemoteItem{ItemID: "4690000000000000004", Name: "中途上架", Status: "online",
		OnlineTime: "2026-11-01 15:00:00"})
	w.saveFlow(mid, "2026-11-01", "2026-11-21", 5_000)

	d := w.detail()
	if c := w.check(d, "账号 2", "pe"); c.Coverage.Components != 4 || !c.Coverage.Complete() {
		t.Fatalf("上架之前的日子不算缺：%+v", c.Coverage)
	}
	if r := w.record(d, mid); r.MissingDays != 0 || r.CoveredThrough != "2026-11-21" || r.Totals.NetDiamonds != 5_000 {
		t.Fatalf("那一行：%+v", r)
	}

	// 上架那天和之后的缺口照样算：缺的就是这两天，不连带上架之前的日子。
	w.dropFlow(mid, "2026-11-01", "2026-11-01")
	w.dropFlow(mid, "2026-11-10", "2026-11-10")
	c := w.check(w.detail(), "账号 2", "pe")
	if c.Coverage.Incomplete != 1 || c.Coverage.MissingDays != 2 || c.Coverage.FirstMissing != "2026-11-01" ||
		fmt.Sprint(c.Coverage.Gaps[0].Ranges) != "[{2026-11-01 2026-11-01} {2026-11-10 2026-11-10}]" {
		t.Fatalf("上架之后的缺口：%+v", c.Coverage)
	}
	w.setBank("账号 2", "pe", 528_561)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "flow_incomplete" || !strings.Contains(err.Error(), "中途上架 2026-11-01、2026-11-10") {
		t.Fatalf("上架之后的缺口要拦：%v", err)
	}
	w.saveFlow(mid, "2026-11-01", "2026-11-21", 5_000)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatalf("补上以后：%v", err)
	}
}

// 上架时间拿不准时宁可多要求：上架那天之前就有过订单（上架时间可能是重新上架的时间）、格式认不出来的，结算期里每天都算。
func TestListingDayNotTrustedCountsEveryDay(t *testing.T) {
	w := newWorld(t)
	relisted := w.addItem("账号 3", "pe", catalog.RemoteItem{ItemID: "4690000000000000005", Name: "重新上架", Status: "online",
		OnlineTime: "2026-11-10 10:00:00"})
	w.saveFlow(relisted, "2026-10-23", "2026-10-25", 300) // 10-23 有订单：10-26 起没拉到
	w.saveFlow(relisted, "2026-11-10", "2026-11-21", 0)
	odd := w.addItem("账号 3", "pe", catalog.RemoteItem{ItemID: "4690000000000000006", Name: "格式不认识", Status: "online",
		OnlineTime: "下周三"})
	w.saveFlow(odd, "2026-11-10", "2026-11-21", 0)

	d := w.detail()
	if r := w.record(d, relisted); r.MissingDays != 15 || r.CoveredThrough != "2026-10-25" {
		t.Fatalf("之前有订单的：%+v", r)
	}
	if r := w.record(d, odd); r.MissingDays != 18 || r.CoveredThrough != "" {
		t.Fatalf("格式认不出来的：%+v", r)
	}
}

// 万一从未上架的作品在库里有过订单（网易下架时清空了上架时间之类）：不按从未上架处理——金额照常计入、照常定格，
// 拉全了没有照常检查（第三轮加的保险：修之前它不算"要拉流水的作品"，三天以外的缺口没人管）。
func TestNeverListedFlowIsStillCounted(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	odd := w.addItem("账号 3", "pe", catalog.RemoteItem{ItemID: "4690000000000000007", Name: "状态不对", Status: "reject"})
	w.saveFlow(odd, "2026-11-01", "2026-11-03", 7_000) // 只有三天的行：其余的日子算缺

	before := w.row(w.detail(), "账号 3", "pe").TotalDiamonds
	if before != 301_200+110_400+27_300+7_000 {
		t.Fatalf("实时合计要算上它：%d", before)
	}
	if c := w.check(w.detail(), "账号 3", "pe"); c.Coverage.Components != 4 || c.Coverage.Incomplete != 1 || c.Coverage.MissingDays != 27 {
		t.Fatalf("照常检查：%+v", c.Coverage)
	}
	w.setBank("账号 3", "pe", 100_000)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "flow_incomplete" {
		t.Fatalf("缺口照样拦：%v", err)
	}
	w.saveFlow(odd, "2026-10-23", "2026-10-31", 0)
	w.saveFlow(odd, "2026-11-04", "2026-11-21", 0)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	d := w.detail()
	if r := w.row(d, "账号 3", "pe"); r.TotalDiamonds != before {
		t.Fatalf("定格的合计要算上它：%+v", r)
	}
	if r := w.record(d, odd); !r.Frozen || r.Totals.NetDiamonds != 7_000 {
		t.Fatalf("定格了它的流水：%+v", r)
	}
	if drift := w.check(d, "账号 3", "pe").Drift; drift == nil || drift.Changed() {
		t.Fatalf("没有差异：%+v", drift)
	}
	// 算完以后它又多了流水：照样标出差异。
	w.now = w.now.Add(time.Hour)
	w.saveFlow(odd, "2026-11-04", "2026-11-04", 1_000)
	if drift := w.check(w.detail(), "账号 3", "pe").Drift; drift == nil || drift.Components != 1 || drift.DiffDiamonds != 1_000 {
		t.Fatalf("差异：%+v", drift)
	}
}
