/*
 * 结算期一组表格排序时各列的取值（period-sort.ts）：每张表至少一条，用示例数据（2026-11 结算期）排出区别。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { SortState } from '@/components/app/sort'
import type { NeteaseStatement, StatementCompareWindow } from '@/types/estimate'
import type { DayPoint, FlowDispute } from '@/types/flow'
import type { AccountRow, LinkGap, MemberShare, PeriodDetail, PeriodSummary } from '@/types/periods'

import { sortGroups, sortRows } from '../../components/app/sort.ts'
import { periodDetailById } from '../../fixtures/periods.ts'
import { bankState, componentName, earnedView, rowLabel, type GapLine } from './period-model.ts'
import {
  accountColumns,
  accountSortValue,
  accountTie,
  actualSortValue,
  dailySortValue,
  disputeSortValue,
  driftSortValue,
  estimateMemberSortValue,
  gapSortValue,
  linkSortValue,
  memberShareSortValue,
  moduleSortValue,
  payoutSortValue,
  periodSortValue,
  recordColumns,
  recordSortValue,
  recordTie,
  shareColumns,
  statementSortValue,
  type AccountLine,
  type RecordLine,
} from './period-sort.ts'
import type { ActualRow, ModuleRow } from './profit-model.ts'

const asc = <K extends string>(key: K): SortState<K> => ({ key, dir: 'asc' })
const desc = <K extends string>(key: K): SortState<K> => ({ key, dir: 'desc' })

/** 第 i 项（没有就报错，不用非空断言）。 */
function nth<T>(list: readonly T[], i: number): T {
  const item = list[i]
  if (item === undefined) throw new Error(`没有第 ${i} 项`)
  return item
}

function sample(id: number): PeriodDetail {
  const d = periodDetailById(id)
  if (!d) throw new Error(`示例里没有 ${id} 号结算期`)
  return d
}

/** 2026-11 结算期（示例 3 号）：账号 3 还没录到账、没算，分得是「待计算」。 */
const nov = sample(3)
const recordLines: RecordLine[] = nov.records.map((record) => ({ record, earned: earnedView(record, { accounts: nov.accounts }) }))
const names = (list: readonly RecordLine[]) => list.map((l) => `${componentName(l.record)} ${l.record.platform}`)

const shareOf = (name: string, earned: number, paid: number): MemberShare => ({ member_id: earned, member_name: name, earned_fen: earned, paid_fen: paid, unpaid_fen: earned - paid, items: [] })
const dayOf = (d: string, net: number, orders: number): DayPoint => ({ day: d, net_diamonds: net, order_count: orders, refund_count: 0, refund_diamonds: 0, gross_diamonds: net })
const gapOf = (name: string, days: number, ranges: string[], blocking: boolean) => ({ component_id: days, name, item_id: '1', vanished: false, blocking, missing_days: days, ranges })
const driftOf = (label: string, diff: number | null): AccountRow => ({
  ...nth(nov.accounts, 0),
  account_label: label,
  drift: diff === null ? null : { live_total_diamonds: 0, diff_diamonds: diff, components: 1 },
})
const linkOf = (day: string, net: number, disputes: string[]): LinkGap =>
  ({
    component_id: 1,
    name: '齿轮工坊',
    item_id: '1',
    platform: 'pe',
    day,
    period: '2026-11',
    old_orders: 0,
    new_orders: 1,
    old_net_diamonds: 0,
    new_net_diamonds: net,
    batch: 'b',
    disputes: disputes.map((d, i) => ({ id: i, version: 1, day: d, period: '2026-11' })),
  }) as unknown as LinkGap
const disputeOf = (id: number, batch: string, day: string, net: number): FlowDispute =>
  ({
    id,
    batch,
    day,
    component_id: 1,
    component_name: '齿轮工坊',
    item_id: '1',
    account_id: 1,
    account_label: '账号 1',
    platform: 'pe',
    kind: 'shrunk',
    version: 1,
    stored_missing: false,
    stored: dayOf(day, net, 1),
    stored_fetched_at: 0,
    upstream: dayOf(day, 0, 0),
    upstream_fetched_at: 0,
    first_seen_at: 0,
  }) as unknown as FlowDispute
