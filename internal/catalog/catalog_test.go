package catalog

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"

	"arris/internal/apperr"
	"arris/internal/bjtime"
	"arris/internal/db"
	"arris/internal/db/dbtest"
)

func newStore(t *testing.T) (*Store, *sql.DB) {
	t.Helper()
	conn := dbtest.New(t)
	s := New(conn)
	s.Now = func() time.Time { return time.Unix(1_800_000_000, 0) }
	return s, conn
}

func wantCode(t *testing.T, err error, code string) {
	t.Helper()
	e, ok := apperr.As(err)
	if !ok || e.Code != code {
		t.Fatalf("err = %v, 期望代号 %q", err, code)
	}
}

func ptr(n int64) *int64 { return &n }

func strPtr(s string) *string { return &s }

func addAccount(t *testing.T, conn *sql.DB, label string) int64 {
	t.Helper()
	res, err := conn.Exec(`INSERT INTO netease_accounts (label, created_at, updated_at) VALUES (?, 0, 0)`, label)
	if err != nil {
		t.Fatal(err)
	}
	id, _ := res.LastInsertId()
	return id
}

// 测试用的网易作品 ID（19 位数字）。
const (
	itemGear    = "4620000000000001375"
	itemLib     = "4620000000000002222"
	itemKitchen = "4620000000000003333"
)

// 电脑版作品是另一个作品 ID，用 relate_item_id 指向手机版的那件（2026-12 实测的形状）。
const (
	itemGearPC  = "4620000000000009375" // 齿轮工坊的电脑版，指向 itemGear
	itemPCOnly  = "4620000000000007777" // 只在电脑版上架
	itemGhost   = "4620000000000005555" // 只被电脑版的关联字段指着，从没出现在手机版列表里
	itemGhostPC = "4620000000000005556"
)

// pcItem 是一件电脑版作品：自己的 ID，加上指向手机版那件的关联字段（空串表示没有）。
func pcItem(itemID, relate, name string) RemoteItem {
	return RemoteItem{ItemID: itemID, RelateItemID: relate, Name: name}
}

func at(s *Store, unix int64) { s.Now = func() time.Time { return time.Unix(unix, 0) } }

// ensure 在一个事务里调用 EnsureListing，出错就让测试失败。
func ensure(t *testing.T, s *Store, accountID int64, platform, itemID, name string) Ensured {
	t.Helper()
	return ensureItem(t, s, accountID, platform, RemoteItem{ItemID: itemID, Name: name})
}

