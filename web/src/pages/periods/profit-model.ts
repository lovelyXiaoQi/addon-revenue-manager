/*
 * 收益速算卡片、收益详情页（照参考实现 MCDevManager 的 ProfitCard、IncomeDetailPage 的版面）用到的纯逻辑：
 * 首页「上月 / 本月 / 下月」几张卡什么时候出现（profitMonthWindow）、模组收益明细（没设分成的折成一行）、收益构成、扣除的来源、
 * 某个月的网易结算单和它反推的费率、历史生态费（GET /api/estimate/history）。
 *
 * 每件作品的返还、小计、基础分成，按 30% 估的税前，各档作品数都用后端给的字段；只有「按实际生态费率拆各作品的实际收益」后端
 * 没有（网易的结算单不按作品给），在这里按公式算（同 internal/estimate 与参考实现的 ProfitUtils：所得 = D × (1 − e) × (s + (1 − s) × r)），
 * 只用来显示，四舍五入到分。node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { Day } from '@/types/common'
import type {
  AccountEstimate,
  EstimateDeductions,
  EstimateHistory,
  EstimateItem,
  EstimateModel,
  NeteaseStatement,
  ReversalReason,
  StatementList,
  StatementWindow,
  StatementWindowReason,
} from '@/types/estimate'

import { nextMonth, parsePeriodLabel, periodLabel, periodRange, previousMonth } from '../../lib/bjtime.ts'

const PPM = 1_000_000

/** 参考实现的预估基准：生态费率 30%。 */
export const BASELINE_PPM = 300_000

// ───────────────────────── 首页几张卡 ─────────────────────────

export type ProfitMonth = { key: 'current' | 'last' | 'next'; label: string; title: string }

/**
 * 首页的「本月 / 上月 / 下月收益速算」（同参考实现的 profitMonthWindow）：本月是今天所在的自然月那一期；每月 1–15 日同时给上月；
 * 从下月那一期开始的那天起（结算日的次日）同时给下月。顺序：本月、上月、下月。
 */
export function profitMonths(today: Day): ProfitMonth[] {
  const ym = { year: Number(today.slice(0, 4)), month: Number(today.slice(5, 7)) }
  const out: ProfitMonth[] = [{ key: 'current', label: periodLabel(ym), title: '本月收益速算' }]
  if (Number(today.slice(8, 10)) <= 15) out.push({ key: 'last', label: periodLabel(previousMonth(ym)), title: '上月收益速算' })
  const next = nextMonth(ym)
  if (today >= periodRange(next).start) out.push({ key: 'next', label: periodLabel(next), title: '下月收益速算' })
  return out
}

/** 只看自己的人的那张卡的名字：「本月应得」「上月应得」「下月应得」。 */
export const ownTitle = (m: ProfitMonth) => m.title.replace('收益速算', '应得')

/** 收益详情能翻到的最后一期：下月那张卡出现了就是下月，否则本月。 */
export function lastSelectable(today: Day): string {
  const months = profitMonths(today)
  return (months.find((m) => m.key === 'next') ?? months[0])?.label ?? ''
}

/** 前后一期的名字。 */
export function shiftLabel(label: string, n: -1 | 1): string {
  const ym = parsePeriodLabel(label)
  if (!ym) return label
  return periodLabel(n < 0 ? previousMonth(ym) : nextMonth(ym))
}

// ───────────────────────── 每件作品 ─────────────────────────

type Rates = Pick<EstimateModel, 'eco_rate_ppm' | 'rebate_rate_ppm'>

/** 一件作品在生态费率 e 下的所得（分）：D × (1 − e) × (s + (1 − s) × r)。 */
export function itemShareAt(item: Pick<EstimateItem, 'diamonds' | 'share_rate_ppm'>, rebatePpm: number, ecoPpm: number): number {
  const s = item.share_rate_ppm / PPM
  const r = rebatePpm / PPM
  return Math.round(item.diamonds * (1 - ecoPpm / PPM) * (s + (1 - s) * r))
}

