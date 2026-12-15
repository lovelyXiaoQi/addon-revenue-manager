package qqcmd

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"
)

// 第二版的字典写法：流水、排行、作品状态和它们的参数；组件流水的时间放宽到全部写法（末尾几个词拼起来是时间的取最长的一段）。
func TestParseV2(t *testing.T) {
	ok := func(c Command) Parsed { return Parsed{Status: Recognized, Command: c} }
	bad := func(k Kind, problem string) Parsed {
		return Parsed{Status: BadArgs, Command: Command{Kind: k}, Problem: problem}
	}
	for _, c := range []struct {
		in   string
		want Parsed
	}{
		{"流水", ok(Command{Kind: KindFlow, Span: SpanToday})},
		{"流水 昨天", ok(Command{Kind: KindFlow, Span: SpanYesterday})},
		{"/流水 上周 按天", ok(Command{Kind: KindFlow, Span: SpanLastWeek, Daily: true})},
		{"流水 按天 最近 7 天", ok(Command{Kind: KindFlow, Span: LastDays(7), Daily: true})},
		{"流水 11月", ok(Command{Kind: KindFlow, Span: "2026-11"})},
		{"流水 12-01 到 12-05", ok(Command{Kind: KindFlow, Span: "2026-12-01~2026-12-05"})},
		{"FLOW 上期", ok(Command{Kind: KindFlow, Span: SpanPrevPeriod})},
		{"流水 明天", bad(KindFlow, ProblemBadSpan)},
		{"流水 最近400天", bad(KindFlow, ProblemLongSpan)},
		{"流水 本期 前3", bad(KindFlow, ProblemExtraArgs)},
		{`流水 "本期"`, bad(KindFlow, ProblemExtraArgs)},
		{"流水怎么样", Parsed{Status: Unknown}}, // 连写的新词不认：像一句话，留给识别器

		{"排行", ok(Command{Kind: KindRank})},
		{"排行 上周 前3 按单数", ok(Command{Kind: KindRank, Span: SpanLastWeek, Top: 3, By: RankByOrders})},
		{"排行榜 前十", ok(Command{Kind: KindRank, Top: 10})},
		{"rank TOP3 按钻石", ok(Command{Kind: KindRank, Top: 3})},
		{"排行 前11", bad(KindRank, ProblemTop)},
		{"排行 前0", bad(KindRank, ProblemTop)},
		{"排行 本期 按天", bad(KindRank, ProblemExtraArgs)},

		{"组件流水 风铃小径 上周", ok(Command{Kind: KindItem, Component: "风铃小径", Span: SpanLastWeek})},
		{"组件流水 月光 工坊 最近 3 天 按天", ok(Command{Kind: KindItem, Component: "月光 工坊", Span: LastDays(3), Daily: true})},
		{"组件流水 雨后 12-01 至 12-05", ok(Command{Kind: KindItem, Component: "雨后", Span: "2026-12-01~2026-12-05"})},
		{"组件流水 雨后 最近400天", bad(KindItem, ProblemLongSpan)},
		{"组件流水 上周", ok(Command{Kind: KindItem, Component: "上周", Span: SpanToday})}, // 只有一个词：是组件名
		{"组件流水 按天", bad(KindItem, ProblemNoComponent)},
		{"组件流水 雨后 前3", bad(KindItem, ProblemExtraArgs)},

		{"作品状态", ok(Command{Kind: KindWorks})},
		{"作品状态 审核中", ok(Command{Kind: KindWorks, Status: "reviewing"})},
		{"作品状态 驳回", ok(Command{Kind: KindWorks, Status: "reject"})},
		{"作品状态 未通过", ok(Command{Kind: KindWorks, Status: "reject"})},
		{"作品状态 自测中", ok(Command{Kind: KindWorks, Status: "self_test"})},
		{"作品状态 已上架", ok(Command{Kind: KindWorks, Status: "online"})},
		{"作品状态 雨后", ok(Command{Kind: KindWorks, Component: "雨后"})},
		{`作品状态 "审核中"`, ok(Command{Kind: KindWorks, Component: "审核中"})}, // 引号里的是组件名
		{"作品状态 月光 工坊", ok(Command{Kind: KindWorks, Component: "月光 工坊"})},
	} {
		if got := Parse(c.in, today); got != c.want {
			t.Errorf("Parse(%q) = %+v, want %+v", c.in, got, c.want)
		}
	}
}

