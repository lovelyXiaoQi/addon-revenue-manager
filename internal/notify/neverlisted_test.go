package notify

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
)

// 这个文件测通知怎么对待从未上架的作品（catalog.NeverListed）：发现时不发、第一次上架时发；不报拉取失败。

// quickEnv 是不等合并、不等间隔、没有每日汇总的通知环境：每对照一次，能发的马上发。
func quickEnv(t *testing.T) *env {
	t.Helper()
	e := newEnv(t)
	e.noDigest()
	e.svc.Gather, e.svc.Cooldown = -1, -1
	return e
}

// 新发现的作品还没上过架：不发"发现新作品"；之后的状态变化、审核结果照常发；第一次上架时发"发现新作品"（整个组件是新的），
// 那一次的"作品状态变了"不另发；以后下架、重新上架只是状态变化，不再算新作品。
// （修之前一发现就发"发现新作品"，第一次上架只是一条"作品状态变了"。）
func TestNewItemNotifiedAtFirstListing(t *testing.T) {
	e := quickEnv(t)
	acct := e.addAccount("账号 1")
	e.addComponent(acct, "4600000000000002001", "齿轮工坊", "online", catalog.PlatformPE)
	e.eval()
	e.wantKinds("")

	const item = "4600000000000002002"
	mirror := func(status, onlineTime string) {
		t.Helper()
		e.addItem(acct, catalog.PlatformPE, catalog.RemoteItem{ItemID: item, Name: "新作品", Status: status, PriceType: "diamond",
			OnlineTime: onlineTime})
		e.evalAfter(time.Minute)
	}
	mirror("init", "")
	e.wantKinds("")
	mirror("reviewing", "")
	mirror("accept", "")
	e.wantKinds("listing_status×1 review_approved×1")

	mirror("online", "2027-01-15 18:00:00")
	e.wantKinds("listing_status×1 review_approved×1 listing_new×1")
	n := e.last()
	if it := n.Items[0]; !it.NewComponent || it.Status != "online" || it.Free || it.ItemID != item {
		t.Fatalf("内容：%+v", it)
	}
	wantContains(t, rendered(n), "发现新作品\n账号 1：新组件「新作品」，手机版（作品 ID …"+item[len(item)-4:]+"），状态：已上架\n")

	mirror("offline", "2027-01-15 18:00:00")
	mirror("online", "2027-01-15 18:00:00")
	e.wantKinds("listing_status×1 review_approved×1 listing_new×1 listing_status×1 listing_status×1")
	wantContains(t, rendered(e.last()), "新作品（手机版，账号 1）：重新上架（已下架 → 已上架）")
}

