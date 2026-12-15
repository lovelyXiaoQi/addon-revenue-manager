import assert from 'node:assert/strict'
import { test } from 'node:test'

import { dayOf, startOfDay } from '../../lib/bjtime.ts'
import type { MaterialSummary, PlanRow, PromotionPreview, ScheduleSlot, WeeklySchedule } from '../../types/promotions.ts'
import { assignSlots, coveredWeeks, draftSchedule, eligibleForGrant, grantRows, immediateTarget, matchesWeeks, scheduleProblem, staleGrants, weeksLabel } from './schedule-model.ts'

const now = startOfDay('2026-12-14') + 9 * 3600
const start = startOfDay('2026-12-28')
const base: MaterialSummary = {
  component_id: 1, version: 2, item_id: '4600000000000000001', name: '作品', mode: 'rotate', week_scope: 'every',
  updated_at: 10, valid_from: '', valid_until: '', has_image: true, weeks: [], missing: [], ready_weeks: [], base_ready: true,
}
const schedule: WeeklySchedule = {
  account_id: 1, enabled: true, revision: 3, rule: { version: 1, weekday: 1, run_time: '10:00', weekly_cap: 5, lead_weeks: 2 },
  end_time: '18:00', through: '2027-01-04', accept_recent: true, accept_repeat: false, approved_at: now, reason: '',
  materials: [{ component_id: 1, version: 2 }, { component_id: 3, version: 1 }], slots: [],
}

test('按执行日核对授权期限，跨年且不把已过去的时段补发', () => {
  const setup = draftSchedule(schedule, [base], now)
  assert.deepEqual(coveredWeeks(setup, now), ['2026-12-28', '2027-01-04', '2027-01-11', '2027-01-18'])
  assert.equal(coveredWeeks(setup, now + 9 * 3600)[0], '2027-01-04')
  assert.equal(scheduleProblem(setup, now), null)
  assert.ok(scheduleProblem({ ...setup, materials: [] }, now))
  assert.ok(scheduleProblem({ ...setup, end_time: '12:29' }, now))
  assert.equal(scheduleProblem({ ...setup, end_time: '12:30' }, now), null)
  assert.ok(scheduleProblem({ ...setup, through: '2026-12-13' }, now))
})

test('仅选几周时只有勾选周可排期，默认及单周文案都可用，过期的会跳过', () => {
  const week = dayOf(start)
  const special = { ...base, weeks: [week], ready_weeks: [week] }
  assert.equal(eligibleForGrant(special), true)
  assert.equal(matchesWeeks(special, [week]), true)
  assert.equal(matchesWeeks(special, ['2027-01-04']), true)
  const selected = { ...special, week_scope: 'selected' as const, base_ready: false }
  assert.equal(matchesWeeks(selected, [week]), true)
  assert.equal(matchesWeeks(selected, ['2027-01-04']), false)
  const limited = { ...base, valid_from: week, valid_until: '2027-01-02' }
  assert.equal(draftSchedule(schedule, [limited], now).materials.length, 0)
  assert.equal(draftSchedule(schedule, [{ ...limited, valid_until: '2027-01-03' }], now).materials.length, 1)
  assert.equal(staleGrants(schedule, [base]).length, 1)
  assert.equal(staleGrants(schedule, [{ ...base, version: 3 }]).length, 2)
})

test('时间表仅分配已授权的版本，名额先扣除已有申请，备选可递补且不重复', () => {
  const week = startOfDay('2026-12-14')
  const slot: ScheduleSlot = { ordinal: 1, execution_week: week, start_time: start, run_at: now + 3600, end_at: now + 7200, component_id: 0, version: 0,
    item_name: '', state: 'scheduled', operation_id: '', reason: '' }
  const s = { ...schedule, slots: [slot, { ...slot, ordinal: 2 }] }
  const row: PlanRow = { component_id: 1, item_id: '1', item_name: '一', version: 3, mode: 'priority', state: 'selected', last_applied: 0, rank: 1, reasons: [] }
  const preview: PromotionPreview = { rule: s.rule, this_start: start, next_start: start + 604800, plans: [
    { start_time: start, used: 4, capacity: 1, run_at: now, selected: 1, reserve: 2, recent_records: false, blocked: '', rows: [
      row, { ...row, component_id: 2, state: 'reserve' }, { ...row, component_id: 3, state: 'reserve', version: 1 },
    ] },
  ] }
  assert.deepEqual(assignSlots(s, preview, week).map((v) => v.component_id), [3, 0])
  assert.deepEqual(assignSlots(s, undefined, week).map((v) => v.component_id), [0, 0])
  const linked = { ...slot, execution_week: week - 604800, component_id: 3, version: 1, state: 'failed' as const, operation_id: 'tried' }
  assert.deepEqual(assignSlots({ ...s, slots: [...s.slots, linked] }, preview, week).map((v) => v.component_id), [0, 0])
  const blocked = { ...preview, plans: preview.plans.map((p) => ({ ...p, blocked: '资格待核实' })) }
  assert.deepEqual(assignSlots(s, blocked, week).map((v) => v.component_id), [0, 0])
})

