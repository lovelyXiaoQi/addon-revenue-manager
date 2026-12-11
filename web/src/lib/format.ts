/*
 * 给人看的数字和时间。金额是整数分、钻石和订单是整数、比例是万分比；这里只做整数运算，不经过浮点。
 * 时间一律按北京时间显示，与浏览器所在时区无关。
 *
 * 传进来的不是安全整数时返回「—」：显示层不该因为一个坏数据让整页报错，坏数据由接口层负责发现。
 *
 * 本文件只用相对路径 + .ts 后缀导入运行时代码，node --test 可以直接加载。
 */
import type { Bps, Day, Fen, UnixSeconds } from '@/types/common'

import { clockOf, dayOf, parseDay, weekdayOf } from './bjtime.ts'

/** 数据缺失或不合法时显示的占位符。 */
export const PLACEHOLDER = '—'

const isInt = (n: number) => Number.isSafeInteger(n)
const pad2 = (n: number) => String(n).padStart(2, '0')

/** 给非负整数的十进制串加千分位："1234567" → "1,234,567"。 */
function groupDigits(digits: string): string {
  return digits.replace(/\B(?=(\d{3})+(?!\d))/g, ',')
}

/**
 * a ÷ b 四舍五入到整数（.5 远离 0）。a、b 是安全整数且 b > 0。
 * 浮点除法只用来估商，再用整数余数校正，所以结果是精确的。
 */
export function divRound(a: number, b: number): number {
  if (!isInt(a) || !isInt(b) || b <= 0) throw new RangeError(`divRound 需要整数且除数为正：${a} / ${b}`)
  const abs = Math.abs(a)
  let q = Math.floor(abs / b)
  let r = abs - q * b
  if (r < 0) {
    q -= 1
    r += b
  } else if (r >= b) {
    q += 1
    r -= b
  }
  if (2 * r >= b) q += 1
  return a < 0 ? -q : q
}

// ───────────────────────── 数字 ─────────────────────────

/** 整数加千分位：4268000 → "4,268,000"。钻石、订单数都用它。 */
export function formatInteger(n: number): string {
  if (!isInt(n)) return PLACEHOLDER
  return (n < 0 ? '-' : '') + groupDigits(String(Math.abs(n)))
}

/** 钻石数：4268000 → "4,268,000"。 */
export function formatDiamonds(n: number): string {
  return formatInteger(n)
}

/** 金额（分）→ "¥ 13,282.17"；负数 → "-¥ 12.00"。 */
export function formatFen(fen: Fen): string {
  if (!isInt(fen)) return PLACEHOLDER
  const abs = Math.abs(fen)
  const yuan = Math.floor(abs / 100)
  const cents = abs - yuan * 100
  return `${fen < 0 ? '-' : ''}¥ ${groupDigits(String(yuan))}.${pad2(cents)}`
}

/** 带符号的整数：1234 → "+1,234"，-1234 → "-1,234"，0 → "0"（钻石、个数的增减）。 */
export function formatSignedInteger(n: number): string {
  if (!isInt(n)) return PLACEHOLDER
  return n > 0 ? `+${formatInteger(n)}` : formatInteger(n)
}

/**
 * 金额（分）→ 不带货币符号的元，千分位、两位小数："13,282.17"、"-12.00"。表格里单位写在表头（「金额（元）」）时用。
 * signed：正数前面加「+」（增减、差额）。
 */
export function formatYuan(fen: Fen, options: { signed?: boolean } = {}): string {
  if (!isInt(fen)) return PLACEHOLDER
  const abs = Math.abs(fen)
  const yuan = Math.floor(abs / 100)
  const sign = fen < 0 ? '-' : options.signed && fen > 0 ? '+' : ''
  return `${sign}${groupDigits(String(yuan))}.${pad2(abs - yuan * 100)}`
}

/** 金额（分）→ 输入框里的写法 "6634.32"（无货币符号、无千分位）。 */
export function fenToYuanInput(fen: Fen): string {
  if (!isInt(fen)) return ''
  const abs = Math.abs(fen)
  const yuan = Math.floor(abs / 100)
  return `${fen < 0 ? '-' : ''}${yuan}.${pad2(abs - yuan * 100)}`
}

/**
 * 解析用户输入的金额（元）为整数分：接受 "6634.32"、"6,634.3"、"¥ 6634"、"￥6634.32"；
 * 小数超过两位、含其他字符或超出安全整数范围时返回 null。范围校验（如必须为正）交给调用方。
 */
