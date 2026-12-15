package qqcmd

import (
	"strings"
	"testing"
	"unicode/utf8"

	"arris/internal/accounts"
	"arris/internal/flow"
)

// 同名组件分属两个网易账号，第二个账号的手机版、电脑版都要算进去。
func addSecondAccountFlow(fx *fixture) {
	fx.t.Helper()
	fx.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at)
		VALUES (7, 2, '4600000000000000071', '风铃小径', 0, 0)`)
	fx.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at, ever_listed, listed_from_day)
		VALUES (71, 7, 2, 'pe', '4600000000000000071', 'online', 0, 0, 1, '2026-12-07'),
		       (72, 7, 2, 'pc', '4600000000000000072', 'online', 0, 0, 1, '2026-12-07')`)
	fx.row(71, today, 2, 1, 90, 20, at(9, 55).Unix())
	fx.row(72, today, 1, 0, 30, 0, at(9, 25).Unix())
	fx.row(71, today.AddDays(-1), 1, 0, 15, 0, at(1, 0).Unix())
	fx.row(72, today.AddDays(-1), 1, 0, 25, 0, at(1, 0).Unix())
}

func TestFlowByAccount(t *testing.T) {
	fx := newFixture(t)
	addSecondAccountFlow(fx)
	all, own := fx.bound("all"), fx.bound("own")
	want := "今日流水 12-08｜2 个账号合计｜净钻石 930｜订单 14｜退款 2｜截至 09:20｜部分未拉取" +
		nl + "账号 1｜净钻石 830｜订单 11｜退款 1｜截至 09:20｜部分未拉取" +
		nl + "账号 2｜净钻石 100｜订单 3｜退款 1｜截至 09:25"
	for _, q := range []string{"今日流水", "流水 今天"} {
		if got := fx.reply(all, q); got != want {
			t.Errorf("%s：\n%s\n想要：\n%s", q, got, want)
		}
	}
	if got := fx.reply(all, "本期流水"); got != "本期 11-22～12-08｜2 个账号合计｜净钻石 1770｜订单 96｜退款 2｜截至 09:20｜部分未拉取"+
		nl+"账号 1｜净钻石 1630｜订单 91｜退款 1｜截至 09:20｜部分未拉取"+
		nl+"账号 2｜净钻石 140｜订单 5｜退款 1｜截至 09:25" {
		t.Errorf("本期：\n%s", got)
	}
	if got := fx.reply(all, "组件流水 #7"); got != "风铃小径｜12-08｜净钻石 100｜订单 3｜退款 1｜截至 09:25" {
		t.Errorf("组件流水：%s", got)
	}

	// 只能看到一个账号时不多列一遍，也不透露别的账号。能看到两个时，各账号内仍只算可见组件。
	single := "今日流水 12-08｜净钻石 250｜订单 4｜退款 1｜截至 09:20"
	if got := fx.reply(own, "今日流水"); got != single {
		t.Errorf("账号 2 不可见：%s", got)
	}
	fx.exec(`UPDATE components SET owner_member_id = 1 WHERE id = 7`)
	if got := fx.reply(own, "流水 最近2天 按天"); got != "流水 12-07～12-08｜2 个账号合计｜净钻石 420｜订单 12｜退款 2｜截至 09:20"+
		nl+"账号 1｜净钻石 280｜订单 7｜退款 1｜截至 09:20"+
		nl+"账号 2｜净钻石 140｜订单 5｜退款 1｜截至 09:25"+
		nl+"每日合计"+nl+"12-07｜净钻石 70｜订单 5｜退款 0"+nl+"12-08｜净钻石 350｜订单 7｜退款 2" {
		t.Errorf("按天：\n%s", got)
	}
	fx.exec(`UPDATE listings SET skip_sync = 1 WHERE account_id = 2`)
	if got := fx.reply(own, "今日流水"); got != single {
		t.Errorf("账号 2 全部跳过拉取：%s", got)
	}
}

