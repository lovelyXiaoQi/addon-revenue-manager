package flow

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"arris/internal/bjtime"
)

// 网易这次一单都没给（整段空的），库里这一段原来有订单：不覆盖，记成争议、算没拉全，这次拉取记成失败并写清是哪几天。
func TestEmptyReplyDoesNotWipeExistingFlows(t *testing.T) {
	fx := newFixture(t)
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")
	fx.everyDay(acct, "pe", "1", "2026-09-01", "2026-12-31")
	fx.at("2026-12-07", 2, 0)
	before := fx.netOf(l, "2026-10-07", "2026-12-07")

	fx.source.mu.Lock()
	fx.source.data[fmt.Sprintf("%d/pe/1", acct)] = nil // 网易那边"成功但是空的"
	fx.source.mu.Unlock()
	if sum := fx.at("2026-12-07", 2, 31); sum.Failed != 1 || sum.Succeeded != 0 {
		t.Fatalf("应记成失败：%+v", sum)
	}
	st := fx.state(l)
	if st.Failures != 1 || !strings.Contains(st.LastError, "2026-12-06 库里 1 单、上游 0 单") || !strings.Contains(st.LastError, "已记为待核对") {
		t.Fatalf("拉取状态写清原因：%+v", st)
	}
	if missing := fx.incompleteDays(l, "2026-12-06", "2026-12-06"); len(missing) != 1 {
		t.Fatalf("有争议的那天算没拉全：%v", missing)
	}
	if got := fx.netOf(l, "2026-10-07", "2026-12-07"); got != before {
		t.Fatalf("库里的流水被盖了：%d → %d", before, got)
	}

	// 手动拉取（重新拉取一个结算期）也一样。
	sum, err := fx.syncer.SyncNow(context.Background(), Filter{ListingIDs: []int64{l}}, "2026-10-23", "2026-11-21", nil)
	if err != nil || sum.Failed != 1 || !strings.Contains(strings.Join(sum.Errors, ""), "已记为待核对") {
		t.Fatalf("手动拉取：%+v, %v", sum, err)
	}
	if got := fx.netOf(l, "2026-10-07", "2026-12-07"); got != before {
		t.Fatalf("手动拉取也不能盖：%d → %d", before, got)
	}
}

// 网易只取得到最近一段（更早的订单取不到了）：开头空着的那几天库里有订单，这几天不覆盖、记成争议；为补缺口往前延长的
// 窗口因此失败时退回平时的窗口，今天的流水照样拉到，老日子原样保留。正常的拉取（订单还在、只是多了退款）不受影响。
func TestEmptyStartOfWindowKeepsOldFlows(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	l := fx.listing(acct, "pe", "1")
	fx.everyDay(acct, "pe", "1", "2026-11-20", "2026-12-31") // 网易只保留了 11-20 以后的
	old := map[bjtime.Day]Totals{}
	for _, d := range bjtime.Range("2026-10-07", "2026-12-07") {
		old[d] = Totals{OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}
	}
	fx.now = bj("2026-12-07", 1, 0)
	if err := fx.store.SaveRange(ctx, l, "2026-10-07", "2026-12-07", old); err != nil { // 以前拉到的
		t.Fatal(err)
	}
	fx.dropDay(l, "2026-10-10") // 中间缺了一天：调度器会往前延长窗口去补

	fx.source.takeCalls()
	if sum := fx.at("2026-12-07", 2, 0); sum.Succeeded != 1 || sum.Failed != 0 {
		t.Fatalf("退回平时的窗口算成功：%+v", sum)
	}
	if calls := fx.source.takeCalls(); fmt.Sprint(calls) != fmt.Sprintf("[%d/pe/1 2026-10-10~2026-12-07 %d/pe/1 2026-12-06~2026-12-07]", acct, acct) {
		t.Fatalf("%v", calls)
	}
	if got := fx.netOf(l, "2026-10-07", "2026-11-19"); got != 43*100 {
		t.Fatalf("网易取不到的老日子原样保留：%d", got)
	}

	// 回补（4 点后）：窗口 11-03 起，开头 11-03 ~ 11-19 网易一单都没有、库里有：不覆盖，记成失败。
	if sum := fx.at("2026-12-07", 4, 30); sum.Failed != 1 {
		t.Fatalf("回补：%+v", sum)
	}
	if got := fx.netOf(l, "2026-11-03", "2026-11-19"); got != 17*100 {
		t.Fatalf("回补不能盖：%d", got)
	}

	// 正常的变化（订单还在，后来退款了）照常覆盖。
	fx.source.mu.Lock()
	fx.source.data[fmt.Sprintf("%d/pe/1", acct)]["2026-12-06"] = Totals{OrderCount: 1, RefundCount: 1, GrossDiamonds: 100, RefundDiamonds: 100}
	fx.source.mu.Unlock()
	if _, err := fx.syncer.SyncNow(ctx, Filter{ListingIDs: []int64{l}}, "2026-12-06", "2026-12-07", nil); err != nil {
		t.Fatal(err)
	}
	if got := fx.netOf(l, "2026-12-06", "2026-12-06"); got != 0 {
		t.Fatalf("退款照常更新：%d", got)
	}
}

func (fx *fixture) dropDay(listing int64, day string) {
	fx.t.Helper()
	if _, err := fx.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day = ?`, listing, day); err != nil {
		fx.t.Fatal(err)
	}
}
