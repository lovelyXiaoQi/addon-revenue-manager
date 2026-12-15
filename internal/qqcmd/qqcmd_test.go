package qqcmd

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"arris/internal/notify"
)

// 每条指令在"能看全部"（all）、"只能看自己的"（own）、"没有对应权限"（none）三种人下的回复。数字见 helpers_test.go 的世界。
func TestCommandsByPermission(t *testing.T) {
	fx := newFixture(t)
	all, own, none := fx.bound("all"), fx.bound("own"), fx.bound("none")
	for _, c := range []struct {
		who  Message
		text string
		want string
	}{
		{all, "今日流水", "今日流水 12-08｜净钻石 830｜订单 11｜退款 1｜截至 09:20｜部分未拉取"},
		{own, "今日流水", "今日流水 12-08｜净钻石 250｜订单 4｜退款 1｜截至 09:20"},
		{none, "今日流水", TextForbidden},

		{all, "本期流水", "本期 11-22～12-08｜净钻石 1630｜订单 91｜退款 1｜截至 09:20｜部分未拉取"},
		{own, "本期流水", "本期 11-22～12-08｜净钻石 730｜订单 52｜退款 1｜截至 09:20"},
		{none, "本期流水", TextForbidden},

		{all, "组件流水 风铃小径", "风铃小径｜12-08｜净钻石 250｜订单 4｜退款 1｜截至 09:20"},
		{own, "组件流水 风铃小径 本期", "风铃小径｜本期 11-22～12-08｜净钻石 570｜订单 36｜退款 1｜截至 09:20"}, // 本期带上"本期"（第二版）
		{none, "组件流水 风铃小径", TextForbidden},
		{all, "组件流水 雾港", "雾港｜12-08｜净钻石 80｜订单 2｜退款 0｜截至 09:35"},
		{own, "组件流水 雾港", TextNoItem},
		{all, `组件流水 "月光 工坊" 本期`, "月光 工坊｜本期 11-22～12-08｜净钻石 660｜订单 21｜退款 0｜截至 09:30"},
		{all, "组件流水 月光　工坊", "月光 工坊｜12-08｜净钻石 500｜订单 5｜退款 0｜截至 09:30"},
		{all, "组件流水 4600000000000000012", "风铃小径｜12-08｜净钻石 250｜订单 4｜退款 1｜截至 09:20"},
		{all, "组件流水 雨后", "重名｜1. #3 雨后／2. #4 雨后；回序号选一个，或发「组件流水 #编号」"}, // 回序号就选中（见追问的测试）
		{own, "组件流水 雨后", "雨后｜12-08｜净钻石 0｜订单 0｜退款 0｜截至 09:40"},        // 拉到了，是 0
		{all, "组件流水 #4", "雨后｜12-08｜未拉取"},                             // 一行都没拉到
		{all, "组件流水 前置", TextNoItem},                                 // 只有跳过拉取的平台：同 /api/flow/*，不算

		{all, "待处理事项", "待处理｜登录失效 1｜拉取失败 1"}, // 到账未录不在群里说（只提醒网易出了新的结算单），总览里照旧
		{own, "待处理事项", TextForbidden},
		{none, "待处理事项", TextForbidden},

		{all, "拉取状态", "拉取｜最近成功 09:50｜截至 12-07 23:00｜失败 1 项｜缺口 2 项｜未拉过 1 项"},
		{own, "拉取状态", TextForbidden},
		{none, "拉取状态", TextForbidden},

		{all, "帮助", "可用指令｜今日流水／本期流水／流水 时间／账号流水 账号名 时间／组件流水 组件 时间／排行 时间 前N／作品状态 组件或状态／待处理事项／拉取状态" +
			nl + TextHelpSpans},
		{own, "帮助", "可用指令｜今日流水／本期流水／流水 时间／账号流水 账号名 时间／组件流水 组件 时间／排行 时间 前N" + nl + TextHelpSpans},
		{none, "帮助", TextNoCommands},

		{all, "今日流水 本期", ProblemExtraArgs},
		{own, "随便说点什么", TextUnknown},
	} {
		if got := fx.reply(c.who, c.text); got != c.want {
			t.Errorf("%s 问 %q：\n got %q\nwant %q", userOf(fx, c.who), c.text, got, c.want)
		}
	}

	// 管理员多看到没设分成的组件；通知后台连续出程序错误时，有 settings.notify 的人多看到一类。
	admin := fx.bound("admin")
	if got := fx.reply(admin, "待处理事项"); got != "待处理｜登录失效 1｜拉取失败 1｜未设分成 5" {
		t.Errorf("管理员：%q", got)
	}
	fx.faults = []notify.Fault{{Where: "读网易：看站内消息", Count: 3, Since: 1}}
	if got := fx.reply(admin, "待处理事项"); !strings.HasSuffix(got, "｜程序错误 1") {
		t.Errorf("程序错误：%q", got)
	}
}

