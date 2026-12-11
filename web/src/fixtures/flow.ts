import type { Day, Platform, UnixSeconds } from '@/types/common'
import type { DayPoint, FlowSettings, SyncState, Totals } from '@/types/flow'

import { addDays, dayNumber, dayRange, periodRange, weekdayOf } from '../lib/bjtime.ts'
import { divRound } from '../lib/format.ts'
import { apportion, splitDaily, spread } from './apportion.ts'
import { NOW, TODAY } from './now.ts'

/*
 * 按天的流水（对应 flow_daily 表，按「组件 × 平台」）。
 * 2026-11 结算期（10-23 至 11-21）的数字照版式稿：稿 A 的每日柱是已设分成的组件合计，
 * 稿 C 的每日柱是齿轮工坊两个平台合计，各组件的合计见下面的 SERIES。
 * 其余日子按周内规律生成，再精确缩放到各结算期的总数；所有数字都是整数，加起来分毫不差。
 */

export type FlowRow = Totals & { component_id: number; platform: Platform; day: Day }

type SeriesSpec = {
  component_id: number
  platform: Platform
  /** 2026-11 结算期的净钻石、订单数、退款单数、退款钻石。 */
  net: number
  orders: number
  refunds: number
  refundDiamonds: number
}

/** 要拉流水的「组件 × 平台」。前 6 行有分成比例（稿 A/B 的组件），后 3 行是还没设分成的新作品。 */
const SERIES: readonly SeriesSpec[] = [
  { component_id: 1, platform: 'pe', net: 1_932_400, orders: 5_804, refunds: 64, refundDiamonds: 21_600 },
  { component_id: 1, platform: 'pc', net: 412_800, orders: 1_206, refunds: 13, refundDiamonds: 3_200 },
  { component_id: 2, platform: 'pe', net: 986_300, orders: 3_012, refunds: 33, refundDiamonds: 9_800 },
  { component_id: 3, platform: 'pe', net: 524_900, orders: 1_688, refunds: 19, refundDiamonds: 5_100 },
  { component_id: 4, platform: 'pe', net: 301_200, orders: 921, refunds: 10, refundDiamonds: 2_900 },
  { component_id: 5, platform: 'pe', net: 110_400, orders: 315, refunds: 3, refundDiamonds: 1_000 },
  { component_id: 7, platform: 'pe', net: 78_000, orders: 236, refunds: 3, refundDiamonds: 900 },
  { component_id: 8, platform: 'pe', net: 90_500, orders: 288, refunds: 3, refundDiamonds: 1_100 },
  { component_id: 9, platform: 'pe', net: 27_300, orders: 84, refunds: 1, refundDiamonds: 300 },
]

/** 稿 A：2026-11 结算期每日净钻石（已设分成的组件合计，30 天，合计 4,268,000）。 */
export const MOCKUP_A_DAILY: readonly number[] = [
  146_000, 192_000, 184_000, 112_000, 108_000, 112_000, 117_000, 144_000, 200_000, 188_000,
  114_000, 110_000, 115_000, 113_000, 148_000, 204_000, 193_000, 116_000, 106_000, 127_000,
  114_000, 145_000, 197_000, 186_000, 112_000, 105_000, 109_000, 111_000, 142_000, 198_000,
]

/** 稿 C：齿轮工坊（手机版 + 电脑版）2026-11 结算期每日净钻石（合计 2,345,200）。 */
export const MOCKUP_C_DAILY: readonly number[] = [
  80_300, 105_500, 101_100, 61_500, 59_400, 61_500, 64_300, 79_200, 109_900, 103_400,
  62_600, 60_400, 63_200, 62_100, 81_400, 112_100, 106_000, 63_700, 58_300, 69_800,
  62_600, 79_700, 108_200, 102_200, 61_500, 57_700, 59_800, 61_000, 78_000, 108_800,
]

/** 示例数据里最早有流水的日子（2026-09 结算期的第一天）。 */
export const FIRST_FLOW_DAY: Day = '2026-08-23'

/** 其余各段的净钻石总数（全部组件）。2026-10 的总数让 2026-11 正好「较上期 +8.2%」。 */
const SEGMENTS: readonly { from: Day; to: Day; total: number }[] = [
  { from: FIRST_FLOW_DAY, to: '2026-09-21', total: 3_871_200 },
  { from: '2026-09-22', to: '2026-10-22', total: 4_125_600 },
  { from: '2026-11-22', to: TODAY, total: 2_268_400 },
]

