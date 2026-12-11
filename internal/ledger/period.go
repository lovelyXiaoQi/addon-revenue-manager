// Package ledger 是账目部分：结算期、到账金额、分成计算、打款和结余。
package ledger

import (
	"time"

	"arris/internal/bjtime"
)

// SettlementDay 返回某月的结算日：当月天数 − 9（31 天的月份是 22 日，30 天的是 21 日）。
func SettlementDay(year, month int) int {
	daysInMonth := time.Date(year, time.Month(month)+1, 0, 0, 0, 0, 0, time.UTC).Day()
	return daysInMonth - 9
}

// PeriodRange 返回 year-month 这个结算期覆盖的北京日期（含两端）：
// 从上个月结算日的次日，到本月结算日。例如 2026-11 是 10-23 至 11-21。
func PeriodRange(year, month int) (start, end bjtime.Day) {
	prevYear, prevMonth := year, month-1
	if prevMonth == 0 {
		prevYear, prevMonth = year-1, 12
	}
	start = bjtime.Date(prevYear, time.Month(prevMonth), SettlementDay(prevYear, prevMonth)+1)
	end = bjtime.Date(year, time.Month(month), SettlementDay(year, month))
	return start, end
}
