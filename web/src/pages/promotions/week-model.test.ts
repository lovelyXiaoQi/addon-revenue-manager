import assert from 'node:assert/strict'
import { test } from 'node:test'

import { startOfDay } from '../../lib/bjtime.ts'
import type { PromotionSnapshot, ScheduleSlot, WeeklySchedule } from '../../types/promotions.ts'
import { weekCards } from './week-model.ts'

const start = startOfDay('2026-12-21')
const week = 604800
const rule = { version: 1, weekly_cap: 5, lead_weeks: 2, weekday: 1, run_time: '10:00' }
const plan = { run_at: 0, used: 0, capacity: 5, selected: 0, reserve: 0, blocked: '', recent_records: false, rows: [] }
const snapshot: Pick<PromotionSnapshot, 'weeks' | 'agreement_required' | 'resource_position' | 'preview' | 'applications'> = {
  agreement_required: false, resource_position: true,
  weeks: [
    { start_time: start, permit: false, reason: '本周暂不可申请', recent_records: false, used: 0, remaining: 5 },
    { start_time: start + week, permit: true, reason: '', recent_records: true, used: 2, remaining: 3 },
    { start_time: start + 2 * week, permit: true, reason: '', recent_records: null, used: 0, remaining: null },
  ],
  preview: {
    rule, this_start: start, next_start: start + week,
    plans: [{ ...plan, start_time: start }, { ...plan, start_time: start + week }, { ...plan, start_time: start + 5 * week, used: 1, blocked: '网易未开放该展示周' }],
  },
  applications: [],
}

test('开放的周排成卡片：状态、已申请、余量、近期有申请，提交日按规则从展示周往回推', () => {
  const { open } = weekCards(snapshot)
  assert.deepEqual(open.map((c) => [c.status.label, c.used, c.remaining, c.recent, c.submit]), [
    ['不可申请', 0, 5, false, '2026-12-07'],
    ['可申请', 2, 3, true, '2026-12-14'],
    ['余量未知', 0, null, false, '2026-12-21'],
  ])
  assert.equal(open[0]?.reason, '本周暂不可申请')
  assert.ok(open.every((c) => c.open))
})

test('规则的目标周和自动申请时段所在的周不在开放范围里的，归到「其他周」，标未开放', () => {
  const slot: ScheduleSlot = {
    component_id: 0, version: 0, execution_week: start + 2 * week, ordinal: 1, start_time: start + 4 * week, run_at: startOfDay('2027-01-04') + 3600 * 15,
    end_at: 0, state: 'scheduled', reason: '', operation_id: '', item_name: '',
  }
  const schedule: WeeklySchedule = {
    account_id: 1, enabled: true, revision: 1, rule: { ...rule, weekday: 3 }, end_time: '18:00', through: '2027-03-01', materials: [],
    reason: '', approved_at: 0, accept_recent: false, accept_repeat: false,
    slots: [slot, { ...slot, ordinal: 2, start_time: start + week, run_at: startOfDay('2026-12-16') + 3600 * 15 }],
  }
  const { open, other } = weekCards({ ...snapshot, applications: [{ application_id: 'x', platform: 'pc', item_id: '1', item_name: '作品', position_id: '4',
    position_name: 'componentcenter', start_time: start + 4 * week, apply_time: 0, status: 'reviewing' }] }, schedule)
  assert.deepEqual(other.map((c) => [c.start, c.status.label, c.used, c.remaining, c.submit, c.open]), [
    [start + 4 * week, '未开放', 1, null, '2027-01-04', false],
    [start + 5 * week, '未开放', 1, null, '2027-01-13', false],
  ])
  // 自动申请在这一周有时段时，提交日取时段的日子；没有时段的按自动申请的规则（周三）推算。
  assert.equal(open[1]?.submit, '2026-12-16')
  assert.equal(open[0]?.submit, '2026-12-09')
  assert.deepEqual(weekCards(snapshot, { ...schedule, enabled: false }).other.map((c) => c.start), [start + 5 * week])
})