/** 周日到周六的相对销量（千分比）：周末明显高于工作日，和稿 A 的形状一致。 */
const WEEKDAY_WEIGHT = [1680, 1000, 965, 990, 1040, 1290, 1780] as const

function dayWeight(day: Day): number {
  const n = dayNumber(day)
  const jitter = ((n * 7919) % 61) - 30 // ±3% 的确定性抖动
  const weight = (WEEKDAY_WEIGHT[weekdayOf(day)] ?? 1000) * (1000 + jitter)
  // 今天只拉到 13:10，按全天的 45% 算
  return day === TODAY ? divRound(weight * 45, 100) : weight
}

const sumOf = (values: readonly number[]) => values.reduce((a, b) => a + b, 0)

/** 每个序列每天的净钻石：netBySeries[k][i] 对应 SERIES[k] 在 days[i]。 */
function buildNet(): { days: Day[]; net: number[][] } {
  const days: Day[] = []
  const net: number[][] = SERIES.map(() => [])
  const append = (segmentDays: Day[], parts: number[][]) => {
    days.push(...segmentDays)
    parts.forEach((part, k) => net[k]?.push(...part))
  }

  const [sep, oct, dec] = SEGMENTS
  const generated = (segment: (typeof SEGMENTS)[number]) => {
    const segmentDays = dayRange(segment.from, segment.to)
    const daily = spread(segment.total, segmentDays.map(dayWeight))
    const perSeries = apportion(
      segment.total,
      SERIES.map((s) => s.net),
    )
    return { segmentDays, parts: splitDaily(daily, perSeries) }
  }

  for (const segment of [sep, oct]) {
    if (!segment) continue
    const { segmentDays, parts } = generated(segment)
    append(segmentDays, parts)
  }

  // 2026-11：照版式稿拆分
  const nov = periodRange({ year: 2026, month: 11 })
  const novDays = dayRange(nov.start, nov.end)
  const gears = splitDaily(MOCKUP_C_DAILY, [1_932_400, 412_800])
  const othersDaily = MOCKUP_A_DAILY.map((a, i) => a - (MOCKUP_C_DAILY[i] ?? 0))
  const others = splitDaily(othersDaily, [986_300, 524_900, 301_200, 110_400])
  const unsharedDaily = spread(78_000 + 90_500 + 27_300, MOCKUP_A_DAILY)
  const unshared = splitDaily(unsharedDaily, [78_000, 90_500, 27_300])
  append(novDays, [...gears, ...others, ...unshared])

  if (dec) {
    const { segmentDays, parts } = generated(dec)
    append(segmentDays, parts)
  }
  return { days, net }
}

function buildRows(): FlowRow[] {
  const { days, net } = buildNet()
  const nov = periodRange({ year: 2026, month: 11 })
  const segmentOf = (day: Day) =>
    day >= nov.start && day <= nov.end ? 'nov' : (SEGMENTS.find((s) => day >= s.from && day <= s.to)?.from ?? '')

  const rows: FlowRow[] = []
  SERIES.forEach((spec, k) => {
    const series = net[k] ?? []
    // 订单、退款按净钻石的比例摊到每天；各段的合计按 2026-11 的比例换算
    const bySegment = new Map<string, number[]>()
    days.forEach((day, i) => {
      const key = segmentOf(day)
      const list = bySegment.get(key) ?? []
      list.push(i)
      bySegment.set(key, list)
    })
    for (const [key, indexes] of bySegment) {
      const segmentNet = indexes.map((i) => series[i] ?? 0)
      const total = sumOf(segmentNet)
      const scale = (novValue: number) => (key === 'nov' ? novValue : divRound(novValue * total, spec.net))
      const orders = spread(scale(spec.orders), segmentNet)
      const refunds = spread(scale(spec.refunds), segmentNet)
      const refundDiamonds = spread(scale(spec.refundDiamonds), segmentNet)
      indexes.forEach((dayIndex, j) => {
        const n = segmentNet[j] ?? 0
        const rd = refundDiamonds[j] ?? 0
        rows.push({
          component_id: spec.component_id,
          platform: spec.platform,
          day: days[dayIndex] ?? '',
          order_count: orders[j] ?? 0,
          refund_count: refunds[j] ?? 0,
          gross_diamonds: n + rd,
          refund_diamonds: rd,
          net_diamonds: n,
        })
      })
    }
  })
  return rows.toSorted((a, b) => (a.day < b.day ? -1 : a.day > b.day ? 1 : 0))
}

