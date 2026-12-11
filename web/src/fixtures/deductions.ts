/*
 * internal/ledger/deductions.go 的 Settle 的照搬，只用来生成示例数据（真实计算在服务端）。全程整数（BigInt），没有浮点。
 * 一期的计算顺序，每个「账号 × 平台」：
 *   1. 到账 B；
 *   2. 扣税费：按比例的 B × 比例；固定金额、范围是这一行的整笔记在它上面；固定金额、范围是全部的按各行 B 占比摊；
 *   3. 扣范围是全部或某一行的共有成本：同上，基数、占比都用税后 A；
 *   4. A2 照原来的规则（distribute）分到各「组件 × 平台」，没设比例的那部分留在公账；
 *   5. 范围是某个组件的共有成本（组件成本）：从这个组件本期分到的 E 里扣（按比例的是 E × 比例），按各「组件 × 平台」分到的占比摊，
 *      累计不能超过 E；
 *   6. 扣了组件成本的「组件 × 平台」，剩下的按成员比例重新分。
 * Lenient（预估用）：扣不下去时不报错，扣到 0 / 分到的为止，标 capped。
 * 本文件只用相对路径 + .ts 后缀导入运行时代码，node --test 可以直接加载。
 */
import type { Platform } from '@/types/common'

import { distribute, type DistributeItem, type Distribution } from './distribute.ts'

export type SampleDeduction = {
  name: string
  stage: 'tax' | 'cost'
  kind: 'percent' | 'fixed'
  /** 按比例：万分比；固定金额：分。 */
  value: number
  account_id: number | null
  platform: Platform | null
  component_id: number | null
}

export type SettleRow = { account_id: number; platform: Platform; bank_fen: number; total_diamonds: number; items: readonly DistributeItem[] }

/** 一项扣除在一行上扣了多少：key 只有组件成本才有（摊到哪个「组件 × 平台」）。 */
export type DeductionAmount = { position: number; key: string | null; amount_fen: number }

export type SettledRow = {
  account_id: number
  platform: Platform
  bank_fen: number
  tax_fen: number
  cost_fen: number
  after_tax_fen: number
  net_fen: number
  component_cost_fen: number
  /** A2 分出来的结果；shares 已经扣过组件成本。 */
  dist: Distribution
  /** 每个参与分成的「组件 × 平台」分到的（扣组件成本之前）和扣的组件成本。 */
  allotted: Map<string, number>
  component_costs: Map<string, number>
  amounts: DeductionAmount[]
  capped: boolean
}

export type ComponentCost = { component_id: number; allotted_fen: number; cost_fen: number; capped: boolean }

export type Settlement = { rows: SettledRow[]; components: ComponentCost[] }

export type DeductionErrorInfo = {
  code: 'deduction_exceeds_bank' | 'deduction_unallocatable' | 'component_cost_exceeds'
  /** 是扣除项的第几项（从 0 数起，错误体的 index）。 */
  position: number
  name: string
  stage: 'tax' | 'cost'
  account_id: number
  platform: Platform | null
  component_id: number
  allotted_fen: number
  cost_fen: number
}

/** Settle 算不下去（同 ledger.DeductionError）。 */
export class SettleError extends Error {
  readonly info: DeductionErrorInfo
  constructor(info: DeductionErrorInfo) {
    super(`${info.code}：${info.name}`)
    this.info = info
  }
}

const isGlobal = (d: SampleDeduction) => d.account_id === null && d.component_id === null
const ofComponent = (d: SampleDeduction) => d.component_id !== null
const appliesToRow = (d: SampleDeduction, accountId: number, platform: Platform) =>
  isGlobal(d) || (d.account_id === accountId && d.platform === platform)

/** num ÷ den 四舍五入（den > 0），恰好一半时远离 0。 */
function roundDiv(num: bigint, den: bigint): bigint {
  const neg = num < 0n
  const abs = neg ? -num : num
  let q = abs / den
  if (2n * (abs - q * den) >= den) q += 1n
  return neg ? -q : q
}

/** base × 万分比 bps，四舍五入到分（ledger.percentOf）。 */
export function percentOf(base: number, bps: number): number {
  return Number(roundDiv(BigInt(Math.max(base, 0)) * BigInt(bps), 10_000n))
}

/**
 * 把 amount 按 weights 的占比分开（ledger.apportion）：各份先四舍五入，再一分一分补差——多了只从向上舍入的里扣、偏得多的先扣；
 * 少了只给向下舍入的补；并列保持原顺序。权重合计不是正数时为 null。
 */
