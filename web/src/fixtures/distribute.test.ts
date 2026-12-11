/*
 * 示例数据里的分成算法要与 internal/ledger/distribute.go 一字不差：这里移植了 internal/ledger/ledger_test.go 里
 * Distribute 的全部例子（手算的例子、补差方向、不出负数、比例不合规时的兜底），外加同样规则的随机检查。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { distribute, type DistributeItem, type DistributeShare } from './distribute.ts'

const sum = (values: readonly number[]) => values.reduce((a, b) => a + b, 0)
const fens = (shares: readonly DistributeShare[]) => shares.map((s) => s.fen)

/** 给每个钻石数建一项，各归一人（成员 ID 与项的序号相同），比例 100%（同 Go 测试里的 oneEach）。 */
const oneEach = (...diamonds: number[]): DistributeItem[] =>
  diamonds.map((d, i) => ({ key: String(i + 1), diamonds: d, ratios: [{ member_id: i + 1, bps: 10_000 }] }))

const ratios = (...pairs: [member: number, bps: number][]) => pairs.map(([member_id, bps]) => ({ member_id, bps }))

/** 按 key 或成员汇总。 */
function totalsBy(shares: readonly DistributeShare[], pick: (s: DistributeShare) => string | number) {
  const out = new Map<string | number, number>()
  for (const s of shares) out.set(pick(s), (out.get(pick(s)) ?? 0) + s.fen)
  return out
}

