import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { AccountEstimate, EstimateHistoryItem, EstimateModel, EstimateReversal, NeteaseStatement, StatementCompareWindow } from '@/types/estimate'

import {
  accountPairs,
  actualRateOf,
  actualSummary,
  baselineDelta,
  composition,
  deductionSource,
  ecoAverage,
  ecoFeeFen,
  ecoHistory,
  incomeHref,
  itemReturnFen,
  itemShareAt,
  lastSelectable,
  moduleRows,
  ownTitle,
  profitMonths,
  shiftLabel,
  showsDeduction,
  statementOf,
  yuanText,
} from './profit-model.ts'

const amounts = (pretax: number) => ({ pretax_fen: pretax, tax_fen: 0, after_tax_fen: pretax })

const item = (id: number, name: string, diamonds: number, share: number, income: number, tier: number, incentive: number, registered = true) => ({
  component_id: id,
  name,
  item_id: name,
  diamonds,
  share_rate_ppm: share,
  income_fen: income,
  tier,
  incentive_fen: incentive,
  return_fen: 0,
  base_fen: income,
  subtotal_fen: income + incentive,
  registered,
})

/** 参考实现 ProfitUtils 的算例（编的数）：S = 155 万钻（返还 0），甲 120 万（52.5%）、乙 30 万、丙 5 万（50%），费率 30%。 */
function model(patch: Partial<EstimateModel> = {}): EstimateModel {
  return {
    s_diamonds: 1_550_000,
    eco_rate_ppm: 300_000,
    eco_rate_source: 'default',
    eco_rate_derived: null,
    lookback: [],
    rebate_rate_ppm: 0,
    w_fen: 805_000,
    share_fen: 563_500,
    module_incentive_fen: 110_000,
    flow_incentive_fen: 20_000,
    incentives_fen: 130_000,
    capped: false,
    projection: { elapsed_days: 10, total_days: 31, projected_diamonds: null, crosses_cap: false, cap_diamonds: 50_000_000 },
    main: 'with_incentives',
    ...amounts(693_500),
    with_incentives: amounts(693_500),
    without_incentives: amounts(563_500),
    distributable_fen: 0,
    company_fen: 0,
    items: [item(1, '甲', 1_200_000, 525_000, 441_000, 3, 100_000), item(2, '乙', 300_000, 500_000, 105_000, 1, 10_000), item(3, '丙', 50_000, 500_000, 17_500, 0, 0)],
    deduction: { tax_fen: 0, cost_fen: 0, net_fen: 693_500, component_cost_fen: 0, capped: false },
    deduction_fen: 0,
    net_fen: 693_500,
    return_fen: 0,
    base_share_fen: 563_500,
    pretax_at_baseline_fen: 693_500,
    tier_counts: [1, 1, 0, 1, 0, 0],
    flow_yuan: '15500.00',
    unregistered_items: 0,
    ...patch,
  }
}

const win = (over: Partial<StatementCompareWindow> = {}): StatementCompareWindow => ({
  from: '2026-09-22',
  to: '2026-10-22',
  net_diamonds: 1_550_000,
  gross_diamonds: 1_560_000,
  net_diff_bps: 0,
  gross_diff_bps: 0,
  ended: true,
  flow_complete: true,
  valid: true,
  reason: '',
  a_fen: 0,
  w_fen: 0,
  eco_rate_ppm: 340_000,
  ...over,
})

function statement(over: Partial<NeteaseStatement> = {}): NeteaseStatement {
  return {
    id: 1,
    account_id: 1,
    account_label: '账号 1',
    platform: 'pe',
    netease_id: 'x',
    month: '2026-10',
    income_fen: 630_000,
    tax_fen: 100_000,
    play_plan_fen: 0,
    incentive_fen: 130_000,
    available_fen: 0,
    tech_service_fee_fen: 0,
    total_usage_fen: 0,
    total_diamond: 1_550_000,
    adjust_diamond: 0,
    status: 'pay_success',
    type: 'individual_withhold',
    op_time: '',
    first_seen_at: 0,
    last_seen_at: 0,
    listed: true,
    compare: { period: win(), natural: win({ valid: false, reason: 'flow_incomplete', eco_rate_ppm: null }) },
    ...over,
  }
}