func ensureItem(t *testing.T, s *Store, accountID int64, platform string, item RemoteItem) Ensured {
	t.Helper()
	ctx := context.Background()
	var out Ensured
	err := db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
		var err error
		out, err = s.EnsureListing(ctx, tx, accountID, platform, item)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func mirror(t *testing.T, s *Store, accountID int64, platform string, items ...RemoteItem) MirrorResult {
	t.Helper()
	res, err := s.MirrorListings(context.Background(), accountID, platform, items)
	if err != nil {
		t.Fatal(err)
	}
	return res
}

func count(t *testing.T, conn *sql.DB, query string, args ...any) int {
	t.Helper()
	var n int
	if err := conn.QueryRow(query, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// componentByItem 按（账号, item_id）取组件（带各平台的上架情况）。
func componentByItem(t *testing.T, s *Store, accountID int64, itemID string) *Component {
	t.Helper()
	var id int64
	if err := s.DB.QueryRow(`SELECT id FROM components WHERE account_id = ? AND item_id = ?`, accountID, itemID).Scan(&id); err != nil {
		t.Fatalf("找不到组件 %d/%s: %v", accountID, itemID, err)
	}
	c, err := s.GetComponent(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// platformOf 返回组件在某个平台的上架情况；没上架这个平台时让测试失败。
func platformOf(t *testing.T, c *Component, platform string) Listing {
	t.Helper()
	for _, l := range c.Platforms {
		if l.Platform == platform {
			return l
		}
	}
	t.Fatalf("组件 %d 没有 %s 平台: %+v", c.ID, platform, c.Platforms)
	return Listing{}
}

func TestMembers(t *testing.T) {
	s, _ := newStore(t)
	ctx := context.Background()

	a, err := s.CreateMember(ctx, "  成员甲 ", ptr(15))
	if err != nil {
		t.Fatal(err)
	}
	if a.Name != "成员甲" || !a.IsActive || *a.PayoutCycleDays != 15 {
		t.Fatalf("%+v", a)
	}
	if _, err := s.CreateMember(ctx, "成员甲", nil); err == nil {
		t.Fatal("重名应被拒绝")
	} else {
		wantCode(t, err, "member_exists")
	}
	if _, err := s.CreateMember(ctx, "   ", nil); err == nil {
		t.Fatal("空名称应被拒绝")
	}
	if _, err := s.CreateMember(ctx, "乙", ptr(0)); err == nil {
		t.Fatal("周期 0 天应被拒绝")
	} else {
		wantCode(t, err, "bad_cycle")
	}

	// 只改周期为"不提醒"，名称和状态保持不变。
	got, err := s.UpdateMember(ctx, a.ID, MemberPatch{SetCycle: true, PayoutCycleDays: nil})
	if err != nil {
		t.Fatal(err)
	}
	if got.PayoutCycleDays != nil || got.Name != "成员甲" || !got.IsActive {
		t.Fatalf("%+v", got)
	}
	// 不带 SetCycle 时周期不动。
	off := false
	got, err = s.UpdateMember(ctx, a.ID, MemberPatch{IsActive: &off})
	if err != nil {
		t.Fatal(err)
	}
	if got.IsActive || got.PayoutCycleDays != nil {
		t.Fatalf("%+v", got)
	}

	if _, err := s.GetMember(ctx, 9999); !apperr.IsNotFound(err) {
		t.Fatalf("不存在的成员: %v", err)
	}
	list, err := s.ListMembers(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("ListMembers = %v, %v", list, err)
	}
}

func TestMirrorOneComponentPerItemAcrossPlatforms(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")

	res := mirror(t, s, acct, PlatformPE,
		RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "online", PriceType: "diamond", Price: 600, OnlineTime: "2026-01-02"},
		RemoteItem{ItemID: " " + itemLib + " ", Name: " 核心前置库 ", Status: "online", PriceType: "free"},
		RemoteItem{ItemID: itemGear, Name: "重复项应被忽略"},
		RemoteItem{ItemID: "  ", Name: "没有作品 ID 的应被忽略"},
	)
	if res != (MirrorResult{NewComponents: 2, Added: 2}) {
		t.Fatalf("首次镜像: %+v", res)
	}
	list, err := s.ListComponents(ctx)
	if err != nil || len(list) != 2 {
		t.Fatalf("ListComponents = %+v, %v", list, err)
	}
	gear, lib := list[0], list[1]
	if gear.AccountID != acct || gear.ItemID != itemGear || gear.Name != "齿轮工坊" || gear.OwnerMemberID != nil || len(gear.Platforms) != 1 {
		t.Fatalf("组件: %+v", gear)
	}
	pe := gear.Platforms[0]
	if pe.Platform != PlatformPE || pe.ItemID != itemGear || pe.ComponentID != gear.ID || pe.Status != "online" || pe.PriceType != "diamond" ||
		pe.Price != 600 || pe.OnlineTime != "2026-01-02" || pe.FirstSeenAt != 1_800_000_000 || pe.LastSeenAt != 1_800_000_000 ||
		pe.MissingSince != nil || pe.SkipSync {
		t.Fatalf("手机版上架情况: %+v", pe)
	}
	if lib.ItemID != itemLib || lib.Name != "核心前置库" {
		t.Fatalf("作品 ID 和名字应去掉首尾空白: %+v", lib)
	}

	// 同一个作品 ID 也出现在电脑版列表里：还是这个组件，多了一个平台。实测两个平台的作品 ID 并不相同
	// （见 TestMirrorMergesPCItemByRelateID），这条规则留着无害。
	at(s, 1_800_000_600)
	res = mirror(t, s, acct, PlatformPC, RemoteItem{ItemID: itemGear, Name: "齿轮工坊", Status: "online", PriceType: "diamond", Price: 900})
	if res != (MirrorResult{Added: 1}) {
		t.Fatalf("电脑版镜像: %+v", res)
	}
	got, err := s.GetComponent(ctx, gear.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Platforms) != 2 || got.Platforms[0].Platform != PlatformPE || got.Platforms[1].Platform != PlatformPC {
		t.Fatalf("应有手机版、电脑版两个平台（手机版在前）: %+v", got.Platforms)
	}
	if got.Platforms[1].Price != 900 || got.Platforms[1].FirstSeenAt != 1_800_000_600 || got.Platforms[0].Price != 600 || got.Platforms[0].LastSeenAt != 1_800_000_000 {
		t.Fatalf("两个平台的信息各管各的: %+v", got.Platforms)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM components`); n != 2 {
		t.Fatalf("组件数 = %d", n)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM listings`); n != 3 {
		t.Fatalf("listing 数 = %d", n)
	}
	// 电脑版的镜像不动手机版：只在手机版上架的作品不会被记为消失。
	if l := platformOf(t, componentByItem(t, s, acct, itemLib), PlatformPE); l.MissingSince != nil {
		t.Fatalf("%+v", l)
	}

	if _, err := s.MirrorListings(ctx, acct, "ios", nil); err == nil {
		t.Fatal("未知平台应被拒绝")
	} else {
		wantCode(t, err, "bad_platform")
	}
}

func TestMirrorSameItemUnderTwoAccounts(t *testing.T) {
	s, conn := newStore(t)
	a1 := addAccount(t, conn, "账号 1")
	a2 := addAccount(t, conn, "账号 2")

	mirror(t, s, a1, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	if res := mirror(t, s, a2, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}); res.NewComponents != 1 {
		t.Fatalf("另一个账号下的同一个作品 ID 应是新组件: %+v", res)
	}
	c1, c2 := componentByItem(t, s, a1, itemGear), componentByItem(t, s, a2, itemGear)
	if c1.ID == c2.ID || c1.AccountID != a1 || c2.AccountID != a2 || c1.Name != c2.Name {
		t.Fatalf("两个账号应各有一个（可以重名的）组件: %+v / %+v", c1, c2)
	}

	// 一个账号的镜像不碰另一个账号的作品（连续两次完整的列表里都没有才记消失）。
	at(s, 1_800_000_600)
	mirror(t, s, a2, PlatformPE)
	at(s, 1_800_001_200)
	mirror(t, s, a2, PlatformPE)
	if l := platformOf(t, componentByItem(t, s, a1, itemGear), PlatformPE); l.MissingSince != nil {
		t.Fatalf("账号 1 的作品不该被记为消失: %+v", l)
	}
	if l := platformOf(t, componentByItem(t, s, a2, itemGear), PlatformPE); l.MissingSince == nil {
		t.Fatalf("账号 2 的作品应记为消失: %+v", l)
	}
}

func TestMirrorRenameKeepsComponentAndWhatHangsOnIt(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")
	m, _ := s.CreateMember(ctx, "成员甲", nil)

	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	mirror(t, s, acct, PlatformPC, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	before := componentByItem(t, s, acct, itemGear)
	pe, pc := platformOf(t, before, PlatformPE), platformOf(t, before, PlatformPC)
	if _, err := s.UpdateComponent(ctx, before.ID, ComponentPatch{SetOwner: true, Owner: &m.ID, Notes: strPtr("主力")}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetShares(ctx, before.ID, "2026-03-01", []ShareInput{{m.ID, 10000}}, "", nil); err != nil {
		t.Fatal(err)
	}
	// 历史流水（平时由 flow 写入）。
	if _, err := conn.Exec(`INSERT INTO flow_daily (listing_id, day, order_count, gross_diamonds, net_diamonds, fetched_at)
		VALUES (?, '2026-11-01', 3, 900, 900, 0)`, pe.ID); err != nil {
		t.Fatal(err)
	}

	at(s, 1_800_000_600)
	if res := mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊 2"}); res != (MirrorResult{Updated: 1, Renamed: 1}) {
		t.Fatalf("改名: %+v", res)
	}
	after, err := s.GetComponent(ctx, before.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Name != "齿轮工坊 2" || after.OwnerMemberID == nil || *after.OwnerMemberID != m.ID || after.Notes != "主力" {
		t.Fatalf("改名后: %+v", after)
	}
	if platformOf(t, after, PlatformPE).ID != pe.ID || platformOf(t, after, PlatformPC).ID != pc.ID {
		t.Fatalf("listing 不该换: %+v", after.Platforms)
	}
	if history, _ := s.ShareHistory(ctx, before.ID); len(history) != 1 {
		t.Fatalf("分成比例应还在: %+v", history)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM flow_daily WHERE listing_id = ?`, pe.ID); n != 1 {
		t.Fatalf("历史流水应还在: %d", n)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM components`); n != 1 {
		t.Fatalf("改名不该多出组件: %d", n)
	}

	// 电脑版列表带着同样的新名字：名字已经是它了，不算又改了一次。
	if res := mirror(t, s, acct, PlatformPC, RemoteItem{ItemID: itemGear, Name: "齿轮工坊 2"}); res != (MirrorResult{Updated: 1}) {
		t.Fatalf("%+v", res)
	}
	// 网易返回的名字为空时不拿它覆盖。
	if res := mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: " "}); res.Renamed != 0 {
		t.Fatalf("%+v", res)
	}
	if c := componentByItem(t, s, acct, itemGear); c.Name != "齿轮工坊 2" {
		t.Fatalf("名字被空值覆盖了: %q", c.Name)
	}
}

func TestMirrorMissingIsPerPlatform(t *testing.T) {
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}, RemoteItem{ItemID: itemLib, Name: "核心前置库"})
	mirror(t, s, acct, PlatformPC, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})

	// 作品只从电脑版列表里消失：只有电脑版记下消失时间（第二次完整的列表里还没有才记，记第一次没看到的时间）。
	at(s, 1_800_000_600)
	if res := mirror(t, s, acct, PlatformPC); res != (MirrorResult{Unseen: 1}) {
		t.Fatalf("电脑版第一次没看到: %+v", res)
	}
	at(s, 1_800_001_200) // 两次缺席之间至少隔 10 分钟才算第二次（r15 F1）
	if res := mirror(t, s, acct, PlatformPC); res != (MirrorResult{Missing: 1}) {
		t.Fatalf("电脑版下架: %+v", res)
	}
	gear := componentByItem(t, s, acct, itemGear)
	if l := platformOf(t, gear, PlatformPC); l.MissingSince == nil || *l.MissingSince != 1_800_001_200 {
		t.Fatalf("电脑版应记下消失时间（记成标消失的那一次）: %+v", l)
	}
	if l := platformOf(t, gear, PlatformPE); l.MissingSince != nil {
		t.Fatalf("手机版不受影响: %+v", l)
	}

	// 手机版照常刷新，不动电脑版的消失标记。
	at(s, 1_800_001_200)
	if res := mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}, RemoteItem{ItemID: itemLib, Name: "核心前置库"}); res != (MirrorResult{Updated: 2}) {
		t.Fatalf("%+v", res)
	}
	// 再镜像一次空的电脑版列表：已经记着消失的，消失时间不往后挪。
	at(s, 1_800_001_800)
	if res := mirror(t, s, acct, PlatformPC); res.Missing != 0 {
		t.Fatalf("%+v", res)
	}
	gear = componentByItem(t, s, acct, itemGear)
	if l := platformOf(t, gear, PlatformPE); l.LastSeenAt != 1_800_001_200 || l.MissingSince != nil {
		t.Fatalf("手机版: %+v", l)
	}
	if l := platformOf(t, gear, PlatformPC); l.LastSeenAt != 1_800_000_000 || l.MissingSince == nil || *l.MissingSince != 1_800_001_200 {
		t.Fatalf("电脑版: %+v", l)
	}

	// 重新出现：消失标记清掉，还是原来那一行。
	at(s, 1_800_002_400)
	if res := mirror(t, s, acct, PlatformPC, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}); res != (MirrorResult{Updated: 1}) {
		t.Fatalf("重新出现: %+v", res)
	}
	back := platformOf(t, componentByItem(t, s, acct, itemGear), PlatformPC)
	if back.MissingSince != nil || back.LastSeenAt != 1_800_002_400 || back.FirstSeenAt != 1_800_000_000 || back.ID != platformOf(t, gear, PlatformPC).ID {
		t.Fatalf("重新出现后: %+v", back)
	}
}

