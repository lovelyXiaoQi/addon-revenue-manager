package qqcmd

import (
	"context"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"

	"arris/internal/bjtime"
)

// Span 是时间段的规范写法（token），字典和识别器给的都是它，执行时由平台按北京日期自己算出起止（不信识别器做的日期算术）：
//
//	相对：today、yesterday、this_week、last_week、this_month、last_month、period（本期）、prev_period（上一期）、last_days:N（1–366）
//	绝对：YYYY-MM、YYYY-MM-DD、YYYY-MM-DD~YYYY-MM-DD
//
// 空串是"没写"：流水、组件流水按今天，排行按本期（没有本期时按本月）。
type Span string

const (
	SpanToday      Span = "today"
	SpanYesterday  Span = "yesterday"
	SpanThisWeek   Span = "this_week"
	SpanLastWeek   Span = "last_week"
	SpanThisMonth  Span = "this_month"
	SpanLastMonth  Span = "last_month"
	SpanPeriod     Span = "period"      // 包含今天的、已经建立的结算期，从第一天到今天
	SpanPrevPeriod Span = "prev_period" // 本期之前紧挨的那一期（今天不在任何一期里时，结束日早于今天的最后一期）
)

const (
	// MaxSpanDays：一段时间最多多少天（最近 N 天的 N、区间、某月截到今天之后的跨度）。
	MaxSpanDays = 366
	// MaxDailyDays：按天列出时最多几天。
	MaxDailyDays = 14
	// MinSpanYear：写得出的最早年份；更早的（含 0000）一律算写法不对，字典和 CheckSpan 同一条。
	MinSpanYear = 2000
	// crossYearGrace：没写年份的区间终点早于起点时挪到下一年，挪过去的终点最多比今天晚这么多天（之后照常截到今天）；
	// 再远的多半是写反了（"12-01~11-01"）。
	crossYearGrace = 31

	lastDaysPrefix = "last_days:"
)

// LastDays 是"最近 n 天"（含今天）的 token。
func LastDays(n int) Span { return Span(lastDaysPrefix + strconv.Itoa(n)) }

var relativeSpans = map[Span]bool{SpanToday: true, SpanYesterday: true, SpanThisWeek: true, SpanLastWeek: true, SpanThisMonth: true,
	SpanLastMonth: true, SpanPeriod: true, SpanPrevPeriod: true}