export function parseYuan(input: string): Fen | null {
  const s = input.trim().replace(/^[¥￥]\s*/, '').replaceAll(',', '')
  const m = /^(-)?(\d+)(?:\.(\d{1,2}))?$/.exec(s)
  if (!m) return null
  const yuan = Number(m[2])
  const cents = m[3] ? Number(m[3].padEnd(2, '0')) : 0
  const fen = yuan * 100 + cents
  if (!isInt(yuan) || !isInt(fen)) return null
  if (fen === 0) return 0
  return m[1] ? -fen : fen
}

/** 万分比 → 百分比，保留一位小数：4000 → "40.0%"，4527 → "45.3%"。 */
export function formatBps(bps: Bps): string {
  if (!isInt(bps)) return PLACEHOLDER
  const tenths = divRound(bps, 10)
  const abs = Math.abs(tenths)
  return `${tenths < 0 ? '-' : ''}${Math.floor(abs / 10)}.${abs % 10}%`
}

/**
 * 分成比例（万分比）→ 百分数，固定两位小数、不带「%」（表头写「分成（%）」）：4527 → "45.27"，5 → "0.05"，
 * 4000 → "40.00"，10000 → "100.00"。1 bps 正好是 0.01%，整数拆位，不经过浮点，也不能像 formatBps 那样舍到一位。
 */
export function formatShare(bps: Bps): string {
  if (!isInt(bps)) return PLACEHOLDER
  const abs = Math.abs(bps)
  return `${bps < 0 ? '-' : ''}${Math.floor(abs / 100)}.${pad2(abs % 100)}`
}

/** 单独显示的分成比例（没有表头说单位时）：4527 → "45.27%"。 */
export function formatSharePercent(bps: Bps): string {
  const text = formatShare(bps)
  return text === PLACEHOLDER ? text : `${text}%`
}

/** 带符号的变化率：820 → "+8.2%"，-310 → "-3.1%"，0 → "0.0%"。 */
export function formatDeltaBps(bps: Bps): string {
  if (!isInt(bps)) return PLACEHOLDER
  const text = formatBps(bps)
  return divRound(bps, 10) > 0 ? `+${text}` : text
}

/** part 占 whole 的万分比，四舍五入；whole 不为正时返回 null。 */
export function ratioBps(part: number, whole: number): Bps | null {
  if (!isInt(part) || !isInt(whole) || whole <= 0) return null
  return divRound(part * 10_000, whole)
}

/** current 相对 previous 的变化（万分比），四舍五入；previous 不为正时返回 null。 */
export function changeBps(current: number, previous: number): Bps | null {
  if (!isInt(current) || !isInt(previous) || previous <= 0) return null
  return divRound((current - previous) * 10_000, previous)
}

/** n ÷ unit 保留至多一位小数："20"、"2.5"。 */
function compactDecimal(n: number, unit: number): string {
  const tenths = divRound(n * 10, unit)
  const abs = Math.abs(tenths)
  const whole = Math.floor(abs / 10)
  const sign = tenths < 0 ? '-' : ''
  return abs % 10 === 0 ? `${sign}${whole}` : `${sign}${whole}.${abs % 10}`
}

/** 坐标轴刻度：不足一万写全（"5,000"），一万以上用「万」（"20 万"、"2.5 万"），一亿以上用「亿」。 */
export function formatAxisValue(n: number): string {
  if (!isInt(n)) return PLACEHOLDER
  const abs = Math.abs(n)
  if (abs < 10_000) return formatInteger(n)
  if (abs < 100_000_000) return `${compactDecimal(n, 10_000)} 万`
  return `${compactDecimal(n, 100_000_000)} 亿`
}

/** 拉取间隔：30 → "30 分钟"，120 → "2 小时"，90 → "1 小时 30 分钟"。 */
export function formatMinutes(minutes: number): string {
  if (!isInt(minutes) || minutes < 0) return PLACEHOLDER
  const h = Math.floor(minutes / 60)
  const m = minutes % 60
  if (h === 0) return `${m} 分钟`
  return m === 0 ? `${h} 小时` : `${h} 小时 ${m} 分钟`
}

// ───────────────────────── 日期与时间（北京时间）─────────────────────────

const WEEKDAYS = ['周日', '周一', '周二', '周三', '周四', '周五', '周六'] as const

/** "2026-11-07" → "11-07"。 */
export function formatMonthDay(day: Day): string {
  const parsed = parseDay(day)
  return parsed ? `${pad2(parsed.month)}-${pad2(parsed.day)}` : PLACEHOLDER
}

/** "2026-11-07" → "周六"。 */
export function formatWeekday(day: Day): string {
  return parseDay(day) ? (WEEKDAYS[weekdayOf(day)] ?? PLACEHOLDER) : PLACEHOLDER
}

/** "2026-11-07" → "11-07 周六"。 */
export function formatDayWithWeekday(day: Day): string {
  return parseDay(day) ? `${formatMonthDay(day)} ${formatWeekday(day)}` : PLACEHOLDER
}