func userOf(fx *fixture, m Message) string {
	var name string
	_ = fx.conn.QueryRow(`SELECT u.username FROM qq_bindings b JOIN users u ON u.id = b.user_id WHERE b.openid = ?`, m.SenderID).Scan(&name)
	return name
}

// 不可见的组件和不存在的组件回同一句，结果代号也相同；重名最多列 3 个可见的，看不到的不列。
func TestInvisibleAndMissingLookTheSame(t *testing.T) {
	fx := newFixture(t)
	own := fx.bound("own")
	a, b := fx.ask(own, "组件流水 雾港"), fx.ask(own, "组件流水 纸船")
	if a.Reply != TextNoItem || a != b {
		t.Fatalf("不可见 %+v、不存在 %+v 应完全一样", a, b)
	}
	fx.clock.Advance(time.Minute)
	if c := fx.ask(own, "组件流水 #5"); c.Reply != TextNoItem || c.Outcome != a.Outcome {
		t.Fatalf("按编号问不可见的：%+v", c)
	}
	// 再加三个叫"雨后"的：能看全部的最多列 3 个；只能看自己的只看到自己那一个。
	fx.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES
		(7, 2, '4600000000000000071', '雨后', 0, 0), (8, 2, '4600000000000000081', '雨后', 0, 0)`)
	fx.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at, ever_listed)
		VALUES (71, 7, 2, 'pe', '4600000000000000071', 'online', 0, 0, 1), (81, 8, 2, 'pe', '4600000000000000081', 'online', 0, 0, 1)`)
	all := fx.bound("all")
	if got := fx.reply(all, "组件流水 雨后"); got != "重名｜1. #3 雨后／2. #4 雨后／3. #7 雨后；回序号选一个，或发「组件流水 #编号」" {
		t.Fatalf("重名：%q", got)
	}
	if got := fx.reply(own, "组件流水 雨后"); !strings.HasPrefix(got, "雨后｜12-08｜") {
		t.Fatalf("只能看自己的：%q", got)
	}
	// 没有任何能看的组件（只有 .own、没绑定成员、没有授权）：今日流水也只说无可见流水。
	fx.user("lonely", userSpec{nodes: []string{"income.view.own"}})
	if got := fx.reply(fx.bound("lonely"), "今日流水"); got != "今日流水 12-08｜"+TextNoVisible {
		t.Fatalf("什么都看不到：%q", got)
	}
}

// 今天还没拉过的只说"未拉取"，拉到了是 0 照写 0；没建本期回"本期未建立"，不建期。
func TestNotFetchedIsNotZero(t *testing.T) {
	fx := newFixture(t)
	fx.exec(`DELETE FROM flow_daily WHERE day = ?`, string(today))
	own := fx.bound("own")
	if got := fx.reply(own, "今日流水"); got != "今日流水 12-08｜未拉取" {
		t.Fatalf("今天还没拉：%q", got)
	}
	if got := fx.reply(own, "本期流水"); got != "本期 11-22～12-08｜净钻石 480｜订单 48｜退款 0｜部分未拉取" {
		t.Fatalf("本期、今天还没拉：%q", got)
	}
	for _, id := range []int64{11, 12, 31} {
		fx.row(id, today, 0, 0, 0, 0, at(9, 5).Unix())
	}
	if got := fx.reply(own, "今日流水"); got != "今日流水 12-08｜净钻石 0｜订单 0｜退款 0｜截至 09:05" {
		t.Fatalf("拉到了是 0：%q", got)
	}
	fx.exec(`DELETE FROM periods WHERE year = 2026 AND month = 12`)
	if got := fx.reply(own, "本期流水"); got != TextNoPeriod {
		t.Fatalf("没建本期：%q", got)
	}
	if got := fx.reply(own, "组件流水 风铃小径 本期"); got != TextNoPeriod {
		t.Fatalf("组件、没建本期：%q", got)
	}
	if n := fx.count(`SELECT COUNT(*) FROM periods WHERE year = 2026 AND month = 12`); n != 0 {
		t.Fatal("查询不该建期")
	}
}