export const FLOW_ROWS: readonly FlowRow[] = buildRows()

/**
 * 设了跳过拉取、库里已有流水的平台（机械臂工具箱电脑版，设跳过之前拉到的几天）：不拉、不查缺口，流水页、组件的流水页签
 * 都不列（与服务端一样），结算期里照常计入（routes_periods.go 的 records[].skip_sync）。
 */
export const SKIPPED_FLOW_ROWS: readonly FlowRow[] = [
  { component_id: 13, platform: 'pc', day: '2026-11-25', order_count: 12, refund_count: 0, gross_diamonds: 3_840, refund_diamonds: 0, net_diamonds: 3_840 },
  { component_id: 13, platform: 'pc', day: '2026-11-26', order_count: 8, refund_count: 1, gross_diamonds: 2_560, refund_diamonds: 320, net_diamonds: 2_240 },
  { component_id: 13, platform: 'pc', day: '2026-11-28', order_count: 5, refund_count: 0, gross_diamonds: 1_600, refund_diamonds: 0, net_diamonds: 1_600 },
]

/** 库里某个「组件 × 平台」某一天的流水（流水争议用：库里的值）；没有这一行时为 undefined。 */
export function flowRowOn(componentId: number, platform: Platform, day: Day): FlowRow | undefined {
  return FLOW_ROWS.find((r) => r.component_id === componentId && r.platform === platform && r.day === day)
}

/** 把库里某一天的流水换成 totals（流水争议「采用上游的」）；库里没有这一天的（相邻日不可信）新写一行，按日子排在该在的位置。 */
export function replaceFlowDay(componentId: number, platform: Platform, day: Day, totals: Totals): void {
  const row = flowRowOn(componentId, platform, day)
  if (row) {
    Object.assign(row, totals)
    return
  }
  const rows = FLOW_ROWS as FlowRow[]
  const at = rows.findIndex((r) => r.day > day)
  rows.splice(at < 0 ? rows.length : at, 0, { component_id: componentId, platform, day, ...totals })
}

export const ZERO_TOTALS: Totals = {
  order_count: 0,
  refund_count: 0,
  gross_diamonds: 0,
  refund_diamonds: 0,
  net_diamonds: 0,
}

export function addTotals(a: Totals, b: Totals): Totals {
  return {
    order_count: a.order_count + b.order_count,
    refund_count: a.refund_count + b.refund_count,
    gross_diamonds: a.gross_diamonds + b.gross_diamonds,
    refund_diamonds: a.refund_diamonds + b.refund_diamonds,
    net_diamonds: a.net_diamonds + b.net_diamonds,
  }
}

type Filter = { componentIds: ReadonlySet<number>; platform?: Platform; from: Day; to: Day }

const matches = (row: FlowRow, f: Filter) =>
  f.componentIds.has(row.component_id) &&
  (f.platform === undefined || row.platform === f.platform) &&
  row.day >= f.from &&
  row.day <= f.to

/** 一段时间内的合计。 */
export function sumFlow(f: Filter): Totals {
  let totals = ZERO_TOTALS
  for (const row of FLOW_ROWS) if (matches(row, f)) totals = addTotals(totals, row)
  return totals
}

/** 每日序列，[from, to] 的每一天都有一项，没有数据的日子补 0（与 flow.Store.Daily 一致）。 */
export function dailyFlow(f: Filter): DayPoint[] {
  const byDay = new Map<Day, Totals>()
  for (const row of FLOW_ROWS) {
    if (matches(row, f)) byDay.set(row.day, addTotals(byDay.get(row.day) ?? ZERO_TOTALS, row))
  }
  return dayRange(f.from, f.to).map((day) => ({ day, ...(byDay.get(day) ?? ZERO_TOTALS) }))
}

/**
 * 「组件 × 平台」的拉取状态。旅行背包手机版连续 2 次超时；旧版材质包单独设了每 4 小时拉一次；
 * 方块家具（8 号）前些天有两天没拉全（拉过的范围照样到今天，实际只连续拉全到 11-29）。
 */
