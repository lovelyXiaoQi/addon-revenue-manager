/*
 * 收益预估、网易结算单的纯逻辑：费率与差值的写法、网易原文（状态、结算类型）的中文、反推无效的原因、合计、
 * 什么时候显示预估、手动费率的输入。总览和结算期页共用。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { Day, Fen, Platform } from '@/types/common'
import type {
  AccountEstimate,
  Estimate,
  EstimateModel,
  EstimateReversal,
  Ppm,
  ReversalReason,
  StatementWindow,
  StatementWindowReason,
} from '@/types/estimate'
import type { PeriodStatus } from '@/types/periods'

import { PLACEHOLDER, divRound, formatDaySpan, formatInteger, formatMonthDay } from '../../lib/format.ts'

/** 与 components/app/status-tag 的 tone 相同（这里不能引用 .tsx）。 */
export type Tone = 'neutral' | 'ok' | 'warn' | 'bad'

const PPM = 1_000_000

/**
 * 百万分之 → 百分数，四舍五入到 0.01%：fixed 时固定两位小数（31.36%、30.00%），否则去掉末尾的 0（30%、52.5%、35.25%）。
 */
export function formatPpm(ppm: Ppm, fixed = false): string {
  if (!Number.isSafeInteger(ppm)) return PLACEHOLDER
  const hundredths = divRound(ppm, 100)
  const abs = Math.abs(hundredths)
  const whole = Math.floor(abs / 100)
  const frac = String(abs % 100).padStart(2, '0')
  const text = fixed ? `${whole}.${frac}` : frac === '00' ? `${whole}` : `${whole}.${frac.replace(/0$/, '')}`
  return `${hundredths < 0 ? '-' : ''}${text}%`
}

/** 生态费率和来源：「33.86% · 2026-10 反推」「30% · 默认」「35.25% · 手动」。 */
export function ecoRateText(model: Pick<EstimateModel, 'eco_rate_ppm' | 'eco_rate_source' | 'eco_rate_derived'>): string {
  switch (model.eco_rate_source) {
    case 'derived':
      return `${formatPpm(model.eco_rate_ppm, true)} · ${model.eco_rate_derived?.month ?? PLACEHOLDER} 反推`
    case 'default':
      return `${formatPpm(model.eco_rate_ppm)} · 默认`
    case 'manual':
      return `${formatPpm(model.eco_rate_ppm)} · 手动`
  }
}

/** 和结算单 total_diamond 的差（万分比）→ 带符号、两位小数：730 → "+7.30%"，-99 → "-0.99%"，0 → "0.00%"；null 是「—」。 */
export function formatDiffBps(bps: number | null): string {
  if (bps === null || !Number.isSafeInteger(bps)) return PLACEHOLDER
  const abs = Math.abs(bps)
  const text = `${Math.floor(abs / 100)}.${String(abs % 100).padStart(2, '0')}%`
  return bps > 0 ? `+${text}` : bps < 0 ? `-${text}` : text
}

/** 钻石按万写：66,680,561 → "6,668 万钻"（四舍五入到万）。 */
export function formatWanDiamonds(n: number): string {
  if (!Number.isSafeInteger(n)) return PLACEHOLDER
  return `${formatInteger(divRound(n, 10_000))} 万钻`
}

/** 标题旁的小字：结算期起止、算到哪天。还没有过完的一天时写「首日未过完」。 */
export function estimateRangeText(estimate: Pick<Estimate, 'start_day' | 'end_day' | 'through_day'>, today: Day): string {
  const span = formatDaySpan(estimate.start_day, estimate.end_day, today)
  return estimate.through_day === null ? `${span} · 首日未过完` : `${span} · 算到 ${formatMonthDay(estimate.through_day)}`
}

// ───────────────────────── 网易原文 ─────────────────────────

