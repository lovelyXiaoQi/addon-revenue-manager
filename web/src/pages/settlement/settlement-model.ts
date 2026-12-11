/*
 * 年终结算页的纯逻辑：地址栏里的年份、年份下拉（以实际数据为准）、合计。
 * 本文件只用相对路径 + .ts 导入运行时代码，node --test 可以直接加载。
 */
import type { Day, Fen } from '@/types/common'
import type { YearRow } from '@/types/payments'

/**
 * 接口接受的年份范围（ledger.YearEnd）：2000–2100；有更早的数据时放宽到有数据的最早一年（不够早的服务端回答 400 bad_year）。
 * 地址里的年份只挡明显写错的（不是四位数、晚于 2100）。
 */
export const MIN_YEAR = 2000
export const MAX_YEAR = 2100
const EARLIEST_YEAR = 1000
/** 有数据的年份还没取到（或取不到）时，下拉往前列几年（含今年）。 */
const FALLBACK_YEARS = 10

export const currentYear = (today: Day) => Number(today.slice(0, 4))

/** ?year=2025；没写、写错、晚于 2100 时是今年（2000 年以前的交给服务端：有更早的数据时能打开）。 */
export function readYear(params: URLSearchParams, today: Day): number {
  const raw = params.get('year')
  const year = raw !== null && /^\d{4}$/.test(raw) ? Number(raw) : Number.NaN
  return year >= EARLIEST_YEAR && year <= MAX_YEAR ? year : currentYear(today)
}

/** 写回地址栏：今年不写。 */
export function writeYear(prev: URLSearchParams, year: number, today: Day): URLSearchParams {
  const next = new URLSearchParams(prev)
  if (year === currentYear(today)) next.delete('year')
  else next.set('year', String(year))
  return next
}

/**
 * 年份下拉，以实际数据为准：GET /api/years（有结算期或打款的年份：应得按结算期所属的年份、已付按打款日期）加上今年，新的在前；
 * 中间没有数据的年份不列。还没取到、或者取不到时，退回今年往前 10 年。地址里带来的年份总会列上。
 */
export function yearChoices(today: Day, selected: number, years?: readonly number[] | null): number[] {
  const current = currentYear(today)
  const set = new Set<number>([current, selected])
  if (years) {
    for (const y of years) if (y >= EARLIEST_YEAR && y <= MAX_YEAR) set.add(y)
  } else {
    for (let y = current; y > current - FALLBACK_YEARS && y >= MIN_YEAR; y--) set.add(y)
  }
  return [...set].toSorted((a, b) => b - a)
}

/** ‹ › 换到下拉里相邻的那一年（跳过中间没有数据的年份）；已经是最早 / 最晚的一年时为 null。 */
export function adjacentYear(choices: readonly number[], year: number, step: -1 | 1): number | null {
  const candidates = choices.filter((y) => (step < 0 ? y < year : y > year))
  if (candidates.length === 0) return null
  return step < 0 ? Math.max(...candidates) : Math.min(...candidates)
}

export type YearTotals = { earned: Fen; paid: Fen; surplus: Fen; members: number; inactive: number; over: number }

/** 各列合计，以及有几位停用的、几位这一年打多了。 */
export function yearTotals(rows: readonly YearRow[]): YearTotals {
  const totals: YearTotals = { earned: 0, paid: 0, surplus: 0, members: rows.length, inactive: 0, over: 0 }
  for (const r of rows) {
    totals.earned += r.earned_fen
    totals.paid += r.paid_fen
    totals.surplus += r.surplus_fen
    if (!r.is_active) totals.inactive++
    if (r.surplus_fen < 0) totals.over++
  }
  return totals
}

// ───────────────────────── 排序 ─────────────────────────

export type SettlementSortKey = 'name' | 'earned' | 'paid' | 'surplus' | 'status'

export const SETTLEMENT_COLUMNS = { name: 'asc', earned: 'desc', paid: 'desc', surplus: 'desc', status: 'asc' } as const

/** 状态的先后：待付的在前，超付的、结清的在后；这一年没有往来的（显示「—」）是空值。 */
export function settlementSortValue(r: YearRow, key: SettlementSortKey): string | number | null {
  switch (key) {
    case 'name':
      return r.name
    case 'earned':
      return r.earned_fen
    case 'paid':
      return r.paid_fen
    case 'surplus':
      return r.surplus_fen
    case 'status':
      if (r.earned_fen === 0 && r.paid_fen === 0) return null
      return r.surplus_fen > 0 ? 0 : r.surplus_fen < 0 ? 1 : 2
  }
}
