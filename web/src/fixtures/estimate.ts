import type { Day, Platform, UnixSeconds } from '@/types/common'
import type {
  AccountEstimate,
  Estimate,
  EstimateDeductions,
  EstimateFlow,
  EstimateHistory,
  EstimateHistoryItem,
  EstimateMember,
  EstimateModel,
  EstimateReversal,
  EstimateSettings,
  NeteaseStatement,
  PeriodStatement,
  StatementCompareWindow,
  StatementFilter,
  StatementList,
  StatementRead,
  StatementWindow,
} from '@/types/estimate'
import type { Coverage, Deduction, StatementCheck } from '@/types/periods'

import { addDays, dayRange, daysBetween, parseDay, periodLabel, periodRange, settlementDay, startOfDay, type YearMonth } from '../lib/bjtime.ts'
import { accountById, accountLabel } from './accounts.ts'
import { COMPONENTS, shareSetOn } from './components.ts'
import { settle, type SampleDeduction, type SettleRow } from './deductions.ts'
import type { DistributeItem } from './distribute.ts'
import {
  CAP_DIAMONDS,
  DEFAULT_ECO_PPM,
  MAX_LOOKBACK,
  PAY_TYPE_WITHHOLD,
  compute,
  pickRate,
  project,
  reverse,
  tax,
  type Candidate,
  type ModelItem,
} from './estimate-model.ts'
import { FLOW_ROWS, SKIPPED_FLOW_ROWS } from './flow.ts'
import { memberName } from './members.ts'
import { NOW, TODAY } from './now.ts'
import { deductionsFor, freshPeriodDetails } from './periods.ts'

/*
 * 收益预估、网易结算单的示例数据（internal/api/routes_estimate.go 的三个接口、结算期详情里的 statement）。
 * 金额全是编的；流水取 fixtures/flow 的（与流水页、结算期页对得上），只有一处例外：
 * - 本期预估里账号 1 手机版这一期（2026-12，11-22 起）的销量放大到 BOOST 倍：到昨天近 3,000 万钻，外推 6,000 多万钻、
 *   会过 5000 万钻，主数字用不含激励的那组（流水页、结算期页上的这一期，结算单的对照，还是 fixtures/flow 的数）。
 * 结算单按「真实的」生态费率倒着编：税前收益 = W × (1 − e) + 激励 + 畅玩计划，所以按结算期反推正好得回 e；
 * 按自然月反推时 W 不一样，得出另一个数，或者因为那段日子有流水争议、缺口而无效。
 *
 * - 账号 1：企业自行开票；2026-11 结算单「结算中」，之前的「已打款」；2026-11 那段日子有没裁决的流水争议，反推无效，
 *   往前用 2026-10 的；
 * - 账号 2：个人自备税票（不估税）；2026-10 那张先是「结算信息待更正」，之后网易重出了一张、不再列出旧的（listed 为假，
 *   对照里 not_listed）；2026-11 那张「结算信息待更正」（bad_status），往前用 2026-10 重出的那张；读结算单连续失败（登录已失效）；
 * - 账号 3：个人代扣代缴，几十万钻：有分成返还、模组激励，估税；2026-09 网易列着两张（ambiguous，结算期详情里两张都列）；
 *   2026-11 那段日子有缺口；读结算单连续失败（未登录）。
 * 设定（时间窗、手动费率）可以改，改了预估、对照跟着变（刷新页面复原）。
 * 本文件只用相对路径 + .ts 后缀导入运行时代码，node --test 可以直接加载。
 */

/** 示例里账号 1 手机版这一期的销量倍数（见文件开头）。 */
const BOOST = { account_id: 1, platform: 'pe' as Platform, from: '2026-11-22', factor: 30 }

/** 今天的流水最近一次拉到的时刻（不计入预估）。 */
const TODAY_SYNCED_AT = NOW - 10 * 60

/** 各网易账号的结算类型（网易的原文，读结算单时记下）。 */
const PAY_TYPES: Readonly<Record<number, string>> = { 1: 'company_owned', 2: 'individual_owned', 3: PAY_TYPE_WITHHOLD }

const payTypeOf = (accountId: number): string | null => PAY_TYPES[accountId] ?? null

// ───────────────────────── 设定 ─────────────────────────

let settings: EstimateSettings = { window: 'period', eco_rate_ppm: null }

export function estimateSettings(): EstimateSettings {
  return { ...settings }
}

/** 保存设定；返回改了的项（审计详情）。和现在的完全一样时返回 null。 */
export function saveEstimateSettings(next: EstimateSettings): Record<string, unknown> | null {
  const changes: Record<string, unknown> = {}
  if (next.window !== settings.window) changes.window = next.window
  if (next.eco_rate_ppm !== settings.eco_rate_ppm) changes.eco_rate_ppm = next.eco_rate_ppm
  if (Object.keys(changes).length === 0) return null
  settings = { ...next }
  return changes
}

// ───────────────────────── 时间窗与流水 ─────────────────────────

/** 结算单的月份 month 在时间窗 window 下对的那段日子（statements.MonthRange）。 */
export function monthRange(month: string, window: StatementWindow): { from: Day; to: Day } {
  const ym = monthOf(month)
  if (window === 'period') {
    const r = periodRange(ym)
    return { from: r.start, to: r.end }
  }
  const from = `${month}-01`
  const last = settlementDay(ym.year, ym.month) + 9
  return { from, to: `${month}-${String(last).padStart(2, '0')}` }
}

function monthOf(month: string): YearMonth {
  return { year: Number(month.slice(0, 4)), month: Number(month.slice(5, 7)) }
}

/** month 往前 n 个月（statements.PrevMonth）。 */
export function prevMonth(month: string, n: number): string {
  const ym = monthOf(month)
  const index = ym.year * 12 + (ym.month - 1) - n
  return periodLabel({ year: Math.floor(index / 12), month: (index % 12) + 1 })
}

