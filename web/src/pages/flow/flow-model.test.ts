import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { ComponentFlow, PlatformFlow, SyncState } from '@/types/flow'

import {
  accountOptions,
  checkRange,
  componentOptions,
  customRange,
  flowQueryOf,
  flowRows,
  flowSortValue,
  latestSuccess,
  netByPlatform,
  presetRange,
  readFlowFilter,
  spanText,
  sumRows,
  syncSummary,
  writeFlowFilter,
} from './flow-model.ts'

const TODAY = '2026-12-07'

const pick = (r: { from: string; to: string; label: string; span: string; days: number; preset: string | null }) => [
  r.preset,
  r.from,
  r.to,
  r.label,
  r.span,
  r.days,
]

describe('快捷范围（按结算期规则）', () => {
  test('12-07：本期截到今天、上期是完整的 2026-11 结算期', () => {
    assert.deepEqual(pick(presetRange('current', TODAY)), ['current', '2026-11-22', '2026-12-07', '2026-12 结算期（进行中）', '11-22 至今天', 16])
    assert.deepEqual(pick(presetRange('previous', TODAY)), ['previous', '2026-10-23', '2026-11-21', '2026-11 结算期', '10-23 至 11-21', 30])
    assert.deepEqual(pick(presetRange('30d', TODAY)), ['30d', '2026-11-08', '2026-12-07', '近 30 天', '11-08 至今天', 30])
    assert.deepEqual(pick(presetRange('90d', TODAY)), ['90d', '2026-09-09', '2026-12-07', '近 90 天', '09-09 至今天', 90])
    assert.deepEqual(pick(presetRange('year', TODAY)), ['year', '2026-01-01', '2026-12-07', '今年', '01-01 至今天', 341])
  })

  test('结算日当天：本期正好是整个结算期，但还没结束', () => {
    assert.deepEqual(pick(presetRange('current', '2026-11-21')), [
      'current',
      '2026-10-23',
      '2026-11-21',
      '2026-11 结算期（进行中）',
      '10-23 至今天',
      30,
    ])
  })

  test('结算期第一天：本期只有今天一天', () => {
    assert.deepEqual(pick(presetRange('current', '2026-11-22')), ['current', '2026-11-22', '2026-11-22', '2026-12 结算期（进行中）', '今天', 1])
    assert.deepEqual(presetRange('previous', '2026-11-22').from, '2026-10-23')
  })

  test('跨年：1 月初的本期从去年 12 月开始，日期带上年份', () => {
    const current = presetRange('current', '2027-01-05')
    assert.deepEqual(pick(current), ['current', '2026-12-23', '2027-01-05', '2027-01 结算期（进行中）', '2026-12-23 至今天', 14])
    assert.deepEqual([presetRange('previous', '2027-01-05').from, presetRange('previous', '2027-01-05').to], ['2026-11-22', '2026-12-22'])
    assert.deepEqual([presetRange('year', '2027-01-05').from, presetRange('year', '2027-01-05').days], ['2027-01-01', 5])
  })

  test('跨度文字：不在今年的带年份', () => {
    assert.equal(spanText('2025-03-01', '2025-03-31', TODAY), '2025-03-01 至 2025-03-31')
    assert.equal(spanText('2026-03-01', '2026-03-31', TODAY), '03-01 至 03-31')
    assert.equal(spanText('2026-03-01', '2026-03-01', TODAY), '03-01')
  })
})

describe('自定义范围', () => {
  test('检查：日期完整、开始不晚于结束、最多 366 天（闰年一整年正好 366 天）', () => {
    assert.equal(checkRange('2026-10-01', '2026-10-31'), null)
    assert.equal(checkRange('', '2026-10-31'), '日期不完整')
    assert.equal(checkRange('2026-02-30', '2026-03-01'), '日期不完整')
    assert.equal(checkRange('2026-11-01', '2026-10-31'), '开始晚于结束')
    assert.equal(checkRange('2028-01-01', '2028-12-31'), null)
    // 含两端：2025-12-07 到 2026-12-07 正好 366 天，再早一天就超了
    assert.equal(checkRange('2025-12-07', '2026-12-07'), null)
    assert.equal(checkRange('2025-12-06', '2026-12-07'), '最多 366 天')
  })

  test('正好是某个快捷范围时按快捷范围显示；正好是某一期时叫「某某结算期」', () => {
    assert.equal(customRange('2026-10-23', '2026-11-21', TODAY).preset, 'previous')
    const sep = customRange('2026-08-23', '2026-09-21', TODAY)
    assert.deepEqual([sep.preset, sep.label, sep.period], [null, '2026-09 结算期', { year: 2026, month: 9 }])
    const other = customRange('2026-10-01', '2026-10-31', TODAY)
    assert.deepEqual([other.preset, other.label, other.period, other.days], [null, '自定义范围', null, 31])
  })
})