describe('distribute：与 Go 的例子一致', () => {
  test('手算的例子（账号 2 · PE）', () => {
    // 全部作品 1,601,700 钻石，其中参与分成 1,511,200，到账 5285.61 元
    const d = distribute(528_561, 1_601_700, [
      { key: '1', diamonds: 986_300, ratios: ratios([2, 6000], [4, 4000]) },
      { key: '2', diamonds: 524_900, ratios: ratios([3, 10_000]) },
    ])
    assert.equal(d.registered_diamonds, 1_511_200)
    assert.equal(d.distributable_fen, 498_696)
    assert.equal(d.company_fen, 29_865)
    assert.equal(sum(fens(d.shares)), d.distributable_fen)
    const byKey = totalsBy(d.shares, (s) => s.key)
    assert.equal(byKey.get('1'), 325_479)
    assert.equal(byKey.get('2'), 173_217)
    // 第 1 项的 3254.79 元按 60/40 分：1952.874 → 1952.87，1301.916 → 1301.92
    const byMember = totalsBy(d.shares, (s) => s.member_id)
    assert.deepEqual([byMember.get(2), byMember.get(4), byMember.get(3)], [195_287, 130_192, 173_217])
  })

  test('全部都参与分成时整笔分完', () => {
    const d = distribute(136_224, 412_800, [{ key: '1', diamonds: 412_800, ratios: ratios([1, 4000], [2, 4000], [3, 2000]) }])
    assert.equal(d.distributable_fen, 136_224)
    assert.equal(d.company_fen, 0)
    assert.equal(sum(fens(d.shares)), 136_224)
  })

  test('补差之后合计不差、每人偏差不超过 1 分', () => {
    // 100 分三人平分：每人 33.33… → 33，差的 1 分要补给其中一人
    const d = distribute(100, 300, [{ key: '1', diamonds: 300, ratios: ratios([1, 3333], [2, 3333], [3, 3334]) }])
    assert.equal(sum(fens(d.shares)), 100)
    for (const s of d.shares) assert.ok(s.fen >= 33 && s.fen <= 34, `成员 ${s.member_id} 分到 ${s.fen}`)
  })

  test('都是向下舍入、少得一样多时，按原顺序补给第一笔', () => {
    // 可分配 10 分，三项各 1 钻、各归一人：每人 3.33… → 3，合计 9，差 1 分
    const d = distribute(10, 3, oneEach(1, 1, 1))
    assert.deepEqual(fens(d.shares), [4, 3, 3])
  })

  test('没设比例的、没有流水的不参与', () => {
    const d = distribute(1000, 1000, [
      { key: '1', diamonds: 600, ratios: ratios([1, 10_000]) },
      { key: '2', diamonds: 400, ratios: [] },
      { key: '3', diamonds: 0, ratios: ratios([2, 10_000]) },
    ])
    assert.equal(d.registered_diamonds, 600)
    assert.equal(d.distributable_fen, 600)
    assert.equal(d.company_fen, 400)
    assert.deepEqual(d.shares, [{ key: '1', member_id: 1, bps: 10_000, fen: 600 }])
  })

  test('没有可分的：到账为 0 时参与分成的每一笔照样列出、金额 0；没有参与分成的整笔留在公账', () => {
    // 到账为 0：计算时据此把比例定格下来，以后改成别的金额才能在定格的数据上重新分配（同 Go 的 TestDistributeNothingToShare）
    const zero = distribute(0, 100, [{ key: '1', diamonds: 100, ratios: ratios([1, 10_000]) }])
    assert.equal(zero.distributable_fen, 0)
    assert.equal(zero.company_fen, 0)
    assert.deepEqual(zero.shares, [{ key: '1', member_id: 1, bps: 10_000, fen: 0 }])
    // 多项、多人、比例 ≤ 0 的忽略，顺序同有钱可分时
    const many = distribute(0, 500, [
      { key: '1', diamonds: 100, ratios: ratios([1, 6000], [2, 4000]) },
      { key: '2', diamonds: 0, ratios: ratios([3, 10_000]) },
      { key: '3', diamonds: 200, ratios: ratios([4, 10_000], [5, 0]) },
      { key: '4', diamonds: 50, ratios: [] },
    ])
    assert.equal(many.registered_diamonds, 300)
    assert.deepEqual(
      many.shares.map((s) => [s.key, s.member_id, s.fen]),
      [
        ['1', 1, 0],
        ['1', 2, 0],
        ['3', 4, 0],
      ],
    )
    // 没有参与分成的：一笔应得都没有
    const none = distribute(500, 100, [])
    assert.deepEqual([none.distributable_fen, none.company_fen, none.shares.length], [0, 500, 0])
  })

  test('全部钻石比参与分成的还少（数据缺失）：按全部参与处理', () => {
    const d = distribute(999, 10, [{ key: '1', diamonds: 1000, ratios: ratios([1, 10_000]) }])
    assert.equal(d.distributable_fen, 999)
    assert.equal(d.company_fen, 0)
  })

  test('不会出现负数（旧补差规则的反例）', () => {
    // 可分配 3 分，精确值 0.6、0.6、0.6、0.6、0.49、0.11，舍入成 1、1、1、1、0、0，多出 1 分。
    // 旧规则按误差绝对值挑中 0.49 那一笔，扣成 −1 分；现在只从向上舍入的 0.6 里扣，并列取第一笔。
    const d = distribute(3, 300, oneEach(60, 60, 60, 60, 49, 11))
    assert.equal(d.distributable_fen, 3)
    assert.equal(d.company_fen, 0)
    assert.deepEqual(fens(d.shares), [0, 1, 1, 1, 0, 0])
  })

  test('多发了只从向上舍入的条目里扣，多得最多的先扣', () => {
    // 可分配 10 分，七项各归一人，精确值 = 钻石 ÷ 100：
    //   1.45  1.50  0.60  0.70  0.65  0.55  4.55
    //   → 1    2     1     1     1     1     5     合计 12，多出 2 分。
    // 先扣 1.50（多 0.50），然后 0.55 与 4.55 并列（多 0.45）取前面的 0.55；向下舍入的 1.45 不动。
    const d = distribute(10, 1000, oneEach(145, 150, 60, 70, 65, 55, 455))
    assert.equal(d.distributable_fen, 10)
    assert.deepEqual(fens(d.shares), [1, 1, 1, 1, 1, 0, 5])
  })

  test('少发了只给向下舍入的条目补，少得最多的先补', () => {
    // 可分配 10 分，一项八个成员，精确值 = 比例 ÷ 1000：
    //   1.50  1.45  0.40  2.30  0.45  0.35  0.25  3.30
    //   → 2    1     0     2     0     0     0     3     合计 8，少了 2 分。
    // 1.45 与 0.45 并列（少 0.45），两笔各补 1 分；0.40 轮不到；向上舍入的 1.50 不动。
    const d = distribute(10, 5, [
      { key: '1', diamonds: 5, ratios: ratios([1, 1500], [2, 1450], [3, 400], [4, 2300], [5, 450], [6, 350], [7, 250], [8, 3300]) },
    ])
    assert.equal(d.distributable_fen, 10)
    assert.deepEqual(fens(d.shares), [2, 2, 0, 2, 1, 0, 0, 3])
  })

  test('比例合计不是 10000：每项那一份只在它自己的成员之间按比例分', () => {
    // 第 1 项合计 9000、第 2 项 12000：每项那一份 300 分仍只在它自己的成员之间分，第 3 项的成员照样拿满 300
    let d = distribute(900, 300, [
      { key: '1', diamonds: 100, ratios: ratios([1, 6000], [2, 3000]) },
      { key: '2', diamonds: 100, ratios: ratios([3, 8000], [4, 4000]) },
      { key: '3', diamonds: 100, ratios: ratios([5, 10_000]) },
    ])
    assert.equal(d.distributable_fen, 900)
    assert.deepEqual(fens(d.shares), [200, 100, 200, 100, 300])

    // 合计远超 10000、到账只有 2 分：精确值 1.993… 和 0.006…，不会出负数（旧规则这里会给第二个人 −2 分）
    d = distribute(2, 1, [{ key: '1', diamonds: 1, ratios: ratios([1, 30_000], [2, 100]) }])
    assert.equal(d.distributable_fen, 2)
    assert.deepEqual(fens(d.shares), [2, 0])

    // 比例 ≤ 0 的条目忽略；第 2 项一条正比例都没有，按没设比例处理，它那部分留在公账
    d = distribute(1000, 200, [
      { key: '1', diamonds: 100, ratios: ratios([1, 10_000], [2, 0], [3, -5000]) },
      { key: '2', diamonds: 100, ratios: ratios([4, 0], [5, -10_000]) },
    ])
    assert.equal(d.registered_diamonds, 100)
    assert.equal(d.distributable_fen, 500)
    assert.equal(d.company_fen, 500)
    assert.deepEqual(d.shares, [{ key: '1', member_id: 1, bps: 10_000, fen: 500 }])
  })
})

