import assert from 'node:assert/strict'
import { test } from 'node:test'

import { startOfDay } from '../../lib/bjtime.ts'
import { copyReadiness, weekCopy } from '../../lib/promotion-copy.ts'
import type { Material, MaterialSummary, PlanRow, PromotionPreview } from '../../types/promotions.ts'
import { changeScope, copyWeekChoices, defaultWeek, fallbackRule, plannedDay, updateWeek } from './display-weeks.ts'
import { PLAN_STATES, draftOf, draftProblem, fileProblem, filterMaterials, filterPlan, materialPeriod, materialSave, missingLine, planSortValue, previewOutdated } from './material-model.ts'

const material: Material = {
  component_id: 1, item_id: '4600000000000000001', name: '同名', version: 4, updated_at: 123,
  mode: 'priority', week_scope: 'every', valid_from: '', valid_until: '', feature: '特色', activity: '活动', update: '更新',
  image_confirmed: true, extra: '', overrides: [],
  image: { sha256: 'test', format: 'png', width: 940, height: 450, size: 1024 },
}
const draft = draftOf(material)

test('载入旧版只复用图文，保存仍按当前作品号与最新版本检查，不传旧图片哈希', () => {
  const prior = { ...material, version: 2, feature: '旧版特色' }
  const payload = materialSave(material, prior, draftOf(prior), false, false)
  assert.equal(payload.version, 4)
  assert.equal(payload.item_id, '4600000000000000001')
  assert.equal(payload.feature, '旧版特色')
  assert.equal(payload.image_action, 'keep')
  assert.equal(payload.image_version, 2)
  assert.equal('image' in payload, false)
  assert.equal('component_id' in payload, false)
  const replacement = materialSave(material, prior, draft, true, false)
  assert.equal(replacement.image_action, 'replace')
  assert.equal(replacement.image_version, 0)
  for (const removed of [materialSave(material, prior, draft, false, true), materialSave(material, { ...prior, image: undefined }, draft, false, false)]) {
    assert.equal(removed.image_action, 'remove')
    assert.equal(removed.image_version, 0)
    assert.equal(removed.image_confirmed, false)
  }
})

test('草稿可暂缺文案，适用期和每一份周文案均校验，按 Unicode 字符数计数', () => {
  const w = { week: '2026-12-28', activity: '', update: '' }
  assert.equal(draftProblem({ ...draft, feature: '', overrides: [w] }), null)
  assert.equal(draftProblem({ ...draft, valid_from: '2026-12-28', valid_until: '2027-01-03' }), null)
  assert.ok(draftProblem({ ...draft, valid_from: '2026-12-28' }))
  assert.ok(draftProblem({ ...draft, valid_from: '2027-01-04', valid_until: '2027-01-03' }))
  assert.ok(draftProblem({ ...draft, overrides: [w, w] }))
  assert.ok(draftProblem({ ...draft, overrides: [{ ...w, week: '2027-01-03' }] }))
  assert.ok(draftProblem({ ...draft, overrides: [{ ...w, week: '2027-02-29' }] }))
  assert.ok(draftProblem({ ...draft, overrides: [{ ...w, update: '字'.repeat(2001) }] }))
  assert.equal(draftProblem({ ...draft, extra: '  ' + '🌲'.repeat(2000) + '\r\n' }), null)
  assert.ok(draftProblem({ ...draft, activity: '活动\u200b文本' }))
})

test('按北京周一推算跨年展示周和计划提交日', () => {
  const now = startOfDay('2026-12-21')
  assert.equal(defaultWeek(now - 1, [], fallbackRule), '2026-12-28')
  assert.equal(defaultWeek(now, [], fallbackRule), '2027-01-04')
  assert.equal(defaultWeek(now, ['2026-12-28'], fallbackRule), '2026-12-28')
  assert.equal(plannedDay('2027-01-04', fallbackRule), '2026-12-21')
  assert.equal(plannedDay('2027-01-04', { ...fallbackRule, lead_weeks: 3, weekday: 7 }), '2026-12-20')
})

