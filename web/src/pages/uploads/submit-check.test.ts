import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { SubmissionDetail, SubmissionFile, SubmissionFormOptions } from '@/types/submissions'

import { hasProblems, problemSummary, proofRequired, proofShown, slotProblem, submitProblems, videoRequired } from './submit-check.ts'

const options: SubmissionFormOptions = {
  status: 'ready',
  fetched_at: 1,
  supported: true,
  sub_types: [{ id: 6, title: '玩法拓展' }],
  mod_second_types: [{ id: 201, title: '武器装备' }],
  mod_versions: ['3.9'],
  label_groups: [
    { group: 1, title: '玩法', items: [{ id: 101, title: '生存' }, { id: 106, title: '建造' }] },
    { group: 2, title: '主题', items: [{ id: 203, title: '科幻' }, { id: 209, title: '原生' }] },
  ],
  label_limit: 3,
  tag_limit: 3,
  tags: [],
  price_types: [
    { id: 'diamond', title: '钻石' },
    { id: 'free', title: '免费' },
  ],
  price_ranks: [{ rank: 0, price: 300, min_diamond: 300, can_use_discount: false, min_discount: 100 }],
  discount: { max: 99, max_segments: 10, utc_offset: 28_800, today_begin_at: 1_796_572_800 },
}

const slots = [
  { id: 3, title: '迭代ICON', width: 992, height: 558, required: true },
  { id: 5, title: '组件ICON', width: 1000, height: 1000, required: true },
  { id: 6, title: 'pos机', width: 900, height: 580, required: true },
]

const file = (id: number, role: SubmissionFile['role'], slot: number | null = null, meta: Record<string, unknown> = {}): SubmissionFile => ({
  id,
  role,
  slot,
  name: `${id}`,
  size: 1,
  sha256: '',
  content_type: 'image/png',
  meta,
  uploaded_at: 0,
  purged_at: null,
})

type Check = Parameters<typeof submitProblems>[0]
const base = (is_original: boolean) => ({ status: 'ready', form: { is_original } }) as SubmissionDetail['base']
const detail = (over: Partial<Check>): Check => ({ kind: 'new', form: {}, files: [], slots, options, blockers: [], ...over })