// 争议日只算争议；已经从网易作品列表消失的，消失那天以后没拉到的不算缺。
func TestCoverageNotes(t *testing.T) {
	fx := newFixture(t)
	fx.exec(`UPDATE flow_daily SET fetched_at = 0 WHERE listing_id = 11 AND day = '2026-12-01'`)
	fx.exec(`INSERT INTO flow_disputes (listing_id, day, kind, batch, old_order_count, old_refund_count, old_gross_diamonds,
		old_refund_diamonds, old_net_diamonds, old_fetched_at, new_order_count, new_refund_count, new_gross_diamonds,
		new_refund_diamonds, new_net_diamonds, new_fetched_at, first_seen_at, last_seen_at)
		VALUES (11, '2026-12-01', 'shrunk', 'b', 1, 0, 10, 0, 10, 1, 0, 0, 0, 0, 0, 2, 0, 0)`)
	own := fx.bound("own")
	if got := fx.reply(own, "本期流水"); got != "本期 11-22～12-08｜净钻石 730｜订单 52｜退款 1｜截至 09:20｜争议 1 天" {
		t.Fatalf("争议：%q", got)
	}
	all := fx.bound("all")
	fx.exec(`UPDATE listings SET missing_since = ? WHERE id = 41`, at(-24*30, 0).Unix()) // 11-08 起看不到了
	if got := fx.reply(all, "今日流水"); got != "今日流水 12-08｜净钻石 830｜订单 11｜退款 1｜截至 09:20" {
		t.Fatalf("消失的不算缺：%q", got)
	}
}

// 没绑定的人只能用帮助和绑定；机器人自己的消息、不是群的消息不处理。
func TestUnboundAndIgnored(t *testing.T) {
	fx := newFixture(t)
	m := fx.sender()
	if got := fx.ask(m, "帮助"); got.Reply != TextHelpNotBound || got.UserID != 0 {
		t.Fatalf("没绑定的帮助：%+v", got)
	}
	for _, text := range []string{"今日流水", "待处理事项", "随便说点", "组件流水 风铃小径"} {
		fx.clock.Advance(13 * time.Second)
		if got := fx.ask(m, text); got.Reply != TextNotBound || got.Outcome != OutcomeNotBound {
			t.Fatalf("没绑定问 %q：%+v", text, got)
		}
	}
	bot := fx.bound("all")
	bot.FromBot = true
	if got := fx.ask(bot, "今日流水"); got.Reply != "" || got.Outcome != OutcomeIgnored {
		t.Fatalf("机器人的消息：%+v", got)
	}
	c2c := fx.bound("own")
	c2c.Scene = SceneC2C
	if got := fx.ask(c2c, "今日流水"); got.Reply != "" || got.Outcome != OutcomeIgnored {
		t.Fatalf("单聊：%+v", got)
	}
}

// 账号停用、要改初始密码、该设置双因素身份认证而没设的：下一条消息起就是"账号不可用"（每条都重读账号）；撤掉权限立刻生效。
func TestAccountStateTakesEffectImmediately(t *testing.T) {
	fx := newFixture(t)
	all, own := fx.bound("all"), fx.bound("own")
	if got := fx.reply(own, "今日流水"); !strings.HasPrefix(got, "今日流水 12-08｜净钻石") {
		t.Fatalf("停用之前：%q", got)
	}
	fx.exec(`UPDATE users SET is_active = 0 WHERE id = ?`, fx.users["own"])
	for _, text := range []string{"今日流水", "帮助", "随便说点"} {
		if got := fx.ask(own, text); got.Reply != TextUnusable || got.Outcome != OutcomeUnusable || got.UserID != fx.users["own"] {
			t.Fatalf("停用之后问 %q：%+v", text, got)
		}
		fx.clock.Advance(13 * time.Second)
	}
	fx.exec(`UPDATE users SET totp_secret_enc = NULL WHERE id = ?`, fx.users["all"])
	if got := fx.reply(all, "今日流水"); got != TextUnusable {
		t.Fatalf("持有特权节点却没设置双因素身份认证：%q", got)
	}
	fx.exec(`UPDATE users SET totp_secret_enc = 'enc', must_change_password = 1 WHERE id = ?`, fx.users["all"])
	if got := fx.reply(all, "今日流水"); got != TextUnusable {
		t.Fatalf("要改初始密码：%q", got)
	}
	fx.exec(`UPDATE users SET must_change_password = 0 WHERE id = ?`, fx.users["all"])
	fx.exec(`INSERT INTO user_permissions (user_id, node) VALUES (?, '-sync.manage')`, fx.users["all"])
	if got := fx.reply(all, "拉取状态"); got != TextForbidden {
		t.Fatalf("否定了 sync.manage：%q", got)
	}
}

