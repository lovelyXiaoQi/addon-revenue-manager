import assert from 'node:assert/strict'
import { test } from 'node:test'

import type { MaterialSummary } from '../../types/promotions.ts'
import { componentMatches, componentRows, componentSortValue, filterComponents, type ComponentFilter } from './component-model.ts'
import type { ItemRow } from './promotions-model.ts'

const material: MaterialSummary = {
  component_id: 1, item_id: '4600000000000000001', name: '本地名', version: 2, updated_at: 100, mode: 'rotate', week_scope: 'every',
  valid_from: '', valid_until: '', has_image: true, base_ready: true, ready_weeks: [], weeks: [], missing: [],
}
const items: ItemRow[] = [
  { item_id: '4600000000000000001', item_name: '网易名', status: 'online', reject_reason: '', appliedWeeks: '2026-12-21' },
  { item_id: '4600000000000000002', item_name: '受限件', status: 'online', reject_reason: '评分数量不足' },
]
const library: MaterialSummary[] = [
  material,
  { ...material, component_id: 2, item_id: '4600000000000000002', name: '受限件', missing: ['缺宣传图'] },
  { ...material, component_id: 3, item_id: '4600000000000000003', name: '没列出', mode: 'off', version: 0, missing: ['缺宣传图'] },
]

test('组件和素材按完整作品 ID 对上合成一张表，名字用网易的，网易没列出的本地组件排在后面', () => {
  const rows = componentRows(items, library)
  assert.deepEqual(rows.map((r) => [r.item_id, r.name, !!r.item, r.material?.component_id]), [
    ['4600000000000000001', '网易名', true, 1], ['4600000000000000002', '受限件', true, 2], ['4600000000000000003', '没列出', false, 3],
  ])
  assert.deepEqual(componentRows(undefined, library).map((r) => r.name), ['本地名', '受限件', '没列出'])
  assert.deepEqual(componentRows(items, undefined).map((r) => r.material), [undefined, undefined])
  assert.equal(componentRows(undefined, [{ ...material, item_id: '' }])[0]?.key, 'component:1')
})

test('可申请、受限看网易资格，待补、不参与看本地素材，一件可以同时落在两组里', () => {
  const rows = componentRows(items, library)
  const count = (f: ComponentFilter) => rows.filter((r) => componentMatches(r, f)).map((r) => r.material?.component_id)
  assert.deepEqual(count('all'), [1, 2, 3])
  assert.deepEqual(count('eligible'), [1])
  assert.deepEqual(count('blocked'), [2])
  assert.deepEqual(count('missing'), [2])
  assert.deepEqual(count('off'), [3])
  assert.deepEqual(filterComponents(rows, 'all', '评分').map((r) => r.item_id), ['4600000000000000002'])
  assert.deepEqual(filterComponents(rows, 'all', '2026-12-21').map((r) => r.item_id), ['4600000000000000001'])
  assert.deepEqual(filterComponents(rows, 'missing', '宣传图').map((r) => r.item_id), ['4600000000000000002'])
})

test('排序：备齐的在前，读不到的（网易没列出、没有素材、没配置）排最后', () => {
  const [first, second, third] = componentRows(items, library)
  assert.ok(first && second && third)
  assert.deepEqual([componentSortValue(first, 'eligible'), componentSortValue(second, 'eligible'), componentSortValue(third, 'eligible')], [0, 1, null])
  assert.deepEqual([componentSortValue(first, 'status'), componentSortValue(second, 'status'), componentSortValue(third, 'status')], [0, 1, null])
  assert.deepEqual([componentSortValue(first, 'mode'), componentSortValue(third, 'mode')], [1, 2])
  assert.equal(componentSortValue(third, 'period'), null)
  assert.equal(componentSortValue(first, 'time'), 100)
})