func TestMirrorNeverDeletes(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}, RemoteItem{ItemID: itemLib, Name: "核心前置库"})
	mirror(t, s, acct, PlatformPC, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	pe := platformOf(t, componentByItem(t, s, acct, itemGear), PlatformPE)
	if _, err := conn.Exec(`INSERT INTO flow_daily (listing_id, day, gross_diamonds, net_diamonds, fetched_at) VALUES (?, '2026-11-01', 100, 100, 0)`, pe.ID); err != nil {
		t.Fatal(err)
	}

	// 两个平台的列表连续两次都空了：全部记为消失，但一行都不删。
	at(s, 1_800_000_600)
	if res := mirror(t, s, acct, PlatformPE); res.Unseen != 2 || res.Missing != 0 {
		t.Fatalf("%+v", res)
	}
	if res := mirror(t, s, acct, PlatformPC); res.Unseen != 1 || res.Missing != 0 {
		t.Fatalf("%+v", res)
	}
	at(s, 1_800_001_200) // 两次缺席之间至少隔 10 分钟才算第二次（r15 F1）
	if res := mirror(t, s, acct, PlatformPE); res.Missing != 2 {
		t.Fatalf("%+v", res)
	}
	if res := mirror(t, s, acct, PlatformPC); res.Missing != 1 {
		t.Fatalf("%+v", res)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM components`); n != 2 {
		t.Fatalf("组件数 = %d", n)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM listings WHERE missing_since = 1800001200`); n != 3 {
		t.Fatalf("应有 3 行记为消失: %d", n)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM flow_daily`); n != 1 {
		t.Fatalf("流水被删了: %d", n)
	}
	list, err := s.ListComponents(ctx)
	if err != nil || len(list) != 2 || len(list[0].Platforms) != 2 {
		t.Fatalf("消失的组件仍应列出: %+v, %v", list, err)
	}
}

func TestAccountWithComponentsCannotBeDeleted(t *testing.T) {
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	empty := addAccount(t, conn, "账号 2")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})

	if _, err := conn.Exec(`DELETE FROM netease_accounts WHERE id = ?`, acct); err == nil {
		t.Fatal("有组件的账号不该能直接删掉（会连带清掉流水历史）")
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM listings`); n != 1 {
		t.Fatalf("listing 数 = %d", n)
	}
	if _, err := conn.Exec(`DELETE FROM netease_accounts WHERE id = ?`, empty); err != nil {
		t.Fatalf("没有组件的账号可以删: %v", err)
	}
}

func TestEnsureListingIsIdempotentAndLocal(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")
	m, _ := s.CreateMember(ctx, "成员甲", nil)

	first := ensure(t, s, acct, PlatformPE, itemGear, "齿轮工坊")
	if !first.NewComponent || !first.NewListing || first.Renamed || first.ComponentID == 0 || first.ListingID == 0 {
		t.Fatalf("第一次: %+v", first)
	}
	again := ensure(t, s, acct, PlatformPE, itemGear, "齿轮工坊")
	if again != (Ensured{ComponentID: first.ComponentID, ListingID: first.ListingID}) {
		t.Fatalf("重复调用应找到同一行、什么都不新建: %+v", again)
	}
	pc := ensure(t, s, acct, PlatformPC, itemGear, "齿轮工坊")
	if pc.ComponentID != first.ComponentID || pc.NewComponent || !pc.NewListing || pc.ListingID == first.ListingID {
		t.Fatalf("另一个平台: %+v", pc)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM components`); n != 1 {
		t.Fatalf("组件数 = %d", n)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM listings`); n != 2 {
		t.Fatalf("listing 数 = %d", n)
	}

	// 只处理这一件作品：同平台别的作品不会被记为消失。
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}, RemoteItem{ItemID: itemLib, Name: "核心前置库"})
	if e := ensure(t, s, acct, PlatformPE, itemKitchen, "田园厨房"); !e.NewComponent {
		t.Fatalf("%+v", e)
	}
	if l := platformOf(t, componentByItem(t, s, acct, itemLib), PlatformPE); l.MissingSince != nil {
		t.Fatalf("不该把列表里没提到的作品记为消失: %+v", l)
	}

	// 不改动管理员的设置。
	if _, err := s.UpdateComponent(ctx, first.ComponentID, ComponentPatch{SetOwner: true, Owner: &m.ID}); err != nil {
		t.Fatal(err)
	}
	if err := s.SetSkipSync(ctx, first.ComponentID, PlatformPE, true); err != nil {
		t.Fatal(err)
	}
	ensure(t, s, acct, PlatformPE, itemGear, "齿轮工坊")
	c := componentByItem(t, s, acct, itemGear)
	if c.OwnerMemberID == nil || *c.OwnerMemberID != m.ID || !platformOf(t, c, PlatformPE).SkipSync {
		t.Fatalf("负责人或跳过拉取被改掉了: %+v", c)
	}

	try := func(platform string, item RemoteItem) error {
		return db.Tx(ctx, s.DB, func(tx *sql.Tx) error {
			_, err := s.EnsureListing(ctx, tx, acct, platform, item)
			return err
		})
	}
	wantCode(t, try("ios", RemoteItem{ItemID: itemGear}), "bad_platform")
	wantCode(t, try(PlatformPE, RemoteItem{ItemID: "  ", Name: "没有 ID"}), "bad_item_id")
}