// 任意时间的流水：起止永远写出来；按天的每天一行（全部平台都没拉到的那天只说未拉取），最多 14 天；时间不对的回一句、不查。
// 今日流水、本期流水和流水 今天、流水 本期的回复一样。数字见 helpers_test.go 的世界。
func TestFlowAnyTime(t *testing.T) {
	fx := newFixture(t)
	all, own, none := fx.bound("all"), fx.bound("own"), fx.bound("none")
	for _, c := range []struct {
		who  Message
		text string
		want string
	}{
		{own, "流水 昨天", "流水 12-07｜净钻石 30｜订单 3｜退款 0"},
		{all, "流水 昨天", "流水 12-07｜净钻石 50｜订单 5｜退款 0｜部分未拉取"},
		{own, "流水 上周", "流水 11-30～12-06｜净钻石 210｜订单 21｜退款 0"},
		{own, "流水", "今日流水 12-08｜净钻石 250｜订单 4｜退款 1｜截至 09:20"},
		{own, "流水 本期", "本期 11-22～12-08｜净钻石 730｜订单 52｜退款 1｜截至 09:20"},
		{own, "流水 最近3天 按天", "流水 12-06～12-08｜净钻石 310｜订单 10｜退款 1｜截至 09:20" + nl + "12-06｜净钻石 30｜订单 3｜退款 0" + nl +
			"12-07｜净钻石 30｜订单 3｜退款 0" + nl + "12-08｜净钻石 250｜订单 4｜退款 1"},
		{own, "组件流水 风铃小径 上周", "风铃小径｜11-30～12-06｜净钻石 140｜订单 14｜退款 0"},
		{all, "组件流水 月光 工坊 最近 3 天", "月光 工坊｜12-06～12-08｜净钻石 520｜订单 7｜退款 0｜截至 09:30"},
		{own, "组件流水 风铃小径 上期", "风铃小径｜上期 10-23～11-21｜净钻石 0｜订单 0｜退款 0"},
		{own, "流水 最近15天 按天", ProblemDailyTooLong},
		{own, "流水 2027-01", ProblemFutureSpan},
		{own, "流水 明天", ProblemBadSpan},
		{none, "流水 昨天", TextForbidden},
	} {
		if got := fx.reply(c.who, c.text); got != c.want {
			t.Errorf("%s 问 %q：\n got %q\nwant %q", userOf(fx, c.who), c.text, got, c.want)
		}
	}
	if a, b := fx.reply(own, "今日流水"), fx.reply(own, "流水 今天"); a != b {
		t.Errorf("今日流水 %q 和 流水 今天 %q 应一样", a, b)
	}
	if a, b := fx.reply(own, "本期流水"), fx.reply(own, "流水 这期"); a != b {
		t.Errorf("本期流水 %q 和 流水 这期 %q 应一样", a, b)
	}
	// 一天里全部平台都没拉到：那一行只说未拉取。
	fx.exec(`DELETE FROM flow_daily WHERE day = '2026-12-06' AND listing_id IN (11, 12, 31)`)
	if got := fx.reply(own, "流水 最近3天 按天"); !strings.Contains(got, nl+"12-06｜未拉取"+nl) || !strings.HasPrefix(got, "流水 12-06～12-08｜净钻石 280｜") ||
		!strings.Contains(got, "部分未拉取") {
		t.Errorf("没拉到的那一天：%q", got)
	}
	// 全部平台有一个没拉到：后面加部分未拉取。
	if got := fx.reply(all, "流水 最近2天 按天"); !strings.Contains(got, nl+"12-07｜净钻石 50｜订单 5｜退款 0｜部分未拉取") {
		t.Errorf("部分没拉到的那一天：%q", got)
	}
}

