package notify

import (
	"strings"
	"testing"
	"time"

	"arris/internal/bjtime"
	"arris/internal/netease"
)

// 每一种通知都排得出来：标题、每件事一行（整行逐字核对）、链接；没有对外地址就不带链接。只写事实：没有"该做什么"，
// 没有"请……""可以……""多半是……"这类指导和解释。
func TestRenderEveryKind(t *testing.T) {
	since := time.Date(2027, 1, 15, 15, 4, 0, 0, bjtime.Zone).Unix()
	days := -6
	cases := []struct {
		kind  string
		item  Item
		title string
		line  string
		link  string
	}{
		{KindAccountExpired, Item{AccountID: 1, AccountLabel: "账号 1", Reason: "网易登录已失效", Since: since},
			"网易账号登录已失效", "账号 1：网易登录已失效（01-15 15:04）", "/system/accounts"},
		{KindAccountReloginFailed, Item{AccountID: 1, AccountLabel: "账号 1", Reason: "自动重新登录失败：网易账号或密码错误"},
			"网易账号自动重新登录失败", "账号 1：自动重新登录失败：网易账号或密码错误", "/system/accounts"},
		{KindAccountError, Item{AccountID: 1, AccountLabel: "账号 1", Reason: "HTTP 502", Since: since},
			"网易账号检查出错", "账号 1：HTTP 502（从 01-15 15:04 起）", "/system/accounts"},
		{KindAccountRecovered, Item{AccountLabel: "账号 1"}, "网易账号恢复正常", "账号 1：登录正常", "/system/accounts"},
		{KindSyncFailed, Item{ComponentName: "齿轮工坊", Platform: "pc", AccountLabel: "账号 1", Failures: 3, Reason: "超时"},
			"流水拉取连续失败", "齿轮工坊（电脑版，账号 1）：连续失败 3 次，最近一次：超时", "/system/sync"},
		{KindSyncRecovered, Item{ItemID: "4600000000000000001", Platform: "pe"}, "流水拉取恢复正常",
			"作品 …0001（手机版）：拉取恢复正常", "/system/sync"},
		{KindBankMissing, Item{PeriodID: 7, PeriodLabel: "2026-12", PeriodStart: "2026-11-22", PeriodEnd: "2026-12-22",
			AccountLabels: []string{"账号 1 PC", "账号 2"}},
			"结算期到账未录入", "2026-12（2026-11-22 至 2026-12-22）：账号 1 PC、账号 2 有流水、未录入到账", "/periods/7"},
		{KindPayoutDue, Item{MemberName: "小明", CycleDays: 30, LastPayment: "2026-12-10", Deadline: "2027-01-09", DaysLeft: &days},
			"打款提醒", "小明：打款周期 30 天，上次打款 2026-12-10，截止 2027-01-09（已超过 6 天）", "/payments"},
		{KindPayoutDue, Item{MemberName: "司马某", CycleDays: 15}, "打款提醒", "司马某：打款周期 15 天，未打过款", "/payments"},
		{KindSharesMissing, Item{ComponentID: 3, ComponentName: "旅行背包", AccountLabel: "账号 2"}, "有流水的组件没有分成比例",
			"旅行背包（账号 2）", "/components/3"},
		{KindListingNew, Item{ComponentID: 3, ComponentName: "旅行背包", Platform: "pe", AccountLabel: "账号 2", Status: "", NewComponent: true},
			"发现新作品", "账号 2：新组件「旅行背包」，手机版，状态：（没有状态）", "/components/3"},
		{KindListingNew, Item{ComponentID: 3, ComponentName: "旅行背包", Platform: "pc", AccountLabel: "账号 2", Status: "online", Free: true},
			"发现新作品", "账号 2：「旅行背包」新上架了电脑版，状态：已上架，免费", "/components/3"},
		{KindListingStatus, Item{ComponentID: 3, ComponentName: "旅行背包", Platform: "pe", StatusFrom: "reviewing", Status: "online"},
			"作品状态变化", "旅行背包（手机版）：从审核中直接变成已上架（审核中 → 已上架）", "/components/3"},
		{KindReviewApproved, Item{ComponentID: 3, ComponentName: "旅行背包", Platform: "pe", StatusFrom: "reviewing", Status: "accept"},
			"作品审核通过", "旅行背包（手机版）：审核中 → 审核通过，待上架", "/components/3"},
		{KindReviewRejected, Item{ComponentID: 3, ComponentName: "旅行背包", Platform: "pe", StatusFrom: "reviewing", Status: "reject",
			Reason: "图标不清晰", ReasonAt: since, ReviewCode: 41},
			"作品审核未通过", "旅行背包（手机版）：审核中 → 审核未通过。原因（01-15 15:04）：图标不清晰（打包错误码 41）", "/components/3"},
		{KindReviewRejected, Item{ComponentID: 3, ComponentName: "旅行背包", Platform: "pe", StatusFrom: "reviewing", Status: "reject",
			ReviewCode: 41}, "作品审核未通过", "旅行背包（手机版）：审核中 → 审核未通过（打包错误码 41）", "/components/3"},
		{KindReviewSystemOffline, Item{ComponentID: 3, ComponentName: "旅行背包", Platform: "pc", StatusFrom: "online", Status: "system_offline"},
			"作品被网易系统下架", "旅行背包（电脑版）：已上架 → 系统下架", "/components/3"},
		{KindListingMissing, Item{ComponentID: 3, ComponentName: "旅行背包", Platform: "pe", Since: since},
			"作品从网易作品列表消失", "旅行背包（手机版）：从 01-15 15:04 起不在作品列表中", "/components/3"},
		{KindListingBack, Item{ComponentID: 3, ComponentName: "旅行背包", Platform: "pe"}, "作品重新出现在网易作品列表",
			"旅行背包（手机版）：重新出现在作品列表中", "/components/3"},
		{KindRefreshFailed, Item{AccountLabel: "账号 1", Failures: 3, Since: since, Reason: "HTTP 502"},
			"作品列表连续刷新失败", "账号 1：连续 3 次刷新失败（从 01-15 15:04 起），最近一次：HTTP 502", "/system/sync"},
		{KindRefreshRecovered, Item{AccountLabel: "账号 1"}, "作品列表刷新恢复正常", "账号 1：作品列表刷新恢复正常", "/system/sync"},
		{KindEmptyReply, Item{ComponentName: "齿轮工坊", Platform: "pe", From: "2026-12-01", To: "2026-12-03", Orders: 4},
			"网易返回空流水，未覆盖已有数据", "齿轮工坊（手机版）：2026-12-01 至 2026-12-03 网易返回 0 单，库里 4 单", "/system/sync"},
		{KindDigest, Item{Kind: KindBankMissing, PeriodLabel: "2026-12", AccountLabels: []string{"账号 2"}, Since: since},
			"每日待处理汇总", "【到账未录入】2026-12：账号 2 有流水、未录入到账（01-15 起）", "/"},
		{KindDigest, Item{Kind: KindProgramFault, Reason: "发送一条通知", Failures: 4, Since: since},
			"每日待处理汇总", "【程序错误】发送一条通知：连续 4 次（01-15 起）", "/"},
	}
	for _, c := range cases {
		n := Notification{Kind: c.kind, Items: []Item{c.item}}
		m := Render(n, "https://arris.example.com")
		if m.Title != c.title || len(m.Lines) != 1 || m.Lines[0] != c.line {
			t.Errorf("%s：%q %q\nwant %q %q", c.kind, m.Title, m.Lines, c.title, c.line)
		}
		if m.Link != "https://arris.example.com"+c.link || m.Action != "" {
			t.Errorf("%s：链接 %q、Action %q", c.kind, m.Link, m.Action)
		}
		if Render(n, "").Link != "" {
			t.Errorf("%s：没有对外地址不该带链接", c.kind)
		}
		wantFactsOnly(t, c.kind, append([]string{m.Title}, m.Lines...)...)
	}
	// 不认识的种类照样排得出来。
	if m := Render(Notification{Kind: "future_kind", Items: []Item{{}}}, ""); m.Title != "通知（future_kind）" {
		t.Fatalf("%+v", m)
	}
}