test('空白覆盖逐栏沿用默认，改默认内容时跟着更新', () => {
  const week = '2026-12-28'
  const d = { ...draft, overrides: [{ week, activity: '节日活动', update: ' ' }] }
  assert.deepEqual(weekCopy(d, week), { source: '当周活动 · 默认更新', activity: '节日活动', update: '更新', missing: [] })
  assert.deepEqual(weekCopy(d, '2027-01-04'), { source: '默认文案', activity: '活动', update: '更新', missing: [] })
  assert.equal(weekCopy({ ...d, update: '下次更新' }, week).update, '下次更新')
  assert.deepEqual(weekCopy({ ...d, update: '' }, week).missing, ['缺更新说明'])
  const withUpdate = { ...d, overrides: updateWeek(d, week, { activity: '', update: '新年更新' }) }
  assert.deepEqual(weekCopy(withUpdate, week), { source: '默认活动 · 当周更新', activity: '活动', update: '新年更新', missing: [] })
  assert.deepEqual(updateWeek(withUpdate, week, { update: '' }), [])
})

test('只选几周可以全用默认文案，未选中的周不参与，空列表不可保存', () => {
  const weeks = ['2026-12-21', '2026-12-28', '2027-01-04', '2027-01-11', '2027-01-18']
  const overrides = weeks.map((week) => ({ week, activity: '', update: '' }))
  const every = { ...draft, overrides }
  assert.deepEqual(copyReadiness(every, true), { base_ready: true, ready_weeks: [], weeks: [], missing: [] })
  assert.deepEqual(materialSave(material, material, every, false, false).overrides, [])
  const picks = { ...every, ...changeScope('selected', '2026-12-21') }
  assert.deepEqual(copyReadiness(picks, true), { base_ready: false, ready_weeks: weeks, weeks, missing: [] })
  assert.deepEqual(materialSave(material, material, picks, false, false).overrides, overrides)
  assert.equal(draftProblem(picks), null)
  assert.ok(draftProblem({ ...picks, overrides: [] }))
  assert.deepEqual(weekCopy(picks, '2027-01-25').missing, ['不在选定的展示周内'])
  assert.deepEqual(copyWeekChoices(picks, '2026-12-21', []), weeks)
  assert.equal(weekCopy(picks, '2027-01-04').activity, '活动')
  assert.deepEqual(updateWeek(picks, '2027-01-04', { activity: '' }), overrides)
})

test('限时素材只覆盖完整的周一到周日', () => {
  const week = '2026-12-28'
  const limited = { ...draft, week_scope: 'range' as const, valid_from: week, valid_until: '2027-01-02' }
  assert.deepEqual(weekCopy(limited, week).missing, ['适用期未覆盖整个展示周'])
  assert.ok(draftProblem(limited))
  const valid = { ...limited, valid_until: '2027-01-03' }
  assert.equal(draftProblem(valid), null)
  assert.deepEqual(weekCopy(valid, week).missing, [])
  assert.deepEqual(copyWeekChoices(valid, week, []), [week])
})

test('图片扩展名与文件大小在读取内容前检查', () => {
  for (const name of ['图.PNG', '图.JpEg', '图.jpg']) assert.equal(fileProblem({ name, size: 10 * 1024 * 1024 }), null)
  assert.ok(fileProblem({ name: '图.png.exe', size: 1 }))
  assert.ok(fileProblem({ name: '图.png', size: 0 }))
  assert.ok(fileProblem({ name: '图.jpg', size: 10 * 1024 * 1024 + 1 }))
})

const m: MaterialSummary = { ...material, has_image: true, missing: [], weeks: ['2026-12-28'], base_ready: true, ready_weeks: ['2026-12-28'] }
const other: MaterialSummary = { ...m, component_id: 2, item_id: '4600000000000000002', mode: 'off', version: 0, has_image: false, missing: ['缺宣传图'] }
test('同名素材按原始长作品号搜索，待补与参与分开筛选', () => {
  const list = [m, other]
  assert.deepEqual(filterMaterials(list, 'active', '同名'), [m])
  assert.deepEqual(filterMaterials(list, 'missing', '宣传图'), [])
  assert.equal(filterMaterials([{ ...m, missing: ['缺宣传图'] }], 'missing', '宣传图').length, 1)
  assert.deepEqual(filterMaterials(list, 'all', '460000000000000000２'), [other])
  assert.deepEqual(filterMaterials(list, 'off', '优先'), [])
  assert.equal(materialPeriod(m), '每周')
  assert.equal(materialPeriod(other), '—')
  assert.equal(materialPeriod({ ...m, week_scope: 'selected' }), '仅选 1 周')
})

