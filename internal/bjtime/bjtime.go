// Package bjtime 处理北京时间的"日期"。平台里所有按天的统计（流水、结算期、打款日期）
// 都以北京日期为准，和服务器所在时区无关。
package bjtime

import (
	"fmt"
	"time"
)

// Zone 是北京时间（UTC+8，无夏令时）。
var Zone = time.FixedZone("Asia/Shanghai", 8*3600)

const layout = "2006-01-02"

// Day 是形如 2026-11-21 的北京日期。按字符串比较大小即按日期先后。
type Day string

// Parse 校验并返回一个 Day。
func Parse(s string) (Day, error) {
	t, err := time.ParseInLocation(layout, s, Zone)
	if err != nil || t.Format(layout) != s {
		return "", fmt.Errorf("日期格式应为 YYYY-MM-DD: %q", s)
	}
	return Day(s), nil
}

// MustParse 用于代码里写死的日期；格式不对直接 panic。
func MustParse(s string) Day {
	d, err := Parse(s)
	if err != nil {
		panic(err)
	}
	return d
}

// Of 返回某个时刻所在的北京日期。
func Of(t time.Time) Day {
	return Day(t.In(Zone).Format(layout))
}

// Date 由北京时间的年月日构造 Day（越界的日子按 time.Date 的规则进位）。
func Date(year int, month time.Month, day int) Day {
	return Day(time.Date(year, month, day, 0, 0, 0, 0, Zone).Format(layout))
}

// Start 返回这一天北京时间 00:00:00 对应的时刻。
func (d Day) Start() time.Time {
	t, err := time.ParseInLocation(layout, string(d), Zone)
	if err != nil {
		panic(fmt.Sprintf("bjtime: 无效的日期 %q", string(d)))
	}
	return t
}

// End 返回这一天北京时间 23:59:59.999 对应的时刻。
func (d Day) End() time.Time {
	return d.Start().Add(24*time.Hour - time.Millisecond)
}

// AddDays 返回 n 天之后（n 为负则是之前）的日期。
func (d Day) AddDays(n int) Day {
	return Of(d.Start().AddDate(0, 0, n))
}

// DaysUntil 返回从 d 到 other 相隔的天数；other 更早时为负。
func (d Day) DaysUntil(other Day) int {
	return int(other.Start().Sub(d.Start()) / (24 * time.Hour))
}

func (d Day) String() string { return string(d) }

// Range 列出 [from, to] 之间的每一天（含两端）；from 晚于 to 时返回空。
func Range(from, to Day) []Day {
	var out []Day
	for d := from; d <= to; d = d.AddDays(1) {
		out = append(out, d)
	}
	return out
}
