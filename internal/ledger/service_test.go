package ledger

import (
	"context"
	"database/sql"
	"fmt"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/db"
	"arris/internal/db/dbtest"
	"arris/internal/flow"
)

// world 搭出布局稿里那套示例数据：3 个网易账号、4 位成员、5 个设了比例的组件（齿轮工坊手机版、电脑版都上架了），
// 外加每个账号一个没设比例（没登记）的组件。
type world struct {
	t         *testing.T
	conn      *sql.DB
	svc       *Service
	cat       *catalog.Store
	fl        *flow.Store
	now       time.Time
	account   map[string]int64
	member    map[string]int64
	component map[string]int64 // "账号/名称" → 组件
	listing   map[string]int64 // "账号/平台/名称" → 组件在这个平台的 listing
	period    *Period
}

func p64(n int64) *int64 { return &n }

func newWorld(t *testing.T) *world {
	t.Helper()
	conn := dbtest.New(t)
	w := &world{t: t, conn: conn, now: bjtime.MustParse("2026-12-07").Start().Add(13 * time.Hour),
		account: map[string]int64{}, member: map[string]int64{}, component: map[string]int64{}, listing: map[string]int64{}}
	clock := func() time.Time { return w.now }
	w.cat = catalog.New(conn)
	w.cat.Now = clock
	w.fl = flow.NewStore(conn)
	w.fl.Now = clock
	w.svc = NewService(conn, w.cat, w.fl)
	w.svc.Now = clock
	ctx := context.Background()

	for i, label := range []string{"账号 1", "账号 2", "账号 3"} {
		res, err := conn.Exec(`INSERT INTO netease_accounts (label, session_state, sort_order, created_at, updated_at) VALUES (?, 'ok', ?, 0, 0)`, label, i)
		if err != nil {
			t.Fatal(err)
		}
		w.account[label], _ = res.LastInsertId()
	}
	for _, name := range []string{"甲", "乙", "丙", "丁"} {
		m, err := w.cat.CreateMember(ctx, name, p64(15))
		if err != nil {
			t.Fatal(err)
		}
		w.member[name] = m.ID
	}

	// add 让（账号, 名称）这件作品在 platform 上架，并写入它在这个平台、结算期内（11-01 这天）的净钻石。
	// 和调度器一样整段写入结算期（10-23 ~ 11-21，别的日子是全 0 的一行）：时钟在结算期之后，每一天都算拉全了，
	// 计算前的把关（coverage.go）不拦。
	// 同一账号同一名称是同一件作品、同一个组件：两个平台各调一次，就是一个组件的两个平台。按实测的形状，
	// 手机版用作品的主 ID；电脑版是另一个作品 ID，带关联字段指向手机版那件。
	itemIDs := map[string]string{}
	add := func(account, platform, name string, net int64) {
		key := account + "/" + name
		mainID, ok := itemIDs[key]
		if !ok {
			mainID = fmt.Sprintf("46%017d", len(itemIDs)+1)
			itemIDs[key] = mainID
		}
		item := catalog.RemoteItem{ItemID: mainID, Name: name, Status: "online", OnlineTime: "2026-01-01 10:00:00"}
		if platform == catalog.PlatformPC {
			item.ItemID, item.RelateItemID = "469"+mainID[3:], mainID
		}
		var got catalog.Ensured
		err := db.Tx(ctx, conn, func(tx *sql.Tx) error {
			var err error
			got, err = w.cat.EnsureListing(ctx, tx, w.account[account], platform, item)
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		w.component[key] = got.ComponentID
		w.listing[account+"/"+platform+"/"+name] = got.ListingID
		days := map[bjtime.Day]flow.Totals{"2026-11-01": {OrderCount: 10, GrossDiamonds: net, NetDiamonds: net}}
		if err := w.fl.SaveRange(ctx, got.ListingID, "2026-10-23", "2026-11-21", days); err != nil {
			t.Fatal(err)
		}
	}
	type share struct {
		member string
		bps    int
	}
	// register 给组件设一套从 3 月起生效的比例（两个平台共用）。
	register := func(account, name string, shares ...share) {
		var inputs []catalog.ShareInput
		for _, s := range shares {
			inputs = append(inputs, catalog.ShareInput{MemberID: w.member[s.member], RatioBps: s.bps})
		}
		if _, err := w.cat.SetShares(ctx, w.component[account+"/"+name], "2026-03-01", inputs, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	add("账号 1", "pe", "齿轮工坊", 1_932_400)
	add("账号 1", "pc", "齿轮工坊", 412_800) // 同一件作品的电脑版
	add("账号 1", "pe", "没登记的作品", 78_000)
	add("账号 2", "pe", "田园厨房", 986_300)
	add("账号 2", "pe", "旅行背包", 524_900)
	add("账号 2", "pe", "没登记的作品", 90_500)
	add("账号 3", "pe", "星辉矿业", 301_200)
	add("账号 3", "pe", "方块家具", 110_400)
	add("账号 3", "pe", "没登记的作品", 27_300)
	register("账号 1", "齿轮工坊", share{"甲", 4000}, share{"乙", 4000}, share{"丙", 2000})
	register("账号 2", "田园厨房", share{"乙", 6000}, share{"丁", 4000})
	register("账号 2", "旅行背包", share{"丙", 10000})
	register("账号 3", "星辉矿业", share{"甲", 5000}, share{"丁", 5000})
	register("账号 3", "方块家具", share{"丁", 10000})

	// 结算期之外的流水不应被算进来。
	outside := map[bjtime.Day]flow.Totals{"2026-11-22": {OrderCount: 1, GrossDiamonds: 999_999, NetDiamonds: 999_999}}
	if err := w.fl.SaveRange(ctx, w.listing["账号 1/pe/齿轮工坊"], "2026-11-22", "2026-11-22", outside); err != nil {
		t.Fatal(err)
	}

	period, err := w.svc.CreatePeriod(ctx, 2026, 11, nil)
	if err != nil {
		t.Fatal(err)
	}
	w.period = period
	w.completeLists()
	return w
}

// completeLists 和调度器一样，给每个账号两个平台都记上"现在拿到了一次完整的作品列表"（时钟在结算期之后：计算前的检查
// 不拦）。
func (w *world) completeLists() {
	w.t.Helper()
	if _, err := w.conn.Exec(`INSERT INTO item_list_checks (account_id, platform, complete_at)
		SELECT a.id, p.platform, ? FROM netease_accounts a CROSS JOIN (SELECT 'pe' AS platform UNION ALL SELECT 'pc') p
		WHERE true ON CONFLICT (account_id, platform) DO UPDATE SET complete_at = excluded.complete_at`, w.now.Unix()); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) detail() *Detail {
	w.t.Helper()
	d, err := w.svc.Detail(context.Background(), w.period.ID)
	if err != nil {
		w.t.Fatal(err)
	}
	return d
}

func (w *world) row(d *Detail, account, platform string) AccountRow {
	w.t.Helper()
	for _, r := range d.Accounts {
		if r.AccountID == w.account[account] && r.Platform == platform {
			return r
		}
	}
	w.t.Fatalf("没有 %s/%s 这一行: %+v", account, platform, d.Accounts)
	return AccountRow{}
}

func (w *world) setBank(account, platform string, fen int64) {
	w.t.Helper()
	if err := w.svc.SetBankAmount(context.Background(), w.period.ID, w.account[account], platform, &fen, nil); err != nil {
		w.t.Fatal(err)
	}
}

func (w *world) memberTotals(d *Detail) map[string]int64 {
	out := map[string]int64{}
	for _, m := range d.MemberShares {
		out[m.MemberName] = m.EarnedFen
	}
	return out
}

func TestCreatePeriod(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if w.period.StartDay != "2026-10-23" || w.period.EndDay != "2026-11-21" || w.period.SettlementDay != 21 || w.period.Label() != "2026-11" {
		t.Fatalf("%+v", w.period)
	}
	if _, err := w.svc.CreatePeriod(ctx, 2026, 11, nil); err == nil {
		t.Fatal("重复创建应被拒绝")
	} else if e, _ := apperr.As(err); e == nil || e.Code != "period_exists" || e.Message != "2026-11 的结算期已存在" {
		t.Fatalf("%v", err)
	}
	if _, err := w.svc.CreatePeriod(ctx, 2026, 13, nil); err == nil {
		t.Fatal("13 月应被拒绝")
	}
	if _, err := w.svc.CreatePeriod(ctx, 2026, 12, nil); err != nil {
		t.Fatal(err)
	}
	list, err := w.svc.ListPeriods(ctx)
	if err != nil || len(list) != 2 || list[0].Month != 12 {
		t.Fatalf("应按时间倒序: %+v, %v", list, err)
	}
}

func TestDetailBeforeAnyBankAmount(t *testing.T) {
	w := newWorld(t)
	d := w.detail()
	if d.Status != StatusPending || len(d.MemberShares) != 0 || d.BankTotalFen != 0 {
		t.Fatalf("%+v", d)
	}
	if len(d.Accounts) != 4 {
		t.Fatalf("应有 4 个「账号 × 平台」: %+v", d.Accounts)
	}
	// 手游排在端游前面，账号按顺序。
	if d.Accounts[0].Platform != "pe" || d.Accounts[1].Platform != "pc" || d.Accounts[0].AccountID != w.account["账号 1"] {
		t.Fatalf("顺序不对: %+v", d.Accounts)
	}
	cases := []struct {
		account, platform string
		total, registered int64
	}{
		{"账号 1", "pe", 2_010_400, 1_932_400},
		{"账号 1", "pc", 412_800, 412_800},
		{"账号 2", "pe", 1_601_700, 1_511_200},
		{"账号 3", "pe", 438_900, 411_600},
	}
	for _, c := range cases {
		r := w.row(d, c.account, c.platform)
		if r.TotalDiamonds != c.total || r.RegisteredDiamonds != c.registered || r.BankAmountFen != nil || r.Calculated() {
			t.Errorf("%s/%s: %+v", c.account, c.platform, r)
		}
	}
	if len(d.Records) != 9 {
		t.Fatalf("应列出 9 行「组件 × 平台」: %d", len(d.Records))
	}
	gearPlatforms := map[string]bool{}
	for _, rec := range d.Records {
		if rec.Frozen || rec.EarnedFen != nil {
			t.Fatalf("还没计算，不该有定格数据: %+v", rec)
		}
		if rec.ComponentID == 0 || rec.ItemID == "" || rec.ComponentName == "" {
			t.Fatalf("每一行都要能看出属于哪个组件: %+v", rec)
		}
		if rec.ComponentName == "齿轮工坊" {
			if rec.ComponentID != w.component["账号 1/齿轮工坊"] || len(rec.Shares) != 3 {
				t.Fatalf("应带出组件和生效的比例: %+v", rec)
			}
			gearPlatforms[rec.Platform] = true
		}
		if rec.ComponentName == "没登记的作品" && len(rec.Shares) != 0 {
			t.Fatalf("没设比例的组件不该有比例: %+v", rec)
		}
	}
	if !gearPlatforms["pe"] || !gearPlatforms["pc"] {
		t.Fatalf("齿轮工坊应有手机版、电脑版两行: %v", gearPlatforms)
	}
}

func TestCalculateDistributesPerAccountAndPlatform(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()

	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err == nil {
		t.Fatal("没录到账金额时应拒绝计算")
	} else if e, _ := apperr.As(err); e == nil || e.Code != "no_bank_amount" {
		t.Fatalf("%v", err)
	}

	w.setBank("账号 1", "pe", 663_432)
	w.setBank("账号 1", "pc", 136_224)
	w.setBank("账号 2", "pe", 528_561)
	if d := w.detail(); d.Status != StatusPartial || d.BankTotalFen != 1_328_217 {
		t.Fatalf("录入后: status=%s bank=%d", d.Status, d.BankTotalFen)
	}

	res, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.Rows != 3 || res.DistributableFen != 1_272_612 || res.CompanyFen != 55_605 {
		t.Fatalf("%+v", res)
	}

	d := w.detail()
	if d.Status != StatusPartial { // 账号 3 有流水但还没录到账
		t.Fatalf("status = %s", d.Status)
	}
	if d.CompanyFen != 55_605 {
		t.Fatalf("公账合计 = %d", d.CompanyFen)
	}
	a1pe := w.row(d, "账号 1", "pe")
	if !a1pe.Calculated() || *a1pe.DistributableFen != 637_692 || *a1pe.CompanyFen != 25_740 || a1pe.TotalDiamonds != 2_010_400 {
		t.Fatalf("账号 1/pe: %+v", a1pe)
	}
	a2pe := w.row(d, "账号 2", "pe")
	if *a2pe.DistributableFen != 498_696 || *a2pe.CompanyFen != 29_865 {
		t.Fatalf("账号 2/pe: %+v", a2pe)
	}
	if a3 := w.row(d, "账号 3", "pe"); a3.Calculated() || a3.TotalDiamonds != 438_900 {
		t.Fatalf("账号 3/pe 不该被计算: %+v", a3)
	}

	want := map[string]int64{"甲": 309_566, "乙": 504_854, "丙": 328_000, "丁": 130_192}
	got := w.memberTotals(d)
	for name, fen := range want {
		if got[name] != fen {
			t.Errorf("成员%s 应得 %d, want %d", name, got[name], fen)
		}
	}
	var sum int64
	for _, fen := range got {
		sum += fen
	}
	if sum != res.DistributableFen {
		t.Fatalf("成员应得合计 %d ≠ 可分配 %d", sum, res.DistributableFen)
	}

	earned := map[int64]int64{}
	for _, rec := range d.Records {
		if rec.EarnedFen != nil {
			earned[rec.ListingID] = *rec.EarnedFen
			if !rec.Frozen || len(rec.Shares) == 0 {
				t.Fatalf("已计算的行应是定格数据并带比例: %+v", rec)
			}
		}
	}
	if earned[w.listing["账号 2/pe/田园厨房"]] != 325_479 || earned[w.listing["账号 2/pe/旅行背包"]] != 173_217 {
		t.Fatalf("各组件分得: %v", earned)
	}
	if _, ok := earned[w.listing["账号 2/pe/没登记的作品"]]; ok {
		t.Fatal("没登记的作品不该有分得金额")
	}

	// 录入账号 3 并再算一次：全部结清，之前的结果不变。
	w.setBank("账号 3", "pe", 100_000)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	d = w.detail()
	if d.Status != StatusSettled {
		t.Fatalf("status = %s", d.Status)
	}
	if got := w.memberTotals(d); got["乙"] != 504_854 {
		t.Fatalf("重算后成员乙 = %d", got["乙"])
	}
}

func TestCalculatedNumbersAreFrozenUntilRecalculated(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pc", 136_224)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	listing := w.listing["账号 1/pc/齿轮工坊"]

	// 之后回补流水把这天的数字改了（比如有退款）。
	changed := map[bjtime.Day]flow.Totals{"2026-11-01": {OrderCount: 10, RefundCount: 1, GrossDiamonds: 412_800, RefundDiamonds: 12_800, NetDiamonds: 400_000}}
	if err := w.fl.SaveRange(ctx, listing, "2026-11-01", "2026-11-01", changed); err != nil {
		t.Fatal(err)
	}
	d := w.detail()
	if r := w.row(d, "账号 1", "pc"); r.TotalDiamonds != 412_800 {
		t.Fatalf("已结算的数字不该跟着实时流水变: %+v", r)
	}
	// 没结算的账号仍然是实时的。
	if r := w.row(d, "账号 1", "pe"); r.TotalDiamonds != 2_010_400 || r.Calculated() {
		t.Fatalf("%+v", r)
	}

	// 重新计算后才采用新流水。
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	if r := w.row(w.detail(), "账号 1", "pc"); r.TotalDiamonds != 400_000 || *r.DistributableFen != 136_224 {
		t.Fatalf("重算后: %+v", r)
	}
}

func TestChangingBankAmountRedistributesThatRowOnly(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pc", 136_224)
	w.setBank("账号 2", "pe", 528_561)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}

	// 改金额：按定格的数据重新分配（与按 500,000 重新计算的结果一样，因为流水和比例都没变），一直是已计算。
	w.setBank("账号 2", "pe", 500_000)
	d := w.detail()
	if r := w.row(d, "账号 2", "pe"); !r.Calculated() || *r.DistributableFen != 471_749 || *r.CompanyFen != 28_251 || *r.BankAmountFen != 500_000 {
		t.Fatalf("账号 2/pe: %+v", r)
	}
	if r := w.row(d, "账号 1", "pc"); !r.Calculated() || *r.DistributableFen != 136_224 {
		t.Fatalf("账号 1/pc 不该受影响: %+v", r)
	}
	got := w.memberTotals(d)
	if got["丁"] != 123_157 || got["甲"] != 54_489 {
		t.Fatalf("成员应得: %v", got)
	}

	// 清除到账金额：这一行的计算作废，回到未录入。
	if err := w.svc.SetBankAmount(ctx, w.period.ID, w.account["账号 2"], "pe", nil, nil); err != nil {
		t.Fatal(err)
	}
	if r := w.row(w.detail(), "账号 2", "pe"); r.BankAmountFen != nil || r.Calculated() {
		t.Fatalf("%+v", r)
	}
	if got := w.memberTotals(w.detail()); got["丁"] != 0 {
		t.Fatalf("清除以后这一行的应得没了: %v", got)
	}

	neg := int64(-1)
	if err := w.svc.SetBankAmount(ctx, w.period.ID, w.account["账号 2"], "pe", &neg, nil); err == nil {
		t.Fatal("负数应被拒绝")
	}
	if err := w.svc.SetBankAmount(ctx, w.period.ID, 404, "pe", p64(1), nil); !apperr.IsNotFound(err) {
		t.Fatalf("账号不存在: %v", err)
	}
	if err := w.svc.SetBankAmount(ctx, 404, w.account["账号 2"], "pe", p64(1), nil); !apperr.IsNotFound(err) {
		t.Fatalf("结算期不存在: %v", err)
	}
}

func TestCalculateUsesSharesEffectiveOnPeriodEnd(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	gear := w.component["账号 1/齿轮工坊"]

	// 结算日之后才生效的新比例，不影响这一期。
	if _, err := w.cat.SetShares(ctx, gear, "2026-11-22", []catalog.ShareInput{{MemberID: w.member["丁"], RatioBps: 10000}}, "", nil); err != nil {
		t.Fatal(err)
	}
	w.setBank("账号 1", "pc", 100_000)
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := w.memberTotals(w.detail()); got["丁"] != 0 || got["甲"] != 40_000 {
		t.Fatalf("应按 3 月那组比例: %v", got)
	}

	// 结算日当天生效的比例则算数。
	if _, err := w.cat.SetShares(ctx, gear, "2026-11-21", []catalog.ShareInput{{MemberID: w.member["丙"], RatioBps: 10000}}, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	if got := w.memberTotals(w.detail()); got["丙"] != 100_000 || got["甲"] != 0 {
		t.Fatalf("应按结算日生效的比例: %v", got)
	}
}

func TestComponentOnBothPlatformsSharesOneSetOfRatios(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	gear := w.component["账号 1/齿轮工坊"]
	gearPE, gearPC := w.listing["账号 1/pe/齿轮工坊"], w.listing["账号 1/pc/齿轮工坊"]
	jia, yi, bing := w.member["甲"], w.member["乙"], w.member["丙"]

	// 账号 1 的两个平台各录一笔到账，各按自己的金额分。
	w.setBank("账号 1", "pe", 663_432)
	w.setBank("账号 1", "pc", 136_224)
	res, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	d := w.detail()

	// 手机版：齿轮工坊 1,932,400 钻，没登记的作品 78,000 钻，后者对应的到账留在公账。
	pe := w.row(d, "账号 1", "pe")
	if pe.TotalDiamonds != 2_010_400 || pe.RegisteredDiamonds != 1_932_400 || *pe.DistributableFen != 637_692 || *pe.CompanyFen != 25_740 {
		t.Fatalf("账号 1/pe: %+v", pe)
	}
	// 电脑版只有齿轮工坊：整笔分掉。
	pc := w.row(d, "账号 1", "pc")
	if pc.TotalDiamonds != 412_800 || pc.RegisteredDiamonds != 412_800 || *pc.DistributableFen != 136_224 || *pc.CompanyFen != 0 {
		t.Fatalf("账号 1/pc: %+v", pc)
	}

	// 明细：同一个组件两行，各自分到自己那个平台的可分配额，比例是同一套。
	recs := map[int64]RecordRow{}
	for _, rec := range d.Records {
		recs[rec.ListingID] = rec
	}
	rpe, rpc := recs[gearPE], recs[gearPC]
	if rpe.ComponentID != gear || rpc.ComponentID != gear || rpe.Platform != "pe" || rpc.Platform != "pc" ||
		rpe.ComponentName != "齿轮工坊" || rpe.ItemID != rpc.ItemID {
		t.Fatalf("齿轮工坊的两行: %+v / %+v", rpe, rpc)
	}
	// 两个平台在网易那边是两个作品 ID（电脑版的关联到手机版的），明细里显示的是组件的主 ID（手机版的）。
	c, err := w.cat.GetComponent(ctx, gear)
	if err != nil {
		t.Fatal(err)
	}
	if len(c.Platforms) != 2 || c.Platforms[0].ItemID != c.ItemID || c.Platforms[1].ItemID == c.ItemID || rpe.ItemID != c.ItemID {
		t.Fatalf("各平台的作品 ID: %+v，明细 %s", c.Platforms, rpe.ItemID)
	}
	if rpe.EarnedFen == nil || *rpe.EarnedFen != 637_692 || rpc.EarnedFen == nil || *rpc.EarnedFen != 136_224 {
		t.Fatalf("各平台分得: %v / %v", rpe.EarnedFen, rpc.EarnedFen)
	}
	if len(rpe.Shares) != 3 || fmt.Sprint(rpe.Shares) != fmt.Sprint(rpc.Shares) {
		t.Fatalf("两个平台应是同一套比例: %+v / %+v", rpe.Shares, rpc.Shares)
	}
	if other := recs[w.listing["账号 1/pe/没登记的作品"]]; other.EarnedFen != nil || len(other.Shares) != 0 || other.Totals.NetDiamonds != 78_000 {
		t.Fatalf("没登记的组件: %+v", other)
	}

	// 每个平台按 40/40/20 分自己那一笔：手机版 637,692 正好分完；电脑版 136,224 的三笔
	// 54,489.6 / 54,489.6 / 27,244.8 四舍五入后多出 1 分，从误差最大的第一笔扣回。
	type cell struct{ listing, member int64 }
	want := map[cell]int64{
		{gearPE, jia}: 255_077, {gearPE, yi}: 255_077, {gearPE, bing}: 127_538,
		{gearPC, jia}: 54_489, {gearPC, yi}: 54_490, {gearPC, bing}: 27_245,
	}
	rows, err := w.conn.Query(`SELECT listing_id, component_id, member_id, earned_fen FROM period_shares WHERE period_id = ?`, w.period.ID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	got := map[cell]int64{}
	for rows.Next() {
		var c cell
		var component, fen int64
		if err := rows.Scan(&c.listing, &component, &c.member, &fen); err != nil {
			t.Fatal(err)
		}
		if component != gear {
			t.Fatalf("应得应记在齿轮工坊名下: %+v, component = %d", c, component)
		}
		got[c] = fen
	}
	if len(got) != len(want) {
		t.Fatalf("应得 = %v, want %v", got, want)
	}
	for c, fen := range want {
		if got[c] != fen {
			t.Fatalf("应得 = %v, want %v", got, want)
		}
	}

	// 合计分文不差：每个"账号 × 平台"可分配 + 公账 = 到账；成员应得合计 = 两个平台的可分配之和。
	for _, r := range []AccountRow{pe, pc} {
		if *r.DistributableFen+*r.CompanyFen != *r.BankAmountFen {
			t.Fatalf("%s: %d + %d ≠ %d", r.Platform, *r.DistributableFen, *r.CompanyFen, *r.BankAmountFen)
		}
	}
	members := w.memberTotals(d)
	if members["甲"] != 309_566 || members["乙"] != 309_567 || members["丙"] != 154_783 {
		t.Fatalf("成员应得: %v", members)
	}
	if res.DistributableFen != 773_916 || res.CompanyFen != 25_740 || members["甲"]+members["乙"]+members["丙"] != res.DistributableFen {
		t.Fatalf("%+v, %v", res, members)
	}
}

func TestRegisteredMeansSharesEffectiveOnPeriodEnd(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	other := w.component["账号 1/没登记的作品"]
	w.setBank("账号 1", "pe", 663_432)

	// 结算日之后才开始生效的比例：这一期它还算没登记，那 78,000 钻对应的到账仍留在公账。
	if _, err := w.cat.SetShares(ctx, other, "2026-11-22", []catalog.ShareInput{{MemberID: w.member["丁"], RatioBps: 10000}}, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	if r := w.row(w.detail(), "账号 1", "pe"); r.RegisteredDiamonds != 1_932_400 || *r.CompanyFen != 25_740 {
		t.Fatalf("结算日之后的比例不算: %+v", r)
	}

	// 结算日当天生效就算登记了：整笔分掉，公账为 0。
	if _, err := w.cat.SetShares(ctx, other, "2026-11-21", []catalog.ShareInput{{MemberID: w.member["丁"], RatioBps: 10000}}, "", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}
	d := w.detail()
	if r := w.row(d, "账号 1", "pe"); r.RegisteredDiamonds != 2_010_400 || *r.DistributableFen != 663_432 || *r.CompanyFen != 0 {
		t.Fatalf("结算日当天生效的比例算数: %+v", r)
	}
	if got := w.memberTotals(d); got["丁"] != 25_740 {
		t.Fatalf("丁 = %d", got["丁"])
	}
}

// 跳过拉取只影响拉取和缺口检查（第三轮评审 H3）：设跳过之前已经卖出去的流水照常计入分母和分配，明细里照常列出（标着
// 跳过）。（修之前齿轮工坊电脑版的 412,800 钻从分母和分配里整笔拿掉，136,224 分全进公账。）
func TestSkippedPlatformStillCountsStoredFlows(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	if err := w.cat.SetSkipSync(ctx, w.component["账号 1/齿轮工坊"], "pc", true); err != nil {
		t.Fatal(err)
	}
	// 跳过的平台不查缺口：去掉它 11-10 以后的流水行，计算也不拦。
	if _, err := w.conn.Exec(`DELETE FROM flow_daily WHERE listing_id = ? AND day >= '2026-11-10'`, w.listing["账号 1/pc/齿轮工坊"]); err != nil {
		t.Fatal(err)
	}
	d := w.detail()
	found := false
	for _, rec := range d.Records {
		if rec.ListingID == w.listing["账号 1/pc/齿轮工坊"] {
			found = true
			if !rec.SkipSync || rec.Totals.NetDiamonds != 412_800 || rec.MissingDays != 0 {
				t.Fatalf("跳过拉取的平台照常列出: %+v", rec)
			}
		}
	}
	if !found {
		t.Fatal("跳过拉取、库里有流水的平台应列在明细里")
	}
	if r := w.row(d, "账号 1", "pc"); r.TotalDiamonds != 412_800 || r.RegisteredDiamonds != 412_800 {
		t.Fatalf("账号 1/pc: %+v", r)
	}
	if r := w.row(d, "账号 1", "pe"); r.TotalDiamonds != 2_010_400 || r.RegisteredDiamonds != 1_932_400 {
		t.Fatalf("手机版不受影响: %+v", r)
	}

	w.setBank("账号 1", "pc", 136_224)
	res, err := w.svc.Calculate(ctx, w.period.ID, nil)
	if err != nil {
		t.Fatal(err)
	}
	if res.DistributableFen != 136_224 || res.CompanyFen != 0 || len(res.Incomplete) != 0 {
		t.Fatalf("照常分配：%+v", res)
	}
	d = w.detail()
	if r := w.row(d, "账号 1", "pc"); r.TotalDiamonds != 412_800 || *r.DistributableFen != 136_224 || *r.CompanyFen != 0 {
		t.Fatalf("账号 1/pc: %+v", r)
	}
	if got := w.memberTotals(d); got["甲"]+got["乙"]+got["丙"] != 136_224 || got["丙"] == 0 {
		t.Fatalf("各人: %v", got)
	}
	for _, c := range d.Checks {
		if c.AccountID == w.account["账号 1"] && c.Platform == "pc" && (c.Drift == nil || c.Drift.Changed()) {
			t.Fatalf("算完以后没变：%+v", c)
		}
	}
}

func TestPaymentsBalancesAndYearEnd(t *testing.T) {
	w := newWorld(t)
	ctx := context.Background()
	w.setBank("账号 1", "pc", 100_000) // 甲 40000，乙 40000，丙 20000
	if _, err := w.svc.Calculate(ctx, w.period.ID, nil); err != nil {
		t.Fatal(err)
	}

	jia, yi, ding := w.member["甲"], w.member["乙"], w.member["丁"]
	pay := func(member int64, fen int64, date string) *Payment {
		t.Helper()
		p, err := w.svc.CreatePayment(ctx, PaymentInput{MemberID: member, AmountFen: fen, PaymentDate: bjtime.Day(date), Notes: " 备注 "}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return p
	}
	first := pay(jia, 10_000, "2026-11-25")
	pay(jia, 5_000, "2026-12-06")  // 1 天前
	pay(yi, 40_000, "2026-11-20")  // 17 天前，周期 15 天：已超期
	pay(ding, 7_000, "2025-12-31") // 上一年

	if first.Notes != "备注" || first.MemberName != "甲" {
		t.Fatalf("%+v", first)
	}
	for _, bad := range []PaymentInput{
		{MemberID: jia, AmountFen: 0, PaymentDate: "2026-12-01"},
		{MemberID: jia, AmountFen: 100, PaymentDate: "2026-12-32"},
		{MemberID: 404, AmountFen: 100, PaymentDate: "2026-12-01"},
	} {
		if _, err := w.svc.CreatePayment(ctx, bad, nil); err == nil {
			t.Errorf("应被拒绝: %+v", bad)
		}
	}

	list, total, err := w.svc.ListPayments(ctx, PaymentFilter{})
	if err != nil || total != 4 || len(list) != 4 || list[0].PaymentDate != "2026-12-06" {
		t.Fatalf("total=%d list=%+v err=%v", total, list, err)
	}
	list, total, _ = w.svc.ListPayments(ctx, PaymentFilter{MemberID: jia, From: "2026-12-01", To: "2026-12-31"})
	if total != 1 || list[0].AmountFen != 5_000 {
		t.Fatalf("筛选: %+v", list)
	}
	if _, total, _ = w.svc.ListPayments(ctx, PaymentFilter{Limit: 2, Offset: 2}); total != 4 {
		t.Fatalf("分页时总数应不变: %d", total)
	}

	balances, err := w.svc.Balances(ctx, 0)
	if err != nil || len(balances) != 4 {
		t.Fatalf("%+v, %v", balances, err)
	}
	by := map[string]Balance{}
	for _, b := range balances {
		by[b.Name] = b
	}
	if b := by["甲"]; b.EarnedFen != 40_000 || b.PaidFen != 15_000 || b.BalanceFen != 25_000 ||
		b.LastPaymentDate != "2026-12-06" || b.DaysSincePayment != 1 || b.NextDeadline != "2026-12-21" || b.OverdueSoon {
		t.Fatalf("甲: %+v", b)
	}
	if b := by["乙"]; b.BalanceFen != 0 || b.DaysSincePayment != 17 || !b.OverdueSoon {
		t.Fatalf("乙（已超期）: %+v", b)
	}
	if b := by["丙"]; b.LastPaymentDate != "" || !b.OverdueSoon || b.NextDeadline != "" {
		t.Fatalf("丙（从未打款但设了周期）: %+v", b)
	}

	// 临近截止（周期前 2 天）开始提醒；不提醒的成员从不提醒。
	w.now = bjtime.MustParse("2026-12-19").Start()
	if b, _ := w.svc.Balances(ctx, jia); !b[0].OverdueSoon || b[0].DaysSincePayment != 13 {
		t.Fatalf("甲 13 天后: %+v", b[0])
	}
	if _, err := w.cat.UpdateMember(ctx, jia, catalog.MemberPatch{SetCycle: true}); err != nil {
		t.Fatal(err)
	}
	if b, _ := w.svc.Balances(ctx, jia); b[0].OverdueSoon || b[0].NextDeadline != "" {
		t.Fatalf("不提醒: %+v", b[0])
	}

	// 年终结算：丁今年没有应得也没有打款，但在职，照样列出；停用且今年无往来的不列。
	off := false
	if _, err := w.cat.UpdateMember(ctx, ding, catalog.MemberPatch{IsActive: &off}); err != nil {
		t.Fatal(err)
	}
	rows, err := w.svc.YearEnd(ctx, 2026, 0)
	if err != nil || len(rows) != 3 {
		t.Fatalf("2026: %+v, %v", rows, err)
	}
	if rows[0].Name != "甲" || rows[0].EarnedFen != 40_000 || rows[0].PaidFen != 15_000 || rows[0].SurplusFen != 25_000 {
		t.Fatalf("%+v", rows[0])
	}
	// 已停用但 2025 年有打款的成员，2025 年的结算里要有他。
	rows, _ = w.svc.YearEnd(ctx, 2025, 0)
	found := false
	for _, r := range rows {
		if r.Name == "丁" && r.PaidFen == 7_000 && r.SurplusFen == -7_000 {
			found = true
		}
	}
	if !found {
		t.Fatalf("2025 年应包含已停用的丁: %+v", rows)
	}

	deleted, err := w.svc.DeletePayment(ctx, first.ID)
	if err != nil || deleted.AmountFen != 10_000 {
		t.Fatalf("%+v, %v", deleted, err)
	}
	if _, err := w.svc.DeletePayment(ctx, first.ID); !apperr.IsNotFound(err) {
		t.Fatalf("重复删除: %v", err)
	}
}