const windowOf = (ppm: number | null): StatementCompareWindow => ({ valid: ppm !== null, eco_rate_ppm: ppm }) as StatementCompareWindow
const statementOf = (id: number, month: string, income: number, status: string, ppm: number | null): NeteaseStatement =>
  ({ id, month, income_fen: income, status, account_label: '账号 1', platform: 'pe', type: '', op_time: '', compare: { period: windowOf(ppm), natural: windowOf(null) } }) as unknown as NeteaseStatement
const moduleOf = (name: string, diamonds: number, subtotal: number): ModuleRow => ({
  component_id: diamonds,
  name,
  item_id: '',
  diamonds,
  flow_share_bps: 0,
  share_fen: 0,
  return_fen: 0,
  incentive_fen: 0,
  tier: 0,
  subtotal_fen: subtotal,
})
const actualOf = (name: string, subtotal: number, estimated: number): ActualRow => ({
  component_id: subtotal,
  name,
  share_fen: 0,
  return_fen: 0,
  incentive_fen: 0,
  subtotal_fen: subtotal,
  estimated_fen: estimated,
  income_share_bps: 0,
})
const summaryOf = (id: number, month: number, net: number, bank: number | null, mine: number | null): PeriodSummary =>
  ({
    id,
    year: 2026,
    month,
    start_day: `2026-${String(month - 1).padStart(2, '0')}-23`,
    end_day: `2026-${String(month).padStart(2, '0')}-21`,
    settlement_day: 21,
    status: 'partial',
    net_diamonds: net,
    bank_total_fen: bank,
    my_earned_fen: mine,
    progress: { rows: 2, entered: 1, calculated: 1, unverified: 0, accounts: 1, accounts_entered: 1, calculated_at: 1 },
  }) as unknown as PeriodSummary

type DisputeGroup = { batch: string; lines: FlowDispute[] }
const regroup = (g: DisputeGroup, rows: FlowDispute[]): DisputeGroup => ({ ...g, lines: rows })
const value = (s: NeteaseStatement, k: Parameters<typeof statementSortValue>[1]) => statementSortValue(s, k, 'period')

describe('组件明细', () => {
  test('组件名按中文排序规则（拼音）升序；分得按金额降序，没算出来的（待计算）在最后，两个方向都在最后', () => {
    // 齿（chǐ）、方（fāng）、旅（lǚ）、田（tián）、星（xīng）；同名的两行按组件编号、平台
    assert.deepEqual(names(sortRows(recordLines, asc('name'), recordSortValue, recordTie)), [
      '齿轮工坊 pc',
      '齿轮工坊 pe',
      '方块家具 pe',
      '旅行背包 pe',
      '田园厨房 pe',
      '星辉矿业 pe',
    ])
    assert.deepEqual(names(sortRows(recordLines, desc('earned'), recordSortValue, recordTie)), [
      '齿轮工坊 pe',
      '田园厨房 pe',
      '旅行背包 pe',
      '齿轮工坊 pc',
      '星辉矿业 pe',
      '方块家具 pe',
    ])
    assert.deepEqual(names(sortRows(recordLines, asc('earned'), recordSortValue, recordTie)).slice(-2), ['星辉矿业 pe', '方块家具 pe'])
  })
  test('净钻石、账号 · 平台', () => {
    assert.deepEqual(names(sortRows(recordLines, desc('net'), recordSortValue, recordTie)).slice(0, 2), ['齿轮工坊 pe', '田园厨房 pe'])
    const byAccount = sortRows(recordLines, asc('account'), recordSortValue, recordTie).map((l) => rowLabel(l.record))
    assert.deepEqual(byAccount, ['账号 1 · PC', '账号 1 · PE', '账号 2 · PE', '账号 2 · PE', '账号 3 · PE', '账号 3 · PE'])
  })
  test('分成结构不能排，「我的比例」只给只看自己的人；没显示的列不在里面', () => {
    assert.equal(recordColumns({ full: false, drifted: false, own: false, costs: false }).orders, undefined)
    assert.equal(recordColumns({ full: true, drifted: false, own: false, costs: false }).orders, 'desc')
    assert.equal(recordColumns({ full: false, drifted: false, own: false, costs: false }).mine, undefined)
    assert.equal(recordColumns({ full: false, drifted: false, own: true, costs: false }).mine, 'desc')
    assert.equal(recordColumns({ full: false, drifted: false, own: false, costs: false }).name, 'asc')
  })
})

