/*
 * 前置组件与主包 / 副包：值怎么比、怎么写成字（名字从候选或现状里取）、对照、提交审批时三条 blockers 落到哪。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { SubmissionDetail, SubmissionFormOptions, SubmissionNeteaseBase } from '@/types/submissions'

import { comparable, dlcTypeOf, fieldOfCode, formDiffs, rebaseEdits, valueText, workIdsOf, workLabel, workNames, workTail } from './form-model.ts'
import { problemSummary, submitProblems } from './submit-check.ts'

const GEAR = '4620358102664791375'
const PIXEL = '4620993018475629104'
const FESTIVAL = '4620993018475630217'
const CORE = '4620117392846501938'
const REDSTONE = '4620117392846500413'

const options: SubmissionFormOptions = {
  status: 'ready',
  fetched_at: 1,
  supported: true,
  sub_types: [],
  mod_second_types: [],
  mod_versions: [],
  label_groups: [],
  label_limit: 3,
  tag_limit: 3,
  tags: [],
  price_types: [],
  price_ranks: [],
  discount: { max: 99, max_segments: 10, utc_offset: 28_800, today_begin_at: 1_796_572_800 },
  prerequisites: [{ item_id: CORE, name: '核心前置库', status: 'online', listing_id: 61 }],
  dlc_masters: [
    { item_id: PIXEL, name: '像素画框', status: 'online', listing_id: 71 },
    { item_id: GEAR, name: '齿轮工坊', status: 'online', listing_id: 11 },
  ],
  prerequisite_limit: 1,
}

/** 候选为空（刚升级、作品列表还没拉过）。 */
const empty: SubmissionFormOptions = { ...options, prerequisites: [], dlc_masters: [] }

const baseOf = (over: Partial<SubmissionNeteaseBase>): SubmissionNeteaseBase => ({
  status: 'ready',
  fetched_at: 1,
  refresh_after: 0,
  form: {},
  images: [],
  video: null,
  packages: [],
  item_version: '',
  item_status: 'online',
  apply_review_time: '',
  ...over,
})

/** 现状是副包（主包已不在候选里）、有前置（已下架）。 */
const slaveBase = baseOf({
  form: { dlc_type: 'slave', dlc_master: FESTIVAL, prerequisite_item_ids: [REDSTONE] },
  dlc: { type: 'slave', switch: true, master: { item_id: FESTIVAL, item_name: '节日相框包' }, slaves: [], online_dlc_id: FESTIVAL },
  prerequisites: [{ item_id: REDSTONE, item_name: '旧版红石前置' }],
})

/** 现状是主包，名下两个副包。 */
const masterBase = baseOf({
  form: { dlc_type: 'master', prerequisite_item_ids: [] },
  dlc: {
    type: 'master',
    switch: true,
    master: null,
    slaves: [
      { item_id: GEAR, item_name: '齿轮工坊' },
      { item_id: FESTIVAL, item_name: '节日相框包' },
    ],
    online_dlc_id: '',
  },
  prerequisites: [],
})

describe('值', () => {
  test('没有 dlc_type 是不设；前置组件没有和空数组一样、去重后比', () => {
    assert.equal(comparable('dlc_type', undefined), comparable('dlc_type', 'off'))
    assert.notEqual(comparable('dlc_type', 'slave'), comparable('dlc_type', 'off'))
    assert.equal(comparable('prerequisite_item_ids', undefined), comparable('prerequisite_item_ids', []))
    assert.equal(comparable('prerequisite_item_ids', [CORE, CORE]), comparable('prerequisite_item_ids', [CORE]))
    assert.deepEqual(workIdsOf([CORE, 1, '', null, REDSTONE]), [CORE, REDSTONE])
    assert.deepEqual([dlcTypeOf(undefined), dlcTypeOf(''), dlcTypeOf('slave')], ['off', 'off', 'slave'])
  })

  test('现状读到之后：前置组件改了又改回去的丢掉', () => {
    const edits = rebaseEdits({ prerequisite_item_ids: [] }, {}, { prerequisite_item_ids: [CORE] })
    assert.deepEqual(edits, {})
  })

  test('保存时的 400：bad_dlc_type、bad_dlc_master、bad_prerequisite_item_ids 落到对应的框', () => {
    assert.deepEqual(
      ['bad_dlc_type', 'bad_dlc_master', 'bad_prerequisite_item_ids'].map(fieldOfCode),
      ['dlc_type', 'dlc_master', 'prerequisite_item_ids'],
    )
  })
})

