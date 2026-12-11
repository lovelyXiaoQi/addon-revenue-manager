package notify

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"arris/internal/accounts"
	"arris/internal/bjtime"
	"arris/internal/catalog"
	"arris/internal/flow"
)

func wantContains(t *testing.T, text string, wants ...string) {
	t.Helper()
	for _, w := range wants {
		if !strings.Contains(text, w) {
			t.Fatalf("没有 %q：\n%s", w, text)
		}
	}
}

// 网易账号登录失效（没存密码）：持续 3 分钟才发；一直失效不再发；恢复了发一条恢复；之后再失效是新的一次。
func TestAccountExpiredNotifiesOnceThenRecovers(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	a := e.addAccount("账号 1")
	e.addAccount("账号 2")
	e.eval()
	e.wantKinds("")

	e.setAccount(a, "session_state = 'expired', last_error = '网易登录已失效', last_error_at = ?", e.clock.Now().Unix())
	e.eval()
	e.evalAfter(2 * time.Minute)
	e.wantKinds("") // 才 2 分钟：自动重新登录还可能在进行
	e.evalAfter(2 * time.Minute)
	e.wantKinds("account_expired×1")
	n := e.last()
	if it := n.Items[0]; it.AccountID != a || it.AccountLabel != "账号 1" || it.HasPassword || it.Reason != "网易登录已失效" {
		t.Fatalf("内容：%+v", it)
	}
	if got := rendered(n); !strings.HasPrefix(got, "网易账号登录已失效\n账号 1：网易登录已失效（01-15 16:00）\n\nhttps://arris.example.com/system/accounts\n") {
		t.Fatalf("只写事实，不教人怎么登录：\n%s", got)
	}

	for range 6 { // 一直失效：一个小时里一条都不再发
		e.evalAfter(10 * time.Minute)
	}
	e.wantKinds("account_expired×1")

	e.setAccount(a, "session_state = 'ok', last_error = NULL, last_error_at = NULL")
	e.eval()
	e.wantKinds("account_expired×1") // 恢复也等 1 分钟合并
	e.evalAfter(time.Minute)
	e.wantKinds("account_expired×1 account_recovered×1")
	wantContains(t, rendered(e.last()), "网易账号恢复正常\n账号 1：登录正常\n")
	e.evalAfter(time.Hour)
	e.wantKinds("account_expired×1 account_recovered×1")

	// 好了之后又失效：新的一次，照常发。
	e.setAccount(a, "session_state = 'expired', last_error = '网易登录已失效', last_error_at = ?", e.clock.Now().Unix())
	e.eval()
	e.evalAfter(4 * time.Minute)
	e.wantKinds("account_expired×1 account_recovered×1 account_expired×1")
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE key = ?`, condKey(KindAccountExpired, a)); n != 1 {
		t.Fatalf("状态表里应只有这一件：%d", n)
	}
}

// 账号管理器报告了"会话失效""自动重新登录失败"：事件是在状态写好之后才报的，马上算确认了（不等 3 分钟）；
// 保了密码、还是失效的，是"自动重新登录失败"那一种。保活失败的事件不让"检查出错"提前：它要持续 15 分钟。
func TestAccountEventsConfirmImmediately(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	a := e.addAccount("账号 1")
	b := e.addAccount("账号 2")
	e.eval()
	e.setAccount(a, "session_state = 'expired', password_enc = 'sealed', last_error = ?, last_error_at = ?",
		"自动重新登录失败：网易要求安全验证", e.clock.Now().Unix())
	e.svc.AccountEvent(accounts.Event{Kind: accounts.EventSessionExpired, AccountID: a, Label: "账号 1"})
	e.svc.AccountEvent(accounts.Event{Kind: accounts.EventAutoReloginFailed, AccountID: a, Label: "账号 1", Captcha: "slide"})
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("account_relogin_failed×1")
	n := e.last()
	if !n.Items[0].HasPassword {
		t.Fatalf("内容：%+v", n.Items[0])
	}
	wantContains(t, rendered(n), "网易账号自动重新登录失败\n账号 1：自动重新登录失败：网易要求安全验证（01-15 16:00）\n")
	if strings.Contains(rendered(n), "「重新登录」") || strings.Contains(rendered(n), "验证码") || strings.Contains(rendered(n), "自动再试") {
		t.Fatalf("只写事实，不教人点哪里：%s", rendered(n))
	}

	e.setAccount(b, "session_state = 'error', last_error = '连接网易开发者平台失败：请求超时', last_error_at = ?", e.clock.Now().Unix())
	e.svc.AccountEvent(accounts.Event{Kind: accounts.EventKeepAliveFailed, AccountID: b, Label: "账号 2"})
	e.eval()
	e.evalAfter(10 * time.Minute)
	e.wantKinds("account_relogin_failed×1") // 一次网络抖动不打扰人
	e.evalAfter(6 * time.Minute)
	e.wantKinds("account_relogin_failed×1 account_error×1")
	wantContains(t, rendered(e.last()), "网易账号检查出错", "账号 2：连接网易开发者平台失败：请求超时（从 ")
}

// 一闪而过的不发：自动重新登录要十几秒，这期间库里是"失效"；3 分钟内好了的什么都不发（也不发恢复）。
// 停用的账号、清掉了凭据的账号不算"恢复"；从"检查出错"变成"失效"是另一件事，照发，中间不发恢复。
func TestAccountTransitionsWithoutNoise(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	a := e.addAccount("账号 1")
	b := e.addAccount("账号 2")
	e.eval()
	e.setAccount(a, "session_state = 'expired', password_enc = 'sealed', last_error = '网易登录已失效，正在自动重新登录', last_error_at = ?",
		e.clock.Now().Unix())
	e.eval()
	e.evalAfter(20 * time.Second)
	e.setAccount(a, "session_state = 'ok', last_error = NULL, last_error_at = NULL")
	e.evalAfter(time.Minute)
	e.evalAfter(time.Hour)
	e.wantKinds("")
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions`); n != 0 {
		t.Fatalf("一闪而过的不该留在状态表里：%d", n)
	}

	// 出错 → 失效：出错那件悄悄结束，失效那件照发。
	e.setAccount(b, "session_state = 'error', last_error = 'HTTP 502', last_error_at = ?", e.clock.Now().Unix())
	e.eval()
	e.evalAfter(16 * time.Minute)
	e.wantKinds("account_error×1")
	e.setAccount(b, "session_state = 'expired', last_error = '网易登录已失效'")
	e.eval()
	e.evalAfter(4 * time.Minute)
	e.wantKinds("account_error×1 account_expired×1")
	// 停用：不算恢复，不发。
	e.setAccount(b, "is_active = 0")
	e.evalAfter(time.Minute)
	e.evalAfter(time.Hour)
	e.wantKinds("account_error×1 account_expired×1")
	// 账号 1 保存了密码，失效了就是自动重新登录没成功；之后清掉了凭据（none）：不算恢复。
	e.setAccount(a, "session_state = 'expired', last_error = '自动重新登录失败：网易账号或密码错误'")
	e.eval()
	e.evalAfter(4 * time.Minute)
	e.wantKinds("account_error×1 account_expired×1 account_relogin_failed×1")
	e.setAccount(a, "session_state = 'none', password_enc = NULL, last_error = NULL")
	e.evalAfter(time.Minute)
	e.evalAfter(time.Hour)
	e.wantKinds("account_error×1 account_expired×1 account_relogin_failed×1")
}