describe('首页几张卡出现的日子（同参考实现的 profitMonthWindow）', () => {
  test('1–15 日有上月；下一期开始那天起有下月', () => {
    assert.deepEqual(
      profitMonths('2026-12-07').map((m) => [m.key, m.label, m.title]),
      [
        ['current', '2026-12', '本月收益速算'],
        ['last', '2026-11', '上月收益速算'],
      ],
    )
    assert.deepEqual(
      profitMonths('2026-12-16').map((m) => m.label),
      ['2026-12'],
    )
    // 2027-01 那一期 12-23 开始
    assert.deepEqual(
      profitMonths('2026-12-23').map((m) => [m.key, m.label]),
      [
        ['current', '2026-12'],
        ['next', '2027-01'],
      ],
    )
    assert.deepEqual(
      profitMonths('2027-01-05').map((m) => m.label),
      ['2027-01', '2026-12'],
    )
    assert.equal(ownTitle({ key: 'last', label: '2026-11', title: '上月收益速算' }), '上月应得')
    assert.equal(lastSelectable('2026-12-07'), '2026-12')
    assert.equal(lastSelectable('2026-12-23'), '2027-01')
    assert.equal(shiftLabel('2027-01', -1), '2026-12')
    assert.equal(shiftLabel('2026-12', 1), '2027-01')
    assert.equal(incomeHref('2026-12', 3), '/periods/income?period=2026-12&account=3')
  })
})

describe('按作品（同参考实现的 toModuleIncomeDetails）', () => {
  test('逐件用后端的返还、小计；收益构成用后端的基础分成、返还', () => {
    const m = model()
    assert.deepEqual(
      moduleRows(m).rows.map((r) => [r.name, r.flow_share_bps, r.share_fen, r.return_fen, r.incentive_fen, r.subtotal_fen]),
      [
        ['甲', 7742, 441_000, 0, 100_000, 541_000],
        ['乙', 1935, 105_000, 0, 10_000, 115_000],
        ['丙', 323, 17_500, 0, 0, 17_500],
      ],
    )
    assert.equal(moduleRows(m).unregistered, null)
    assert.deepEqual(
      composition(model({ base_share_fen: 500_000, return_fen: 63_500 })).map((s) => [s.key, s.fen]),
      [
        ['base', 500_000],
        ['return', 63_500],
        ['module', 110_000],
        ['flow', 20_000],
      ],
    )
    // 主数字不含激励：小计只是分成，构成里没有激励
    const split = model({ main: 'without_incentives', eco_rate_ppm: 340_000 })
    assert.equal(moduleRows(split).rows[0]?.subtotal_fen, 441_000)
    assert.deepEqual(
      composition(split).map((s) => s.key),
      ['base'],
    )
  })

  test('没设分成的不逐件列，折成最后一行，合计不变', () => {
    const m = model({
      items: [item(1, '甲', 1_200_000, 525_000, 441_000, 3, 100_000), item(2, '乙', 300_000, 500_000, 105_000, 1, 10_000, false), item(3, '丙', 50_000, 500_000, 17_500, 0, 0, false)],
      unregistered_items: 2,
    })
    const { rows, unregistered } = moduleRows(m)
    assert.deepEqual(
      rows.map((r) => r.name),
      ['甲'],
    )
    assert.deepEqual(unregistered && [unregistered.count, unregistered.component_id, unregistered.diamonds, unregistered.share_fen, unregistered.incentive_fen, unregistered.subtotal_fen, unregistered.flow_share_bps], [
      2,
      null,
      350_000,
      122_500,
      10_000,
      132_500,
      2258,
    ])
    const sum = [...rows, ...(unregistered ? [unregistered] : [])].reduce((t, r) => t + r.share_fen, 0)
    assert.equal(sum, m.share_fen)
  })

  test('按实际费率拆用的公式（后端没有逐件的实际）', () => {
    const m = model()
    assert.equal(itemShareAt(m.items[0] as never, 0, 300_000), 441_000)
    // 小账号有返还：8 万钻、r = 50%、s = 50%：所得 = 80000 × 0.7 × 0.75 = 42000，返还 = 80000 × 0.7 × 0.5 × 0.5 = 14000
    const small = { diamonds: 80_000, share_rate_ppm: 500_000 }
    assert.equal(itemShareAt(small, 500_000, 300_000), 42_000)
    assert.equal(itemReturnFen(small, { eco_rate_ppm: 300_000, rebate_rate_ppm: 500_000 }), 14_000)
  })

  test('月总流水的元加千分位；扣除的来源与要不要显示', () => {
    assert.equal(yuanText('299601.60'), '299,601.60')
    assert.equal(yuanText('12.30'), '12.30')
    assert.equal(yuanText('-1234567.00'), '-1,234,567.00')
    assert.equal(deductionSource({ source: 'previous', from: '2026-11' }), '沿用 2026-11')
    assert.equal(deductionSource({ source: 'period', from: '2026-12' }), null)
    assert.equal(deductionSource(null), null)
    assert.equal(showsDeduction({ deduction_fen: 100 }, { source: 'period' }), true)
    assert.equal(showsDeduction({ deduction_fen: 0 }, { source: 'period' }), false)
    assert.equal(showsDeduction({ deduction_fen: 100 }, { source: 'none' }), false)
    assert.equal(showsDeduction({ deduction_fen: 100 }, null), false)
  })
})