var (
	tokenMonthRe = regexp.MustCompile(`^([0-9]{4})-([0-9]{2})$`)
	tokenDayRe   = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}$`)
	tokenDaysRe  = regexp.MustCompile(`^last_days:([1-9][0-9]{0,2})$`)
)

// CheckSpan 校验 token 的写法（不看今天）：上面的相对词；last_days:N（N 1–366，不带前导零）；YYYY-MM（月份 01–12）；
// YYYY-MM-DD（真实存在的日期）；YYYY-MM-DD~YYYY-MM-DD（起点不晚于终点）；年份不早于 MinSpanYear。空串算合法（没写）。
func CheckSpan(s string) (Span, bool) {
	sp := Span(s)
	switch {
	case s == "", relativeSpans[sp]:
		return sp, true
	case tokenDaysRe.MatchString(s):
		n, _ := strconv.Atoi(tokenDaysRe.FindStringSubmatch(s)[1])
		return sp, n >= 1 && n <= MaxSpanDays
	case tokenMonthRe.MatchString(s):
		_, ok := monthStart(s)
		return sp, ok
	case tokenDayRe.MatchString(s):
		_, ok := tokenDay(s)
		return sp, ok
	}
	if a, b, ok := strings.Cut(s, "~"); ok && tokenDayRe.MatchString(a) && tokenDayRe.MatchString(b) {
		from, ok1 := tokenDay(a)
		to, ok2 := tokenDay(b)
		return sp, ok1 && ok2 && from <= to
	}
	return sp, false
}

// tokenDay 读 token 里的一个 YYYY-MM-DD：真实存在、年份不早于 MinSpanYear。
func tokenDay(s string) (bjtime.Day, bool) {
	d, err := bjtime.Parse(s)
	if err != nil || d.Start().Year() < MinSpanYear {
		return "", false
	}
	return d, true
}

// monthStart 是 "YYYY-MM" 那个月的 1 号；月份不在 1–12 时 ok 为假。
func monthStart(s string) (bjtime.Day, bool) {
	m := tokenMonthRe.FindStringSubmatch(s)
	if m == nil {
		return "", false
	}
	year, _ := strconv.Atoi(m[1])
	month, _ := strconv.Atoi(m[2])
	if month < 1 || month > 12 || year < MinSpanYear {
		return "", false
	}
	return bjtime.Date(year, time.Month(month), 1), true
}

// ───────────────────────── 中文写法 → token ─────────────────────────

// spanWords 是字典认的相对写法（去掉空白之后整句比）。
var spanWords = map[string]Span{
	"今天": SpanToday, "今日": SpanToday, "当天": SpanToday, "today": SpanToday,
	"昨天": SpanYesterday, "昨日": SpanYesterday, "yesterday": SpanYesterday,
	"本周": SpanThisWeek, "这周": SpanThisWeek, "这星期": SpanThisWeek, "本星期": SpanThisWeek, "这个星期": SpanThisWeek,
	"这礼拜": SpanThisWeek, "本礼拜": SpanThisWeek, "这个礼拜": SpanThisWeek,
	"上周": SpanLastWeek, "上星期": SpanLastWeek, "上个星期": SpanLastWeek, "上礼拜": SpanLastWeek, "上个礼拜": SpanLastWeek,
	"本月": SpanThisMonth, "这个月": SpanThisMonth, "这月": SpanThisMonth,
	"上月": SpanLastMonth, "上个月": SpanLastMonth,
	"本期": SpanPeriod, "这期": SpanPeriod, "这一期": SpanPeriod, "本结算期": SpanPeriod, "period": SpanPeriod,
	"上期": SpanPrevPeriod, "上一期": SpanPrevPeriod, "上个结算期": SpanPrevPeriod,
}

// cnNum 是中文数字的值（个位）和单位。
var (
	cnDigits = map[rune]int{'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9}
	cnUnits  = map[rune]int{'十': 10, '百': 100}
)

// number 读一个阿拉伯数字或中文数字（最多到 999：一、十五、二十、三十、一百、三百六十六……）；读不懂时 ok 为假。
func number(s string) (int, bool) {
	if s == "" {
		return 0, false
	}
	if strings.Trim(s, "0123456789") == "" {
		if len(s) > 4 {
			return 0, false
		}
		n, err := strconv.Atoi(s)
		return n, err == nil
	}
	total, cur := 0, -1
	for _, r := range s {
		if d, ok := cnDigits[r]; ok {
			if cur >= 0 {
				return 0, false // 两个数字连着写（"一二"）不认
			}
			cur = d
			continue
		}
		unit, ok := cnUnits[r]
		if !ok {
			return 0, false
		}
		if cur < 0 {
			if total != 0 || unit != 10 {
				return 0, false
			}
			cur = 1 // "十五" 的"十"
		}
		total += cur * unit
		cur = -1
	}
	if cur >= 0 {
		total += cur
	}
	return total, total > 0 || strings.ContainsAny(s, "零〇")
}

const numPart = `([0-9]{1,4}|[零〇一二两三四五六七八九十百]+)`

var (
	lastDaysRe = regexp.MustCompile(`^(?:最近|近|过去)` + numPart + `(?:天|日)$`)
	monthRe    = regexp.MustCompile(`^` + numPart + `月份?$`)
	relMonthRe = regexp.MustCompile(`^(去年|今年)` + numPart + `月份?$`)
	yearMonRe  = regexp.MustCompile(`^([0-9]{4})(?:年` + numPart + `月份?|[-/.]([0-9]{1,2}))$`)
	fullDayRe  = regexp.MustCompile(`^([0-9]{4})(?:年` + numPart + `月` + numPart + `[日号]|[-/.]([0-9]{1,2})[-/.]([0-9]{1,2}))$`)
	shortDayRe = regexp.MustCompile(`^(?:` + numPart + `月` + numPart + `[日号]|([0-9]{1,2})[-/.]([0-9]{1,2}))$`)
	dayOnlyRe  = regexp.MustCompile(`^` + numPart + `[日号]$`)
)

// foldSpanText 去掉空白，全角的数字、字母、符号折成半角（～、－、／、．也在其中），英文转小写。
func foldSpanText(s string) string {
	return strings.ToLower(strings.Map(func(r rune) rune {
		switch {
		case unicode.IsSpace(r):
			return -1
		case r >= 0xff01 && r <= 0xff5e:
			return r - 0xFEE0
		case r == '〜' || r == '—':
			return '~'
		}
		return r
	}, s))
}

// dateParts 是一个日期写法：年、月、日；hasYear 为假时没写年份（year 无意义），month 为 0 时只写了几号。
type dateParts struct {
	year, month, day int
	hasYear          bool
}

// parseDate 读一个日期写法：YYYY-MM-DD、YYYY 年 M 月 D 日（号）、M-D、M 月 D 日（号）、D 日（号）；分隔符可以是 - / .。
func parseDate(s string) (dateParts, bool) {
	if m := fullDayRe.FindStringSubmatch(s); m != nil {
		year, _ := strconv.Atoi(m[1])
		mon, day := m[2], m[3]
		if mon == "" {
			mon, day = m[4], m[5]
		}
		month, ok1 := number(mon)
		d, ok2 := number(day)
		return dateParts{year, month, d, true}, ok1 && ok2
	}
	if m := shortDayRe.FindStringSubmatch(s); m != nil {
		mon, day := m[1], m[2]
		if mon == "" {
			mon, day = m[3], m[4]
		}
		month, ok1 := number(mon)
		d, ok2 := number(day)
		return dateParts{month: month, day: d}, ok1 && ok2 && month >= 1
	}
	if m := dayOnlyRe.FindStringSubmatch(s); m != nil {
		d, ok := number(m[1])
		return dateParts{day: d}, ok && d >= 1
	}
	return dateParts{}, false
}

// exact 是年月日都确定的日期；不是真实存在的日期、年份早于 MinSpanYear 时 ok 为假。
func exact(year, month, day int) (bjtime.Day, bool) {
	if year < MinSpanYear || month < 1 || month > 12 || day < 1 || day > 31 {
		return "", false
	}
	d := bjtime.Date(year, time.Month(month), day)
	t := d.Start()
	return d, t.Year() == year && int(t.Month()) == month && t.Day() == day // 2 月 30 日会被进位成 3 月
}

func pad2(n int) string {
	if n < 10 {
		return "0" + strconv.Itoa(n)
	}
	return strconv.Itoa(n)
}

// latestNotAfter 是 month 月 day 日里不晚于 limit 的最近一个（今年的晚于 limit 就取去年的）；不存在的日期（2 月 30 日）ok 为假。
// 2 月 29 日往前找到最近的闰年。
func latestNotAfter(month, day int, limit bjtime.Day) (bjtime.Day, bool) {
	year := limit.Start().Year()
	for i := 0; i < 8; i++ {
		if d, ok := exact(year-i, month, day); ok && d <= limit {
			return d, true
		}
	}
	return "", false
}

// latestDayNotAfter 是"D 号"里不晚于 limit 的最近一个：这个月的晚于 limit（或者这个月没有这一天）就往前找。
func latestDayNotAfter(day int, limit bjtime.Day) (bjtime.Day, bool) {
	t := limit.Start()
	for i := 0; i < 12; i++ {
		first := bjtime.Date(t.Year(), t.Month()-time.Month(i), 1).Start()
		if d, ok := exact(first.Year(), int(first.Month()), day); ok && d <= limit {
			return d, true
		}
	}
	return "", false
}

// endAfter 是区间终点（没写年份）：和起点同一年、不早于起点的那一个；早于起点的是跨年的区间，取下一年（晚于今天的执行时截到
// 今天，"1 月 3 日问 12-20~01-05"）——但挪过去的终点最多比今天晚 crossYearGrace 天，再远的多半是写反了（"12-01~11-01"），
// 认不得。
func endAfter(month, day int, from, today bjtime.Day) (bjtime.Day, bool) {
	year := from.Start().Year()
	if d, ok := exact(year, month, day); ok && d >= from {
		return d, true
	}
	d, ok := exact(year+1, month, day)
	return d, ok && d >= from && d <= today.AddDays(crossYearGrace)
}

// ParseSpanText 把字典里的中文时间写法变成 token（today 是北京日期的今天，"11 月""12-01"这类没写年份的按它补成不晚于今天的
// 最近一个）。认得：今天 / 今日 / 当天、昨天、前天、大前天、本周 / 这周 / 这礼拜、上周 / 上礼拜、上上周、本月 / 这个月、上月 /
// 上个月、上上个月、本期 / 这期、上期 / 上一期；最近 N 天 / 近 N 天（阿拉伯或中文数字）；N 月、去年 N 月、今年 N 月、YYYY 年
// N 月、YYYY-MM；M-D、M 月 D 日 / 号、
// D 日 / 号（这个月的，晚于今天的取上个月）、YYYY-MM-DD；区间 A~B、A 到 B、A 至 B（两端是日期，终点也可以是今天、昨天；没写
// 年份的起点取不晚于今天的最近一个，终点只写了几号的和起点同一个月，别的见 endAfter）。空白不计。写了年份的不能早于
// MinSpanYear。认不得时 problem 不为空（写法不对、天数超过上限）。识别器把模型写在 range 里的原话说法也交给它（见 qqai）。
func ParseSpanText(text string, today bjtime.Day) (Span, string) {
	s := foldSpanText(text)
	if s == "" {
		return "", ProblemBadSpan
	}
	if sp, ok := spanWords[s]; ok {
		return sp, ""
	}
	switch s {
	case "前天":
		return Span(today.AddDays(-2)), ""
	case "大前天":
		return Span(today.AddDays(-3)), ""
	case "上上周", "上上星期", "上上个星期", "上上礼拜", "上上个礼拜":
		mon := mondayOf(today).AddDays(-14)
		return Span(string(mon) + "~" + string(mon.AddDays(6))), ""
	case "上上月", "上上个月":
		t := today.Start()
		first := bjtime.Date(t.Year(), t.Month()-2, 1).Start()
		return Span(strconv.Itoa(first.Year()) + "-" + pad2(int(first.Month()))), ""
	}
	if m := lastDaysRe.FindStringSubmatch(s); m != nil {
		n, ok := number(m[1])
		switch {
		case !ok || n < 1:
			return "", ProblemBadSpan
		case n > MaxSpanDays:
			return "", ProblemLongSpan
		}
		return LastDays(n), ""
	}
	if m := monthRe.FindStringSubmatch(s); m != nil {
		month, ok := number(m[1])
		if !ok || month < 1 || month > 12 {
			return "", ProblemBadSpan
		}
		this := today.Start()
		year := this.Year()
		if month > int(this.Month()) {
			year-- // 一月份说"12 月"是去年的
		}
		return Span(strconv.Itoa(year) + "-" + pad2(month)), ""
	}
	if m := relMonthRe.FindStringSubmatch(s); m != nil {
		month, ok := number(m[2])
		if !ok || month < 1 || month > 12 {
			return "", ProblemBadSpan
		}
		year := today.Start().Year()
		if m[1] == "去年" {
			year--
		}
		return Span(strconv.Itoa(year) + "-" + pad2(month)), "" // 今年还没到的月份执行时回"起始日期在今天之后"
	}
	if m := yearMonRe.FindStringSubmatch(s); m != nil {
		year, _ := strconv.Atoi(m[1])
		mon := m[2]
		if mon == "" {
			mon = m[3]
		}
		month, ok := number(mon)
		if !ok || month < 1 || month > 12 || year < MinSpanYear {
			return "", ProblemBadSpan
		}
		return Span(strconv.Itoa(year) + "-" + pad2(month)), ""
	}
	for _, sepr := range []string{"~", "到", "至"} {
		a, b, found := strings.Cut(s, sepr)
		if !found {
			continue
		}
		da, ok1 := parseDate(a)
		if !ok1 {
			return "", ProblemBadSpan
		}
		from, ok := resolveDate(da, today, "")
		if !ok {
			return "", ProblemBadSpan
		}
		var to bjtime.Day
		switch b {
		case "今天", "今日", "现在":
			to = today
		case "昨天", "昨日":
			to = today.AddDays(-1)
		default:
			db, ok := parseDate(b)
			if !ok {
				return "", ProblemBadSpan
			}
			if to, ok = resolveDate(db, today, from); !ok {
				return "", ProblemBadSpan
			}
		}
		if to < from {
			return "", ProblemBadSpan
		}
		return Span(string(from) + "~" + string(to)), ""
	}
	if d, ok := parseDate(s); ok {
		day, ok := resolveDate(d, today, "")
		if !ok {
			return "", ProblemBadSpan
		}
		return Span(day), ""
	}
	return "", ProblemBadSpan
}

// resolveDate 把一个日期写法变成日期：写了年份的照写；没写的，from 为空（单日、区间的起点）时取不晚于今天的最近一个，否则
// （区间的终点）只写了几号的和起点同一个月，别的见 endAfter。
func resolveDate(d dateParts, today, from bjtime.Day) (bjtime.Day, bool) {
	switch {
	case d.hasYear:
		return exact(d.year, d.month, d.day)
	case d.month == 0 && from == "":
		return latestDayNotAfter(d.day, today)
	case d.month == 0:
		t := from.Start()
		return exact(t.Year(), int(t.Month()), d.day)
	case from == "":
		return latestNotAfter(d.month, d.day, today)
	}
	return endAfter(d.month, d.day, from, today)
}

// ───────────────────────── token → 起止 ─────────────────────────

// dayRange 是算出来的一段日子（含两端，终点不晚于今天）；prefix 是回复里写在日期前面的"本期""上期"（别的为空）。
type dayRange struct {
	from, to bjtime.Day
	prefix   string
}

// days 是这段日子有几天。
func (w dayRange) days() int { return w.from.DaysUntil(w.to) + 1 }

// mondayOf 是 d 所在的那一周的周一（一周从周一到周日）。
func mondayOf(d bjtime.Day) bjtime.Day {
	wd := int(d.Start().Weekday()) // 周日是 0
	return d.AddDays(-((wd + 6) % 7))
}

// spanRange 按北京日期的今天算 token 的起止：
//   - 本周 = 周一到今天；上周 = 上一个完整的周一到周日；本月 = 1 号到今天；上月 = 整个上个月；某月 = 整月，截到今天；
//   - last_days:N = 到今天为止的 N 天，含今天；
//   - 本期 = 包含今天的、已经建立的结算期，从第一天到今天（没有时 TextNoPeriod）；上一期 = 本期之前紧挨的那一期，今天不在任何
//     一期里时取结束日早于今天的最后一期（没有时 TextNoPrevPeriod）；
//   - 起点晚于今天 → ProblemFutureSpan；终点晚于今天 → 截到今天；跨度超过 MaxSpanDays → ProblemLongSpan。
//
// 返回的 reply 不为空时是要回给发问人的那一句（outcome 是它的结果代号），这时 dayRange 无效。token 写法不对的按 ProblemBadSpan。
func (s *Service) spanRange(ctx context.Context, sp Span, today bjtime.Day) (w dayRange, reply, outcome string, err error) {
	if _, ok := CheckSpan(string(sp)); !ok {
		return w, ProblemBadSpan, OutcomeBadArgs, nil
	}
	switch sp {
	case SpanPeriod, SpanPrevPeriod:
		cur, prev, err := s.periodsAround(ctx, today)
		if err != nil {
			return w, "", "", err
		}
		if sp == SpanPeriod {
			if cur == nil {
				return w, TextNoPeriod, OutcomeNoPeriod, nil
			}
			w = dayRange{from: cur.from, to: today, prefix: "本期"}
		} else {
			if prev == nil {
				return w, TextNoPrevPeriod, OutcomeNoPeriod, nil
			}
			w = dayRange{from: prev.from, to: prev.to, prefix: "上期"}
		}
	default:
		w = fixedRange(sp, today)
	}
	if w.from > today {
		return dayRange{}, ProblemFutureSpan, OutcomeBadArgs, nil
	}
	w.to = min(w.to, today)
	if w.days() > MaxSpanDays {
		return dayRange{}, ProblemLongSpan, OutcomeBadArgs, nil
	}
	return w, "", "", nil
}

// fixedRange 是不用查结算期的 token（本期、上期之外，已经过了 CheckSpan）按今天算出的起止，还没截到今天。
func fixedRange(sp Span, today bjtime.Day) dayRange {
	switch sp {
	case "", SpanToday:
		return dayRange{from: today, to: today}
	case SpanYesterday:
		return dayRange{from: today.AddDays(-1), to: today.AddDays(-1)}
	case SpanThisWeek:
		return dayRange{from: mondayOf(today), to: today}
	case SpanLastWeek:
		mon := mondayOf(today).AddDays(-7)
		return dayRange{from: mon, to: mon.AddDays(6)}
	case SpanThisMonth:
		t := today.Start()
		return dayRange{from: bjtime.Date(t.Year(), t.Month(), 1), to: today}
	case SpanLastMonth:
		t := today.Start()
		return dayRange{from: bjtime.Date(t.Year(), t.Month()-1, 1), to: bjtime.Date(t.Year(), t.Month(), 1).AddDays(-1)}
	}
	text := string(sp)
	switch {
	case strings.HasPrefix(text, lastDaysPrefix):
		n, _ := strconv.Atoi(strings.TrimPrefix(text, lastDaysPrefix))
		return dayRange{from: today.AddDays(1 - n), to: today}
	case tokenMonthRe.MatchString(text):
		first, _ := monthStart(text)
		t := first.Start()
		return dayRange{from: first, to: bjtime.Date(t.Year(), t.Month()+1, 1).AddDays(-1)}
	case tokenDayRe.MatchString(text):
		return dayRange{from: bjtime.Day(text), to: bjtime.Day(text)}
	}
	a, b, _ := strings.Cut(text, "~")
	return dayRange{from: bjtime.Day(a), to: bjtime.Day(b)}
}

// SpanBounds 是 token 按今天算出的起止（终点截到今天，同执行时）；本期、上期要查结算期，写法不对的，ok 为假。不查起点在将来、
// 跨度（那是执行时的事）。抽测（arris qq-ai-try）用它判断两个 token 是不是指同一段日子（"上月"和"2026-11"）。
func SpanBounds(sp Span, today bjtime.Day) (from, to bjtime.Day, ok bool) {
	if _, ok := CheckSpan(string(sp)); !ok || sp == SpanPeriod || sp == SpanPrevPeriod {
		return "", "", false
	}
	w := fixedRange(sp, today)
	return w.from, min(w.to, today), true
}

// periodWindow 是一个结算期的起止。
type periodWindow struct{ from, to bjtime.Day }

// periodsAround 是包含 today 的结算期（本期）和它之前紧挨的那一期（上一期）；今天不在任何一期里时，上一期是结束日早于今天的
// 最后一期。没有的为 nil。
func (s *Service) periodsAround(ctx context.Context, today bjtime.Day) (cur, prev *periodWindow, err error) {
	periods, err := s.deps.Ledger.ListPeriods(ctx)
	if err != nil {
		return nil, nil, err
	}
	for _, p := range periods {
		if p.StartDay <= today && today <= p.EndDay {
			cur = &periodWindow{from: p.StartDay, to: p.EndDay}
		}
	}
	before := today
	if cur != nil {
		before = cur.from
	}
	for _, p := range periods {
		if p.EndDay < before && (prev == nil || p.EndDay > prev.to) {
			prev = &periodWindow{from: p.StartDay, to: p.EndDay}
		}
	}
	return cur, prev, nil
}

// ───────────────────────── 回复里的日期 ─────────────────────────

// dayLabel 是回复里的一天：今年的写 MM-DD，别的年份写全 YYYY-MM-DD。
func dayLabel(d, today bjtime.Day) string {
	if len(d) == len("2006-01-02") && len(today) == len(d) && d[:4] == today[:4] {
		return string(d[5:])
	}
	return string(d)
}

// rangeText 是回复里算出来的起止：单日 MM-DD，区间 MM-DD～MM-DD；跨年（或不在今年）写全 YYYY-MM-DD；本期、上期在前面带上这两个字。
func rangeText(w dayRange, today bjtime.Day) string {
	ref := today
	if w.from[:4] != w.to[:4] {
		ref = "" // 跨年：两头都写全
	}
	text := dayLabel(w.from, ref)
	if w.from != w.to {
		text += "～" + dayLabel(w.to, ref)
	}
	if w.prefix != "" {
		return w.prefix + " " + text
	}
	return text
}