// 通知开始工作之前就有、一直没上过架的作品（负责人库里那 7 个）：第一次对照只记下；第一次上架时发"发现新作品"。
// 平台的另一边早就上过架的，说的是"新上架了"这个平台，不是新组件。
func TestExistingNeverListedNotifiedAtFirstListing(t *testing.T) {
	e := quickEnv(t)
	acct := e.addAccount("账号 1")
	pending := e.addItem(acct, catalog.PlatformPE, catalog.RemoteItem{ItemID: "4600000000000002101", Name: "审核中的", Status: "reviewing"})
	e.addComponent(acct, "4600000000000002102", "齿轮工坊", "online", catalog.PlatformPE)
	e.addItem(acct, catalog.PlatformPC, catalog.RemoteItem{ItemID: "4620000000000002102", Name: "齿轮工坊", Status: "self_test",
		RelateItemID: "4600000000000002102"})
	e.eval()
	e.evalAfter(time.Hour)
	e.wantKinds("")

	e.addItem(acct, catalog.PlatformPE, catalog.RemoteItem{ItemID: "4600000000000002101", Name: "审核中的", Status: "online",
		OnlineTime: "1800000000", PriceType: "free"})
	e.addItem(acct, catalog.PlatformPC, catalog.RemoteItem{ItemID: "4620000000000002102", Name: "齿轮工坊", Status: "online",
		OnlineTime: "2027-01-15 17:00:00", RelateItemID: "4600000000000002102"})
	e.evalAfter(time.Minute)
	e.wantKinds("listing_new×2")
	text := rendered(e.last())
	wantContains(t, text, "发现新作品（共 2 件）",
		"账号 1：新组件「审核中的」，手机版（作品 ID …2101），状态：已上架，免费\n",
		"账号 1：「齿轮工坊」新上架了电脑版（作品 ID …2102），状态：已上架\n")
	if strings.Contains(text, "分成比例") {
		t.Fatalf("不附操作指引：\n%s", text)
	}
	if e.last().Items[0].ComponentID != pending || !e.last().Items[0].Free {
		t.Fatalf("%+v", e.last().Items)
	}
	// 记过的底不会再发一次。
	e.evalAfter(time.Hour)
	e.wantKinds("listing_new×2")
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE kind = ?`, kindUnlisted); n != 0 {
		t.Fatalf("上架以后底里不再记着它：%d", n)
	}
}

// 新发现、已经上过架的免费作品：照常发"发现新作品"，标出免费，不附"去设分成比例"。（修之前每条都附着那句话。）
func TestNewFreeItemIsMarkedFree(t *testing.T) {
	e := quickEnv(t)
	acct := e.addAccount("账号 1")
	e.eval()
	e.addItem(acct, catalog.PlatformPE, catalog.RemoteItem{ItemID: "4600000000000002201", Name: "免费地图", Status: "online",
		OnlineTime: "2027-01-15 12:00:00", PriceType: "free"})
	e.evalAfter(time.Minute)
	e.wantKinds("listing_new×1")
	m := Render(e.last(), "")
	if !strings.Contains(m.Lines[0], "状态：已上架，免费") || m.Action != "" {
		t.Fatalf("%+v", m)
	}
}

// 从未上架的不报"拉取连续失败"；以前（上线这次修改之前）已经报过的，之后不发"恢复正常"——它不是拉好了，是不拉了。
// （修之前：失败照报；拉取状态被清掉以后发一条"流水拉取恢复正常"。）
func TestNeverListedIsNotASyncFailure(t *testing.T) {
	e := quickEnv(t)
	acct := e.addAccount("账号 1")
	never := e.addItem(acct, catalog.PlatformPE, catalog.RemoteItem{ItemID: "4600000000000002301", Name: "待提交", Status: "init"})
	reported := e.addItem(acct, catalog.PlatformPE, catalog.RemoteItem{ItemID: "4600000000000002302", Name: "审核中", Status: "reviewing"})
	e.failures(e.listingID(never, catalog.PlatformPE), 5, "网易：作品未上架")
	e.eval()
	e.evalAfter(time.Hour)
	e.wantKinds("")

	// 上线这次修改之前发过的"拉取连续失败"，调度器之后把它的失败清掉了。
	id := e.listingID(reported, catalog.PlatformPE)
	key := fmt.Sprintf("%s:%d", KindSyncFailed, id)
	now := e.clock.Now().Unix()
	e.exec(`INSERT INTO notify_conditions (key, kind, payload, first_seen_at, last_seen_at, ready_at, notified_at) VALUES (?, ?, '{}', ?, ?, ?, ?)`,
		key, KindSyncFailed, now, now, now, now)
	e.failures(id, 0, "")
	e.evalAfter(time.Minute)
	e.evalAfter(time.Hour)
	e.wantKinds("")
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE key = ?`, key); n != 0 {
		t.Fatalf("不发恢复，悄悄删掉：%d", n)
	}
}

// 看上去从未上架、库里却有过订单的作品照常在拉，它的连续失败照样通知。（修之前不通知。）
func TestSoldNeverListedSyncFailureIsNotified(t *testing.T) {
	e := quickEnv(t)
	acct := e.addAccount("账号 1")
	c := e.addItem(acct, catalog.PlatformPE, catalog.RemoteItem{ItemID: "4600000000000002401", Name: "下架了", Status: "offline"})
	l := e.listingID(c, catalog.PlatformPE)
	d := bjtime.Day("2027-01-10")
	if err := e.fl.SaveRange(e.ctx, l, d, d, map[bjtime.Day]flow.Totals{d: {OrderCount: 1, GrossDiamonds: 100, NetDiamonds: 100}}); err != nil {
		t.Fatal(err)
	}
	e.failures(l, 3, "超时")
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("sync_failed×1")
}

// 上过架、下架时网易清空了上架时间、后来又上架：只是状态变化，不再发第二次"发现新作品"（平台记着它曾经上架过）。
// （修之前清空时间那一下被当成"从未上架"，重新上架时又发了一次"发现新作品"。）
func TestRelistingAfterClearedTimeIsNotNew(t *testing.T) {
	e := quickEnv(t)
	acct := e.addAccount("账号 1")
	e.eval()
	for _, p := range []struct{ status, at string }{{"online", "2026-01-01"}, {"offline", ""}, {"online", "2026-11-01"}} {
		e.addItem(acct, catalog.PlatformPE, catalog.RemoteItem{ItemID: "4600000000000002501", Name: "甲", Status: p.status, OnlineTime: p.at})
		e.evalAfter(time.Minute)
	}
	e.wantKinds("listing_new×1 listing_status×1 listing_status×1")
}
