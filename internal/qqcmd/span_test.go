package qqcmd

import (
	"testing"

	"arris/internal/bjtime"
)

// 字典的中文时间写法 → token：相对的写相对的词；没写年份的日期、月份按今天补成不晚于今天（本月）的最近一个；写法不对、天数超过
// 上限的回一句。今天是 2026-12-08（周二）。
func TestParseSpanText(t *testing.T) {
	for in, want := range map[string]Span{
		"今天": SpanToday, "今日": SpanToday, "当天": SpanToday, "TODAY": SpanToday,
		"昨天": SpanYesterday, "昨日": SpanYesterday,
		"前天": "2026-12-06",
		"本周": SpanThisWeek, "这周": SpanThisWeek, "上周": SpanLastWeek, "上星期": SpanLastWeek,
		"本月": SpanThisMonth, "这个月": SpanThisMonth, "上月": SpanLastMonth, "上个月": SpanLastMonth,
		"本期": SpanPeriod, "这期": SpanPeriod, "上期": SpanPrevPeriod, "上一期": SpanPrevPeriod,
		"最近7天": LastDays(7), "最近 7 天": LastDays(7), "近十五天": LastDays(15), "最近三十天": LastDays(30), "近二十日": LastDays(20),
		"最近一天": LastDays(1), "近十天": LastDays(10), "最近３天": LastDays(3), "最近三百六十六天": LastDays(366), "过去5天": LastDays(5),
		"11月": "2026-11", "十二月": "2026-12", "1月": "2026-01", "十一月份": "2026-11",
		"2025年3月": "2025-03", "2026-11": "2026-11", "2026/11": "2026-11", "2025年十二月": "2025-12",
		"12-01": "2026-12-01", "12-10": "2025-12-10", "11月1日": "2026-11-01", "11月1号": "2026-11-01", "十一月三十日": "2026-11-30",
		"12/5": "2026-12-05", "2026-11-01": "2026-11-01", "2026年11月1日": "2026-11-01", "２０２６－１１－０１": "2026-11-01",
		"12-01~12-10": "2026-12-01~2026-12-10", "12-01～12-05": "2026-12-01~2026-12-05", "12-01到12-05": "2026-12-01~2026-12-05",
		"11-25至12-03": "2026-11-25~2026-12-03", "12月1日 到 12月5日": "2026-12-01~2026-12-05",
		"2025-12-25~2026-01-03": "2025-12-25~2026-01-03",
	} {
		if got, problem := ParseSpanText(in, today); got != want || problem != "" {
			t.Errorf("%q：%q %q，want %q", in, got, problem, want)
		}
	}
	for in, problem := range map[string]string{
		"明天": ProblemBadSpan, "下周": ProblemBadSpan, "13月": ProblemBadSpan, "2月30日": ProblemBadSpan, "最近0天": ProblemBadSpan,
		"最近367天": ProblemLongSpan, "最近一千天": ProblemBadSpan, "": ProblemBadSpan, "随便": ProblemBadSpan,
		"12-01~11-01": ProblemBadSpan, // 写反了：不当成跨到明年
		"12-01~":      ProblemBadSpan, "11月~12月": ProblemBadSpan, "2026-13": ProblemBadSpan,
	} {
		if got, p := ParseSpanText(in, today); p != problem {
			t.Errorf("%q：%q %q，want %q", in, got, p, problem)
		}
	}
	// 一月份说"12 月"是去年的；跨年的区间（没写年份）起点在去年、终点在今年。
	jan := bjtime.Day("2026-01-05")
	for in, want := range map[string]Span{"12月": "2025-12", "1月": "2026-01", "12-25~01-03": "2025-12-25~2026-01-03",
		"12-25": "2025-12-25"} {
		if got, problem := ParseSpanText(in, jan); got != want || problem != "" {
			t.Errorf("1 月 %q：%q %q，want %q", in, got, problem, want)
		}
	}
	// 闰年的 2 月 29 日：往前找到最近的闰年。
	if got, _ := ParseSpanText("2月29日", "2028-03-01"); got != "2028-02-29" {
		t.Errorf("闰年：%q", got)
	}
	if got, _ := ParseSpanText("2月29日", "2027-03-01"); got != "2024-02-29" {
		t.Errorf("不是闰年时往前找：%q", got)
	}
}