describe('提交审批时才看的：问题落到哪、那一句汇总', () => {
  test('新建作品什么都没填：资料没填的只计数、缺的文件点名；没有「还差」「请」这类字', () => {
    const p = submitProblems(
      detail({
        form: { pri_type: 2, price_type: 'diamond' },
        files: [file(1, 'image', 3, { width: 992, height: 558 }), file(2, 'image', 5, { width: 992, height: 558 })],
        blockers: ['item_name', 'info', 'package', 'required_images', 'video', 'image_slots', 'sub_type', 'mod_second_type', 'mod_version', 'labels', 'price'],
      }),
    )
    assert.equal(problemSummary(p), '未上传：资源包、pos机、视频、视频封面 · 不符：组件ICON · 未填 7 项')
    assert.deepEqual(p.fields.price, { missing: true, note: '选档位' })
    assert.equal(slotProblem(p, 'image:6'), true)
    assert.equal(slotProblem(p, 'image:5'), true)
    assert.equal(slotProblem(p, 'image:3'), false)
    assert.equal(slotProblem(null, 'package'), false)
  })

  test('推荐标签：都没选只标红不写字；某组没选写「每组至少 1 个」，超了写「最多 3 个」', () => {
    const none = submitProblems(detail({ form: { label_type_list: [] }, blockers: ['labels'] }))
    assert.deepEqual(none.fields.label_type_list, { missing: true, note: null })
    const one = submitProblems(detail({ form: { label_type_list: [101] }, blockers: ['labels'] }))
    assert.deepEqual(one.fields.label_type_list, { missing: false, note: '每组至少 1 个' })
    const many = submitProblems(detail({ form: { label_type_list: [101, 106, 203, 209] }, blockers: ['labels'] }))
    assert.deepEqual(many.fields.label_type_list, { missing: false, note: '最多 3 个' })
    assert.equal(problemSummary(many), '不符：推荐标签')
  })

  test('没有改动、现状没读到、模组标签重名、选的值已不可选', () => {
    assert.equal(problemSummary(submitProblems(detail({ kind: 'update', blockers: ['no_change'] }))), '没有改动')
    const unread = submitProblems(detail({ kind: 'update', blockers: ['base_unread'] }))
    assert.equal(unread.baseUnread, true)
    assert.equal(hasProblems(unread), true)
    assert.equal(problemSummary(unread), '')
    const p = submitProblems(detail({ form: { sub_type: 99 }, blockers: ['tags', 'sub_type', 'proof'] }))
    assert.equal(problemSummary(p), '未上传：授权证明 · 不符：模组标签、次类别')
    assert.deepEqual(p.fields.sub_type, { missing: false, note: '已不可选' })
    assert.equal(hasProblems(submitProblems(detail({}))), false)
    // 模组标签超过上限（tag_limit 3）
    const many = submitProblems(detail({ form: { tags: ['a', 'b', 'c', 'd'].map((name) => ({ name })) }, blockers: ['tags'] }))
    assert.deepEqual(many.fields.tags, { missing: false, note: '最多 3 个' })
    // 认不出的代号原样进「不符」
    assert.equal(problemSummary(submitProblems(detail({ blockers: ['something_new'] }))), '不符：something_new')
  })

  test('视频和封面：钻石定价的新建作品都要；免费、没选、更新不要求；只传了一个时另一个也要', () => {
    assert.deepEqual(videoRequired('new', { price_type: 'diamond' }, []), { video: true, cover: true })
    assert.deepEqual(videoRequired('new', { price_type: 'free' }, []), { video: false, cover: false })
    assert.deepEqual(videoRequired('new', {}, []), { video: false, cover: false })
    assert.deepEqual(videoRequired('update', { price_type: 'diamond' }, []), { video: false, cover: false })
    assert.deepEqual(videoRequired('update', {}, [file(1, 'video')]), { video: false, cover: true })
    assert.deepEqual(videoRequired('new', { price_type: 'free' }, [file(1, 'video_cover')]), { video: true, cover: false })
  })

  test('授权证明：非原创才显示、才要；更新只有改成非原创才要；没有「是否原创」控件时照常显示', () => {
    const can = { edit: true } as SubmissionDetail['can']
    assert.equal(proofShown({ options, files: [], can }, false), true)
    assert.equal(proofShown({ options, files: [], can }, true), false)
    assert.equal(proofShown({ options, files: [], can }, undefined), false)
    // 只读：这份提交里有授权证明也显示
    assert.equal(proofShown({ options, files: [file(1, 'proof')], can: { ...can, edit: false } }, true), true)
    // 配置没读到、不支持的类别：照常显示
    assert.equal(proofShown({ options: { ...options, status: 'pending' }, files: [], can }, undefined), true)
    assert.equal(proofShown({ options: { ...options, supported: false }, files: [], can }, true), true)
    assert.equal(proofRequired({ kind: 'new', base: undefined }, false), true)
    assert.equal(proofRequired({ kind: 'new', base: undefined }, true), false)
    assert.equal(proofRequired({ kind: 'update', base: base(true) }, false), true)
    assert.equal(proofRequired({ kind: 'update', base: base(false) }, false), false)
  })
})

describe('限时折扣的问题', () => {
  test('discount 进「不符」写「折扣」；每段的短话贴在那一段上（折扣区自己判），框下只写整块的', () => {
    const ranks = [
      { rank: 0, price: 300, min_diamond: 300, can_use_discount: false, min_discount: 100 },
      { rank: 1, price: 600, min_diamond: 360, can_use_discount: true, min_discount: 60 },
    ]
    // 北京时间 2026-12-01 0 点 ～ 2026-12-06 23:59:59（已经结束）
    const seg = { begin_at: 1_796_054_400, end_at: 1_796_572_799, discount: 60 }
    const ended = submitProblems(detail({ form: { price_type: 'diamond', price: 600, price_rank: 1, discount: [seg] }, options: { ...options, price_ranks: ranks }, blockers: ['discount'] }))
    assert.deepEqual(ended.fields.discount, { missing: false, note: null })
    assert.equal(problemSummary(ended), '不符：折扣')
    const cheap = submitProblems(detail({ form: { price_type: 'diamond', price: 300, price_rank: 0, discount: [seg] }, options: { ...options, price_ranks: ranks }, blockers: ['discount'] }))
    assert.deepEqual(cheap.fields.discount, { missing: false, note: '这一档不能打折' })
  })
})
