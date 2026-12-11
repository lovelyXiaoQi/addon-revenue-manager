package ledger

import (
	"context"
	"database/sql"
	"io"
	"log/slog"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
)

// 上架历史在结算这一头的样子。2026-11 结算期是 10-23 ~ 11-21，时钟在 12-07；
// 齿轮工坊手机版有 1,932,400 钻（11-01），同账号没登记的作品 78,000 钻；到账 100 时成员分 96、公账 4。

// fixedSource 是只给流水的假来源：每次都回同样的按天数字。
type fixedSource struct{ days map[bjtime.Day]flow.Totals }

func (s fixedSource) DailyTotals(context.Context, int64, string, string, bjtime.Day, bjtime.Day) (map[bjtime.Day]flow.Totals, error) {
	return s.days, nil
}

func (s fixedSource) ListItems(context.Context, int64, string) (flow.ItemList, error) {
	panic("这个测试不刷新作品列表")
}

// worldSource 是 w.pull、w.pullVanished 的假来源：这次指定的窗口 [from, to] 里回 days（同 fixedSource）；窗口以外——产生了
// 争议之后接着拉到今天的那一段（flow.Syncer.pullOne）——当作上游没变，回库里现在的值，days 里有的照 days。
type worldSource struct {
	fixedSource
	conn     *sql.DB
	from, to bjtime.Day
}

func (s worldSource) DailyTotals(ctx context.Context, accountID int64, platform, itemID string, from, to bjtime.Day) (map[bjtime.Day]flow.Totals, error) {
	if from >= s.from && to <= s.to {
		return s.days, nil
	}
	rows, err := s.conn.QueryContext(ctx, `SELECT f.day, f.order_count, f.refund_count, f.gross_diamonds, f.refund_diamonds, f.net_diamonds
		FROM flow_daily f JOIN listings l ON l.id = f.listing_id
		WHERE l.account_id = ? AND l.platform = ? AND l.item_id = ? AND f.day BETWEEN ? AND ?`, accountID, platform, itemID, string(from), string(to))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := map[bjtime.Day]flow.Totals{}
	for rows.Next() {
		var day string
		var v flow.Totals
		if err := rows.Scan(&day, &v.OrderCount, &v.RefundCount, &v.GrossDiamonds, &v.RefundDiamonds, &v.NetDiamonds); err != nil {
			return nil, err
		}
		out[bjtime.Day(day)] = v
	}
	for d, v := range s.days {
		if d >= from && d <= to {
			out[d] = v
		}
	}
	return out, rows.Err()
}

func (w *world) pull(id int64, from, to bjtime.Day, days map[bjtime.Day]flow.Totals) flow.Summary {
	w.t.Helper()
	syncer := flow.NewSyncer(w.fl, w.cat, worldSource{fixedSource{days}, w.conn, from, to}, slog.New(slog.NewTextHandler(io.Discard, nil)))
	syncer.Now = w.svc.Now
	sum, err := syncer.SyncNow(context.Background(), flow.Filter{ListingIDs: []int64{id}}, from, to, nil)
	if err != nil {
		w.t.Fatal(err)
	}
	return sum
}

// 评审对照表的第 2、3、4 行：11-01 及以前的流水缺了，网易给的上架时间是 11-02（重新上架）、2099 年，或者下架时被清空
// ——这些都不是平台亲眼看见的上架，不能拿来豁免缺口：默认计算被拦。（修之前没有缺口、没有提醒，成员 0 分、公账 100。）
func TestUpstreamListingMetadataDoesNotExcuseGaps(t *testing.T) {
	for _, mode := range []string{"relisted", "future", "cleared"} {
		t.Run(mode, func(t *testing.T) {
			w := newWorld(t)
			id := w.listing["账号 1/pe/齿轮工坊"]
			w.setBank("账号 1", "pe", 100)
			w.exec("DELETE FROM flow_daily WHERE listing_id = ? AND day <= '2026-11-01'", id)
			switch mode {
			case "relisted":
				w.exec("UPDATE listings SET online_time = '2026-11-02' WHERE id = ?", id)
			case "future":
				w.exec("UPDATE listings SET online_time = '2099-12-01' WHERE id = ?", id)
			case "cleared":
				w.exec("UPDATE listings SET status = 'offline', online_time = NULL WHERE id = ?", id)
			}
			if _, err := w.svc.Calculate(context.Background(), w.period.ID, nil); codeOf(err) != "flow_incomplete" {
				t.Fatalf("%v", err)
			}
			if c := w.check(w.detail(), "账号 1", "pe"); c.Coverage.Incomplete != 1 || c.Coverage.MissingDays != 10 {
				t.Fatalf("%+v", c.Coverage)
			}
		})
	}
}

