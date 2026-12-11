/*
 * 流水页的纯逻辑：时间范围（快捷范围和自定义）、地址栏里的筛选条件、按网易账号 / 组件 / 平台筛选和合计。
 * 本文件只用相对路径 + .ts 导入运行时代码，node --test 可以直接加载。
 */
import type { Day, Platform } from '@/types/common'
import type { ComponentFlow, FlowQuery, PlatformFlow, Totals } from '@/types/flow'

import { addDays, daysBetween, isDay, periodLabel, periodOfDay, periodRange, previousMonth, type YearMonth } from '../../lib/bjtime.ts'
import { formatMonthDay } from '../../lib/format.ts'

/** 一次最多查多少天（含两端），与 internal/api/routes_flow.go 的 maxFlowDays 一致：一整年（闰年 366 天）。 */
export const MAX_FLOW_DAYS = 366

// ───────────────────────── 时间范围 ─────────────────────────

/**
 * 快捷范围。本期、上期按结算期的规则算（结算日 = 当月天数 − 9，见 lib/bjtime），和结算期页、总览说的是同一段日子；
 * 截到今天的几个（本期、近 N 天、今年）都含今天。
 */
export type RangePreset = 'current' | 'previous' | '30d' | '90d' | 'year'

export const RANGE_PRESETS: readonly { value: RangePreset; label: string }[] = [
  { value: 'current', label: '本期' },
  { value: 'previous', label: '上期' },
  { value: '30d', label: '近 30 天' },
  { value: '90d', label: '近 90 天' },
  { value: 'year', label: '今年' },
]

/**
 * 默认看上期：最近一个已经结束的结算期，数字不会再变（除了退款回补），也是该录入到账、计算分成的那一期。
 * 和总览、组件页的默认一致（12-07 看的都是 2026-11 结算期），从总览点「查看全部流水」过来，数字对得上。
 */
const DEFAULT_PRESET: RangePreset = 'previous'

export type FlowRange = {
  /** 快捷范围；自定义的为 null。 */
  preset: RangePreset | null
  from: Day
  to: Day
  /** 给人看的名字：「2026-11 结算期」「近 30 天」「今年」「自定义范围」。 */
  label: string
  /** 「10-23 至 11-21」，截到今天的写「11-22 至今天」。 */
  span: string
  /** 一共几天（含两端）。 */
  days: number
  /** 这段时间正好是一个结算期（进行中的截到今天）时，是哪个月的。 */
  period: YearMonth | null
}

/**
 * 「10-23 至 11-21」；截到今天的写「11-08 至今天」。跨年或者不在今年的带上年份（「2025-12-08 至今天」），
 * 免得看不出是哪一年。
 */
export function spanText(from: Day, to: Day, today: Day): string {
  const withYear = from.slice(0, 4) !== to.slice(0, 4) || from.slice(0, 4) !== today.slice(0, 4)
  const show = (d: Day) => (withYear ? d : formatMonthDay(d))
  if (from === to) return to === today ? '今天' : show(from)
  return to === today ? `${show(from)} 至今天` : `${show(from)} 至 ${show(to)}`
}

/** 这段日子正好是一个结算期吗（进行中的那一期截到今天也算）。 */
function periodOfRange(from: Day, to: Day, today: Day): YearMonth | null {
  const ym = periodOfDay(from)
  const { start, end } = periodRange(ym)
  if (from !== start) return null
  if (to === end || (to === today && today < end)) return ym
  return null
}

function makeRange(preset: RangePreset | null, from: Day, to: Day, today: Day, name?: string): FlowRange {
  const period = periodOfRange(from, to, today)
  let label = name ?? '自定义范围'
  if (period && (preset === null || preset === 'current' || preset === 'previous')) {
    // 截到今天的（含结算日当天）还没结束
    label = `${periodLabel(period)} 结算期${to < periodRange(period).end || to === today ? '（进行中）' : ''}`
  }
  return { preset, from, to, label, span: spanText(from, to, today), days: daysBetween(from, to) + 1, period }
}