func TestAccountFlowCoverage(t *testing.T) {
	fx := newFixture(t)
	addSecondAccountFlow(fx)
	all := fx.bound("all")
	fx.exec(`DELETE FROM flow_daily WHERE listing_id IN (71,72) AND day = ?`, string(today))
	if got := fx.reply(all, "今日流水"); !strings.HasSuffix(got, nl+"账号 2｜未拉取") {
		t.Errorf("未拉取：%s", got)
	}
	fx.row(71, today, 0, 0, 0, 0, at(9, 45).Unix())
	if got := fx.reply(all, "今日流水"); !strings.HasSuffix(got, nl+"账号 2｜净钻石 0｜订单 0｜退款 0｜截至 09:45｜部分未拉取") {
		t.Errorf("部分未拉取：%s", got)
	}
	fx.exec(`UPDATE listings SET missing_since = ? WHERE id = 72`, at(8, 0).Unix())
	if got := fx.reply(all, "今日流水"); !strings.HasSuffix(got, nl+"账号 2｜净钻石 0｜订单 0｜退款 0｜截至 09:45") {
		t.Errorf("消失的平台不算缺：%s", got)
	}
	// 两个账号在同一天都有争议，合计只报一天。另一天只有账号 1 有争议。
	for _, d := range []struct {
		id  int
		day string
	}{{11, "2026-12-07"}, {71, "2026-12-07"}, {12, "2026-12-06"}} {
		fx.exec(`INSERT INTO flow_disputes (listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds,
			old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds,
			new_refund_diamonds, new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
			VALUES (?, ?, 'shrunk', 'b', 1, 0, 10, 0, 10, 1, 0, 0, 0, 0, 0, 2, 0, 0)`, d.id, d.day)
	}
	got := fx.reply(all, "本期流水")
	if strings.Count(got, "争议 2 天") != 2 || !strings.HasSuffix(got, "争议 1 天") {
		t.Errorf("争议天数：%s", got)
	}
}

func TestAccountFlowCommand(t *testing.T) {
	fx := newFixture(t)
	addSecondAccountFlow(fx)
	all, own, none := fx.bound("all"), fx.bound("own"), fx.bound("none")
	for _, c := range []struct {
		who     Message
		q, want string
	}{
		{all, "账号流水 账号 2", "账号 2｜12-08｜净钻石 100｜订单 3｜退款 1｜截至 09:25"},
		{all, "账号流水#2 本期", "账号 2｜本期 11-22～12-08｜净钻石 140｜订单 5｜退款 1｜截至 09:25"},
		{all, "／账号流水 ＃２ 昨天", "账号 2｜12-07｜净钻石 40｜订单 2｜退款 0"},
		{all, "/账号流水「账号 2」 最近2天 按天", "账号 2｜12-07～12-08｜净钻石 140｜订单 5｜退款 1｜截至 09:25" +
			nl + "12-07｜净钻石 40｜订单 2｜退款 0" + nl + "12-08｜净钻石 100｜订单 3｜退款 1"},
		{own, "账号流水 #1", "账号 1｜12-08｜净钻石 250｜订单 4｜退款 1｜截至 09:20"},
		{own, "账号流水 #2", TextNoAccount},
		{own, "账号流水 账号 2", TextNoAccount},
		{own, "账号流水 不存在", TextNoAccount},
		{none, "账号流水 #1", TextForbidden},
		{fx.sender(), "账号流水 #1", TextNotBound},
		{all, "账号流水", ProblemNoAccount},
		{all, "账号流水 按天", ProblemNoAccount},
		{all, "账号流水 " + strings.Repeat("长", 33), ProblemLongAccount},
		{all, "账号流水 #2 最近15天 按天", ProblemDailyTooLong},
		{all, "账号流水 #2 前3", ProblemExtraArgs},
	} {
		if got := fx.reply(c.who, c.q); got != c.want {
			t.Errorf("%s：%q，想要 %q", c.q, got, c.want)
		}
	}
}