export function apportion(amount: number, weights: readonly number[]): number[] | null {
  const ws = weights.map((w) => BigInt(Math.max(w, 0)))
  const total = ws.reduce((a, b) => a + b, 0n)
  if (total <= 0n) return null
  const a = BigInt(amount)
  const out = ws.map((w) => roundDiv(a * w, total))
  // 舍入值 − 精确值，乘上 total
  const gaps = ws.map((w, i) => (out[i] ?? 0n) * total - a * w)
  let diff = a - out.reduce((x, y) => x + y, 0n)
  if (diff !== 0n) {
    const candidates = gaps
      .map((g, i) => ({ g, i }))
      .filter(({ g }) => (diff < 0n && g > 0n) || (diff > 0n && g < 0n))
      .toSorted((x, y) => {
        const c = x.g < y.g ? -1 : x.g > y.g ? 1 : 0
        return diff < 0n ? -c : c
      })
    const step = diff > 0n ? 1n : -1n
    for (const { i } of candidates) {
      if (diff === 0n) break
      out[i] = (out[i] ?? 0n) + step
      diff -= step
    }
  }
  return out.map(Number)
}

function applyRowDeduction(rows: SettledRow[], pos: number, d: SampleDeduction, base: readonly number[], lenient: boolean): void {
  const amounts = base.map(() => 0)
  const applies = base.map(() => false)
  if (d.kind === 'percent') {
    rows.forEach((r, i) => {
      if (appliesToRow(d, r.account_id, r.platform)) {
        applies[i] = true
        amounts[i] = percentOf(base[i] ?? 0, d.value)
      }
    })
  } else if (!isGlobal(d)) {
    rows.forEach((r, i) => {
      if (appliesToRow(d, r.account_id, r.platform)) {
        applies[i] = true
        amounts[i] = d.value
      }
    })
  } else {
    const shares = apportion(d.value, base)
    if (!shares) {
      if (lenient) return
      throw new SettleError({ code: 'deduction_unallocatable', position: pos, name: d.name, stage: d.stage, account_id: 0, platform: null, component_id: 0, allotted_fen: 0, cost_fen: 0 })
    }
    shares.forEach((fen, i) => {
      applies[i] = true
      amounts[i] = fen
    })
  }
  rows.forEach((s, i) => {
    if (!applies[i]) return
    const left = s.bank_fen - s.tax_fen - s.cost_fen
    let amount = amounts[i] ?? 0
    if (amount > left) {
      if (!lenient) {
        throw new SettleError({ code: 'deduction_exceeds_bank', position: pos, name: d.name, stage: d.stage, account_id: s.account_id, platform: s.platform, component_id: 0, allotted_fen: 0, cost_fen: 0 })
      }
      amount = Math.max(left, 0)
      s.capped = true
    }
    if (d.stage === 'tax') s.tax_fen += amount
    else s.cost_fen += amount
    s.amounts.push({ position: pos, key: null, amount_fen: amount })
  })
}

function applyComponentCosts(rows: SettledRow[], items: readonly SampleDeduction[], componentOf: ReadonlyMap<string, number>, lenient: boolean): ComponentCost[] {
  const byComponent = new Map<number, ComponentCost>()
  items.forEach((d, pos) => {
    if (!ofComponent(d) || d.component_id === null) return
    const componentId = d.component_id
    const spots: { row: number; key: string }[] = []
    const left: number[] = []
    let allotted = 0
    rows.forEach((r, i) => {
      const keys = [...r.allotted.keys()].filter((k) => componentOf.get(k) === componentId).toSorted()
      for (const k of keys) {
        spots.push({ row: i, key: k })
        left.push((r.allotted.get(k) ?? 0) - (r.component_costs.get(k) ?? 0))
        allotted += r.allotted.get(k) ?? 0
      }
    })
    let c = byComponent.get(componentId)
    if (!c) {
      c = { component_id: componentId, allotted_fen: allotted, cost_fen: 0, capped: false }
      byComponent.set(componentId, c)
    }
    let amount = d.kind === 'percent' ? percentOf(allotted, d.value) : d.value
    const remaining = allotted - c.cost_fen
    if (amount > remaining) {
      if (!lenient) {
        throw new SettleError({ code: 'component_cost_exceeds', position: pos, name: d.name, stage: d.stage, account_id: 0, platform: null, component_id: componentId, allotted_fen: allotted, cost_fen: c.cost_fen + amount })
      }
      amount = Math.max(remaining, 0)
      c.capped = true
    }
    c.cost_fen += amount
    let parts = spots.map(() => 0)
    if (amount > 0) {
      const p = apportion(amount, left)
      if (!p) {
        throw new SettleError({ code: 'component_cost_exceeds', position: pos, name: d.name, stage: d.stage, account_id: 0, platform: null, component_id: componentId, allotted_fen: allotted, cost_fen: c.cost_fen })
      }
      parts = p
    }
    spots.forEach((sp, k) => {
      const r = rows[sp.row]
      if (!r) return
      r.component_costs.set(sp.key, (r.component_costs.get(sp.key) ?? 0) + (parts[k] ?? 0))
      r.amounts.push({ position: pos, key: sp.key, amount_fen: parts[k] ?? 0 })
    })
  })
  const seen = new Set<number>()
  const out: ComponentCost[] = []
  for (const d of items) {
    if (d.component_id === null || seen.has(d.component_id)) continue
    seen.add(d.component_id)
    const c = byComponent.get(d.component_id)
    if (c) out.push(c)
  }
  return out
}