test('预演能筛选原因，其他成员修改或新建素材后旧计划需重算', () => {
  const row: PlanRow = {
    component_id: 1, item_id: material.item_id, item_name: material.name, version: 4, mode: 'priority',
    last_applied: 0, state: 'selected', rank: 1, reasons: ['从未申请'],
  }
  const preview: PromotionPreview = {
    rule: { version: 0, weekly_cap: 5, weekday: 1, lead_weeks: 2, run_time: '10:00' }, this_start: 1, next_start: 2,
    plans: [{ start_time: 1, run_at: 0, used: 0, capacity: 5, selected: 1, reserve: 0, blocked: '', recent_records: false, rows: [row] }],
  }
  assert.deepEqual(filterPlan([row], 'all', '从未申请'), [row])
  assert.deepEqual(filterPlan([row], 'reserve', ''), [])
  assert.deepEqual(filterPlan([row], 'selected', '优先'), [row])
  assert.equal(previewOutdated(preview, [m, other]), false)
  assert.equal(previewOutdated(preview, [{ ...m, version: 5 }]), true)
  assert.equal(previewOutdated(preview, [{ ...other, version: 1 }]), true)
})

test('预演名单：名额外的叫备选（不和网易的替补撞车），整周挡住的是中性的不可申请，可以按新叫法搜索', () => {
  assert.deepEqual(PLAN_STATES.reserve, { label: '备选', tone: 'warn' })
  assert.deepEqual(PLAN_STATES.blocked, { label: '不可申请', tone: 'neutral' })
  assert.deepEqual(PLAN_STATES.skipped, { label: '跳过', tone: 'neutral' })
  assert.ok(Object.values(PLAN_STATES).every((s) => s.label !== '候补' && s.label !== '待核实'))
  const row: PlanRow = { component_id: 3, item_id: '3', item_name: '作品', version: 1, mode: 'rotate', last_applied: 0, state: 'blocked', rank: 0, reasons: ['网易未开放该展示周'] }
  assert.deepEqual(filterPlan([row], 'all', '不可申请'), [row])
  assert.deepEqual(filterPlan([{ ...row, state: 'reserve' }], 'all', '备选'), [{ ...row, state: 'reserve' }])
})

test('素材编辑底栏只写缺什么，不写成「缺：缺宣传图」', () => {
  assert.equal(missingLine([]), '')
  assert.equal(missingLine(['宣传图未确认']), '缺：宣传图未确认')
  assert.equal(missingLine(['缺宣传图', '缺模组特色', '缺活动说明']), '缺：宣传图、模组特色、活动说明')
  assert.equal(missingLine(copyReadiness({ ...draft, image_confirmed: false, feature: '' }, true).missing), '缺：宣传图未确认、模组特色')
})

test('候选名单默认按服务端的本周安排排；手机上默认只看拟申请和备选；没申请过、没版本的排最后', () => {
  const base: PlanRow = { component_id: 1, item_id: 'a', item_name: '乙', version: 2, mode: 'rotate', last_applied: 300, state: 'selected', rank: 1, reasons: [] }
  const rows: PlanRow[] = [base, { ...base, item_id: 'b', item_name: '甲', state: 'reserve', mode: 'priority', last_applied: 0, version: 0 },
    { ...base, item_id: 'c', item_name: '丙', state: 'applied', last_applied: 100 }, { ...base, item_id: 'd', item_name: '丁', state: 'skipped' }]
  const value = planSortValue(rows)
  assert.deepEqual(rows.map((r) => value(r, 'plan')), [0, 1, 2, 3])
  assert.deepEqual([value(rows[1] as PlanRow, 'mode'), value(base, 'mode')], [0, 1])
  assert.deepEqual([value(rows[1] as PlanRow, 'last'), value(rows[1] as PlanRow, 'version')], [null, null])
  assert.deepEqual(filterPlan(rows, 'active', '').map((r) => r.item_id), ['a', 'b'])
  assert.deepEqual(filterPlan(rows, 'active', '甲').map((r) => r.item_id), ['b'])
  assert.equal(filterPlan(rows, 'all', '').length, 4)
})
