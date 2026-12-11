import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { AccountRow, PeriodConfirm, RecordRow } from '@/types/periods'

import { confirmRangesText, confirmSignature, confirmView, linkDisputesText, listingWhere } from './confirm-model.ts'

/** 结算期详情里用得到的部分：账号 1 · PE 下方块家具缺两天、齿轮工坊 11-14 有争议、12-01 是关联日。 */
const LINK = {
  batch: 'b1',
  component_id: 1,
  name: '齿轮工坊',
  item_id: '4620358102664791375',
  platform: 'pe' as const,
  day: '2026-12-01',
  period: '2026-12',
  old_orders: 240,
  new_orders: 246,
  old_net_diamonds: 81_600,
  new_net_diamonds: 83_640,
  disputes: [
    { id: 3, version: 1, day: '2026-11-14', period: '2026-11' },
    { id: 4, version: 1, day: '2026-11-15', period: '2026-11' },
  ],
}

const ROW = {
  account_id: 1,
  account_label: '账号 1',
  platform: 'pe',
  item_list_complete_at: 1_796_000_000,
  coverage: {
    gaps: [{ component_id: 5, name: '方块家具', item_id: '4620884410293857761', vanished: false, blocking: true, missing_days: 2, ranges: ['2026-11-20~2026-11-21'] }],
    disputes: [
      { id: 3, component_id: 1, name: '齿轮工坊', item_id: '4620358102664791375', day: '2026-11-14', kind: 'shrunk', batch: 'b1', stored_missing: false, stored_orders: 268, upstream_orders: 265, stored_net_diamonds: 0, upstream_net_diamonds: 0, version: 1, upstream_fetched_at: 0, linked_days: [] },
    ],
    links: [LINK],
  },
} as unknown as AccountRow

const RECORD = { component_id: 7, platform: 'pe', account_label: '账号 1', name: '像素画框', item_id: '4620993018475629104' } as unknown as RecordRow

const DETAIL = { accounts: [ROW], records: [RECORD] }

const CONFIRM: PeriodConfirm = {
  empty: false,
  gaps: [{ component_id: 5, platform: 'pe', ranges: ['2026-11-20~2026-11-21'] }],
  disputes: [{ id: 3, version: 1 }],
  links: [
    {
      batch: 'b1',
      component_id: 1,
      platform: 'pe',
      day: '2026-12-01',
      old_orders: 240,
      new_orders: 246,
      old_net_diamonds: 81_600,
      new_net_diamonds: 83_640,
      disputes: [
        { id: 3, version: 1 },
        { id: 4, version: 1 },
      ],
    },
  ],
  unfinished_days: 0,
  item_lists: [{ account_id: 1, platform: 'pe' }],
}