/** 网易账号在平台里的顺序。 */
const accountOrder = (id: number) => accountById(id)?.sort_order ?? id

type Listing = { id: number; component_id: number; name: string; item_id: string; account_id: number; platform: Platform; skip: boolean }

/** 全部「组件 × 平台」，按账号顺序、平台（手机版在前）、组件。编号是组件 × 10 + 平台（1 手机版、2 电脑版）。 */
function listings(): Listing[] {
  const out: Listing[] = []
  for (const c of COMPONENTS) {
    for (const p of c.platforms) {
      out.push({
        id: c.id * 10 + (p.platform === 'pe' ? 1 : 2),
        component_id: c.id,
        name: c.name,
        item_id: p.item_id,
        account_id: c.account_id,
        platform: p.platform,
        skip: p.skip_sync,
      })
    }
  }
  return out.toSorted(
    (a, b) => accountOrder(a.account_id) - accountOrder(b.account_id) || (a.platform === b.platform ? 0 : a.platform === 'pe' ? -1 : 1) || a.component_id - b.component_id,
  )
}

type DayFlow = { day: Day; net: number; gross: number }

/** 各「组件 × 平台」每天的净钻石、总钻石（含跳过拉取之前已有的），每次请求现取（流水争议裁决会改 FLOW_ROWS）。 */
function flowIndex(): Map<string, DayFlow[]> {
  const index = new Map<string, DayFlow[]>()
  for (const r of [...FLOW_ROWS, ...SKIPPED_FLOW_ROWS]) {
    const key = `${r.component_id}:${r.platform}`
    const list = index.get(key) ?? []
    list.push({ day: r.day, net: r.net_diamonds, gross: r.gross_diamonds })
    index.set(key, list)
  }
  return index
}

type Totals = { net: number; gross: number }

function totalsIn(index: Map<string, DayFlow[]>, l: Listing, from: Day, to: Day, boosted: boolean): Totals {
  let net = 0
  let gross = 0
  const boost = boosted && l.account_id === BOOST.account_id && l.platform === BOOST.platform
  for (const f of index.get(`${l.component_id}:${l.platform}`) ?? []) {
    if (f.day < from || f.day > to) continue
    const k = boost && f.day >= BOOST.from ? BOOST.factor : 1
    net += f.net * k
    gross += f.gross * k
  }
  return { net, gross }
}

type WindowAccount = { account_id: number; platform: Platform; listings: { listing: Listing; totals: Totals }[]; totals: Totals }

/**
 * 一段日子里各「账号 × 平台」的流水（ledger.Window）：有「组件 × 平台」的都列，账号顺序、手机版在前。
 * boosted：本期预估用的流水（账号 1 手机版放大，见文件开头）；结算单的对照、反推都用原样的流水。
 */
function windowAccounts(index: Map<string, DayFlow[]>, from: Day, to: Day, boosted = false): WindowAccount[] {
  const out: WindowAccount[] = []
  for (const l of listings()) {
    let a = out.find((x) => x.account_id === l.account_id && x.platform === l.platform)
    if (!a) {
      a = { account_id: l.account_id, platform: l.platform, listings: [], totals: { net: 0, gross: 0 } }
      out.push(a)
    }
    const totals = totalsIn(index, l, from, to, boosted)
    a.listings.push({ listing: l, totals })
    a.totals = { net: a.totals.net + totals.net, gross: a.totals.gross + totals.gross }
  }
  return out
}

const modelItems = (a: WindowAccount): ModelItem[] => a.listings.map(({ listing, totals }) => ({ id: listing.id, diamonds: totals.net }))

// ───────────────────────── 流水齐不齐（取结算期详情的 coverage）─────────────────────────

/** 「2026-11-20~2026-11-21」「2026-12-03」→ 日子。 */
function rangeDays(range: string): Day[] {
  const [from = '', to = from] = range.split('~')
  return parseDay(from) && parseDay(to) ? dayRange(from, to) : []
}

/** coverage 里流水不齐的日子（拦计算的缺口、没裁决的争议、关联日）。 */
function coverageBadDays(c: Coverage): Day[] {
  return [
    ...c.gaps.filter((g) => g.blocking).flatMap((g) => g.ranges.flatMap(rangeDays)),
    ...c.disputes.map((d) => d.day),
    ...c.links.map((k) => k.day),
  ]
}

type Coverages = { byPeriod: Map<string, Map<string, Coverage>>; bad: Map<string, Set<Day>> }

/** 各结算期各「账号 × 平台」的 coverage，和各「账号 × 平台」全部流水不齐的日子。 */
function coverages(): Coverages {
  const byPeriod = new Map<string, Map<string, Coverage>>()
  const bad = new Map<string, Set<Day>>()
  for (const d of freshPeriodDetails()) {
    const rows = new Map<string, Coverage>()
    for (const a of d.accounts) {
      if (!a.coverage) continue
      const key = `${a.account_id}:${a.platform}`
      rows.set(key, a.coverage)
      const days = bad.get(key) ?? new Set<Day>()
      for (const day of coverageBadDays(a.coverage)) days.add(day)
      bad.set(key, days)
    }
    byPeriod.set(periodLabel(d.period), rows)
  }
  return { byPeriod, bad }
}

/** 这段日子已经过完、流水齐（Window.Ended && WindowAccount.Complete）。 */
function windowComplete(cov: Coverages, accountId: number, platform: Platform, from: Day, to: Day): boolean {
  if (to >= TODAY) return false
  const days = cov.bad.get(`${accountId}:${platform}`)
  return ![...(days ?? [])].some((d) => d >= from && d <= to)
}

