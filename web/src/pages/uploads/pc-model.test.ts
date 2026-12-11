import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { SubmissionDetail, SubmissionFile, SubmissionFormOptions, SubmissionPCOptions } from '@/types/submissions'

import {
  baseImageSet,
  comparable,
  fieldOfCode,
  formDiffs,
  pcPriTypeText,
  pcSwitch,
  pcSyncOn,
  pcTagCandidates,
  pcTagsFull,
  pcTagsNote,
  valueText,
} from './form-model.ts'
import { hasProblems, problemSummary, slotProblem, submitProblems } from './submit-check.ts'
import { fileAt, imageSizeProblem, imagesOutsideSlots, mismatchedImages, missingPcSlots, slotKey, withUploadedFile } from './upload-model.ts'

const slot = (id: number, title: string, width: number, height: number, required = id < 1001) => ({ id, title, width, height, required, required_inferred: true })

const pc: SubmissionPCOptions = {
  status: 'ready',
  pri_type: 3,
  sub_types: [
    { id: 301, title: '玩法' },
    { id: 303, title: '装饰' },
  ],
  tags: [
    { id: 401, title: '科技' },
    { id: 402, title: '魔法' },
    { id: 412, title: '自动化' },
    { id: 413, title: '工业' },
  ],
  tag_limit: 3,
  tag_limit_inferred: true,
  brief_limit: 200,
  name_limit: 60,
  slots: [slot(7, '好友动态', 160, 90), slot(9, '首页-轮播图', 1082, 300), slot(10, '首页-排行榜', 96, 54), slot(1001, '轮播图1', 400, 225)],
  can_enable: true,
  locked_on: false,
}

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
  discount: { max: 99, max_segments: 10, utc_offset: 28_800, today_begin_at: 0 },
  pc,
}

const file = (id: number, role: SubmissionFile['role'], slotId: number | null = null, meta: Record<string, unknown> = {}): SubmissionFile => ({
  id,
  role,
  slot: slotId,
  name: `${id}.png`,
  size: 10,
  sha256: '',
  content_type: 'image/png',
  meta,
  uploaded_at: 0,
  purged_at: null,
})

describe('同步生成电脑版：开关', () => {
  test('资料里有 sync_pc 就用它，没有时用 locked_on', () => {
    assert.equal(pcSyncOn(pc, undefined), false)
    assert.equal(pcSyncOn({ locked_on: true }, undefined), true)
    assert.equal(pcSyncOn({ locked_on: true }, false), false)
    assert.equal(pcSyncOn(pc, true), true)
  })

  test('已同步的恒开、不能关（被写成关的还能打开）；配置没读到、读失败、网易不允许的不能打开（开着的还能关）', () => {
    assert.deepEqual(pcSwitch({ ...pc, locked_on: true }, true), { locked: true, disabled: true, reason: null })
    assert.deepEqual(pcSwitch({ ...pc, locked_on: true }, false), { locked: true, disabled: false, reason: null })
    assert.deepEqual(pcSwitch(pc, false), { locked: false, disabled: false, reason: null })
    assert.deepEqual(pcSwitch({ ...pc, status: 'pending', can_enable: false, disabled_reason: 'pc_config' }, false), { locked: false, disabled: true, reason: '电脑版配置未读到' })
    assert.equal(pcSwitch({ ...pc, status: 'failed', can_enable: false }, false).reason, '电脑版配置读取失败')
    const notAllowed = { ...pc, can_enable: false, disabled_reason: 'pc_not_allowed' as const }
    assert.deepEqual(pcSwitch(notAllowed, false), { locked: false, disabled: true, reason: '网易不允许同步' })
    assert.deepEqual(pcSwitch(notAllowed, true), { locked: false, disabled: false, reason: '网易不允许同步' })
  })
})

