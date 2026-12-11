package notify

import (
	"context"
	"database/sql"
	"errors"
	"math/rand/v2"
	"strconv"
	"strings"
	"testing"
	"time"

	"arris/internal/db"
)

// 疑似金额的规则：货币词挨着数字（前后、大小写、全角）、千分位、两位小数算；版本号、日期、时刻、钻石数、单数、作品名里
// 的数字不算。
func TestQQAmountRules(t *testing.T) {
	hit := []string{
		"2026年11月收益结算：12,345.67", "本月分成到账 8800.00，请查收", "收益 500 块", "结算金额 3000RMB", "USD 1200.50 已打款",
		"收入 1,234.56 rmb", "¥12", "￥ 3", "$9", "＄9", "88 元", "3 块钱", "2 万元", "rmb88", "Cny 5", "usd5", "5 美元", "6美金",
		"人民币 7", "7 人民币", "１２，３４５", "８８００．００", "１００元", "12,345", "金额 0.50", "v 1.20", "1,200 万",
		scrubExternal("收益 ¥12,345.67"), scrubExternal("到账 300 元"),
		// 说钱的词挨着数字、中文数字加元、别的币种
		"您的分成 8800 已到账", "激励金 5000 已发放", "提现 1200 成功", "结算 12345.6", "收益：500", "余额 30", "500 到账", "1.2 万收益",
		"打款金额 3000", "应得 66", "佣金 8", "报酬 100", "奖金 9", "收入 77", "结余 5", "金额 0.5", "获得奖金三千元", "两块钱", "五万元",
		"€120", "£5", "EUR 120", "HKD 120", "jpy 500", "120 gbp", "港币120", "120 港元", "50 日元", "欧元 9", "英镑 3",
	}
	for _, s := range hit {
		if !qqAmount(s) {
			t.Errorf("该拦：%q", s)
		}
	}
	miss := []string{
		"版本 1.21.50", "v1.20 更新", "V2.10", "2026-12-08", "2026.12.08", "2026年12月8日", "12-08 10:00", "10:00:00", "钻石 1200",
		"1,200 钻石", "1,200钻石", "共 12,345 单", "3,000 次下载", "作品 32x 材质包 2", "青铜重工 0.5", "第 3 期", "订单 88",
		"1.5 倍", "像素 16x16", "4K 120帧", "",
		"收益 1200 钻石", "结算 300 单", "到账 3 笔", "结算 2026-11", "11 月收益", "2026年11月收益结算", "第 3 期结算", "结算 2026年11月",
		"收益 1.21.50", "分成 30%", "上次打款 2026-11-01，截止 2027-01-15（还有 30 天）", "打款周期 30 天", "结算期到账未录入（共 3 件）",
		"青铜重工 2 更新", "元旦 2027 活动", "2027 元旦", "收益 10:00 统计", "Europe 2", "2 europe",
	}
	for _, s := range miss {
		if qqAmount(s) {
			t.Errorf("不该拦：%q", s)
		}
	}
}