/** 快捷范围对应的日期。 */
export function presetRange(preset: RangePreset, today: Day): FlowRange {
  switch (preset) {
    case 'current': {
      const { start } = periodRange(periodOfDay(today))
      return makeRange(preset, start, today, today)
    }
    case 'previous': {
      const { start, end } = periodRange(previousMonth(periodOfDay(today)))
      return makeRange(preset, start, end, today)
    }
    case '30d':
      return makeRange(preset, addDays(today, -29), today, today, '近 30 天')
    case '90d':
      return makeRange(preset, addDays(today, -89), today, today, '近 90 天')
    case 'year':
      return makeRange(preset, `${today.slice(0, 4)}-01-01`, today, today, '今年')
  }
}

/**
 * 检查自定义范围，不对时返回一行校验错误：日期要完整、开始不晚于结束、最多 366 天（与接口的 400 同一套规则）。
 */
export function checkRange(from: string, to: string): string | null {
  if (!isDay(from) || !isDay(to)) return '日期不完整'
  if (from > to) return '开始晚于结束'
  if (daysBetween(from, to) + 1 > MAX_FLOW_DAYS) return `最多 ${MAX_FLOW_DAYS} 天`
  return null
}

/** 自定义范围（调用方先用 checkRange 检查过）。正好等于某个快捷范围时按快捷范围显示。 */
export function customRange(from: Day, to: Day, today: Day): FlowRange {
  for (const { value } of RANGE_PRESETS) {
    const preset = presetRange(value, today)
    if (preset.from === from && preset.to === to) return preset
  }
  return makeRange(null, from, to, today)
}

// ───────────────────────── 地址栏里的筛选条件 ─────────────────────────

export type PlatformChoice = 'all' | Platform

export type FlowFilter = {
  range: FlowRange
  /** 只看这个网易账号下的组件；null = 全部。 */
  account: number | null
  /** 只看这个组件；null = 全部。 */
  component: number | null
  platform: PlatformChoice
  /** 地址里的日期范围不对，已经换成了默认范围。 */
  rangeFallback: boolean
}

const positiveInt = (value: string | null): number | null => {
  if (value === null || !/^\d+$/.test(value)) return null
  const n = Number(value)
  return Number.isSafeInteger(n) && n > 0 ? n : null
}

/**
 * 从地址栏读筛选条件：?range=current|30d|90d|year（默认的上期不写）或 ?from=&to=（自定义），
 * ?account=、?component=、?platform=pe|pc。不认识的值按没写处理；自定义范围不对时换成默认范围。
 */
export function readFlowFilter(params: URLSearchParams, today: Day): FlowFilter {
  const from = params.get('from')
  const to = params.get('to')
  let range: FlowRange
  let rangeFallback = false
  if (from !== null || to !== null) {
    if (from !== null && to !== null && checkRange(from, to) === null) {
      range = customRange(from, to, today)
    } else {
      range = presetRange(DEFAULT_PRESET, today)
      rangeFallback = true
    }
  } else {
    const preset = RANGE_PRESETS.find((p) => p.value === params.get('range'))?.value ?? DEFAULT_PRESET
    range = presetRange(preset, today)
  }
  const platform = params.get('platform')
  return {
    range,
    account: positiveInt(params.get('account')),
    component: positiveInt(params.get('component')),
    platform: platform === 'pe' || platform === 'pc' ? platform : 'all',
    rangeFallback,
  }
}

export type FlowFilterChange = {
  /** 换成快捷范围，或者自定义的起止日期。 */
  range?: RangePreset | { from: Day; to: Day }
  account?: number | null
  component?: number | null
  platform?: PlatformChoice
}