// 重拉时 11-01 变成 0 单：那一天记成争议、算没拉全，默认计算被拦（修之前拉取报了错，计算照样成员分 96）；按那次拉取
// 整组采用上游的以后，照新的流水算：成员 0 分（修之前没有采用的入口，确认照算只能按旧的 1,932,400 钻分）。
func TestDisputedDayBlocksSettlementUntilResolved(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.listing["账号 1/pe/齿轮工坊"]
	w.setBank("账号 1", "pe", 100)
	a, b := bjtime.Day("2026-11-01"), bjtime.Day("2026-11-02")
	if sum := w.pull(id, a, b, map[bjtime.Day]flow.Totals{b: {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}); sum.Failed != 1 {
		t.Fatalf("%+v", sum)
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "flow_incomplete" {
		t.Fatalf("有争议的日子要拦：%v", err)
	}
	disputes, err := w.fl.Disputes(ctx, flow.DisputeFilter{From: w.period.StartDay, To: w.period.EndDay, OpenOnly: true})
	if err != nil || len(disputes) != 1 || disputes[0].Day != a || disputes[0].Stored.NetDiamonds != 1_932_400 {
		t.Fatalf("%+v %v", disputes, err)
	}
	if _, err := w.fl.ResolveDisputes(ctx, flow.DisputeSelection{Batch: disputes[0].Batch}, flow.ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	res, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if err != nil || res.DistributableFen != 0 || res.CompanyFen != 100 {
		t.Fatalf("%+v %v", res, err)
	}
}

// 保留库里的：那一天重新算拉全，照旧的流水算（成员 96）。
func TestKeepingTheStoredValueLetsTheDaySettle(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.listing["账号 1/pe/齿轮工坊"]
	w.setBank("账号 1", "pe", 100)
	a := bjtime.Day("2026-11-01")
	for range 2 {
		w.pull(id, a, a, map[bjtime.Day]flow.Totals{a: {OrderCount: 1, GrossDiamonds: 1, NetDiamonds: 1}})
	}
	if _, err := w.fl.ResolveDisputes(ctx, flow.DisputeSelection{ListingID: id, From: a, To: a}, flow.ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	if res, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil || res.DistributableFen != 96 {
		t.Fatalf("%+v %v", res, err)
	}
}

// 10-31 在网易作品列表里还是审核中，11-04 看到已上架（网易说 11-01 上架），
// 11-05 下架、上架时间清空。下限始终是 10-31：只拉了 11-04 以后的，默认计算被拦；补上 11-02 的 412,800 钻之后成员、公账
// 各 50。（修之前下限从 11-01 挪到 11-04，11-01～11-03 不查，默认计算成员拿 100、公账 0。）
func TestListedBoundDoesNotMoveForward(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	account := w.account["账号 1"]
	orig := w.now
	observe := func(at bjtime.Day, status, online string) {
		t.Helper()
		w.now = at.Start().Add(9 * time.Hour)
		if _, err := w.cat.MirrorPartial(ctx, account, "pc", []catalog.RemoteItem{{ItemID: "1234", Name: "新增", Status: status, OnlineTime: online}}); err != nil {
			t.Fatal(err)
		}
	}
	observe("2026-10-31", "reviewing", "")
	observe("2026-11-04", "online", "2026-11-01")
	observe("2026-11-05", "offline", "")
	w.now = orig
	var id int64
	if err := w.conn.QueryRow(`SELECT id FROM listings WHERE item_id = '1234'`).Scan(&id); err != nil {
		t.Fatal(err)
	}
	starts, err := flow.ListingStarts(ctx, w.conn, []int64{id}, w.period.StartDay)
	if err != nil || starts[id].From != "2026-10-31" {
		t.Fatalf("下限：%+v %v", starts, err)
	}
	w.pull(id, "2026-11-04", w.period.EndDay, nil)
	w.setBank("账号 1", "pc", 100)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); codeOf(err) != "flow_incomplete" {
		t.Fatalf("10-31～11-03 没拉：%v", err)
	}
	w.pull(id, "2026-10-31", "2026-11-03", map[bjtime.Day]flow.Totals{"2026-11-02": {OrderCount: 1, GrossDiamonds: 412800, NetDiamonds: 412800}})
	r, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if err != nil || r.DistributableFen != 50 || r.CompanyFen != 50 {
		t.Fatalf("%+v %v", r, err)
	}
}