/** 按文件开头的顺序算一期。componentOf：「组件 × 平台」的 key → 组件。算不下去时抛 SettleError（lenient 时不抛）。 */
export function settle(input: readonly SettleRow[], items: readonly SampleDeduction[], componentOf: ReadonlyMap<string, number>, lenient = false): Settlement {
  const rows: SettledRow[] = input.map((r) => ({
    account_id: r.account_id,
    platform: r.platform,
    bank_fen: r.bank_fen,
    tax_fen: 0,
    cost_fen: 0,
    after_tax_fen: 0,
    net_fen: 0,
    component_cost_fen: 0,
    dist: { registered_diamonds: 0, distributable_fen: 0, company_fen: 0, shares: [] },
    allotted: new Map(),
    component_costs: new Map(),
    amounts: [],
    capped: false,
  }))
  for (const stage of ['tax', 'cost'] as const) {
    const base = rows.map((r) => (stage === 'tax' ? Math.max(r.bank_fen, 0) : Math.max(r.bank_fen - r.tax_fen, 0)))
    items.forEach((d, pos) => {
      if (d.stage !== stage || ofComponent(d)) return
      applyRowDeduction(rows, pos, d, base, lenient)
    })
  }
  input.forEach((r, i) => {
    const s = rows[i]
    if (!s) return
    s.after_tax_fen = s.bank_fen - s.tax_fen
    s.net_fen = s.after_tax_fen - s.cost_fen
    s.dist = distribute(s.net_fen, r.total_diamonds, r.items)
    for (const sh of s.dist.shares) s.allotted.set(sh.key, (s.allotted.get(sh.key) ?? 0) + sh.fen)
  })
  const components = applyComponentCosts(rows, items, componentOf, lenient)
  for (const s of rows) {
    for (const [key, cost] of s.component_costs) {
      if (cost === 0) continue
      s.component_cost_fen += cost
      const idx = s.dist.shares.flatMap((sh, j) => (sh.key === key ? [j] : []))
      const parts = apportion((s.allotted.get(key) ?? 0) - cost, idx.map((j) => s.dist.shares[j]?.bps ?? 0))
      if (!parts) continue
      idx.forEach((j, k) => {
        const sh = s.dist.shares[j]
        if (sh) s.dist.shares[j] = { ...sh, fen: parts[k] ?? 0 }
      })
    }
  }
  return { rows, components }
}

const yuan = (fen: number) => `${fen < 0 ? '-' : ''}${Math.floor(Math.abs(fen) / 100)}.${String(Math.abs(fen) % 100).padStart(2, '0')}`

/** 算不下去时给接口的说明（ledger.deductionAPIError）。 */
export function settleErrorDetail(info: DeductionErrorInfo, accountLabel: (id: number) => string, componentName: (id: number) => string): string {
  if (info.code === 'deduction_unallocatable') return `扣除项「${info.name}」是范围为全部的固定金额，没有可以摊的到账`
  if (info.code === 'component_cost_exceeds') {
    return `组件「${componentName(info.component_id)}」本期分到 ${yuan(info.allotted_fen)} 元，共有成本要扣 ${yuan(info.cost_fen)} 元（到「${info.name}」为止），超过了分到的`
  }
  return `扣除项「${info.name}」扣完以后 ${accountLabel(info.account_id)} ${info.platform === 'pc' ? '电脑版' : '手机版'}是负数`
}