describe('成员分成、本期打款、预估', () => {
  test('应得降序、名字升序；已付看不到的是空值', () => {
    const shares = nov.member_shares
    assert.deepEqual(
      sortRows(shares, desc('earned'), memberShareSortValue, (s) => s.member_id).map((s) => s.member_name),
      ['成员乙', '成员丙', '成员甲', '成员丁'],
    )
    assert.deepEqual(
      sortRows(shares, asc('name'), memberShareSortValue, (s) => s.member_id).map((s) => s.member_name),
      ['成员丙', '成员丁', '成员甲', '成员乙'],
    )
    assert.equal(memberShareSortValue(nth(shares, 0), 'paid'), null)
    assert.equal(shareColumns(false).paid, undefined)
  })
  test('打款状态：没付的在前；本期打款能按当前结余排', () => {
    const shares = [shareOf('甲', 100, 100), shareOf('乙', 200, 50), shareOf('丙', 300, 0)]
    assert.deepEqual(sortRows(shares, asc('status'), memberShareSortValue).map((s) => s.member_name), ['丙', '乙', '甲'])
    const payouts = shares.map((s, i) => ({ share: s, balance: [500, null, -20][i] ?? null }))
    assert.deepEqual(sortRows(payouts, desc('balance'), payoutSortValue).map((l) => l.share.member_name), ['甲', '丙', '乙'])
  })
  test('预估应得：占比只有为正的人有', () => {
    const members = [
      { member_name: '甲', estimated_fen: -5 },
      { member_name: '乙', estimated_fen: 300 },
    ]
    assert.deepEqual(sortRows(members, desc('share'), estimateMemberSortValue).map((m) => m.member_name), ['乙', '甲'])
    assert.equal(estimateMemberSortValue(nth(members, 0), 'share'), null)
  })
})

describe('各账号到账', () => {
  const accountLines: AccountLine[] = nov.accounts.map((row) => ({ row, state: bankState(row), label: rowLabel(row) }))
  test('到账降序，没录的在最后；状态待录入在前', () => {
    assert.deepEqual(
      sortRows(accountLines, desc('bank'), accountSortValue, accountTie).map((l) => l.label),
      ['账号 1 · PE', '账号 2 · PE', '账号 1 · PC', '账号 2 · PC', '账号 3 · PE'],
    )
    assert.equal(nth(sortRows(accountLines, asc('status'), accountSortValue, accountTie), 0).label, '账号 3 · PE')
  })
  test('有扣除项时两种钻石并成一列（按参与分成的排），多税费、共有成本', () => {
    assert.equal(accountColumns(true).total, undefined)
    assert.equal(accountColumns(true).tax, 'desc')
    assert.equal(accountColumns(false).tax, undefined)
  })
})