describe('同步生成电脑版：标签、对照', () => {
  test('选满 tag_limit 个不能再加；已有的超过上限时不裁', () => {
    assert.equal(pcTagsFull([401, 402], 3), false)
    assert.equal(pcTagsFull([401, 402, 412], 3), true)
    assert.equal(pcTagsFull([401, 402, 412, 413], 3), true)
  })

  test('候选按输入筛，选中的排在前面', () => {
    assert.deepEqual(
      pcTagCandidates(pc.tags, [413], '').map((t) => t.id),
      [413, 401, 402, 412],
    )
    assert.deepEqual(
      pcTagCandidates(pc.tags, [], '工').map((t) => t.title),
      ['工业'],
    )
  })

  test('标签差在哪：重复、不可选、超过上限；都没选时 null', () => {
    assert.equal(pcTagsNote(pc, []), null)
    assert.equal(pcTagsNote(pc, [401, 401]), '有重复')
    assert.equal(pcTagsNote(pc, [999]), '有不可选的')
    assert.equal(pcTagsNote(pc, [401, 402, 412, 413]), '最多 3 个')
  })

  test('开关没有和关一样；名称去掉首尾空白；介绍按收敛后的写法；bad_pc_* 落到框上', () => {
    assert.equal(comparable('sync_pc', undefined), comparable('sync_pc', false))
    assert.notEqual(comparable('sync_pc', true), comparable('sync_pc', undefined))
    assert.equal(comparable('pc_item_name', ' 矿车 '), '矿车')
    assert.equal(comparable('pc_info', '<p>a</p>'), comparable('pc_info', '<p>a</p>'))
    assert.equal(fieldOfCode('bad_pc_tags'), 'pc_tags')
    assert.equal(fieldOfCode('bad_sync_pc'), 'sync_pc')
    assert.equal(pcPriTypeText(3), '功能组件')
  })

  test('写成字、和网易现状的对照（电脑版的几项也列出来，介绍、简介是长的）', () => {
    const form = { sync_pc: true, pc_sub_type: 303, pc_tags: [401, 412], pc_brief: '新的' }
    assert.equal(valueText('sync_pc', form, options), '开')
    assert.equal(valueText('pc_sub_type', form, options), '装饰')
    assert.equal(valueText('pc_tags', form, options), '科技、自动化')
    const base = { status: 'ready' as const, fetched_at: 1, refresh_after: 0, form: { sync_pc: true, pc_sub_type: 301, pc_tags: [401, 412], pc_brief: '旧的' }, images: [], video: null, packages: [], item_version: '', item_status: '', apply_review_time: '' }
    assert.deepEqual(
      formDiffs(form, base, options).map((d) => [d.label, d.before, d.after, d.long]),
      [
        ['电脑版次类别', '玩法', '装饰', false],
        ['电脑版简介', '旧的', '新的', true],
      ],
    )
  })

  test('认的网易图片地址：手机版详情、电脑版介绍里的都算', () => {
    const set = baseImageSet({ form: { info: '<p><img src="https://x19.fp.ps.netease.com/a.png"></p>', pc_info: '<p><img src="https://x19.fp.ps.netease.com/b.png"></p>' } })
    assert.deepEqual([...set].toSorted(), ['https://x19.fp.ps.netease.com/a.png', 'https://x19.fp.ps.netease.com/b.png'])
  })
})

