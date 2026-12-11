/*
 * internal/estimate 的照搬（estimate.go、model.go），只用来生成示例数据（真实计算在服务端）。全程整数（BigInt），没有浮点。
 *
 * 1 钻 = 1 分。费率、比例是百万分之（PPM）。一件作品的所得 dev = D × (1 − e) × (s + (1 − s) × r)：
 * 把 s、r、e 都写成「整数 ÷ PPM」，每件的精确值就是 D × f × (PPM − e) ÷ PPM³，其中 f = s × PPM + (PPM − s) × r，
 * 同一个分母，比大小、补差都在整数上做。四舍五入恰好一半时远离 0。
 *
 * 本文件只用相对路径 + .ts 后缀导入运行时代码，node --test 可以直接加载。
 */

export const PPM = 1_000_000
const BIG_PPM = 1_000_000n

/** 反推不出来时的生态费率：30%。 */
export const DEFAULT_ECO_PPM = 300_000
/** 账号本期总流水到这个数（含）以上，没有模组激励和流水激励。 */
export const CAP_DIAMONDS = 50_000_000
/** 模组激励每一档最多几件。 */
const MAX_PER_TIER = 3
/** 有完整流水的天数不到这么多天时不外推。 */
const MIN_PROJECT_DAYS = 3
/** 反推出来的生态费率只在 15%～50%（含两端）之间才算数。 */
const MIN_DERIVED_PPM = 150_000
const MAX_DERIVED_PPM = 500_000
/** 不拿来反推的结算单状态：结算失败、结算信息待更正。 */
const UNUSABLE_STATUSES: Readonly<Record<string, true>> = { fail: true, need_modify: true }
/** 往前找几个月的结算单。 */
export const MAX_LOOKBACK = 3
export const PAY_TYPE_WITHHOLD = 'individual_withhold'

type Step = readonly [below: number, value: number]

/** 在 steps 里找第一档 below > v 的，都不是时取 rest。 */
function pick(steps: readonly Step[], v: number, rest: number): number {
  for (const [below, value] of steps) if (v < below) return value
  return rest
}

/** 分成返还 r（按账号总流水 S）。 */
const REBATE_STEPS: readonly Step[] = [
  [100_000, 500_000],
  [300_000, 300_000],
  [500_000, 200_000],
  [1_000_000, 100_000],
]
/** 开发者分成比例 s（按单件流水 D）。 */
const SHARE_STEPS: readonly Step[] = [
  [1_000_000, 500_000],
  [10_000_000, 525_000],
]
const SHARE_TOP = 550_000
/** 模组激励档位（按单件流水 D）。 */
const TIER_STEPS: readonly Step[] = [
  [100_000, 0],
  [500_000, 1],
  [1_000_000, 2],
  [3_000_000, 3],
  [5_000_000, 4],
  [50_000_000, 5],
]
const TIER_FEN = [0, 10_000, 50_000, 100_000, 300_000, 500_000] as const
/** 流水激励（按账号总流水 S，分）。 */
const FLOW_INCENTIVE_STEPS: readonly Step[] = [
  [1_000_000, 0],
  [5_000_000, 20_000],
  [10_000_000, 100_000],
]
const TAX_FREE_FEN = 80_000
const TAX_FLAT_FEN = 400_000

/** num ÷ den 四舍五入到整数（den > 0），恰好一半时远离 0。 */
export function roundDiv(num: bigint, den: bigint): bigint {
  const neg = num < 0n
  const abs = neg ? -num : num
  let q = abs / den
  if (2n * (abs - q * den) >= den) q += 1n
  return neg ? -q : q
}

export type ModelItem = { id: number; diamonds: number }

export type ModelAmounts = { pretax_fen: number; tax_fen: number; after_tax_fen: number }

export type ModelItemResult = {
  id: number
  diamonds: number
  share_rate_ppm: number
  income_fen: number
  /** 其中分成返还 D × (1 − e) × (1 − s) × r；各项之和等于 ModelResult.rebate_fen。 */
  rebate_fen: number
  tier: number
  incentive_fen: number
}

export type ModelResult = {
  s_diamonds: number
  rebate_rate_ppm: number
  items: ModelItemResult[]
  w_fen: number
  share_fen: number
  /** 分成里返还的部分。 */
  rebate_fen: number
  /** 模组激励各档（0–5，降档、封顶之后）的作品数。 */
  tier_counts: number[]
  module_incentive_fen: number
  flow_incentive_fen: number
  capped: boolean
  with_incentives: ModelAmounts
  without_incentives: ModelAmounts
}

/** 按流水从高到低（一样多按 id）排好的一份，负数按 0。 */
function normalized(items: readonly ModelItem[]): ModelItem[] {
  return items.map((it) => ({ id: it.id, diamonds: Math.max(it.diamonds, 0) })).toSorted((a, b) => b.diamonds - a.diamonds || a.id - b.id)
}

