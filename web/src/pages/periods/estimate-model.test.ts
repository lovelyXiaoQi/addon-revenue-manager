import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { AccountEstimate, EstimateModel } from '@/types/estimate'

import {
  ecoRateText,
  estimateRangeText,
  estimateTotals,
  flowGapFacts,
  formatDiffBps,
  formatPpm,
  formatWanDiamonds,
  orderStatements,
  ownEstimate,
  parsePercentPpm,
  payTypeLabel,
  ppmToPercentInput,
  reasonLabel,
  reversalText,
  showsEstimate,
  splitsIncentives,
  statementStatus,
  tierText,
} from './estimate-model.ts'

const stmt = (id: number, month: string, listed: boolean, account_id = 1) => ({ id, account_id, platform: 'pe' as const, month, listed })

const amounts = (pretax: number, tax = 0) => ({ pretax_fen: pretax, tax_fen: tax, after_tax_fen: pretax - tax })

function model(patch: Partial<EstimateModel> = {}): EstimateModel {
  return {
    s_diamonds: 1000,
    eco_rate_ppm: 300_000,
    eco_rate_source: 'default',
    eco_rate_derived: null,
    lookback: [],
    rebate_rate_ppm: 0,
    w_fen: 500,
    share_fen: 350,
    module_incentive_fen: 100,
    flow_incentive_fen: 0,
    incentives_fen: 100,
    capped: false,
    projection: { elapsed_days: 10, total_days: 31, projected_diamonds: 3100, crosses_cap: false, cap_diamonds: 50_000_000 },
    deduction: { tax_fen: 0, cost_fen: 0, net_fen: 0, component_cost_fen: 0, capped: false },
    deduction_fen: 0,
    net_fen: 0,
    return_fen: 0,
    base_share_fen: 350,
    pretax_at_baseline_fen: 0,
    tier_counts: [0, 0, 0, 0, 0, 0],
    flow_yuan: '10.00',
    unregistered_items: 0,
    main: 'with_incentives',
    ...amounts(450),
    with_incentives: amounts(450),
    without_incentives: amounts(350),
    distributable_fen: 400,
    company_fen: 50,
    items: [],
    ...patch,
  }
}

function account(patch: Partial<AccountEstimate> = {}): AccountEstimate {
  return {
    account_id: 1,
    account_label: '账号 1',
    platform: 'pe',
    supported: true,
    pay_type: 'company_owned',
    diamonds: 1000,
    gross_diamonds: 1010,
    flow_fen: 1000,
    flow: { complete: true, components: 2, incomplete: 0, missing_days: 0, disputed_days: 0, linked_days: 0, bad_days: 0, gaps: [] },
    model: model(),
    ...patch,
  }
}

describe('写法', () => {
  test('费率：反推的固定两位小数，默认、手动去掉末尾的 0', () => {
    assert.equal(formatPpm(313_627, true), '31.36%')
    assert.equal(formatPpm(300_000), '30%')
    assert.equal(formatPpm(525_000), '52.5%')
    assert.equal(formatPpm(352_500), '35.25%')
    assert.equal(formatPpm(0), '0%')
    assert.equal(formatPpm(300_000, true), '30.00%')
    assert.equal(ecoRateText(model({ eco_rate_ppm: 338_600, eco_rate_source: 'derived', eco_rate_derived: { month: '2026-10', window: 'period', from: '2026-09-22', to: '2026-10-22', valid: true, reason: '', a_fen: 1, w_fen: 2, eco_rate_ppm: 338_600 } })), '33.86% · 2026-10 反推')
    assert.equal(ecoRateText(model()), '30% · 默认')
    assert.equal(ecoRateText(model({ eco_rate_ppm: 352_500, eco_rate_source: 'manual' })), '35.25% · 手动')
  })

  test('和结算单的差：带符号两位小数；外推的钻石按万', () => {
    assert.equal(formatDiffBps(730), '+7.30%')
    assert.equal(formatDiffBps(-99), '-0.99%')
    assert.equal(formatDiffBps(0), '0.00%')
    assert.equal(formatDiffBps(null), '—')
    assert.equal(formatWanDiamonds(61_204_999), '6,120 万钻')
    assert.equal(formatWanDiamonds(63_935_568), '6,394 万钻')
  })

  test('网易原文：状态、结算类型映射成中文，不认识的原样', () => {
    assert.deepEqual(statementStatus('applying'), { label: '结算中', tone: 'neutral' })
    assert.deepEqual(statementStatus('pay_success'), { label: '已打款', tone: 'ok' })
    assert.deepEqual(statementStatus('need_modify'), { label: '结算信息待更正', tone: 'warn' })
    assert.deepEqual(statementStatus('pay_fail'), { label: '打款失败', tone: 'bad' })
    assert.deepEqual(statementStatus('weird'), { label: 'weird', tone: 'neutral' })
    assert.equal(payTypeLabel('individual_withhold'), '个人代扣代缴')
    assert.equal(payTypeLabel('company_owned'), '企业自行开票')
    assert.equal(payTypeLabel('xx'), 'xx')
    assert.equal(payTypeLabel(null), '—')
  })

  test('反推无效的原因：短语', () => {
    const want: Record<string, string> = {
      no_statement: '未出单',
      ambiguous: '同月多张',
      flow_incomplete: '流水不齐',
      no_flow: '无流水',
      out_of_range: '超出 15%–50%',
      bad_status: '状态不可用',
      not_listed: '已不在',
      pc_unsupported: '电脑版不算',
      something_new: 'something_new',
    }
    for (const [reason, label] of Object.entries(want)) assert.equal(reasonLabel(reason), label)
    assert.equal(reversalText({ valid: true, reason: '', eco_rate_ppm: 338_600 }), '33.86%')
    assert.equal(reversalText({ valid: false, reason: 'bad_status', eco_rate_ppm: null }), '状态不可用')
  })

  test('范围、档位、流水不齐的事实', () => {
    assert.equal(estimateRangeText({ start_day: '2026-11-22', end_day: '2026-12-22', through_day: '2026-12-06' }, '2026-12-07'), '11-22 至 12-22 · 算到 12-06')
    assert.equal(estimateRangeText({ start_day: '2026-12-23', end_day: '2027-01-21', through_day: null }, '2026-12-23'), '2026-12-23 至 2027-01-21 · 首日未过完')
    assert.equal(tierText(0), '—')
    assert.equal(tierText(5), '5')
    assert.equal(flowGapFacts({ ...account().flow, missing_days: 1, linked_days: 1, disputed_days: 0 }), '缺 1 天 · 关联 1 天')
  })
})

