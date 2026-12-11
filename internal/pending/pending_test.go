package pending

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
	"arris/internal/ledger"
	"arris/internal/secret"
)

// 这里测判断本身；总览接口（internal/api 的 overview_test.go）和通知（internal/notify）各自从外面再测一遍。

func ptr[T any](v T) *T { return &v }

// 网易账号：只看启用中的；失效、出错各算一种，按给的顺序；正常、没有凭据的不算。
func TestAccountsIn(t *testing.T) {
	list := []accounts.Account{
		{ID: 1, Label: "正常", SessionState: accounts.StateOK, IsActive: true},
		{ID: 2, Label: "失效", SessionState: accounts.StateExpired, IsActive: true, HasPassword: true, LastError: "x", LastErrorAt: ptr(int64(5))},
		{ID: 3, Label: "出错", SessionState: accounts.StateError, IsActive: true},
		{ID: 4, Label: "停用的失效账号", SessionState: accounts.StateExpired},
		{ID: 5, Label: "还没登录", SessionState: accounts.StateNone, IsActive: true},
	}
	got := AccountsIn(list)
	if len(got) != 2 || got[0].ID != 2 || got[0].Kind != KindAccountExpired || !got[0].HasPassword || *got[0].LastErrorAt != 5 ||
		got[1].ID != 3 || got[1].Kind != KindAccountError {
		t.Fatalf("%+v", got)
	}
	if in := Inactive(list); len(in) != 1 || !in[4] {
		t.Fatalf("停用的：%v", in)
	}
}

// 还在定时拉取的：没跳过、作品列表里还在、上过架、账号没停用；拉取失败只看这些里连续失败够次数的，按组件、手机版在前。
// （从未上架的那一条是这次加的：修之前它以前攒下的失败会被当成"拉取失败"。）
func TestPulledAndSyncFailuresIn(t *testing.T) {
	gone := int64(1)
	on := func(id int64, platform, item string) catalog.Listing {
		return catalog.Listing{ID: id, Platform: platform, ItemID: item, Status: "online", OnlineTime: "2026-01-01 10:00:00"}
	}
	skipped, missing := on(21, "pe", ""), on(31, "pe", "")
	skipped.SkipSync, missing.MissingSince = true, &gone
	components := []catalog.Component{
		{ID: 1, AccountID: 1, Name: "齿轮工坊", Platforms: []catalog.Listing{on(11, "pe", "a"), on(12, "pc", "b")}},
		{ID: 2, AccountID: 1, Name: "跳过的", Platforms: []catalog.Listing{skipped}},
		{ID: 3, AccountID: 1, Name: "消失的", Platforms: []catalog.Listing{missing}},
		{ID: 4, AccountID: 2, Name: "停用账号下的", Platforms: []catalog.Listing{on(41, "pe", "")}},
		{ID: 5, AccountID: 1, Name: "从未上架的", Platforms: []catalog.Listing{{ID: 51, Platform: "pe", Status: "reviewing"}}},
		{ID: 6, AccountID: 1, Name: "只有状态的", Platforms: []catalog.Listing{{ID: 61, Platform: "pe", Status: "online"}}},
	}
	inactive := map[int64]bool{2: true}
	pulled := Pulled(components, inactive)
	if len(pulled) != 3 || pulled[11].Component.ID != 1 || pulled[12].Platform != "pc" || pulled[61].Component.ID != 6 {
		t.Fatalf("%+v", pulled)
	}
	states := map[int64]flow.State{
		11: {Failures: 2, LastError: "超时", LastAttemptAt: 9}, 12: {Failures: SyncFailuresToReport - 1},
		21: {Failures: 9}, 31: {Failures: 9}, 41: {Failures: 9}, 51: {Failures: 9, LastError: "网易：作品未上架"},
	}
	got := SyncFailuresIn(components, inactive, states)
	if len(got) != 1 || got[0] != (SyncFailure{ComponentID: 1, ComponentName: "齿轮工坊", AccountID: 1, ListingID: 11, ItemID: "a",
		Platform: "pe", Failures: 2, LastError: "超时", LastAttemptAt: 9}) {
		t.Fatalf("%+v", got)
	}
}

