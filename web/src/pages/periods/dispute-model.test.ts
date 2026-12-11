import assert from 'node:assert/strict'
import { test } from 'node:test'

import type { FlowDispute, MovedDay } from '@/types/flow'

import {
  DISPUTE_KIND_LABEL,
  batchLinkedDays,
  changeMarks,
  changedDisputes,
  disputeGroups,
  disputesByPeriod,
  disputesLink,
  groupDaysText,
  groupSelection,
  keepBlock,
  keepListed,
  mergeCurrent,
  movedAmountText,
  pullEntries,
  pullTargets,
  movedText,
  periodDisputedDays,
  resolvePlan,
  toggleGroup,
} from './dispute-model.ts'

const totals = (orders: number, net: number) => ({ order_count: orders, refund_count: 0, gross_diamonds: net, refund_diamonds: 0, net_diamonds: net })

/** 齿轮工坊那一批少的 6 单记到了 12-01（2026-12 期）。 */
const MOVED: MovedDay = {
  component_id: 1,
  name: '齿轮工坊',
  item_id: '4620358102664791375',
  platform: 'pe',
  day: '2026-12-01',
  period: '2026-12',
  old_orders: 240,
  new_orders: 246,
  old_net_diamonds: 81_600,
  new_net_diamonds: 83_640,
}

const dispute = (id: number, day: string, batch: string, stored: [number, number], upstream: [number, number], version = 1): FlowDispute => ({
  id,
  component_id: 1,
  component_name: '齿轮工坊',
  item_id: '4620358102664791375',
  account_id: 1,
  account_label: '账号 1',
  platform: 'pe',
  day,
  kind: 'shrunk',
  batch,
  version,
  stored_missing: false,
  stored: totals(...stored),
  stored_fetched_at: 0,
  upstream: totals(...upstream),
  upstream_fetched_at: 0,
  first_seen_at: 0,
  last_seen_at: 0,
  resolution: null,
  resolved_by: null,
  resolved_by_name: null,
  resolved_by_deleted: false,
  resolved_at: null,
  linked_days: batch === 'a' ? [MOVED] : [],
})

// 接口的顺序（账号、平台、组件、日期）：11-03 单独一次拉取，11-14、11-15 同一次
const list = [
  dispute(2, '2026-11-03', 'b', [6, 1980], [5, 1650]),
  dispute(3, '2026-11-14', 'a', [268, 91_120], [265, 90_100]),
  dispute(4, '2026-11-15', 'a', [253, 86_020], [250, 85_000]),
]

test('种类是短词', () => {
  assert.deepEqual(Object.values(DISPUTE_KIND_LABEL), ['开头零单', '整段为空', '单数变少', '相邻日不可信'])
})

test('相邻日不可信的只能采用上游的：选中的里有它时「保留库里的」不能用，给出原因；采用上游的照常，改前是库里没有', () => {
  const untrusted: FlowDispute = { ...dispute(9, '2026-11-21', 'u', [0, 0], [2, 600]), kind: 'untrusted', stored_missing: true }
  const withIt = [...list, untrusted]
  assert.equal(keepBlock(withIt, [2, 3]), null)
  assert.equal(keepBlock(withIt, [3, 9]), '相邻日不可信 1 天，只能采用上游的')
  assert.equal(keepBlock(withIt, new Set([9])), '相邻日不可信 1 天，只能采用上游的')
  const plan = resolvePlan(withIt, [9], 'accept')
  assert.deepEqual(plan.changes.map((c) => [c.dispute.stored_missing, c.before.orders, c.after.orders]), [[true, 0, 2]])
  assert.equal(plan.consequence, '这 1 天的流水将改成上游的值，净钻石 +600，结算期按新值判断拉全和计算。')
})

test('同一批的排在一起成一组，组的先后按第一天出现的位置；组的日子写头尾', () => {
  const groups = disputeGroups(list)
  assert.deepEqual(
    groups.map((g) => [g.batch, g.lines.map((d) => d.id)]),
    [
      ['b', [2]],
      ['a', [3, 4]],
    ],
  )
  assert.equal(groupDaysText(groups[1] ?? { batch: '', lines: [] }, 2026), '11-14 至 11-15')
  assert.equal(groupDaysText(groups[0] ?? { batch: '', lines: [] }, 2025), '2026-11-03')
})