// 拉取连续失败：一批同时冒出来的合成一条；离上一条不到 30 分钟又冒出来的攒着，到时候合成一条；一直失败不再发；
// 恢复的合成一条；设成跳过拉取的不算恢复。
func TestSyncFailuresMergeAndRecover(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	acct := e.addAccount("账号 1")
	var comps, listings []int64
	for i := range 5 {
		c := e.addComponent(acct, fmt.Sprintf("46000000000000001%02d", i), fmt.Sprintf("作品%d", i), "online", catalog.PlatformPE)
		comps = append(comps, c)
		listings = append(listings, e.listingID(c, catalog.PlatformPE))
	}
	e.eval()
	for _, l := range listings[:4] {
		e.failures(l, 2, "网易接口超时")
	}
	e.failures(listings[4], 1, "网易接口超时") // 只失败了一次：不算
	e.eval()
	e.wantKinds("")
	e.evalAfter(time.Minute)
	e.wantKinds("sync_failed×4")
	n := e.last()
	if it := n.Items[0]; it.ComponentID != comps[0] || it.ComponentName != "作品0" || it.Platform != "pe" || it.Failures != 2 ||
		it.Reason != "网易接口超时" || it.AccountLabel != "账号 1" || it.ItemID != "4600000000000000100" {
		t.Fatalf("内容：%+v", it)
	}
	wantContains(t, rendered(n), "流水拉取连续失败（共 4 件）", "作品0（手机版，账号 1）：连续失败 2 次，最近一次：网易接口超时")

	e.failures(listings[4], 2, "网易接口超时")
	e.evalAfter(10 * time.Minute)
	e.wantKinds("sync_failed×4") // 离上一条才 10 分钟
	e.failures(listings[0], 5, "网易接口超时")
	e.evalAfter(20 * time.Minute)
	e.wantKinds("sync_failed×4 sync_failed×1")
	e.evalAfter(time.Hour)
	e.wantKinds("sync_failed×4 sync_failed×1") // 失败次数还在涨：不再发

	for _, l := range listings[:3] {
		e.failures(l, 0, "")
	}
	if err := e.cat.SetSkipSync(e.ctx, comps[3], catalog.PlatformPE, true); err != nil {
		t.Fatal(err)
	}
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("sync_failed×4 sync_failed×1 sync_recovered×3")
	wantContains(t, rendered(e.last()), "流水拉取恢复正常（共 3 件）", "作品0（手机版，账号 1）：拉取恢复正常")
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE key = ?`, condKey(KindSyncFailed, listings[3])); n != 0 {
		t.Fatal("设成跳过拉取的：不算恢复，悄悄结束")
	}
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE key = ?`, condKey(KindSyncFailed, listings[4])); n != 1 {
		t.Fatal("还在失败的那件还开着")
	}
}