/** 结算单状态（网易原文）→ 中文和颜色；不认识的原样显示。 */
const STATEMENT_STATUS: Record<string, { label: string; tone: Tone }> = {
  init: { label: '未结算', tone: 'neutral' },
  applying: { label: '结算中', tone: 'neutral' },
  pay_success: { label: '已打款', tone: 'ok' },
  pay_fail: { label: '打款失败', tone: 'bad' },
  fail: { label: '结算失败', tone: 'bad' },
  need_modify: { label: '结算信息待更正', tone: 'warn' },
}

export function statementStatus(status: string): { label: string; tone: Tone } {
  return Object.hasOwn(STATEMENT_STATUS, status) ? (STATEMENT_STATUS[status] as { label: string; tone: Tone }) : { label: status || PLACEHOLDER, tone: 'neutral' }
}

const PAY_TYPE: Record<string, string> = {
  company_owned: '企业自行开票',
  individual_withhold: '个人代扣代缴',
  individual_owned: '个人自备税票',
}

/** 结算类型（网易原文）→ 中文；不认识的原样，没有时「—」。 */
export function payTypeLabel(type: string | null): string {
  if (type === null || type === '') return PLACEHOLDER
  return Object.hasOwn(PAY_TYPE, type) ? (PAY_TYPE[type] as string) : type
}

/** 会估税的结算类型：个人代扣代缴。 */
export const withholds = (payType: string | null) => payType === 'individual_withhold'

export const WINDOW_LABEL: Record<StatementWindow, string> = { period: '结算期', natural: '自然月' }

const REASON_LABEL: Record<Exclude<ReversalReason | StatementWindowReason, ''>, string> = {
  no_statement: '未出单',
  ambiguous: '同月多张',
  flow_incomplete: '流水不齐',
  no_flow: '无流水',
  out_of_range: '超出 15%–50%',
  bad_status: '状态不可用',
  not_listed: '已不在',
  pc_unsupported: '电脑版不算',
}

/** 反推无效的原因的短语；不认识的原样。 */
export function reasonLabel(reason: string): string {
  return Object.hasOwn(REASON_LABEL, reason) ? (REASON_LABEL[reason as keyof typeof REASON_LABEL] as string) : reason
}

/** 一个月的反推结果：有效是费率，无效是原因。 */
export function reversalText(r: Pick<EstimateReversal, 'valid' | 'reason' | 'eco_rate_ppm'>): string {
  return r.valid && r.eco_rate_ppm !== null ? formatPpm(r.eco_rate_ppm, true) : reasonLabel(r.reason)
}

/**
 * 结算单的顺序：服务端按账号、平台（手机版在前）、月份（新的在前）、编号给；同一个「账号 × 平台 × 月」里网易已经不再列出的
 * 排到还列着的后面，别的不动。
 */
export function orderStatements<T extends { account_id: number; platform: Platform; month: string; listed: boolean }>(list: readonly T[]): T[] {
  const groups = new Map<string, number>()
  const keyOf = (s: T) => `${s.account_id}:${s.platform}:${s.month}`
  list.forEach((s, i) => {
    if (!groups.has(keyOf(s))) groups.set(keyOf(s), i)
  })
  return list
    .map((s, i) => ({ s, i, group: groups.get(keyOf(s)) ?? i }))
    .toSorted((a, b) => a.group - b.group || Number(b.s.listed) - Number(a.s.listed) || a.i - b.i)
    .map((x) => x.s)
}

// ───────────────────────── 合计 ─────────────────────────

export type EstimateTotals = {
  diamonds: number
  flowFen: Fen
  shareFen: Fen
  incentivesFen: Fen
  pretaxFen: Fen
  taxFen: Fen
  afterTaxFen: Fen
  /** 有手机版模型的行数（0 时金额的合计是「—」）。 */
  modeled: number
}