describe('同步生成电脑版：电脑版宣传图', () => {
  test('同一个编号在手机版和电脑版是不同的图位', () => {
    const files = [file(1, 'image', 7), file(2, 'pc_image', 7, { width: 160, height: 90 })]
    assert.equal(fileAt(files, 'pc_image', 7)?.id, 2)
    assert.equal(fileAt(files, 'image', 7)?.id, 1)
    assert.equal(slotKey('pc_image', 7), 'pc_image:7')
    // 传完替换的是同一用途同一图位的
    const detail = { files, revision: 1, limits: { used: 20 } } as unknown as SubmissionDetail
    const next = withUploadedFile(detail, file(3, 'pc_image', 7))
    assert.deepEqual(
      next.files.map((f) => f.id),
      [1, 3],
    )
  })

  test('必填的电脑版图位：没有图的算缺；更新时网易上已有（有 version）的不算缺', () => {
    const files = [file(1, 'pc_image', 7, { width: 160, height: 90 })]
    assert.deepEqual(
      missingPcSlots(pc.slots, files, null).map((s) => s.id),
      [9, 10],
    )
    const base = { pc_images: [{ slot: 9, url: null, version: 1 }, { slot: 10, url: null, version: 0 }] }
    assert.deepEqual(
      missingPcSlots(pc.slots, files, base).map((s) => s.id),
      [10],
    )
  })

  test('尺寸不符、图位已不在配置里的按电脑版的图位算；选文件时先挡的说法带「电脑版」', () => {
    const files = [file(1, 'pc_image', 9, { width: 992, height: 558 }), file(2, 'pc_image', 8, { width: 160, height: 90 }), file(3, 'image', 9, { width: 1, height: 1 })]
    assert.deepEqual(
      mismatchedImages(pc.slots, files, 'pc_image').map((m) => [m.slot, m.want?.title ?? null]),
      [
        [8, null],
        [9, '首页-轮播图'],
      ],
    )
    assert.deepEqual(
      imagesOutsideSlots(pc.slots, files, 'pc_image').map((f) => f.slot),
      [8],
    )
    assert.equal(imageSizeProblem({ role: 'pc_image', slot: slot(10, '首页-排行榜', 96, 54) }, 120, 60), '电脑版图位 10（首页-排行榜）要 96×54，传的是 120×60')
    assert.equal(imageSizeProblem({ role: 'pc_image', slot: slot(10, '首页-排行榜', 96, 54) }, 96, 54), null)
  })
})

/** 开着同步、标签重复、首页-轮播图尺寸不符的一份新建提交（blockers、别的字段按需要换）。 */
function checkDetail(blockers: string[], over: Partial<SubmissionDetail> = {}): Parameters<typeof submitProblems>[0] {
  return {
    kind: 'new',
    form: { sync_pc: true, pc_tags: [401, 401] },
    files: [file(1, 'pc_image', 9, { width: 992, height: 558 })],
    slots: [],
    options,
    blockers,
    ...over,
  }
}

describe('同步生成电脑版：提交审批的校验', () => {
  const detail = checkDetail

  test('开关那一处写服务端的那一句；没填的标红；标签写差在哪；图位标在上传位上', () => {
    const p = submitProblems(
      detail(['pc_locked', 'pc_item_name', 'pc_sub_type', 'pc_tags', 'pc_brief', 'pc_info', 'pc_required_images', 'pc_image_slots'], {
        blocker_details: { pc_locked: '网易上已经同步生成了电脑版，更新里不能关' },
      }),
    )
    assert.deepEqual(p.fields.sync_pc, { missing: false, note: '网易上已经同步生成了电脑版，更新里不能关' })
    assert.deepEqual(
      [p.fields.pc_item_name?.missing, p.fields.pc_sub_type?.missing, p.fields.pc_brief?.missing, p.fields.pc_info?.missing],
      [true, true, true, true],
    )
    assert.deepEqual(p.fields.pc_tags, { missing: false, note: '有重复' })
    assert.deepEqual(
      p.missingFiles.map((f) => f.key),
      ['pc_image:7', 'pc_image:10'],
    )
    assert.ok(slotProblem(p, 'pc_image:9'))
    assert.ok(hasProblems(p))
    // 电脑版宣传图两个以上合成一项；不符的、未填的照旧
    assert.equal(problemSummary(p), '未上传：电脑版宣传图 2 个 · 不符：电脑版首页-轮播图、同步生成电脑版、电脑版标签 · 未填 4 项')
  })

  test('配置没读到、网易不允许：开关那一处；没给那一句时用短词', () => {
    assert.deepEqual(submitProblems(detail(['pc_config'])).fields.sync_pc, { missing: false, note: '电脑版配置未读到' })
    assert.deepEqual(submitProblems(detail(['pc_not_allowed'])).fields.sync_pc, { missing: false, note: '网易不允许同步' })
  })

  test('只缺一个电脑版图位时写出名字', () => {
    const p = submitProblems(detail(['pc_required_images'], { files: [file(1, 'pc_image', 7), file(2, 'pc_image', 9)] }))
    assert.equal(problemSummary(p), '未上传：电脑版首页-排行榜')
  })
})
