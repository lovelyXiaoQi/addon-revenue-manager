/*
 * 示例数据的数字要互相对得上（版式稿的数字、结算口径），后面几批页面都靠它们。
 * 改了 src/fixtures 之后跑 npm test。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { dayRange, periodRange } from '../lib/bjtime.ts'
import { apportion, splitDaily, spread } from './apportion.ts'
import { COMPONENTS, shareSetOn } from './components.ts'
import { distribute } from './distribute.ts'
import { FIRST_FLOW_DAY, FLOW_ROWS, MOCKUP_A_DAILY, MOCKUP_C_DAILY, dailyFlow, sumFlow } from './flow.ts'
import { TODAY } from './now.ts'
import { buildTodos } from './overview.ts'
import { BALANCES, PAYMENTS } from './payments.ts'
import { PERIOD_DETAILS, PERIODS } from './periods.ts'

const sum = (values: readonly number[]) => values.reduce((a, b) => a + b, 0)
const ids = (...list: number[]) => new Set(list)
const ALL = ids(...COMPONENTS.map((c) => c.id))
const SHARED = ids(1, 2, 3, 4, 5)
const nov = periodRange({ year: 2026, month: 11 })

describe('分配工具', () => {
  test('apportion 合计不差、按余数补齐', () => {
    assert.deepEqual(apportion(10, [1, 1, 1]), [4, 3, 3])
    assert.deepEqual(apportion(7, [0, 0]), [4, 3])
    assert.equal(sum(apportion(4_268_000, [3, 7, 11, 13])), 4_268_000)
  })
  test('spread 每天非负且合计不差', () => {
    const out = spread(1000, [5, 0, 3, 2])
    assert.equal(sum(out), 1000)
    assert.ok(out.every((v) => v >= 0))
  })
  test('splitDaily 两个方向都对得上', () => {
    const parts = splitDaily([10, 20, 30], [15, 45])
    assert.deepEqual(parts.map(sum), [15, 45])
    assert.deepEqual([0, 1, 2].map((d) => sum(parts.map((p) => p[d] ?? 0))), [10, 20, 30])
    assert.throws(() => splitDaily([1, 2], [4]))
  })
})

describe('流水', () => {
  test('版式稿的每日数字', () => {
    assert.equal(sum(MOCKUP_A_DAILY), 4_268_000)
    assert.equal(sum(MOCKUP_C_DAILY), 2_345_200)
    const days = dayRange(nov.start, nov.end)
    assert.equal(days.length, 30)
    const sharedDaily = dailyFlow({ componentIds: SHARED, from: nov.start, to: nov.end })
    assert.deepEqual(sharedDaily.map((d) => d.net_diamonds), [...MOCKUP_A_DAILY])
    const gears = dailyFlow({ componentIds: ids(1), from: nov.start, to: nov.end })
    assert.deepEqual(gears.map((d) => d.net_diamonds), [...MOCKUP_C_DAILY])
  })

  test('2026-11 各组件合计（稿 A 的表、稿 B 的组件明细）', () => {
    const net = (id: number, platform?: 'pe' | 'pc') =>
      sumFlow({ componentIds: ids(id), platform, from: nov.start, to: nov.end }).net_diamonds
    assert.equal(net(1, 'pe'), 1_932_400)
    assert.equal(net(1, 'pc'), 412_800)
    assert.equal(net(1), 2_345_200)
    assert.equal(net(2), 986_300)
    assert.equal(net(3), 524_900)
    assert.equal(net(4), 301_200)
    assert.equal(net(5), 110_400)
    const shared = sumFlow({ componentIds: SHARED, from: nov.start, to: nov.end })
    assert.equal(shared.net_diamonds, 4_268_000)
    assert.equal(shared.order_count, 12_946)
    const all = sumFlow({ componentIds: ALL, from: nov.start, to: nov.end })
    assert.equal(all.net_diamonds, 4_463_800)
    assert.equal(all.order_count, 13_554)
    assert.equal(all.refund_count, 149)
    assert.equal(all.gross_diamonds - all.refund_diamonds, all.net_diamonds)
  })

  test('2026-10 让 2026-11「较上期 +8.2%」', () => {
    const oct = periodRange({ year: 2026, month: 10 })
    assert.equal(sumFlow({ componentIds: ALL, from: oct.start, to: oct.end }).net_diamonds, 4_125_600)
  })

  test('每一行都是非负整数，日期在范围内', () => {
    for (const row of FLOW_ROWS) {
      assert.ok(row.day >= FIRST_FLOW_DAY && row.day <= TODAY, row.day)
      for (const v of [row.order_count, row.refund_count, row.gross_diamonds, row.refund_diamonds, row.net_diamonds]) {
        assert.ok(Number.isSafeInteger(v) && v >= 0, `${row.component_id}/${row.platform}/${row.day}: ${v}`)
      }
      assert.ok(row.refund_count <= row.order_count)
    }
  })
})

describe('组件', () => {
  test('作品 ID 是 19 位数字字符串，且互不相同', () => {
    for (const c of COMPONENTS) assert.match(c.item_id, /^\d{19}$/)
    assert.equal(new Set(COMPONENTS.map((c) => c.item_id)).size, COMPONENTS.length)
  })
  test('每组分成比例合计 100%', () => {
    for (const c of COMPONENTS) {
      const set = shareSetOn(c.id, TODAY)
      if (set) assert.equal(sum(set.entries.map((e) => e.ratio_bps)), 10_000, c.name)
    }
  })
})

describe('结算', () => {
  test('distribute 与 Go 的口径一致', () => {
    const d = distribute(136_224, 412_800, [
      {
        key: 'x',
        diamonds: 412_800,
        ratios: [
          { member_id: 1, bps: 4000 },
          { member_id: 2, bps: 4000 },
          { member_id: 3, bps: 2000 },
        ],
      },
    ])
    // 54,489.6 / 54,489.6 / 27,244.8 四舍五入后多 1 分，扣给误差最大的第一笔
    assert.deepEqual(d.shares.map((s) => s.fen), [54_489, 54_490, 27_245])
    assert.equal(d.distributable_fen, 136_224)
    assert.equal(d.company_fen, 0)
  })

  test('2026-11 结算期（稿 B）', () => {
    const detail = PERIOD_DETAILS.find((d) => d.period.year === 2026 && d.period.month === 11)
    assert.ok(detail)
    assert.equal(detail.status, 'partial')
    const rows = detail.accounts.map((r) => [
      r.account_label,
      r.platform,
      r.total_diamonds,
      r.registered_diamonds,
      r.bank_amount_fen,
      r.distributable_fen,
      r.company_fen,
    ])
    assert.deepEqual(rows, [
      ['账号 1', 'pe', 2_010_400, 1_932_400, 663_432, 637_692, 25_740],
      ['账号 1', 'pc', 412_800, 412_800, 136_224, 136_224, 0],
      ['账号 2', 'pe', 1_601_700, 1_511_200, 528_561, 498_696, 29_865],
      // 像素旗帜：一钻都没有、最后 3 天没拉全（待核对）
      ['账号 2', 'pc', 0, 0, null, null, null],
      ['账号 3', 'pe', 438_900, 411_600, null, null, null],
    ])
    assert.equal(detail.bank_total_fen, 1_328_217)
    assert.equal(detail.company_fen, 55_605)
    assert.deepEqual(
      detail.member_shares.map((s) => [s.member_name, s.earned_fen]),
      [
        ['成员甲', 309_566],
        ['成员乙', 504_854],
        ['成员丙', 328_000],
        ['成员丁', 130_192],
      ],
    )
    // 各成员应得 + 公账 = 已录入的到账
    assert.equal(sum(detail.member_shares.map((s) => s.earned_fen)) + detail.company_fen, detail.bank_total_fen)
    const earned = (id: number, platform: string) =>
      detail.records.find((r) => r.component_id === id && r.platform === platform)?.earned_fen
    assert.equal(earned(1, 'pe'), 637_692)
    assert.equal(earned(1, 'pc'), 136_224)
    assert.equal(earned(2, 'pe'), 325_479)
    assert.equal(earned(3, 'pe'), 173_217)
    assert.equal(earned(4, 'pe'), null)
  })

  test('其余结算期', () => {
    assert.deepEqual(
      PERIODS.map((p) => [p.start_day, p.end_day]),
      [
        ['2026-08-23', '2026-09-21'],
        ['2026-09-22', '2026-10-22'],
        ['2026-10-23', '2026-11-21'],
        ['2026-11-22', '2026-12-22'],
      ],
    )
    assert.deepEqual(
      PERIOD_DETAILS.map((d) => d.status),
      ['settled', 'settled', 'partial', 'pending'],
    )
    for (const d of PERIOD_DETAILS) {
      const earned = d.member_shares.flatMap((s) => s.items)
      assert.equal(sum(earned.map((i) => i.earned_fen)) + d.company_fen, d.bank_total_fen)
    }
  })

  test('结余与稿 A 一致', () => {
    assert.deepEqual(
      BALANCES.map((b) => [b.name, b.balance_fen, b.next_deadline, b.overdue_soon]),
      [
        ['成员甲', 392_000, '2026-12-12', false],
        ['成员乙', 286_450, '2026-12-09', true],
        ['成员丙', 172_800, '2026-12-20', false],
        ['成员丁', 80_000, '', false],
        // 成员己只有一笔预支（没有应得）：结余为负
        ['成员己', -50_000, '2026-12-25', false],
      ],
    )
    assert.equal(sum(BALANCES.map((b) => b.balance_fen)), 931_250 - 50_000)
    for (const p of PAYMENTS) assert.ok(p.amount_fen > 0, `打款金额应为正：${p.amount_fen}`)
  })
})

test('待处理事项', () => {
  assert.deepEqual(
    buildTodos().map((t) => t.kind),
    [
      'account_expired',
      'bank_missing',
      // 2026-09、2026-10、2026-11 手动录的到账和网易结算单的数不一样；2026-10、2026-11 都在算后改过扣除项；2026-10 田园厨房的比例算后改过
      'bank_mismatch',
      'bank_mismatch',
      'bank_mismatch',
      'deductions_changed',
      'deductions_changed',
      'shares_changed',
      'sync_failed',
      'payout_due',
      'shares_missing',
      'program_fault',
    ],
  )
})