// 排行：可见范围同流水；默认本期（没有本期时本月）、前 5、按净钻石；相同的按另一项、再按组件名；没有流水的组件不列。
func TestRank(t *testing.T) {
	fx := newFixture(t)
	all, own, none := fx.bound("all"), fx.bound("own"), fx.bound("none")
	for _, c := range []struct {
		who  Message
		text string
		want string
	}{
		{all, "排行", "排行 本期 11-22～12-08｜按净钻石｜截至 09:20｜部分未拉取" + nl + "1 月光 工坊｜净钻石 660｜订单 21" + nl +
			"2 风铃小径｜净钻石 570｜订单 36" + nl + "3 雾港｜净钻石 240｜订单 18" + nl + "4 雨后｜净钻石 160｜订单 16"},
		{all, "排行 本期 前2 按单数", "排行 本期 11-22～12-08｜按订单｜截至 09:20｜部分未拉取" + nl + "1 风铃小径｜净钻石 570｜订单 36" + nl +
			"2 月光 工坊｜净钻石 660｜订单 21"},
		// 同分：按另一项，再按组件名。
		{all, "排行 昨天", "排行 12-07｜按净钻石｜部分未拉取" + nl + "1 风铃小径｜净钻石 20｜订单 2" + nl + "2 月光 工坊｜净钻石 10｜订单 1" + nl +
			"3 雨后｜净钻石 10｜订单 1" + nl + "4 雾港｜净钻石 10｜订单 1"},
		// 只能看自己的：只排看得到的。
		{own, "排行", "排行 本期 11-22～12-08｜按净钻石｜截至 09:20" + nl + "1 风铃小径｜净钻石 570｜订单 36" + nl + "2 雨后｜净钻石 160｜订单 16"},
		{own, "排行 2026-10", "排行 10-01～10-31｜按净钻石｜无流水"},
		{none, "排行", TextForbidden},
		{own, "排行 前11", ProblemTop},
	} {
		if got := fx.reply(c.who, c.text); got != c.want {
			t.Errorf("%s 问 %q：\n got %q\nwant %q", userOf(fx, c.who), c.text, got, c.want)
		}
	}
	fx.exec(`DELETE FROM periods WHERE year = 2026 AND month = 12`)
	if got := fx.reply(own, "排行"); got != "排行 12-01～12-08｜按净钻石｜截至 09:20"+nl+"1 风铃小径｜净钻石 390｜订单 18"+nl+"2 雨后｜净钻石 70｜订单 7" {
		t.Errorf("没有本期按本月：%q", got)
	}
}

// worksWorld 给作品状态的测试摆好状态：风铃小径手机版已上架（有上架时间）、电脑版自测中；月光 工坊平台在网易上删掉了；
// 雨后 #3 审核中（有提审时刻）；雨后 #4 审核未通过（有一轮审核记录，带意见原文）；雾港网易上找不到；前置已上架（老数据）。
func worksWorld(t *testing.T) *fixture {
	fx := newFixture(t)
	fx.exec(`UPDATE listings SET status = 'self_test', status_at = ? WHERE id = 12`, at(8, 0).Unix())
	fx.exec(`UPDATE listings SET status = 'reviewing', status_at = ? WHERE id = 31`, at(-48, 0).Unix())
	fx.exec(`UPDATE listings SET status = 'reject', status_at = ? WHERE id = 41`, at(-24, 30).Unix())
	fx.exec(`UPDATE listings SET missing_since = ? WHERE id = 51`, at(-72, 0).Unix())
	fx.exec(`INSERT INTO work_operations (listing_id, account_id, platform, item_id, kind, state, created_at, updated_at)
		VALUES (21, 1, 'pe', '4600000000000000021', 'delete', 'done', 0, 0)`)
	fx.exec(`INSERT INTO review_rounds (listing_id, apply_review_time, status, op_time, op_at, feedback, source, first_seen_at, last_seen_at)
		VALUES (41, '2026-12-06T10:00:00Z', 'reject', 'x', ?, '意见原文-FEEDBACK-不进群', 'notify', 0, ?)`, at(-24, 30).Unix(), at(-24, 30).Unix())
	// 雨后 #3 审核中：作品列表上的提审时刻（UTC 06:00 = 北京 14:00）。风铃小径手机版已上架：网易给了上架时间；status_at 是 0037
	// 给老数据回填的（等于 last_seen_at，是升级那一刻），不能当成进入状态的时刻。前置已上架、没给上架时间，status_at 同样是回填的。
	fx.exec(`UPDATE listings SET apply_review_time = '2026-12-06T06:00:00.000000+00:00' WHERE id = 31`)
	fx.exec(`UPDATE listings SET online_time = '2026-11-20 10:00:00', last_seen_at = ?, status_at = ? WHERE id = 11`, at(4, 10).Unix(), at(4, 10).Unix())
	fx.exec(`UPDATE listings SET online_time = '', last_seen_at = ?, status_at = ? WHERE id = 61`, at(4, 12).Unix(), at(4, 12).Unix())
	return fx
}