// 一个账号几十个组件一起出问题：一条消息说清楚，最多列 20 件、其余说个数。
func TestManyAtOnceBecomeOneMessage(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	acct := e.addAccount("账号 1")
	for i := range 30 {
		c := e.addComponent(acct, fmt.Sprintf("46000000000000002%02d", i), fmt.Sprintf("作品%02d", i), "online", catalog.PlatformPE)
		e.failures(e.listingID(c, catalog.PlatformPE), 3, "网易返回错误（status=fail）")
	}
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("sync_failed×30")
	m := Render(e.last(), "")
	if len(m.Lines) != maxLines || m.Lines[maxLines-1] != "……另有 11 件" || !strings.HasSuffix(m.Title, "（共 30 件）") || m.Link != "" {
		t.Fatalf("排版：%q %v %q", m.Title, m.Lines, m.Link)
	}
}

// 结算期结束了还有到账没录：不再提醒（负责人 2026-12-10 定，spec.retired）——总览的待处理事项里照旧有那一期，通知一条都不发。
func TestBankMissingNotNotified(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	e.channel("群")
	acct := e.addAccount("账号 1")
	c := e.addComponent(acct, "4600000000000000301", "齿轮工坊", "online", catalog.PlatformPE, catalog.PlatformPC)
	dec, err := e.led.CreatePeriod(e.ctx, 2026, 12, nil) // 2026-11-22 至 2026-12-22，已经结束
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{catalog.PlatformPE, catalog.PlatformPC} {
		d := bjtime.MustParse("2026-12-01")
		if err := e.fl.SaveRange(e.ctx, e.listingID(c, p), d, d, map[bjtime.Day]flow.Totals{d: {OrderCount: 1, GrossDiamonds: 300,
			NetDiamonds: 300}}); err != nil {
			t.Fatal(err)
		}
	}
	periods, err := e.svc.Finder.BankMissing(e.ctx, bjtime.Of(e.clock.Now()))
	if err != nil || len(periods) != 1 || periods[0].Period.ID != dec.ID {
		t.Fatalf("总览的待处理照旧：%+v %v", periods, err)
	}
	e.eval()
	e.evalAfter(time.Minute)
	e.evalAfter(time.Hour)
	e.wantKinds("")
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE kind = ?`, KindBankMissing); n != 0 {
		t.Fatalf("不记状态：%d", n)
	}
}

// 该打款了：说名字和截止日，不说任何金额（应得、结余、打款金额都不出现在内容、排版和发出去的消息里）。打款提醒默认
// 不订，这里的渠道特意勾上了。
func TestPayoutDueHasNoAmounts(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	e.channel("团队群", CategoryPayout)
	e.exec(`INSERT INTO members (id, name, payout_cycle_days, created_at, updated_at) VALUES (1, '小明', 30, 0, 0), (2, '司马某', 15, 0, 0),
		(3, '不提醒', NULL, 0, 0)`)
	e.exec(`INSERT INTO periods (id, year, month, start_day, end_day, settlement_day, created_at) VALUES (1, 2026, 12, '2026-11-23', '2026-12-22', 22, 0)`)
	e.exec(`INSERT INTO period_shares (period_id, member_id, platform, earned_fen) VALUES (1, 1, 'pe', 7654321), (1, 2, 'pe', 3456789)`)
	e.exec(`INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (1, 98765, '2026-12-10', 0)`)
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("payout_due×2")
	n := e.last()
	if it := n.Items[0]; it.MemberID != 1 || it.MemberName != "小明" || it.CycleDays != 30 || it.LastPayment != "2026-12-10" ||
		it.Deadline != "2027-01-09" || it.DaysLeft == nil || *it.DaysLeft != -6 {
		t.Fatalf("小明：%+v", it)
	}
	if it := n.Items[1]; it.MemberName != "司马某" || it.LastPayment != "" || it.Deadline != "" || it.DaysLeft != nil {
		t.Fatalf("司马某从没打过款：%+v", it)
	}
	wantContains(t, rendered(n), "打款提醒（共 2 件）", "小明：打款周期 30 天，上次打款 2026-12-10，截止 2027-01-09（已超过 6 天）",
		"司马某：打款周期 15 天，未打过款")
	e.svc.DeliverDue(e.ctx)
	var payload string
	if err := e.conn.QueryRow(`SELECT payload FROM notifications WHERE id = ?`, n.ID).Scan(&payload); err != nil {
		t.Fatal(err)
	}
	sent := e.feishu.received()
	if len(sent) != 1 {
		t.Fatalf("应发出一条：%d", len(sent))
	}
	for name, text := range map[string]string{"内容": payload, "排版": rendered(n), "发出去的消息": parseFeishu(t, sent[0]).text()} {
		for _, money := range []string{"7654321", "76543.21", "3456789", "34567.89", "98765", "987.65", "fen", "金额"} {
			if strings.Contains(text, money) {
				t.Fatalf("%s里出现了 %q：\n%s", name, money, text)
			}
		}
	}

	// 打了款：不用再提醒，什么都不发。
	e.exec(`INSERT INTO payments (member_id, amount_fen, payment_date, created_at) VALUES (1, 100, '2027-01-15', 0)`)
	e.evalAfter(time.Minute)
	e.evalAfter(time.Hour)
	e.wantKinds("payout_due×2")
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE key = ?`, condKey(KindPayoutDue, 1)); n != 0 {
		t.Fatal("打了款的那件应已结束")
	}
	// 下一个周期又快到了（离截止 2 天）：新的一次，照常发；司马某那件还开着，不再发。
	e.clock.Advance(28 * 24 * time.Hour)
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("payout_due×2 payout_due×1")
	if it := e.last().Items[0]; it.MemberID != 1 || it.LastPayment != "2027-01-15" || it.Deadline != "2027-02-14" || *it.DaysLeft != 2 {
		t.Fatalf("下一个周期：%+v", it)
	}
}

