package flow

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"testing"

	"arris/internal/apperr"
	"arris/internal/bjtime"
)

// 拉取状态的"最近的错误"带代号（last_error_code）：拉取出错时是错误链里业务错误的 code；没有代号的错误（本地错误、
// 比库里少的流水记成了争议）为空；拉取成功时清空（成功时"最近的错误"里写着几天待核对，那不是错误，也没有代号）；
// 从未上架的清理一并清掉。
func TestSyncStateKeepsTheErrorCode(t *testing.T) {
	fx := newFixture(t)
	ctx := context.Background()
	acct := fx.account("账号 1", "ok")
	id := fx.listing(acct, "pe", "100")
	key := fmt.Sprintf("%d/pe/100", acct)
	day := bjtime.Day("2026-12-05")
	pull := func() {
		t.Helper()
		if _, err := fx.syncer.SyncNow(ctx, Filter{ListingIDs: []int64{id}}, day, day, nil); err != nil {
			t.Fatal(err)
		}
	}

	fx.source.errs[key] = fmt.Errorf("拉订单：%w", apperr.New(http.StatusBadGateway, "netease_orders_incomplete", "订单不完整"))
	pull()
	if st := fx.state(id); st.LastErrorCode != "netease_orders_incomplete" || st.LastError == "" || st.Failures != 1 {
		t.Fatalf("业务错误的代号：%+v", st)
	}
	fx.source.errs[key] = errors.New("本地出错")
	pull()
	if st := fx.state(id); st.LastErrorCode != "" || st.LastError != "本地出错" || st.Failures != 2 {
		t.Fatalf("没有代号的错误：%+v", st)
	}
	var stored any
	if err := fx.conn.QueryRow(`SELECT last_error_code FROM sync_state WHERE listing_id = ?`, id).Scan(&stored); err != nil || stored != nil {
		t.Fatalf("没有代号存成 NULL：%v %v", stored, err)
	}

	delete(fx.source.errs, key)
	fx.source.data[key] = map[bjtime.Day]Totals{day: {OrderCount: 3, GrossDiamonds: 30, NetDiamonds: 30}}
	fx.source.errs[key] = apperr.New(http.StatusBadGateway, "netease_error", "网易出错")
	pull()
	delete(fx.source.errs, key)
	pull()
	if st := fx.state(id); st.LastErrorCode != "" || st.LastError != "" || st.Failures != 0 {
		t.Fatalf("成功清空：%+v", st)
	}

	// 上游给的比库里少：记成争议、算失败，没有代号；之后短窗口成功了，"最近的错误"写着几天待核对，代号仍为空。
	fx.source.data[key] = map[bjtime.Day]Totals{day: {OrderCount: 1, GrossDiamonds: 10, NetDiamonds: 10}}
	pull()
	if st := fx.state(id); st.LastErrorCode != "" || st.LastError == "" || st.Failures != 1 {
		t.Fatalf("争议：%+v", st)
	}
	fx.source.errs[key] = apperr.New(http.StatusBadGateway, "netease_error", "网易出错")
	pull()
	if st := fx.state(id); st.LastErrorCode != "netease_error" {
		t.Fatalf("%+v", st)
	}
	delete(fx.source.errs, key)
	other := bjtime.Day("2026-12-06")
	fx.source.data[key][other] = Totals{OrderCount: 2, GrossDiamonds: 20, NetDiamonds: 20}
	if _, err := fx.syncer.SyncNow(ctx, Filter{ListingIDs: []int64{id}}, other, other, nil); err != nil {
		t.Fatal(err)
	}
	if st := fx.state(id); st.LastErrorCode != "" || st.LastError == "" || st.Failures != 0 {
		t.Fatalf("成功、还有待核对：%+v", st)
	}

	// 从未上架的清理一并清掉代号。
	if err := fx.store.markFailure(ctx, id, "x", "netease_error", func(int) int64 { return 0 }); err != nil {
		t.Fatal(err)
	}
	for _, q := range []string{`UPDATE listings SET status = 'init', online_time = NULL, ever_listed = 0 WHERE id = ?`,
		`DELETE FROM flow_daily WHERE listing_id = ?`} {
		if _, err := fx.conn.Exec(q, id); err != nil {
			t.Fatal(err)
		}
	}
	if err := fx.store.clearUnlisted(ctx); err != nil {
		t.Fatal(err)
	}
	if st := fx.state(id); st.LastErrorCode != "" || st.LastError != "" {
		t.Fatalf("从未上架的清理：%+v", st)
	}
}