/** 一件作品的分成返还（分）：D × (1 − e) × (1 − s) × r。 */
export function itemReturnFen(item: Pick<EstimateItem, 'diamonds' | 'share_rate_ppm'>, rates: Rates, ecoPpm = rates.eco_rate_ppm): number {
  return Math.round(item.diamonds * (1 - ecoPpm / PPM) * (1 - item.share_rate_ppm / PPM) * (rates.rebate_rate_ppm / PPM))
}

/** 主数字含不含激励。 */
export const countsIncentives = (m: Pick<EstimateModel, 'main'>) => m.main === 'with_incentives'

export type ModuleRow = {
  /** 「未设分成 · N 件」那一行没有组件编号（为 null）。 */
  component_id: number | null
  name: string
  item_id: string
  diamonds: number
  /** 占这个账号流水的万分比。 */
  flow_share_bps: number
  /** 开发者分成（含返还）。 */
  share_fen: number
  return_fen: number
  incentive_fen: number
  tier: number
  /** 小计 = 开发者分成 + 模组激励（主数字不含激励时不加）。 */
  subtotal_fen: number
}

/** 一件作品的小计：主数字含激励时是后端的小计（分成 + 模组激励），不含激励时只是分成。 */
const subtotalOf = (it: EstimateItem, withIncentives: boolean) => (withIncentives ? it.subtotal_fen : it.income_fen)

/**
 * 按作品的明细（同参考实现的 toModuleIncomeDetails）：设了分成的按流水从高到低逐件列；没设分成的不逐件列，合成最后一行
 * 「未设分成」（unregistered 是件数），各列是它们的合计——各行加起来仍等于账号的合计。
 */
export function moduleRows(model: EstimateModel): { rows: ModuleRow[]; unregistered: (ModuleRow & { count: number }) | null } {
  const total = model.items.reduce((t, it) => t + it.diamonds, 0)
  const withIncentives = countsIncentives(model)
  const shareOf = (d: number) => (total > 0 ? Math.round((d * 10_000) / total) : 0)
  const rows = model.items
    .filter((it) => it.registered)
    .map((it) => ({
      component_id: it.component_id,
      name: it.name,
      item_id: it.item_id,
      diamonds: it.diamonds,
      flow_share_bps: shareOf(it.diamonds),
      share_fen: it.income_fen,
      return_fen: it.return_fen,
      incentive_fen: it.incentive_fen,
      tier: it.tier,
      subtotal_fen: subtotalOf(it, withIncentives),
    }))
  const rest = model.items.filter((it) => !it.registered)
  if (rest.length === 0) return { rows, unregistered: null }
  const sum = (pick: (it: EstimateItem) => number) => rest.reduce((t, it) => t + pick(it), 0)
  const diamonds = sum((it) => it.diamonds)
  return {
    rows,
    unregistered: {
      count: rest.length,
      component_id: null,
      name: '未设分成',
      item_id: '',
      diamonds,
      flow_share_bps: shareOf(diamonds),
      share_fen: sum((it) => it.income_fen),
      return_fen: sum((it) => it.return_fen),
      incentive_fen: sum((it) => it.incentive_fen),
      tier: 0,
      subtotal_fen: sum((it) => subtotalOf(it, withIncentives)),
    },
  }
}

export type Segment = { key: 'base' | 'return' | 'module' | 'flow'; label: string; fen: number }

/** 收益构成（主数字那一组）：基础分成、分成返还、模组激励、流水激励；为 0 的不列。 */
export function composition(model: EstimateModel): Segment[] {
  const withIncentives = countsIncentives(model)
  const all: Segment[] = [
    { key: 'base', label: '基础分成', fen: Math.max(model.base_share_fen, 0) },
    { key: 'return', label: '分成返还', fen: model.return_fen },
    { key: 'module', label: '模组激励', fen: withIncentives ? model.module_incentive_fen : 0 },
    { key: 'flow', label: '流水激励', fen: withIncentives ? model.flow_incentive_fen : 0 },
  ]
  return all.filter((s) => s.fen > 0)
}

