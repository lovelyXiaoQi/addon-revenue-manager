package qqcmd

import (
	"strings"
	"testing"
)

// 字典解析：去首尾空白和零宽字符、最多一个开头的 /（全角也算）、按空白（含全角空格）分词、引号保留空格、英文不分大小写；
// 分清认出来了、认出来了但参数不对、不认识。
func TestParse(t *testing.T) {
	zw := string(rune(0x200b))
	long := strings.Repeat("长", maxComponentRunes+1)
	ok := func(c Command) Parsed { return Parsed{Status: Recognized, Command: c} }
	bad := func(k Kind, problem string) Parsed {
		return Parsed{Status: BadArgs, Command: Command{Kind: k}, Problem: problem}
	}
	unknown := Parsed{Status: Unknown}
	item := func(name string, span Span) Parsed { return ok(Command{Kind: KindItem, Component: name, Span: span}) }
	for _, c := range []struct {
		in   string
		want Parsed
	}{
		{"今日流水", ok(Command{Kind: KindToday})},
		{"当天流水", ok(Command{Kind: KindToday})},
		{"  /今日流水 \t", ok(Command{Kind: KindToday})},
		{"／今日流水", ok(Command{Kind: KindToday})},
		{"//今日流水", unknown}, // 只去一个 /
		{"/ 今日流水", ok(Command{Kind: KindToday})},
		{"今" + zw + "日流水", ok(Command{Kind: KindToday})},
		{"TODAY", ok(Command{Kind: KindToday})},
		{"Today", ok(Command{Kind: KindToday})},
		{"今日流水 多余", bad(KindToday, ProblemExtraArgs)},
		{"今日流水？", unknown},
		{`"今日流水"`, unknown},
		{"本期流水", ok(Command{Kind: KindPeriod})},
		{"待处理事项", ok(Command{Kind: KindPending})},
		{"待处理", ok(Command{Kind: KindPending})},
		{"拉取状态", ok(Command{Kind: KindSync})},
		{"Sync", ok(Command{Kind: KindSync})},
		{"拉取状态 全部", bad(KindSync, ProblemExtraArgs)},
		{"帮助", ok(Command{Kind: KindHelp})},
		{"HELP", ok(Command{Kind: KindHelp})},
		{"帮助 随便写点", ok(Command{Kind: KindHelp})},
		{"   ", ok(Command{Kind: KindHelp})},
		{"明天会下雨吗", unknown},

		{"组件流水 风铃小径", item("风铃小径", SpanToday)},
		{"组件流水　风铃小径　本期", item("风铃小径", SpanPeriod)}, // 全角空格
		{"组件流水 风铃小径 今天", item("风铃小径", SpanToday)},
		{"组件流水 风铃小径 PERIOD", item("风铃小径", SpanPeriod)},
		{`组件流水 "月光 工坊" 本期`, item("月光 工坊", SpanPeriod)},
		{"组件流水 “月光　工坊”", item("月光 工坊", SpanToday)},
		{"组件流水「月光  工坊」本期", item("月光 工坊", SpanPeriod)},
		{"组件流水 月光 工坊", item("月光 工坊", SpanToday)},
		{"组件流水 月光 工坊 本期", item("月光 工坊", SpanPeriod)},
		{"组件流水雨后", item("雨后", SpanToday)},
		{"组件流水 本期", item("本期", SpanToday)},
		{`组件流水 "本期" 本期`, item("本期", SpanPeriod)},
		{"组件流水 #12", item("#12", SpanToday)},
		{`组件流水 "月光 工坊" 多余 本期`, bad(KindItem, ProblemExtraArgs)},
		{"组件流水", bad(KindItem, ProblemNoComponent)},
		{`组件流水 ""`, bad(KindItem, ProblemNoComponent)},
		{`组件流水 "月光 工坊`, bad(KindItem, ProblemQuote)},
		{"组件流水 " + long, bad(KindItem, ProblemLongComponent)},

		{"绑定 12345678", ok(Command{Kind: KindBind, Code: "12345678"})},
		{"/绑定１２３４５６７８", ok(Command{Kind: KindBind, Code: "12345678"})},
		{"BIND 00000001", ok(Command{Kind: KindBind, Code: "00000001"})},
		{"绑定", bad(KindBind, ProblemNoCode)},
		{"绑定 1234", bad(KindBind, ProblemBadCode)},
		{"绑定 123456789", bad(KindBind, ProblemBadCode)},
		{"绑定 1234 5678", bad(KindBind, ProblemBadCode)},
		{"绑定 abcdefgh", bad(KindBind, ProblemBadCode)},
		{"绑定 1234-5678", bad(KindBind, ProblemBadCode)},
	} {
		if got := Parse(c.in, today); got != c.want {
			t.Errorf("Parse(%q) = %+v, want %+v", c.in, got, c.want)
		}
	}
	// 太长的正文不当指令看。
	if got := Parse("今日流水 "+strings.Repeat("a", maxTextRunes), today); got.Status != Unknown {
		t.Fatalf("太长：%+v", got)
	}
}
