/*
 * 日期选择器、日期范围选择器的计算（纯函数）：月份网格、范围、快捷项、键盘移动、哪些日子不能选、给人看的写法。
 * 日子一律是北京日期 YYYY-MM-DD（lib/bjtime），不经过 Date 和浏览器时区；一周从周一开始。
 * 界面在 components/app/date-picker.tsx。本文件只用相对路径 + .ts 导入运行时代码，node --test 可以直接加载。
 */
import type { Day } from '@/types/common'

import { addDays, daysBetween, daysInMonth, formatCivil, isDay, parseDay, periodOfDay, periodRange, weekdayOf, type YearMonth } from './bjtime.ts'
import { formatDaySpan } from './format.ts'

// ───────────────────────── 月份 ─────────────────────────

/** 这一天所在的月。 */
export function monthOf(day: Day): YearMonth {
  const parsed = parseDay(day)
  if (!parsed) throw new Error(`不是日期：${day}`)
  return { year: parsed.year, month: parsed.month }
}

/** 往后（n 为负往前）挪 n 个月。 */
export function shiftMonth({ year, month }: YearMonth, n: number): YearMonth {
  const index = year * 12 + (month - 1) + n
  return { year: Math.floor(index / 12), month: (((index % 12) + 12) % 12) + 1 }
}

/** 两个月的先后：负数 a 在前，0 同一个月。 */
export function compareMonth(a: YearMonth, b: YearMonth): number {
  return a.year * 12 + a.month - (b.year * 12 + b.month)
}

/** 「2026 年 12 月」。 */
export function monthTitle({ year, month }: YearMonth): string {
  return `${year} 年 ${month} 月`
}

export type GridCell = { day: Day; inMonth: boolean }

/** 星期几的表头（周一开头）。 */
export const WEEK_HEADS = ['一', '二', '三', '四', '五', '六', '日'] as const

/** 周一开头的第几列（0 = 周一，6 = 周日）。 */
export function weekColumn(day: Day): number {
  return (weekdayOf(day) + 6) % 7
}

/**
 * 一个月的网格：固定 6 行 × 7 列（周一到周日），月初之前、月底之后用上个月、下个月的日子补齐（inMonth 为假）。
 * 固定 6 行：翻月时高度不跳。
 */
export function monthGrid(ym: YearMonth): GridCell[][] {
  const first = formatCivil({ ...ym, day: 1 })
  const start = addDays(first, -weekColumn(first))
  const rows: GridCell[][] = []
  for (let r = 0; r < 6; r++) {
    const row: GridCell[] = []
    for (let c = 0; c < 7; c++) {
      const day = addDays(start, r * 7 + c)
      const parsed = parseDay(day)
      row.push({ day, inMonth: parsed !== null && parsed.year === ym.year && parsed.month === ym.month })
    }
    rows.push(row)
  }
  return rows
}

/** 这个月的最后一天。 */
export function lastDayOfMonth(ym: YearMonth): Day {
  return formatCivil({ ...ym, day: daysInMonth(ym.year, ym.month) })
}

// ───────────────────────── 范围 ─────────────────────────

export type DayRange = { from: Day; to: Day }

/** 两次点的日子排成先后（先点晚的也行）。 */
export function orderRange(a: Day, b: Day): DayRange {
  return a <= b ? { from: a, to: b } : { from: b, to: a }
}

/** 这一天在不在范围里（含两端）。 */
export function inRange(day: Day, range: DayRange): boolean {
  return day >= range.from && day <= range.to
}

/** 一共几天（含两端）。 */
export function rangeDays({ from, to }: DayRange): number {
  return daysBetween(from, to) + 1
}

export type DayLimits = {
  /** 最早能选哪天（含）。 */
  min?: Day
  /** 最晚能选哪天（含），例如今天。 */
  max?: Day
  /** 范围最多几天（含两端）；已经点了开始日时，离它太远的日子不能选。 */
  maxDays?: number
}

/** 这一天能不能点。anchor：范围已经点了的开始日（还没点结束日）。 */
export function dayDisabled(day: Day, limits: DayLimits, anchor: Day | null = null): boolean {
  if (limits.min !== undefined && day < limits.min) return true
  if (limits.max !== undefined && day > limits.max) return true
  if (anchor !== null && limits.maxDays !== undefined && Math.abs(daysBetween(anchor, day)) + 1 > limits.maxDays) return true
  return false
}

/** 把一段日子收进能选的范围（快捷项用）：结束晚于 max 的截到 max，开始早于 min 的从 min 起；收完是空的返回 null。 */
export function clampRange(range: DayRange, limits: DayLimits): DayRange | null {
  const from = limits.min !== undefined && range.from < limits.min ? limits.min : range.from
  const to = limits.max !== undefined && range.to > limits.max ? limits.max : range.to
  if (from > to) return null
  if (limits.maxDays !== undefined && rangeDays({ from, to }) > limits.maxDays) return { from: addDays(to, -(limits.maxDays - 1)), to }
  return { from, to }
}

// ───────────────────────── 快捷项 ─────────────────────────

/** 快捷项：key 只用来区分（rangeShortcuts 给的是 today、7d、30d、period、previousPeriod；页面按场景给的自己起）。 */
export type RangeShortcut = { key: string; label: string; range: DayRange }

/** 快捷项用到的结算期：起止都是北京日期（含两端）。 */
export type PeriodSpan = { start_day: Day; end_day: Day }

/**
 * 快捷项：今天、近 7 天、近 30 天（都含今天），本结算期（包含今天的那一期，截到今天）、上一结算期（结束在本期之前、最近的一期）。
 * 结算期的起止用传进来的结算期数据；没有结算期数据（没给、或者一期都没有）时不列这两项，找不到对应的那一期时也不列。
 * 都按 limits 收过（例如截到今天、不超过最多天数），收完是空的不列。
 */