describe('地址栏', () => {
  test('默认是上期、两个平台合计、不筛选', () => {
    const f = readFlowFilter(new URLSearchParams(''), TODAY)
    assert.deepEqual([f.range.preset, f.account, f.component, f.platform, f.rangeFallback], ['previous', null, null, 'all', false])
  })

  test('读：快捷范围、自定义范围、筛选；不认识的值按没写', () => {
    assert.equal(readFlowFilter(new URLSearchParams('range=30d'), TODAY).range.preset, '30d')
    assert.equal(readFlowFilter(new URLSearchParams('range=bogus'), TODAY).range.preset, 'previous')
    const f = readFlowFilter(new URLSearchParams('from=2026-10-01&to=2026-10-31&account=2&component=7&platform=pc'), TODAY)
    assert.deepEqual([f.range.from, f.range.to, f.account, f.component, f.platform], ['2026-10-01', '2026-10-31', 2, 7, 'pc'])
    const odd = readFlowFilter(new URLSearchParams('account=x&component=-3&platform=ios'), TODAY)
    assert.deepEqual([odd.account, odd.component, odd.platform], [null, null, 'all'])
  })

  test('自定义范围不对时换成上期，并且标出来', () => {
    for (const search of ['from=2026-10-01', 'from=2026-11-01&to=2026-10-01', 'from=2024-01-01&to=2026-12-07', 'from=2026-13-01&to=2026-12-01']) {
      const f = readFlowFilter(new URLSearchParams(search), TODAY)
      assert.deepEqual([f.range.preset, f.rangeFallback], ['previous', true], search)
    }
  })

  test('写：默认值不写，换范围时清掉另一种写法，别的参数原样保留', () => {
    const start = new URLSearchParams('range=30d&tab=x&platform=pe')
    assert.equal(writeFlowFilter(start, { range: 'previous' }).toString(), 'tab=x&platform=pe')
    assert.equal(
      writeFlowFilter(start, { range: { from: '2026-10-01', to: '2026-10-31' } }).toString(),
      'tab=x&platform=pe&from=2026-10-01&to=2026-10-31',
    )
    const custom = new URLSearchParams('from=2026-10-01&to=2026-10-31')
    assert.equal(writeFlowFilter(custom, { range: 'year' }).toString(), 'range=year')
    assert.equal(writeFlowFilter(start, { platform: 'all', account: 3, component: null }).toString(), 'range=30d&tab=x&account=3')
  })

  test('接口的查询条件只带有值的项', () => {
    const f = readFlowFilter(new URLSearchParams('account=2&platform=pe'), TODAY)
    assert.deepEqual(flowQueryOf(f), { from: '2026-10-23', to: '2026-11-21', platform: 'pe', account_id: 2 })
    assert.deepEqual(flowQueryOf(readFlowFilter(new URLSearchParams(''), TODAY)), { from: '2026-10-23', to: '2026-11-21' })
  })
})

// ───────────────────────── 表 ─────────────────────────

const totals = (net: number, orders = 10, refunds = 1) => ({
  order_count: orders,
  refund_count: refunds,
  gross_diamonds: net + refunds * 100,
  refund_diamonds: refunds * 100,
  net_diamonds: net,
})

const sync = (over: Partial<SyncState> = {}): SyncState => ({
  component_id: 0,
  platform: 'pe',
  last_attempt_at: 1000,
  last_success_at: 1000,
  last_error: '',
  last_error_code: '',
  failures: 0,
  next_due_at: 0,
  synced_from: '',
  synced_to: '',
  covered_through: '',
  recent_missing_days: 0,
  recent_disputed_days: 0,
  ...over,
})

const platform = (p: 'pe' | 'pc', net: number, s: Partial<SyncState> = {}): PlatformFlow => ({
  platform: p,
  totals: totals(net),
  sync: sync({ platform: p, ...s }),
})

const flow = (id: number, account: number, name: string, platforms: PlatformFlow[]): ComponentFlow => ({
  component_id: id,
  name,
  item_id: `46200000000000000${String(id).padStart(2, '0')}`,
  account_id: account,
  account_label: `账号 ${account}`,
  platforms,
  totals: platforms.reduce(
    (t, p) => ({
      order_count: t.order_count + p.totals.order_count,
      refund_count: t.refund_count + p.totals.refund_count,
      gross_diamonds: t.gross_diamonds + p.totals.gross_diamonds,
      refund_diamonds: t.refund_diamonds + p.totals.refund_diamonds,
      net_diamonds: t.net_diamonds + p.totals.net_diamonds,
    }),
    totals(0, 0, 0),
  ),
  has_shares: true,
})

