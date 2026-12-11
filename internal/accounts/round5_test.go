package accounts

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/flow"
)

// 网易身份不符之后暂停取数、有历史的账号换凭据前先记下身份；同号
// 订单内容矛盾、拆窗丢了整段见过的订单都算不完整。

func ordersReply(n int, rows ...string) apiReply {
	return apiReply{body: fmt.Sprintf(`{"status":"ok","data":{"count":%d,"orders":[%s]}}`, n, strings.Join(rows, ","))}
}

func orderRow(id string, day bjtime.Day, refund string) string {
	return fmt.Sprintf(`{"app_orderid":"%s","point_type":"付费钻石","point":100,"refund_status":"%s","ship_time":"%s 12:00:00"}`,
		id, refund, day)
}

// 同一个订单号两条、一条正常一条已退款：不论先后都算不完整（修之前按后出现的那条算，净钻随行序在 0 和 100 之间变）；
// 内容一样的重复照旧当一条。
func TestContradictoryDuplicateOrdersAreIncomplete(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-11-01")
	one, ref := orderRow("A", d, ""), orderRow("A", d, "已退款")
	other := fmt.Sprintf(`{"app_orderid":"A","point_type":"付费钻石","point":101,"refund_status":"","ship_time":"%s 12:00:00"}`, d)
	moved := orderRow("A", d.AddDays(1), "")
	for _, rows := range [][]string{{one, ref}, {ref, one}, {one, other}, {one, moved}} {
		h.f.scriptAPI(path, ordersReply(1, rows...))
		got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d.AddDays(1))
		if codeOf(t, err) != "netease_orders_incomplete" || got != nil || !strings.Contains(err.Error(), "同一订单号、同一付费类型、内容不一致") {
			t.Errorf("%v：%v %v", rows, got, err)
		}
	}
	// 内容一样的重复当一条；网易的 count 按行算（两行就是 2）。
	h.f.scriptAPI(path, ordersReply(2, one, one))
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d)
	if err != nil || got[d].OrderCount != 1 || got[d].NetDiamonds != 100 {
		t.Fatalf("内容一样的重复：%v %v", got, err)
	}
}

// 整段（已经过去）说 2 单、只给了 A，拆开以后两段各给 1 单，却是 B、C：数目对得上，A 不见了，算不完整。（修之前按数目
// 核对通过，A 被丢掉。）
func TestSplitMustKeepOrdersSeenInTheWholeWindow(t *testing.T) {
	h := newHarness(t)
	id := h.withCookie("A", "c1")
	path := "/items/categories/pe/" + testItemID + "/incomes/"
	d := bjtime.Day("2026-11-01")
	h.f.scriptAPI(path, ordersReply(2, orderRow("A", d, "")), ordersReply(1, orderRow("B", d, "已退款")),
		ordersReply(1, orderRow("C", d.AddDays(1), "已退款")))
	got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d.AddDays(1))
	if codeOf(t, err) != "netease_orders_incomplete" || got != nil || !strings.Contains(err.Error(), "少了拆开之前给过的") {
		t.Fatalf("%v %v", got, err)
	}
	h.f.scriptAPI(path, ordersReply(2, orderRow("A", d, "")), ordersReply(1, orderRow("A", d, "")),
		ordersReply(1, orderRow("C", d.AddDays(1), "")))
	if got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, d, d.AddDays(1)); err != nil || got[d].NetDiamonds != 100 {
		t.Fatalf("见过的都在：%v %v", got, err)
	}
}

