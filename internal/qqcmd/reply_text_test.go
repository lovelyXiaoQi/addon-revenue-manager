package qqcmd

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"

	"arris/internal/notify"
)

// replyTexts 是全部固定的回复（交回时给负责人看的那张表也照它列）。
var replyTexts = map[string]string{
	"TextUnknown": TextUnknown, "TextNotBound": TextNotBound, "TextHelpNotBound": TextHelpNotBound, "TextNoCommands": TextNoCommands,
	"TextUnusable": TextUnusable, "TextForbidden": TextForbidden, "TextNoVisible": TextNoVisible, "TextNoItem": TextNoItem,
	"TextNoPeriod": TextNoPeriod, "TextRateLimited": TextRateLimited, "TextFailed": TextFailed, "TextUnavailable": TextUnavailable,
	"TextBadCode": TextBadCode, "TextBindLocked": TextBindLocked, "TextSenderTaken": TextSenderTaken, "TextUserTaken": TextUserTaken,
	"ProblemNoComponent": ProblemNoComponent, "ProblemLongComponent": ProblemLongComponent, "ProblemExtraArgs": ProblemExtraArgs,
	"TextNoAccount": TextNoAccount, "ProblemNoAccount": ProblemNoAccount, "ProblemLongAccount": ProblemLongAccount,
	"ProblemQuote": ProblemQuote, "ProblemNoCode": ProblemNoCode, "ProblemBadCode": ProblemBadCode, "TextNoQQChannel": TextNoQQChannel,
	"boundText": boundText("小 A", []string{"今日流水", "本期流水", "组件流水"}), "boundText（没有权限）": boundText("小 A", nil),
	// 第二版
	"TextNoPrevPeriod": TextNoPrevPeriod, "TextNoWorks": TextNoWorks, "TextHelpSpans": TextHelpSpans, "TextHelpAsk": TextHelpAsk,
	"ProblemBadSpan": ProblemBadSpan, "ProblemFutureSpan": ProblemFutureSpan, "ProblemLongSpan": ProblemLongSpan,
	"ProblemDailyTooLong": ProblemDailyTooLong, "ProblemTop": ProblemTop, "pickProblem": pickProblem(3), "worksTail": worksTail,
}

// 群里的回复没有界面上下文可以依靠：要人做下一步的都写明去哪做、发什么；仍然一两句；不带金额。
func TestReplyTextsGuideNextStep(t *testing.T) {
	for name, text := range replyTexts {
		if notify.QQAmount(text) {
			t.Errorf("%s 里有疑似金额：%q", name, text)
		}
		if n := utf8.RuneCountInString(text); n > 90 {
			t.Errorf("%s 太长（%d 个字）：%q", name, n, text)
		}
		if strings.Contains(text, "@") {
			t.Errorf("%s 里有半角的 @（不进群）：%q", name, text)
		}
		if strings.Count(text, "。")+strings.Count(text, "；") > 2 {
			t.Errorf("%s 超过两句：%q", name, text)
		}
	}
	// 没绑定、帮助、缺码：在哪生成绑定码、怎么发（带格式的例子）
	for _, text := range []string{TextNotBound, TextHelpNotBound, ProblemNoCode} {
		for _, want := range []string{"「设置 · 工具」", "「QQ 绑定」", "「生成绑定码」", "＠机器人", "「绑定 12345678」"} {
			if !strings.Contains(text, want) {
				t.Errorf("%q 缺 %s", text, want)
			}
		}
	}
	for text, wants := range map[string][]string{
		TextHelpNotBound:     {"可用指令｜绑定"},
		ProblemBadCode:       {"8 位数字", "「绑定 12345678」", "「QQ 绑定」"},
		TextBadCode:          {"过期", "重新生成", "「绑定 新码」"},
		TextBindLocked:       {"10 分钟"},
		TextSenderTaken:      {"解除绑定"},
		TextUserTaken:        {"解除原来的绑定", "生成绑定码"},
		TextUnusable:         {"平台网页"},
		TextUnknown:          {"「帮助」"},
		TextUnavailable:      {"「帮助」"},
		TextForbidden:        {"「帮助」"},
		TextNoCommands:       {"管理员"},
		TextNoItem:           {"「组件流水 #编号」"},
		TextNoAccount:        {"「账号流水 #编号」"},
		ProblemNoAccount:     {"「账号流水 账号名」", "「账号流水 #编号」"},
		ProblemLongAccount:   {"#编号"},
		ProblemNoComponent:   {"「组件流水 组件名」"},
		ProblemLongComponent: {"#编号"},
		TextRateLimited:      {"1 分钟"},
		ProblemBadSpan:       {"昨天", "上周", "11月", "最近7天", "12-01~12-10"},
		ProblemFutureSpan:    {"不晚于今天"},
		ProblemLongSpan:      {"366 天", "「流水 最近30天」"},
		ProblemDailyTooLong:  {"14 天", "「流水 最近7天 按天」"},
		ProblemTop:           {"10", "「排行 本期 前3」"},
		TextNoWorks:          {"「作品状态 #编号」"},
		TextHelpSpans:        {"「按天」"},
		TextHelpAsk:          {"直接问"},
		worksTail:            {"「发布」"},
	} {
		for _, want := range wants {
			if !strings.Contains(text, want) {
				t.Errorf("%q 缺 %s", text, want)
			}
		}
	}
}