// 评审的例子：站内消息"收益通知"在 QQ 里只写类别和时间（标题里没有货币记号的金额以前会原样进群）；别的类别标题里有疑似
// 金额的，标题整段不写、只留类别和时间。带货币记号的同样不进群。
func TestQQTextMailWithoutAmounts(t *testing.T) {
	titles := []struct{ title, amount string }{
		{"2026年11月收益结算：12,345.67", "12,345.67"},
		{"本月分成到账 8800.00，请查收", "8800.00"},
		{"收益 500 块", "500"},
		{"结算金额 3000RMB", "3000"},
		{"USD 1200.50 已打款", "1200.50"},
		{"收入 1,234.56 rmb", "1,234.56"},
		{"收益 ¥12,345.67", "12,345"},
	}
	for _, c := range titles {
		for _, typ := range []string{"income_notice", "system_notice"} {
			n := Notification{Kind: KindMailNew, CreatedAt: 1800000000, Items: []Item{{AccountLabel: "账号 1", MailType: typ,
				MailTitle: scrubExternal(c.title), MailTime: 1800000000}}}
			out := QQText(n)
			if strings.Contains(out, c.amount) || qqAmount(out) {
				t.Fatalf("%s %q → %q", typ, c.title, out)
			}
			label := mailTypeText(typ)
			if !strings.Contains(out, "账号 1：【"+label+"】（"+clock(1800000000)+"）") {
				t.Fatalf("%s %q：没有类别和时间 %q", typ, c.title, out)
			}
			if strings.Contains(out, "收益结算") || strings.Contains(out, "已打款") {
				t.Fatalf("标题该整段不写：%q", out)
			}
		}
	}
	// 收益通知：没有金额的标题也不写
	out := QQText(Notification{Kind: KindMailNew, CreatedAt: 1800000000, Items: []Item{{AccountLabel: "账号 1", MailType: "income_notice",
		MailTitle: "11 月收益已结算", MailTime: 1800000000}}})
	if strings.Contains(out, "已结算") {
		t.Fatal(out)
	}
	// 别的类别、标题里没有金额：照写
	out = QQText(Notification{Kind: KindMailNew, CreatedAt: 1800000000, Items: []Item{{AccountLabel: "账号 1", MailType: "system_notice",
		MailTitle: "1.21.50 版本审核规范更新", MailTime: 1800000000}}})
	if !strings.Contains(out, "1.21.50 版本审核规范更新") {
		t.Fatal(out)
	}
	// 系统公告、首页新闻
	out = QQText(Notification{Kind: KindAnnouncement, CreatedAt: 1800000000, Items: []Item{
		{MailType: "income_notice", MailTitle: "11 月结算 9,999", MailTime: 1800000000, AccountLabel: "账号 2"},
		{NewsTitle: "创作者激励 5000 元", NewsSummary: "详情", NewsLink: "https://mc.163.com/a.html"},
		{NewsTitle: "12-08 维护公告", NewsSummary: "10:00 至 12:00 停服", NewsLink: "https://mc.163.com/b.html"},
	}})
	if qqAmount(out) || strings.Contains(out, "9,999") || strings.Contains(out, "5000") || !strings.Contains(out, "12-08 维护公告：10:00 至 12:00 停服") {
		t.Fatal(out)
	}
}

// 别的外部文字（审核意见、作品名、账号检查的错误说明）有疑似金额时整段不写，这一件照样列出；没有金额的数字照写。
func TestQQTextDropsAmountSegments(t *testing.T) {
	out := QQText(Notification{Kind: KindReviewRejected, CreatedAt: 1800000000, Items: []Item{
		{ComponentID: 7, ComponentName: "齿轮工坊", Platform: "pe", AccountLabel: "账号 1", Status: "audit_reject", StatusFrom: "auditing",
			Reason: "定价 6.00 不符合要求", ReviewCode: 41},
		{ComponentID: 8, ComponentName: "售价 12 元的皮肤", Platform: "pc", Status: "audit_reject", StatusFrom: "auditing", Reason: "贴图 1.21.50 版本不兼容"},
	}})
	if qqAmount(out) || strings.Contains(out, "6.00") || strings.Contains(out, "12 元") {
		t.Fatal(out)
	}
	if !strings.Contains(out, "齿轮工坊") || !strings.Contains(out, "打包错误码 41") || !strings.Contains(out, "组件 8") ||
		!strings.Contains(out, "贴图 1.21.50 版本不兼容") {
		t.Fatal(out)
	}
	out = QQText(Notification{Kind: KindAccountError, CreatedAt: 1800000000, Items: []Item{
		{AccountID: 3, AccountLabel: "账号 3", Reason: "余额 1,000.00 不足"},
		{AccountID: 4, AccountLabel: "账号 4", Reason: "钻石 1,200 钻石对不上"},
	}})
	if strings.Contains(out, "1,000.00") || !strings.Contains(out, "账号 3：检查出错") || !strings.Contains(out, "钻石 1,200 钻石对不上") {
		t.Fatal(out)
	}
}