// 有流水的组件没有分成比例：持续一天才发（新作品刚发现时已经提醒过设置比例）。
func TestSharesMissingWaitsADay(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	acct := e.addAccount("账号 1")
	c := e.addComponent(acct, "4600000000000000401", "旅行背包", "online", catalog.PlatformPE)
	d := bjtime.MustParse("2027-01-14")
	if err := e.fl.SaveRange(e.ctx, e.listingID(c, catalog.PlatformPE), d, d, map[bjtime.Day]flow.Totals{d: {OrderCount: 2,
		GrossDiamonds: 600, NetDiamonds: 600}}); err != nil {
		t.Fatal(err)
	}
	e.eval()
	e.evalAfter(23 * time.Hour)
	e.wantKinds("")
	e.evalAfter(2 * time.Hour)
	e.wantKinds("shares_missing×1")
	if it := e.last().Items[0]; it.ComponentID != c || it.ComponentName != "旅行背包" || it.AccountLabel != "账号 1" {
		t.Fatalf("内容：%+v", it)
	}
	wantContains(t, rendered(e.last()), "有流水的组件没有分成比例", "旅行背包（账号 1）", fmt.Sprintf("/components/%d", c))
}

// 作品列表的变化：第一次对照只记下已有的；之后新出现的作品、状态的变化各发一条（同一轮的合并）；不认识的状态原样带出、
// 注明不认识；还没发出去又变回原样的不发；消失、重新出现。
func TestListingChanges(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	acct := e.addAccount("账号 1")
	gear := e.addComponent(acct, "4600000000000000501", "齿轮工坊", "online", catalog.PlatformPE)
	e.eval()
	e.evalAfter(time.Hour)
	e.wantKinds("") // 通知开始工作之前就有的作品不算新发现

	bag := e.addComponent(acct, "4600000000000000502", "旅行背包", "reviewing", catalog.PlatformPE)
	mirror := func(platform string, item catalog.RemoteItem) {
		t.Helper()
		item.OnlineTime = listedSince // 这里都是上过架的作品（下架了也留着上架时间）
		e.addItem(acct, platform, item)
	}
	mirror(catalog.PlatformPC, catalog.RemoteItem{ItemID: "4620000000000000501", Name: "齿轮工坊", Status: "online",
		RelateItemID: "4600000000000000501"})
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("listing_new×2")
	n := e.last()
	if n.Items[0].ComponentID != bag || !n.Items[0].NewComponent || n.Items[0].Status != "reviewing" ||
		n.Items[1].ComponentID != gear || n.Items[1].NewComponent || n.Items[1].Platform != "pc" || n.Items[1].ItemID != "4620000000000000501" {
		t.Fatalf("内容：%+v", n.Items)
	}
	wantContains(t, rendered(n), "发现新作品（共 2 件）", "账号 1：新组件「旅行背包」，手机版（作品 ID …0502），状态：审核中\n",
		"账号 1：「齿轮工坊」新上架了电脑版（作品 ID …0501），状态：已上架\n")

	// 重启：发过的新作品不再发（看到过的作品记在库里）。
	e.svc.Stop()
	restarted := New(e.conn, e.box, e.svc.Finder)
	restarted.Now, restarted.SendGap = e.clock.Now, -1
	e.svc = restarted
	t.Cleanup(restarted.Stop)
	e.evalAfter(time.Minute)
	e.evalAfter(time.Minute)
	e.wantKinds("listing_new×2")

	mirror(catalog.PlatformPE, catalog.RemoteItem{ItemID: "4600000000000000502", Name: "旅行背包", Status: "online"})
	mirror(catalog.PlatformPE, catalog.RemoteItem{ItemID: "4600000000000000501", Name: "齿轮工坊", Status: "weird_new"})
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("listing_new×2 listing_status×2")
	text := rendered(e.last())
	wantContains(t, text, "作品状态变化（共 2 件）", "齿轮工坊（手机版，账号 1）：已上架 → weird_new（未识别）",
		"旅行背包（手机版，账号 1）：从审核中直接变成已上架（审核中 → 已上架）")
	if strings.Contains(text, "通过") {
		t.Fatalf("不认识的状态不该被说成通过或不通过：\n%s", text)
	}

	// 离上一条状态变化不到 30 分钟：攒着；还没发出去就变回原样了，不发。
	mirror(catalog.PlatformPE, catalog.RemoteItem{ItemID: "4600000000000000502", Name: "旅行背包", Status: "offline"})
	e.evalAfter(time.Minute)
	mirror(catalog.PlatformPE, catalog.RemoteItem{ItemID: "4600000000000000502", Name: "旅行背包", Status: "online"})
	e.evalAfter(time.Hour)
	e.wantKinds("listing_new×2 listing_status×2")

	// 从作品列表里消失、重新出现。
	e.exec(`UPDATE listings SET missing_since = ? WHERE id = ?`, e.clock.Now().Unix(), e.listingID(gear, catalog.PlatformPC))
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("listing_new×2 listing_status×2 listing_missing×1")
	wantContains(t, rendered(e.last()), "作品从网易作品列表消失", "齿轮工坊（电脑版，账号 1）：从 ", "起不在作品列表中")
	e.evalAfter(time.Hour)
	mirror(catalog.PlatformPC, catalog.RemoteItem{ItemID: "4620000000000000501", Name: "齿轮工坊", Status: "online",
		RelateItemID: "4600000000000000501"})
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("listing_new×2 listing_status×2 listing_missing×1 listing_back×1")
	// 又消失了：新的一次，照常发。
	e.clock.Advance(time.Hour)
	e.exec(`UPDATE listings SET missing_since = ? WHERE id = ?`, e.clock.Now().Unix(), e.listingID(gear, catalog.PlatformPC))
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("listing_new×2 listing_status×2 listing_missing×1 listing_back×1 listing_missing×1")
}