describe('合计与什么时候显示', () => {
  test('合计：流水含电脑版，钱只算手机版的主数字；主数字不含激励的那一行激励不计入', () => {
    const split = model({
      main: 'without_incentives',
      ...amounts(1000),
      with_incentives: amounts(1500),
      without_incentives: amounts(1000),
      share_fen: 1000,
      incentives_fen: 500,
      projection: { elapsed_days: 13, total_days: 31, projected_diamonds: 60_000_000, crosses_cap: true, cap_diamonds: 50_000_000 },
    })
    const t = estimateTotals([
      account({ model: split }),
      account({ platform: 'pc', supported: false, model: null, diamonds: 200, flow_fen: 200 }),
      account({ account_id: 3, pay_type: 'individual_withhold', model: model({ ...amounts(450, 20), share_fen: 350, incentives_fen: 100 }) }),
    ])
    assert.deepEqual(t, { diamonds: 2200, flowFen: 2200, shareFen: 1350, incentivesFen: 100, pretaxFen: 1450, taxFen: 20, afterTaxFen: 1430, modeled: 2 })
    assert.equal(splitsIncentives(split), true)
    // 已经结束的期不外推：不并列两组
    assert.equal(splitsIncentives(model({ main: 'without_incentives' })), false)
  })

  test('预估只在已经开始、还没结清的期显示', () => {
    assert.equal(showsEstimate({ start_day: '2026-11-22', status: 'pending' }, '2026-12-07'), true)
    assert.equal(showsEstimate({ start_day: '2026-10-23', status: 'partial' }, '2026-12-07'), true)
    assert.equal(showsEstimate({ start_day: '2026-09-22', status: 'settled' }, '2026-12-07'), false)
    assert.equal(showsEstimate({ start_day: '2026-12-23', status: 'pending' }, '2026-12-07'), false)
  })

  test('只看自己的人：没绑定成员、没有预估应得时不显示', () => {
    assert.equal(ownEstimate({ members: [] }), null)
    assert.equal(ownEstimate({ members: [{ member_id: 1, member_name: '成员甲', estimated_fen: 0, items: [] }] }), null)
    const mine = { member_id: 1, member_name: '成员甲', estimated_fen: 12, items: [] }
    assert.equal(ownEstimate({ members: [mine] }), mine)
  })

  test('结算单的顺序：同月里网易已经不在列的排到后面，别的不动', () => {
    const ordered = orderStatements([stmt(10, '2026-11', true), stmt(7, '2026-10', false), stmt(9, '2026-10', true), stmt(3, '2026-09', true), stmt(4, '2026-09', true, 2)])
    assert.deepEqual(
      ordered.map((x) => x.id),
      [10, 9, 7, 3, 4],
    )
  })
})

describe('手动费率的输入', () => {
  test('百分数 → 百万分之：最多 4 位小数，0 到 100（不含）', () => {
    assert.equal(parsePercentPpm('35.25'), 352_500)
    assert.equal(parsePercentPpm(' 30 % '), 300_000)
    assert.equal(parsePercentPpm('0'), 0)
    assert.equal(parsePercentPpm('33.3333'), 333_333)
    assert.equal(parsePercentPpm('33.33333'), null)
    assert.equal(parsePercentPpm('100'), null)
    assert.equal(parsePercentPpm('-1'), null)
    assert.equal(parsePercentPpm('abc'), null)
    assert.equal(parsePercentPpm(''), null)
    assert.equal(ppmToPercentInput(352_500), '35.25')
    assert.equal(ppmToPercentInput(300_000), '30')
    assert.equal(ppmToPercentInput(333_333), '33.3333')
  })
})
