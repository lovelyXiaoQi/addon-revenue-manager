/*
 * 生成示例数据用的整数分配：把一个总数按比例拆成若干整数，合计分毫不差。
 * 只在 src/fixtures 里用；真实数据由服务端给出，不需要这些。
 */

const sum = (values: readonly number[]) => values.reduce((a, b) => a + b, 0)

/**
 * 最大余数法：把 total 按 weights 的比例分成整数，合计正好等于 total；余数相同时靠前的先得。
 * 权重全为 0 时平均分。
 */
export function apportion(total: number, weights: readonly number[]): number[] {
  if (weights.length === 0) return []
  const whole = sum(weights)
  const effective = whole === 0 ? weights.map(() => 1) : weights
  const base = whole === 0 ? weights.length : whole
  const out = effective.map((w) => Math.floor((total * w) / base))
  const remainders = effective.map((w, i) => total * w - (out[i] ?? 0) * base)
  let left = total - sum(out)
  const order = remainders.map((r, i) => ({ r, i })).toSorted((a, b) => b.r - a.r || a.i - b.i)
  for (let k = 0; left > 0; k = (k + 1) % order.length, left--) {
    const target = order[k]
    if (target) out[target.i] = (out[target.i] ?? 0) + 1
  }
  return out
}

/**
 * 按 weights 把 total 分到各天：先算累计份额再取整、相邻相减。累计值单调不减，所以每天都不会是负数。
 */
export function spread(total: number, weights: readonly number[]): number[] {
  const whole = sum(weights)
  if (whole === 0) return apportion(total, weights)
  const out: number[] = []
  let prefix = 0
  let previous = 0
  for (const w of weights) {
    prefix += w
    // 四舍五入到整数：floor((2·total·prefix + whole) / (2·whole))
    const cumulative = Math.floor((2 * total * prefix + whole) / (2 * whole))
    out.push(cumulative - previous)
    previous = cumulative
  }
  return out
}

/**
 * 把每日合计 daily 拆成 totals.length 份，两个方向都对得上：
 * 每天各份之和 = daily[d]，每份各天之和 = totals[i]（要求 Σdaily = Σtotals）。
 * 做法是在每天结束时把累计值按 totals 的比例分配（最大余数法），再与前一天相减。
 */
export function splitDaily(daily: readonly number[], totals: readonly number[]): number[][] {
  const grand = sum(daily)
  if (grand !== sum(totals)) throw new Error(`splitDaily：每日合计 ${grand} 与各份合计 ${sum(totals)} 不等`)
  const out = totals.map(() => [] as number[])
  let prefix = 0
  let previous = totals.map(() => 0)
  for (const value of daily) {
    prefix += value
    const current = grand === 0 ? totals.map(() => 0) : apportion(prefix, totals)
    current.forEach((c, i) => {
      const delta = c - (previous[i] ?? 0)
      if (delta < 0) throw new Error('splitDaily：拆分出了负数，换一组示例数字')
      out[i]?.push(delta)
    })
    previous = current
  }
  return out
}