const FLOWS = [
  flow(1, 1, '齿轮工坊', [platform('pe', 1000), platform('pc', 300, { last_success_at: 900 })]),
  flow(2, 2, '田园厨房', [platform('pe', 800)]),
  flow(3, 2, '旅行背包', [platform('pe', 500, { failures: 2, last_attempt_at: 1200 })]),
  flow(10, 2, '', [platform('pc', 0, { last_success_at: 0, last_attempt_at: 0 })]),
]

const none = { account: null, component: null, platform: 'all' as const }

describe('按组件的表', () => {
  test('合计：各平台之和，按净钻石从多到少', () => {
    const rows = flowRows(FLOWS, none)
    assert.deepEqual(rows.map((r) => [r.flow.component_id, r.totals.net_diamonds]), [[1, 1300], [2, 800], [3, 500], [10, 0]])
    assert.equal(sumRows(rows).net_diamonds, 2600)
    assert.deepEqual(netByPlatform(rows), { pe: 2300, pc: 300 })
  })

  test('只看一个平台：没有这个平台的组件不列，数字只算这个平台', () => {
    const rows = flowRows(FLOWS, { ...none, platform: 'pc' })
    assert.deepEqual(rows.map((r) => [r.flow.component_id, r.totals.net_diamonds]), [[1, 300], [10, 0]])
    assert.deepEqual(netByPlatform(rows), { pe: 0, pc: 300 })
  })

  test('按账号、按组件筛', () => {
    assert.deepEqual(flowRows(FLOWS, { ...none, account: 2 }).map((r) => r.flow.component_id), [2, 3, 10])
    assert.deepEqual(flowRows(FLOWS, { ...none, component: 3 }).map((r) => r.flow.component_id), [3])
    assert.deepEqual(flowRows(FLOWS, { account: 1, component: 3, platform: 'all' }), [])
  })

  test('上次拉取：失败优先，否则取各平台里最早的成功，没拉过的是 never', () => {
    const [gears, kitchen, bag, unnamed] = [1, 2, 3, 10].map((id) => flowRows(FLOWS, { ...none, component: id })[0])
    assert.ok(gears && kitchen && bag && unnamed)
    assert.deepEqual(syncSummary(gears), { kind: 'ok', at: 900 })
    assert.deepEqual(syncSummary(kitchen), { kind: 'ok', at: 1000 })
    assert.deepEqual(syncSummary(bag), { kind: 'failed', at: 1200 })
    assert.deepEqual(syncSummary(unnamed), { kind: 'never' })
    assert.equal(latestSuccess(flowRows(FLOWS, none)), 1000)
  })

  test('表头排序用的值：名字（没有名字的是作品 ID）、数字、上次拉取的时刻（失败按失败时刻，没拉过为 null）', () => {
    const [gears, bag, unnamed] = [1, 3, 10].map((id) => flowRows(FLOWS, { ...none, component: id })[0])
    assert.ok(gears && bag && unnamed)
    assert.equal(flowSortValue(unnamed, 'name'), '4620000000000000010')
    assert.equal(flowSortValue(gears, 'net'), gears.totals.net_diamonds)
    assert.equal(flowSortValue(gears, 'orders'), gears.totals.order_count)
    assert.equal(flowSortValue(gears, 'refunds'), gears.totals.refund_count)
    assert.equal(flowSortValue(gears, 'refundDiamonds'), gears.totals.refund_diamonds)
    assert.equal(flowSortValue(gears, 'synced'), 900)
    assert.equal(flowSortValue(bag, 'synced'), 1200)
    assert.equal(flowSortValue(unnamed, 'synced'), null)
  })

  test('下拉选项：账号按 id；组件按名字排，没有名字的（显示作品 ID）在最后', () => {
    assert.deepEqual(accountOptions(FLOWS), [
      { id: 1, label: '账号 1' },
      { id: 2, label: '账号 2' },
    ])
    const options = componentOptions(FLOWS, null).map((o) => o.label)
    assert.equal(options.length, 4)
    assert.equal(options.at(-1), '4620000000000000010')
    assert.deepEqual(componentOptions(FLOWS, 1).map((o) => o.id), [1])
  })
})