// token 的写法检查：识别器给的也过它。
func TestCheckSpan(t *testing.T) {
	for _, s := range []string{"", "today", "yesterday", "this_week", "last_week", "this_month", "last_month", "period", "prev_period",
		"last_days:1", "last_days:366", "2026-11", "2026-11-30", "2024-02-29", "2026-11-01~2026-11-30", "2026-11-01~2026-11-01"} {
		if _, ok := CheckSpan(s); !ok {
			t.Errorf("%q 应合法", s)
		}
	}
	for _, s := range []string{"tomorrow", "Today", "last_days:0", "last_days:367", "last_days:07", "last_days:", "2026-13", "2026-1",
		"2026-02-30", "2025-02-29", "2026-11-30~2026-11-01", "2026-11~2026-12", "2026-11-01~", "11-01", "本期", " today"} {
		if _, ok := CheckSpan(s); ok {
			t.Errorf("%q 应不合法", s)
		}
	}
}

// token → 起止（北京日期）：周一到周日为一周；本月 1 号到今天；上月整月；某月整月截到今天；最近 N 天含今天；本期从第一天到今天，
// 上一期是本期之前紧挨的那一期；起点在将来、跨度超过 366 天是参数不对；终点在将来截到今天。回复里的写法：单日 MM-DD、区间
// MM-DD～MM-DD，跨年或不在今年写全，本期、上期带前缀。
func TestSpanRange(t *testing.T) {
	fx := newFixture(t)
	check := func(day bjtime.Day, sp Span, want string) {
		t.Helper()
		w, problem, _, err := fx.svc.spanRange(fx.ctx, sp, day)
		if err != nil {
			t.Fatal(err)
		}
		got := problem
		if problem == "" {
			got = rangeText(w, day)
		}
		if got != want {
			t.Errorf("%s %q：%q，want %q", day, sp, got, want)
		}
	}
	// 2026-12-08 是周二；本期 11-22～12-22、上期 10-23～11-21（helpers_test.go 的世界）。
	check(today, SpanToday, "12-08")
	check(today, "", "12-08")
	check(today, SpanYesterday, "12-07")
	check(today, SpanThisWeek, "12-07～12-08")
	check(today, SpanLastWeek, "11-30～12-06")
	check(today, SpanThisMonth, "12-01～12-08")
	check(today, SpanLastMonth, "11-01～11-30")
	check(today, SpanPeriod, "本期 11-22～12-08")
	check(today, SpanPrevPeriod, "上期 10-23～11-21")
	check(today, LastDays(7), "12-02～12-08")
	check(today, LastDays(1), "12-08")
	check(today, "2026-11", "11-01～11-30")
	check(today, "2026-12", "12-01～12-08") // 截到今天
	check(today, "2026-12-05~2026-12-20", "12-05～12-08")
	check(today, "2026-12-08", "12-08")
	check(today, "2027-01", ProblemFutureSpan)
	check(today, "2026-12-09", ProblemFutureSpan)
	check(today, "2025-12-07~2026-12-08", ProblemLongSpan) // 367 天
	check(today, "2025-12-08~2026-12-08", "2025-12-08～2026-12-08")
	check(today, "2025-03", "2025-03-01～2025-03-31") // 不在今年：写全
	check(today, "2025-03-01", "2025-03-01")
	check(today, "last_days:9", "11-30～12-08")
	check(today, "12-08", ProblemBadSpan)
	// 周一、周日的边界。
	check("2026-12-07", SpanThisWeek, "12-07")
	check("2026-12-07", SpanLastWeek, "11-30～12-06")
	check("2026-12-13", SpanThisWeek, "12-07～12-13")
	check("2026-12-13", SpanLastWeek, "11-30～12-06")
	// 跨年：一月份的上月、本周跨年时写全。
	check("2026-01-05", SpanLastMonth, "2025-12-01～2025-12-31")
	check("2026-01-02", SpanThisWeek, "2025-12-29～2026-01-02")
	check("2026-01-02", LastDays(5), "2025-12-29～2026-01-02")
	// 闰年 2 月。
	check("2028-03-10", SpanLastMonth, "02-01～02-29")
	check("2027-03-10", SpanLastMonth, "02-01～02-28")

	// 上一期的三种情况：今天在一期里（上面）；今天不在任何一期里，取结束日早于今天的最后一期；没有更早的期：上期未建立。
	check("2026-12-25", SpanPrevPeriod, "上期 11-22～12-22")
	check("2026-12-25", SpanPeriod, TextNoPeriod)
	check("2026-10-30", SpanPrevPeriod, TextNoPrevPeriod)
	fx.exec(`DELETE FROM periods`)
	check(today, SpanPrevPeriod, TextNoPrevPeriod)
	check(today, SpanPeriod, TextNoPeriod)
}
