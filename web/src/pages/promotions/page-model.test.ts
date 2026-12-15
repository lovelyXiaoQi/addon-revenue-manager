import assert from 'node:assert/strict'
import { test } from 'node:test'

import type { MaterialSummary, PromotionApplication, PromotionOperation, ScheduleSlot } from '../../types/promotions.ts'
import { tabCounts } from './page-model.ts'

const now = 1_800_000_000
const op: PromotionOperation = {
  id: 'a', automatic: false, account_id: 1, component_id: 1, item_id: '4600000000000000001', item_name: '作品', version: 1,
  start_time: now + 86400 * 14, state: 'done', reason: '', attempt: 1, application_id: 'x', receipt_conflict: false,
  release_at: 0, expires_at: 0, created_at: now, updated_at: now, sent_at: now,
}
const slot: ScheduleSlot = {
  component_id: 1, version: 1, execution_week: now, ordinal: 1, start_time: now + 86400 * 14, run_at: now - 600, end_at: now + 600,
  state: 'failed', reason: '', operation_id: 'old', item_name: '作品', retryable: true,
}
const material: MaterialSummary = {
  component_id: 1, item_id: '4600000000000000001', name: '作品', version: 1, updated_at: now, mode: 'rotate', week_scope: 'every',
  valid_from: '', valid_until: '', has_image: true, base_ready: true, ready_weeks: [], weeks: [], missing: [],
}
const record: PromotionApplication = {
  application_id: 'r1', platform: 'pe', item_id: '4600000000000000001', item_name: '作品', position_id: '6', position_name: 'resourcecenter',
  start_time: now, apply_time: now, status: 'to_modify',
}

test('排期与申请的数和角标同口径：等二次确认（含过期）、结果不明，加上还能重试的未提交时段', () => {
  const operations = [op, { ...op, id: 'b', state: 'confirm' as const, expires_at: now - 1 }, { ...op, id: 'c', state: 'unknown' as const },
    { ...op, id: 'd', state: 'uploading' as const }, { ...op, id: 'e', state: 'failed' as const }]
  const slots = [slot, { ...slot, ordinal: 2, end_at: now }, { ...slot, ordinal: 3, sent_at: now }, { ...slot, ordinal: 4, retryable: false },
    { ...slot, ordinal: 5, operation_id: '' }, { ...slot, ordinal: 6, state: 'scheduled' as const }]
  assert.equal(tabCounts({ operations, slots, now }).preview, 3)
  assert.equal(tabCounts({ operations: [], now }).preview, 0)
  assert.equal(tabCounts({ now }).preview, null)
})

test('申请记录数网易待更正的条数，两端都算；读不到时不显示数字', () => {
  const rows = [record, { ...record, application_id: 'r2', platform: 'pc' as const }, { ...record, application_id: 'r3', status: 'reviewing' }]
  assert.equal(tabCounts({ applications: rows, now }).records, 2)
  assert.equal(tabCounts({ now }).records, null)
})

test('组件与素材数受限或参与中待补的组件，同一件只算一次，不参与的缺项不算', () => {
  const items = [
    { item_id: '4600000000000000001', item_name: '甲', status: 'online', reject_reason: '评分数量不足' },
    { item_id: '4600000000000000002', item_name: '乙', status: 'online', reject_reason: '' },
  ]
  const library = [
    { ...material, missing: ['缺宣传图'] },
    { ...material, component_id: 2, item_id: '4600000000000000002', missing: ['宣传图未确认'] },
    { ...material, component_id: 3, item_id: '4600000000000000003', mode: 'off' as const, missing: ['缺宣传图'] },
    { ...material, component_id: 4, item_id: '', missing: ['缺模组特色'] },
  ]
  assert.equal(tabCounts({ items, library, now }).items, 3)
  assert.equal(tabCounts({ items, now }).items, 1)
  assert.equal(tabCounts({ library: [material], now }).items, 0)
  assert.equal(tabCounts({ now }).items, null)
})