/** s × PPM + (PPM − s) × r：s + (1 − s) × r 乘上 PPM²。 */
const factor = (s: number, r: number) => BigInt(s) * BIG_PPM + BigInt(PPM - s) * BigInt(r)

/** 个人税（参考实现的公式）：不到 800 元 0；不到 4000 元 (T − 800) × 20%；以上 T × 16%。 */
export function tax(pretaxFen: number): number {
  if (pretaxFen < TAX_FREE_FEN) return 0
  if (pretaxFen < TAX_FLAT_FEN) return Number(roundDiv(BigInt(pretaxFen - TAX_FREE_FEN), 5n))
  return Number(roundDiv(BigInt(pretaxFen) * 4n, 25n))
}

function amounts(pretax: number, withhold: boolean): ModelAmounts {
  const t = withhold ? tax(pretax) : 0
  return { pretax_fen: pretax, tax_fen: t, after_tax_fen: pretax - t }
}

const cmpBig = (a: bigint, b: bigint) => (a < b ? -1 : a > b ? 1 : 0)

/**
 * 把合计 total 分给各项（精确值是 exact[i] ÷ den）：各项先四舍五入，再一分一分补差——多了只从向上舍入的项里扣、
 * 「舍入值 − 精确值」大的先扣；少了只给向下舍入的项补、「精确值 − 舍入值」大的先补；并列时按原顺序。
 */
function apportion(exact: readonly bigint[], den: bigint, total: number): number[] {
  const out = exact.map((v) => roundDiv(v, den))
  const diffs = exact.map((v, i) => (out[i] ?? 0n) * den - v)
  let sum = out.reduce((a, b) => a + b, 0n)
  const target = BigInt(total)
  const idx = exact.map((_, i) => i)
  if (sum > target) {
    for (const i of idx.toSorted((a, b) => cmpBig(diffs[b] ?? 0n, diffs[a] ?? 0n))) {
      if (sum === target || (diffs[i] ?? 0n) <= 0n) break
      out[i] = (out[i] ?? 0n) - 1n
      sum -= 1n
    }
  } else if (sum < target) {
    for (const i of idx.toSorted((a, b) => cmpBig(diffs[a] ?? 0n, diffs[b] ?? 0n))) {
      if (sum === target || (diffs[i] ?? 0n) >= 0n) break
      out[i] = (out[i] ?? 0n) + 1n
      sum += 1n
    }
  }
  return out.map(Number)
}

/** 一个「网易账号 × 手机版」一段日子的预估（estimate.Compute）。 */
export function compute(items: readonly ModelItem[], ecoPpm: number, withhold: boolean): ModelResult {
  const sorted = normalized(items)
  const s = sorted.reduce((a, it) => a + it.diamonds, 0)
  const rebate = pick(REBATE_STEPS, s, 0)
  const capped = s >= CAP_DIAMONDS
  const keep = BigInt(PPM - ecoPpm)
  let w = 0n // 分母 PPM²
  const exact: bigint[] = [] // 分母 PPM³
  const rebates: bigint[] = [] // 分母 PPM³
  const counts = [0, 0, 0, 0, 0, 0]
  const results: ModelItemResult[] = []
  let moduleIncentive = 0
  for (const it of sorted) {
    const share = pick(SHARE_STEPS, it.diamonds, SHARE_TOP)
    const part = BigInt(it.diamonds) * factor(share, rebate)
    w += part
    exact.push(part * keep)
    rebates.push(BigInt(it.diamonds) * BigInt(PPM - share) * BigInt(rebate) * keep)
    let tier = pick(TIER_STEPS, it.diamonds, 0)
    while (tier > 0 && (counts[tier] ?? 0) >= MAX_PER_TIER) tier--
    let incentive = 0
    if (capped) tier = 0
    else incentive = TIER_FEN[tier] ?? 0
    counts[tier] = (counts[tier] ?? 0) + 1
    moduleIncentive += incentive
    results.push({ id: it.id, diamonds: it.diamonds, share_rate_ppm: share, income_fen: 0, rebate_fen: 0, tier, incentive_fen: incentive })
  }
  const flowIncentive = capped ? 0 : pick(FLOW_INCENTIVE_STEPS, s, 0)
  const ppm2 = BIG_PPM * BIG_PPM
  const shareFen = Number(roundDiv(w * keep, ppm2 * BIG_PPM))
  apportion(exact, ppm2 * BIG_PPM, shareFen).forEach((fen, i) => {
    const r = results[i]
    if (r) r.income_fen = fen
  })
  const rebateFen = Number(roundDiv(rebates.reduce((a, b) => a + b, 0n), ppm2 * BIG_PPM))
  apportion(rebates, ppm2 * BIG_PPM, rebateFen).forEach((fen, i) => {
    const r = results[i]
    if (r) r.rebate_fen = fen
  })
  return {
    s_diamonds: s,
    rebate_rate_ppm: rebate,
    items: results,
    w_fen: Number(roundDiv(w, ppm2)),
    share_fen: shareFen,
    rebate_fen: rebateFen,
    tier_counts: counts,
    module_incentive_fen: moduleIncentive,
    flow_incentive_fen: flowIncentive,
    capped,
    without_incentives: amounts(shareFen, withhold),
    with_incentives: amounts(shareFen + moduleIncentive + flowIncentive, withhold),
  }
}