// wantFactsOnly：排出来的文字里没有指导语、解释原因的句子（CONTRIBUTING「界面和给人看的文字」）。
func wantFactsOnly(t *testing.T, what string, texts ...string) {
	t.Helper()
	for _, text := range texts {
		for _, w := range []string{"请", "可以", "多半", "该做", "稍后", "自动再试", "可能", "不确定", "建议", "推荐"} {
			if strings.Contains(text, w) {
				t.Errorf("%s：只写事实，不该有 %q：%q", what, w, text)
			}
		}
	}
}

// 新加的两种：站内消息数量异常（只记下、没有逐条发）、通知自己的后台处理连续出程序错误。
func TestRenderFloodAndFaults(t *testing.T) {
	since := time.Date(2027, 1, 15, 15, 4, 0, 0, bjtime.Zone).Unix()
	m := Render(Notification{Kind: KindMailboxFlood, Items: []Item{{AccountID: 1, AccountLabel: "账号 1", MailCount: 45},
		{AccountID: 2, AccountLabel: "账号 2", MailCount: 3, Reason: "上一轮的 3 封都不在列表里"}}}, "https://arris.example.com")
	if m.Title != "站内消息数量异常（共 2 件）" || strings.Join(m.Lines, "\n") !=
		"账号 1：一轮读到 45 封未见过的消息，未逐条发送\n账号 2：一轮读到 3 封未见过的消息，未逐条发送（上一轮的 3 封都不在列表里）" ||
		m.Link != "" {
		t.Fatalf("%+v", m)
	}
	m = Render(Notification{Kind: KindProgramFault, Items: []Item{{Reason: "读网易：看站内消息", Failures: 3, Since: since}}}, "")
	if m.Title != "通知后台处理程序错误" || m.Lines[0] != "读网易：看站内消息：连续 3 次（从 01-15 15:04 起）" {
		t.Fatalf("%+v", m)
	}
}