func TestAccountFlowLabelsAndRecognizer(t *testing.T) {
	fx := newFixture(t)
	addSecondAccountFlow(fx)
	all := fx.bound("all")
	r := &fakeRecognizer{cmd: Command{Kind: KindFlow, Span: SpanToday}, ok: true}
	fx.svc.deps.Recognizer = r
	fx.svc.deps.Netease = &fakeAccounts{list: []accounts.Account{
		{ID: 3, Label: "无可见组件"},
		{ID: 2, Label: "星河", Nickname: "开发者昵称", EmailMasked: "x***@example.com"},
		{ID: 1, Label: "private@example.com"},
	}}
	fx.reply(all, "组件流水 风铃小径")
	if got := fx.reply(all, "账号流水 星河"); !strings.HasPrefix(got, "星河｜12-08｜") || r.calls != 0 {
		t.Fatalf("账号查询只在本地处理：%s", got)
	}
	got := fx.ask(all, "今天卖了几单")
	if !got.Recognized || r.calls != 1 || r.last.Prev != nil || strings.Contains(strings.Join(r.components, ","), "星河") {
		t.Fatalf("识别器输入：%+v", r.last)
	}
	if got.Reply != "今日流水 12-08｜2 个账号合计｜净钻石 930｜订单 14｜退款 2｜截至 09:20｜部分未拉取"+
		nl+"星河｜净钻石 100｜订单 3｜退款 1｜截至 09:25"+
		nl+"账号 #1｜净钻石 830｜订单 11｜退款 1｜截至 09:20｜部分未拉取" {
		t.Errorf("按目录顺序，只用可见账号的安全名称：%s", got.Reply)
	}
	r.cmd = Command{Kind: KindAccount, Account: "星河"}
	if got := fx.reply(all, "再查一次"); got != TextUnknown {
		t.Fatalf("不接受模型指定的账号：%s", got)
	}
}

func TestAccountFlowNameCollisions(t *testing.T) {
	fx := newFixture(t)
	addSecondAccountFlow(fx)
	all := fx.bound("all")
	fx.svc.deps.Netease = &fakeAccounts{list: []accounts.Account{
		{ID: 1, Label: "星河"}, {ID: 2, Label: "星\u200b河"},
	}}
	if got := fx.reply(all, "今日流水"); !strings.Contains(got, nl+"账号 #1｜净钻石 830") || !strings.Contains(got, nl+"账号 #2｜净钻石 100") {
		t.Errorf("规整后重名：%s", got)
	}
	if got := fx.reply(all, "账号流水 星河"); got != TextNoAccount {
		t.Errorf("不应随意选中重名账号：%s", got)
	}
	if got := fx.reply(all, "账号流水 #2"); !strings.HasPrefix(got, "账号 #2｜12-08｜净钻石 100") {
		t.Errorf("按编号：%s", got)
	}
	for _, label := range []string{"", "收益 123.45", "https://example.com", "a@example.com", "#2", "账号 #2", "伪造｜订单 1"} {
		if got := accountName(1, label); got != "账号 #1" {
			t.Errorf("账号名 %q 未改用编号：%s", label, got)
		}
	}
}

func TestLongAccountFlowPreservesDailyRows(t *testing.T) {
	line := strings.Repeat("星", 32) + "｜净钻石 310｜订单 10｜退款 1｜截至 09:20"
	daily := strings.Repeat(nl+"12-08｜净钻石 310｜订单 10｜退款 1", MaxDailyDays)
	lines := make([]string, 60)
	for i := range lines {
		lines[i] = line
	}
	got := flowReplyText("流水 11-25～12-08", flow.Totals{}, coverage{}, today, lines, daily)
	shown := strings.Count(got, nl+line)
	if shown == 0 || shown >= len(lines) || utf8.RuneCountInString(got) > 1484 ||
		!strings.Contains(got, line+nl+"另有 "+itoa(int64(len(lines)-shown))+" 个账号未列出") ||
		!strings.HasSuffix(got, nl+"每日合计"+daily) {
		t.Fatalf("账号明细不能截断数字或挤掉日期：%s", got)
	}
}