export function rangeShortcuts(today: Day, periods: readonly PeriodSpan[] | null, limits: DayLimits = {}): RangeShortcut[] {
  const out: RangeShortcut[] = []
  const push = (key: RangeShortcut['key'], label: string, range: DayRange) => {
    const clamped = clampRange(range, limits)
    if (clamped) out.push({ key, label, range: clamped })
  }
  push('today', '今天', { from: today, to: today })
  push('7d', '近 7 天', { from: addDays(today, -6), to: today })
  push('30d', '近 30 天', { from: addDays(today, -29), to: today })
  if (periods && periods.length > 0) {
    const current = periods.find((p) => p.start_day <= today && today <= p.end_day)
    if (current) push('period', '本结算期', { from: current.start_day, to: current.end_day < today ? current.end_day : today })
    const before = current?.start_day ?? addDays(today, 1)
    const previous = periods.filter((p) => p.end_day < before).reduce<PeriodSpan | null>((best, p) => (best === null || p.end_day > best.end_day ? p : best), null)
    if (previous) push('previousPeriod', '上一结算期', { from: previous.start_day, to: previous.end_day })
  }
  return out
}

export type DayShortcutKey = 'today' | 'yesterday' | 'tomorrow' | 'periodStart' | 'nextPeriodStart'

export type DayShortcut = { key: DayShortcutKey; label: string; day: Day }

const DAY_SHORTCUT_LABEL: Record<DayShortcutKey, string> = {
  today: '今天',
  yesterday: '昨天',
  tomorrow: '明天',
  periodStart: '本结算期第一天',
  nextPeriodStart: '下一结算期第一天',
}

/**
 * 选一个日子时的快捷项，按场景给哪几项（keys 的先后就是列出的先后）。本结算期是包含今天的那一期：有结算期数据时用数据里的起止，
 * 没有时按结算期的规则算（结算日 = 当月天数 − 9，同 lib/bjtime）。点不了的日子（limits 之外）不列。
 */
export function dayShortcuts(today: Day, keys: readonly DayShortcutKey[], limits: DayLimits = {}, periods: readonly PeriodSpan[] | null = null): DayShortcut[] {
  const current = periods?.find((p) => p.start_day <= today && today <= p.end_day) ?? null
  const rule = periodRange(periodOfDay(today))
  const span = current ? { start: current.start_day, end: current.end_day } : rule
  const dayOfKey: Record<DayShortcutKey, Day> = {
    today,
    yesterday: addDays(today, -1),
    tomorrow: addDays(today, 1),
    periodStart: span.start,
    nextPeriodStart: addDays(span.end, 1),
  }
  return keys.map((key) => ({ key, label: DAY_SHORTCUT_LABEL[key], day: dayOfKey[key] })).filter((s) => !dayDisabled(s.day, limits))
}

// ───────────────────────── 键盘 ─────────────────────────

/**
 * 键盘在日历里移动焦点（ARIA 日期选择器的约定）：左右一天，上下一周，Home / End 到这一周的周一 / 周日，
 * PageUp / PageDown 上个月 / 下个月的同一天（没有这一天的落到月底），加 Shift 是上一年 / 下一年。不认识的键返回 null。
 */
export function moveFocus(day: Day, key: string, shift = false): Day | null {
  switch (key) {
    case 'ArrowLeft':
      return addDays(day, -1)
    case 'ArrowRight':
      return addDays(day, 1)
    case 'ArrowUp':
      return addDays(day, -7)
    case 'ArrowDown':
      return addDays(day, 7)
    case 'Home':
      return addDays(day, -weekColumn(day))
    case 'End':
      return addDays(day, 6 - weekColumn(day))
    case 'PageUp':
    case 'PageDown': {
      const parsed = parseDay(day)
      if (!parsed) return null
      const target = shiftMonth({ year: parsed.year, month: parsed.month }, (key === 'PageUp' ? -1 : 1) * (shift ? 12 : 1))
      return formatCivil({ ...target, day: Math.min(parsed.day, daysInMonth(target.year, target.month)) })
    }
    default:
      return null
  }
}

/** 焦点落到 limits 外面时拉回来（键盘一路按到今天以后，停在今天）。 */
export function clampDay(day: Day, limits: DayLimits): Day {
  if (limits.min !== undefined && day < limits.min) return limits.min
  if (limits.max !== undefined && day > limits.max) return limits.max
  return day
}

// ───────────────────────── 给人看的写法 ─────────────────────────

/**
 * 范围选择器按钮上的字：「10-23 至 11-21」（跨年或不在今年的写全）、只有一头的「12-01 起」「到 12-07 为止」、同一天「12-07」；
 * 都没有时是空字符串（按钮上写占位）。传进来的不是日期的当没有。
 */
export function rangeButtonText(from: string, to: string, today: Day): string {
  const hasFrom = isDay(from)
  const hasTo = isDay(to)
  const short = (d: Day) => formatDaySpan(d, d, today).split(' 至 ')[0] ?? d
  if (hasFrom && hasTo) return from === to ? short(from) : formatDaySpan(from <= to ? from : to, from <= to ? to : from, today)
  if (hasFrom) return `${short(from)} 起`
  if (hasTo) return `到 ${short(to)} 为止`
  return ''
}

/** 读屏读的一天：「2026 年 12 月 7 日 周一」。 */
export function dayAriaLabel(day: Day): string {
  const parsed = parseDay(day)
  if (!parsed) return day
  return `${parsed.year} 年 ${parsed.month} 月 ${parsed.day} 日 周${WEEK_HEADS[weekColumn(day)] ?? ''}`
}