// 外部来的文字只当普通文字：换行、制表变成空格；尖括号换成全角；改变文字方向的控制符、零宽字符这类看不见的格式字符
// 去掉；太长截断。
func TestCleanNeutralizesExternalText(t *testing.T) {
	cases := map[string]string{
		"齿轮工坊":                               "齿轮工坊",
		"  前后的空白 \t ":                        "前后的空白",
		"第一行\n第二行\r\n第三行":                    "第一行 第二行 第三行",
		`<at user_id="all">所有人</at>`:         `＜at user_id="all"＞所有人＜/at＞`,
		"abc‮dcba⁦x⁩":                        "abcdcbax",
		"控制\x00字符\x1b[31m":                   "控制 字符 [31m",
		"\xff坏的 UTF-8":                       "坏的 UTF-8",
		"零\u200b宽\u200c字\u200d符\u2060\ufeff": "零宽字符",
		"软\u00ad连字符":                         "软连字符",
	}
	for in, want := range cases {
		if got := clean(in, 100); got != want {
			t.Errorf("clean(%q) = %q, want %q", in, got, want)
		}
	}
	if got := clean(strings.Repeat("长", 50), 10); got != strings.Repeat("长", 9)+"…" {
		t.Fatalf("截断：%q", got)
	}
	for raw, want := range map[string]string{"online": "已上架", "reviewing": "审核中", "reject": "审核未通过",
		"accept": "审核通过，待上架", "system_offline": "系统下架", "weird_new": "weird_new（未识别）",
		"": "（没有状态）"} {
		if got := statusText(raw); got != want {
			t.Errorf("statusText(%q) = %q", raw, got)
		}
	}
}

// 作品状态的别的变化：说得出是怎么回事的说一句，说不出（含不认识的状态）的只写"原来 → 现在"。
func TestListingChangeTexts(t *testing.T) {
	cases := []struct{ from, to, want string }{
		{"reviewing", "online", "从审核中直接变成已上架（审核中 → 已上架）"},
		{"self_test", "online", "从审核中直接变成已上架（自测中 → 已上架）"},
		{"accept", "online", "上架了（审核通过，待上架 → 已上架）"},
		{"appoint_online", "online", "上架了（定时上架 → 已上架）"},
		{"offline", "online", "重新上架（已下架 → 已上架）"},
		{"system_offline", "online", "重新上架（系统下架 → 已上架）"},
		{"online", "offline", "下架了（已上架 → 已下架）"},
		{"reviewing", "init", "撤回了审核（审核中 → 待提交审核）"},
		{"preparing", "init", "撤回了审核（审核准备中 → 待提交审核）"},
		{"init", "preparing", "提交了审核（待提交审核 → 审核准备中）"},
		{"online", "reviewing", "提交了审核（已上架 → 审核中）"},
		{"reject", "reviewing", "提交了审核（审核未通过 → 审核中）"},
		{"self_test", "reviewing", "自测中 → 审核中"},
		{"accept", "appoint_online", "定了上架时间（审核通过，待上架 → 定时上架）"},
		{"reject", "init", "审核未通过 → 待提交审核"},
		{"online", "weird_new", "已上架 → weird_new（未识别）"},
		{"", "online", "（没有状态） → 已上架"},
	}
	for _, c := range cases {
		line := itemLine(KindListingStatus, Item{ComponentName: "甲", StatusFrom: c.from, Status: c.to})
		if line != "甲："+c.want {
			t.Errorf("%s → %s：%q", c.from, c.to, line)
		}
		if strings.Contains(line, "审核通过") && c.from != "accept" && c.to != "accept" {
			t.Errorf("审核结果以外的变化不该说成审核通过：%q", line)
		}
	}
	m := Render(Notification{Kind: KindListingStatus, Items: []Item{{StatusFrom: "online", Status: "weird_new"}}}, "")
	if m.Action != "" || m.Lines[0] != "组件 0：已上架 → weird_new（未识别）" {
		t.Fatalf("%+v", m)
	}
}

