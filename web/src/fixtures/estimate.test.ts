/*
 * 示例的收益预估、网易结算单（api/endpoints/estimate.ts 调的那几个函数）要和后端（internal/api/routes_estimate.go、
 * internal/estimate）的形状、规则一致。模型的算例照搬 internal/estimate/estimate_test.go。
 * 有的测试会改设定（模块里的状态），改完放回去；node --test 每个文件单独一个进程。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  currentPeriodLabel,
  estimateHistory,
  estimateOf,
  estimateSettings,
  monthRange,
  periodStatements,
  prevMonth,
  saveEstimateSettings,
  statementCheck,
  statementList,
  validPeriodLabel,
} from './estimate.ts'
import { DEFAULT_ECO_PPM, compute, pickRate, project, reverse, tax, type Reversal } from './estimate-model.ts'

const keys = (o: object) => Object.keys(o).toSorted()
const st = (income: number, status = 'pay_success') => ({ income_fen: income, play_plan_fen: 0, incentive_fen: 0, status })
const valid = (ppm: number): Reversal => ({ a_fen: 1, w_fen: 2, valid: true, reason: '', eco_rate_ppm: ppm })

describe('模型（照搬 internal/estimate 的算例）', () => {
  test('算例：甲 120 万、乙 30 万、丙 5 万钻，生态费 30%，个人代扣', () => {
    const res = compute(
      [
        { id: 3, diamonds: 50_000 },
        { id: 1, diamonds: 1_200_000 },
        { id: 2, diamonds: 300_000 },
      ],
      DEFAULT_ECO_PPM,
      true,
    )
    assert.equal(res.s_diamonds, 1_550_000)
    assert.equal(res.rebate_rate_ppm, 0)
    assert.equal(res.w_fen, 805_000)
    assert.equal(res.share_fen, 563_500)
    assert.equal(res.module_incentive_fen, 110_000)
    assert.equal(res.flow_incentive_fen, 20_000)
    assert.deepEqual(res.with_incentives, { pretax_fen: 693_500, tax_fen: 110_960, after_tax_fen: 582_540 })
    assert.deepEqual(res.without_incentives, { pretax_fen: 563_500, tax_fen: 90_160, after_tax_fen: 473_340 })
    assert.deepEqual(
      res.items.map((it) => [it.id, it.share_rate_ppm, it.income_fen, it.tier, it.incentive_fen]),
      [
        [1, 525_000, 441_000, 3, 100_000],
        [2, 500_000, 105_000, 1, 10_000],
        [3, 500_000, 17_500, 0, 0],
      ],
    )
    // 企业不估税
    assert.equal(compute([{ id: 1, diamonds: 1_200_000 }], DEFAULT_ECO_PPM, false).with_incentives.tax_fen, 0)
  })

  test('税、分成返还、降档、封顶', () => {
    for (const [pretax, want] of [
      [79_999, 0],
      [80_004, 1],
      [80_002, 0],
      [100_000, 4_000],
      [399_999, 64_000],
      [400_000, 64_000],
      [693_500, 110_960],
      [1_000_003, 160_000],
    ] as const) {
      assert.equal(tax(pretax), want, `税 ${pretax}`)
    }
    const small = compute([{ id: 1, diamonds: 80_000 }], DEFAULT_ECO_PPM, false)
    assert.deepEqual([small.rebate_rate_ppm, small.w_fen, small.share_fen], [500_000, 60_000, 42_000])
    const seven = compute(Array.from({ length: 7 }, (_, i) => ({ id: i + 1, diamonds: 150_000 })), DEFAULT_ECO_PPM, false)
    assert.equal(seven.items.map((it) => it.tier).join(''), '1110000')
    const tiers = compute(
      [3_500_000, 3_400_000, 3_300_000, 3_200_000, 3_100_000, 2_000_000, 1_500_000].map((diamonds, i) => ({ id: i + 1, diamonds })),
      DEFAULT_ECO_PPM,
      false,
    )
    assert.equal(tiers.items.map((it) => it.tier).join(''), '4443332')
    const at = compute(
      [
        { id: 1, diamonds: 48_000_000 },
        { id: 2, diamonds: 2_000_000 },
      ],
      DEFAULT_ECO_PPM,
      false,
    )
    assert.equal(at.capped, true)
    assert.deepEqual(at.with_incentives, at.without_incentives)
    const big = compute([{ id: 1, diamonds: 60_000_000 }], 350_000, false)
    assert.deepEqual([big.w_fen, big.share_fen], [33_000_000, 21_450_000])
    // 三件各 1 钻、费率 33.3333%：各自舍入成 1、合计是 2，多出的 1 分从并列的第一件扣
    const tiny = compute(
      [1, 2, 3].map((id) => ({ id, diamonds: 1 })),
      333_333,
      false,
    )
    assert.deepEqual([tiny.share_fen, ...tiny.items.map((it) => it.income_fen)], [2, 0, 1, 1])
  })

  test('反推：状态不能用、流水不齐照样给 A、W；15%～50% 之外无效', () => {
    const items = [{ id: 1, diamonds: 1_200_000 }]
    assert.deepEqual(reverse(items, true, { income_fen: 450_000, play_plan_fen: 10_500, incentive_fen: 30_000, status: 'pay_success' }), {
      a_fen: 409_500,
      w_fen: 630_000,
      valid: true,
      reason: '',
      eco_rate_ppm: 350_000,
    })
    assert.equal(reverse(items, true, st(409_500, 'need_modify')).reason, 'bad_status')
    assert.equal(reverse(items, true, st(409_500, 'fail')).reason, 'bad_status')
    assert.equal(reverse(items, true, st(409_500, 'pay_fail')).valid, true)
    const bad = reverse(items, false, st(409_500))
    assert.deepEqual([bad.valid, bad.reason, bad.a_fen, bad.w_fen], [false, 'flow_incomplete', 409_500, 630_000])
    assert.equal(reverse([], true, st(1)).reason, 'no_flow')
    // 630000 × (1 − 0.1) = 567000 → 10%；× (1 − 0.6) = 252000 → 60%
    assert.equal(reverse(items, true, st(567_000)).reason, 'out_of_range')
    assert.equal(reverse(items, true, st(252_000)).reason, 'out_of_range')
    // 两端含：15%、50%
    assert.equal(reverse(items, true, st(535_500)).eco_rate_ppm, 150_000)
    assert.equal(reverse(items, true, st(315_000)).eco_rate_ppm, 500_000)
  })

  test('挑费率、外推（已经结束的期不外推；分子分母同一批日子）', () => {
    const bad: Reversal = { a_fen: 0, w_fen: 0, valid: false, reason: 'flow_incomplete', eco_rate_ppm: 0 }
    assert.deepEqual(pickRate(null, [{ month: '2026-11', reversal: bad }, { month: '2026-10', reversal: valid(352_000) }]), { ppm: 352_000, source: 'derived', derived: '2026-10' })
    assert.deepEqual(pickRate(280_000, [{ month: '2026-10', reversal: valid(352_000) }]), { ppm: 280_000, source: 'manual', derived: null })
    assert.equal(pickRate(null, ['11', '10', '09', '08'].map((m, i) => ({ month: `2026-${m}`, reversal: i === 3 ? valid(1) : bad }))).source, 'default')
    assert.deepEqual(project(30_000_000, 30_000_000, 15, 31, false), { elapsed_days: 15, total_days: 31, projected_diamonds: 62_000_000, crosses_cap: true })
    assert.equal(project(30_000_000, 26_000_000, 13, 31, false).projected_diamonds, 62_000_000)
    assert.deepEqual(project(30_000_000, 30_000_000, 30, 30, true), { elapsed_days: 30, total_days: 30, projected_diamonds: null, crosses_cap: false })
    assert.equal(project(49_000_000, 49_000_000, 2, 31, false).projected_diamonds, null)
    assert.equal(project(50_000_000, 50_000_000, 10, 31, false).crosses_cap, false)
  })
})

describe('示例：本期预估的形状', () => {
  test('今天所在的结算期、名字的检查、时间窗', () => {
    assert.equal(currentPeriodLabel('2026-12-07'), '2026-12')
    assert.equal(currentPeriodLabel('2026-12-23'), '2027-01')
    assert.equal(validPeriodLabel('2026-12'), true)
    assert.equal(validPeriodLabel('2026-13'), false)
    assert.equal(validPeriodLabel('1999-01'), false)
    assert.equal(validPeriodLabel('2026-1'), false)
    assert.deepEqual(monthRange('2026-10', 'period'), { from: '2026-09-22', to: '2026-10-22' })
    assert.deepEqual(monthRange('2026-10', 'natural'), { from: '2026-10-01', to: '2026-10-31' })
    assert.deepEqual(monthRange('2026-02', 'natural'), { from: '2026-02-01', to: '2026-02-28' })
    assert.equal(prevMonth('2026-01', 1), '2025-12')
  })

  test('字段与后端一致；账号 × 平台按账号、手机版在前，电脑版只有流水', () => {
    const e = estimateOf('2026-12')
    assert.deepEqual(keys(e), [
      'accounts',
      'company_fen',
      'days_counted',
      'days_total',
      'deductions',
      'end_day',
      'members',
      'period',
      'start_day',
      'through_day',
      'today_synced_at',
      'window',
    ])
    assert.deepEqual([e.start_day, e.end_day, e.through_day, e.days_total, e.days_counted], ['2026-11-22', '2026-12-22', '2026-12-06', 31, 15])
    assert.deepEqual(
      e.accounts.map((a) => `${a.account_id}${a.platform}`),
      ['1pe', '1pc', '2pe', '2pc', '3pe'],
    )
    const [pe] = e.accounts
    assert.ok(pe?.model)
    assert.deepEqual(keys(pe), ['account_id', 'account_label', 'diamonds', 'flow', 'flow_fen', 'gross_diamonds', 'model', 'pay_type', 'platform', 'supported'])
    assert.deepEqual(keys(pe.flow), ['bad_days', 'complete', 'components', 'disputed_days', 'gaps', 'incomplete', 'linked_days', 'missing_days'])
    assert.deepEqual(keys(pe.model), [
      'after_tax_fen',
      'base_share_fen',
      'capped',
      'company_fen',
      'deduction',
      'deduction_fen',
      'distributable_fen',
      'eco_rate_derived',
      'eco_rate_ppm',
      'eco_rate_source',
      'flow_incentive_fen',
      'flow_yuan',
      'incentives_fen',
      'items',
      'lookback',
      'main',
      'module_incentive_fen',
      'net_fen',
      'pretax_at_baseline_fen',
      'pretax_fen',
      'projection',
      'rebate_rate_ppm',
      'return_fen',
      's_diamonds',
      'share_fen',
      'tax_fen',
      'tier_counts',
      'unregistered_items',
      'w_fen',
      'with_incentives',
      'without_incentives',
    ])
    assert.deepEqual(keys(pe.model.deduction), ['capped', 'component_cost_fen', 'cost_fen', 'net_fen', 'tax_fen'])
    assert.deepEqual(keys(e.deductions ?? {}), ['component_costs', 'cost_fen', 'from', 'items', 'net_fen', 'source', 'tax_fen'])
    assert.deepEqual(keys(pe.model.projection), ['cap_diamonds', 'crosses_cap', 'elapsed_days', 'projected_diamonds', 'total_days'])
    assert.deepEqual(keys(pe.model.lookback[0] ?? {}), ['a_fen', 'eco_rate_ppm', 'from', 'month', 'reason', 'to', 'valid', 'w_fen', 'window'])
    assert.deepEqual(keys(pe.model.items[0] ?? {}), [
      'base_fen',
      'component_id',
      'diamonds',
      'incentive_fen',
      'income_fen',
      'item_id',
      'name',
      'registered',
      'return_fen',
      'share_rate_ppm',
      'subtotal_fen',
      'tier',
    ])
    // 各项之和对得上账号的：分成、返还；小计 = 分成 + 激励；各档作品数加起来是件数
    for (const a of e.accounts) {
      const m = a.model
      if (!m) continue
      assert.equal(m.items.reduce((t, it) => t + it.income_fen, 0), m.share_fen)
      assert.equal(m.items.reduce((t, it) => t + it.return_fen, 0), m.return_fen)
      assert.equal(m.base_share_fen, m.share_fen - m.return_fen)
      for (const it of m.items) assert.deepEqual([it.base_fen, it.subtotal_fen], [it.income_fen - it.return_fen, it.income_fen + it.incentive_fen])
      assert.equal(m.unregistered_items, m.items.filter((it) => !it.registered).length)
      assert.equal(m.tier_counts.length, 6)
      assert.equal(m.flow_yuan, `${Math.floor(m.s_diamonds / 100)}.${String(m.s_diamonds % 100).padStart(2, '0')}`)
    }
    assert.deepEqual(keys(e.members[0] ?? {}), ['estimated_fen', 'items', 'member_id', 'member_name'])
    assert.deepEqual(keys(e.members[0]?.items[0] ?? {}), ['account_id', 'account_label', 'component_id', 'estimated_fen', 'item_id', 'name', 'platform', 'ratio_bps'])
    for (const a of e.accounts.filter((x) => x.platform === 'pc')) assert.deepEqual([a.supported, a.model], [false, null])
  })

  test('企业账号这一期外推过 5000 万钻：主数字不含激励；个人代扣的估税、有分成返还和激励；流水不齐的标出来', () => {
    const e = estimateOf('2026-12')
    const company = e.accounts.find((a) => a.account_id === 1 && a.platform === 'pe')?.model
    assert.ok(company)
    assert.ok(company.s_diamonds < 50_000_000)
    assert.ok((company.projection.projected_diamonds ?? 0) >= 60_000_000)
    assert.deepEqual([company.projection.crosses_cap, company.main, company.capped], [true, 'without_incentives', false])
    assert.equal(company.pretax_fen, company.without_incentives.pretax_fen)
    assert.ok(company.incentives_fen > 0)
    assert.equal(company.tax_fen, 0)
    assert.deepEqual([company.eco_rate_source, company.eco_rate_derived?.month], ['derived', '2026-10'])
    assert.equal(e.accounts[0]?.flow.complete, false)
    const withhold = e.accounts.find((a) => a.account_id === 3)
    assert.equal(withhold?.pay_type, 'individual_withhold')
    assert.ok(withhold?.model && withhold.model.tax_fen > 0 && withhold.model.rebate_rate_ppm > 0 && withhold.model.incentives_fen > 0)
    assert.ok(withhold.diamonds > 100_000 && withhold.diamonds < 1_000_000)
    // 每人预估应得 + 公账 = 各手机版主数字的税后扣了扣除（这一期照抄了上一期的增值税 6%）
    const pe = e.accounts.flatMap((a) => (a.model ? [a.model] : []))
    const members = e.members.reduce((t, m) => t + m.estimated_fen, 0)
    assert.equal(members + (e.company_fen ?? 0), pe.reduce((t, m) => t + m.net_fen, 0))
    assert.deepEqual([e.deductions?.source, e.deductions?.from, e.deductions?.items.map((d) => d.name)], ['period', '2026-12', ['增值税']])
    for (const m of pe) assert.deepEqual([m.deduction.tax_fen, m.deduction_fen, m.net_fen], [Math.round((m.after_tax_fen * 600) / 10_000), m.deduction.tax_fen, m.after_tax_fen - m.deduction.tax_fen])
    for (const m of e.members) assert.equal(m.items.reduce((t, it) => t + it.estimated_fen, 0), m.estimated_fen)
    // 反推里各种原因都有：流水不齐、状态不能用、同月多张
    const reasons = new Set(pe.flatMap((m) => m.lookback.map((r) => r.reason)))
    for (const r of ['flow_incomplete', 'bad_status', 'ambiguous']) assert.ok(reasons.has(r as never), r)
  })

  test('已经结束的期不外推；还没过完一天的期全是 0', () => {
    const nov = estimateOf('2026-11')
    for (const a of nov.accounts) {
      if (!a.model) continue
      assert.deepEqual([a.model.projection.projected_diamonds, a.model.projection.crosses_cap, a.model.main], [null, false, 'with_incentives'])
    }
    assert.equal(nov.today_synced_at, null)
    const next = estimateOf('2027-01')
    assert.deepEqual([next.through_day, next.days_counted], [null, 0])
    assert.ok(next.accounts.every((a) => a.diamonds === 0))
  })

  test('手动费率：用它、不往前找；改回自动照旧', () => {
    const before = estimateSettings()
    assert.deepEqual(saveEstimateSettings({ window: 'period', eco_rate_ppm: 352_500 }), { eco_rate_ppm: 352_500 })
    const m = estimateOf('2026-12').accounts[0]?.model
    assert.deepEqual([m?.eco_rate_source, m?.eco_rate_ppm, m?.lookback.length, m?.eco_rate_derived], ['manual', 352_500, 0, null])
    assert.equal(saveEstimateSettings({ window: 'period', eco_rate_ppm: 352_500 }), null)
    saveEstimateSettings(before)
    assert.equal(estimateOf('2026-12').accounts[0]?.model?.eco_rate_source, 'derived')
  })
})

describe('示例：网易结算单', () => {
  test('字段与后端一致；排序：账号、手机版在前、月份新的在前', () => {
    const list = statementList()
    assert.deepEqual(keys(list), ['reads', 'statements', 'window'])
    const [first] = list.statements
    assert.ok(first)
    assert.deepEqual(keys(first), [
      'account_id',
      'account_label',
      'adjust_diamond',
      'available_fen',
      'compare',
      'first_seen_at',
      'id',
      'incentive_fen',
      'income_fen',
      'last_seen_at',
      'listed',
      'month',
      'netease_id',
      'op_time',
      'platform',
      'play_plan_fen',
      'status',
      'tax_fen',
      'tech_service_fee_fen',
      'total_diamond',
      'total_usage_fen',
      'type',
    ])
    assert.deepEqual(keys(first.compare.period), [
      'a_fen',
      'eco_rate_ppm',
      'ended',
      'flow_complete',
      'from',
      'gross_diamonds',
      'gross_diff_bps',
      'net_diamonds',
      'net_diff_bps',
      'reason',
      'to',
      'valid',
      'w_fen',
    ])
    assert.deepEqual(keys(list.reads[0] ?? {}), ['account_id', 'account_label', 'failures', 'first_ok_at', 'last_error', 'last_error_at', 'last_ok_at', 'platform', 'skipped'])
    assert.deepEqual(
      list.statements.map((s) => s.id),
      [10, 5, 1, 11, 6, 2, 12, 7, 9, 3, 16, 15, 13, 8, 4, 14],
    )
    assert.ok(list.statements.some((s) => s.status === 'applying') && list.statements.some((s) => s.status === 'pay_success'))
  })

  test('对照：电脑版不算；不在列的、同月多张、状态不能用的不反推；反推有效的按结算期正好得回编数用的费率', () => {
    const list = statementList()
    const by = (id: number) => list.statements.find((s) => s.id === id)
    assert.equal(by(2)?.compare.period.reason, 'pc_unsupported')
    assert.equal(by(2)?.compare.period.a_fen, null)
    assert.deepEqual([by(7)?.listed, by(7)?.compare.period.reason], [false, 'not_listed'])
    assert.equal(by(7)?.compare.period.a_fen !== null, true)
    assert.deepEqual([by(4)?.compare.period.reason, by(14)?.compare.period.reason], ['ambiguous', 'ambiguous'])
    assert.equal(by(12)?.compare.period.reason, 'bad_status')
    assert.deepEqual([by(5)?.compare.period.valid, by(5)?.compare.period.eco_rate_ppm], [true, 338_600])
    // 账号 2 的 2026-10：结算期那段流水齐，自然月那段 10-23 有没裁决的争议
    assert.deepEqual([by(9)?.compare.period.valid, by(9)?.compare.natural.reason], [true, 'flow_incomplete'])
    assert.equal(statementList({ account_id: 3 }).statements.every((s) => s.account_id === 3), true)
    assert.deepEqual(
      statementList({ platform: 'pc' }).reads.map((r) => r.platform),
      ['pc', 'pc'],
    )
  })

  test('结算期详情的 statement、statements：只看还列着的；一张时是它，不止一张时 statement 为 null', () => {
    const one = periodStatements('2026-10', 2, 'pe')
    assert.equal(one.statements.length, 1)
    assert.equal(one.statement?.id, 9)
    assert.deepEqual(keys(one.statement ?? {}), ['id', 'incentive_fen', 'income_fen', 'month', 'play_plan_fen', 'status', 'tax_fen', 'type'])
    const two = periodStatements('2026-09', 3, 'pe')
    assert.deepEqual([two.statement, two.statements.map((s) => s.id)], [null, [4, 14]])
    assert.deepEqual(periodStatements('2026-12', 1, 'pe'), { statement: null, statements: [] })
  })
})

describe('示例：扣除、结算单对照、历史', () => {
  test('预估的扣除：这一期自己的（组件成本超过分到的扣到分到的为止）；还没建的期沿用上一期按比例的', () => {
    const oct = estimateOf('2026-10')
    assert.equal(oct.deductions?.source, 'period')
    const promo = oct.deductions?.component_costs.find((c) => c.component_id === 4)
    assert.ok(promo)
    assert.deepEqual([promo.capped, promo.cost_fen, promo.account_id], [true, promo.allotted_fen, 3])
    const next = estimateOf('2027-01')
    assert.deepEqual([next.deductions?.source, next.deductions?.from, next.deductions?.items.map((d) => [d.name, d.kind])], ['previous', '2026-12', [['增值税', 'percent']]])
    const before = estimateOf('2026-08')
    assert.deepEqual([before.deductions?.source, before.deductions?.from, before.deductions?.items.length], ['none', '', 0])
  })

  test('结算期一行和结算单的对照：没有、多张、用不了（三种原因）、未填、一致、不一致', () => {
    assert.equal(statementCheck('2026-12', 1, 'pe', null).state, 'none')
    assert.deepEqual([statementCheck('2026-09', 3, 'pe', null).state, statementCheck('2026-09', 3, 'pe', null).count], ['ambiguous', 2])
    assert.deepEqual([statementCheck('2026-11', 2, 'pe', 1).state, statementCheck('2026-11', 2, 'pe', 1).reason], ['unusable', 'bad_status'])
    assert.deepEqual([statementCheck('2026-09', 1, 'pc', 1).state, statementCheck('2026-09', 1, 'pc', 1).reason], ['unusable', 'negative'])
    assert.deepEqual([statementCheck('2026-10', 3, 'pe', 1).state, statementCheck('2026-10', 3, 'pe', 1).reason], ['unusable', 'negative'])
    assert.deepEqual([statementCheck('2026-11', 2, 'pc', null).state, statementCheck('2026-11', 2, 'pc', null).reason], ['unusable', 'too_large'])
    const unfilled = statementCheck('2026-11', 3, 'pe', null)
    assert.equal(unfilled.state, 'unfilled')
    assert.ok(unfilled.amount_fen !== null && unfilled.amount_fen > 0)
    assert.equal(statementCheck('2026-11', 3, 'pe', unfilled.amount_fen).state, 'match')
    assert.equal(statementCheck('2026-11', 3, 'pe', 1).state, 'mismatch')
    assert.deepEqual([statementCheck('2026-10', 2, 'pc', 0).state, statementCheck('2026-10', 2, 'pc', 0).amount_fen], ['match', 0])
  })

  test('历史：每个账号手机版每月一行，新的在前；网易没出的也列；生态费、按 30% 估、差额', () => {
    const h = estimateHistory()
    assert.equal(h.window, 'period')
    assert.deepEqual([...new Set(h.items.map((it) => it.month))], ['2026-11', '2026-10', '2026-09'])
    const oct1 = h.items.find((it) => it.month === '2026-10' && it.account_id === 1)
    assert.ok(oct1?.eco.valid && oct1.eco_fee_fen !== null && oct1.income_fen !== null)
    assert.equal(oct1.diff_fen, oct1.default_estimate_fen - oct1.income_fen)
    assert.equal(oct1.eco_fee_fen, Math.round((oct1.flow_diamonds * (oct1.eco.eco_rate_ppm ?? 0)) / 1_000_000))
    const sep3 = h.items.find((it) => it.month === '2026-09' && it.account_id === 3)
    assert.deepEqual([sep3?.eco.reason, sep3?.statement_id, sep3?.diff_fen], ['ambiguous', null, null])
  })
})