/** coverage 里 [from, to] 之间流水不齐的日子（去重、从早到晚，ledger.badDays）。 */
function badDayList(c: Coverage | undefined, from: Day, to: Day): Day[] {
  if (!c) return []
  return [...new Set(coverageBadDays(c).filter((d) => d >= from && d <= to))].toSorted()
}

function flowView(c: Coverage | undefined, a: WindowAccount, from: Day, to: Day): EstimateFlow {
  if (!c) {
    return {
      complete: true,
      components: a.listings.filter((l) => !l.listing.skip).length,
      incomplete: 0,
      missing_days: 0,
      disputed_days: 0,
      linked_days: 0,
      bad_days: 0,
      gaps: [],
    }
  }
  const bad = badDayList(c, from, to)
  return {
    complete: !(c.incomplete > 0 || c.disputed_days > 0 || c.linked_days > 0),
    components: c.components,
    incomplete: c.incomplete,
    missing_days: c.missing_days,
    disputed_days: c.disputed_days,
    linked_days: c.linked_days,
    bad_days: bad.length,
    gaps: c.gaps
      .filter((g) => g.blocking)
      .map((g) => ({ component_id: g.component_id, name: g.name, item_id: g.item_id, missing_days: g.missing_days, ranges: g.ranges })),
  }
}

// ───────────────────────── 结算单 ─────────────────────────

type Seed = {
  id: number
  account_id: number
  platform: Platform
  month: string
  status: string
  /** 编数用的「真实」生态费率。 */
  eco: number
  play_plan?: number
  /** total_diamond 相对按结算期算的净钻石偏多少（万分比）。 */
  skew: number
  adjust?: number
  /** 不按流水编、直接给的税前（分）。 */
  income?: number
  /** 使用费（分）。 */
  usage?: number
  netease_id: string
  op_time: string
  first_seen_at: UnixSeconds
  /** 网易不再列出它之前最后一次看到的时刻；没有时一直列着。 */
  gone_at?: UnixSeconds
}

const at = (day: Day, hour: number, minute: number) => startOfDay(day) + hour * 3600 + minute * 60

/**
 * 第一次读到的那一批（2026-11-10）：2026-09 及以前的；之后每月 12 日前后出上个月的，2026-11 的 12-05 就出了。
 * 写成函数（不在模块顶层调用 at）：生产构建里没人用，整个模块连同数据被删掉。
 */
const seeds = (): Seed[] => [
  { id: 1, account_id: 1, platform: 'pe', month: '2026-09', status: 'pay_success', eco: 342_700, skew: -90, netease_id: '6529f0c2a8b4e3001f9d2c71', op_time: '2026-10-15 16:02:11', first_seen_at: at('2026-11-10', 9, 0) },
  // 使用费比税前还多：算出来的到账是负数（用不了）
  { id: 2, account_id: 1, platform: 'pc', month: '2026-09', status: 'pay_success', eco: 342_700, skew: -120, usage: 2_000_000, netease_id: '6529f0c2a8b4e3001f9d2c72', op_time: '2026-10-15 16:02:11', first_seen_at: at('2026-11-10', 9, 0) },
  { id: 3, account_id: 2, platform: 'pe', month: '2026-09', status: 'pay_success', eco: 337_900, skew: -60, netease_id: '6529f0c2a8b4e3001f9d2c90', op_time: '2026-10-16 10:41:37', first_seen_at: at('2026-11-10', 9, 1) },
  { id: 4, account_id: 3, platform: 'pe', month: '2026-09', status: 'pay_success', eco: 340_500, skew: -150, netease_id: '6529f0c2a8b4e3001f9d2cb4', op_time: '2026-10-18 09:12:50', first_seen_at: at('2026-11-10', 9, 2) },
  { id: 5, account_id: 1, platform: 'pe', month: '2026-10', status: 'pay_success', eco: 338_600, play_plan: 12_345, skew: -680, adjust: -2_400, netease_id: '6552a7d01e9c4b0021a3f805', op_time: '2026-11-14 15:30:02', first_seen_at: at('2026-11-12', 10, 20) },
  { id: 6, account_id: 1, platform: 'pc', month: '2026-10', status: 'pay_success', eco: 338_600, skew: -520, netease_id: '6552a7d01e9c4b0021a3f806', op_time: '2026-11-14 15:30:02', first_seen_at: at('2026-11-12', 10, 20) },
  { id: 7, account_id: 2, platform: 'pe', month: '2026-10', status: 'need_modify', eco: 341_500, skew: -610, netease_id: '6552a7d01e9c4b0021a3f8a1', op_time: '2026-11-13 11:05:44', first_seen_at: at('2026-11-12', 10, 21), gone_at: at('2026-11-21', 10, 5) },
  // 使用费比税前还多（扣费大于税前）：到账算出来是负数，用不了
  { id: 8, account_id: 3, platform: 'pe', month: '2026-10', status: 'pay_success', eco: 340_200, skew: -700, usage: 300_000, netease_id: '6552a7d01e9c4b0021a3f8c3', op_time: '2026-11-16 17:48:19', first_seen_at: at('2026-11-12', 10, 22) },
  { id: 9, account_id: 2, platform: 'pe', month: '2026-10', status: 'pay_success', eco: 339_100, skew: -610, netease_id: '655f1e3b7a0d2c0019e47b12', op_time: '2026-11-22 14:20:08', first_seen_at: at('2026-11-21', 16, 5) },
  { id: 10, account_id: 1, platform: 'pe', month: '2026-11', status: 'applying', eco: 345_200, skew: 40, netease_id: '6575c0e94d2f8a0031b6e217', op_time: '2026-12-05 10:00:00', first_seen_at: at('2026-12-05', 14, 30) },
  { id: 11, account_id: 1, platform: 'pc', month: '2026-11', status: 'init', eco: 345_200, skew: 70, netease_id: '6575c0e94d2f8a0031b6e218', op_time: '', first_seen_at: at('2026-12-05', 14, 30) },
  { id: 12, account_id: 2, platform: 'pe', month: '2026-11', status: 'need_modify', eco: 339_800, skew: 25, netease_id: '6575c0e94d2f8a0031b6e2a0', op_time: '2026-12-05 10:00:00', first_seen_at: at('2026-12-05', 14, 31) },
  { id: 13, account_id: 3, platform: 'pe', month: '2026-11', status: 'applying', eco: 341_000, skew: 55, netease_id: '6575c0e94d2f8a0031b6e2c9', op_time: '2026-12-05 10:00:00', first_seen_at: at('2026-12-05', 14, 32) },
  { id: 14, account_id: 3, platform: 'pe', month: '2026-09', status: 'applying', eco: 339_600, skew: -150, netease_id: '6578a1f05c3e9b0027d4f1e6', op_time: '2026-12-06 09:30:00', first_seen_at: at('2026-12-05', 20, 4) },
  // 账号 2 · PC：2026-10 一张 0 元的（期已存在，按结算单填了 0）；2026-11 一张金额超出上限的（读坏了的数，用不了）
  { id: 15, account_id: 2, platform: 'pc', month: '2026-10', status: 'pay_success', eco: 0, income: 0, skew: 0, netease_id: '6552a7d01e9c4b0021a3f8a2', op_time: '2026-11-13 11:05:44', first_seen_at: at('2026-11-12', 10, 21) },
  { id: 16, account_id: 2, platform: 'pc', month: '2026-11', status: 'applying', eco: 0, income: 100_000_000_000, skew: 0, netease_id: '6575c0e94d2f8a0031b6e2a1', op_time: '2026-12-05 10:00:00', first_seen_at: at('2026-12-05', 14, 31) },
]