/**
 * 一段日期：同一年 "10-23 至 11-21"；跨年的写全 "2025-12-23 至 2026-01-22"。
 * 给了 today 时，不在今年的区间也写全（"2025-10-23 至 2025-11-21"）。
 */
export function formatDaySpan(from: Day, to: Day, today?: Day): string {
  const year = from.slice(0, 4)
  const full = year !== to.slice(0, 4) || (today !== undefined && year !== today.slice(0, 4))
  if (full) return parseDay(from) && parseDay(to) ? `${from} 至 ${to}` : `${PLACEHOLDER} 至 ${PLACEHOLDER}`
  return `${formatMonthDay(from)} 至 ${formatMonthDay(to)}`
}

/** 时刻 → "13:10"。 */
export function formatClock(ts: UnixSeconds): string {
  if (!isInt(ts)) return PLACEHOLDER
  const { hour, minute } = clockOf(ts)
  return `${pad2(hour)}:${pad2(minute)}`
}

/** 时刻 → "12-07 13:10"。 */
export function formatShortDateTime(ts: UnixSeconds): string {
  if (!isInt(ts)) return PLACEHOLDER
  return `${formatMonthDay(dayOf(ts))} ${formatClock(ts)}`
}

/** 时刻 → "2026-12-07 13:10:05"（详情、凭证核对：到秒）。 */
export function formatFullDateTime(ts: UnixSeconds): string {
  if (!isInt(ts)) return PLACEHOLDER
  return `${dayOf(ts)} ${formatClock(ts)}:${pad2(clockOf(ts).second)}`
}

/** 时刻 → "2026-12-07 13:10"。 */
export function formatDateTime(ts: UnixSeconds): string {
  if (!isInt(ts)) return PLACEHOLDER
  return `${dayOf(ts)} ${formatClock(ts)}`
}

/**
 * 列表里的时间戳，越近越短：与 now 同一天 → "13:10"；同一年 → "12-06 21:04"；否则 "2025-12-06 21:04"。
 */
export function formatStamp(ts: UnixSeconds, now: UnixSeconds): string {
  if (!isInt(ts) || !isInt(now)) return PLACEHOLDER
  const day = dayOf(ts)
  const today = dayOf(now)
  if (day === today) return formatClock(ts)
  if (day.slice(0, 4) === today.slice(0, 4)) return formatShortDateTime(ts)
  return formatDateTime(ts)
}

/** 北京日期的紧凑写法（与 formatStamp 同一套规则）：和 today 同一年 → "12-06"；其他年份 → "2025-12-06"。 */
export function formatDayStamp(day: Day, today: Day): string {
  if (!parseDay(day)) return PLACEHOLDER
  return day.slice(0, 4) === today.slice(0, 4) ? formatMonthDay(day) : day
}

/** 倒计时：不足一小时 "09:59"、"01:28"，一小时以上 "1:02:03"；不足一秒按一秒算，负数当 0。 */
export function formatCountdown(ms: number): string {
  if (!Number.isFinite(ms)) return PLACEHOLDER
  const total = Math.ceil(Math.max(0, ms) / 1000)
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = total % 60
  return h > 0 ? `${h}:${pad2(m)}:${pad2(s)}` : `${pad2(m)}:${pad2(s)}`
}

// ───────────────────────── 按种类格式化（表格、<Num>）─────────────────────────

/**
 * 数字的种类：int 个数、diamonds 钻石、fen 金额（分，显示成不带货币符号的元）、bps 统计率（一位小数，只用于概览）、
 * share 分成比例（两位小数、不带「%」，表头写单位）。
 */
export type NumberKind = 'int' | 'diamonds' | 'fen' | 'bps' | 'share'

/** 按种类把一个数写成给人看的样子；null 和不合法的值是「—」。signed：正数带「+」（share 不带符号）。 */
export function formatNumber(value: number | null | undefined, kind: NumberKind, options: { signed?: boolean } = {}): string {
  if (value === null || value === undefined || !isInt(value)) return PLACEHOLDER
  const signed = options.signed === true
  switch (kind) {
    case 'int':
    case 'diamonds':
      return signed ? formatSignedInteger(value) : formatInteger(value)
    case 'fen':
      return formatYuan(value, { signed })
    case 'bps':
      return signed ? formatDeltaBps(value) : formatBps(value)
    case 'share':
      return formatShare(value)
  }
}

/** 距截止日的天数：2 → "剩 2 天"，0 → "今天到期"，-3 → "已过 3 天"。 */
export function formatDaysLeft(days: number): string {
  if (!isInt(days)) return PLACEHOLDER
  if (days === 0) return '今天到期'
  return days > 0 ? `剩 ${days} 天` : `已过 ${-days} 天`
}