// 检查发现会话是另一个网易身份之后：刷新作品列表、拉流水一律拒绝（netease_identity_mismatch，不调网易），账号的状态不会
// 因为取数成功又回到正常；检查用记下的身份核对成功之后恢复。（修之前检查发现 U2 之后，手动刷新照样读到 U2 的作品，账号
// 回到 ok。）
func TestIdentityMismatchStopsFetching(t *testing.T) {
	h := newHarness(t)
	h.f.set(func(f *fakeNetEase) { f.userID = "U1" })
	id := h.withCookie("A", "c1")
	h.f.set(func(f *fakeNetEase) {
		f.userID = "U2"
		f.items["pe"] = []fakeItem{{ItemID: testItemID, Name: "U2 的作品", Status: "online"}}
	})
	a, err := h.m.Check(h.ctx, id)
	if err != nil || a.SessionState != StateError || !a.IdentityBlocked || a.LastErrorCode != "netease_identity_mismatch" {
		t.Fatalf("%+v %v", a, err)
	}
	h.settle()
	if list, err := h.m.ListItems(h.ctx, id, "pe"); codeOf(t, err) != "netease_identity_mismatch" ||
		!errors.Is(err, flow.ErrAccountUnavailable) || len(list.Items) != 0 {
		t.Fatalf("刷新作品列表：%+v %v", list, err)
	}
	if got, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-01", "2026-11-01"); codeOf(t, err) != "netease_identity_mismatch" || got != nil {
		t.Fatalf("拉流水：%v %v", got, err)
	}
	if n := len(h.f.allCalls()); n != 0 {
		t.Fatalf("不调网易：%v", h.f.names())
	}
	if s := h.stored(id); s.state != StateError {
		t.Fatalf("状态不变：%+v", s)
	}
	if err := h.m.KeepAlive(h.ctx); err != nil {
		t.Fatal(err)
	}
	if a, _ := h.m.Get(h.ctx, id); !a.IdentityBlocked {
		t.Fatal("保活照样核对，还是另一个身份")
	}
	h.f.set(func(f *fakeNetEase) { f.userID = "U1" })
	if a, err := h.m.Check(h.ctx, id); err != nil || a.SessionState != StateOK || a.IdentityBlocked {
		t.Fatalf("核对成功：%+v %v", a, err)
	}
	if list, err := h.m.ListItems(h.ctx, id, "pe"); err != nil || len(list.Items) != 1 {
		t.Fatalf("恢复取数：%+v %v", list, err)
	}
}

// withHistory 让账号 id 像 0003 之前建的、升级上来的：网易身份没记，已经有作品和流水。
func (h *harness) withHistory(id int64) {
	h.t.Helper()
	if _, err := h.conn.Exec(`UPDATE netease_accounts SET netease_user_id = NULL WHERE id = ?;
		INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (778, ?, '1', '原作品', 1, 1);
		INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at)
		VALUES (778, 778, ?, 'pe', '1', 'online', 1, 1);
		INSERT INTO flow_daily (listing_id, day, order_count, gross_diamonds, net_diamonds, fetched_at)
		VALUES (778, '2026-11-01', 1, 300, 300, 1900000000)`, id, id, id); err != nil {
		h.t.Fatal(err)
	}
}

// 有作品、网易身份还没记的账号换凭据：先用原来的会话把身份记下，新凭据要和它一样。（修之前第一次导入的 Cookie 是谁的，
// 历史就算谁的：原账号 A 的 300 钻和 B 同账。）
func TestOldSessionPinsIdentityBeforeSwap(t *testing.T) {
	h := newHarness(t)
	h.f.set(func(f *fakeNetEase) { f.userIDs = map[string]string{"old": "A", "new-b": "B", "new-a": "A"} })
	id := h.withCookie("原账号", "old")
	h.withHistory(id)
	before := h.stored(id).cookiesEnc.String
	h.f.accept("new-b")
	if _, err := h.m.ImportCookie(h.ctx, id, "NTES_SESS=new-b"); codeOf(t, err) != "netease_identity_mismatch" {
		t.Fatalf("另一个身份：%v", err)
	}
	if h.identity(id) != "A" || h.stored(id).cookiesEnc.String != before {
		t.Fatalf("记下原来的身份、新凭据不存：%q", h.identity(id))
	}
	h.f.accept("new-a")
	if a, err := h.m.ImportCookie(h.ctx, id, "NTES_SESS=new-a"); err != nil || a.SessionState != StateOK || h.identity(id) != "A" {
		t.Fatalf("同一个身份：%+v %v", a, err)
	}
}