/** 确定性的伪随机数（mulberry32），同一个种子每次得到同样的序列。 */
function random(seed: number) {
  let state = seed >>> 0
  const next = () => {
    state = (state + 0x6d2b79f5) >>> 0
    let t = state
    t = Math.imul(t ^ (t >>> 15), t | 1)
    t ^= t + Math.imul(t ^ (t >>> 7), t | 61)
    return ((t ^ (t >>> 14)) >>> 0) / 4_294_967_296
  }
  /** [0, n) 里的整数。 */
  const int = (n: number) => Math.floor(next() * n)
  return { int }
}

/** 四舍五入（num ≥ 0，den > 0），与被测代码独立写一遍。 */
const roundHalfUp = (num: bigint, den: bigint) => (2n * num + den) / (2n * den)

test('distribute 随机检查：没有负数、合计等于可分配额、每笔与精确值相差不到 1 分、结果确定', () => {
  const rng = random(20_261_208)
  // [0, 10^(e+1)) 里的数，e 在 0..maxExp 里随机挑，各个量级都会出现
  const spread = (maxExp: number) => rng.int(10 ** (rng.int(maxExp + 1) + 1))
  let invalid = 0
  const randomRatios = () => {
    let n = 1 + rng.int(5)
    const kind = rng.int(10)
    if (kind === 0) n = 1
    if (kind === 1) n = 20 + rng.int(41) // 很多成员
    const members = Array.from({ length: 100 }, (_, i) => i + 1)
      .map((m) => ({ m, k: rng.int(1_000_000) }))
      .toSorted((a, b) => a.k - b.k)
      .slice(0, n)
      .map((x) => x.m)
    if (rng.int(15) === 0) {
      invalid++
      return members.map((m) => ({ member_id: m, bps: rng.int(20_001) - 2000 }))
    }
    // 把 10000 随机切成 n 份正整数
    const cuts = new Set<number>()
    while (cuts.size < n - 1) cuts.add(1 + rng.int(9999))
    const sorted = [...cuts].toSorted((a, b) => a - b)
    sorted.push(10_000)
    let prev = 0
    return members.map((m, i) => {
      const bps = (sorted[i] ?? 10_000) - prev
      prev = sorted[i] ?? 10_000
      return { member_id: m, bps }
    })
  }

  let over = 0
  let under = 0
  let zeroBank = 0
  for (let iter = 0; iter < 3000; iter++) {
    let n = 1 + rng.int(6)
    if (rng.int(10) === 0) n = 10 + rng.int(21)
    const items: DistributeItem[] = []
    let registered = 0
    for (let i = 0; i < n; i++) {
      const diamonds = rng.int(8) > 0 ? spread(8) : 0 // 其余的钻石为 0
      const rs = rng.int(5) > 0 ? randomRatios() : [] // 其余的没设比例
      items.push({ key: String(i + 1), diamonds, ratios: rs })
      if (diamonds > 0 && rs.some((r) => r.bps > 0)) registered += diamonds
    }
    const kind = rng.int(4)
    const bank = kind === 0 ? rng.int(4) : kind === 1 ? 1 + rng.int(100) : 1 + spread(9)
    const total = rng.int(10) === 0 ? rng.int(registered + 1) : registered + spread(9)

    const d = distribute(bank, total, items)
    assert.deepEqual(distribute(bank, total, structuredClone(items)), d, `第 ${iter} 组：同样的输入两次结果不同`)

    const wantD =
      bank > 0 && registered > 0 ? Number(roundHalfUp(BigInt(bank) * BigInt(registered), BigInt(Math.max(total, registered)))) : 0
    assert.equal(d.registered_diamonds, registered, `第 ${iter} 组`)
    assert.equal(d.distributable_fen, wantD, `第 ${iter} 组`)
    assert.equal(d.distributable_fen + d.company_fen, bank, `第 ${iter} 组`)
    if (registered === 0) {
      assert.equal(d.shares.length, 0, `第 ${iter} 组：没有参与分成的却有应得`)
      continue
    }
    // 到账为 0 时照样往下查：参与分成的每一笔都在，金额都是 0（精确值为 0）
    if (bank === 0) zeroBank++

    let k = 0
    let total2 = 0
    let roundedSum = 0n
    for (const item of items) {
      const positive = item.ratios.filter((r) => r.bps > 0)
      if (item.diamonds <= 0 || positive.length === 0) continue
      const bpsSum = positive.reduce((a, r) => a + BigInt(r.bps), 0n)
      for (const r of positive) {
        const s = d.shares[k++]
        assert.ok(s, `第 ${iter} 组：应得条数不够`)
        assert.deepEqual([s.key, s.member_id, s.bps], [item.key, r.member_id, r.bps], `第 ${iter} 组：第 ${k} 笔对不上`)
        assert.ok(s.fen >= 0, `第 ${iter} 组：出现负数 ${s.fen}`)
        const num = BigInt(wantD) * BigInt(item.diamonds) * BigInt(r.bps)
        const den = BigInt(registered) * bpsSum
        const off = BigInt(s.fen) * den - num
        assert.ok((off < 0n ? -off : off) < den, `第 ${iter} 组：${s.fen} 与精确值相差 1 分以上`)
        total2 += s.fen
        roundedSum += roundHalfUp(num, den)
      }
    }
    assert.equal(k, d.shares.length, `第 ${iter} 组：应得条数多了`)
    assert.equal(total2, wantD, `第 ${iter} 组：各笔合计不等于可分配额`)
    if (roundedSum > BigInt(wantD)) over++
    else if (roundedSum < BigInt(wantD)) under++
  }
  // 确认随机输入真的经常要补差（两个方向都有），也真的出现过不合规的比例和到账为 0 的
  assert.ok(
    over >= 100 && under >= 100 && invalid >= 20 && zeroBank >= 50,
    `覆盖不够：多发 ${over} 组，少发 ${under} 组，不合规比例 ${invalid} 个，到账为 0 ${zeroBank} 组`,
  )
})