const failing = (r: StatementRead, failures: number, error: string, errorAt: UnixSeconds): StatementRead => ({
  ...r,
  failures,
  last_error: error,
  last_error_at: errorAt,
})

/** 各「账号 × 平台」读结算单的进度：账号 2 登录失效、账号 3 没有凭据，之后的几次都失败了。 */
function reads(): StatementRead[] {
  const ok = (accountId: number, platform: Platform, lastOk: UnixSeconds): StatementRead => ({
    account_id: accountId,
    account_label: accountLabel(accountId),
    platform,
    first_ok_at: at('2026-11-10', 9, 0),
    last_ok_at: lastOk,
    failures: 0,
    last_error: '',
    last_error_at: null,
    skipped: 0,
  })
  return [
    ok(1, 'pe', NOW - 2 * 3600 - 7 * 60),
    ok(1, 'pc', NOW - 2 * 3600 - 7 * 60),
    failing(ok(2, 'pe', at('2026-12-07', 1, 6)), 2, '网易账号登录已失效', NOW - 20 * 60),
    failing(ok(2, 'pc', at('2026-12-07', 1, 6)), 2, '网易账号登录已失效', NOW - 20 * 60),
    failing(ok(3, 'pe', at('2026-12-05', 20, 4)), 5, '网易账号未登录', NOW - 67 * 60),
  ]
}

/** 编一张结算单的金额：按结算期的流水算 W，税前收益 = W × (1 − e) + 激励 + 畅玩计划。 */
function amountsOf(seed: Seed, index: Map<string, DayFlow[]>) {
  const { from, to } = monthRange(seed.month, 'period')
  const a = windowAccounts(index, from, to).find((x) => x.account_id === seed.account_id && x.platform === seed.platform)
  const items = a ? modelItems(a) : []
  const net = a?.totals.net ?? 0
  const res = compute(items, seed.eco, false)
  const incentive = seed.platform === 'pe' ? res.module_incentive_fen + res.flow_incentive_fen : 0
  const playPlan = seed.play_plan ?? 0
  const income = seed.income ?? res.share_fen + incentive + playPlan
  const type = payTypeOf(seed.account_id) ?? ''
  const taxFen = type === PAY_TYPE_WITHHOLD ? tax(income) : 0
  const techFee = type === 'company_owned' && seed.income === undefined ? Math.round(income / 100) : 0
  const usage = seed.usage ?? 0
  const totalDiamond = Math.round((net * (10_000 + seed.skew)) / 10_000)
  return {
    income_fen: income,
    tax_fen: taxFen,
    play_plan_fen: playPlan,
    incentive_fen: seed.income === undefined ? incentive : 0,
    available_fen: income - taxFen - techFee - usage,
    tech_service_fee_fen: techFee,
    total_usage_fen: usage,
    total_diamond: totalDiamond,
    adjust_diamond: seed.adjust ?? 0,
    type,
  }
}

/** (v − base) ÷ base 的万分比，四舍五入（恰好一半时远离 0）；base 为 0 时 null。 */
function diffBps(v: number, base: number): number | null {
  if (base === 0) return null
  const num = (v - base) * 10_000
  const q = Math.round(Math.abs(num) / Math.abs(base))
  return (num < 0) !== (base < 0) ? -q : q
}

type BuiltStatement = Omit<NeteaseStatement, 'compare'> & { seed: Seed }

function builtStatements(index: Map<string, DayFlow[]>): BuiltStatement[] {
  const readList = reads()
  return seeds().map((seed) => {
    const amounts = amountsOf(seed, index)
    const lastOk = readList.find((r) => r.account_id === seed.account_id && r.platform === seed.platform)?.last_ok_at ?? null
    // 账号 2、3 最近几次读失败了：还列着的最后一次看到它是最后一次读成功的时候
    const lastSeen = seed.gone_at ?? Math.max(seed.first_seen_at, lastOk ?? 0)
    return {
      seed,
      id: seed.id,
      account_id: seed.account_id,
      account_label: accountLabel(seed.account_id),
      platform: seed.platform,
      netease_id: seed.netease_id,
      month: seed.month,
      ...amounts,
      status: seed.status,
      op_time: seed.op_time,
      first_seen_at: seed.first_seen_at,
      last_seen_at: lastSeen,
      // 网易最近一次读成功的那次还列着它（statements.Row.Listed）
      listed: lastOk === null || lastSeen >= lastOk,
    }
  })
}