// 作品状态：权限是 items.view，看全部组件；不带参数是各状态的组件个数，审核中、未通过再列名字；带状态词是这一状态的组件；带组件是
// 每个平台的状态和确知的时刻——审核中写提审时刻、未通过和审核通过写最近一轮的结果和时刻、已上架写网易给的上架日期，别的不写；
// 不用 status_at（老数据回填的是升级那一刻）；不贴意见原文、不写作品 ID，未通过的说意见在哪一页看；重名回短选项。
func TestWorksStatus(t *testing.T) {
	fx := worksWorld(t)
	admin, all, own, none := fx.bound("admin"), fx.bound("all"), fx.bound("own"), fx.bound("none")
	for _, c := range []struct {
		who  Message
		text string
		want string
	}{
		{admin, "作品状态", "作品状态｜已上架 2／审核中 1／审核未通过 1／自测中 1／网易上找不到 1／作品已在网易删除 1" + nl + "审核中：雨后 #3" + nl +
			"审核未通过：雨后 #4"}, // 重名的加「#编号」
		{admin, "作品状态 审核中", "作品状态 审核中｜1 个｜雨后 #3"},
		{all, "作品状态 已上架", "作品状态 已上架｜2 个｜风铃小径（手机版）／前置"},
		{all, "作品状态 下架", "作品状态 已下架｜无"},
		{all, "作品状态 风铃小径", "风铃小径｜作品状态" + nl + "手机版｜已上架｜上架 2026-11-20" + nl + "电脑版｜自测中"},
		{all, "作品状态 前置", "前置｜作品状态" + nl + "手机版｜已上架"}, // 老数据：status_at 是回填的，不写"自"
		{all, "作品状态 #3", "雨后｜作品状态" + nl + "手机版｜审核中｜提审 12-06 14:00"},
		{all, "作品状态 月光 工坊", "月光 工坊｜作品状态" + nl + "手机版｜作品已在网易删除"},
		{all, "作品状态 雨后", "重名｜1. #3 雨后／2. #4 雨后；回序号选一个，或发「作品状态 #编号」"},
		{all, "2", "雨后｜作品状态" + nl + "手机版｜审核未通过｜最近一轮 审核未通过 12-07 00:30｜" + worksTail},
		{all, "作品状态 纸船", TextNoWorks},
		{own, "作品状态", TextForbidden}, // 成员没有 items.view
		{none, "作品状态 雨后", TextForbidden},
	} {
		got := fx.reply(c.who, c.text)
		if got != c.want {
			t.Errorf("%s 问 %q：\n got %q\nwant %q", userOf(fx, c.who), c.text, got, c.want)
		}
		if strings.Contains(got, "FEEDBACK") || strings.Contains(got, "意见原文") || regexp.MustCompile(`[0-9]{19}`).MatchString(got) {
			t.Errorf("不贴意见原文、不写作品 ID：%q", got)
		}
		if strings.Contains(got, "｜自 ") {
			t.Errorf("不写「自 …」（status_at 不是确知的时刻）：%q", got)
		}
	}
	// 多出来的状态：审核中的超过 5 个时写"等 N 个"；按状态列的最多 10 个。
	for id := 100; id < 111; id++ {
		item := fmt.Sprintf("46%017d", id)
		fx.exec(`INSERT INTO components (id, account_id, item_id, name, created_at, updated_at) VALUES (?, 1, ?, ?, 0, 0)`, id, item,
			fmt.Sprintf("组件%d", id))
		fx.exec(`INSERT INTO listings (id, component_id, account_id, platform, item_id, status, first_seen_at, last_seen_at, ever_listed)
			VALUES (?, ?, 1, 'pe', ?, 'reviewing', 0, 0, 0)`, id*10, id, item)
	}
	if got := fx.reply(admin, "作品状态"); !strings.Contains(got, nl+"审核中：雨后 #3、组件100、组件101、组件102、组件103 等 12 个") {
		t.Errorf("等 N 个：%q", got)
	}
	if got := fx.reply(admin, "作品状态 审核中"); !strings.HasPrefix(got, "作品状态 审核中｜12 个｜雨后 #3／组件100／") || !strings.HasSuffix(got, "／组件108…") {
		t.Errorf("最多 10 个：%q", got)
	}
}