// 每人每分钟 5 条、每群每分钟 20 条：超了只回一次固定短句，之后静默到窗口过去。
func TestRateLimits(t *testing.T) {
	fx := newFixture(t)
	m := fx.bound("own")
	m.At = at(10, 0)
	for i := range PerSenderPerMinute {
		if got := fx.ask(m, "帮助"); got.Outcome != OutcomeOK {
			t.Fatalf("第 %d 条：%+v", i+1, got)
		}
		m.At = m.At.Add(time.Second)
	}
	if got := fx.ask(m, "帮助"); got.Reply != TextRateLimited || got.Outcome != OutcomeRateLimited {
		t.Fatalf("超了第一次：%+v", got)
	}
	for range 3 {
		if got := fx.ask(m, "今日流水"); got.Reply != "" || got.Outcome != OutcomeThrottled {
			t.Fatalf("之后静默：%+v", got)
		}
	}
	other := fx.bound("all") // 别人不受影响
	other.At = m.At
	if got := fx.ask(other, "帮助"); got.Outcome != OutcomeOK {
		t.Fatalf("别人：%+v", got)
	}
	m.At = at(10, 1) // 第一条过了窗口
	if got := fx.ask(m, "帮助"); got.Outcome != OutcomeOK {
		t.Fatalf("窗口过去之后：%+v", got)
	}

	// 一个群：20 条以内各人照常，第 21 条回一次，再往后静默——换人也一样。
	fx2 := newFixture(t)
	now := at(11, 0)
	n := 0
	for n < PerGroupPerMinute {
		s := fx2.sender()
		for range 4 {
			s.At = now
			if got := fx2.ask(s, "帮助"); got.Outcome != OutcomeOK {
				t.Fatalf("群里第 %d 条：%+v", n+1, got)
			}
			n++
		}
	}
	late := fx2.sender()
	late.At = now
	if got := fx2.ask(late, "帮助"); got.Reply != TextRateLimited {
		t.Fatalf("群里超了：%+v", got)
	}
	late2 := fx2.sender()
	late2.At = now
	if got := fx2.ask(late2, "帮助"); got.Reply != "" || got.Outcome != OutcomeThrottled {
		t.Fatalf("群里超了之后：%+v", got)
	}
	late2.At = now.Add(rateWindow + time.Second)
	if got := fx2.ask(late2, "帮助"); got.Outcome != OutcomeOK {
		t.Fatalf("群的窗口过去之后：%+v", got)
	}
	// 另一个群不受影响。
	elsewhere := fx2.sender()
	elsewhere.GroupID, elsewhere.At = "g2", now
	if got := fx2.ask(elsewhere, "帮助"); got.Outcome != OutcomeOK {
		t.Fatalf("另一个群：%+v", got)
	}
}