test('整组勾选：全选、选了一部分、没选；整组再点一次去掉；刷新后不在列表里的去掉', () => {
  const [, group] = disputeGroups(list)
  assert.ok(group)
  assert.equal(groupSelection(group, new Set([3])), 'some')
  const all = toggleGroup(group, new Set([3]))
  assert.deepEqual([...all].toSorted(), [3, 4])
  assert.equal(groupSelection(group, all), 'all')
  assert.deepEqual([...toggleGroup(group, all)], [])
  assert.deepEqual([...keepListed(new Set([2, 3, 99]), list)], [2, 3])
})

test('保留库里的：一句后果，没有改写的日子', () => {
  const plan = resolvePlan(list, [2], 'keep')
  assert.deepEqual([plan.title, plan.confirm, plan.danger, plan.changes.length, plan.ids, plan.linked], ['保留库里的 1 天', '保留库里的', false, 0, [2], []])
  assert.deepEqual(plan.seen, [{ id: 2, version: 1 }])
  assert.equal(plan.consequence, '这 1 天按库里的值算拉全，上游再给同样的值不再报。')
})

test('采用上游的：列出改写的日子和前后值；整组选了不提醒，只选了一组里的一部分要写出没选的天数', () => {
  const whole = resolvePlan(list, [3, 4], 'accept')
  assert.equal(whole.title, '采用上游的 2 天')
  assert.equal(whole.consequence, '这 2 天的流水将改成上游的值，净钻石 -2,040，结算期按新值判断拉全和计算。')
  assert.deepEqual(
    whole.changes.map((c) => [c.dispute.day, c.before.orders, c.after.orders, c.before.net, c.after.net]),
    [
      ['2026-11-14', 268, 265, 91_120, 90_100],
      ['2026-11-15', 253, 250, 86_020, 85_000],
    ],
  )
  assert.equal(whole.danger, true)
  // 带上看到的每一条的版本；这一批的关联日一并列出（去重）
  assert.deepEqual(whole.seen, [
    { id: 3, version: 1 },
    { id: 4, version: 1 },
  ])
  assert.deepEqual(whole.linked, [MOVED])
  assert.equal(movedText(MOVED), '多 6 单')
  assert.equal(movedAmountText(MOVED), '多 6 单 · 净钻石 +2,040')
  assert.deepEqual(batchLinkedDays(list), [MOVED])
  const part = resolvePlan(list, [3], 'accept')
  assert.match(part.consequence, /同一批另有 1 天未选，跨日挪动的订单会重复计入。$/)
  // 不在列表里的编号不算
  assert.deepEqual(resolvePlan(list, [3, 99], 'accept').ids, [3])
})

const disputedRow = (days: number) => ({ coverage: { disputed_days: days } as never })

test('详情里一共几天争议：各行相加', () => {
  const row = disputedRow
  assert.equal(periodDisputedDays({ accounts: [row(3), row(1)] as never }), 4)
})

test('流水页的入口：按所在的结算期数天数，新的结算期在前；找不到结算期的不算', () => {
  const periods = [
    { id: 3, year: 2026, month: 11, start_day: '2026-10-23', end_day: '2026-11-21' },
    { id: 4, year: 2026, month: 12, start_day: '2026-11-22', end_day: '2026-12-22' },
  ]
  assert.deepEqual(disputesByPeriod([{ day: '2026-11-03' }, { day: '2026-11-25' }, { day: '2026-11-14' }, { day: '2025-01-01' }], periods), [
    { period: { id: 4, year: 2026, month: 12 }, days: 1 },
    { period: { id: 3, year: 2026, month: 11 }, days: 2 },
  ])
  assert.equal(disputesLink(3), '/periods/3?disputes=1')
})

