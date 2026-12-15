/*
 * 示例的假服务端：总览里推广位停下来等人的五类（同 internal/pending 的 Promotions 与 routes_overview.go 的挑人，提交 afc3c5b）。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { PromotionApplication, PromotionOperation, ScheduleSlot } from '@/types/promotions'

import { promotionsBadge } from '../components/app/todo-model.ts'
import { dayOf, startOfDay, weekdayOf } from '../lib/bjtime.ts'
import { PROMOTION_KINDS, buildPromotionTodos, promotionDemo, type DemoItem, type PromotionSource } from './promotion-todos.ts'

const NOW = 1_796_620_200
const ACCOUNTS = [{ id: 1, label: '青岚工坊' }, { id: 2, label: '栖云工作室' }]
const items = (id: number): DemoItem[] =>
  Array.from({ length: id === 1 ? 10 : 2 }, (_, i) => ({ component_id: id * 100 + i, item_id: '46000000000000000' + id + i, item_name: `示例作品 ${id}-${i}` }))

const record = (patch: Partial<PromotionApplication>): PromotionApplication => ({
  application_id: 'a', platform: 'pe', item_id: '4600000000000000010', item_name: '示例作品 1-0', position_id: '6',
  position_name: 'resourcecenter', start_time: NOW + 604_800, apply_time: NOW - 86_400, status: 'reviewing', ...patch,
})

/** 示例模式下的样子：演示用的几件 + 账号 1 的两条网易待更正（还有一条不是）。 */
function source(extra: { operations?: PromotionOperation[]; slots?: ScheduleSlot[] } = {}): PromotionSource {
  const demo = promotionDemo(items, NOW)
  return {
    accounts: ACCOUNTS,
    operations: (id) => [...demo.operations, ...(extra.operations ?? [])].filter((op) => op.account_id === id),
    slots: (id) => [...demo.slots.filter((s) => s.account_id === id), ...(id === 1 ? (extra.slots ?? []) : [])],
    records: (id) => (id === 1 ? [record({ application_id: 'm-2', status: 'to_modify', apply_time: NOW - 3600 }), record({ application_id: 'm-1', status: 'to_modify', apply_time: NOW - 7200, platform: 'pc' }), record({})] : []),
  }
}

describe('总览里推广位停下来等人的五类（示例）', () => {
  test('promotions.view + apply：五类都有、按要紧的先后；件数、最早的时刻、要紧；有截止的按截止早的在前', () => {
    const list = buildPromotionTodos(source(), { view: true, apply: true }, NOW)
    assert.deepEqual(list.map((t) => t.kind), PROMOTION_KINDS)
    assert.deepEqual(list.map((t) => t.count), [2, 1, 1, 1, 2])
    assert.deepEqual(list.map((t) => t.urgent), [true, true, true, false, false])
    for (const t of list) assert.equal(t.since, Math.min(...t.entries.map((e) => e.at)), t.kind)
    const confirm = list[0]
    assert.deepEqual(confirm?.entries.map((e) => [e.account_id, e.valid_until]), [[1, NOW + 180], [2, NOW + 540]])
    const toModify = list[4]
    assert.deepEqual(toModify?.entries.map((e) => [e.application_id, e.platform]), [['m-1', 'pc'], ['m-2', 'pe']])
    // 角标的数和五类件数之和一致
    assert.equal(promotionsBadge(list, NOW).count, list.reduce((n, t) => n + t.entries.length, 0))
    assert.equal(promotionsBadge(list, NOW).count, 7)
  })

  test('只有 promotions.view：只有网易待更正；没有 promotions.view：什么都没有', () => {
    assert.deepEqual(buildPromotionTodos(source(), { view: true, apply: false }, NOW).map((t) => t.kind), ['promotion_to_modify'])
    assert.deepEqual(buildPromotionTodos(source(), { view: false, apply: true }, NOW), [])
  })

  test('跟着推广位的示例数据走：页面上的单件申请进了二次确认就算进来；已受理、截止过了的时段、已经发出去的不算', () => {
    const base: PromotionOperation = {
      id: 'live-1', account_id: 2, automatic: false, component_id: 201, version: 1, start_time: NOW + 604_800, item_id: '4600000000000000021',
      item_name: '示例作品 2-1', state: 'confirm', reason: '', attempt: 1, application_id: '', receipt_conflict: false, release_at: 0,
      expires_at: NOW + 600, created_at: NOW, sent_at: NOW, updated_at: NOW,
    }
    const slot = (patch: Partial<ScheduleSlot>): ScheduleSlot => ({
      component_id: 105, version: 1, item_name: '示例作品 1-5', execution_week: NOW - 86_400, ordinal: 3, start_time: NOW + 604_800,
      run_at: NOW - 600, end_at: NOW + 600, state: 'failed', reason: '', operation_id: 'slot-op', retryable: true, ...patch,
    })
    const list = buildPromotionTodos(source({
      operations: [base, { ...base, id: 'done-1', state: 'done', application_id: 'r' }],
      slots: [slot({ end_at: NOW - 1, operation_id: 'old' }), slot({ sent_at: NOW - 900, operation_id: 'sent' }), slot({ retryable: false, operation_id: 'no' })],
    }), { view: true, apply: true }, NOW)
    const of = (kind: string) => list.find((t) => t.kind === kind)?.entries.map((e) => e.promotion_id)
    assert.deepEqual(of('promotion_confirm'), ['demo-confirm-1', 'demo-confirm-2', 'live-1'])
    assert.deepEqual(of('promotion_retry'), ['demo-retry-1'])
  })

  test('演示数据：结果不明已经可以核实未受理，可重试的时段快结束了；没有那么多组件时不硬造', () => {
    const demo = promotionDemo(items, NOW)
    const unknown = demo.operations.find((op) => op.state === 'unknown')
    assert.ok(unknown && unknown.release_at < NOW)
    assert.ok(demo.slots[0] && demo.slots[0].end_at - NOW < 30 * 60)
    // 展示周是北京的周一零时，和时段的展示周一致
    const week = demo.operations[0]?.start_time ?? 0
    assert.equal(weekdayOf(dayOf(week)), 1)
    assert.equal(startOfDay(dayOf(week)), week)
    assert.equal(demo.slots[0]?.start_time, week)
    assert.deepEqual(promotionDemo(() => [], NOW).slots, [])
  })
})
