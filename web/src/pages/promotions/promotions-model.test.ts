import assert from 'node:assert/strict'
import { test } from 'node:test'

import { startOfDay } from '../../lib/bjtime.ts'
import type { PromotionApplication, PromotionSnapshot, PromotionWeek } from '../../types/promotions.ts'
import { componentRows, filterComponents } from './component-model.ts'
import { applicationStatus, daySpan, displayPeriod, filterApplications, itemsWithWeeks, itemStatus, weekStatus } from './promotions-model.ts'

const start = startOfDay('2026-12-28')
const row: PromotionApplication = {
  application_id: 'abc123', platform: 'pe', item_id: '4600000000000000001', item_name: '海岛',
  position_id: '6', position_name: 'resourcecenter', start_time: start, apply_time: start - 100, status: 'ready',
}

test('北京时间的跨年展示周和展示状态按周一零时切换，特殊档期只显示起点', () => {
  assert.equal(daySpan(start), '2026-12-28 至 2027-01-03')
  assert.equal(displayPeriod({ ...row, position_id: '12' }), '2026-12-28 起')
  assert.equal(applicationStatus(row, start - 1).label, '待上线')
  assert.equal(applicationStatus(row, start).label, '展示中')
  assert.equal(applicationStatus(row, start + 604800).label, '展示完成')
  assert.equal(applicationStatus({ ...row, status: 'accept' }, start).label, '审核中')
  assert.equal(applicationStatus({ ...row, status: 'unselected' }, start).label, '替补')
  assert.equal(applicationStatus({ ...row, status: 'unselected' }, start + 604800).label, '未入选')
  assert.deepEqual(applicationStatus({ ...row, status: 'unknown' }, start), { label: '未识别 · unknown', tone: 'warn' })
  assert.deepEqual(applicationStatus({ ...row, status: '' }, start), { label: '未识别', tone: 'warn' })
})

test('展示周许可、资源中心位置、协议和名额分别判断，读不出来的写清是什么读不出来', () => {
  const wk: PromotionWeek = { start_time: start, permit: true, reason: '', recent_records: true, used: 1, remaining: 4 }
  const view: Pick<PromotionSnapshot, 'agreement_required' | 'resource_position'> = { agreement_required: false, resource_position: true }
  assert.deepEqual(weekStatus(view, wk), { label: '可申请', tone: 'ok' })
  assert.deepEqual(weekStatus(view, { ...wk, permit: false }), { label: '不可申请', tone: 'neutral' })
  assert.equal(weekStatus(view, { ...wk, remaining: 0 }).label, '名额已用完')
  assert.deepEqual(weekStatus(view, { ...wk, remaining: null }), { label: '余量未知', tone: 'warn' })
  assert.deepEqual(weekStatus({ ...view, agreement_required: null }, wk), { label: '协议未知', tone: 'warn' })
  assert.equal(weekStatus({ ...view, agreement_required: null }, { ...wk, remaining: null }).label, '协议未知')
  assert.equal(weekStatus({ ...view, agreement_required: true }, wk).label, '待确认协议')
  assert.equal(weekStatus({ ...view, resource_position: false }, wk).label, '未找到申请位')
  for (const w of [wk, { ...wk, permit: false }, { ...wk, remaining: null }, { ...wk, remaining: 0 }]) {
    assert.notEqual(weekStatus(view, w).label, '待核实')
  }
})

test('按平台、展示周、申请编号、位置、状态与完整作品 ID 筛选记录', () => {
  const pc: PromotionApplication = { ...row, platform: 'pc', application_id: 'def', status: 'reject', position_name: 'componentcenter' }
  const rows = [row, pc, { ...row, application_id: 'old', start_time: start - 604800 }]
  assert.deepEqual(filterApplications(rows, start, 'pe', '４６００００００００００００００００１', start), [row])
  assert.deepEqual(filterApplications(rows, null, 'pc', '审核未通过', start), [pc])
  assert.deepEqual(filterApplications(rows, null, 'all', 'ABC 123', start), [row])
  assert.deepEqual(filterApplications(rows, start, 'all', '资源中心', start), [row])
  assert.deepEqual(filterApplications(rows, start, 'pc', '海岛', start), [pc])
  assert.deepEqual(filterApplications(rows, start, 'pe', '未通过', start), [])
})

test('同名的已上架组件也可能受限，可以按限制原因筛选', () => {
  const a = { item_id: '101', item_name: '同名', status: 'online', reject_reason: '' }
  const b = { ...a, item_id: '102', reject_reason: '评分数量不足' }
  assert.equal(itemStatus(b).label, '受限')
  assert.deepEqual(itemStatus(a), { label: '可申请', tone: 'ok' })
  const rows = componentRows([a, b], undefined)
  assert.deepEqual(filterComponents(rows, 'eligible', '同名').map((r) => r.item), [a])
  assert.deepEqual(filterComponents(rows, 'all', '评分').map((r) => r.item), [b])
  assert.deepEqual(filterComponents(rows, 'blocked', '１０２').map((r) => r.item), [b])
})

test('只标出开放展示周内同一手机版作品的申请，多个申请号标一次', () => {
  const a = { item_id: row.item_id, item_name: row.item_name, status: 'online', reject_reason: '' }
  const b = { ...a, item_id: '4600000000000000002' }
  const items = itemsWithWeeks({
    items: [a, b],
    weeks: [{ start_time: start, permit: true, reason: '', recent_records: null, used: 3, remaining: 2 }],
    applications: [row, { ...row, application_id: 'repeat' }, { ...row, platform: 'pc', item_id: b.item_id }, { ...row, start_time: start - 604800 }],
  })
  assert.deepEqual(items, [{ ...a, appliedWeeks: '2026-12-28' }, b])
  assert.deepEqual(filterComponents(componentRows(items, undefined), 'all', '2026-12-28').map((r) => r.item), [items[0]])
})

test('记录页能只看网易要求更正的记录', () => {
  const fix = { ...row, application_id: 'fix', status: 'to_modify' }
  const rows = [row, fix, { ...fix, application_id: 'fix-pc', platform: 'pc' as const }]
  assert.deepEqual(filterApplications(rows, null, 'all', '', start, 'to_modify').map((r) => r.application_id), ['fix', 'fix-pc'])
  assert.deepEqual(filterApplications(rows, null, 'pe', '', start, 'to_modify').map((r) => r.application_id), ['fix'])
  assert.equal(filterApplications(rows, null, 'all', '', start).length, 3)
  assert.equal(applicationStatus(fix, start).label, '待更正')
})