describe('写成字', () => {
  test('不设、副包 · 主包名、主包 · 副包 N 个；前置写名字，没有写「无」', () => {
    assert.equal(valueText('dlc', {}, options), '不设')
    assert.equal(valueText('dlc', { dlc_type: 'off', dlc_master: GEAR }, options), '不设')
    assert.equal(valueText('dlc', { dlc_type: 'slave', dlc_master: GEAR }, options), '副包 · 齿轮工坊')
    assert.equal(valueText('dlc', { dlc_type: 'slave' }, options), '副包')
    assert.equal(valueText('dlc', { dlc_type: 'master' }, options, masterBase), '主包 · 副包 2 个')
    assert.equal(valueText('dlc', { dlc_type: 'master' }, options), '主包')
    assert.equal(valueText('dlc_master', { dlc_type: 'slave', dlc_master: PIXEL }, options), '像素画框')
    assert.equal(valueText('prerequisite_item_ids', {}, options), '无')
    assert.equal(valueText('prerequisite_item_ids', { prerequisite_item_ids: [CORE] }, options), '核心前置库')
  })

  test('已不在候选里的：名字从现状里取；哪儿都没有的写编号', () => {
    assert.equal(valueText('dlc', slaveBase.form ?? {}, empty, slaveBase), '副包 · 节日相框包')
    assert.equal(valueText('prerequisite_item_ids', slaveBase.form ?? {}, empty, slaveBase), '旧版红石前置')
    assert.equal(valueText('prerequisite_item_ids', { prerequisite_item_ids: ['4620000000000000001'] }, empty), '4620000000000000001')
    const names = workNames(empty, masterBase)
    assert.deepEqual([workLabel(GEAR, names), workLabel(FESTIVAL, names)], ['齿轮工坊', '节日相框包'])
    // 候选里的名字比现状里的新
    assert.equal(workNames({ dlc_masters: [{ item_id: FESTIVAL, name: '节日相框包（新）', status: 'online', listing_id: 1 }] }, slaveBase).get(FESTIVAL), '节日相框包（新）')
  })

  test('编号后几位', () => {
    assert.equal(workTail(GEAR), '…1375')
    assert.equal(workTail('12'), '12')
  })
})

describe('对照', () => {
  test('主包 / 副包合成一项，写名字；前置一项；没改的不列', () => {
    const diffs = formDiffs({ dlc_type: 'slave', dlc_master: GEAR, prerequisite_item_ids: [] }, slaveBase, options)
    assert.deepEqual(
      diffs.map((d) => [d.key, d.label, d.before, d.after]),
      [
        ['dlc', '主包 / 副包', '副包 · 节日相框包', '副包 · 齿轮工坊'],
        ['prerequisite_item_ids', '前置组件', '旧版红石前置', '无'],
      ],
    )
    assert.deepEqual(formDiffs({ dlc_type: 'slave', dlc_master: FESTIVAL, prerequisite_item_ids: [REDSTONE] }, slaveBase, options), [])
    assert.deepEqual(
      formDiffs({ dlc_type: 'off' }, masterBase, options).map((d) => [d.before, d.after]),
      [['主包 · 副包 2 个', '不设']],
    )
  })
})

type Check = Parameters<typeof submitProblems>[0]
const detail = (over: Partial<Check>): Check => ({ kind: 'new', form: {}, files: [], slots: [], options, blockers: [], ...over })

describe('提交审批时的三条', () => {
  test('副包没选主包：标红不写字；前置不在候选里：已不可选；网易上是主包：服务端的那一句', () => {
    const p = submitProblems(
      detail({
        form: { dlc_type: 'slave', prerequisite_item_ids: [REDSTONE] },
        blockers: ['dlc_master', 'prerequisite_item_ids'],
        blocker_details: { dlc_master: '未填：主包', prerequisite_item_ids: '不符：前置组件' },
      }),
    )
    assert.deepEqual(p.fields.dlc_master, { missing: true, note: null })
    assert.deepEqual(p.fields.prerequisite_item_ids, { missing: false, note: '已不可选' })
    assert.equal(problemSummary(p), '不符：前置组件 · 未填 1 项')
    const master = submitProblems(
      detail({
        kind: 'update',
        form: { dlc_type: 'off' },
        base: masterBase as SubmissionDetail['base'],
        blockers: ['dlc_type'],
        blocker_details: { dlc_type: '这件是主包：主包那一侧这一版不能在这里改（改副包名单去改各个副包指向谁）' },
      }),
    )
    assert.deepEqual(master.fields.dlc_type, { missing: false, note: '这件是主包：主包那一侧这一版不能在这里改（改副包名单去改各个副包指向谁）' })
    assert.equal(problemSummary(master), '不符：主包 / 副包')
  })

  test('主包是自己、超过上限：写服务端的那一句；选的主包不在候选里：已不可选', () => {
    const p = submitProblems(
      detail({
        form: { dlc_type: 'slave', dlc_master: GEAR, prerequisite_item_ids: [CORE, REDSTONE] },
        blockers: ['dlc_master', 'prerequisite_item_ids'],
        blocker_details: { dlc_master: '主包不能是这件作品自己', prerequisite_item_ids: '前置组件最多 1 个' },
      }),
    )
    assert.deepEqual([p.fields.dlc_master?.note, p.fields.prerequisite_item_ids?.note], ['主包不能是这件作品自己', '前置组件最多 1 个'])
    const gone = submitProblems(detail({ form: { dlc_type: 'slave', dlc_master: FESTIVAL }, blockers: ['dlc_master'], blocker_details: { dlc_master: '不符：主包' } }))
    assert.deepEqual(gone.fields.dlc_master, { missing: false, note: '已不可选' })
    // 没给那一句（旧的服务端）：不设的写法也认
    const bare = submitProblems(detail({ form: { dlc_type: 'slave', dlc_master: FESTIVAL }, blockers: ['dlc_type', 'dlc_master'] }))
    assert.deepEqual([bare.fields.dlc_type?.note, bare.fields.dlc_master?.note], ['主包不能在这里改', '已不可选'])
  })
})