// 站内消息、公告、读取失败排出来的样子：带账号、类别、标题、网易给的时间；几个账号收到的同一条写在一行里；
// 新闻的地址只留 https、网易主机的；这几种没有平台里的页面，不带链接。
func TestRenderMailAndAnnouncements(t *testing.T) {
	at := time.Date(2027, 1, 15, 10, 30, 0, 0, bjtime.Zone).Unix()
	cases := []struct {
		kind  string
		items []Item
		want  []string
		not   []string
	}{
		{KindMailNew, []Item{
			{AccountID: 1, AccountLabel: "账号 1", MailType: "important_notice", MailTitle: "关于开发者协议更新的通知", MailTime: at,
				MailAccounts: []string{"账号 1", "账号 2"}},
			{AccountID: 1, AccountLabel: "账号 1", MailType: "income_notice", MailTitle: "发票信息有误，请重新提交", MailAccounts: []string{"账号 1"}},
			{AccountID: 2, MailType: "issue_feedback", MailTitle: "你的反馈有了回复"},
			{AccountID: 2, AccountLabel: "账号 2", MailType: "brand_new_type", MailTitle: "<at user_id=\"all\"></at>新类别\n第二行"},
		}, []string{"网易站内消息（共 4 件）",
			"账号 1、账号 2：【重要通知】关于开发者协议更新的通知（01-15 10:30）",
			"账号 1：【收益通知】发票信息有误，请重新提交",
			"网易账号 2：【问题反馈】你的反馈有了回复",
			"账号 2：【brand_new_type（未识别）】＜at user_id=\"all\"＞＜/at＞新类别 第二行"}, []string{"<at"}},
		{KindAnnouncement, []Item{
			{AccountID: 1, AccountLabel: "账号 1", MailType: "system_notice", MailTitle: "开发者平台维护公告", MailTime: at,
				MailAccounts: []string{"账号 1", "账号 2", "账号 3"}},
			{NewsTitle: "开发者大会报名开始", NewsSummary: "今年的大会在杭州", NewsLink: "https://mc.163.com/news/2027/1.html"},
			{NewsTitle: "不是网易的地址", NewsLink: "https://evil.example.com/163.com"},
			{NewsTitle: "http 的地址", NewsLink: "http://mc.163.com/news/2.html"},
		}, []string{"网易平台公告（共 4 件）",
			"【系统通知（公告）】开发者平台维护公告（账号 1、账号 2、账号 3，01-15 10:30）",
			"【首页新闻】开发者大会报名开始：今年的大会在杭州 https://mc.163.com/news/2027/1.html",
			"【首页新闻】不是网易的地址\n", "【首页新闻】http 的地址\n"}, []string{"evil.example.com", "http://"}},
		{KindMailboxFailed, []Item{{AccountID: 1, AccountLabel: "账号 1", Failures: 6, Since: at, Reason: "网易开发者平台出错：HTTP 502"}},
			[]string{"站内消息连续读取失败", "账号 1：连续 6 次读取失败（从 01-15 10:30 起），最近一次：网易开发者平台出错：HTTP 502"}, nil},
		{KindMailboxRecovered, []Item{{AccountID: 1, AccountLabel: "账号 1"}}, []string{"站内消息读取恢复正常", "账号 1：站内消息读取恢复正常"}, nil},
	}
	for _, c := range cases {
		m := Render(Notification{Kind: c.kind, Items: c.items}, "https://arris.example.com")
		text := strings.Join(append(append([]string{m.Title}, m.Lines...), m.Action), "\n") + "\n"
		for _, w := range c.want {
			if !strings.Contains(text, w) {
				t.Errorf("%s：没有 %q\n%s", c.kind, w, text)
			}
		}
		for _, w := range c.not {
			if strings.Contains(text, w) {
				t.Errorf("%s：不该有 %q\n%s", c.kind, w, text)
			}
		}
		if m.Link != "" || m.Action != "" {
			t.Errorf("%s：不该带平台的链接、Action：%q %q", c.kind, m.Link, m.Action)
		}
		wantFactsOnly(t, c.kind, m.Title) // 各行里有网易的原文（标题里本来就可能有"请"）
	}
	// 同一个账号名只写一次；太多账号只列前 5 个
	many := Item{MailAccounts: []string{"甲", "甲", "乙", "丙", "丁", "戊", "己"}}
	if got := mailWho(many); got != "甲、乙、丙、丁、戊 等 6 个账号" {
		t.Fatalf("%q", got)
	}
}