/** 把改动写回地址栏参数（默认值不写），别的参数（如示例身份）原样保留。 */
export function writeFlowFilter(prev: URLSearchParams, change: FlowFilterChange): URLSearchParams {
  const next = new URLSearchParams(prev)
  if (change.range !== undefined) {
    next.delete('range')
    next.delete('from')
    next.delete('to')
    if (typeof change.range === 'string') {
      if (change.range !== DEFAULT_PRESET) next.set('range', change.range)
    } else {
      next.set('from', change.range.from)
      next.set('to', change.range.to)
    }
  }
  const setOrDelete = (key: string, value: string | null) => (value === null ? next.delete(key) : next.set(key, value))
  if (change.account !== undefined) setOrDelete('account', change.account === null ? null : String(change.account))
  if (change.component !== undefined) setOrDelete('component', change.component === null ? null : String(change.component))
  if (change.platform !== undefined) setOrDelete('platform', change.platform === 'all' ? null : change.platform)
  return next
}

/** 每日序列和导出用的查询条件（接口的筛选参数）。 */
export function flowQueryOf(filter: Pick<FlowFilter, 'range' | 'account' | 'component' | 'platform'>): FlowQuery {
  return {
    from: filter.range.from,
    to: filter.range.to,
    ...(filter.component === null ? {} : { component_id: filter.component }),
    ...(filter.platform === 'all' ? {} : { platform: filter.platform }),
    ...(filter.account === null ? {} : { account_id: filter.account }),
  }
}

// ───────────────────────── 按组件的表 ─────────────────────────

const ZERO: Totals = { order_count: 0, refund_count: 0, gross_diamonds: 0, refund_diamonds: 0, net_diamonds: 0 }

function addTotals(a: Totals, b: Totals): Totals {
  return {
    order_count: a.order_count + b.order_count,
    refund_count: a.refund_count + b.refund_count,
    gross_diamonds: a.gross_diamonds + b.gross_diamonds,
    refund_diamonds: a.refund_diamonds + b.refund_diamonds,
    net_diamonds: a.net_diamonds + b.net_diamonds,
  }
}

/** 组件名为空（网易没给名字）时退回作品 ID。 */
export const componentLabel = (row: Pick<ComponentFlow, 'name' | 'item_id'>) => row.name || row.item_id

/** 表里的一行：只含选中的平台（看合计时是这个组件拉流水的全部平台）。 */
export type FlowRow = {
  flow: ComponentFlow
  platforms: PlatformFlow[]
  /** 选中的平台的合计。 */
  totals: Totals
}

/**
 * 按网易账号、组件、平台筛选（和接口按 account_id、component_id、platform 筛的结果一样：
 * 只看某个平台时，没有这个平台的组件不列，数字只算这个平台），按净钻石从多到少，相同的按组件 id。
 */
export function flowRows(flows: readonly ComponentFlow[], filter: Pick<FlowFilter, 'account' | 'component' | 'platform'>): FlowRow[] {
  const rows: FlowRow[] = []
  for (const flow of flows) {
    if (filter.account !== null && flow.account_id !== filter.account) continue
    if (filter.component !== null && flow.component_id !== filter.component) continue
    const platforms = flow.platforms.filter((p) => filter.platform === 'all' || p.platform === filter.platform)
    if (platforms.length === 0) continue
    rows.push({ flow, platforms, totals: platforms.reduce((t, p) => addTotals(t, p.totals), ZERO) })
  }
  return rows.toSorted((a, b) => b.totals.net_diamonds - a.totals.net_diamonds || a.flow.component_id - b.flow.component_id)
}

export function sumRows(rows: readonly FlowRow[]): Totals {
  return rows.reduce((t, r) => addTotals(t, r.totals), ZERO)
}

/** 各平台的净钻石合计（只算选中的行和平台）。 */
export function netByPlatform(rows: readonly FlowRow[]): Record<Platform, number> {
  const out: Record<Platform, number> = { pe: 0, pc: 0 }
  for (const r of rows) for (const p of r.platforms) out[p.platform] += p.totals.net_diamonds
  return out
}

