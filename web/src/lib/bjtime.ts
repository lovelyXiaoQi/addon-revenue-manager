/*
 * 北京日期与时刻的整数运算。按天的数据一律用北京日期（YYYY-MM-DD），时刻是 Unix 秒；
 * 这里不经过 Date 和浏览器时区，结果与 Go 的 internal/bjtime、internal/ledger 的结算期规则一致
 * （北京时间 = UTC+8，没有夏令时）。
 *
 * 本文件不依赖别名导入，node --test 可以直接加载。
 */
import type { Day, UnixSeconds } from '@/types/common'

const SECONDS_PER_DAY = 86_400
const BJ_OFFSET_SECONDS = 8 * 3600
const DAY_PATTERN = /^(\d{4})-(\d{2})-(\d{2})$/

export type CivilDate = { year: number; month: number; day: number }

/** 1970-01-01 起的天数 → 公历年月日（Howard Hinnant 的 civil_from_days，纯整数）。 */
export function civilFromDays(days: number): CivilDate {
  const z = days + 719_468
  const era = Math.floor(z / 146_097)
  const doe = z - era * 146_097
  const yoe = Math.floor(
    (doe - Math.floor(doe / 1460) + Math.floor(doe / 36_524) - Math.floor(doe / 146_096)) / 365,
  )
  const doy = doe - (365 * yoe + Math.floor(yoe / 4) - Math.floor(yoe / 100))
  const mp = Math.floor((5 * doy + 2) / 153)
  const day = doy - Math.floor((153 * mp + 2) / 5) + 1
  const month = mp < 10 ? mp + 3 : mp - 9
  const year = yoe + era * 400 + (month <= 2 ? 1 : 0)
  return { year, month, day }
}

/** 公历年月日 → 1970-01-01 起的天数（days_from_civil）。 */
export function daysFromCivil(year: number, month: number, day: number): number {
  const y = month <= 2 ? year - 1 : year
  const era = Math.floor(y / 400)
  const yoe = y - era * 400
  const doy = Math.floor((153 * (month > 2 ? month - 3 : month + 9) + 2) / 5) + day - 1
  const doe = yoe * 365 + Math.floor(yoe / 4) - Math.floor(yoe / 100) + doy
  return era * 146_097 + doe - 719_468
}

export function daysInMonth(year: number, month: number): number {
  if (month === 2) {
    const leap = (year % 4 === 0 && year % 100 !== 0) || year % 400 === 0
    return leap ? 29 : 28
  }
  return month === 4 || month === 6 || month === 9 || month === 11 ? 30 : 31
}

const pad2 = (n: number) => String(n).padStart(2, '0')

export function formatCivil({ year, month, day }: CivilDate): Day {
  return `${String(year).padStart(4, '0')}-${pad2(month)}-${pad2(day)}`
}

/** 解析并校验 YYYY-MM-DD；格式不对或日子不存在（如 02-30）时返回 null。 */
export function parseDay(value: string): CivilDate | null {
  const m = DAY_PATTERN.exec(value)
  if (!m) return null
  const year = Number(m[1])
  const month = Number(m[2])
  const day = Number(m[3])
  if (month < 1 || month > 12 || day < 1 || day > daysInMonth(year, month)) return null
  return { year, month, day }
}

export function isDay(value: string): boolean {
  return parseDay(value) !== null
}

function mustParse(day: Day): CivilDate {
  const parsed = parseDay(day)
  if (!parsed) throw new RangeError(`日期格式应为 YYYY-MM-DD：${day}`)
  return parsed
}

/** 日期 → 1970-01-01 起的天数。 */
export function dayNumber(day: Day): number {
  const { year, month, day: d } = mustParse(day)
  return daysFromCivil(year, month, d)
}

export function dayFromNumber(days: number): Day {
  return formatCivil(civilFromDays(days))
}

/** n 天之后（n 为负则是之前）的日期。 */
export function addDays(day: Day, n: number): Day {
  return dayFromNumber(dayNumber(day) + n)
}

/** 从 from 到 to 相隔的天数；to 更早时为负。 */
export function daysBetween(from: Day, to: Day): number {
  return dayNumber(to) - dayNumber(from)
}

/** [from, to] 之间的每一天（含两端）；from 晚于 to 时返回空数组。 */
export function dayRange(from: Day, to: Day): Day[] {
  const start = dayNumber(from)
  const end = dayNumber(to)
  const out: Day[] = []
  for (let n = start; n <= end; n++) out.push(dayFromNumber(n))
  return out
}

/** 某个时刻所在的北京日期。 */
export function dayOf(ts: UnixSeconds): Day {
  return dayFromNumber(Math.floor((ts + BJ_OFFSET_SECONDS) / SECONDS_PER_DAY))
}

/** 这一天北京时间 00:00:00 对应的 Unix 秒。 */
export function startOfDay(day: Day): UnixSeconds {
  return dayNumber(day) * SECONDS_PER_DAY - BJ_OFFSET_SECONDS
}

/** 北京时间的时、分、秒。 */
export function clockOf(ts: UnixSeconds): { hour: number; minute: number; second: number } {
  const shifted = ts + BJ_OFFSET_SECONDS
  const seconds = shifted - Math.floor(shifted / SECONDS_PER_DAY) * SECONDS_PER_DAY
  return {
    hour: Math.floor(seconds / 3600),
    minute: Math.floor((seconds % 3600) / 60),
    second: seconds % 60,
  }
}

/** 星期几：0 是周日，6 是周六。1970-01-01 是周四。 */
export function weekdayOf(day: Day): number {
  return (((dayNumber(day) + 4) % 7) + 7) % 7
}

// ───────────────────────── 结算期规则 ─────────────────────────
// 与 internal/ledger/period.go 一致：结算日 = 当月天数 − 9；
// 结算期 = 上个月结算日的次日 到 本月结算日（北京日期，首尾都算）。

export type YearMonth = { year: number; month: number }

export function settlementDay(year: number, month: number): number {
  return daysInMonth(year, month) - 9
}

export function previousMonth({ year, month }: YearMonth): YearMonth {
  return month === 1 ? { year: year - 1, month: 12 } : { year, month: month - 1 }
}

export function nextMonth({ year, month }: YearMonth): YearMonth {
  return month === 12 ? { year: year + 1, month: 1 } : { year, month: month + 1 }
}

/** 2026-11 这样的名字。 */
export function periodLabel({ year, month }: YearMonth): string {
  return `${String(year).padStart(4, '0')}-${pad2(month)}`
}

/** 解析 2026-11 这样的结算期名字；不合法时返回 null。 */
export function parsePeriodLabel(label: string): YearMonth | null {
  const m = /^(\d{4})-(\d{2})$/.exec(label)
  if (!m) return null
  const year = Number(m[1])
  const month = Number(m[2])
  return month >= 1 && month <= 12 ? { year, month } : null
}

/** 某月结算期覆盖的北京日期（含两端），例如 2026-11 → 2026-10-23 至 2026-11-21。 */
export function periodRange(ym: YearMonth): { start: Day; end: Day } {
  const prev = previousMonth(ym)
  return {
    start: formatCivil({ ...prev, day: settlementDay(prev.year, prev.month) + 1 }),
    end: formatCivil({ ...ym, day: settlementDay(ym.year, ym.month) }),
  }
}

/** 某一天属于哪个月的结算期：日子不晚于本月结算日的归本月，否则归下个月。 */
export function periodOfDay(day: Day): YearMonth {
  const { year, month, day: d } = mustParse(day)
  return d <= settlementDay(year, month) ? { year, month } : nextMonth({ year, month })
}