// 补审 B：标题里带货币记号的金额打码（只认 ¥、￥、$、RMB、CNY、人民币在前，元在后的），记号留着；日期、编号、
// 钻石数、"元旦"这类不动。
func TestRedactMoney(t *testing.T) {
	for in, want := range map[string]string{
		"11 月收益 ¥1,234.56 已结算":             "11 月收益 ¥*** 已结算",
		"收益￥ 100 元":                        "收益￥ *** 元",
		"共计 3000 元，发票有误":                   "共计 *** 元，发票有误",
		"金额１２３４．５元":                        "金额***元",
		"1.5万元奖励":                          "***元奖励",
		"RMB 88 与 cny88、$20、人民币 99":        "RMB *** 与 cny***、$***、人民币 ***",
		"100美元、200 日元":                     "***美元、*** 日元",
		"2027元旦活动公告":                       "2027元旦活动公告",
		"2026-12-08 维护公告（第 3 期）":           "2026-12-08 维护公告（第 3 期）",
		"作品 4600000000000000101 售出 120 钻石": "作品 4600000000000000101 售出 120 钻石",
		"版本 1.2.3 发布":                      "版本 1.2.3 发布",
		"${name} 与 $ 符号":                   "${name} 与 $ 符号",
	} {
		if got := redactMoney(in); got != want {
			t.Errorf("redactMoney(%q) = %q, want %q", in, got, want)
		}
	}
	// 邮箱、金额一起；打两遍和一遍一样（存的时候打一遍，排版时再打一遍）。
	in := "请 someone@example.com 核对 ¥99 的发票"
	once := scrubExternal(in)
	if once != "请 so***@example.com 核对 ¥*** 的发票" || scrubExternal(once) != once {
		t.Fatalf("%q", once)
	}
}

// 补审 B：站内消息类别比较前统一大小写和首尾空白：Review_Notice、" notify " 照样不推，IMPORTANT_NOTICE 照样跨账号去重。
func TestMailTypesAreNormalized(t *testing.T) {
	for raw, want := range map[string]mailRoute{
		"Review_Notice":      mailRoutes[netease.MailTypeReviewNotice],
		" notify ":           mailRoutes[netease.MailTypeNotify],
		"IMPORTANT_NOTICE\t": mailRoutes[netease.MailTypeImportantNotice],
		"System_Notice":      mailRoutes[netease.MailTypeSystemNotice],
		"brand_new_type":     unknownMailRoute,
	} {
		if got := routeOf(raw); got != want {
			t.Errorf("routeOf(%q) = %+v, want %+v", raw, got, want)
		}
	}
	if got := mailTypeText("Income_Notice "); got != "收益通知" {
		t.Fatalf("%q", got)
	}
}

