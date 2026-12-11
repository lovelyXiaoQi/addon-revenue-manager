/*
 * 结算期的扣除项（税费、共有成本、组件成本）和到账来源、与网易结算单的对照：列表怎么写、本期各项扣了多少、编辑时的草稿与校验、
 * 后端的错误代号对到哪一行。不涉及 React，node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { Fen, Platform } from '@/types/common'
import type { AccountRow, Deduction, DeductionInput, StatementCheck } from '@/types/periods'

import { formatFen, formatSharePercent } from '../../lib/format.ts'
import { parseBankInput, platformLabel } from './period-model.ts'

/** 界面上的三类：税费（stage tax）、共有成本（stage cost，范围是全部或「账号 × 平台」）、组件成本（stage cost，范围是某个组件）。 */
export type DeductionGroup = 'tax' | 'cost' | 'component'

export const GROUP_LABEL: Record<DeductionGroup, string> = { tax: '税费', cost: '共有成本', component: '组件成本' }

const GROUP_ORDER: Record<DeductionGroup, number> = { tax: 0, cost: 1, component: 2 }

export const groupOf = (d: Pick<Deduction, 'stage' | 'component_id'>): DeductionGroup =>
  d.stage === 'tax' ? 'tax' : d.component_id !== null ? 'component' : 'cost'

/** 按 税费 → 共有成本 → 组件成本 排（同一类里保持先后）。 */
export function byGroup<T extends Pick<Deduction, 'stage' | 'component_id'>>(items: readonly T[]): T[] {
  return items
    .map((d, i) => ({ d, i }))
    .toSorted((a, b) => GROUP_ORDER[groupOf(a.d)] - GROUP_ORDER[groupOf(b.d)] || a.i - b.i)
    .map(({ d }) => d)
}

/** 方式与数值：「13%」「6.25%」「¥ 2,000.00」。 */
export const valueText = (d: Pick<Deduction, 'kind' | 'value'>) => (d.kind === 'percent' ? formatSharePercent(d.value) : formatFen(d.value))

export const KIND_LABEL: Record<Deduction['kind'], string> = { percent: '按比例', fixed: '固定金额' }

/** 范围：「全部」「账号 1 · PE」「齿轮工坊」（网易没给名字的写编号）。 */
export function scopeText(d: Pick<Deduction, 'account_id' | 'platform' | 'component_id' | 'component_name'>, accountLabel: (id: number) => string): string {
  if (d.component_id !== null) return d.component_name || `组件 #${d.component_id}`
  if (d.account_id !== null) return `${accountLabel(d.account_id)} · ${platformLabel(d.platform ?? 'pe')}`
  return '全部'
}

/** 有没有要显示扣除列的东西：有扣除项，或者有行定格了税费、共有成本（扣除项后来删了也要看得到）。 */
export function showsDeductionColumns(items: readonly Deduction[] | undefined, accounts: readonly Pick<AccountRow, 'tax_fen' | 'cost_fen'>[]): boolean {
  return (items?.length ?? 0) > 0 || accounts.some((a) => (a.tax_fen ?? 0) > 0 || (a.cost_fen ?? 0) > 0)
}

/** 这一期有没有定格了扣除的行：有的话改或清任何一行的到账（含改回结算单），整期都要重新计算。 */
export const frozenDeductions = (accounts: readonly Pick<AccountRow, 'calculated' | 'deductions_preview' | 'deductions'>[]) =>
  accounts.some((a) => a.calculated && !a.deductions_preview && a.deductions.length > 0)

/** 改到账、清到账、改回结算单的确认里，定格了扣除的期要加的那一句后果。 */
export const WHOLE_PERIOD_EFFECT = '整期需重新计算'

// ───────────────────────── 到账来源、与结算单的对照 ─────────────────────────

export type StatementTag = { tone: 'neutral' | 'warn' | 'bad'; label: string }

const UNUSABLE_LABEL: Record<string, string> = { bad_status: '结算单状态不可用', negative: '结算单扣费大于税前', too_large: '结算单金额超限' }

/**
 * 到账那一格旁边和结算单对照的徽标：不一致、同月多张、用不了（按原因）；没录到账、网易还没出的是「未出单」。一致的、有一张用得了
 * 而还没录的（输入框旁有结算单的数）不标。
 */
export function statementTag(row: Pick<AccountRow, 'statement_check' | 'bank_amount_fen'>): StatementTag | null {
  const c = row.statement_check
  switch (c.state) {
    case 'mismatch':
      return { tone: 'warn', label: '与结算单不一致' }
    case 'ambiguous':
      return { tone: 'warn', label: '同月多张' }
    case 'unusable':
      return { tone: 'warn', label: UNUSABLE_LABEL[c.reason ?? ''] ?? '结算单不可用' }
    case 'none':
      return row.bank_amount_fen === null ? { tone: 'neutral', label: '未出单' } : null
    default:
      return null
  }
}

/** 能不能「改回结算单」：录了到账、和那张用得了的结算单对不上。 */
export const canRevertToStatement = (row: Pick<AccountRow, 'bank_amount_fen' | 'statement_check'>) =>
  row.bank_amount_fen !== null && row.statement_check.state === 'mismatch' && row.statement_check.amount_fen !== null