// 状态的叫法和网页一致：对照网页组件页的那张表（component-model.ts 的 STATUS），也写死几条；未通过时指的那一页是组件详情的「发布」。
func TestWorksLabelsMatchWeb(t *testing.T) {
	for key, want := range map[string]string{"online": "已上架", "reviewing": "审核中", "reject": "审核未通过", "self_test": "自测中",
		"accept": "审核通过，待上架", "init": "未提审"} {
		if worksLabels[key] != want {
			t.Errorf("%s：%q，want %q", key, worksLabels[key], want)
		}
	}
	src, err := os.ReadFile(filepath.Join("..", "..", "web", "src", "pages", "components", "component-model.ts"))
	if err != nil {
		t.Skip("没有前端源码：", err)
	}
	block := regexp.MustCompile(`(?s)const STATUS: Record<string, Hint> = \{(.*?)\n\}`).FindStringSubmatch(string(src))
	if block == nil {
		t.Fatal("网页里找不到状态表 STATUS")
	}
	entries := regexp.MustCompile(`(\w+): \{ tone: '\w+', label: '([^']+)' \}`).FindAllStringSubmatch(block[1], -1)
	if len(entries) != len(worksLabels) {
		t.Fatalf("网页 %d 种、这里 %d 种", len(entries), len(worksLabels))
	}
	for i, e := range entries {
		if worksLabels[e[1]] != e[2] || worksOrder[i] != e[1] {
			t.Errorf("%s：网页 %q（第 %d 个），这里 %q（第 %d 个是 %s）", e[1], e[2], i, worksLabels[e[1]], i, worksOrder[i])
		}
	}
	for _, want := range []string{`'作品已在网易删除'`, `'网易上找不到'`, `'状态未知'`, `{ value: 'release', label: '发布' }`} {
		if !strings.Contains(string(src), want) {
			t.Errorf("网页里找不到 %s", want)
		}
	}
}

// 追问：重名短选项之后同一个人 5 分钟内回「1」「2」「第一个」就选中、照原指令执行；序号越界回一句；过了 5 分钟、换了人、换了群都不算。
func TestFollowupPicks(t *testing.T) {
	fx := newFixture(t)
	all := fx.bound("all")
	if got := fx.reply(all, "组件流水 雨后 本期"); !strings.HasPrefix(got, "重名｜1. #3 雨后／2. #4 雨后") {
		t.Fatalf("%q", got)
	}
	if got := fx.reply(all, "2"); got != "雨后｜本期 11-22～12-08｜未拉取" {
		t.Fatalf("选第 2 个（照原指令的本期）：%q", got)
	}
	fx.reply(all, "组件流水 雨后")
	if got := fx.reply(all, "第一个"); !strings.HasPrefix(got, "雨后｜12-08｜净钻石 0｜") {
		t.Fatalf("第一个：%q", got)
	}
	fx.reply(all, "组件流水 雨后")
	if got := fx.ask(all, "4"); got.Reply != pickProblem(2) || got.Outcome != OutcomeBadArgs {
		t.Fatalf("越界：%+v", got)
	}
	fx.clock.Advance(13 * time.Second)
	// 别人、别的群：不算。
	other := fx.bound("admin")
	if got := fx.reply(other, "1"); got != TextUnknown {
		t.Fatalf("别人：%q", got)
	}
	elsewhere := all
	elsewhere.GroupID = "g2"
	fx.exec(`INSERT INTO qq_bindings (app_id, scene, group_id, openid, user_id, nickname, created_at) VALUES (?, ?, 'g2', ?, ?, '', 0)`,
		all.AppID, all.Scene, all.SenderID, fx.users["all"])
	if got := fx.reply(elsewhere, "1"); got != TextUnknown {
		t.Fatalf("别的群：%q", got)
	}
	// 5 分钟到期。
	fx.reply(all, "组件流水 雨后")
	fx.clock.Advance(FollowupTTL)
	if got := fx.reply(all, "1"); got != TextUnknown {
		t.Fatalf("过了 5 分钟：%q", got)
	}
	// 作品状态的重名一样。
	fx.reply(all, "作品状态 雨后")
	if got := fx.reply(all, "1"); !strings.HasPrefix(got, "雨后｜作品状态"+nl+"手机版｜已上架") {
		t.Fatalf("作品状态选第 1 个：%q", got)
	}
}

