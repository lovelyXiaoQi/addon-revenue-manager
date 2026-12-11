/*
 * internal/ledger/distribute.go 的 Distribute 的照搬，只用来生成示例数据（真实计算在服务端）。全程整数（BigInt），没有浮点。
 *
 *   可分配额 = 到账 × 参与分成的钻石 ÷ 全部钻石（四舍五入到分，其余留在公账）
 *   每笔精确值 = 可分配额 × 该项钻石 ÷ 参与分成的钻石 × 成员比例
 *
 * 每笔先四舍五入到分（恰好一半时进位），再把合计与可分配额的差一分一分补回去，各笔之和恒等于可分配额。补差的规则：
 *   - 多发了，只从向上舍入的条目里扣，「舍入值 − 精确值」大的先扣；
 *   - 少发了，只给向下舍入的条目补，「精确值 − 舍入值」大的先补；
 *   - 并列时保持原顺序（items 的顺序，同一项里按 ratios 的顺序）。
 * 这样的候选条目总是够用，每一笔最多调 1 分：结果没有负数，每一笔与精确值相差不到 1 分。
 *
 * 比例不合规的输入（正常不会出现）：比例 ≤ 0 的条目忽略；一项没有比例 > 0 的条目时按没设比例处理（不参与分成，
 * 那部分留在公账）；一项的比例合计不是 10000 时，公式里的「成员比例」取「比例 ÷ 这一项的比例合计」，
 * 多出或缺少的部分只在这一项的成员之间按比例摊开。
 *
 * shares 列出参与分成的每一笔（钻石 > 0、比例 > 0），与金额无关：到账为 0（或不是正数）时也一笔不少，金额都是 0。
 * 服务端据此在计算时把比例连同应得一起定格，以后改到账（包括从 0 改起）才能在定格的数据上重新分配。
 * 没有参与分成的（没有一项设了比例、钻石都是 0）时 shares 为空，整笔留在公账。
 */

export type DistributeItem = {
  /** 调用方自己的标识，原样带回到每笔应得上。 */
  key: string
  diamonds: number
  ratios: readonly { member_id: number; bps: number }[]
}

export type DistributeShare = { key: string; member_id: number; bps: number; fen: number }

export type Distribution = {
  registered_diamonds: number
  distributable_fen: number
  company_fen: number
  shares: DistributeShare[]
}

/** num ÷ den 四舍五入（num ≥ 0，den > 0）。 */
const roundHalfUp = (num: bigint, den: bigint) => (2n * num + den) / (2n * den)

/** 有理数 num / den（den > 0）。 */
type Fraction = { num: bigint; den: bigint }

/** a 与 b 比大小：负数 a < b，0 相等，正数 a > b。 */
const compare = (a: Fraction, b: Fraction) => {
  const d = a.num * b.den - b.num * a.den
  return d < 0n ? -1 : d > 0n ? 1 : 0
}

export function distribute(bankFen: number, totalDiamonds: number, items: readonly DistributeItem[]): Distribution {
  const participating: { item: DistributeItem; ratios: DistributeItem['ratios']; bpsSum: bigint }[] = []
  let registered = 0
  for (const item of items) {
    if (item.diamonds <= 0) continue
    const ratios = item.ratios.filter((r) => r.bps > 0)
    if (ratios.length === 0) continue
    participating.push({ item, ratios, bpsSum: ratios.reduce((a, r) => a + BigInt(r.bps), 0n) })
    registered += item.diamonds
  }
  const out: Distribution = { registered_diamonds: registered, distributable_fen: 0, company_fen: bankFen, shares: [] }
  if (registered === 0) return out // 没有参与分成的：整笔留在公账
  if (bankFen <= 0) {
    // 没有钱可分：参与分成的每一笔照样列出，金额 0。顺序同下面
    out.shares = participating.flatMap(({ item, ratios }) =>
      ratios.map((r) => ({ key: item.key, member_id: r.member_id, bps: r.bps, fen: 0 })),
    )
    return out
  }
  const total = Math.max(totalDiamonds, registered)

  const distributable = roundHalfUp(BigInt(bankFen) * BigInt(registered), BigInt(total))
  out.distributable_fen = Number(distributable)
  out.company_fen = bankFen - out.distributable_fen

  // gap = 舍入值 − 精确值：正 = 向上舍入，负 = 向下舍入
  const entries = participating.flatMap(({ item, ratios, bpsSum }) =>
    ratios.map((r) => {
      const num = distributable * BigInt(item.diamonds) * BigInt(r.bps)
      const den = BigInt(registered) * bpsSum
      const fen = roundHalfUp(num, den)
      return { share: { key: item.key, member_id: r.member_id, bps: r.bps, fen: Number(fen) }, gap: { num: fen * den - num, den } }
    }),
  )

  let diff = out.distributable_fen - entries.reduce((a, e) => a + e.share.fen, 0)
  if (diff !== 0) {
    const over = diff < 0
    // toSorted 是稳定排序：并列的保持原顺序
    const candidates = entries
      .filter((e) => (over ? e.gap.num > 0n : e.gap.num < 0n))
      .toSorted((a, b) => (over ? compare(b.gap, a.gap) : compare(a.gap, b.gap)))
    const step = over ? -1 : 1
    // 候选条目总是够用（见文件开头），每一笔最多调一次
    for (const e of candidates) {
      if (diff === 0) break
      e.share.fen += step
      diff -= step
    }
  }
  out.shares = entries.map((e) => e.share)
  return out
}