/** 网易结算单这一期算出来的到账（用来对照的数）；没有时 null。 */
export const statementAmount = (c: StatementCheck): Fen | null => (c.state === 'mismatch' || c.state === 'unfilled' || c.state === 'match' ? c.amount_fen : null)

// ───────────────────────── 编辑 ─────────────────────────

/** 编辑中的一项：value 是输入框里的字（比例是百分数、金额是元）；scope 是 all、「账号:平台」或「c:组件」。 */
export type DeductionDraft = { key: string; name: string; group: DeductionGroup; kind: Deduction['kind']; value: string; scope: string }

export type DraftField = 'name' | 'value' | 'scope'

export type DraftError = { index: number; field: DraftField; message: string }

const MAX_NAME = 30
const MAX_ITEMS = 40

export const scopeKey = (d: Pick<Deduction, 'account_id' | 'platform' | 'component_id'>) =>
  d.component_id !== null ? `c:${d.component_id}` : d.account_id !== null ? `${d.account_id}:${d.platform ?? 'pe'}` : 'all'

/** 万分比 → 输入框里的百分数（去掉末尾的 0）：600 → "6"，625 → "6.25"。 */
function percentInput(bps: number): string {
  const whole = Math.floor(bps / 100)
  const frac = String(bps % 100).padStart(2, '0').replace(/0+$/, '')
  return frac ? `${whole}.${frac}` : String(whole)
}

export function draftOf(d: Deduction, key: string): DeductionDraft {
  const yuan = `${Math.floor(d.value / 100)}.${String(d.value % 100).padStart(2, '0')}`
  return { key, name: d.name, group: groupOf(d), kind: d.kind, value: d.kind === 'percent' ? percentInput(d.value) : yuan, scope: scopeKey(d) }
}

/** 百分数（最多两位小数，0–100）→ 万分比。 */
export function parsePercent(text: string): { ok: true; bps: number } | { ok: false; error: string } {
  const t = text.trim().replace(/%$/, '').trim()
  if (t === '') return { ok: false, error: '请填比例' }
  const m = /^(\d{1,3})(?:\.(\d{1,2}))?$/.exec(t)
  if (!m) return { ok: false, error: '最多两位小数' }
  const bps = Number(m[1]) * 100 + Number((m[2] ?? '').padEnd(2, '0'))
  if (bps > 10_000) return { ok: false, error: '不超过 100%' }
  return { ok: true, bps }
}

/** 保存前的检查（同服务端的 normalizeDeductions）：出错的格子各自一条，按行、按格子的先后。 */
export function checkDrafts(drafts: readonly DeductionDraft[]): { errors: DraftError[]; items: DeductionInput[] } {
  const errors: DraftError[] = []
  const items: DeductionInput[] = []
  const seen = new Map<string, number>()
  if (drafts.length > MAX_ITEMS) errors.push({ index: MAX_ITEMS, field: 'name', message: `最多 ${MAX_ITEMS} 项` })
  drafts.forEach((d, index) => {
    const name = d.name.trim()
    const stage = d.group === 'tax' ? 'tax' : 'cost'
    const n = [...name].length
    if (n === 0) errors.push({ index, field: 'name', message: '请填名称' })
    else if (n > MAX_NAME) errors.push({ index, field: 'name', message: `最多 ${MAX_NAME} 个字` })
    else if (seen.has(`${stage}:${name}`)) errors.push({ index, field: 'name', message: '同一阶段内重名' })
    else seen.set(`${stage}:${name}`, index)
    let value = 0
    if (d.kind === 'percent') {
      const p = parsePercent(d.value)
      if (p.ok) value = p.bps
      else errors.push({ index, field: 'value', message: p.error })
    } else {
      const p = parseBankInput(d.value)
      if (!p.ok) errors.push({ index, field: 'value', message: p.error })
      else if (p.fen <= 0) errors.push({ index, field: 'value', message: '要大于 0' })
      else value = p.fen
    }
    const input: DeductionInput = { name, stage, kind: d.kind, value }
    if (d.group === 'component') {
      const id = /^c:(\d+)$/.exec(d.scope)?.[1]
      if (!id) errors.push({ index, field: 'scope', message: '请选组件' })
      else input.component_id = Number(id)
    } else if (d.scope !== 'all') {
      const m = /^(\d+):(pe|pc)$/.exec(d.scope)
      if (!m) errors.push({ index, field: 'scope', message: '请选范围' })
      else {
        input.account_id = Number(m[1])
        input.platform = m[2] as Platform
      }
    }
    items.push(input)
  })
  return { errors, items }
}

/** 服务端的错误 → 哪一行哪一格：行是错误体的 index（从 0 数起；重名的指向后出现的那一项），格按代号；rows 是编辑中的行数。 */
export function errorTarget(code: string, index: number | null, rows: number): Omit<DraftError, 'message'> | null {
  const field: DraftField | null =
    code === 'bad_deduction_name' || code === 'duplicate_deduction_name'
      ? 'name'
      : code === 'bad_deduction_value' || code === 'bad_deduction_kind'
        ? 'value'
        : code === 'bad_deduction_scope' || code === 'component_not_registered' || code === 'bad_deduction_stage'
          ? 'scope'
          : null
  if (!field || index === null || index >= rows) return null
  return { index, field }
}
