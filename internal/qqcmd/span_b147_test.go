package qqcmd

import (
	"strings"
	"testing"

	"arris/internal/bjtime"
)

// b147：字典多认几种说法（识别器把模型写在 range 里的原话说法也交给它）——大前天、上上周、上上个月；只写几号的（这个月的，晚于
// 今天的取上个月）；区间的终点只写几号（和起点同一个月）、或者是今天、昨天。今天是 2026-12-08（周二）。
func TestParseSpanTextB147(t *testing.T) {
	for in, want := range map[string]Span{
		"大前天": "2026-12-05", "上上周": "2026-11-23~2026-11-29", "上上星期": "2026-11-23~2026-11-29", "上上个月": "2026-10",
		"上上月": "2026-10", "3号": "2026-12-03", "8号": "2026-12-08", "9号": "2026-11-09", "三日": "2026-12-03", "31号": "2026-10-31",
		"12月1日到10日": "2026-12-01~2026-12-10", "12月1号到5号": "2026-12-01~2026-12-05", "1号到5号": "2026-12-01~2026-12-05",
		"11月20日至30日": "2026-11-20~2026-11-30", "12月1日到今天": "2026-12-01~2026-12-08", "11-25到昨天": "2026-11-25~2026-12-07",
		"2026-11-20~今天": "2026-11-20~2026-12-08", "12月1日到12月31日": "2026-12-01~2026-12-31", // 终点在将来：执行时截到今天
		"9号到10号": "2026-11-09~2026-11-10", // 起点只写几号：取不晚于今天的最近一个
		"这礼拜":    SpanThisWeek, "上个礼拜": SpanLastWeek, "上上礼拜": "2026-11-23~2026-11-29", "这个星期": SpanThisWeek,
		"去年12月": "2025-12", "今年3月": "2026-03", "今年十二月份": "2026-12",
	} {
		if got, problem := ParseSpanText(in, today); got != want || problem != "" {
			t.Errorf("%q：%q %q，want %q", in, got, problem, want)
		}
	}
	for _, in := range []string{"12月10日到1日", "5号到1号", "32号", "0号", "今天到12月10日", "上上上周", "11月31日到12月1日", "前年3月", "去年13月"} {
		if got, problem := ParseSpanText(in, today); problem != ProblemBadSpan {
			t.Errorf("%q 应认不得：%q %q", in, got, problem)
		}
	}
	// 1 月：上上个月是去年 11 月；上上周跨年。
	jan := bjtime.Day("2027-01-05") // 周二
	for in, want := range map[string]Span{"上上个月": "2026-11", "上上周": "2026-12-21~2026-12-27", "20号": "2026-12-20"} {
		if got, problem := ParseSpanText(in, jan); got != want || problem != "" {
			t.Errorf("1 月 %q：%q %q，want %q", in, got, problem, want)
		}
	}
}

// 字典的入口：「流水 上上周」「组件流水 风铃小径 12月1日到10日」照样认得，终点在将来的截到今天。
func TestFlowSpansB147(t *testing.T) {
	fx := newFixture(t)
	own := fx.bound("own")
	for text, prefix := range map[string]string{
		"流水 上上周": "流水 11-23～11-29｜",
		"流水 大前天": "流水 12-05｜",
		"组件流水 风铃小径 12月1日到10日": "风铃小径｜12-01～12-08｜",
		"流水 3号到今天":            "流水 12-03～12-08｜",
	} {
		if got := fx.reply(own, text); !strings.HasPrefix(got, prefix) {
			t.Errorf("%q：%q，want 开头 %q", text, got, prefix)
		}
	}
}