const syncStates: SyncState[] = SERIES.map((spec) => {
  const gap = spec.component_id === 8
  const base = {
    component_id: spec.component_id,
    platform: spec.platform,
    synced_from: FIRST_FLOW_DAY,
    synced_to: TODAY,
    covered_through: gap ? '2026-11-29' : TODAY,
    recent_missing_days: gap ? 2 : 0,
    // 没裁决的流水争议的天数由 fixtures/disputes 的 withRecentDisputes 按当时的争议算
    recent_disputed_days: 0,
  }
  if (spec.component_id === 3) {
    return {
      ...base,
      last_attempt_at: NOW - 30 * 60,
      last_success_at: NOW - 90 * 60,
      last_error: '连接网易开发者平台失败：请求超时',
      last_error_code: 'netease_error',
      failures: 2,
      next_due_at: NOW + 90 * 60,
    }
  }
  if (spec.component_id === 9) {
    return {
      ...base,
      last_attempt_at: NOW - 130 * 60,
      last_success_at: NOW - 130 * 60,
      last_error: '',
      last_error_code: '',
      failures: 0,
      next_due_at: NOW + 110 * 60,
    }
  }
  return { ...base, last_attempt_at: NOW, last_success_at: NOW, last_error: '', last_error_code: '', failures: 0, next_due_at: NOW + 30 * 60 }
})

/** 全部拉取状态（只读视图；示例数据模式下「立即拉取」会通过 recordSyncAttempt 就地更新）。 */
export const SYNC_STATES: readonly SyncState[] = syncStates

export function syncStateOf(componentId: number, platform: Platform): SyncState | null {
  return SYNC_STATES.find((s) => s.component_id === componentId && s.platform === platform) ?? null
}

/** 失败后的等待：逐次加倍，最长 6 小时（与 internal/flow 的 backoff 一致）。 */
export function backoffMinutes(intervalMinutes: number, failures: number): number {
  const max = 6 * 60
  let minutes = intervalMinutes
  for (let i = 1; i < failures && minutes < max; i++) minutes *= 2
  return Math.min(minutes, max)
}

export type SyncOutcome =
  | { ok: true; from: Day; to: Day; intervalMinutes: number }
  | { ok: false; error: string; code?: string; intervalMinutes: number }

/**
 * 记下一次拉取（示例数据模式下的「立即拉取」）：与 flow.Store 的 markSuccess / markFailure 一致——
 * 成功清零失败次数、扩展已拉取的日期范围、按间隔排下一次；失败记下原因、失败次数加一、按退避时间排下一次。
 * 这一次拉的日子从最近 62 天的开头就连上了的，「已拉全到」跟着到今天、缺口清零（示例里简单这样算）。
 * 这个「组件 × 平台」从没拉过时新建一条（最近 62 天全缺）。返回更新后的状态。
 */
export function recordSyncAttempt(componentId: number, platform: Platform, at: UnixSeconds, outcome: SyncOutcome): SyncState {
  const index = syncStates.findIndex((s) => s.component_id === componentId && s.platform === platform)
  const previous: SyncState = syncStates[index] ?? {
    component_id: componentId,
    platform,
    last_attempt_at: 0,
    last_success_at: 0,
    last_error: '',
    last_error_code: '',
    failures: 0,
    next_due_at: 0,
    synced_from: '',
    synced_to: '',
    covered_through: '',
    recent_missing_days: 61,
    recent_disputed_days: 0,
  }
  let next: SyncState
  if (outcome.ok) {
    const closes = previous.covered_through !== '' && outcome.from <= addDays(previous.covered_through, 1)
    next = {
      ...previous,
      last_attempt_at: at,
      last_success_at: at,
      last_error: '',
      last_error_code: '',
      failures: 0,
      next_due_at: at + outcome.intervalMinutes * 60,
      synced_from: previous.synced_from === '' || outcome.from < previous.synced_from ? outcome.from : previous.synced_from,
      synced_to: outcome.to > previous.synced_to ? outcome.to : previous.synced_to,
      covered_through: closes ? outcome.to : previous.covered_through,
      recent_missing_days: closes ? 0 : previous.recent_missing_days,
    }
  } else {
    const failures = previous.failures + 1
    next = {
      ...previous,
      last_attempt_at: at,
      last_error: outcome.error,
      last_error_code: outcome.code ?? '',
      failures,
      next_due_at: at + backoffMinutes(outcome.intervalMinutes, failures) * 60,
    }
  }
  if (index >= 0) syncStates[index] = next
  else syncStates.push(next)
  return next
}

/** 拉取计划的全局设置：与 flow.DefaultSettings 相同。 */
export const FLOW_SETTINGS: FlowSettings = {
  enabled: true,
  default_interval_minutes: 30,
  backfill_days: 35,
  backfill_hour: 4,
  listings_refresh_minutes: 15,
}
