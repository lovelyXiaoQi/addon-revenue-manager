/*
 * 示例的「提交」假服务端的同步生成电脑版（同 internal/submissions 的 pc.go）：options.pc、预填、pc_* 的 blockers 和那一句、
 * 电脑版宣传图的上传、资料的形状、删详情插图时电脑版介绍里的引用。单独一个文件：从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { SubmissionRejection, createSubmission, createUpload, deleteSubmissionFile, patchSubmission, submissionDetail, type SubmissionViewer } from './submissions.ts'

const viewer = (id: number, nodes: string[]): SubmissionViewer => ({ id, has: (n) => nodes.includes(n), incomeScope: 'own', memberId: null })
const ADMIN = viewer(1, ['uploads.submit', 'uploads.view.own', 'uploads.view.all', 'uploads.review'])
const MEMBER = viewer(2, ['uploads.submit', 'uploads.view.own'])

function rejected(run: () => unknown): { status: number; code: string; message: string } {
  try {
    run()
  } catch (error) {
    if (error instanceof SubmissionRejection) return { status: error.status, code: error.code, message: error.message }
    throw error
  }
  throw new Error('没有被拒')
}

describe('options.pc', () => {
  test('只有手机版 add-ons 有：新建能开；更新已同步的锁定；网易不允许的不能开；配置没读到的不能开', () => {
    const fresh = submissionDetail(ADMIN, 34).options.pc
    assert.deepEqual([fresh?.status, fresh?.can_enable, fresh?.locked_on, fresh?.slots.length, fresh?.tags.length], ['ready', true, false, 12, 86])
    assert.deepEqual(
      fresh?.slots.filter((s) => s.required).map((s) => s.id),
      [7, 9, 10, 11, 12, 14, 29],
    )
    const synced = submissionDetail(ADMIN, 33)
    assert.deepEqual([synced.options.pc?.locked_on, synced.options.pc?.can_enable], [true, true])
    assert.equal(synced.base?.pc_item_id, '4620501928374651204')
    assert.deepEqual(
      synced.base?.pc_images?.filter((x) => x.version === 0).map((x) => x.slot),
      [13],
    )
    const travel = submissionDetail(MEMBER, 29).options.pc
    assert.deepEqual([travel?.can_enable, travel?.disabled_reason], [false, 'pc_not_allowed'])
    const pending = submissionDetail(ADMIN, 24).options.pc
    assert.deepEqual([pending?.status, pending?.can_enable, pending?.disabled_reason], ['pending', false, 'pc_config'])
    // 电脑版作品的提交没有这一块
    assert.equal('pc' in submissionDetail(ADMIN, 26).options, false)
  })
})

describe('pc_* 的 blockers', () => {
  test('新建开着同步：没填的、缺的图、尺寸不符的；每个代号一句话', () => {
    const d = submissionDetail(ADMIN, 34)
    assert.deepEqual(
      d.blockers.filter((b) => b.startsWith('pc_')),
      ['pc_sub_type', 'pc_brief', 'pc_required_images', 'pc_image_slots'],
    )
    assert.equal(d.blocker_details?.pc_sub_type, '未填：电脑版次类别')
    assert.match(d.blocker_details?.pc_required_images ?? '', /^未上传：电脑版首页-排行榜、/)
    assert.equal(d.blocker_details?.pc_image_slots, '不符：电脑版首页-轮播图 992×558（应为 1082×300）')
  })

  test('更新、已同步：照网易上的不挡（4 个标签超过上限也不挡）；关掉是 pc_locked', () => {
    const d = submissionDetail(ADMIN, 33)
    assert.deepEqual(
      d.blockers.filter((b) => b.startsWith('pc_')),
      [],
    )
    const off = patchSubmission(ADMIN, 33, d.revision, { sync_pc: false })
    assert.ok(off.blockers.includes('pc_locked'))
    patchSubmission(ADMIN, 33, off.revision, { sync_pc: null })
  })

  test('网易不允许同步的更新：打开是 pc_not_allowed；没开时不查电脑版那一组', () => {
    const before = submissionDetail(MEMBER, 29)
    assert.equal(
      before.blockers.some((b) => b.startsWith('pc_')),
      false,
    )
    const on = patchSubmission(MEMBER, 29, before.revision, { sync_pc: true })
    assert.deepEqual(
      on.blockers.filter((b) => b.startsWith('pc_')),
      ['pc_not_allowed'],
    )
    patchSubmission(MEMBER, 29, on.revision, { sync_pc: false })
  })
})

describe('资料的形状、电脑版宣传图', () => {
  test('pc_* 的形状不对 400 bad_<键名>；简介只许换行', () => {
    const rev = () => submissionDetail(ADMIN, 34).revision
    assert.equal(rejected(() => patchSubmission(ADMIN, 34, rev(), { pc_tags: 'x' })).code, 'bad_pc_tags')
    assert.equal(rejected(() => patchSubmission(ADMIN, 34, rev(), { sync_pc: 'yes' })).code, 'bad_sync_pc')
    assert.equal(rejected(() => patchSubmission(ADMIN, 34, rev(), { pc_brief: 'a\tb' })).code, 'bad_pc_brief')
    const ok = patchSubmission(ADMIN, 34, rev(), { pc_brief: '第一行\n第二行', pc_sub_type: 303, pc_item_name: '  矿车物流  ' })
    assert.deepEqual([ok.form.pc_brief, ok.form.pc_item_name], ['第一行\n第二行', '矿车物流'])
    assert.equal(ok.blockers.includes('pc_brief'), false)
  })

  test('电脑版宣传图：图位不在电脑版的图位里 400 bad_slot；配置没读到 409 pc_config；电脑版作品的提交 400 bad_role', () => {
    assert.equal(rejected(() => createUpload(ADMIN, 34, { role: 'pc_image', slot: 3, name: 'a.png', size: 10 })).code, 'bad_slot')
    assert.equal(rejected(() => createUpload(ADMIN, 34, { role: 'pc_image', name: 'a.png', size: 10 })).code, 'bad_slot')
    assert.equal(rejected(() => createUpload(ADMIN, 24, { role: 'pc_image', slot: 7, name: 'a.png', size: 10 })).code, 'pc_config')
    const pcWork = createSubmission(ADMIN, { kind: 'new', account_id: 1, platform: 'pc' })
    assert.equal('pc' in pcWork.options, false)
    assert.deepEqual(
      [rejected(() => createUpload(ADMIN, pcWork.id, { role: 'pc_image', slot: 7, name: 'a.png', size: 10 }))].map((r) => [r.status, r.code])[0],
      [400, 'bad_role'],
    )
    const session = createUpload(ADMIN, 34, { role: 'pc_image', slot: 10, name: 'rank.png', size: 10 })
    assert.deepEqual([session.role, session.slot], ['pc_image', 10])
  })

  test('删详情插图：详情和电脑版介绍里的引用一起去掉', () => {
    const d = submissionDetail(ADMIN, 34)
    const withRef = patchSubmission(ADMIN, 34, d.revision, { pc_info: '<p>电脑版<img src="arris-file:3404"></p>' })
    assert.match(String(withRef.form.pc_info), /arris-file:3404/)
    deleteSubmissionFile(ADMIN, 34, 3404)
    const after = submissionDetail(ADMIN, 34)
    assert.doesNotMatch(String(after.form.pc_info), /arris-file/)
    assert.doesNotMatch(String(after.form.info), /arris-file/)
  })
})