// 出口的兜底：排好的文字里还有疑似金额（这里借平台字段塞进去，正常走不到）的那一条不带出，记失败并写明原因；别的照常。
func TestHeldQQExitCheckFails(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	qq := e.qqChannel()
	bad, err := e.svc.Post(e.ctx, KindListingMissing, []Item{{ComponentID: 1, ComponentName: "齿轮", Platform: "1,234"}})
	if err != nil {
		t.Fatal(err)
	}
	good, err := e.svc.Post(e.ctx, KindListingMissing, []Item{{ComponentID: 2, ComponentName: "风车", Platform: "pe"}})
	if err != nil {
		t.Fatal(err)
	}
	if err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error {
		held, err := e.svc.HeldQQ(e.ctx, tx, qq, 10, e.clock.Now())
		if err != nil || len(held) != 1 || held[0].NotificationID != good {
			t.Fatalf("%+v %v", held, err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if d := e.delivery(bad, qq); d.Status != "failed" || d.LastError != reasonQQAmount {
		t.Fatalf("%+v", d)
	}
	if d := e.delivery(good, qq); d.Status != "held" {
		t.Fatalf("%+v", d)
	}
}

// 测试渠道：QQ 的运行时说能主动发时真发（结果照实回答），否则 passive_only；没装运行时也是 passive_only。
func TestQQTestChannelUsesRuntime(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	qq := e.qqChannel()
	if res, err := e.svc.TestChannel(e.ctx, qq, "管理员"); err != nil || res.OK || res.Code != "passive_only" {
		t.Fatalf("%+v %v", res, err)
	}
	var result error
	calls := 0
	e.svc.QQTest = func(ctx context.Context) error {
		calls++
		if _, ok := ctx.Deadline(); !ok {
			t.Error("没有期限")
		}
		return result
	}
	if res, err := e.svc.TestChannel(e.ctx, qq, "管理员"); err != nil || !res.OK || calls != 1 {
		t.Fatalf("%+v %v", res, err)
	}
	result = QQPassiveOnly()
	if res, _ := e.svc.TestChannel(e.ctx, qq, "管理员"); res.OK || res.Code != "passive_only" {
		t.Fatalf("%+v", res)
	}
	result = &SendError{Code: "rejected", Reason: "QQ 拒绝（错误码 40034105）"}
	if res, _ := e.svc.TestChannel(e.ctx, qq, "管理员"); res.OK || res.Code != "rejected" || res.Error != "QQ 拒绝（错误码 40034105）" {
		t.Fatalf("%+v", res)
	}
}

// 取通知和占用通知用同一个时刻：取的时候还没到期、占的时候时钟已经跨过了到期那一秒，照样占得到（整条回复不会因此不发）；
// 用占的那一刻的时钟就占不到。
func TestQQClaimUsesSameInstant(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	qq := e.qqChannel()
	id, err := e.svc.Post(e.ctx, KindListingMissing, []Item{{ComponentID: 1, ComponentName: "齿轮", Platform: "pe"}})
	if err != nil {
		t.Fatal(err)
	}
	now := e.clock.Now()
	if _, err := e.conn.Exec(`UPDATE notify_deliveries SET expires_at = ? WHERE notification_id = ?`, now.Unix()+1, id); err != nil {
		t.Fatal(err)
	}
	if err := db.Tx(e.ctx, e.conn, func(tx *sql.Tx) error {
		held, err := e.svc.HeldQQ(e.ctx, tx, qq, 10, now)
		if err != nil || len(held) != 1 {
			t.Fatalf("%+v %v", held, err)
		}
		e.clock.Advance(2 * time.Second)
		if err := e.svc.ClaimQQ(e.ctx, tx, qq, 201, []int64{id}, e.clock.Now()); err == nil {
			t.Fatal("用占的那一刻的时钟应该占不到")
		}
		return e.svc.ClaimQQ(e.ctx, tx, qq, 201, []int64{id}, now)
	}); err != nil {
		t.Fatal(err)
	}
	if d := e.delivery(id, qq); d.QQReplyID != 201 {
		t.Fatalf("%+v", d)
	}
}

// 评审的例子（复查）：说钱的词挨着数字、中文数字加元、别的币种、一位小数，标题整段不写。
func TestQQTextMoreAmountForms(t *testing.T) {
	for _, c := range []struct{ title, amount string }{
		{"您的分成 8800 已到账", "8800"},
		{"激励金 5000 已发放", "5000"},
		{"提现 1200 成功", "1200"},
		{"获得奖金三千元", "三千元"},
		{"奖励 €120", "120"},
		{"奖励 EUR 120", "120"},
		{"奖励 HKD 120", "120"},
		{"奖励 港币120", "120"},
		{"结算 12345.6", "12345.6"},
	} {
		for _, typ := range []string{"income_notice", "important_notice", "system_notice"} {
			n := Notification{Kind: KindMailNew, CreatedAt: 1800000000, Items: []Item{{AccountLabel: "账号 1", MailType: typ,
				MailTitle: scrubExternal(c.title), MailTime: 1800000000}}}
			if out := QQText(n); strings.Contains(out, c.amount) || qqAmount(out) {
				t.Fatalf("%s %q → %q", typ, c.title, out)
			}
		}
	}
	// 不该拦的：钻石数、订单数、日期、期次、版本号、作品名里的数字
	for _, title := range []string{"本月收益 1200 钻石", "结算 300 单", "结算 2026-11 已完成", "11 月收益统计已更新", "第 3 期结算开始",
		"1.21.50 版本审核规范", "像素 16x16 材质包上架"} {
		n := Notification{Kind: KindMailNew, CreatedAt: 1800000000, Items: []Item{{AccountLabel: "账号 1", MailType: "system_notice",
			MailTitle: title, MailTime: 1800000000}}}
		if out := QQText(n); !strings.Contains(out, title) {
			t.Fatalf("%q 被拦了：%q", title, out)
		}
	}
}

// 只有平台自己产生的内容（没有外部文字）时，出口的兜底不会把整条通知吞掉（评审的 20000 条随机通知；汇总里的项也可以是汇总）。
func TestQQExitCheckDoesNotSwallowPlatformText(t *testing.T) {
	r := rand.New(rand.NewPCG(20261208, 11))
	var kinds []string
	for k := range specs {
		kinds = append(kinds, k)
	}
	itemKinds := append(append([]string(nil), kinds...), "")
	dates := []string{"2026-11-01", "2026-12-31", "2027-01-15"}
	num := func(n int) string { return strconv.Itoa(n) }
	for i := range 20000 {
		var items []Item
		for range 1 + r.IntN(12) {
			d := r.IntN(400) - 200
			items = append(items, Item{Kind: itemKinds[r.IntN(len(itemKinds))], AccountID: r.Int64N(1e6), AccountLabel: "账号 " + num(r.IntN(99)),
				ComponentID: r.Int64N(1e9), ComponentName: "组件" + num(r.IntN(1000)), ItemID: num(r.IntN(2e9)), Platform: []string{"pe", "pc"}[r.IntN(2)],
				PeriodID: r.Int64N(100), PeriodLabel: "2026-" + num(1+r.IntN(12)), PeriodStart: dates[r.IntN(3)], PeriodEnd: dates[r.IntN(3)],
				MemberID: r.Int64N(100), MemberName: "成员" + num(r.IntN(50)), Failures: r.IntN(5000), Since: 1700000000 + r.Int64N(1e8),
				Status: "online", StatusFrom: "reviewing", CycleDays: r.Int64N(365), LastPayment: dates[r.IntN(3)], Deadline: dates[r.IntN(3)],
				DaysLeft: &d, From: dates[r.IntN(3)], To: dates[r.IntN(3)], Orders: r.Int64N(1e7), ReviewCode: r.Int64N(1000),
				MailCount: r.IntN(10000), MailTime: 1700000000 + r.Int64N(1e8), MailType: "system_notice", AccountLabels: []string{"账号 1 × 手机版"}})
		}
		n := Notification{Kind: kinds[r.IntN(len(kinds))], Items: items, CreatedAt: 1700000000 + r.Int64N(1e8)}
		if out := QQText(n); qqAmount(out) {
			t.Fatalf("第 %d 次：平台内容被当成金额：%q", i, out)
		}
	}
}

// 汇总里的一项种类还是汇总、或者为空：按普通一行排，不无限递归。
func TestQQTextDigestInDigest(t *testing.T) {
	n := Notification{Kind: KindDigest, CreatedAt: 1800000000, Items: []Item{
		{Kind: KindDigest, ComponentID: 3, ComponentName: "齿轮", Platform: "pe"},
		{Kind: "", ComponentID: 4, ComponentName: "风车", Platform: "pc"},
	}}
	out := QQText(n)
	if !strings.Contains(out, "齿轮（手机版）") || !strings.Contains(out, "风车（电脑版）") {
		t.Fatal(out)
	}
}

// 第二次复查的例子：词表之外的说法（入账、退款、转账、付款、稿酬、奖励、补贴、扣款、共计……）标题整段不写；退款单数这类数量
// 照写（通知里平台自己会写退款单数）。
func TestQQTextWordListRemainder(t *testing.T) {
	for _, c := range []struct{ title, amount string }{
		{"已入账 8800", "8800"},
		{"退款 300 已处理", "300"},
		{"转账 1200 成功", "1200"},
		{"付款 650", "650"},
		{"本月稿酬 4200", "4200"},
		{"奖励 500 已发放", "500"},
		{"补贴 800", "800"},
		{"扣款 99", "99"},
		{"共计 12000 待发放", "12000"},
		{"合计：3000", "3000"},
		{"总计 88", "88"},
		{"返现 20", "20"},
		{"红包 66 已领取", "66"},
		{"收款 5000", "5000"},
		{"汇款 7000", "7000"},
		{"罚款 50", "50"},
		{"押金 100", "100"},
		{"费用 30", "30"},
	} {
		n := Notification{Kind: KindMailNew, CreatedAt: 1800000000, Items: []Item{{AccountLabel: "账号 1", MailType: "important_notice",
			MailTitle: scrubExternal(c.title), MailTime: 1800000000}}}
		if out := QQText(n); strings.Contains(out, c.amount) || !qqAmount(c.title) {
			t.Fatalf("%q → %q", c.title, out)
		}
	}
	for _, title := range []string{"退款 3 单", "退款单数 5", "红包 3 个", "共计 12 件", "合计 3 条", "总计 2 次", "奖励 2026-11 发放",
		"补贴 11 月起", "费用 30% 减免"} {
		if qqAmount(title) {
			t.Errorf("不该拦：%q", title)
		}
	}
}

// 每个部署一次的补建：eligible 为真、没有 QQ 渠道时建（同 EnsureQQChannel，审计写明是启动时补建）；不管建没建都写记号；
// 有记号之后什么都不做；eligible 出错时什么都不留。
func TestBackfillQQChannel(t *testing.T) {
	e := newEnv(t)
	yes := func(*sql.Tx) (bool, error) { return true, nil }
	if _, _, err := e.svc.BackfillQQChannel(e.ctx, func(*sql.Tx) (bool, error) { return false, errors.New("读不出") }); err == nil {
		t.Fatal("应返回错误")
	}
	if n := countRows(t, e, `SELECT COUNT(*) FROM settings WHERE key = ?`, qqBackfillKey); n != 0 {
		t.Fatal("出错时不该写记号")
	}
	created, done, err := e.svc.BackfillQQChannel(e.ctx, yes)
	if err != nil || !created || done {
		t.Fatalf("%v %v %v", created, done, err)
	}
	ch, err := e.svc.Channel(e.ctx, 1)
	if err != nil || ch.Type != ChannelQQ || !ch.IsActive || ch.Name != QQChannelAutoName {
		t.Fatalf("%+v %v", ch, err)
	}
	if n := countRows(t, e, `SELECT COUNT(*) FROM audit_log WHERE action = ? AND detail LIKE ?`, ActionChannelCreated, "%"+QQChannelBackfillSource+"%"); n != 1 {
		t.Fatalf("审计 %d 条", n)
	}
	if err := e.svc.DeleteChannel(e.ctx, ch.ID); err != nil {
		t.Fatal(err)
	}
	if created, done, err := e.svc.BackfillQQChannel(e.ctx, yes); err != nil || created || !done {
		t.Fatalf("有记号之后：%v %v %v", created, done, err)
	}
	if n := countRows(t, e, `SELECT COUNT(*) FROM notify_channels`); n != 0 {
		t.Fatal("删掉的又建回来了")
	}
}

// 一个启用的渠道都没有、最近 24 小时里产生过通知：返回条数；有启用的渠道、通知都是更早的时为 0。
func TestNoActiveChannel(t *testing.T) {
	e := newEnv(t)
	e.noDigest()
	if n, err := NoActiveChannel(e.ctx, e.conn, e.clock.Now()); err != nil || n != 0 {
		t.Fatalf("没有通知：%d %v", n, err)
	}
	for range 2 {
		if _, err := e.svc.Post(e.ctx, KindListingMissing, []Item{{ComponentID: 1, ComponentName: "齿轮", Platform: "pe"}}); err != nil {
			t.Fatal(err)
		}
	}
	if n, _ := NoActiveChannel(e.ctx, e.conn, e.clock.Now()); n != 2 {
		t.Fatalf("%d", n)
	}
	off := false
	qq, err := e.svc.CreateChannel(e.ctx, ChannelInput{Type: ChannelQQ, Name: "QQ 群", IsActive: &off})
	if err != nil {
		t.Fatal(err)
	}
	if n, _ := NoActiveChannel(e.ctx, e.conn, e.clock.Now()); n != 2 {
		t.Fatalf("停用的渠道不算：%d", n)
	}
	if n, _ := NoActiveChannel(e.ctx, e.conn, e.clock.Now().Add(DeliveryTTL+time.Hour)); n != 0 {
		t.Fatalf("更早的通知不算：%d", n)
	}
	on := true
	if _, err := e.svc.UpdateChannel(e.ctx, qq.ID, ChannelPatch{IsActive: &on}); err != nil {
		t.Fatal(err)
	}
	if n, _ := NoActiveChannel(e.ctx, e.conn, e.clock.Now()); n != 0 {
		t.Fatalf("有启用的渠道：%d", n)
	}
}

func countRows(t *testing.T, e *env, q string, args ...any) int {
	t.Helper()
	var n int
	if err := e.conn.QueryRow(q, args...).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}