test('dispute_changed 之后：此刻版本不一样的、预览时没有的标成变了；了结了的从表里去掉，别的不动', () => {
  const seen = [
    { id: 3, version: 1 },
    { id: 4, version: 1 },
  ]
  const now3 = dispute(3, '2026-11-14', 'a', [268, 91_120], [264, 89_760], 2)
  const now5 = dispute(5, '2026-11-16', 'a', [240, 81_600], [239, 81_260])
  assert.deepEqual([...changedDisputes(seen, [now3, now5])], [3, 5])
  assert.deepEqual([...changedDisputes(seen, [])], [])
  // 4 已经了结：去掉；3 换成此刻的；5 是新的；2 没选，不动
  assert.deepEqual(
    mergeCurrent(list, seen, [now3, now5]).map((d) => [d.id, d.version, d.upstream.order_count]),
    [
      [2, 1, 5],
      [3, 2, 264],
      [5, 1, 239],
    ],
  )
  assert.deepEqual(mergeCurrent(list, seen, []).map((d) => d.id), [2])
})

test('dispute_changed 之后变的是什么：候选值、关联日、两样都变；预览时没有的、看不出的写「已变化」；版本没变的不标', () => {
  const seen = [
    { id: 3, version: 1 },
    { id: 4, version: 1 },
    { id: 2, version: 1 },
  ]
  const grown = { ...MOVED, new_orders: 248, new_net_diamonds: 84_320 }
  const links = { ...dispute(3, '2026-11-14', 'a', [268, 91_120], [265, 90_100], 2), linked_days: [grown] }
  const both = { ...dispute(4, '2026-11-15', 'a', [253, 86_020], [249, 84_660], 2), linked_days: [grown] }
  const candidate = dispute(2, '2026-11-03', 'b', [6, 1980], [4, 1320], 2)
  const fresh = dispute(7, '2026-11-16', 'a', [240, 81_600], [239, 81_260])
  const marks = changeMarks(list, seen, [links, both, candidate, fresh])
  assert.deepEqual(Object.fromEntries(marks), { 3: '关联日已变化', 4: '候选值、关联日已变化', 2: '候选值已变化', 7: '已变化' })
  // 关联日不再是（空了）也算关联日变了；版本没变的不标
  const gone = { ...dispute(3, '2026-11-14', 'a', [268, 91_120], [265, 90_100], 2), linked_days: [] }
  assert.deepEqual(Object.fromEntries(changeMarks(list, seen, [gone, dispute(4, '2026-11-15', 'a', [253, 86_020], [250, 85_000])])), { 3: '关联日已变化' })
})

test('保留被 keep_needs_pull 拦下时选中的「组件 × 平台」：去重取最早的一天、按出现的先后；名字退回作品 ID', () => {
  const other = { ...dispute(9, '2026-11-05', 'c', [3, 990], [2, 660]), component_id: 7, component_name: '', item_id: '4620993018475629104', platform: 'pc' as const }
  const all = [...list, other]
  assert.deepEqual(pullTargets(all, [4, 3, 9]), [
    { componentId: 1, name: '齿轮工坊', accountId: 1, platform: 'pe', day: '2026-11-14' },
    { componentId: 7, name: '4620993018475629104', accountId: 1, platform: 'pc', day: '2026-11-05' },
  ])
  assert.deepEqual(pullTargets(all, [99]), [])
})

const active = () => true
/** 示例的今天 2026-12-07、回补 35 天：立即拉取拉 11-03 到 12-07。 */
const WINDOW = { backfillDays: 35, today: '2026-12-07' }
const t = (platform: 'pe' | 'pc', day: string) => ({ componentId: 1, name: '齿轮工坊', accountId: 1, platform, day })