// 原来的会话已经失效、记不了身份：新凭据默认拒绝（netease_identity_unverified），登录也不去找网易；管理员确认是同一个
// 网易账号（SameAccount）才接受，记下新凭据的身份。没有作品的账号不受影响。
func TestUnverifiableOldSessionNeedsConfirmation(t *testing.T) {
	h := newHarness(t)
	h.f.set(func(f *fakeNetEase) { f.userIDs = map[string]string{"old": "A", "new": "B"} })
	id := h.withCookie("原账号", "old")
	h.withHistory(id)
	h.f.revokeAll()
	h.f.accept("new")
	before := h.stored(id).cookiesEnc.String
	_, err := h.m.ImportCookie(h.ctx, id, "NTES_SESS=new")
	if codeOf(t, err) != "netease_identity_unverified" || statusOf(t, err) != 409 {
		t.Fatalf("%v", err)
	}
	if h.identity(id) != "" || h.stored(id).cookiesEnc.String != before {
		t.Fatal("什么都不改")
	}
	h.settle()
	if _, err := h.m.Login(h.ctx, id, testEmail, testPassword, true, 1); codeOf(t, err) != "netease_identity_unverified" {
		t.Fatalf("登录：%v", err)
	}
	if n := h.f.count("ini"); n != 0 {
		t.Fatalf("没去登录：%v", h.f.names())
	}
	a, err := h.m.ImportCookieWith(h.ctx, id, "NTES_SESS=new", SwapOptions{SameAccount: true})
	if err != nil || a.SessionState != StateOK || h.identity(id) != "B" {
		t.Fatalf("确认之后：%+v %v %q", a, err, h.identity(id))
	}

	fresh := h.create("新账号")
	if _, err := h.m.ImportCookie(h.ctx, fresh, "NTES_SESS=new"); err != nil || h.identity(fresh) != "B" {
		t.Fatalf("没有作品的照常：%v", err)
	}
}

// 自动重新登录得到的是另一个网易身份：新会话不存，这个账号暂停取数（过了冷却期也不再去登录）；用记下的身份重新登录
// 成功之后恢复。
func TestReloginToAnotherIdentityStopsFetching(t *testing.T) {
	h := newHarness(t)
	h.f.set(func(f *fakeNetEase) { f.userID = "U1" })
	id := h.withLogin("A")
	h.f.revokeAll()
	h.f.set(func(f *fakeNetEase) { f.userID = "U2" })
	if _, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-01", "2026-11-01"); !errors.Is(err, flow.ErrAccountUnavailable) {
		t.Fatalf("自动重新登录：%v", err)
	}
	if a, _ := h.m.Get(h.ctx, id); !a.IdentityBlocked || a.LastErrorCode != "netease_identity_mismatch" {
		t.Fatalf("%+v", a)
	}
	h.settle()
	h.clock.Advance(7 * time.Hour)
	if _, err := h.m.DailyTotals(h.ctx, id, "pe", testItemID, "2026-11-01", "2026-11-01"); codeOf(t, err) != "netease_identity_mismatch" {
		t.Fatalf("暂停取数：%v", err)
	}
	if n := len(h.f.allCalls()); n != 0 {
		t.Fatalf("不再去登录：%v", h.f.names())
	}
	h.f.set(func(f *fakeNetEase) { f.userID = "U1" })
	if c, err := h.m.Relogin(h.ctx, id, 1); err != nil || c != nil {
		t.Fatalf("%+v %v", c, err)
	}
	if a, _ := h.m.Get(h.ctx, id); a.IdentityBlocked || a.SessionState != StateOK {
		t.Fatalf("%+v", a)
	}
	if _, err := h.m.ListItems(h.ctx, id, "pe"); err != nil {
		t.Fatal(err)
	}
}