// 回复里平台网页上的叫法要和页面一致：「设置 · 工具」页的「QQ 绑定」区块、「生成绑定码」按钮。
func TestReplyTextsMatchWebLabels(t *testing.T) {
	root := filepath.Join("..", "..", "web", "src")
	panel, err := os.ReadFile(filepath.Join(root, "pages", "account", "qq-bindings-panel.tsx"))
	if err != nil {
		t.Skip("没有前端源码：", err)
	}
	routes, err := os.ReadFile(filepath.Join(root, "app", "routes.tsx"))
	if err != nil {
		t.Skip("没有前端源码：", err)
	}
	for _, want := range []string{`title="QQ 绑定"`, "'生成绑定码'"} {
		if !strings.Contains(string(panel), want) {
			t.Errorf("「设置 · 工具」的 QQ 绑定区块里找不到 %s", want)
		}
	}
	if !strings.Contains(string(routes), "title: '设置 · 工具'") {
		t.Error("找不到「设置 · 工具」页")
	}
}

// 绑定成功：显示名和这个账号现在能用的指令（按权限）；没有任何可查的权限时说找管理员。
func TestBindReplyListsCommands(t *testing.T) {
	fx := newFixture(t)
	if got := fx.reply(fx.sender(), "绑定 "+fx.newCode("admin")); got !=
		"已绑定 ADMIN。可用指令：今日流水／本期流水／流水／账号流水／组件流水／排行／作品状态／待处理事项／拉取状态；随时发「帮助」再看" {
		t.Fatalf("%q", got)
	}
	if got := fx.reply(fx.sender(), "绑定 "+fx.newCode("none")); got != "已绑定 NONE。账号还没有可查的权限，请管理员在平台上分配；随时发「帮助」再看" {
		t.Fatalf("%q", got)
	}
}

// 待处理事项：有 settings.notify 的人多看到 QQ 渠道结果待核的条数（有才写）。
func TestPendingShowsQQReviews(t *testing.T) {
	fx := newFixture(t)
	admin := fx.bound("admin")
	if got := fx.reply(admin, "待处理事项"); strings.Contains(got, "QQ 待核") {
		t.Fatalf("没有待核的不写：%q", got)
	}
	fx.exec(`INSERT INTO notifications (id, kind, category, payload, created_at) VALUES (1, 'sync_failed', 'sync', '{}', 0),
		(2, 'sync_failed', 'sync', '{}', 0), (3, 'sync_failed', 'sync', '{}', 0)`)
	fx.exec(`INSERT INTO notify_deliveries (notification_id, channel_id, status, expires_at, needs_review) VALUES (1, 9, 'held', 1, 1),
		(2, 9, 'held', 1, 1), (3, 9, 'held', 1, 0)`)
	if got := fx.reply(admin, "待处理事项"); !strings.HasSuffix(got, "｜QQ 待核 2") {
		t.Fatalf("%q", got)
	}
	if got := fx.reply(fx.bound("own"), "待处理事项"); got != TextForbidden {
		t.Fatalf("没有 settings.notify 的人：%q", got)
	}
}

// 此刻没有启用的 QQ 渠道（没有、停用了）：帮助（绑没绑定都是）、待处理事项的回复另起一行说本群收不到通知；别的回复不带；
// 渠道启用之后不再说。
func TestRepliesSayNoQQChannel(t *testing.T) {
	fx := newFixture(t)
	note := "\n" + TextNoQQChannel
	admin, unbound := fx.bound("admin"), fx.sender()
	check := func(when string, want bool) {
		t.Helper()
		for _, c := range []struct {
			who  Message
			text string
		}{{admin, "帮助"}, {admin, "待处理事项"}, {unbound, "帮助"}} {
			if got := fx.reply(c.who, c.text); strings.HasSuffix(got, note) != want {
				t.Fatalf("%s：%q 的回复 %q", when, c.text, got)
			}
		}
		for _, text := range []string{"今日流水", "拉取状态", "随便说点"} {
			if got := fx.reply(admin, text); strings.Contains(got, TextNoQQChannel) {
				t.Fatalf("%s：%q 不该带：%q", when, text, got)
			}
		}
		if got := fx.reply(unbound, "今日流水"); got != TextNotBound {
			t.Fatalf("%s：%q", when, got)
		}
	}
	check("启用着", false)
	fx.exec(`UPDATE notify_channels SET is_active = 0 WHERE id = 9`)
	check("停用了", true)
	fx.exec(`DELETE FROM notify_channels`)
	check("没有", true)
	fx.exec(`INSERT INTO notify_channels (id, type, name, is_active, categories, created_at, updated_at) VALUES (10, 'qq', 'QQ 群', 1, '[]', 0, 0)`)
	check("又有了", false)
}