// 新闻地址：只认 https、网易的主机（163.com、netease.com 及子域名），不带用户名密码、端口、空白。
func TestNewsLink(t *testing.T) {
	for raw, ok := range map[string]bool{
		"https://mc.163.com/news/1.html":                     true,
		"https://163.com/a":                                  true,
		"https://x.netease.com/a?b=1#c":                      true,
		"http://mc.163.com/news/1.html":                      false,
		"https://mc.163.com.evil.example/a":                  false,
		"https://evil163.com/a":                              false,
		"https://user:pw@mc.163.com/a":                       false,
		"https://mc.163.com:8443/a":                          false,
		"javascript:alert(1)//163.com":                       false,
		"https://mc.163.com/a b":                             false,
		"https://mc.163.com/" + string(rune(0x202e)) + "abc": false, // 改变文字方向的字符
		"https://mc.163.com/<at>":                            false,
		"https://mc.163.com/新闻":                              false,
		"https://mc.163.com/a%20b":                           true,
		"":                                                   false,
		"https://mc.163.com/" + strings.Repeat("a", 300):     false,
	} {
		if got := newsLink(raw); (got != "") != ok || (ok && got != raw) {
			t.Errorf("newsLink(%q) = %q", raw, got)
		}
	}
}

// 审核意见：去掉 HTML 标签（script、style 连内容），换行类的标签变成空格，解开转义，整理成一行，太长截断。
func TestPlainText(t *testing.T) {
	cases := map[string]string{
		"<p>图标<b>不清晰</b></p><p>请修改后重新提交</p>":            "图标不清晰 请修改后重新提交",
		"第一行<br/>第二行<BR>第三行":                            "第一行 第二行 第三行",
		"<script>alert(1)</script>正文<style>p{}</style>": "正文",
		"&lt;at user_id=&quot;all&quot;&gt;&amp;":       "＜at user_id=\"all\"＞&",
		"a < b 没闭合":                     "a ＜ b 没闭合",
		"纯文字\n换行":                       "纯文字 换行",
		"<ul><li>一</li><li>二</li></ul>": "一 二",
	}
	for in, want := range cases {
		if got := plainText(in, 100); got != want {
			t.Errorf("plainText(%q) = %q, want %q", in, got, want)
		}
	}
	if got := plainText("<p>"+strings.Repeat("长", 50)+"</p>", 10); got != strings.Repeat("长", 9)+"…" {
		t.Fatalf("%q", got)
	}
}

// 跳过 script、style 时找结束标签不能用"小写之后的下标"去切原文：有的字符小写之后字节数会变（Ⱥ 2 字节 → ⱥ 3 字节，
// İ 2 字节 → i 1 字节），以前前一种会越界 panic、后一种切错位置。结束标签的大小写照样不讲究。
func TestPlainTextWithCaseChangingCharacters(t *testing.T) {
	bigA := string(rune(0x23a))    // Ⱥ：2 字节，小写 ⱥ（U+2C65）3 字节
	dotI := string(rune(0x130))    // İ：2 字节，小写 i 1 字节
	kelvin := string(rune(0x212a)) // 开尔文符号：3 字节，小写是 ASCII 的 k
	tenA := strings.Repeat(bigA, 10)
	cases := map[string]string{
		"<script>" + tenA + "</script>":                                 "", // 以前：slice bounds out of range [30:29]
		"<script>" + tenA + "</script>之后":                               "之后",
		bigA + bigA + "<style>" + bigA + "</style>正文" + bigA:            bigA + bigA + "正文" + bigA,
		"<style>" + strings.Repeat(dotI, 6) + ">x</style>正文":            "正文", // 以前切错位置，留下 "x"
		"<SCRIPT>" + dotI + "</ScRiPt >后面":                              "后面",
		"<script>没有结束标签" + bigA:                                         "",
		"<script>" + kelvin + "</scr" + dotI + "pt>不是结束标签</script>尾":    "尾",
		"<script>a</scripts>还在 script 里</script>尾":                      "尾",
		"<scr" + kelvin + "pt>不是 script 标签</scr" + kelvin + "pt>":       "不是 script 标签",
		"正文</script>后面":                                                 "正文后面", // 只有结束标签：不吞掉后面的
		"<STYLE>p{}</" + strings.ToUpper("style") + ">" + kelvin + "后面": kelvin + "后面",
	}
	for in, want := range cases {
		if got := plainText(in, 100); got != want {
			t.Errorf("plainText(%q) = %q, want %q", in, got, want)
		}
	}
	for in, want := range map[string]string{"SCR" + dotI + "PT": "scr" + dotI + "pt", "/P class=x": "p", " Br/": "br",
		"STYLE\tx": "style", "scr" + kelvin + "pt": "scr" + kelvin + "pt"} {
		if got := tagName(in); got != want {
			t.Errorf("tagName(%q) = %q, want %q", in, got, want)
		}
	}
}