// ───────────────────────── 下拉里的选项 ─────────────────────────

const collator = new Intl.Collator('zh-Hans-CN')

/** 出现过的网易账号，按账号 id。 */
export function accountOptions(flows: readonly ComponentFlow[]): { id: number; label: string }[] {
  const byId = new Map<number, string>()
  for (const f of flows) byId.set(f.account_id, f.account_label)
  return [...byId.entries()].toSorted(([a], [b]) => a - b).map(([id, label]) => ({ id, label }))
}

/** 组件（选了账号时只列这个账号下的），按名字排；没有名字的（显示作品 ID）排在最后。 */
export function componentOptions(
  flows: readonly ComponentFlow[],
  account: number | null,
): { id: number; label: string; account_label: string }[] {
  return flows
    .filter((f) => account === null || f.account_id === account)
    .map((f) => ({ id: f.component_id, label: componentLabel(f), account_label: f.account_label, named: f.name !== '' }))
    .toSorted((a, b) => (a.named === b.named ? collator.compare(a.label, b.label) : a.named ? -1 : 1))
    .map(({ id, label, account_label }) => ({ id, label, account_label }))
}

/** 这批数字最近一次拉取成功的时间（0 = 还没拉取过）。 */
export function latestSuccess(rows: readonly FlowRow[]): number {
  let latest = 0
  for (const r of rows) for (const p of r.platforms) latest = Math.max(latest, p.sync?.last_success_at ?? 0)
  return latest
}

/**
 * 「上次拉取」一格要显示什么：有平台连续失败就是失败（带最近一次尝试的时间）；否则是各平台里最早的那次成功
 * （数字至少新到这个时候）；有平台还没拉取过就是 never。
 */
export function syncSummary(row: FlowRow): { kind: 'failed'; at: number } | { kind: 'ok'; at: number } | { kind: 'never' } {
  const syncs = row.platforms.flatMap((p) => (p.sync ? [p.sync] : []))
  const failing = syncs.find((s) => s.failures > 0)
  if (failing) return { kind: 'failed', at: failing.last_attempt_at }
  const oldest = Math.min(...syncs.map((s) => s.last_success_at))
  return syncs.length > 0 && oldest > 0 ? { kind: 'ok', at: oldest } : { kind: 'never' }
}

/** 按组件的表可以排序的列。 */
export type FlowSortKey = 'name' | 'account' | 'platform' | 'orders' | 'refunds' | 'refundDiamonds' | 'net' | 'share' | 'synced'

/** 各列第一次点的方向：名称、账号、平台升序，数额、时间降序。 */
export const FLOW_COLUMNS = {
  name: 'asc',
  account: 'asc',
  platform: 'asc',
  orders: 'desc',
  refunds: 'desc',
  refundDiamonds: 'desc',
  net: 'desc',
  share: 'desc',
  synced: 'desc',
} as const

/**
 * 一行在某一列上用来排序的值：名称按显示的名字（没有名字的是作品 ID）；平台按「PE PC」这样的写法；占比和净钻石同一个顺序；
 * 上次拉取按时刻（失败的按失败的时刻），从没拉过的是 null（排在最后）。
 */
export function flowSortValue(row: FlowRow, key: FlowSortKey): string | number | null {
  switch (key) {
    case 'name':
      return componentLabel(row.flow)
    case 'account':
      return row.flow.account_label
    case 'platform':
      return row.platforms.map((p) => p.platform.toUpperCase()).join(' ')
    case 'orders':
      return row.totals.order_count
    case 'refunds':
      return row.totals.refund_count
    case 'refundDiamonds':
      return row.totals.refund_diamonds
    case 'net':
    case 'share':
      return row.totals.net_diamonds
    case 'synced': {
      const s = syncSummary(row)
      return s.kind === 'never' ? null : s.at
    }
  }
}