describe('结算单与实际', () => {
  test('某个月的结算单：没有、一张、同月多张（不再列出的不算）', () => {
    const list = { statements: [statement(), statement({ id: 2, listed: false }), statement({ id: 3, month: '2026-11' }), statement({ id: 4, month: '2026-11' })] }
    assert.equal(statementOf(list, 1, '2026-10').kind, 'one')
    assert.equal(statementOf(list, 1, '2026-11').kind, 'ambiguous')
    assert.equal(statementOf(list, 1, '2026-12').kind, 'none')
    assert.equal(statementOf(list, 2, '2026-10').kind, 'none')
    assert.deepEqual(actualRateOf(statement(), 'period'), { ppm: 340_000, reason: '' })
    assert.deepEqual(actualRateOf(statement(), 'natural'), { ppm: null, reason: 'flow_incomplete' })
  })

  test('按实际费率拆出各作品的实际收益（同参考实现的 computeActualModuleSummary）', () => {
    const sum = actualSummary(model(), statement(), 400_000)
    // 甲：1200000 × 0.6 × 0.525 = 378000 + 激励 100000
    assert.deepEqual(
      sum.rows.map((r) => [r.name, r.share_fen, r.subtotal_fen, r.subtotal_fen - r.estimated_fen]),
      [
        ['甲', 378_000, 478_000, -63_000],
        ['乙', 90_000, 100_000, -15_000],
        ['丙', 15_000, 15_000, -2_500],
      ],
    )
    assert.equal(sum.modules_fen, 593_000)
    assert.equal(sum.net_fen, 530_000)
    assert.equal(sum.flow_incentive_fen, 20_000)
    assert.equal(sum.rows.reduce((t, r) => t + r.income_share_bps, 0), 10_000)
    assert.equal(ecoFeeFen(1_550_000, 400_000), 620_000)
    assert.equal(baselineDelta(338_600), 38_600)
  })

  test('历史生态费（GET /api/estimate/history）：这个账号的各月，新的在前；无效的带原因；均值只算有效的', () => {
    const items = [
      historyItem('2026-09', 1, eco('2026-09', 320_000), 496_000),
      historyItem('2026-11', 1, eco('2026-11', null, 'flow_incomplete'), null),
      historyItem('2026-10', 1, eco('2026-10', 340_000), 527_000),
      historyItem('2026-10', 2, eco('2026-10', 330_000), 1),
      historyItem('2026-08', 1, eco('2026-08', null, 'no_statement'), null),
    ]
    const points = ecoHistory({ items }, 1)
    assert.deepEqual(
      points.map((p) => [p.month, p.ppm, p.reason, p.fee_fen]),
      [
        ['2026-11', null, 'flow_incomplete', null],
        ['2026-10', 340_000, '', 527_000],
        ['2026-09', 320_000, '', 496_000],
        ['2026-08', null, 'no_statement', null],
      ],
    )
    assert.deepEqual([points[1]?.default_fen, points[1]?.income_fen, points[1]?.diff_fen], [700_000, 630_000, 70_000])
    assert.equal(ecoAverage(points), 330_000)
    assert.equal(ecoAverage([]), null)
    assert.equal(ecoHistory({ items }, 1, 2).length, 2)
  })
})

const row = (account_id: number, platform: 'pe' | 'pc') => ({ account_id, account_label: `账号 ${account_id}`, platform }) as AccountEstimate

function eco(month: string, ppm: number | null, reason: EstimateReversal['reason'] = ''): EstimateReversal {
  return { month, window: 'period', from: '', to: '', valid: ppm !== null, reason, a_fen: null, w_fen: null, eco_rate_ppm: ppm }
}

function historyItem(month: string, accountId: number, e: EstimateReversal, fee: number | null): EstimateHistoryItem {
  const income = e.valid ? 630_000 : null
  return {
    month,
    account_id: accountId,
    account_label: `账号 ${accountId}`,
    statement_id: e.valid ? 1 : null,
    income_fen: income,
    play_plan_fen: null,
    incentive_fen: null,
    total_diamond: null,
    status: null,
    flow_diamonds: 1_550_000,
    flow_complete: true,
    eco: e,
    eco_fee_fen: fee,
    default_estimate_fen: 700_000,
    diff_fen: income === null ? null : 700_000 - income,
  }
}

test('按账号合成一张卡：手机版、电脑版', () => {
  const pairs = accountPairs([row(1, 'pe'), row(1, 'pc'), row(2, 'pe'), row(3, 'pc')])
  assert.deepEqual(
    pairs.map((p) => [p.account_id, p.pe?.platform ?? null, p.pc?.platform ?? null]),
    [
      [1, 'pe', 'pc'],
      [2, 'pe', null],
      [3, null, 'pc'],
    ],
  )
})