/** 零生态费时的分成 W（分母 PPM²）：Σ D_i × (s_i + (1 − s_i) × r)，r 按 Σ D_i 定。 */
function wOf(items: readonly ModelItem[]): bigint {
  const sorted = normalized(items)
  const s = sorted.reduce((a, it) => a + it.diamonds, 0)
  const r = pick(REBATE_STEPS, s, 0)
  return sorted.reduce((a, it) => a + BigInt(it.diamonds) * factor(pick(SHARE_STEPS, it.diamonds, SHARE_TOP), r), 0n)
}

/** 零生态费时的分成（分，四舍五入）。示例的结算单按它编出税前收益。 */
export function wFen(items: readonly ModelItem[]): number {
  return Number(roundDiv(wOf(items), BIG_PPM * BIG_PPM))
}

/** reverse 自己给出的原因（no_statement、ambiguous 由调用方判断，不经过它）。 */
export type ReverseReason = '' | 'bad_status' | 'flow_incomplete' | 'no_flow' | 'out_of_range'

export type Reversal = {
  a_fen: number
  w_fen: number
  valid: boolean
  reason: ReverseReason | 'no_statement' | 'ambiguous'
  eco_rate_ppm: number
}

/**
 * 反推一个月的生态费率（estimate.Reverse）：A = income − play_plan − incentive；e = 1 − A ÷ W。状态不能用、流水不齐时照样给出 A、W；
 * 算出来要在 15%～50% 之间才有效。
 */
export function reverse(
  items: readonly ModelItem[],
  complete: boolean,
  st: { income_fen: number; play_plan_fen: number; incentive_fen: number; status: string },
): Reversal & { reason: ReverseReason } {
  const w = wOf(items)
  const ppm2 = BIG_PPM * BIG_PPM
  const a = st.income_fen - st.play_plan_fen - st.incentive_fen
  const rv: Reversal & { reason: ReverseReason } = { a_fen: a, w_fen: Number(roundDiv(w, ppm2)), valid: false, reason: '', eco_rate_ppm: 0 }
  if (Object.hasOwn(UNUSABLE_STATUSES, st.status)) return { ...rv, reason: 'bad_status' }
  if (!complete) return { ...rv, reason: 'flow_incomplete' }
  if (w <= 0n) return { ...rv, reason: 'no_flow' }
  // e = (W − A) ÷ W，W 的分母是 PPM²
  const eNum = w - BigInt(a) * ppm2
  const ppm = Number(roundDiv(eNum * BIG_PPM, w))
  if (eNum <= 0n || eNum >= w || ppm < MIN_DERIVED_PPM || ppm > MAX_DERIVED_PPM) return { ...rv, reason: 'out_of_range' }
  return { ...rv, valid: true, eco_rate_ppm: ppm }
}

export type Projection = { elapsed_days: number; total_days: number; projected_diamonds: number | null; crosses_cap: boolean }

/**
 * 外推本期总流水（estimate.Project）：s 是模型用的 S，good 是其中流水齐的那 elapsed 天的钻石（分子分母同一批日子），total 是本期
 * 总天数；这一期已经结束（ended）时不外推。
 */
export function project(s: number, good: number, elapsed: number, total: number, ended: boolean): Projection {
  const p: Projection = { elapsed_days: elapsed, total_days: total, projected_diamonds: null, crosses_cap: false }
  if (ended || elapsed < MIN_PROJECT_DAYS || total <= 0) return p
  const projected = Number((BigInt(Math.max(good, 0)) * BigInt(total)) / BigInt(elapsed))
  return { ...p, projected_diamonds: projected, crosses_cap: s < CAP_DIAMONDS && projected >= CAP_DIAMONDS }
}

export type Candidate = { month: string; reversal: Reversal }

export type Rate = { ppm: number; source: 'derived' | 'default' | 'manual'; derived: string | null }

/** 本期用的费率（estimate.PickRate）：手动的；否则最近 3 个月里第一个反推有效的；都没有时 30%。 */
export function pickRate(manualPpm: number | null, candidates: readonly Candidate[]): Rate {
  if (manualPpm !== null) return { ppm: manualPpm, source: 'manual', derived: null }
  const found = candidates.slice(0, MAX_LOOKBACK).find((c) => c.reversal.valid)
  if (found) return { ppm: found.reversal.eco_rate_ppm, source: 'derived', derived: found.month }
  return { ppm: DEFAULT_ECO_PPM, source: 'default', derived: null }
}