/** 月总流水折合的元（后端给的两位小数的字符串）加上千分位：「299601.60」→「299,601.60」。 */
export function yuanText(text: string): string {
  const m = /^(-?)(\d+)(\.\d+)?$/.exec(text)
  if (!m) return text
  return `${m[1]}${(m[2] ?? '').replace(/\B(?=(\d{3})+(?!\d))/g, ',')}${m[3] ?? ''}`
}

/** 预估扣除的来源徽标：沿用上一期的写「沿用 2026-11」；这一期自己的不标。 */
export const deductionSource = (d: Pick<EstimateDeductions, 'source' | 'from'> | null) => (d?.source === 'previous' && d.from ? `沿用 ${d.from}` : null)

/** 这张卡要不要「扣除」一行：没有扣除（来源 none 或合计为 0）时不显示。 */
export const showsDeduction = (m: Pick<EstimateModel, 'deduction_fen'>, d: Pick<EstimateDeductions, 'source'> | null) => d !== null && d.source !== 'none' && m.deduction_fen > 0

// ───────────────────────── 结算单与实际 ─────────────────────────

export type MonthStatement =
  | { kind: 'none' }
  | { kind: 'ambiguous'; list: NeteaseStatement[] }
  | { kind: 'one'; statement: NeteaseStatement }

/** 某个账号手机版某个月网易还列着的结算单：没有、一张、不止一张（有歧义）。 */
export function statementOf(list: Pick<StatementList, 'statements'>, accountId: number, month: string): MonthStatement {
  const found = list.statements.filter((s) => s.account_id === accountId && s.platform === 'pe' && s.month === month && s.listed)
  if (found.length === 0) return { kind: 'none' }
  const [one] = found
  if (found.length > 1 || !one) return { kind: 'ambiguous', list: found }
  return { kind: 'one', statement: one }
}

/** 一张结算单在现在用的时间窗下反推的生态费率：有效时是费率，无效时是原因。 */
export function actualRateOf(s: NeteaseStatement, window: StatementWindow): { ppm: number | null; reason: StatementWindowReason } {
  const w = s.compare[window]
  return { ppm: w.valid ? w.eco_rate_ppm : null, reason: w.reason }
}

export type ActualRow = { component_id: number; name: string; share_fen: number; return_fen: number; incentive_fen: number; subtotal_fen: number; estimated_fen: number; income_share_bps: number }

export type ActualSummary = {
  eco_rate_ppm: number
  /** 模组实际合计。 */
  modules_fen: number
  settlement_fen: number
  play_plan_fen: number
  flow_incentive_fen: number
  /** 结算单的税前减税（实收净额）。 */
  net_fen: number
  rows: ActualRow[]
}

/**
 * 按实际生态费率拆出的各作品实际收益（同参考实现的 computeActualModuleSummary）：分成按实际费率重算，模组激励沿用预估的；
 * 与预估的小计比较。按实际小计从高到低。
 */