// 作品列表一直刷新失败：连续 3 次（被中止的不算）才发；成功一次就算恢复。
func TestListingsRefreshFailures(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	acct := e.addAccount("账号 1")
	run := func(errText string) {
		t.Helper()
		now := e.clock.Now().Unix()
		e.exec(`INSERT INTO sync_runs (kind, account_id, started_at, finished_at, total, failed, error) VALUES ('listings', ?, ?, ?, 2, 1, NULLIF(?, ''))`,
			acct, now, now+1, errText)
		e.clock.Advance(10 * time.Minute)
	}
	run("")
	run("pe: 网易作品列表不完整：网易说有 87 件，只拿到 80 件")
	run("已中止")
	run("pe: 网易作品列表不完整：网易说有 87 件，只拿到 80 件")
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("")
	run("pe: 网易开发者平台请求失败（HTTP 502）")
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("listings_refresh_failed×1")
	it := e.last().Items[0]
	if it.AccountID != acct || it.Failures != 3 || it.Reason != "pe: 网易开发者平台请求失败（HTTP 502）" {
		t.Fatalf("内容：%+v", it)
	}
	wantContains(t, rendered(e.last()), "作品列表连续刷新失败", "账号 1：连续 3 次刷新失败（从 ", "最近一次：pe: 网易开发者平台请求失败（HTTP 502）")
	run("pe: 网易开发者平台请求失败（HTTP 502）")
	e.evalAfter(time.Hour)
	e.wantKinds("listings_refresh_failed×1")
	run("")
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("listings_refresh_failed×1 listings_refresh_recovered×1")
}