// ───── 电脑版作品按关联字段并入组件（实测：同一件作品在两个平台是两个作品 ID）─────

func TestMirrorMergesPCItemByRelateID(t *testing.T) {
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")

	// 先手机版：齿轮工坊、核心前置库（只在手机版上架）。
	res := mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}, RemoteItem{ItemID: itemLib, Name: "核心前置库"})
	if res != (MirrorResult{NewComponents: 2, Added: 2}) {
		t.Fatalf("手机版: %+v", res)
	}
	// 再电脑版：齿轮工坊的电脑版（另一个 ID，关联字段指向手机版那件）、一件只在电脑版上架的。
	pcList := []RemoteItem{pcItem(itemGearPC, itemGear, "齿轮工坊"), pcItem(itemPCOnly, "", "电脑版独占")}
	if res := mirror(t, s, acct, PlatformPC, pcList...); res != (MirrorResult{NewComponents: 1, Added: 2}) {
		t.Fatalf("电脑版: %+v", res)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM components`); n != 3 {
		t.Fatalf("应是 3 个组件: %d", n)
	}
	gear := componentByItem(t, s, acct, itemGear)
	if gear.Name != "齿轮工坊" || len(gear.Platforms) != 2 ||
		platformOf(t, gear, PlatformPE).ItemID != itemGear || platformOf(t, gear, PlatformPC).ItemID != itemGearPC {
		t.Fatalf("齿轮工坊应是一个组件、两个平台各带自己的作品 ID: %+v", gear)
	}
	if lib := componentByItem(t, s, acct, itemLib); len(lib.Platforms) != 1 || lib.Platforms[0].Platform != PlatformPE {
		t.Fatalf("只在手机版上架: %+v", lib)
	}
	only := componentByItem(t, s, acct, itemPCOnly)
	if only.Name != "电脑版独占" || len(only.Platforms) != 1 || only.Platforms[0].Platform != PlatformPC || only.Platforms[0].ItemID != itemPCOnly {
		t.Fatalf("只在电脑版上架: %+v", only)
	}

	// 再各刷新一遍：什么都不新建。
	if res := mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}, RemoteItem{ItemID: itemLib, Name: "核心前置库"}); res != (MirrorResult{Updated: 2}) {
		t.Fatalf("%+v", res)
	}
	if res := mirror(t, s, acct, PlatformPC, pcList...); res != (MirrorResult{Updated: 2}) {
		t.Fatalf("%+v", res)
	}
}

func TestMirrorPCBeforePEGivesSameComponent(t *testing.T) {
	// 两种顺序各来一遍，结果一样：一个组件，主 ID 是手机版的，两个平台各带自己的作品 ID。
	shape := func(peFirst bool) string {
		s, conn := newStore(t)
		acct := addAccount(t, conn, "账号 1")
		pe := func() MirrorResult {
			return mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
		}
		pc := func() MirrorResult {
			return mirror(t, s, acct, PlatformPC, pcItem(itemGearPC, itemGear, "齿轮工坊"))
		}
		var first, second MirrorResult
		if peFirst {
			first, second = pe(), pc()
		} else {
			first, second = pc(), pe() // 电脑版先到：按关联字段先把组件建出来，手机版来了自然对上
		}
		if first != (MirrorResult{NewComponents: 1, Added: 1}) || second != (MirrorResult{Added: 1}) {
			t.Fatalf("手机版先=%v: %+v, %+v", peFirst, first, second)
		}
		list, err := s.ListComponents(context.Background())
		if err != nil || len(list) != 1 {
			t.Fatalf("应只有一个组件: %+v, %v", list, err)
		}
		c := &list[0]
		return fmt.Sprintf("%s %s pe=%s pc=%s", c.ItemID, c.Name, platformOf(t, c, PlatformPE).ItemID, platformOf(t, c, PlatformPC).ItemID)
	}
	want := itemGear + " 齿轮工坊 pe=" + itemGear + " pc=" + itemGearPC
	if a, b := shape(true), shape(false); a != want || b != want {
		t.Fatalf("先手机版: %s\n先电脑版: %s\nwant: %s", a, b, want)
	}
}

func TestMirrorRelateToItemNeverOnPEList(t *testing.T) {
	// 电脑版作品指向的手机版作品始终不在手机版列表里：组件照样建出来，主 ID 取关联字段，名字取电脑版的。
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemLib, Name: "核心前置库"})
	mirror(t, s, acct, PlatformPC, pcItem(itemGhostPC, itemGhost, "幽灵作品"))
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemLib, Name: "核心前置库"}) // 手机版再刷新也不会动它

	c := componentByItem(t, s, acct, itemGhost)
	if c.Name != "幽灵作品" || len(c.Platforms) != 1 || c.Platforms[0].Platform != PlatformPC ||
		c.Platforms[0].ItemID != itemGhostPC || c.Platforms[0].MissingSince != nil {
		t.Fatalf("%+v", c)
	}
	// 没有手机版可以为准，名字跟着电脑版改。
	if res := mirror(t, s, acct, PlatformPC, pcItem(itemGhostPC, itemGhost, "幽灵作品 2")); res != (MirrorResult{Updated: 1, Renamed: 1}) {
		t.Fatalf("%+v", res)
	}
}

func TestMirrorPCDisappearingOnlyAffectsPC(t *testing.T) {
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	mirror(t, s, acct, PlatformPC, pcItem(itemGearPC, itemGear, "齿轮工坊"))
	before := platformOf(t, componentByItem(t, s, acct, itemGear), PlatformPC)

	// 电脑版那件从列表里消失（连续两次）：只有电脑版的 listing 记下消失时间。
	at(s, 1_800_000_600)
	if res := mirror(t, s, acct, PlatformPC); res != (MirrorResult{Unseen: 1}) {
		t.Fatalf("%+v", res)
	}
	at(s, 1_800_001_200) // 两次缺席之间至少隔 10 分钟才算第二次（r15 F1）
	if res := mirror(t, s, acct, PlatformPC); res != (MirrorResult{Missing: 1}) {
		t.Fatalf("%+v", res)
	}
	gear := componentByItem(t, s, acct, itemGear)
	if l := platformOf(t, gear, PlatformPC); l.MissingSince == nil || *l.MissingSince != 1_800_001_200 {
		t.Fatalf("电脑版应记下消失时间（记成标消失的那一次）: %+v", l)
	}
	if l := platformOf(t, gear, PlatformPE); l.MissingSince != nil {
		t.Fatalf("手机版不受影响: %+v", l)
	}
	// 手机版照常刷新，不碰电脑版的消失标记。
	if res := mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}); res != (MirrorResult{Updated: 1}) {
		t.Fatalf("%+v", res)
	}
	// 重新出现：还是原来那一行，还在这个组件里。
	at(s, 1_800_001_200)
	if res := mirror(t, s, acct, PlatformPC, pcItem(itemGearPC, itemGear, "齿轮工坊")); res != (MirrorResult{Updated: 1}) {
		t.Fatalf("%+v", res)
	}
	back := platformOf(t, componentByItem(t, s, acct, itemGear), PlatformPC)
	if back.ID != before.ID || back.MissingSince != nil || back.LastSeenAt != 1_800_001_200 {
		t.Fatalf("重新出现后: %+v", back)
	}
}

func TestExistingListingKeepsItsComponent(t *testing.T) {
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})

	// 电脑版那件起初不带关联字段：自成一个只在电脑版的组件。
	mirror(t, s, acct, PlatformPC, pcItem(itemGearPC, "", "齿轮工坊"))
	alone := componentByItem(t, s, acct, itemGearPC)
	listing := platformOf(t, alone, PlatformPC)

	// 后来网易补上了关联：listing 不换组件（它身上可能已经挂着流水和结算记录），统计里记一笔。
	if res := mirror(t, s, acct, PlatformPC, pcItem(itemGearPC, itemGear, "齿轮工坊")); res != (MirrorResult{Updated: 1, Mismatched: 1}) {
		t.Fatalf("%+v", res)
	}
	if l := platformOf(t, componentByItem(t, s, acct, itemGearPC), PlatformPC); l.ID != listing.ID {
		t.Fatalf("listing 不该换组件: %+v", l)
	}
	if gear := componentByItem(t, s, acct, itemGear); len(gear.Platforms) != 1 {
		t.Fatalf("手机版的组件不该多出电脑版: %+v", gear.Platforms)
	}
	// 每次镜像都重新数，关联变回来就不再记。
	if res := mirror(t, s, acct, PlatformPC, pcItem(itemGearPC, itemGear, "齿轮工坊")); res.Mismatched != 1 {
		t.Fatalf("%+v", res)
	}
	if res := mirror(t, s, acct, PlatformPC, pcItem(itemGearPC, "", "齿轮工坊")); res.Mismatched != 0 {
		t.Fatalf("%+v", res)
	}

	// 反过来：已经并进手机版组件的电脑版作品，关联字段没了，也不搬走，不另建组件。
	s2, conn2 := newStore(t)
	acct2 := addAccount(t, conn2, "账号 1")
	mirror(t, s2, acct2, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	mirror(t, s2, acct2, PlatformPC, pcItem(itemGearPC, itemGear, "齿轮工坊"))
	if res := mirror(t, s2, acct2, PlatformPC, pcItem(itemGearPC, "", "齿轮工坊")); res != (MirrorResult{Updated: 1, Mismatched: 1}) {
		t.Fatalf("%+v", res)
	}
	if gear := componentByItem(t, s2, acct2, itemGear); len(gear.Platforms) != 2 || count(t, conn2, `SELECT COUNT(*) FROM components`) != 1 {
		t.Fatalf("电脑版应还在原来的组件里: %+v", gear.Platforms)
	}
}

func TestTwoPCItemsRelatingToOnePEItem(t *testing.T) {
	// 两件电脑版作品指向同一件手机版作品（例如电脑版换了 ID 重新上架）：组件在电脑版上只能有一行，
	// 先来的并进去，后来的按自己的 ID 自成一个组件，统计里记一笔。
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	res := mirror(t, s, acct, PlatformPC, pcItem(itemGearPC, itemGear, "齿轮工坊"), pcItem(itemPCOnly, itemGear, "齿轮工坊 新版"))
	if res != (MirrorResult{NewComponents: 1, Added: 2, Mismatched: 1}) {
		t.Fatalf("%+v", res)
	}
	if l := platformOf(t, componentByItem(t, s, acct, itemGear), PlatformPC); l.ItemID != itemGearPC {
		t.Fatalf("先来的并进手机版的组件: %+v", l)
	}
	if c := componentByItem(t, s, acct, itemPCOnly); c.Name != "齿轮工坊 新版" || platformOf(t, c, PlatformPC).ItemID != itemPCOnly {
		t.Fatalf("后来的自成一个组件: %+v", c)
	}
}

func TestContradictoryRelationsFailTheWholeMirror(t *testing.T) {
	// 作品列表自相矛盾：A 说自己对应手机版的 B（B 的组件在电脑版上就被 A 占了），而 B 又以电脑版作品出现、
	// 指向一个电脑版也已被占的组件。哪个组件都放不下 B，整个镜像报错、什么都不写，而不是悄悄丢掉一件作品。
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	_, err := s.MirrorListings(context.Background(), acct, PlatformPC, []RemoteItem{
		pcItem(itemGearPC, itemGear, "齿轮工坊"), // 占了齿轮工坊在电脑版上的一行
		pcItem(itemPCOnly, itemGhost, "甲"),   // 按关联建出主 ID 为 itemGhost 的组件，占了它在电脑版上的一行
		pcItem(itemGhost, itemGear, "乙"),     // 齿轮工坊被占，退回按自己的 ID：itemGhost 的组件也被占
	})
	wantCode(t, err, "item_conflict")
	if n := count(t, conn, `SELECT COUNT(*) FROM listings WHERE platform = 'pc'`); n != 0 {
		t.Fatalf("出错时整个镜像应回滚: %d", n)
	}
}

func TestComponentNameFollowsPEFirst(t *testing.T) {
	// 两个平台名字不同时以手机版为准，来回刷新不会来回改名；手机版从列表里消失后跟着电脑版。
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	pc := pcItem(itemGearPC, itemGear, "齿轮工坊 电脑版")
	name := func() string { return componentByItem(t, s, acct, itemGear).Name }

	mirror(t, s, acct, PlatformPC, pc)
	if got := name(); got != "齿轮工坊 电脑版" {
		t.Fatalf("先到的电脑版定名: %q", got)
	}
	if res := mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}); res.Renamed != 1 || name() != "齿轮工坊" {
		t.Fatalf("手机版来了以它为准: %+v %q", res, name())
	}
	if res := mirror(t, s, acct, PlatformPC, pc); res.Renamed != 0 || name() != "齿轮工坊" {
		t.Fatalf("电脑版不再改名: %+v %q", res, name())
	}
	if res := mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}); res.Renamed != 0 {
		t.Fatalf("%+v", res)
	}
	at(s, 1_800_000_600)
	mirror(t, s, acct, PlatformPE) // 手机版下架（连续两次完整的列表里都没有）
	at(s, 1_800_001_200)
	mirror(t, s, acct, PlatformPE)
	if res := mirror(t, s, acct, PlatformPC, pc); res.Renamed != 1 || name() != "齿轮工坊 电脑版" {
		t.Fatalf("手机版不在了就跟着电脑版: %+v %q", res, name())
	}
}

func TestPERelateItemIDIsIgnored(t *testing.T) {
	// 手机版作品有时也带着关联字段（实测是空串）；就算有值也不用，手机版作品总按自己的 ID。
	s, conn := newStore(t)
	acct := addAccount(t, conn, "账号 1")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemLib, RelateItemID: itemGear, Name: "核心前置库"})
	if c := componentByItem(t, s, acct, itemLib); platformOf(t, c, PlatformPE).ItemID != itemLib {
		t.Fatalf("%+v", c)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM components WHERE item_id = ?`, itemGear); n != 0 {
		t.Fatal("不该按手机版作品的关联字段建组件")
	}
}