test('拉取的入口：窗口之内给立即拉取（一个组件一个）；已消失的给补拉（争议日的后一天到消失那天，最多 120 天）；账号停用、跳过拉取、拿不准的不给', () => {
  const listed = { skip_sync: false, missing_since: null }
  const both = () => [{ platform: 'pe' as const, ...listed }, { platform: 'pc' as const, ...listed }]
  // 两个平台都还在列表里、都在回补窗口之内（2026-12-07 往前 35 天从 11-03 起）：只给一个立即拉取
  assert.deepEqual(pullEntries([t('pe', '2026-11-14'), t('pc', '2026-11-03')], both, active, WINDOW), [{ kind: 'pull', componentId: 1, name: '齿轮工坊' }])
  // 电脑版 2026-11-15 消失：补拉 11-02 到 11-15；手机版照样立即拉取
  const gone = 1_794_672_000 // 2026-11-15 00:00 北京时间
  const mixed = () => [{ platform: 'pe' as const, ...listed }, { platform: 'pc' as const, skip_sync: false, missing_since: gone }]
  const entries = pullEntries([t('pc', '2026-11-01'), t('pe', '2026-11-14')], mixed, active, WINDOW)
  assert.deepEqual(entries[0], { kind: 'vanished', componentId: 1, name: '齿轮工坊', platform: 'pc', from: '2026-11-02', to: '2026-11-15' })
  assert.deepEqual(entries[1], { kind: 'pull', componentId: 1, name: '齿轮工坊' })
  // 争议日就是消失那天：只补拉那一天；太早的争议日：补拉最多 120 天、到消失那天为止
  assert.deepEqual(pullEntries([t('pc', '2026-11-15')], mixed, active, WINDOW)[0], { kind: 'vanished', componentId: 1, name: '齿轮工坊', platform: 'pc', from: '2026-11-15', to: '2026-11-15' })
  assert.deepEqual(pullEntries([t('pc', '2026-01-01')], mixed, active, WINDOW)[0], {
    kind: 'vanished',
    componentId: 1,
    name: '齿轮工坊',
    platform: 'pc',
    from: '2026-07-19',
    to: '2026-11-15',
  })
  // 跳过拉取、账号停用、不知道账号启没启用、平台信息没拿到、平台对不上：都不给
  assert.deepEqual(pullEntries([t('pe', '2026-11-14')], () => [{ platform: 'pe', skip_sync: true, missing_since: null }], active, WINDOW), [])
  assert.deepEqual(pullEntries([t('pe', '2026-11-14')], both, () => false, WINDOW), [])
  assert.deepEqual(pullEntries([t('pe', '2026-11-14')], both, () => undefined, WINDOW), [])
  assert.deepEqual(pullEntries([t('pe', '2026-11-14')], () => undefined, active, WINDOW), [])
  assert.deepEqual(pullEntries([t('pc', '2026-11-14')], () => [{ platform: 'pe', ...listed }], active, WINDOW), [])
})

/** 只有手机版、还在作品列表里。 */
const peListed = () => [{ platform: 'pe' as const, skip_sync: false, missing_since: null }]

test('争议日在回补窗口之外：立即拉取拉完也不够，给「重新拉取这一期」（整张表一个）；回补天数拿不到时一律这样', () => {
  // 窗口从 11-03 起：11-02 在窗口之外
  assert.deepEqual(pullEntries([t('pe', '2026-11-02')], peListed, active, WINDOW), [{ kind: 'period' }])
  assert.deepEqual(pullEntries([t('pe', '2026-11-03')], peListed, active, WINDOW), [{ kind: 'pull', componentId: 1, name: '齿轮工坊' }])
  // 两个组件都在窗口之外：只给一个「重新拉取这一期」
  const other = { ...t('pe', '2026-10-25'), componentId: 7, name: '像素画框' }
  assert.deepEqual(pullEntries([t('pe', '2026-10-30'), other], peListed, active, WINDOW), [{ kind: 'period' }])
  // 一个在窗口之内、一个在窗口之外：各给各的
  assert.deepEqual(pullEntries([t('pe', '2026-11-20'), other], peListed, active, WINDOW), [{ kind: 'pull', componentId: 1, name: '齿轮工坊' }, { kind: 'period' }])
  // 回补天数拿不到
  assert.deepEqual(pullEntries([t('pe', '2026-12-06')], peListed, active, { backfillDays: null, today: '2026-12-07' }), [{ kind: 'period' }])
})