describe('每日数据、流水检查、争议', () => {
  test('每日：日期、订单', () => {
    const days = [dayOf('2026-11-01', 300, 3), dayOf('2026-11-02', 100, 9), dayOf('2026-11-10', 200, 1)]
    assert.deepEqual(sortRows(days, desc('day'), dailySortValue).map((d) => d.day), ['2026-11-10', '2026-11-02', '2026-11-01'])
    assert.deepEqual(sortRows(days, desc('orders'), dailySortValue).map((d) => d.day), ['2026-11-02', '2026-11-01', '2026-11-10'])
  })
  test('缺失流水：缺的天数、状态（拦计算的在前）、缺失日期按第一段', () => {
    const row = nth(nov.accounts, 0)
    const gaps: GapLine[] = [
      { row, gap: gapOf('乙', 2, ['2026-11-05'], false), state: 'pending' },
      { row, gap: gapOf('甲', 5, ['2026-11-01~2026-11-05'], true), state: 'blocking' },
      { row, gap: gapOf('丙', 1, ['2026-11-09'], false), state: 'vanished' },
    ]
    assert.deepEqual(sortRows(gaps, desc('days'), gapSortValue).map((l) => l.gap.name), ['甲', '乙', '丙'])
    assert.deepEqual(sortRows(gaps, asc('state'), gapSortValue).map((l) => l.gap.name), ['甲', '乙', '丙'])
    assert.deepEqual(sortRows(gaps, desc('dates'), gapSortValue).map((l) => l.gap.name), ['丙', '乙', '甲'])
  })
  test('计算后流水变动：差额；没有变动的是空值', () => {
    const rows = [driftOf('账号 1', -30), driftOf('账号 2', null), driftOf('账号 3', 50)]
    assert.deepEqual(sortRows(rows, desc('diff'), driftSortValue).map((r) => r.account_label), ['账号 3', '账号 1', '账号 2'])
  })
  test('争议关联日：此刻的净钻石；对应的争议按最早那天', () => {
    const row = nth(nov.accounts, 0)
    const links = [
      { row, link: linkOf('2026-11-03', 10, ['2026-11-20']) },
      { row, link: linkOf('2026-11-01', 90, ['2026-11-12', '2026-11-02']) },
    ]
    assert.deepEqual(sortRows(links, desc('net'), linkSortValue).map((l) => l.link.day), ['2026-11-01', '2026-11-03'])
    assert.equal(linkSortValue(nth(links, 1), 'disputes'), '2026-11-02')
  })
  test('流水争议：同一批的几天一组，组跟着组里排在最前的那一天走，组内也排；没排序时原样', () => {
    const groups = [
      { batch: 'a', lines: [disputeOf(1, 'a', '2026-11-01', 10), disputeOf(2, 'a', '2026-11-02', 50)] },
      { batch: 'b', lines: [disputeOf(3, 'b', '2026-11-05', 30)] },
    ]
    const byStored = sortGroups(groups, desc('stored'), (g) => g.lines, regroup, disputeSortValue, (x) => x.id)
    assert.deepEqual(
      byStored.map((g) => g.lines.map((x) => x.id)),
      [[2, 1], [3]],
    )
    const byDay = sortGroups(groups, desc('day'), (g) => g.lines, regroup, disputeSortValue, (x) => x.id)
    assert.deepEqual(
      byDay.map((g) => g.batch),
      ['b', 'a'],
    )
    assert.equal(nth(sortGroups(groups, null, (g) => g.lines, regroup, disputeSortValue), 0), groups[0])
  })
})

describe('网易结算单、收益预估、结算期列表', () => {
  const statements = [statementOf(1, '2026-10', 500, 'pay_success', 300_000), statementOf(2, '2026-11', 900, 'init', null), statementOf(3, '2026-09', 100, 'pay_fail', 280_000)]
  test('税前降序、月份降序；生态费率按这一页的时间窗（反推不出的在最后）；状态失败的在前', () => {
    assert.deepEqual(sortRows(statements, desc('income'), value).map((s) => s.id), [2, 1, 3])
    assert.deepEqual(sortRows(statements, desc('month'), value).map((s) => s.id), [2, 1, 3])
    assert.deepEqual(sortRows(statements, desc('ecoRate'), value).map((s) => s.id), [1, 3, 2])
    assert.deepEqual(sortRows(statements, asc('status'), value).map((s) => s.id), [3, 2, 1])
    assert.equal(value(nth(statements, 0), 'opTime'), null)
  })
  test('模组收益明细、实际收益模组小结', () => {
    const modules = [moduleOf('甲', 300, 10), moduleOf('乙', 100, 90)]
    assert.deepEqual(sortRows(modules, desc('subtotal'), moduleSortValue).map((r) => r.name), ['乙', '甲'])
    assert.deepEqual(sortRows(modules, desc('flow'), moduleSortValue).map((r) => r.name), ['甲', '乙'])
    assert.deepEqual(sortRows([actualOf('甲', 100, 50), actualOf('乙', 200, 300)], desc('diff'), actualSortValue).map((r) => r.name), ['甲', '乙'])
  })
  test('结算期列表：金额能看全部的是到账，只看自己的是自己的应得；年月降序', () => {
    const periods = [summaryOf(1, 9, 50, 300, 10), summaryOf(2, 10, 80, 100, 90), summaryOf(3, 11, 20, null, null)]
    const ctx = { all: true, today: '2026-11-25' }
    assert.deepEqual(sortRows(periods, desc('amount'), (x, k) => periodSortValue(x, k, ctx), (x) => x.id).map((x) => x.id), [1, 2, 3])
    assert.deepEqual(sortRows(periods, desc('amount'), (x, k) => periodSortValue(x, k, { ...ctx, all: false }), (x) => x.id).map((x) => x.id), [2, 1, 3])
    assert.deepEqual(sortRows(periods, desc('period'), (x, k) => periodSortValue(x, k, ctx), (x) => x.id).map((x) => x.id), [3, 2, 1])
  })
})