func TestEnsureListingMergesBothPlatformsInAnyOrder(t *testing.T) {
	// 一件作品同时有手机版 ID 和电脑版 ID（电脑版带着 RelateItemID）：两条要在同一个组件下，先后顺序不影响结果，
	// 重复调用不多建。
	for _, peFirst := range []bool{true, false} {
		s, conn := newStore(t)
		acct := addAccount(t, conn, "账号 1")
		pe := func() Ensured {
			return ensureItem(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
		}
		pc := func() Ensured {
			return ensureItem(t, s, acct, PlatformPC, RemoteItem{ItemID: itemGearPC, RelateItemID: itemGear, Name: "齿轮工坊"})
		}
		var onPE, onPC Ensured
		if peFirst {
			onPE, onPC = pe(), pc()
		} else {
			onPC, onPE = pc(), pe()
		}
		if onPE.ComponentID != onPC.ComponentID || onPE.ListingID == onPC.ListingID || !onPE.NewListing || !onPC.NewListing ||
			onPE.Mismatched || onPC.Mismatched {
			t.Fatalf("手机版先=%v: %+v / %+v", peFirst, onPE, onPC)
		}
		if again := pc(); again != (Ensured{ComponentID: onPC.ComponentID, ListingID: onPC.ListingID}) {
			t.Fatalf("重复调用: %+v", again)
		}
		if n := count(t, conn, `SELECT COUNT(*) FROM components`); n != 1 {
			t.Fatalf("组件数 = %d", n)
		}
		c := componentByItem(t, s, acct, itemGear)
		if platformOf(t, c, PlatformPE).ItemID != itemGear || platformOf(t, c, PlatformPC).ItemID != itemGearPC {
			t.Fatalf("%+v", c.Platforms)
		}
	}
}

func TestListingAccountAndItemAreConstrained(t *testing.T) {
	// 库层面的保证：listing 的账号必须就是它所属组件的账号；同账号同平台，一个作品 ID 只能有一行。
	s, conn := newStore(t)
	a1 := addAccount(t, conn, "账号 1")
	a2 := addAccount(t, conn, "账号 2")
	gear := ensure(t, s, a1, PlatformPE, itemGear, "齿轮工坊")
	lib := ensure(t, s, a1, PlatformPE, itemLib, "核心前置库")
	ensureItem(t, s, a1, PlatformPC, pcItem(itemGearPC, itemGear, "齿轮工坊"))
	insert := func(componentID, accountID int64, platform, itemID string) error {
		_, err := conn.Exec(`INSERT INTO listings (component_id, account_id, platform, item_id, first_seen_at, last_seen_at)
			VALUES (?, ?, ?, ?, 0, 0)`, componentID, accountID, platform, itemID)
		return err
	}
	// 核心前置库在电脑版上还没有行，下面两条被拒只能是因为账号或作品 ID。
	if err := insert(lib.ComponentID, a2, PlatformPC, itemPCOnly); err == nil || !strings.Contains(err.Error(), "FOREIGN KEY") {
		t.Fatalf("账号和组件的对不上应被外键拒绝: %v", err)
	}
	if err := insert(lib.ComponentID, a1, PlatformPC, itemGearPC); err == nil ||
		!strings.Contains(err.Error(), "listings.account_id, listings.platform, listings.item_id") {
		t.Fatalf("同账号同平台同一个作品 ID 不能有第二行: %v", err)
	}
	if err := insert(lib.ComponentID, a1, PlatformPC, itemPCOnly); err != nil {
		t.Fatalf("正常的一行应能写入: %v", err)
	}
	if err := insert(gear.ComponentID, a1, PlatformPE, itemKitchen); err == nil || !strings.Contains(err.Error(), "listings.component_id, listings.platform") {
		t.Fatalf("一个组件一个平台只能有一行: %v", err)
	}
}

func TestUpdateComponent(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")
	m, _ := s.CreateMember(ctx, "成员甲", nil)
	id := ensure(t, s, acct, PlatformPE, itemGear, "齿轮工坊").ComponentID

	got, err := s.UpdateComponent(ctx, id, ComponentPatch{SetOwner: true, Owner: &m.ID, Notes: strPtr(" 主力组件 ")})
	if err != nil {
		t.Fatal(err)
	}
	if got.Notes != "主力组件" || *got.OwnerMemberID != m.ID || got.SyncIntervalMinutes != nil ||
		got.Name != "齿轮工坊" || got.ItemID != itemGear || got.AccountID != acct || len(got.Platforms) != 1 {
		t.Fatalf("%+v", got)
	}

	for _, tc := range []struct {
		name  string
		patch ComponentPatch
		code  string
	}{
		{"负责人不存在", ComponentPatch{SetOwner: true, Owner: ptr(404)}, "bad_member"},
		{"间隔太短", ComponentPatch{SetInterval: true, Interval: ptr(MinSyncIntervalMinutes - 1)}, "bad_interval"},
		{"间隔太长", ComponentPatch{SetInterval: true, Interval: ptr(MaxSyncIntervalMinutes + 1)}, "bad_interval"},
		{"备注太长", ComponentPatch{Notes: strPtr(strings.Repeat("长", 501))}, "bad_notes"},
	} {
		if _, err := s.UpdateComponent(ctx, id, tc.patch); err == nil {
			t.Errorf("%s: 应被拒绝", tc.name)
		} else {
			wantCode(t, err, tc.code)
		}
	}
	if _, err := s.UpdateComponent(ctx, 404, ComponentPatch{Notes: strPtr("x")}); !apperr.IsNotFound(err) {
		t.Fatalf("不存在的组件: %v", err)
	}

	// 单独设置拉取间隔，再改回跟随全局；没带的字段不动。
	got, err = s.UpdateComponent(ctx, id, ComponentPatch{SetInterval: true, Interval: ptr(10)})
	if err != nil || *got.SyncIntervalMinutes != 10 || *got.OwnerMemberID != m.ID {
		t.Fatalf("%+v, %v", got, err)
	}
	got, err = s.UpdateComponent(ctx, id, ComponentPatch{SetInterval: true, Interval: nil, SetOwner: true, Owner: nil})
	if err != nil || got.SyncIntervalMinutes != nil || got.OwnerMemberID != nil {
		t.Fatalf("%+v, %v", got, err)
	}
	reloaded, err := s.GetComponent(ctx, id)
	if err != nil || reloaded.Notes != "主力组件" || reloaded.Name != "齿轮工坊" || reloaded.SyncIntervalMinutes != nil {
		t.Fatalf("%+v, %v", reloaded, err)
	}
	if _, err := s.GetComponent(ctx, 404); !apperr.IsNotFound(err) {
		t.Fatalf("不存在的组件: %v", err)
	}
}

func TestSetSkipSyncPerPlatform(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}, RemoteItem{ItemID: itemLib, Name: "核心前置库"})
	mirror(t, s, acct, PlatformPC, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	gear := componentByItem(t, s, acct, itemGear)

	if err := s.SetSkipSync(ctx, gear.ID, PlatformPC, true); err != nil {
		t.Fatal(err)
	}
	gear = componentByItem(t, s, acct, itemGear)
	if !platformOf(t, gear, PlatformPC).SkipSync || platformOf(t, gear, PlatformPE).SkipSync {
		t.Fatalf("只有电脑版跳过: %+v", gear.Platforms)
	}
	// 镜像不改这个设置。
	mirror(t, s, acct, PlatformPC, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	if !platformOf(t, componentByItem(t, s, acct, itemGear), PlatformPC).SkipSync {
		t.Fatal("镜像后跳过拉取的设置丢了")
	}
	if err := s.SetSkipSync(ctx, gear.ID, PlatformPC, false); err != nil {
		t.Fatal(err)
	}
	if platformOf(t, componentByItem(t, s, acct, itemGear), PlatformPC).SkipSync {
		t.Fatal("没有改回来")
	}

	// 只在手机版上架的组件，没有电脑版可设。
	lib := componentByItem(t, s, acct, itemLib)
	err := s.SetSkipSync(ctx, lib.ID, PlatformPC, true)
	if e, ok := apperr.As(err); !ok || !apperr.IsNotFound(err) || e.Message != "组件没有在这个平台上架" {
		t.Fatalf("没上架的平台: %v", err)
	}
	if err := s.SetSkipSync(ctx, 404, PlatformPE, true); !apperr.IsNotFound(err) || err.Error() != "组件不存在" {
		t.Fatalf("不存在的组件: %v", err)
	}
	wantCode(t, s.SetSkipSync(ctx, gear.ID, "ios", true), "bad_platform")
}

func TestListListingsAndGetListing(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	a1 := addAccount(t, conn, "账号 1")
	a2 := addAccount(t, conn, "账号 2")
	mirror(t, s, a1, PlatformPC, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	mirror(t, s, a1, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}, RemoteItem{ItemID: itemLib, Name: "核心前置库"})
	mirror(t, s, a2, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"})
	gear := componentByItem(t, s, a1, itemGear)

	all, err := s.ListListings(ctx, ListingFilter{})
	if err != nil || len(all) != 4 {
		t.Fatalf("len = %d, %v", len(all), err)
	}
	byAccount, _ := s.ListListings(ctx, ListingFilter{AccountID: a1})
	if len(byAccount) != 3 || byAccount[0].ComponentID != gear.ID || byAccount[0].Platform != PlatformPE || byAccount[1].Platform != PlatformPC {
		t.Fatalf("按账号（同一组件手机版在前）: %+v", byAccount)
	}
	if pcs, _ := s.ListListings(ctx, ListingFilter{Platform: PlatformPC}); len(pcs) != 1 || pcs[0].ComponentID != gear.ID {
		t.Fatalf("按平台: %+v", pcs)
	}
	byComponent, _ := s.ListListings(ctx, ListingFilter{ComponentID: gear.ID, Platform: PlatformPC})
	if len(byComponent) != 1 {
		t.Fatalf("按组件和平台: %+v", byComponent)
	}
	l, err := s.GetListing(ctx, byComponent[0].ID)
	if err != nil || l.ComponentID != gear.ID || l.Platform != PlatformPC {
		t.Fatalf("%+v, %v", l, err)
	}
	if _, err := s.GetListing(ctx, 404); !apperr.IsNotFound(err) || strings.Contains(err.Error(), "上架项") {
		t.Fatalf("不存在的 listing: %v", err)
	}
}

func TestSharesValidation(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	a, _ := s.CreateMember(ctx, "甲", nil)
	b, _ := s.CreateMember(ctx, "乙", nil)
	c := ensure(t, s, addAccount(t, conn, "账号 1"), PlatformPE, itemGear, "齿轮工坊").ComponentID
	day := bjtime.MustParse("2026-03-01")

	cases := []struct {
		name    string
		entries []ShareInput
	}{
		{"空", nil},
		{"合计不足", []ShareInput{{a.ID, 4000}, {b.ID, 5000}}},
		{"合计超出", []ShareInput{{a.ID, 6000}, {b.ID, 5000}}},
		{"成员重复", []ShareInput{{a.ID, 5000}, {a.ID, 5000}}},
		{"比例为 0", []ShareInput{{a.ID, 10000}, {b.ID, 0}}},
		{"成员不存在", []ShareInput{{a.ID, 5000}, {404, 5000}}},
	}
	for _, tc := range cases {
		if _, err := s.SetShares(ctx, c, day, tc.entries, "", nil); err == nil {
			t.Errorf("%s: 应被拒绝", tc.name)
		} else {
			wantCode(t, err, "bad_ratios")
		}
	}
	if _, err := s.SetShares(ctx, 404, day, []ShareInput{{a.ID, 10000}}, "", nil); !apperr.IsNotFound(err) {
		t.Fatalf("组件不存在: %v", err)
	}
	if _, err := s.SetShares(ctx, c, "2026-3-1", []ShareInput{{a.ID, 10000}}, "", nil); err == nil {
		t.Fatal("日期格式不对应被拒绝")
	}
	// 被拒绝的调用不应留下任何数据。
	if history, _ := s.ShareHistory(ctx, c); len(history) != 0 {
		t.Fatalf("history = %v", history)
	}
}

func TestSharesEffectiveDating(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	a, _ := s.CreateMember(ctx, "甲", nil)
	b, _ := s.CreateMember(ctx, "乙", nil)
	acct := addAccount(t, conn, "账号 1")
	c := ensure(t, s, acct, PlatformPE, itemGear, "齿轮工坊").ComponentID
	other := ensure(t, s, acct, PlatformPE, itemKitchen, "田园厨房").ComponentID

	if _, err := s.SetShares(ctx, c, "2026-03-01", []ShareInput{{a.ID, 10000}}, "起步", ptr(0)); err == nil {
		t.Fatal("created_by 指向不存在的账号应被外键拒绝")
	}
	if _, err := s.SetShares(ctx, c, "2026-03-01", []ShareInput{{a.ID, 10000}}, "起步", nil); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetShares(ctx, c, "2026-06-01", []ShareInput{{a.ID, 6000}, {b.ID, 4000}}, "", nil); err != nil {
		t.Fatal(err)
	}

	check := func(day string, want map[int64]int) {
		t.Helper()
		set, err := s.SharesOn(ctx, s.DB, c, bjtime.MustParse(day))
		if err != nil {
			t.Fatal(err)
		}
		if want == nil {
			if set != nil {
				t.Fatalf("%s: 应该还没有比例, got %+v", day, set)
			}
			return
		}
		if set == nil || len(set.Entries) != len(want) {
			t.Fatalf("%s: %+v", day, set)
		}
		for _, e := range set.Entries {
			if want[e.MemberID] != e.RatioBps {
				t.Fatalf("%s: 成员 %d 比例 %d, want %d", day, e.MemberID, e.RatioBps, want[e.MemberID])
			}
		}
	}
	check("2026-02-28", nil)
	check("2026-03-01", map[int64]int{a.ID: 10000})
	check("2026-05-31", map[int64]int{a.ID: 10000})
	check("2026-06-01", map[int64]int{a.ID: 6000, b.ID: 4000})
	check("2027-01-01", map[int64]int{a.ID: 6000, b.ID: 4000})

	// 同一生效日再设一次是替换，不是新增。
	if _, err := s.SetShares(ctx, c, "2026-06-01", []ShareInput{{a.ID, 5000}, {b.ID, 5000}}, "", nil); err != nil {
		t.Fatal(err)
	}
	history, err := s.ShareHistory(ctx, c)
	if err != nil || len(history) != 2 {
		t.Fatalf("history len = %d, %v", len(history), err)
	}
	if history[0].EffectiveFrom != "2026-06-01" || history[1].EffectiveFrom != "2026-03-01" || history[1].Note != "起步" {
		t.Fatalf("history 顺序或内容不对: %+v", history)
	}
	if history[0].Entries[0].MemberName != "甲" || history[0].Entries[0].RatioBps != 5000 {
		t.Fatalf("%+v", history[0].Entries)
	}

	// 一次取全部组件：没设过比例的组件不出现。
	all, err := s.AllSharesOn(ctx, s.DB, "2026-04-15")
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != 1 || all[c] == nil || all[other] != nil || all[c].EffectiveFrom != "2026-03-01" {
		t.Fatalf("AllSharesOn = %+v", all)
	}

	// 删掉 6 月那组之后，6 月以后回落到 3 月的比例。
	if err := s.DeleteShareSet(ctx, c, history[0].ID); err != nil {
		t.Fatal(err)
	}
	check("2026-07-01", map[int64]int{a.ID: 10000})
	if err := s.DeleteShareSet(ctx, other, history[1].ID); !apperr.IsNotFound(err) {
		t.Fatalf("组件对不上时应找不到: %v", err)
	}
}

func TestVisibleComponentIDs(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	a, _ := s.CreateMember(ctx, "甲", nil)
	b, _ := s.CreateMember(ctx, "乙", nil)
	acct := addAccount(t, conn, "账号 1")
	newComponent := func(itemID, name string) int64 {
		t.Helper()
		return ensure(t, s, acct, PlatformPE, itemID, name).ComponentID
	}
	shared := newComponent("4620000000000000001", "有分成")
	owned := newComponent("4620000000000000002", "负责的")
	granted := newComponent("4620000000000000003", "授权的")
	past := newComponent("4620000000000000004", "以前有分成")
	hidden := newComponent("4620000000000000005", "无关")
	if _, err := s.UpdateComponent(ctx, owned, ComponentPatch{SetOwner: true, Owner: &a.ID}); err != nil {
		t.Fatal(err)
	}

	mustSet := func(componentID int64, day string, entries ...ShareInput) {
		t.Helper()
		if _, err := s.SetShares(ctx, componentID, bjtime.MustParse(day), entries, "", nil); err != nil {
			t.Fatal(err)
		}
	}
	mustSet(shared, "2026-01-01", ShareInput{a.ID, 5000}, ShareInput{b.ID, 5000})
	mustSet(past, "2026-01-01", ShareInput{a.ID, 10000})
	mustSet(past, "2026-06-01", ShareInput{b.ID, 10000}) // 甲从 6 月起不再有份
	mustSet(hidden, "2026-01-01", ShareInput{b.ID, 10000})

	res, err := conn.Exec(`INSERT INTO users (username, display_name, password_hash, created_at, updated_at) VALUES ('u', 'U', 'x', 0, 0)`)
	if err != nil {
		t.Fatal(err)
	}
	userID, _ := res.LastInsertId()
	if _, err := conn.Exec(`INSERT INTO user_components (user_id, component_id) VALUES (?, ?)`, userID, granted); err != nil {
		t.Fatal(err)
	}

	got, err := s.VisibleComponentIDs(ctx, userID, &a.ID, "2026-12-07")
	if err != nil {
		t.Fatal(err)
	}
	want := map[int64]bool{shared: true, owned: true, granted: true}
	if len(got) != len(want) {
		t.Fatalf("got %v, want %v", got, want)
	}
	for id := range want {
		if !got[id] {
			t.Fatalf("缺少组件 %d: %v", id, got)
		}
	}

	// 没绑定成员的账号只能看到授权的组件。
	got, err = s.VisibleComponentIDs(ctx, userID, nil, "2026-12-07")
	if err != nil || len(got) != 1 || !got[granted] {
		t.Fatalf("未绑定成员: %v, %v", got, err)
	}
}

// MirrorPartial：列表不完整时，拿到的照常新增和更新，但一件都不标消失（没拿到不等于下架了）；消失过的重新出现照常清掉。
func TestMirrorPartialNeverMarksMissing(t *testing.T) {
	s, conn := newStore(t)
	ctx := context.Background()
	acct := addAccount(t, conn, "账号 1")
	mirror(t, s, acct, PlatformPE, RemoteItem{ItemID: itemGear, Name: "齿轮工坊"}, RemoteItem{ItemID: itemLib, Name: "核心前置库"})
	res, err := s.MirrorPartial(ctx, acct, PlatformPE, []RemoteItem{{ItemID: itemGear, Name: "齿轮工坊 2"}, {ItemID: itemGhost, Name: "新作品"}})
	if err != nil || res != (MirrorResult{NewComponents: 1, Added: 1, Updated: 1, Renamed: 1}) {
		t.Fatalf("%+v, %v", res, err)
	}
	if n := count(t, conn, `SELECT COUNT(*) FROM listings WHERE missing_since IS NOT NULL`); n != 0 {
		t.Fatalf("不完整的列表不该标消失：%d", n)
	}
	if res, err := s.MirrorPartial(ctx, acct, PlatformPE, nil); err != nil || res.Missing != 0 {
		t.Fatalf("空的也不标：%+v, %v", res, err)
	}
}