/** 同一个「账号 × 平台 × 月」网易还列着的张数。 */
const listedCount = (all: readonly BuiltStatement[], s: BuiltStatement) =>
  all.filter((x) => x.listed && x.account_id === s.account_id && x.platform === s.platform && x.month === s.month).length

function compareWindow(
  s: BuiltStatement,
  window: StatementWindow,
  index: Map<string, DayFlow[]>,
  cov: Coverages,
  all: readonly BuiltStatement[],
): StatementCompareWindow {
  const { from, to } = monthRange(s.month, window)
  const a = windowAccounts(index, from, to).find((x) => x.account_id === s.account_id && x.platform === s.platform)
  const net = a?.totals.net ?? 0
  const gross = a?.totals.gross ?? 0
  const complete = windowComplete(cov, s.account_id, s.platform, from, to)
  const base = {
    from,
    to,
    net_diamonds: net,
    gross_diamonds: gross,
    net_diff_bps: diffBps(net, s.total_diamond),
    gross_diff_bps: diffBps(gross, s.total_diamond),
    ended: to < TODAY,
    flow_complete: complete,
  }
  if (s.platform !== 'pe') return { ...base, valid: false, reason: 'pc_unsupported', a_fen: null, w_fen: null, eco_rate_ppm: null }
  const rv = reverse(a ? modelItems(a) : [], complete, s)
  // 不再列出的、同月还列着不止一张的不拿来反推（照样给出 A、W）
  const reason = !s.listed ? 'not_listed' : listedCount(all, s) > 1 ? 'ambiguous' : rv.reason
  const valid = reason === '' && rv.valid
  return { ...base, valid, reason, a_fen: rv.a_fen, w_fen: rv.w_fen, eco_rate_ppm: valid ? rv.eco_rate_ppm : null }
}

const stripSeed = ({ seed: _seed, ...rest }: BuiltStatement) => rest

/** GET /api/statements：按账号、平台（手机版在前）、月份（新的在前）；reads 按筛选。 */
export function statementList(filter: StatementFilter = {}): StatementList {
  const index = flowIndex()
  const cov = coverages()
  const all = builtStatements(index)
  const statements = all
    .filter((s) => (filter.account_id === undefined || s.account_id === filter.account_id) && (filter.platform === undefined || s.platform === filter.platform))
    .toSorted(
      (a, b) =>
        accountOrder(a.account_id) - accountOrder(b.account_id) ||
        (a.platform === b.platform ? 0 : a.platform === 'pe' ? -1 : 1) ||
        (a.month < b.month ? 1 : a.month > b.month ? -1 : 0) ||
        a.id - b.id,
    )
    .map((s) => ({ ...stripSeed(s), compare: { period: compareWindow(s, 'period', index, cov, all), natural: compareWindow(s, 'natural', index, cov, all) } }))
  return {
    window: settings.window,
    statements,
    reads: reads().filter((r) => (filter.account_id === undefined || r.account_id === filter.account_id) && (filter.platform === undefined || r.platform === filter.platform)),
  }
}

/**
 * 结算期详情里一个「账号 × 平台」这一期（同年月）网易还列着的结算单，按编号（periodStatementFields）：只有一张时 statement 就是它，
 * 没有或不止一张时 statement 为 null。
 */
export function periodStatements(month: string, accountId: number, platform: Platform): { statement: PeriodStatement | null; statements: PeriodStatement[] } {
  const statements = builtStatements(flowIndex())
    .filter((s) => s.listed && s.month === month && s.account_id === accountId && s.platform === platform)
    .toSorted((a, b) => a.id - b.id)
    .map((s) => ({
      id: s.id,
      month: s.month,
      income_fen: s.income_fen,
      tax_fen: s.tax_fen,
      play_plan_fen: s.play_plan_fen,
      incentive_fen: s.incentive_fen,
      status: s.status,
      type: s.type,
    }))
  return { statement: statements.length === 1 ? (statements[0] ?? null) : null, statements }
}

/** 金额上限（ledger 的 maxFen）：10 亿元。 */
const MAX_FEN = 100_000_000_000

/** 不能拿来填到账的结算单状态（ledger 的 unusableStatus）。 */
const UNUSABLE_STATUS = new Set(['fail', 'need_modify'])

/**
 * 结算期一行和网易这一期结算单的对照（ledger.StatementChecks.Check）：只看网易还列着的；到账 = 税前 − 税 − 技术服务费 − 使用费。
 */
export function statementCheck(month: string, accountId: number, platform: Platform, bankFen: number | null): StatementCheck {
  const listed = builtStatements(flowIndex())
    .filter((s) => s.listed && s.month === month && s.account_id === accountId && s.platform === platform)
    .toSorted((a, b) => a.id - b.id)
  const [one] = listed
  if (!one) return { state: 'none', reason: null, statement_id: null, amount_fen: null, count: 0 }
  if (listed.length > 1) return { state: 'ambiguous', reason: null, statement_id: null, amount_fen: null, count: listed.length }
  const amount = one.income_fen - one.tax_fen - one.tech_service_fee_fen - one.total_usage_fen
  const reason = UNUSABLE_STATUS.has(one.status) ? 'bad_status' : amount < 0 ? 'negative' : amount >= MAX_FEN ? 'too_large' : null
  if (reason) return { state: 'unusable', reason, statement_id: one.id, amount_fen: null, count: 1 }
  const state = bankFen === null ? 'unfilled' : bankFen === amount ? 'match' : 'mismatch'
  return { state, reason: null, statement_id: one.id, amount_fen: amount, count: 1 }
}