test('立即申请只针对当前授权的待执行作品，并带上原时段和排期版本', () => {
  const slot: ScheduleSlot = { ordinal: 3, execution_week: start - 14 * 86400, start_time: start, run_at: now + 10800,
    end_at: now + 14400, component_id: 1, version: 2, item_name: '作品', state: 'scheduled', operation_id: '', reason: '' }
  assert.deepEqual(immediateTarget(schedule, slot, now), {
    component_id: 1, version: 2, start_time: start, execution_week: slot.execution_week, scheduled_at: slot.run_at,
    schedule_revision: schedule.revision, slot_ordinal: 3,
  })
  assert.equal(immediateTarget({ ...schedule, enabled: false }, slot, now), null)
  assert.equal(immediateTarget(schedule, slot, slot.end_at), null)
  const failed = { ...slot, state: 'failed' as const, operation_id: 'previous', retryable: true }
  assert.equal(immediateTarget(schedule, failed, now)?.retry_operation_id, failed.operation_id)
  assert.equal(immediateTarget(schedule, failed, failed.end_at), null)
  for (const change of [{ state: 'unknown' }, { sent_at: now }, { operation_id: '' }, { retryable: false }, { version: 3 }] as const) {
    assert.equal(immediateTarget(schedule, { ...failed, ...change }, now), null)
  }
  for (const change of [{ state: 'done' }, { state: 'checking' }, { state: 'unknown' }, { version: 3 }, { component_id: 0 }, { operation_id: 'old' }] as const) {
    assert.equal(immediateTarget(schedule, { ...slot, ...change }, now), null)
  }
})

test('授权那一勾之前列出要授权的组件；调整授权时新增、换版、去掉的排前面，没变的排最后', () => {
  const draft = { ...draftSchedule(schedule, [base], now), materials: [{ component_id: 1, version: 3 }, { component_id: 4, version: 1 }, { component_id: 5, version: 2 }] }
  const library: MaterialSummary[] = [
    { ...base, version: 3 },
    { ...base, component_id: 3, name: '旧件', version: 1 },
    { ...base, component_id: 4, name: '新件', version: 1, week_scope: 'selected', weeks: ['2026-12-28'], ready_weeks: ['2026-12-28'], base_ready: false },
    { ...base, component_id: 5, name: '不变', version: 2 },
  ]
  const current = [{ component_id: 1, version: 2 }, { component_id: 3, version: 1 }, { component_id: 5, version: 2 }]
  const rows = grantRows(draft, library, current, now)
  assert.deepEqual(rows.map((r) => [r.component_id, r.change, r.from, r.version]), [[4, 'added', 0, 1], [1, 'changed', 2, 3], [3, 'removed', 0, 1], [5, null, 0, 2]])
  assert.deepEqual(rows[0]?.weeks, ['2026-12-28'])
  assert.deepEqual(rows[2]?.weeks, [])
  assert.equal(rows[3]?.weeks.length, coveredWeeks(draft, now).length)
  assert.ok(grantRows(draft, library, null, now).every((r) => r.change === null))
  const lost = grantRows({ ...draft, materials: [{ component_id: 9, version: 1 }] }, library, null, now)
  assert.deepEqual([lost[0]?.name, lost[0]?.mode, lost[0]?.weeks], ['', null, []])
})

test('参加的周：授权期内全都参加写每周，否则写月-日，多了截断', () => {
  const all = ['2026-12-28', '2027-01-04', '2027-01-11', '2027-01-18', '2027-01-25']
  assert.equal(weeksLabel(all, all), '每周')
  assert.equal(weeksLabel([], all), '—')
  assert.equal(weeksLabel(['2026-12-28', '2027-01-11'], all), '12-28、01-11')
  assert.equal(weeksLabel(all.slice(0, 4), all), '12-28、01-04、01-11 等 4 周')
})