// 识别器的口子：字典认不出、发问人已绑定且可用时才问它；它给的指令照样过校验和权限；绑定不受理；出错按不认识回答。
func TestRecognizerGoesThroughTheSameChecks(t *testing.T) {
	fx := newFixture(t)
	r := &fakeRecognizer{}
	fx.svc.deps.Recognizer = r
	own, none := fx.bound("own"), fx.bound("none")

	r.cmd, r.ok = Command{Kind: KindItem, Component: "雾港"}, true
	if got := fx.ask(own, "雾港这期卖了几单"); got.Reply != TextNoItem || !got.Recognized || got.Command != KindItem {
		t.Fatalf("识别出看不到的组件：%+v", got)
	}
	if strings.Join(r.components, ",") != "风铃小径,雨后" {
		t.Fatalf("交给识别器的应只有能看到的组件名：%v", r.components)
	}
	fx.clock.Advance(13 * time.Second)
	r.cmd = Command{Kind: KindItem, Component: "风铃小径", Span: SpanPeriod}
	if got := fx.reply(own, "风铃这期怎么样"); got != "风铃小径｜本期 11-22～12-08｜净钻石 570｜订单 36｜退款 1｜截至 09:20" {
		t.Fatalf("识别出能看的组件：%q", got)
	}
	r.cmd = Command{Kind: KindSync}
	if got := fx.ask(own, "同步到几点了"); got.Reply != TextForbidden || !got.Recognized {
		t.Fatalf("识别出没权限的指令：%+v", got)
	}
	fx.clock.Advance(13 * time.Second)
	if got := fx.ask(none, "今天卖了多少"); got.Reply != TextForbidden {
		t.Fatalf("没有流水权限的人：%+v", got)
	}
	if len(r.components) != 0 {
		t.Fatalf("没有流水权限的人不该给出组件名：%v", r.components)
	}
	fx.clock.Advance(13 * time.Second)
	r.cmd = Command{Kind: KindBind, Code: "12345678"}
	if got := fx.reply(own, "帮我绑一下"); got != TextUnknown {
		t.Fatalf("识别器给的绑定不受理：%q", got)
	}
	r.cmd = Command{Kind: KindItem, Component: "  "}
	if got := fx.reply(own, "那个卖得咋样"); got != TextUnknown {
		t.Fatalf("参数不合规则的当作不认识：%q", got)
	}
	r.ok = false
	if got := fx.reply(own, "明天会下雨吗"); got != TextUnknown {
		t.Fatalf("都不是：%q", got)
	}

	calls := r.calls
	r.cmd, r.ok = Command{Kind: KindSync}, true
	fx.reply(own, "今日流水")           // 字典认得：不问
	fx.reply(own, "今日流水 多余")        // 认得、参数不对：不问
	fx.reply(fx.sender(), "随便说点什么") // 没绑定：不问
	if r.calls != calls {
		t.Fatalf("不该问识别器：%d → %d", calls, r.calls)
	}

	r.err = errBoom
	res, err := fx.svc.Handle(fx.ctx, Message{AppID: own.AppID, Scene: own.Scene, GroupID: own.GroupID, SenderID: own.SenderID,
		Text: "说点别的", At: fx.clock.Now()})
	if err == nil || res.Reply != TextUnknown || res.Outcome != OutcomeRecognizerError {
		t.Fatalf("识别器出错：%+v %v", res, err)
	}
	// 识别器此刻用不了（模型服务超时、限流……）：回"识别暂不可用"，不是"未知指令"；照样不带金额、err 只给调用方记日志。
	r.err = fmt.Errorf("模型服务超时：%w", ErrRecognizerUnavailable)
	res, err = fx.svc.Handle(fx.ctx, Message{AppID: own.AppID, Scene: own.Scene, GroupID: own.GroupID, SenderID: own.SenderID,
		Text: "说点别的", At: fx.clock.Now().Add(time.Minute)})
	if !errors.Is(err, ErrRecognizerUnavailable) || res.Reply != TextUnavailable || res.Outcome != OutcomeRecognizerError || res.Recognized {
		t.Fatalf("识别器用不了：%+v %v", res, err)
	}
}

// switchedRecognizer 是会说自己在不在用的识别器（RecognizerActivity），记下被问了几次。
type switchedRecognizer struct {
	*fakeRecognizer
	active bool
	checks int
}

func (r *switchedRecognizer) Active(context.Context) bool {
	r.checks++
	return r.active
}

// 识别器说自己此刻不在用：字典认不出来的直接按不认识回答，不调用它（也就不为它查可见组件）；字典认得的不问它在不在用；
// 在用时照常调用。
func TestInactiveRecognizerIsSkipped(t *testing.T) {
	fx := newFixture(t)
	r := &switchedRecognizer{fakeRecognizer: &fakeRecognizer{cmd: Command{Kind: KindToday}, ok: true}}
	fx.svc.deps.Recognizer = r
	own := fx.bound("own")
	if got := fx.ask(own, "今儿卖了几单"); got.Reply != TextUnknown || got.Recognized || got.Outcome != OutcomeUnknown || r.calls != 0 ||
		r.checks != 1 {
		t.Fatalf("不在用：%+v，调用 %d 次、问了 %d 次", got, r.calls, r.checks)
	}
	fx.clock.Advance(13 * time.Second)
	fx.reply(own, "今日流水")
	fx.reply(fx.sender(), "随便说点什么") // 没绑定
	if r.checks != 1 {
		t.Fatalf("字典认得的、没绑定的不该问：%d", r.checks)
	}
	r.active = true
	if got := fx.ask(own, "今儿卖了几单"); !got.Recognized || got.Command != KindToday || r.calls != 1 || r.checks != 2 {
		t.Fatalf("在用：%+v，调用 %d 次", got, r.calls)
	}
}