// ───────────────────────── 本期预估 ─────────────────────────

/** 一个月的反推（reversalOf）：只看网易还列着的；0 张 no_statement、1 张照算、不止一张 ambiguous。 */
function reversalOf(
  index: Map<string, DayFlow[]>,
  cov: Coverages,
  accountId: number,
  month: string,
  window: StatementWindow,
  rows: readonly BuiltStatement[],
): { candidate: Candidate; view: EstimateReversal } {
  const { from, to } = monthRange(month, window)
  const view: EstimateReversal = { month, window, from, to, valid: false, reason: '', a_fen: null, w_fen: null, eco_rate_ppm: null }
  const none = { a_fen: 0, w_fen: 0, valid: false, eco_rate_ppm: 0 }
  if (rows.length === 0) return { candidate: { month, reversal: { ...none, reason: 'no_statement' } }, view: { ...view, reason: 'no_statement' } }
  const [row] = rows
  if (rows.length > 1 || !row) return { candidate: { month, reversal: { ...none, reason: 'ambiguous' } }, view: { ...view, reason: 'ambiguous' } }
  const a = windowAccounts(index, from, to).find((x) => x.account_id === accountId && x.platform === 'pe')
  const rv = reverse(a ? modelItems(a) : [], windowComplete(cov, accountId, 'pe', from, to), row)
  return {
    candidate: { month, reversal: rv },
    view: { ...view, valid: rv.valid, reason: rv.reason, a_fen: rv.a_fen, w_fen: rv.w_fen, eco_rate_ppm: rv.valid ? rv.eco_rate_ppm : null },
  }
}

/** 一个「账号 × 手机版」的模型（扣除、分配之前）和交给分成的那一行。 */
type Modeled = { model: EstimateModel; row: SettleRow; byId: Map<number, Listing> }

function modelOf(
  a: WindowAccount,
  label: string,
  index: Map<string, DayFlow[]>,
  cov: Coverages,
  statements: readonly BuiltStatement[],
  counted: number,
  total: number,
  bad: { days: number; net: number },
  ended: boolean,
  sharesOn: Day,
): Modeled {
  const lookback: EstimateReversal[] = []
  const candidates: Candidate[] = []
  if (settings.eco_rate_ppm === null) {
    for (let i = 1; i <= MAX_LOOKBACK; i++) {
      const month = prevMonth(label, i)
      const rows = statements.filter((s) => s.listed && s.account_id === a.account_id && s.platform === 'pe' && s.month === month)
      const { candidate, view } = reversalOf(index, cov, a.account_id, month, settings.window, rows)
      candidates.push(candidate)
      lookback.push(view)
    }
  }
  const rate = pickRate(settings.eco_rate_ppm, candidates)
  const withhold = payTypeOf(a.account_id) === PAY_TYPE_WITHHOLD
  const res = compute(modelItems(a), rate.ppm, withhold)
  // 外推：分子分母是同一批日子（流水齐的那些天）；已经结束的期不外推
  const proj = project(res.s_diamonds, res.s_diamonds - bad.net, Math.max(counted - bad.days, 0), total, ended)
  const main = proj.crosses_cap ? 'without_incentives' : 'with_incentives'
  const amounts = main === 'without_incentives' ? res.without_incentives : res.with_incentives
  const baseline = compute(modelItems(a), DEFAULT_ECO_PPM, withhold)
  const baselineMain = main === 'without_incentives' ? baseline.without_incentives : baseline.with_incentives

  // 交给分成：比例取进行中的期今天、已经结束的期结算日那天生效的（同正式结算的 itemsOf）
  const items: DistributeItem[] = []
  const registered = new Set<number>()
  for (const { listing, totals } of a.listings) {
    const set = shareSetOn(listing.component_id, sharesOn)
    if (!set) continue
    registered.add(listing.id)
    items.push({ key: String(listing.id), diamonds: totals.net, ratios: set.entries.map((e) => ({ member_id: e.member_id, bps: e.ratio_bps })) })
  }
  const byId = new Map(a.listings.map(({ listing }) => [listing.id, listing]))
  const modelItemsOut = res.items
    .filter((it) => it.diamonds > 0)
    .map((it) => {
      const l = byId.get(it.id)
      return {
        component_id: l?.component_id ?? 0,
        name: l?.name ?? '',
        item_id: l?.item_id ?? '',
        diamonds: it.diamonds,
        share_rate_ppm: it.share_rate_ppm,
        income_fen: it.income_fen,
        tier: it.tier,
        incentive_fen: it.incentive_fen,
        return_fen: it.rebate_fen,
        base_fen: it.income_fen - it.rebate_fen,
        subtotal_fen: it.income_fen + it.incentive_fen,
        registered: registered.has(it.id),
      }
    })
  const model: EstimateModel = {
    s_diamonds: res.s_diamonds,
    eco_rate_ppm: rate.ppm,
    eco_rate_source: rate.source,
    eco_rate_derived: rate.derived === null ? null : (lookback.find((r) => r.month === rate.derived) ?? null),
    lookback,
    rebate_rate_ppm: res.rebate_rate_ppm,
    w_fen: res.w_fen,
    share_fen: res.share_fen,
    module_incentive_fen: res.module_incentive_fen,
    flow_incentive_fen: res.flow_incentive_fen,
    incentives_fen: res.module_incentive_fen + res.flow_incentive_fen,
    capped: res.capped,
    projection: { ...proj, cap_diamonds: CAP_DIAMONDS },
    main,
    ...amounts,
    with_incentives: res.with_incentives,
    without_incentives: res.without_incentives,
    // 扣除、分配在 estimateOf 里按全部手机版一起算好再填
    distributable_fen: 0,
    company_fen: 0,
    items: modelItemsOut,
    deduction: { tax_fen: 0, cost_fen: 0, net_fen: amounts.after_tax_fen, component_cost_fen: 0, capped: false },
    deduction_fen: 0,
    net_fen: amounts.after_tax_fen,
    return_fen: res.rebate_fen,
    base_share_fen: res.share_fen - res.rebate_fen,
    pretax_at_baseline_fen: baselineMain.pretax_fen,
    tier_counts: [...res.tier_counts],
    flow_yuan: `${Math.floor(res.s_diamonds / 100)}.${String(res.s_diamonds % 100).padStart(2, '0')}`,
    unregistered_items: modelItemsOut.filter((it) => !it.registered).length,
  }
  const row: SettleRow = { account_id: a.account_id, platform: 'pe', bank_fen: amounts.after_tax_fen, total_diamonds: a.totals.net, items }
  return { model, row, byId }
}