describe('计算对话框照待确认内容画', () => {
  test('每一项配上名字：账号 · 平台、组件、争议是哪天、关联日多了几单；没有上一份时不标', () => {
    const view = confirmView(CONFIRM, DETAIL)
    assert.deepEqual(
      view.gaps.map((g) => [g.where.label, g.where.name, g.ranges, g.mark]),
      [['账号 1 · PE', '方块家具', ['2026-11-20~2026-11-21'], null]],
    )
    assert.deepEqual(
      view.disputes.map((d) => [d.where.label, d.where.name, d.dispute?.day, d.mark]),
      [['账号 1 · PE', '齿轮工坊', '2026-11-14', null]],
    )
    // 关联日多出来的量用待确认内容里的（看到的和提交的是同一份）
    assert.deepEqual(
      view.links.map((k) => [k.where.label, k.day, k.entry.new_orders - k.entry.old_orders, k.entry.new_net_diamonds - k.entry.old_net_diamonds, k.link?.batch, k.mark]),
      [['账号 1 · PE', '2026-12-01', 6, 2_040, 'b1', null]],
    )
    assert.deepEqual(view.itemLists.map((l) => [l.label, l.complete_at]), [['账号 1 · PE', 1_796_000_000]])
    assert.deepEqual([view.unfinished, view.removed], [{ days: 0, changed: false }, 0])
  })

  test('名字找不到时：组件明细里有的用它；都没有的写编号；争议不在详情里（各行最多列 50 条）时只有编号', () => {
    assert.deepEqual(listingWhere(DETAIL, 7, 'pe'), { label: '账号 1 · PE', name: '像素画框', item_id: '4620993018475629104' })
    assert.deepEqual(listingWhere(DETAIL, 99, 'pc'), { label: 'PC', name: '组件 99', item_id: '' })
    const view = confirmView({ ...CONFIRM, disputes: [{ id: 42, version: 1 }] }, DETAIL)
    assert.deepEqual(view.disputes.map((d) => [d.where.name, d.dispute]), [['争议 #42', null]])
  })

  test('confirm_stale 之后：新增的、变了的（同一项内容不一样）标出来，少了几项数出来，还没到的天数变了也标', () => {
    const previous: PeriodConfirm = {
      ...CONFIRM,
      gaps: [{ component_id: 5, platform: 'pe', ranges: ['2026-11-20'] }],
      disputes: [
        { id: 3, version: 1 },
        { id: 4, version: 1 },
      ],
      links: [],
      unfinished_days: 3,
    }
    const now: PeriodConfirm = { ...CONFIRM, disputes: [{ id: 3, version: 2 }] }
    const view = confirmView(now, DETAIL, previous)
    assert.deepEqual(view.gaps.map((g) => g.mark), ['changed'])
    assert.deepEqual(view.disputes.map((d) => d.mark), ['changed'])
    assert.deepEqual(view.links.map((k) => k.mark), ['new'])
    assert.deepEqual(view.itemLists.map((l) => l.mark), [null])
    assert.deepEqual([view.unfinished, view.removed], [{ days: 0, changed: true }, 1])
  })

  test('confirm_stale 之后：同一个关联日的量变了、所属争议的版本变了都标「变了」', () => {
    const link = CONFIRM.links[0]
    assert.ok(link)
    const grown: PeriodConfirm = { ...CONFIRM, links: [{ ...link, new_orders: 248, new_net_diamonds: 84_320 }] }
    assert.deepEqual(confirmView(grown, DETAIL, CONFIRM).links.map((k) => k.mark), ['changed'])
    const bumped: PeriodConfirm = { ...CONFIRM, links: [{ ...link, disputes: [{ id: 3, version: 2 }, { id: 4, version: 1 }] }] }
    assert.deepEqual(confirmView(bumped, DETAIL, CONFIRM).links.map((k) => k.mark), ['changed'])
    // 争议的先后不算变化
    const reordered: PeriodConfirm = { ...CONFIRM, links: [{ ...link, disputes: [...link.disputes].toReversed() }] }
    assert.deepEqual(confirmView(reordered, DETAIL, CONFIRM).links.map((k) => k.mark), [null])
  })

  test('指纹：同一份不论顺序一样；版本、日子、天数变了就不一样（勾选框跟着复位）', () => {
    const shuffled: PeriodConfirm = { ...CONFIRM, empty: true, disputes: [...CONFIRM.disputes].toReversed() }
    assert.equal(confirmSignature(shuffled), confirmSignature(CONFIRM))
    assert.notEqual(confirmSignature({ ...CONFIRM, disputes: [{ id: 3, version: 2 }] }), confirmSignature(CONFIRM))
    assert.notEqual(confirmSignature({ ...CONFIRM, unfinished_days: 1 }), confirmSignature(CONFIRM))
    const link = CONFIRM.links[0]
    assert.ok(link)
    // 关联日的量、所属争议的版本变了也不一样
    assert.notEqual(confirmSignature({ ...CONFIRM, links: [{ ...link, new_net_diamonds: 1 }] }), confirmSignature(CONFIRM))
    assert.notEqual(confirmSignature({ ...CONFIRM, links: [{ ...link, disputes: [{ id: 3, version: 9 }] }] }), confirmSignature(CONFIRM))
  })

  test('日子的写法：缺口段多时只写前几段；关联日对应的争议同一期只写日子，别的期带期名', () => {
    assert.equal(confirmRangesText(['2026-11-20~2026-11-21', '2026-11-25'], 2026), '11-20 至 11-21、11-25')
    assert.equal(confirmRangesText(['2026-11-01', '2026-11-03', '2026-11-05', '2026-11-07', '2026-11-09'], 2026), '11-01、11-03、11-05、11-07 等 5 段')
    assert.equal(linkDisputesText(LINK, '2026-12', 2026), '2026-11 期 11-14、11-15')
    assert.equal(linkDisputesText(LINK, '2026-11', 2026), '11-14、11-15')
  })
})