// 空回复：同一个"组件 × 平台"7 天内只发一次；之后再碰到再发。
func TestEmptyReplyIsSuppressedForAWeek(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	acct := e.addAccount("账号 1")
	c := e.addComponent(acct, "4600000000000000601", "齿轮工坊", "online", catalog.PlatformPE)
	l := e.listingID(c, catalog.PlatformPE)
	e.eval()
	report := func() {
		e.svc.EmptyReply(flow.EmptyReply{AccountID: acct, ListingID: l, From: "2026-12-11", To: "2026-12-15", Orders: 12,
			At: e.clock.Now().Unix()})
	}
	report()
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("flow_empty_reply×1")
	wantContains(t, rendered(e.last()), "网易返回空流水，未覆盖已有数据\n",
		"齿轮工坊（手机版，账号 1）：2026-12-11 至 2026-12-15 网易返回 0 单，库里 12 单\n")
	for range 6 { // 每天回补都碰到
		e.clock.Advance(24 * time.Hour)
		report()
		e.evalAfter(time.Minute)
	}
	e.wantKinds("flow_empty_reply×1")
	e.clock.Advance(24 * time.Hour) // 离上次发已经超过 7 天
	report()
	e.evalAfter(time.Minute)
	e.evalAfter(time.Minute)
	e.wantKinds("flow_empty_reply×1 flow_empty_reply×1")
	// 之后 7 天都没再碰到：那一件删掉。
	e.evalAfter(8 * 24 * time.Hour)
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions`); n != 0 {
		t.Fatalf("过了 7 天没再碰到，应已删掉：%d", n)
	}
}

// 服务重启：发过的不再发；重启期间出现的、解决了的，启动后第一轮就照常处理。
func TestRestartNeitherRepeatsNorMisses(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	a := e.addAccount("账号 1")
	b := e.addAccount("账号 2")
	e.eval()
	e.setAccount(a, "session_state = 'expired', last_error = '网易登录已失效'")
	e.eval()
	e.evalAfter(4 * time.Minute)
	e.wantKinds("account_expired×1")

	// "重启"：一个新的 Service，用同一个库。停机这段时间里：账号 1 恢复了，账号 2 失效了。
	e.svc.Stop()
	e.clock.Advance(2 * time.Hour)
	e.setAccount(a, "session_state = 'ok', last_error = NULL")
	e.setAccount(b, "session_state = 'expired', last_error = '网易登录已失效'")
	restarted := New(e.conn, e.box, e.svc.Finder)
	restarted.Now, restarted.Log, restarted.SendGap = e.clock.Now, e.svc.Log, -1
	e.svc = restarted
	t.Cleanup(restarted.Stop)
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("account_expired×1 account_recovered×1") // 账号 2 还要持续 3 分钟
	e.evalAfter(3 * time.Minute)
	e.wantKinds("account_expired×1 account_recovered×1 account_expired×1")
	if it := e.last().Items[0]; it.AccountID != b {
		t.Fatalf("应是账号 2：%+v", it)
	}
	e.evalAfter(time.Hour)
	e.wantKinds("account_expired×1 account_recovered×1 account_expired×1")
}

// 每日汇总：10 点之后，把提醒过至少 12 小时、还没处理的事列成一条；一天一条；没有这样的事就不发。
func TestDailyDigest(t *testing.T) {
	e := newEnv(t)
	e.clock.Set(time.Date(2027, 1, 15, 9, 0, 0, 0, bjtime.Zone))
	a := e.addAccount("账号 1")
	e.eval()
	e.setAccount(a, "session_state = 'expired', last_error = '网易登录已失效'")
	e.eval()
	e.evalAfter(4 * time.Minute)
	e.wantKinds("account_expired×1")
	e.evalAfter(2 * time.Hour) // 今天 11 点：刚提醒过 2 小时，不汇总
	e.wantKinds("account_expired×1")
	e.clock.Set(time.Date(2027, 1, 16, 9, 59, 0, 0, bjtime.Zone))
	e.eval()
	e.wantKinds("account_expired×1")
	e.evalAfter(2 * time.Minute)
	e.wantKinds("account_expired×1 digest×1")
	n := e.last()
	if it := n.Items[0]; it.Kind != KindAccountExpired || it.AccountID != a || it.Since == 0 {
		t.Fatalf("汇总的内容：%+v", it)
	}
	wantContains(t, rendered(n), "每日待处理汇总", "【登录失效】账号 1：网易登录已失效（01-15 起）", "https://arris.example.com/")
	e.evalAfter(3 * time.Hour)
	e.wantKinds("account_expired×1 digest×1") // 一天一条
	e.setAccount(a, "session_state = 'ok', last_error = NULL")
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("account_expired×1 digest×1 account_recovered×1")
	e.clock.Set(time.Date(2027, 1, 17, 10, 30, 0, 0, bjtime.Zone))
	e.eval()
	e.wantKinds("account_expired×1 digest×1 account_recovered×1") // 都处理完了：不发
}

// 读不出某一类数据时只跳过那一类：它的状态不动（不会被当成"解决了"去发恢复），别的照常。
func TestAFailingSourceDoesNotResolveItsConditions(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	acct := e.addAccount("账号 1")
	c := e.addComponent(acct, "4600000000000000701", "齿轮工坊", "online", catalog.PlatformPE)
	l := e.listingID(c, catalog.PlatformPE)
	e.eval()
	e.failures(l, 3, "网易接口超时")
	e.eval()
	e.evalAfter(time.Minute)
	e.wantKinds("sync_failed×1")
	e.exec(`ALTER TABLE sync_state RENAME TO sync_state_gone`)
	e.setAccount(acct, "session_state = 'expired', last_error = '网易登录已失效'")
	e.eval()
	e.evalAfter(4 * time.Minute)
	e.wantKinds("sync_failed×1 account_expired×1") // 账号照常
	if n := e.count(`SELECT COUNT(*) FROM notify_conditions WHERE key = ? AND resolved_at IS NULL`, condKey(KindSyncFailed, l)); n != 1 {
		t.Fatal("读不出拉取状态时，拉取失败那件不该被当成解决了")
	}
	if !strings.Contains(e.logs.String(), "通知：读取拉取状态出错") {
		t.Fatalf("应记日志：%s", e.logs.String())
	}
	e.exec(`ALTER TABLE sync_state_gone RENAME TO sync_state`)
}

// 没有任何渠道：照常落库、照常合并；配上渠道时补发最近 24 小时里的（更早的算过期）。
func TestNotificationsAreStoredWithoutChannels(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	a := e.addAccount("账号 1")
	b := e.addAccount("账号 2")
	e.eval()
	e.setAccount(a, "session_state = 'expired', last_error = 'x'")
	e.eval()
	e.evalAfter(4 * time.Minute)
	e.clock.Advance(25 * time.Hour) // 第一条过了 24 小时
	e.setAccount(b, "session_state = 'error', last_error = 'HTTP 502'")
	e.eval()
	e.evalAfter(16 * time.Minute)
	e.wantKinds("account_expired×1 account_error×1")
	if n := e.count(`SELECT COUNT(*) FROM notify_deliveries`); n != 0 {
		t.Fatalf("没有渠道时不该有送达记录：%d", n)
	}
	page, err := e.svc.Notifications(e.ctx, ListFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if !page.Items[0].WaitingForChannel || page.Items[1].WaitingForChannel {
		t.Fatalf("24 小时内的等着补发，更早的过期了：%v %v", page.Items[0].WaitingForChannel, page.Items[1].WaitingForChannel)
	}
	ch := e.channel("团队群", CategoryAccount)
	if n := e.count(`SELECT COUNT(*) FROM notify_deliveries WHERE channel_id = ?`, ch); n != 1 {
		t.Fatalf("应只补发 24 小时内的那一条：%d", n)
	}
	e.svc.DeliverDue(e.ctx)
	if got := len(e.feishu.received()); got != 1 {
		t.Fatalf("补发了 %d 条", got)
	}
	wantContains(t, parseFeishu(t, e.feishu.received()[0]).text(), "网易账号检查出错")
}

// 内容里外部来的文字原样存着（接口给的是原文），排版时才清理：换行、尖括号（飞书的 <at>）、改变文字方向的控制符。
func TestExternalTextIsKeptRawButRenderedSafely(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	acct := e.addAccount("账号 1")
	evil := "坏名字<at user_id=\"all\">所有人</at>\n账号 1：登录正常了‮"
	c := e.addComponent(acct, "4600000000000000801", evil, "online", catalog.PlatformPE)
	e.eval()
	e.failures(e.listingID(c, catalog.PlatformPE), 2, "网易说：<at user_id=\"all\"></at>\r\n伪造的一行")
	e.eval()
	e.evalAfter(time.Minute)
	n := e.last()
	if n.Items[0].Reason != "网易说：<at user_id=\"all\"></at>\r\n伪造的一行" {
		t.Fatalf("内容里应是原文：%q", n.Items[0].Reason)
	}
	raw, _ := json.Marshal(Render(n, ""))
	m := Render(n, "")
	for _, l := range m.Lines {
		if strings.ContainsAny(l, "<>\r\n‮") {
			t.Fatalf("排好的一行里不该有这些字符：%q", l)
		}
	}
	if !strings.Contains(string(raw), "＜at user_id=") {
		t.Fatalf("尖括号应换成全角的：%s", raw)
	}
}