// 追问交给识别器：上一条（结构，不是原话）一起给它；组件换成名字，此刻看不到的去掉；今日流水、本期流水写成流水加 today、period；
// 5 分钟到期、换了人就没有；识别器给的组件名就是上一条那个重名组件的名字时用上一条的编号。
func TestFollowupGoesToRecognizer(t *testing.T) {
	fx := newFixture(t)
	r := &fakeRecognizer{ok: false}
	fx.svc.deps.Recognizer = r
	own, all := fx.bound("own"), fx.bound("all")

	fx.reply(own, "那本月呢")
	if r.last.Prev != nil || r.last.Today != today || r.last.Text != "那本月呢" {
		t.Fatalf("没有上一条：%+v", r.last)
	}
	fx.reply(own, "组件流水 风铃小径 上周")
	fx.reply(own, "那本月呢")
	if p := r.last.Prev; p == nil || *p != (Command{Kind: KindItem, Component: "风铃小径", Span: SpanLastWeek}) {
		t.Fatalf("上一条：%+v", p)
	}
	fx.reply(own, "今日流水")
	fx.reply(own, "那上周呢")
	if p := r.last.Prev; p == nil || *p != (Command{Kind: KindFlow, Span: SpanToday}) {
		t.Fatalf("今日流水写成流水加 today：%+v", p)
	}
	fx.reply(all, "随便问点")
	if r.last.Prev != nil {
		t.Fatalf("别人的上一条不能用：%+v", r.last.Prev)
	}
	fx.clock.Advance(FollowupTTL)
	fx.reply(own, "那上周呢")
	if r.last.Prev != nil {
		t.Fatalf("过了 5 分钟：%+v", r.last.Prev)
	}

	// 上一条的组件此刻看不到了：去掉组件。
	fx.reply(all, "组件流水 雾港 上周")
	fx.exec(`INSERT INTO user_permissions (user_id, node) VALUES (?, '-income.view.all'), (?, 'income.view.own'), (?, '-items.view')`,
		fx.users["all"], fx.users["all"], fx.users["all"])
	fx.reply(all, "那本月呢")
	if p := r.last.Prev; p == nil || p.Component != "" || p.Kind != KindItem || p.Span != SpanLastWeek {
		t.Fatalf("看不到的组件应去掉：%+v", p)
	}

	// 重名的组件：先选中 #4，识别器给的名字就是"雨后"时用 #4，不再回短选项。
	admin := fx.bound("admin")
	fx.reply(admin, "组件流水 雨后")
	fx.reply(admin, "2")
	r.ok, r.cmd = true, Command{Kind: KindItem, Component: "雨后", Span: SpanLastWeek}
	if got := fx.reply(admin, "那上周呢"); got != "雨后｜11-30～12-06｜未拉取" {
		t.Fatalf("沿用上一条的编号：%q", got)
	}
	if p := r.last.Prev; p == nil || p.Component != "雨后" {
		t.Fatalf("交给识别器的是名字：%+v", p)
	}
}