export function actualSummary(model: EstimateModel, s: NeteaseStatement, ecoPpm: number): ActualSummary {
  const estimated = new Map(model.items.map((it) => [it.component_id, subtotalOf(it, countsIncentives(model))]))
  const rows = model.items.map((it) => {
    const share = itemShareAt(it, model.rebate_rate_ppm, ecoPpm)
    const incentive = countsIncentives(model) ? it.incentive_fen : 0
    return {
      component_id: it.component_id,
      name: it.name || it.item_id,
      share_fen: share,
      return_fen: itemReturnFen(it, model, ecoPpm),
      incentive_fen: incentive,
      subtotal_fen: share + incentive,
      estimated_fen: estimated.get(it.component_id) ?? 0,
      income_share_bps: 0,
    }
  })
  const modules = rows.reduce((t, r) => t + r.subtotal_fen, 0)
  for (const r of rows) r.income_share_bps = modules > 0 ? Math.round((r.subtotal_fen * 10_000) / modules) : 0
  return {
    eco_rate_ppm: ecoPpm,
    modules_fen: modules,
    settlement_fen: s.income_fen,
    play_plan_fen: s.play_plan_fen,
    flow_incentive_fen: countsIncentives(model) ? model.flow_incentive_fen : 0,
    net_fen: s.income_fen - s.tax_fen,
    rows: rows.toSorted((a, b) => b.subtotal_fen - a.subtotal_fen),
  }
}

/** 实际生态费（分）：月总流水 × 实际费率（同参考实现）。 */
export const ecoFeeFen = (diamonds: number, ppm: number) => Math.round((diamonds * ppm) / PPM)

/** 和 30% 的差（百万分之，正数是比基准高）。 */
export const baselineDelta = (ppm: number) => ppm - BASELINE_PPM

// ───────────────────────── 历史生态费 ─────────────────────────

export type EcoPoint = {
  month: string
  ppm: number | null
  reason: ReversalReason
  /** 生态费金额（后端算的：流水 × 反推的费率）。 */
  fee_fen: number | null
  /** 按 30% 会估成多少、实际税前、差（估高为正）。 */
  default_fen: number
  income_fen: number | null
  diff_fen: number | null
}

/**
 * 历史生态费（参考实现的 EcoFeeHistoryCard）：GET /api/estimate/history 里这个账号的各月，新的在前，最多 limit 个月。网易没出的月份
 * 也列（原因 no_statement）。
 */
export function ecoHistory(history: Pick<EstimateHistory, 'items'>, accountId: number, limit = 12): EcoPoint[] {
  return history.items
    .filter((it) => it.account_id === accountId)
    .toSorted((a, b) => (a.month < b.month ? 1 : a.month > b.month ? -1 : 0))
    .slice(0, limit)
    .map((it) => ({
      month: it.month,
      ppm: it.eco.valid ? it.eco.eco_rate_ppm : null,
      reason: it.eco.reason,
      fee_fen: it.eco_fee_fen,
      default_fen: it.default_estimate_fen,
      income_fen: it.income_fen,
      diff_fen: it.diff_fen,
    }))
}

/** 有效的那些月的均值（百万分之，四舍五入）；没有时 null。 */
export function ecoAverage(points: readonly EcoPoint[]): number | null {
  const rates = points.map((p) => p.ppm).filter((p): p is number => p !== null)
  return rates.length === 0 ? null : Math.round(rates.reduce((a, b) => a + b, 0) / rates.length)
}

// ───────────────────────── 卡片 ─────────────────────────

/** 一个账号的两行：手机版（有模型）和电脑版（只有流水）。 */
export type AccountPair = { account_id: number; account_label: string; pe: AccountEstimate | null; pc: AccountEstimate | null }

/** 按账号合成一张卡：手机版在前；只有电脑版的账号也给一张（只有流水）。 */
export function accountPairs(accounts: readonly AccountEstimate[]): AccountPair[] {
  const out: AccountPair[] = []
  for (const a of accounts) {
    let p = out.find((x) => x.account_id === a.account_id)
    if (!p) {
      p = { account_id: a.account_id, account_label: a.account_label, pe: null, pc: null }
      out.push(p)
    }
    if (a.platform === 'pe') p.pe = a
    else p.pc = a
  }
  return out
}

/** 收益详情的地址。 */
export function incomeHref(label: string, accountId?: number): string {
  const q = new URLSearchParams({ period: label })
  if (accountId !== undefined) q.set('account', String(accountId))
  return `/periods/income?${q.toString()}`
}