/** 今天所在的结算期（parsePeriodLabel 的空串）：今天过了本月结算日的归下个月。 */
export function currentPeriodLabel(today: Day = TODAY): string {
  const year = Number(today.slice(0, 4))
  const month = Number(today.slice(5, 7))
  const day = Number(today.slice(8, 10))
  if (day > settlementDay(year, month)) return month === 12 ? periodLabel({ year: year + 1, month: 1 }) : periodLabel({ year, month: month + 1 })
  return periodLabel({ year, month })
}

/** 结算期的名字合不合规（年 2000–2100、月 1–12）。 */
export function validPeriodLabel(label: string): boolean {
  const m = /^(\d{4})-(\d{2})$/.exec(label)
  if (!m) return false
  const year = Number(m[1])
  const month = Number(m[2])
  return year >= 2000 && year <= 2100 && month >= 1 && month <= 12
}

/** 组件名（网易没给名字时为空字符串）。 */
const componentNameOf = (id: number) => COMPONENTS.find((c) => c.id === id)?.name ?? ''

/** 扣除项给接口的样子（带组件名）。 */
const deductionView = (d: SampleDeduction): Deduction => ({ ...d, component_name: d.component_id === null ? null : componentNameOf(d.component_id) })

/**
 * GET /api/estimate 的全部数据（不分权限：各账号、全部成员、公账、扣除）。label 要先检查过（validPeriodLabel）。
 * 权限的裁剪在 api/endpoints/estimate.ts 里做。
 */
export function estimateOf(label: string): Estimate {
  const ym = monthOf(label)
  const { start, end } = periodRange(ym)
  const yesterday = addDays(TODAY, -1)
  const through = end < yesterday ? end : yesterday
  const counted = through >= start
  const total = daysBetween(start, end) + 1
  const daysCounted = counted ? daysBetween(start, through) + 1 : 0
  const index = flowIndex()
  const cov = coverages()
  const statements = builtStatements(index)
  // 还没过完一天时什么都不算（流水是空的那段日子）
  const accountsIn = windowAccounts(index, start, counted ? through : addDays(start, -1), true)
  const periodCov = cov.byPeriod.get(label)

  const accounts: AccountEstimate[] = []
  const modeled: Modeled[] = []
  for (const a of accountsIn) {
    const flow = flowView(periodCov?.get(`${a.account_id}:${a.platform}`), a, start, through)
    const view: AccountEstimate = {
      account_id: a.account_id,
      account_label: accountLabel(a.account_id),
      platform: a.platform,
      supported: a.platform === 'pe',
      pay_type: payTypeOf(a.account_id),
      diamonds: a.totals.net,
      gross_diamonds: a.totals.gross,
      flow_fen: a.totals.net,
      flow,
      model: null,
    }
    if (view.supported) {
      const bad = badDayList(periodCov?.get(`${a.account_id}:${a.platform}`), start, through)
      const badNet = a.listings.reduce((sum, { listing }) => sum + bad.reduce((t, day) => t + totalsIn(index, listing, day, day, true).net, 0), 0)
      const m = modelOf(a, label, index, cov, statements, daysCounted, total, { days: bad.length, net: badNet }, end < TODAY, end < TODAY ? end : TODAY)
      view.model = m.model
      modeled.push(m)
    }
    accounts.push(view)
  }

  // 扣除：各「账号 × 手机版」的主数字（税后）当作到账，照正式结算扣税费、共有成本、组件成本再分（扣不下去的扣到 0 为止）
  const { items: deductionItems, from, exists } = deductionsFor(ym)
  const componentOf = new Map<string, number>()
  for (const m of modeled) for (const l of m.byId.values()) componentOf.set(String(l.id), l.component_id)
  const settled = settle(
    modeled.map((m) => m.row),
    deductionItems,
    componentOf,
    true,
  )
  let company = 0
  const earned = new Map<string, { member_id: number; listing: Listing; bps: number; fen: number; account: number }>()
  modeled.forEach((m, i) => {
    const s = settled.rows[i]
    if (!s) return
    m.model.distributable_fen = s.dist.distributable_fen
    m.model.company_fen = s.dist.company_fen
    m.model.deduction = { tax_fen: s.tax_fen, cost_fen: s.cost_fen, net_fen: s.net_fen, component_cost_fen: s.component_cost_fen, capped: s.capped }
    m.model.deduction_fen = s.tax_fen + s.cost_fen + s.component_cost_fen
    m.model.net_fen = m.model.after_tax_fen - m.model.deduction_fen
    company += s.dist.company_fen
    for (const sh of s.dist.shares) {
      const listing = m.byId.get(Number(sh.key))
      if (!listing) continue
      const key = `${sh.member_id}:${listing.id}`
      const prev = earned.get(key)
      earned.set(key, { member_id: sh.member_id, listing, bps: sh.bps, account: i, fen: (prev?.fen ?? 0) + sh.fen })
    }
  })
  const deductions: EstimateDeductions = {
    source: exists ? 'period' : from && deductionItems.length > 0 ? 'previous' : 'none',
    from: exists || deductionItems.length > 0 ? from : '',
    items: deductionItems.map(deductionView),
    tax_fen: settled.rows.reduce((t, r) => t + r.tax_fen, 0),
    cost_fen: settled.rows.reduce((t, r) => t + r.cost_fen, 0),
    net_fen: settled.rows.reduce((t, r) => t + r.net_fen - r.component_cost_fen, 0),
    component_costs: settled.components.map((c) => ({
      ...c,
      account_id: COMPONENTS.find((x) => x.id === c.component_id)?.account_id ?? 0,
      name: componentNameOf(c.component_id),
    })),
  }

  const members = new Map<number, EstimateMember>()
  const sorted = [...earned.values()].toSorted(
    (a, b) => a.member_id - b.member_id || a.account - b.account || a.listing.component_id - b.listing.component_id,
  )
  for (const e of sorted) {
    const m = members.get(e.member_id) ?? { member_id: e.member_id, member_name: memberName(e.member_id), estimated_fen: 0, items: [] }
    m.estimated_fen += e.fen
    m.items.push({
      component_id: e.listing.component_id,
      name: e.listing.name,
      item_id: e.listing.item_id,
      account_id: e.listing.account_id,
      account_label: accountLabel(e.listing.account_id),
      platform: e.listing.platform,
      ratio_bps: e.bps,
      estimated_fen: e.fen,
    })
    members.set(e.member_id, m)
  }
  const inPeriod = start <= TODAY && TODAY <= end
  return {
    period: label,
    start_day: start,
    end_day: end,
    through_day: counted ? through : null,
    days_total: total,
    days_counted: daysCounted,
    today_synced_at: inPeriod ? TODAY_SYNCED_AT : null,
    window: settings.window,
    accounts,
    members: [...members.values()].toSorted((a, b) => a.member_id - b.member_id),
    company_fen: company,
    deductions,
  }
}