// 识别器给的新种类同样过 check：参数不合规则的当作不认识；时间在将来这类要按今天算的，回参数不对的那一句。
func TestRecognizerV2Checks(t *testing.T) {
	fx := newFixture(t)
	r := &fakeRecognizer{ok: true}
	fx.svc.deps.Recognizer = r
	own, admin := fx.bound("own"), fx.bound("admin")
	for _, c := range []struct {
		cmd  Command
		want string
	}{
		{Command{Kind: KindRank, Top: 11}, TextUnknown},
		{Command{Kind: KindWorks, Component: "雨后", Status: "reject"}, TextUnknown},
		{Command{Kind: KindWorks, Status: "lost"}, TextUnknown},
		{Command{Kind: KindFlow, Span: "2026-13"}, TextUnknown},
		{Command{Kind: KindFlow, Span: "下周"}, TextUnknown},
		{Command{Kind: KindItem, Span: SpanToday}, TextUnknown},
		{Command{Kind: KindFlow, Span: "2027-01"}, ProblemFutureSpan},
		{Command{Kind: KindFlow, Span: SpanYesterday}, "流水 12-07｜净钻石 30｜订单 3｜退款 0"},
		{Command{Kind: KindRank, Span: SpanYesterday, Top: 1}, "排行 12-07｜按净钻石" + nl + "1 风铃小径｜净钻石 20｜订单 2"},
		{Command{Kind: KindWorks}, TextForbidden},
	} {
		r.cmd = c.cmd
		if got := fx.reply(own, "随便说一句"); got != c.want {
			t.Errorf("%+v：%q，want %q", c.cmd, got, c.want)
		}
	}
	r.cmd = Command{Kind: KindWorks, Status: "reviewing"}
	if got := fx.reply(admin, "有几个在审核"); got != "作品状态 审核中｜无" {
		t.Errorf("作品状态：%q", got)
	}
	// 交给识别器的组件：有 items.view 的看全部组件（作品状态问得到的），只能看自己流水的只有看得到的。
	if strings.Join(r.components, ",") != "风铃小径,月光 工坊,雨后,雨后,雾港,前置" {
		t.Errorf("有 items.view：%v", r.components)
	}
	fx.reply(own, "随便说一句")
	if strings.Join(r.components, ",") != "风铃小径,雨后" {
		t.Errorf("只能看自己的：%v", r.components)
	}
}

// 追问记的人数有上限：超了先丢最旧的。
func TestFollowupCap(t *testing.T) {
	f := newFollowups()
	base := at(10, 0)
	for i := 0; i <= maxFollowups; i++ {
		f.put(string(rune(0x4e00+i)), followup{cmd: Command{Kind: KindFlow}, at: base.Add(time.Duration(i) * time.Millisecond)})
	}
	if len(f.m) != maxFollowups {
		t.Fatalf("%d", len(f.m))
	}
	if _, ok := f.get(string(rune(0x4e00)), base); ok {
		t.Fatal("最旧的应已丢掉")
	}
	if _, ok := f.get(string(rune(0x4e00+maxFollowups)), base.Add(time.Second)); !ok {
		t.Fatal("最新的应在")
	}
}

// 帮助（第二版）：按权限列出能用的指令（带参数的写法），能查流水的再写时间的写法；识别器在用时再写一句直接问的例子。两三行。
func TestHelpV2(t *testing.T) {
	fx := newFixture(t)
	r := &switchedRecognizer{fakeRecognizer: &fakeRecognizer{}}
	fx.svc.deps.Recognizer = r
	own, all, none := fx.bound("own"), fx.bound("all"), fx.bound("none")
	want := "可用指令｜今日流水／本期流水／流水 时间／账号流水 账号名 时间／组件流水 组件 时间／排行 时间 前N" + nl + TextHelpSpans
	if got := fx.reply(own, "帮助"); got != want {
		t.Fatalf("识别器不在用：%q", got)
	}
	r.active = true
	if got := fx.reply(own, "帮助"); got != want+nl+TextHelpAsk {
		t.Fatalf("识别器在用：%q", got)
	}
	if got := fx.reply(all, "帮助"); !strings.Contains(got, "／作品状态 组件或状态／待处理事项／拉取状态"+nl) ||
		strings.Count(got, nl) != 2 {
		t.Fatalf("财务：%q", got)
	}
	if got := fx.reply(none, "帮助"); got != TextNoCommands {
		t.Fatalf("没有权限：%q", got)
	}
	if r.calls != 0 {
		t.Fatal("帮助不问识别器")
	}
}
