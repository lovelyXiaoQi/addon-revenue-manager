package ledger

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math/big"
	"math/rand"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/flow"
)

// 账本与流水的新发现 1、2、4（见下面各条）落在账本的样子。复现测试原来断言的是修之前
// 的错误表现，这里改成断言修好之后的表现；随机性质测试保留。2026-11 结算期是 10-23 ~ 11-21，时钟在 12-07。

// 新发现 1，调度器的正常节奏：一笔 100 钻从旧期最后一天（11-21）挪到新期第一天（11-22）。平时的短窗口先拉到 11-22 变多（没有
// 争议），之后回补才拉到 11-21 变少（争议）。11-22 照样挂成那批争议的关联日：新期默认计算被拦（修之前照常通过、成员 50，同一笔
// 钱两期各分一次）；旧期的争议带着它。整批采用上游的之后新期照常算（成员 50），旧期定格的 50 有了 drift、由人决定重算。
func TestSplitPullMoveIsLinked(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.listing["账号 1/pe/齿轮工坊"]
	other := w.listing["账号 1/pe/没登记的作品"]
	a := w.period.EndDay
	b := a.AddDays(1)
	w.exec(`UPDATE flow_daily SET order_count = 0, gross_diamonds = 0, net_diamonds = 0 WHERE listing_id = ? AND day = '2026-11-01'`, id)
	w.exec(`UPDATE flow_daily SET gross_diamonds = 100, net_diamonds = 100 WHERE listing_id = ? AND day = '2026-11-01'`, other)
	if err := w.fl.SaveRange(ctx, id, a, b, map[bjtime.Day]flow.Totals{a: {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}); err != nil {
		t.Fatal(err)
	}
	w.setBank("账号 1", "pe", 100)
	if r, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil || r.DistributableFen != 50 {
		t.Fatalf("旧期：%+v %v", r, err)
	}
	moved := map[bjtime.Day]flow.Totals{b: {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}
	w.now = w.now.Add(time.Hour)
	if sum := w.pull(id, b, b, moved); sum.Failed != 0 { // 平时的短窗口（昨天、今天）
		t.Fatalf("%+v", sum)
	}
	w.now = w.now.Add(time.Hour)
	if sum := w.pull(id, a.AddDays(-30), b, moved); sum.Failed != 1 { // 回补
		t.Fatalf("%+v", sum)
	}
	next, err := w.svc.CreatePeriod(ctx, 2026, 12, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.now = next.EndDay.AddDays(2).Start()
	w.completeLists()
	w.pull(id, b.AddDays(1), next.EndDay, nil)
	w.pull(other, next.StartDay, next.EndDay, moved)
	if err := w.svc.SetBankAmount(ctx, next.ID, w.account["账号 1"], "pe", p64(100), nil); err != nil {
		t.Fatal(err)
	}
	nd, err := w.svc.Detail(ctx, next.ID)
	if err != nil {
		t.Fatal(err)
	}
	_, err = w.svc.Calculate(ctx, next.ID, nil)
	oc := w.check(w.detail(), "账号 1", "pe").Coverage
	if codeOf(err) != "flow_incomplete" || len(nd.Confirm.Links) != 1 || nd.Confirm.Links[0].Day != b || nd.Confirm.Links[0].OldOrders != 0 ||
		nd.Confirm.Links[0].NewOrders != 1 || nd.Confirm.Links[0].NewNet != 100 || len(nd.Confirm.Links[0].Disputes) != 1 ||
		len(oc.Disputes) != 1 || oc.Disputes[0].Day != a || len(oc.Disputes[0].LinkedDays) != 1 || oc.Disputes[0].LinkedDays[0].Day != b ||
		oc.Disputes[0].LinkedDays[0].Period != "2026-12" {
		t.Fatalf("新期 %v %+v；旧期 %+v", err, nd.Confirm, oc.Disputes)
	}
	if !strings.Contains(err.Error(), "齿轮工坊 2026-11-22 多 1 单，对应的争议在 2026-11 期 2026-11-21") {
		t.Fatalf("%v", err)
	}
	open, err := w.fl.Disputes(ctx, flow.DisputeFilter{OpenOnly: true})
	if err != nil || len(open) != 1 {
		t.Fatalf("%+v %v", open, err)
	}
	if _, err := w.fl.ResolveDisputesSeen(ctx, flow.DisputeSelection{Batch: open[0].Batch}, map[int64]int64{open[0].ID: open[0].Version},
		flow.ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	if r, err := w.svc.Calculate(ctx, next.ID, nil); err != nil || r.DistributableFen != 50 {
		t.Fatalf("新期：%+v %v", r, err)
	}
	if !w.check(w.detail(), "账号 1", "pe").Drift.Changed() {
		t.Fatal("旧期定格之后 11-21 变成 0 单，应有 drift")
	}
}

// 重新拉取这一期（窗口是整期）：同一期里一天变少（争议），另一天变多——关联日挂在同一期，默认计算被拦；保留库里的之后不再拦。
func TestPeriodResyncLinksGrowth(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.listing["账号 1/pe/齿轮工坊"]
	w.setBank("账号 1", "pe", 100)
	var stored flow.Totals
	if err := w.conn.QueryRow(`SELECT order_count, net_diamonds FROM flow_daily WHERE listing_id = ? AND day = '2026-11-01'`, id).
		Scan(&stored.OrderCount, &stored.NetDiamonds); err != nil || stored.OrderCount == 0 {
		t.Fatalf("准备：%+v %v", stored, err)
	}
	reply := map[bjtime.Day]flow.Totals{}
	rows, err := w.conn.Query(`SELECT day, order_count, refund_count, gross_diamonds, refund_diamonds, net_diamonds FROM flow_daily
		WHERE listing_id = ? AND day BETWEEN ? AND ?`, id, string(w.period.StartDay), string(w.period.EndDay))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
		var day string
		var v flow.Totals
		if err := rows.Scan(&day, &v.OrderCount, &v.RefundCount, &v.GrossDiamonds, &v.RefundDiamonds, &v.NetDiamonds); err != nil {
			t.Fatal(err)
		}
		reply[bjtime.Day(day)] = v
	}
	rows.Close()
	reply["2026-11-01"] = flow.Totals{OrderCount: stored.OrderCount - 1, GrossDiamonds: 1, NetDiamonds: 1}
	grown := reply["2026-11-10"]
	grown.OrderCount++
	grown.GrossDiamonds += 50
	grown.NetDiamonds += 50
	reply["2026-11-10"] = grown
	w.now = w.now.Add(time.Hour)
	if sum := w.pull(id, w.period.StartDay, w.period.EndDay, reply); sum.Failed != 1 {
		t.Fatalf("%+v", sum)
	}
	c := w.check(w.detail(), "账号 1", "pe").Coverage
	_, calcErr := w.svc.Calculate(ctx, w.period.ID, nil)
	if len(c.Disputes) != 1 || c.Disputes[0].Day != "2026-11-01" || len(c.Links) != 1 || c.Links[0].Day != "2026-11-10" ||
		c.Links[0].NewOrders-c.Links[0].OldOrders != 1 || c.Links[0].NewNet-c.Links[0].OldNet != 50 || codeOf(calcErr) != "flow_incomplete" {
		t.Fatalf("%+v %v", c, calcErr)
	}
	open, _ := w.fl.Disputes(ctx, flow.DisputeFilter{OpenOnly: true})
	if _, err := w.fl.ResolveDisputesSeen(ctx, flow.DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version},
		flow.ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	if c := w.check(w.detail(), "账号 1", "pe").Coverage; len(c.Links) != 0 || len(c.Disputes) != 0 {
		t.Fatalf("保留之后：%+v", c)
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
}

// 新发现 2：10-31 没拉到，11-01 的零单被"保留库里的"否掉之后，重新拉取这一期（窗口一定含 11-01）上游给的还是同一段空回复。
// 修之前整段不写、拉取却算成功，默认计算一直 flow_incomplete、没有可裁决的东西。现在 10-31 记成相邻日不可信的争议（库里没有、
// 上游 0 单），拉取算失败；计算的拒绝写明原因；采用上游的之后 10-31 拉全、默认计算通过，之后再拉不再问。
func TestKeptLeadNeighborBecomesADispute(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	id := w.listing["账号 1/pe/齿轮工坊"]
	w.dropFlow(id, "2026-10-31", "2026-10-31")
	w.setBank("账号 1", "pe", 100)
	if sum := w.pull(id, w.period.StartDay, w.period.EndDay, nil); sum.Failed != 1 {
		t.Fatalf("11-01 应成争议：%+v", sum)
	}
	open, err := w.fl.Disputes(ctx, flow.DisputeFilter{OpenOnly: true})
	if err != nil || len(open) != 1 {
		t.Fatalf("%+v %v", open, err)
	}
	if _, err := w.fl.ResolveDisputesSeen(ctx, flow.DisputeSelection{IDs: []int64{open[0].ID}}, map[int64]int64{open[0].ID: open[0].Version},
		flow.ResolveKeep, nil); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 2; i++ {
		w.now = w.now.Add(time.Hour)
		if sum := w.pull(id, w.period.StartDay, w.period.EndDay, nil); sum.Failed != 1 || sum.Succeeded != 0 {
			t.Fatalf("重新拉取这一期：%+v", sum)
		}
	}
	c := w.check(w.detail(), "账号 1", "pe").Coverage
	_, err = w.svc.Calculate(ctx, w.period.ID, nil)
	if c.MissingDays != 0 || len(c.Disputes) != 1 || c.Disputes[0].Day != "2026-10-31" || c.Disputes[0].Kind != flow.DisputeUntrusted ||
		!c.Disputes[0].StoredMissing || c.Disputes[0].Version != 1 || codeOf(err) != "flow_incomplete" ||
		!strings.Contains(err.Error(), "齿轮工坊 2026-10-31 库里没有、上游 0 单（相邻日的上游值被否过，未采信）") {
		t.Fatalf("%+v %v", c, err)
	}
	d := c.Disputes[0]
	if _, err := w.fl.ResolveDisputesSeen(ctx, flow.DisputeSelection{IDs: []int64{d.ID}}, map[int64]int64{d.ID: d.Version},
		flow.ResolveKeep, nil); codeOf(err) != "bad_decision" {
		t.Fatalf("不能保留：%v", err)
	}
	if _, err := w.fl.ResolveDisputesSeen(ctx, flow.DisputeSelection{IDs: []int64{d.ID}}, map[int64]int64{d.ID: d.Version},
		flow.ResolveAccept, nil); err != nil {
		t.Fatal(err)
	}
	if c := w.check(w.detail(), "账号 1", "pe").Coverage; c.Blocks() {
		t.Fatalf("采用之后：%+v", c)
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	w.now = w.now.Add(time.Hour)
	if sum := w.pull(id, w.period.StartDay, w.period.EndDay, nil); sum.Failed != 0 || sum.Succeeded != 1 {
		t.Fatalf("之后不再问：%+v", sum)
	}
}

// 新发现 4：确认照算的摘要带着关联日变多之前和此刻的量、那批争议的版本。预览时关联日 11-22 多 1 单（100 钻），之后同一批争议
// 再被拉到一次、11-22 变成 5 单（500 钻）：拿预览时的摘要确认照算回答 confirm_stale（修之前照算、按 500 钻定格），带回此刻的；
// 拿此刻的确认照算按 500 钻算，审计能还原确认的内容。
func TestConfirmDigestCarriesLinkGrowth(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	rec := &auditCapture{}
	w.svc.Audit = rec.hook
	id := w.listing["账号 1/pe/齿轮工坊"]
	other := w.listing["账号 1/pe/没登记的作品"]
	a := w.period.EndDay
	b := a.AddDays(1)
	w.exec(`UPDATE flow_daily SET order_count = 0, gross_diamonds = 0, net_diamonds = 0 WHERE listing_id = ? AND day = '2026-11-01'`, id)
	if err := w.fl.SaveRange(ctx, id, a, b, map[bjtime.Day]flow.Totals{a: {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}); err != nil {
		t.Fatal(err)
	}
	w.now = w.now.Add(time.Hour)
	if sum := w.pull(id, a, b, map[bjtime.Day]flow.Totals{b: {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}); sum.Failed != 1 {
		t.Fatalf("%+v", sum)
	}
	next, err := w.svc.CreatePeriod(ctx, 2026, 12, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.now = next.EndDay.AddDays(2).Start()
	w.completeLists()
	w.pull(id, b.AddDays(1), next.EndDay, nil)
	w.pull(other, next.StartDay, next.EndDay, map[bjtime.Day]flow.Totals{b: {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}})
	if err := w.svc.SetBankAmount(ctx, next.ID, w.account["账号 1"], "pe", p64(100), nil); err != nil {
		t.Fatal(err)
	}
	seen, err := w.svc.Detail(ctx, next.ID)
	if err != nil || len(seen.Confirm.Links) != 1 || seen.Confirm.Links[0].NewOrders != 1 || seen.Confirm.Links[0].NewNet != 100 {
		t.Fatalf("%+v %v", seen.Confirm, err)
	}
	w.now = w.now.Add(time.Hour)
	w.pull(id, a, b, map[bjtime.Day]flow.Totals{b: {OrderCount: 5, GrossDiamonds: 500, NetDiamonds: 500}})
	_, err = w.svc.CalculateWith(ctx, next.ID, CalcOptions{AcceptIncomplete: true, Confirmed: &seen.Confirm})
	var cs *ConfirmStaleError
	if !errors.As(err, &cs) || len(cs.Current.Links) != 1 || cs.Current.Links[0].OldOrders != 0 || cs.Current.Links[0].NewOrders != 5 ||
		cs.Current.Links[0].NewNet != 500 || len(rec.details["income.calculated"]) != 0 ||
		w.count(`SELECT COUNT(*) FROM period_records WHERE period_id = ?`, next.ID) != 0 {
		t.Fatalf("预览之后关联日又多了：%v", err)
	}
	if _, err := w.svc.CalculateWith(ctx, next.ID, CalcOptions{AcceptIncomplete: true, Confirmed: &cs.Current}); err != nil {
		t.Fatal(err)
	}
	var calcNet int64
	if err := w.conn.QueryRow(`SELECT net_diamonds FROM period_records WHERE period_id = ? AND listing_id = ?`, next.ID, id).Scan(&calcNet); err != nil ||
		calcNet != 500 {
		t.Fatalf("%d %v", calcNet, err)
	}
	audits := rec.details["income.calculated"]
	if got := confirmationFromAudit(t, w, audits[len(audits)-1]); !got.Equal(cs.Current) {
		t.Fatalf("审计还原：%+v vs %+v", got, cs.Current)
	}
}

// 随机性质（评审的，保留；另加随机删掉一天流水，模拟账号掉线没拉到）：账号 1、2 的手机版和账号 1 的电脑版，随机地重拉（可能变少
// 成争议、变多成关联日、相邻日不可信）、按
// 看到的版本裁决（相邻日不可信的只能采用）、改到账、默认计算、按此刻的摘要确认照算、按过期的摘要确认照算。每次算完核对：每个
// 已算的"账号 × 平台"成员应得之和 = 可分配额，可分配额 + 公账 = 到账，可分配额 = 到账 × 已登记钻石 ÷ max(全部钻石, 已登记钻石)
// 四舍五入（按定格的数字独立算），定格的数字等于此刻的实时流水；默认计算通过 ⇔ 详情里的待确认内容为空；过期摘要的确认照算
// 要么 confirm_stale 什么都不写，要么此刻本来就没有要确认的；审计能还原确认的内容。
func TestRandomSettlementProperty(t *testing.T) {
	for seed := int64(1); seed <= 25; seed++ {
		t.Run(fmt.Sprint(seed), func(t *testing.T) { randomSettlement(t, seed) })
	}
}

func randomSettlement(t *testing.T, seed int64) {
	w := newWorld(t)
	ctx := context.Background()
	rng := rand.New(rand.NewSource(seed))
	type key struct{ acct, plat string }
	keys := []key{{"账号 1", "pe"}, {"账号 2", "pe"}, {"账号 1", "pc"}}
	var ids []int64
	for name, id := range w.listing {
		if strings.HasPrefix(name, "账号 1/") || strings.HasPrefix(name, "账号 2/") {
			ids = append(ids, id)
		}
	}
	slicesSort(ids)
	for _, k := range keys {
		w.setBank(k.acct, k.plat, int64(rng.Intn(100000)))
	}
	days := bjtime.Range(w.period.StartDay, w.period.EndDay)
	var stale *Confirmation
	stats := map[string]int{}
	rec := &auditCapture{}
	w.svc.Audit = rec.hook
	for step := 0; step < 60; step++ {
		w.now = w.now.Add(time.Minute)
		switch r := rng.Intn(10); {
		case r < 4:
			id := ids[rng.Intn(len(ids))]
			i := rng.Intn(len(days))
			j := min(len(days)-1, i+rng.Intn(4))
			// 账号掉线留下的一天没拉到（有没裁决的争议的日子库里一定有一行：流水只会整段替换，不会只删不写）。
			if gone := days[rng.Intn(len(days))]; rng.Intn(5) == 0 &&
				w.count(`SELECT COUNT(*) FROM flow_disputes WHERE listing_id = ? AND day = ? AND resolution IS NULL`, id, string(gone)) == 0 {
				w.dropFlow(id, string(gone), string(gone))
				stats["dropped"]++
			}
			reply := map[bjtime.Day]flow.Totals{}
			for _, d := range days[i : j+1] {
				if rng.Intn(3) > 0 {
					n := int64(rng.Intn(15))
					g := n * int64(1+rng.Intn(5000))
					ref := g / int64(1+rng.Intn(10))
					reply[d] = flow.Totals{OrderCount: n, GrossDiamonds: g, RefundDiamonds: ref, NetDiamonds: g - ref, RefundCount: min(n, 1)}
				}
			}
			w.pull(id, days[i], days[j], reply)
			stats["pull"]++
		case r < 6:
			open, err := w.fl.Disputes(ctx, flow.DisputeFilter{OpenOnly: true})
			if err != nil {
				t.Fatal(err)
			}
			if len(open) == 0 {
				continue
			}
			d := open[rng.Intn(len(open))]
			dec := flow.ResolveKeep
			if rng.Intn(2) == 0 || d.Kind == flow.DisputeUntrusted {
				dec = flow.ResolveAccept
			}
			if d.Kind == flow.DisputeUntrusted {
				stats["untrusted"]++
			}
			if dec == flow.ResolveKeep && rng.Intn(2) == 0 {
				w.repulled() // 争议日之后整段拉过一遍
			}
			_, err = w.fl.ResolveDisputesSeen(ctx, flow.DisputeSelection{IDs: []int64{d.ID}}, map[int64]int64{d.ID: d.Version}, dec, nil)
			if dec == flow.ResolveKeep && codeOf(err) == "keep_needs_pull" {
				stats["keep_needs_pull"]++ // 什么都没改，后面的性质照样核对
				continue
			}
			if err != nil {
				t.Fatal(err)
			}
			stats["resolve"]++
		case r < 7:
			k := keys[rng.Intn(len(keys))]
			w.setBank(k.acct, k.plat, int64(rng.Intn(100000)))
		default:
			d := w.detail()
			var err error
			switch mode := rng.Intn(3); mode {
			case 0:
				_, err = w.svc.Calculate(ctx, w.period.ID, nil)
				if d.Confirm.Empty() != (err == nil) {
					t.Fatalf("step %d 默认计算与摘要不一致：empty=%v err=%v", step, d.Confirm.Empty(), err)
				}
				if err != nil && codeOf(err) != "flow_incomplete" {
					t.Fatal(err)
				}
			case 1:
				c := d.Confirm
				_, err = w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true, Confirmed: &c})
				if err != nil {
					t.Fatalf("step %d 按此刻的摘要确认：%v", step, err)
				}
				stale = &c
				audits := rec.details["income.calculated"]
				if got := confirmationFromAudit(t, w, audits[len(audits)-1]); !got.Equal(c) {
					t.Fatalf("step %d 审计还原不出确认的内容：%+v vs %+v", step, got, c)
				}
				if len(c.Links) > 0 {
					stats["links-confirmed"]++
				}
			case 2:
				if stale == nil {
					continue
				}
				before := int64(len(rec.details["income.calculated"])) + w.count(`SELECT COALESCE(SUM(calculated_at), 0) FROM period_accounts`)
				_, err = w.svc.CalculateWith(ctx, w.period.ID, CalcOptions{AcceptIncomplete: true, Confirmed: stale})
				var cs *ConfirmStaleError
				switch {
				case errors.As(err, &cs):
					if !cs.Current.Equal(d.Confirm) {
						t.Fatalf("step %d confirm_stale 带回的与详情不同", step)
					}
					after := int64(len(rec.details["income.calculated"])) + w.count(`SELECT COALESCE(SUM(calculated_at), 0) FROM period_accounts`)
					if after != before {
						t.Fatalf("step %d confirm_stale 写了东西", step)
					}
					stats["stale"]++
				case err == nil:
					if !d.Confirm.Empty() && !d.Confirm.Equal(*stale) {
						t.Fatalf("step %d 过期摘要通过了：%+v vs %+v", step, d.Confirm, *stale)
					}
				default:
					t.Fatal(err)
				}
			}
			if err == nil {
				stats["calc"]++
				checkSettlement(t, w, step)
			}
		}
		var bad int64 = w.count(`SELECT COUNT(*) FROM flow_dispute_links WHERE new_order_count <= old_order_count`)
		if bad != 0 {
			t.Fatalf("step %d 关联日 new ≤ old：%d", step, bad)
		}
	}
	t.Logf("seed %d：%v", seed, stats)
}

func slicesSort(ids []int64) {
	for i := 1; i < len(ids); i++ {
		for j := i; j > 0 && ids[j] < ids[j-1]; j-- {
			ids[j], ids[j-1] = ids[j-1], ids[j]
		}
	}
}

// confirmationFromAudit 只凭一条 income.calculated 审计的详情还原当时确认的内容（组件 + 作品 ID 换回 listing）：缺口、争议
// （编号、版本），关联日（批次、日子、变多之前和此刻的量、那批没裁决的争议的编号和版本），作品列表，没到的天数。
func confirmationFromAudit(t *testing.T, w *world, raw string) Confirmation {
	t.Helper()
	var a struct {
		Incomplete []struct {
			Items []struct {
				ComponentID int64    `json:"component_id"`
				ItemID      string   `json:"item_id"`
				Ranges      []string `json:"ranges"`
			} `json:"items"`
			Disputes []struct {
				ID      int64 `json:"dispute_id"`
				Version int64 `json:"version"`
			} `json:"disputes"`
			Links []struct {
				Batch       string `json:"batch"`
				ComponentID int64  `json:"component_id"`
				ItemID      string `json:"item_id"`
				Day         string `json:"day"`
				OldOrders   int64  `json:"old_orders"`
				NewOrders   int64  `json:"new_orders"`
				OldNet      int64  `json:"old_net_diamonds"`
				NewNet      int64  `json:"new_net_diamonds"`
				Disputes    []struct {
					ID      int64 `json:"dispute_id"`
					Version int64 `json:"version"`
				} `json:"disputes"`
			} `json:"links"`
		} `json:"incomplete"`
		ItemLists []struct {
			AccountID int64  `json:"account_id"`
			Platform  string `json:"platform"`
		} `json:"item_list_unverified"`
		Unfinished int `json:"unfinished_days"`
	}
	if err := json.Unmarshal([]byte(raw), &a); err != nil {
		t.Fatal(err)
	}
	listing := func(component int64, item string) int64 {
		var id int64
		if err := w.conn.QueryRow(`SELECT id FROM listings WHERE component_id = ? AND item_id = ?`, component, item).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	c := Confirmation{Unfinished: a.Unfinished}
	for _, r := range a.Incomplete {
		for _, it := range r.Items {
			g := ConfirmGap{ListingID: listing(it.ComponentID, it.ItemID)}
			for _, s := range it.Ranges {
				from, to, _ := strings.Cut(s, "~")
				g.Ranges = append(g.Ranges, DayRange{bjtime.Day(from), bjtime.Day(to)})
			}
			c.Gaps = append(c.Gaps, g)
		}
		for _, d := range r.Disputes {
			c.Disputes = append(c.Disputes, ConfirmDispute{ID: d.ID, Version: d.Version})
		}
		for _, k := range r.Links {
			link := ConfirmLink{Batch: k.Batch, ListingID: listing(k.ComponentID, k.ItemID), Day: bjtime.Day(k.Day), OldOrders: k.OldOrders,
				NewOrders: k.NewOrders, OldNet: k.OldNet, NewNet: k.NewNet}
			for _, d := range k.Disputes {
				link.Disputes = append(link.Disputes, ConfirmDispute{ID: d.ID, Version: d.Version})
			}
			c.Links = append(c.Links, link)
		}
	}
	for _, l := range a.ItemLists {
		c.ItemLists = append(c.ItemLists, ConfirmItemList{AccountID: l.AccountID, Platform: l.Platform})
	}
	return c
}

func checkSettlement(t *testing.T, w *world, step int) {
	t.Helper()
	ctx := context.Background()
	live, err := w.fl.SumByListing(ctx, w.conn, w.period.StartDay, w.period.EndDay)
	if err != nil {
		t.Fatal(err)
	}
	listings, err := w.svc.loadListings(ctx, w.conn)
	if err != nil {
		t.Fatal(err)
	}
	shares, err := w.cat.AllSharesOn(ctx, w.conn, w.period.EndDay)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := w.conn.Query(`SELECT account_id, platform, bank_amount_fen, distributable_fen, company_fen, total_diamonds, registered_diamonds
		FROM period_accounts WHERE period_id = ? AND calculated_at IS NOT NULL`, w.period.ID)
	if err != nil {
		t.Fatal(err)
	}
	type row struct {
		acct                                   int64
		plat                                   string
		bank, dist, company, total, registered int64
	}
	var all []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.acct, &r.plat, &r.bank, &r.dist, &r.company, &r.total, &r.registered); err != nil {
			t.Fatal(err)
		}
		all = append(all, r)
	}
	rows.Close()
	for _, r := range all {
		var total, registered int64
		for _, l := range listings {
			if l.AccountID != r.acct || l.Platform != r.plat {
				continue
			}
			var frozen int64
			err := w.conn.QueryRow(`SELECT net_diamonds FROM period_records WHERE period_id = ? AND listing_id = ?`, w.period.ID, l.ID).Scan(&frozen)
			if err != nil && live[l.ID].NetDiamonds != 0 {
				t.Fatalf("step %d listing %d 没有定格：%v", step, l.ID, err)
			}
			if frozen != live[l.ID].NetDiamonds {
				t.Fatalf("step %d listing %d 定格 %d ≠ 实时 %d", step, l.ID, frozen, live[l.ID].NetDiamonds)
			}
			total += frozen
			if shares[l.ComponentID] != nil && frozen > 0 {
				registered += frozen
			}
		}
		want := int64(0)
		if registered > 0 && r.bank > 0 {
			den := max(total, registered)
			want = roundHalfUp(new(big.Rat).SetFrac(big.NewInt(r.bank*registered), big.NewInt(den)))
		}
		var shareSum int64
		if err := w.conn.QueryRow(`SELECT COALESCE(SUM(earned_fen), 0) FROM period_shares WHERE period_id = ? AND account_id = ? AND platform = ?`,
			w.period.ID, r.acct, r.plat).Scan(&shareSum); err != nil {
			t.Fatal(err)
		}
		if r.total != total || r.registered != registered || r.dist != want || r.dist+r.company != r.bank || shareSum != r.dist {
			t.Fatalf("step %d %d/%s：total %d/%d registered %d/%d dist %d/%d company %d bank %d shares %d", step, r.acct, r.plat,
				r.total, total, r.registered, registered, r.dist, want, r.company, r.bank, shareSum)
		}
	}
}