// 读库的那几样：结算期结束了还有到账没录、该打款了、有流水没比例。
func TestFinderReadsTheBusinessServices(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.New(t)
	now := func() time.Time { return time.Date(2027, 1, 15, 16, 0, 0, 0, bjtime.Zone) }
	cat := catalog.New(conn)
	cat.Now = now
	fl := flow.NewStore(conn)
	fl.Now = now
	led := ledger.NewService(conn, cat, fl)
	led.Now = now
	box, err := secret.New("pending-test-secret-key-0123456789")
	if err != nil {
		t.Fatal(err)
	}
	mgr := accounts.New(conn, box, nil)
	f := &Finder{Netease: mgr, Catalog: cat, Flow: fl, Ledger: led}
	exec := func(q string, args ...any) {
		t.Helper()
		if _, err := conn.Exec(q, args...); err != nil {
			t.Fatalf("%s：%v", q, err)
		}
	}
	exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0), (2, '账号 2', 'ok', 0, 0)`)
	add := func(account int64, item, name string, platforms ...string) int64 {
		var id int64
		err := db.Tx(ctx, conn, func(tx *sql.Tx) error {
			for _, p := range platforms {
				r, err := cat.EnsureListing(ctx, tx, account, p, catalog.RemoteItem{ItemID: item, Name: name, Status: "online"})
				if err != nil {
					return err
				}
				id = r.ComponentID
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	gear := add(1, "4600000000000000001", "齿轮工坊", "pe", "pc")
	bag := add(2, "4600000000000000002", "旅行背包", "pe")
	flowOn := func(component int64, platform, day string, net int64) {
		var listing int64
		if err := conn.QueryRow(`SELECT id FROM listings WHERE component_id = ? AND platform = ?`, component, platform).Scan(&listing); err != nil {
			t.Fatal(err)
		}
		d := bjtime.MustParse(day)
		if err := fl.SaveRange(ctx, listing, d, d, map[bjtime.Day]flow.Totals{d: {OrderCount: 1, GrossDiamonds: net, NetDiamonds: net}}); err != nil {
			t.Fatal(err)
		}
	}
	flowOn(gear, "pe", "2026-12-01", 300)
	flowOn(gear, "pc", "2026-12-02", 100)
	flowOn(bag, "pe", "2026-12-03", 50)
	if _, err := led.CreatePeriod(ctx, 2026, 12, nil); err != nil {
		t.Fatal(err)
	}
	if _, err := led.CreatePeriod(ctx, 2027, 1, nil); err != nil { // 还没结束
		t.Fatal(err)
	}
	banks, err := f.BankMissing(ctx, bjtime.Of(now()))
	if err != nil {
		t.Fatal(err)
	}
	if len(banks) != 1 || banks[0].Period.Label() != "2026-12" || fmt.Sprint(banks[0].Labels) != "[账号 1 PE 账号 1 PC 账号 2]" ||
		len(banks[0].Accounts) != 3 || banks[0].Accounts[2] != (AccountPlatform{AccountID: 2, AccountLabel: "账号 2", Platform: "pe"}) {
		t.Fatalf("到账没录：%+v", banks)
	}

	exec(`INSERT INTO members (id, name, payout_cycle_days, created_at, updated_at) VALUES (1, '小明', 30, 0, 0), (2, '不提醒', NULL, 0, 0)`)
	exec(`INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (1, 100, '2026-12-10', 0)`)
	due, err := f.PayoutsDue(ctx, bjtime.Of(now()))
	if err != nil {
		t.Fatal(err)
	}
	if len(due) != 1 || due[0] != (PayoutDue{MemberID: 1, MemberName: "小明", IsActive: true, PayoutCycleDays: 30, LastPaymentDate: "2026-12-10",
		NextDeadline: "2027-01-09", DaysLeft: -6}) {
		t.Fatalf("该打款了：%+v", due)
	}

	components, err := cat.ListComponents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := f.SharesMissing(ctx, components, bjtime.Of(now()))
	if err != nil || fmt.Sprint(ids) != fmt.Sprint([]int64{gear, bag}) {
		t.Fatalf("没有比例：%v %v", ids, err)
	}
	if _, err := cat.SetShares(ctx, gear, "2026-01-01", []catalog.ShareInput{{MemberID: 1, RatioBps: 10000}}, "", nil); err != nil {
		t.Fatal(err)
	}
	if ids, _ := f.SharesMissing(ctx, components, bjtime.Of(now())); fmt.Sprint(ids) != fmt.Sprint([]int64{bag}) {
		t.Fatalf("设了比例以后：%v", ids)
	}

	exec(`UPDATE netease_accounts SET session_state = 'expired' WHERE id = 2`)
	exec(`INSERT INTO sync_state (listing_id, failures, last_error) SELECT id, 3, '超时' FROM listings WHERE component_id = ?`, bag)
	list, err := f.Accounts(ctx)
	if err != nil || len(list) != 1 || list[0].ID != 2 || list[0].Kind != KindAccountExpired {
		t.Fatalf("账号：%+v %v", list, err)
	}
	failures, err := f.SyncFailures(ctx, components)
	if err != nil || len(failures) != 1 || failures[0].ComponentID != bag || failures[0].Failures != 3 {
		t.Fatalf("拉取失败：%+v %v", failures, err)
	}
}

// "没有分成比例"只看流水：从未上架的、各平台都免费的没有流水，不提；有流水的照提，哪怕标着免费、状态说没上过架。
// 上过架、要钱、还没有流水的也不提（等流水来了再说）。
func TestSharesMissingFollowsFlow(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.New(t)
	now := func() time.Time { return time.Date(2027, 1, 15, 16, 0, 0, 0, bjtime.Zone) }
	cat := catalog.New(conn)
	cat.Now = now
	fl := flow.NewStore(conn)
	fl.Now = now
	f := &Finder{Catalog: cat, Flow: fl}
	if _, err := conn.Exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	add := func(item string, it catalog.RemoteItem, net int64) int64 {
		t.Helper()
		it.ItemID, it.Name = item, "作品 "+item
		var e catalog.Ensured
		err := db.Tx(ctx, conn, func(tx *sql.Tx) error {
			var err error
			e, err = cat.EnsureListing(ctx, tx, 1, catalog.PlatformPE, it)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		if net != 0 {
			d := bjtime.Day("2026-12-01")
			if err := fl.SaveRange(ctx, e.ListingID, d, d, map[bjtime.Day]flow.Totals{d: {OrderCount: 1, GrossDiamonds: net, NetDiamonds: net}}); err != nil {
				t.Fatal(err)
			}
		}
		return e.ComponentID
	}
	listed := catalog.RemoteItem{Status: "online", OnlineTime: "2026-01-01 10:00:00", PriceType: "diamond"}
	free := catalog.RemoteItem{Status: "online", OnlineTime: "2026-01-01 10:00:00", PriceType: "free"}
	never := catalog.RemoteItem{Status: "reviewing", PriceType: "diamond"}
	add("4600000000000000001", never, 0)
	add("4600000000000000002", free, 0)
	add("4600000000000000003", listed, 0)
	freeSold := add("4600000000000000004", free, 600)
	paidSold := add("4600000000000000005", listed, 300)
	oddSold := add("4600000000000000006", never, 100) // 状态说没上过架、却有流水
	components, err := cat.ListComponents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	ids, err := f.SharesMissing(ctx, components, bjtime.Of(now()))
	if err != nil || fmt.Sprint(ids) != fmt.Sprint([]int64{freeSold, paidSold, oddSold}) {
		t.Fatalf("%v %v", ids, err)
	}
}

// 看上去从未上架（没有上架时间、状态不是 online）、库里却有过订单的作品照常在拉（flow.NeverListedUnsoldSQL），它的连续
// 失败照报；没卖过的照旧不算。（修之前一律不算，卖过的作品停拉、失败也没人知道。）
func TestSoldNeverListedFailuresAreReported(t *testing.T) {
	ctx := context.Background()
	conn := dbtest.New(t)
	cat := catalog.New(conn)
	fl := flow.NewStore(conn)
	f := &Finder{Catalog: cat, Flow: fl}
	if _, err := conn.Exec(`INSERT INTO netease_accounts (id, label, session_state, created_at, updated_at) VALUES (1, '账号 1', 'ok', 0, 0)`); err != nil {
		t.Fatal(err)
	}
	ids := map[string]int64{}
	for item, status := range map[string]string{"4600000000000000001": "offline", "4600000000000000002": "init"} {
		err := db.Tx(ctx, conn, func(tx *sql.Tx) error {
			e, err := cat.EnsureListing(ctx, tx, 1, catalog.PlatformPE, catalog.RemoteItem{ItemID: item, Name: "作品 " + item, Status: status})
			ids[item] = e.ListingID
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	sold, unsold := ids["4600000000000000001"], ids["4600000000000000002"]
	d := bjtime.Day("2026-11-01")
	if err := fl.SaveRange(ctx, sold, d, d, map[bjtime.Day]flow.Totals{d: {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}); err != nil {
		t.Fatal(err)
	}
	components, err := cat.ListComponents(ctx)
	if err != nil {
		t.Fatal(err)
	}
	// 第四轮起写进有订单的流水时就给上架项记上"曾经上架过"（catalog.NeverListedWith），它直接就不算从未上架了；
	// SoldNeverListed 只剩下库里有订单、却没记上的（绕过 flow 直接写进库的流水）要补的那些。
	soldSet, err := f.SoldNeverListed(ctx, components)
	if err != nil || soldSet[unsold] {
		t.Fatalf("%v %v", soldSet, err)
	}
	states := map[int64]flow.State{sold: {Failures: 3}, unsold: {Failures: 3}}
	for _, got := range [][]SyncFailure{SyncFailuresSold(components, nil, states, soldSet), SyncFailuresIn(components, nil, states)} {
		if len(got) != 1 || got[0].ListingID != sold {
			t.Fatalf("%+v", got)
		}
	}
	if p := PulledSold(components, nil, soldSet); len(p) != 1 || p[sold].Platform != "pe" {
		t.Fatalf("%+v", p)
	}
	// 没记上"曾经上架过"、库里却有订单的（绕过 flow 直接写进 flow_daily 的）：靠 SoldNeverListed 补上。
	if _, err := conn.Exec(`UPDATE listings SET ever_listed = 0 WHERE id = ?`, sold); err != nil {
		t.Fatal(err)
	}
	if components, err = cat.ListComponents(ctx); err != nil {
		t.Fatal(err)
	}
	if soldSet, err = f.SoldNeverListed(ctx, components); err != nil || !soldSet[sold] {
		t.Fatalf("%v %v", soldSet, err)
	}
	if got := SyncFailuresSold(components, nil, states, soldSet); len(got) != 1 || got[0].ListingID != sold {
		t.Fatalf("%+v", got)
	}
}