/** 各「账号 × 平台」的合计：流水含电脑版，钱只有手机版的主数字。 */
export function estimateTotals(accounts: readonly AccountEstimate[]): EstimateTotals {
  const t: EstimateTotals = { diamonds: 0, flowFen: 0, shareFen: 0, incentivesFen: 0, pretaxFen: 0, taxFen: 0, afterTaxFen: 0, modeled: 0 }
  for (const a of accounts) {
    t.diamonds += a.diamonds
    t.flowFen += a.flow_fen
    const m = a.model
    if (!m) continue
    t.modeled++
    t.shareFen += m.share_fen
    if (m.main === 'with_incentives') t.incentivesFen += m.incentives_fen
    t.pretaxFen += m.pretax_fen
    t.taxFen += m.tax_fen
    t.afterTaxFen += m.after_tax_fen
  }
  return t
}

/** 有流水不齐的「账号 × 平台」（「流水不齐」徽标点开看缺哪些）。 */
export function incompleteAccounts(accounts: readonly AccountEstimate[]): AccountEstimate[] {
  return accounts.filter((a) => !a.flow.complete)
}

/** 流水不齐的一行事实：「缺 1 天 · 关联 1 天」。 */
export function flowGapFacts(flow: AccountEstimate['flow']): string {
  const parts = [
    flow.missing_days > 0 ? `缺 ${flow.missing_days} 天` : null,
    flow.disputed_days > 0 ? `争议 ${flow.disputed_days} 天` : null,
    flow.linked_days > 0 ? `关联 ${flow.linked_days} 天` : null,
  ].filter((p): p is string => p !== null)
  return parts.join(' · ')
}

/** 「主数字用不含激励的」那种情况：两组税前并列，旁边给外推的本期总钻石。 */
export const splitsIncentives = (m: Pick<EstimateModel, 'main' | 'projection'>) => m.main === 'without_incentives' && m.projection.crosses_cap

/** 模组激励档位：0 是「—」。 */
export const tierText = (tier: number) => (tier > 0 ? String(tier) : PLACEHOLDER)

/** 成员应得一笔的「账号 · 平台」（与 period-model 的 rowLabel 一样的写法）。 */
export const accountPlatform = (row: { account_label: string; platform: Platform }) => `${row.account_label} · ${row.platform === 'pe' ? 'PE' : 'PC'}`

// ───────────────────────── 什么时候显示预估 ─────────────────────────

/**
 * 结算期页、总览要不要显示预估：已经开始、还没结清（没录到账、没算完）的期。已经结清（定格）的期不显示。
 */
export function showsEstimate(period: { start_day: Day; status: PeriodStatus }, today: Day): boolean {
  return period.start_day <= today && period.status !== 'settled'
}

/** 只看自己的人：没绑定成员、或者没有预估应得时不显示。 */
export function ownEstimate(estimate: Pick<Estimate, 'members'>): Estimate['members'][number] | null {
  const own = estimate.members[0]
  if (!own || (own.estimated_fen === 0 && own.items.length === 0)) return null
  return own
}

// ───────────────────────── 手动费率的输入 ─────────────────────────

/** 输入的百分数 → 百万分之：「35.25」「35.25%」→ 352500；最多 4 位小数，0 ≤ 值 < 100。不合规时返回 null。 */
export function parsePercentPpm(input: string): Ppm | null {
  const m = /^(\d{1,2})(?:\.(\d{1,4}))?\s*%?$/.exec(input.trim())
  if (!m) return null
  const ppm = Number(m[1]) * 10_000 + Number((m[2] ?? '').padEnd(4, '0'))
  return ppm >= 0 && ppm < PPM ? ppm : null
}

/** 百万分之 → 输入框里的百分数：352500 → "35.25"，300000 → "30"。 */
export function ppmToPercentInput(ppm: Ppm): string {
  const whole = Math.floor(ppm / 10_000)
  const frac = String(ppm % 10_000).padStart(4, '0').replace(/0+$/, '')
  return frac ? `${whole}.${frac}` : String(whole)
}