// ───────────────────────── 历史（GET /api/estimate/history）─────────────────────────

/** 最多列几个月。 */
const MAX_HISTORY_MONTHS = 48

/**
 * 按月份（新的在前）、账号的顺序列出每个「账号 × 手机版」：结算单的税前、总钻石，按现在的时间窗反推的费率（无效的带原因），
 * 那段日子的流水、齐不齐，按 30% 会估成多少（模型的税前，含激励）和与实际税前的差。从已经结束的最近一期往前，到这个账号最早
 * 有结算单或流水的那个月为止。
 */
export function estimateHistory(): EstimateHistory {
  const index = flowIndex()
  const cov = coverages()
  const all = builtStatements(index).filter((s) => s.platform === 'pe')
  const endMonth = prevMonth(currentPeriodLabel(), 1)
  const first = new Map<number, string>()
  const note = (account: number, month: string) => {
    const f = first.get(account)
    if (f === undefined || month < f) first.set(account, month)
  }
  for (const s of all) note(s.account_id, s.month)
  for (const l of listings()) {
    if (l.platform !== 'pe') continue
    const days = (index.get(`${l.component_id}:pe`) ?? []).filter((f) => f.net !== 0).map((f) => f.day)
    const day = days.toSorted()[0]
    if (day) note(l.account_id, periodLabelOfDay(day))
  }
  const accounts = [...first.keys()].toSorted((a, b) => accountOrder(a) - accountOrder(b))
  const items: EstimateHistoryItem[] = []
  for (let i = 0; i < MAX_HISTORY_MONTHS; i++) {
    const month = prevMonth(endMonth, i)
    for (const account of accounts) {
      if (month < (first.get(account) ?? month)) continue
      const { from, to } = monthRange(month, settings.window)
      const a = windowAccounts(index, from, to).find((x) => x.account_id === account && x.platform === 'pe')
      const flow = a?.totals.net ?? 0
      const listed = all.filter((s) => s.listed && s.account_id === account && s.month === month)
      const gone = all.some((s) => !s.listed && s.account_id === account && s.month === month)
      const { view } = reversalOf(index, cov, account, month, settings.window, listed)
      const eco = listed.length === 0 && gone ? { ...view, reason: 'not_listed' as const } : view
      const one = listed.length === 1 ? listed[0] : undefined
      const withhold = payTypeOf(account) === PAY_TYPE_WITHHOLD
      const estimate = compute(a ? modelItems(a) : [], DEFAULT_ECO_PPM, withhold).with_incentives.pretax_fen
      items.push({
        month,
        account_id: account,
        account_label: accountLabel(account),
        statement_id: one?.id ?? null,
        income_fen: one?.income_fen ?? null,
        play_plan_fen: one?.play_plan_fen ?? null,
        incentive_fen: one?.incentive_fen ?? null,
        total_diamond: one?.total_diamond ?? null,
        status: one?.status ?? null,
        flow_diamonds: flow,
        flow_complete: windowComplete(cov, account, 'pe', from, to),
        eco,
        eco_fee_fen: eco.valid && eco.eco_rate_ppm !== null ? Math.round((flow * eco.eco_rate_ppm) / 1_000_000) : null,
        default_estimate_fen: estimate,
        diff_fen: one ? estimate - one.income_fen : null,
      })
    }
    if (accounts.every((account) => month <= (first.get(account) ?? month))) break
  }
  return { window: settings.window, items }
}

/** 某一天所在的结算期的名字（过了本月结算日的归下个月）。 */
const periodLabelOfDay = (day: Day) => currentPeriodLabel(day)
