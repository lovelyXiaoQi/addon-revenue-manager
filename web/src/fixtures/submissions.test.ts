/*
 * 示例的「提交」假服务端要和后端（internal/api/routes_submissions.go、internal/submissions）的形状、规则、错误代号一致：
 * 页面在示例模式里演示的就是真接口的样子。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  SubmissionRejection,
  actOnSubmission,
  appendChunk,
  createSubmission,
  createUpload,
  deleteSubmissionFile,
  dropUpload,
  listSubmissions,
  patchSubmission,
  refreshBase,
  sampleFileUrl,
  submissionDetail,
  submissionOptions,
  submissionTodos,
  uploadStatus,
  type SubmissionViewer,
} from './submissions.ts'

const viewer = (id: number, nodes: string[], incomeScope: 'all' | 'own' | 'none' = 'own'): SubmissionViewer => ({
  id,
  has: (n) => nodes.includes(n),
  incomeScope,
  memberId: id === 2 ? 1 : null,
})
const ADMIN = viewer(1, ['uploads.submit', 'uploads.view.own', 'uploads.view.all', 'uploads.review'], 'all')
const MEMBER = viewer(2, ['uploads.submit', 'uploads.view.own'])

function rejected(run: () => unknown): { status: number; code: string; extra: unknown; message: string } {
  try {
    run()
  } catch (error) {
    if (error instanceof SubmissionRejection) return { status: error.status, code: error.code, extra: error.extra, message: error.message }
    throw error
  }
  throw new Error('没有被拒')
}

describe('示例的提交：形状', () => {
  test('列表每一项带 files（瘦的：没有 meta、sha256）、blockers、content_digest、can；详情另带 form、form_schema、limits、slots', () => {
    const page = listSubmissions(ADMIN, {})
    const item = page.items.find((s) => s.id === 30)
    assert.ok(item)
    assert.ok(Array.isArray(item.files) && item.files.length > 0)
    for (const file of item.files) {
      assert.deepEqual(Object.keys(file).toSorted(), ['content_type', 'id', 'name', 'purged_at', 'role', 'size', 'slot', 'uploaded_at'])
    }
    assert.ok(submissionDetail(ADMIN, 30).files.every((file) => typeof file.sha256 === 'string' && typeof file.meta === 'object'))
    // 一页最多 50
    assert.ok(listSubmissions(ADMIN, { limit: 500 }).items.length <= 50)
    assert.deepEqual(item.blockers, [])
    assert.equal(item.content_digest.length, 64)
    assert.equal(listSubmissions(ADMIN, {}).items.find((s) => s.id === 31)?.content_digest, '')
    const detail = submissionDetail(ADMIN, 30)
    assert.equal(detail.form_schema, 2)
    assert.deepEqual(Object.keys(detail.limits).toSorted(), ['chunk_size', 'detail_images', 'files', 'max_chunk_size', 'submission', 'used'])
    assert.ok(Array.isArray(detail.slots))
  })

  test('meta 用后端的键：图片 format、视频 duration_ms、资源包 unpacked_size 和 manifests[].modules', () => {
    const files = submissionDetail(ADMIN, 30).files
    const cover = files.find((f) => f.role === 'video_cover')
    assert.deepEqual(cover?.meta, { format: 'png', width: 992, height: 558 })
    assert.equal(files.find((f) => f.role === 'video')?.meta.duration_ms, 42500)
    const pack = files.find((f) => f.role === 'package')?.meta
    assert.equal(typeof pack?.unpacked_size, 'number')
    const manifests = pack?.manifests as { path: string; modules: string[] }[]
    assert.ok(manifests[0]?.path.endsWith('manifest.json'))
    assert.deepEqual(manifests[0]?.modules, ['data', 'script'])
    // 资源包的清单最多 100 个，只列了一部分时 truncated，entries 是真实的条目数
    assert.equal(Array.isArray(pack?.files) ? pack.files.length : -1, 100)
    assert.equal(pack?.truncated, true)
    assert.equal(pack?.entries, 412)
  })

  test('图位：读到的照真机（手机版 6 个，3、5、6 必填；电脑版 3 个）；没读到 pending、读失败 failed，slots 为空', () => {
    const ready = submissionDetail(ADMIN, 30)
    assert.equal(ready.slots_status, 'ready')
    assert.equal(typeof ready.slots_fetched_at, 'number')
    assert.deepEqual(
      ready.slots.map((sl) => [sl.id, sl.title, `${sl.width}×${sl.height}`, sl.required]),
      [
        [3, '迭代ICON', '992×558', true],
        [5, '组件ICON', '1000×1000', true],
        [6, 'pos机', '900×580', true],
        [1001, '轮播图1', '992×558', false],
        [1002, '轮播图2', '992×558', false],
        [1003, '轮播图3', '992×558', false],
      ],
    )
    const failed = submissionDetail(ADMIN, 26)
    assert.deepEqual([failed.slots_status, failed.slots, 'slots_fetched_at' in failed], ['failed', [], false])
  })
})

describe('示例的提交：规则', () => {
  test('成员只看得到自己建的；看不到的和不存在的一样 404', () => {
    assert.deepEqual(
      listSubmissions(MEMBER, {}).items.map((s) => s.id),
      [48, 31, 30, 29, 27, 21, 20],
    )
    assert.equal(rejected(() => submissionDetail(MEMBER, 26)).status, 404)
    // 只有 uploads.submit 也看得到自己建的
    assert.deepEqual(
      listSubmissions(viewer(2, ['uploads.submit']), {}).items.map((s) => s.id),
      [48, 31, 30, 29, 27, 21, 20],
    )
    assert.equal(rejected(() => listSubmissions(viewer(9, []), {})).status, 403)
  })

  test('can 同后端：提交人不能批自己的；以审批人的身份撤销（别人的，或自己已批准的）都要写原因，提交人撤销自己的不用', () => {
    assert.deepEqual(submissionDetail(MEMBER, 30).can, { edit: false, submit: false, withdraw: true, approve: false, return: false, cancel: true, cancel_needs_note: false, refresh_base: false, delete: false, send_preview: false, send: false, send_commit: false, send_cancel: false, send_check: false, send_resolve: false, send_retry: false, send_confirm_queue: false, send_different_work: false })
    assert.deepEqual(submissionDetail(ADMIN, 30).can, { edit: false, submit: false, withdraw: false, approve: true, return: true, cancel: true, cancel_needs_note: true, refresh_base: false, delete: false, send_preview: false, send: false, send_commit: false, send_cancel: false, send_check: false, send_resolve: false, send_retry: false, send_confirm_queue: false, send_different_work: false })
    // 重读网易现状：提交人、更新类、草稿和已退回
    assert.equal(submissionDetail(MEMBER, 29).can.refresh_base, true)
    assert.equal(submissionDetail(MEMBER, 31).can.refresh_base, false)
    assert.equal(submissionDetail(ADMIN, 25).can.cancel_needs_note, false)
    assert.equal(submissionDetail(ADMIN, 28).can.cancel_needs_note, true)
    assert.equal(submissionDetail(ADMIN, 25).can.approve, false)
  })

  test('blockers 是代号；提交审批还差时 409 submission_incomplete', () => {
    // 新建、图位配置读到了：必填的宣传图没传时 required_images；更新不查
    // 新建手机版 add-ons：资料的值也查（次类别、模组类别、版本、推荐标签、定价；设成副包没选主包、前置不在候选里）
    assert.deepEqual(submissionDetail(MEMBER, 31).blockers, ['package', 'required_images', 'sub_type', 'mod_second_type', 'mod_version', 'labels', 'price', 'dlc_master', 'prerequisite_item_ids'])
    const r = rejected(() => actOnSubmission(MEMBER, 31, 'submit', submissionDetail(MEMBER, 31).revision, ''))
    assert.deepEqual([r.status, r.code], [409, 'submission_incomplete'])
    assert.equal(
      r.message,
      '还差：资源包、必填的宣传图（3 迭代ICON、5 组件ICON、6 pos机）、次类别（没选）、模组类别（没选）、modAPI 版本（没选）、推荐标签（没选）、定价（没选定价方式）、主包、前置组件',
    )
  })

  test('image_slots：图位配置读到了，宣传图的图位不在配置里、或宽高不符（更新也查）；写法同服务端', () => {
    // 更新：资料里和现状一样的键不查，次类别改成了 6（在选项里）、推荐标签 3 个（不超）；网易上是主包、资料改成了不设
    assert.deepEqual(submissionDetail(MEMBER, 29).blockers, ['image_slots', 'dlc_type'])
    const r = rejected(() => actOnSubmission(MEMBER, 29, 'submit', submissionDetail(MEMBER, 29).revision, ''))
    assert.deepEqual([r.status, r.code], [409, 'submission_incomplete'])
    assert.equal(r.message, '还差：更换和图位不符的宣传图（5 组件ICON：992×558，应为 1000×1000；1005：配置里没有这个图位）、主包 / 副包')
    // 配置没读到、读失败时不查；不是草稿、已退回时也不查
    assert.deepEqual(submissionDetail(ADMIN, 26).blockers, [])
    assert.deepEqual(submissionDetail(ADMIN, 30).blockers, [])
  })

  test('选项：has_open_submission 总是有；那份的编号只给看得到它的人；只有 view.all 的人按流水范围能更新', () => {
    const busy = submissionOptions(ADMIN).listings.find((l) => l.open_submission_id === 30)
    assert.equal(busy?.has_open_submission, true)
    // 看得到这个上架项（流水看全部）、看不到 #30（不是他建的、没有 view.all / review）：标出来，不给编号
    const other = viewer(6, ['uploads.submit'], 'all')
    const hidden = submissionOptions(other).listings.find((l) => l.id === busy?.id)
    assert.deepEqual([hidden?.has_open_submission, hidden?.open_submission_id], [true, null])
    assert.equal(submissionOptions(MEMBER).listings.find((l) => l.id === busy?.id)?.open_submission_id, 30)
    // 只有 uploads.view.all（流水只看自己的）：不再能更新任何上架项
    const viewAll = viewer(2, ['uploads.submit', 'uploads.view.all'])
    assert.deepEqual(
      submissionOptions(viewAll).listings.map((l) => l.component_id).toSorted(),
      submissionOptions(MEMBER).listings.map((l) => l.component_id).toSorted(),
    )
    // 从网易作品列表里消失了的不列
    assert.ok(!submissionOptions(ADMIN).listings.some((l) => l.id === 91 || l.id === 231))
  })

  test('按人的上限只算草稿、待审批、已退回：已批准的不算，撤销了的不算', () => {
    // 6 号（叮当）有一份待审批（#26）、一份已批准（#28）：再建 9 份草稿正好 10 份
    const ding = viewer(6, ['uploads.submit', 'uploads.view.own'], 'all')
    const made = Array.from({ length: 9 }, () => createSubmission(ding, { kind: 'new', account_id: 1, platform: 'pe' }))
    const quota = rejected(() => createSubmission(ding, { kind: 'new', account_id: 1, platform: 'pe' }))
    assert.deepEqual([quota.status, quota.code], [409, 'quota_exceeded'])
    assert.equal(quota.message, '草稿、待审批、已退回的提交已有 10 份（每人最多 10 份），先撤销用不着的')
    // 撤销一份就空出一份；后面的测试还要用 6 号建草稿，撤销两份留出空位
    const [first, second] = made
    assert.ok(first && second)
    actOnSubmission(ding, first.id, 'cancel', first.revision, '')
    actOnSubmission(ding, second.id, 'cancel', second.revision, '')
    createSubmission(ding, { kind: 'new', account_id: 1, platform: 'pe' })
  })

  test('建草稿：上架项已有没结束的提交 409 submission_open（不带编号）；新建带上架项 400 bad_listing；没结束的满 10 份 409 quota_exceeded', () => {
    const busy = submissionOptions(ADMIN).listings.find((l) => l.open_submission_id === 30)
    assert.ok(busy)
    const r = rejected(() => createSubmission(ADMIN, { kind: 'update', account_id: busy.account_id, platform: busy.platform, listing_id: busy.id }))
    assert.deepEqual([r.status, r.code, r.extra], [409, 'submission_open', null])
    assert.equal(rejected(() => createSubmission(ADMIN, { kind: 'new', account_id: 1, platform: 'pe', listing_id: busy.id })).code, 'bad_listing')
    assert.equal(rejected(() => createSubmission(ADMIN, { kind: 'new', account_id: 4, platform: 'pe' })).code, 'account_inactive')
    const filler = viewer(7, ['uploads.submit', 'uploads.view.own'])
    for (let i = 0; i < 10; i++) createSubmission(filler, { kind: 'new', account_id: 1, platform: 'pe' })
    const quota = rejected(() => createSubmission(filler, { kind: 'new', account_id: 1, platform: 'pe' }))
    assert.deepEqual([quota.status, quota.code], [409, 'quota_exceeded'])
  })

  test('退回要写意见；待处理：审批人看待审批的份数，提交人看自己被退回的份数', () => {
    assert.equal(rejected(() => actOnSubmission(ADMIN, 26, 'return', submissionDetail(ADMIN, 26).revision, ' ')).code, 'note_required')
    assert.deepEqual(submissionTodos(ADMIN), [{ kind: 'submissions_pending', count: 2 }])
    assert.deepEqual(submissionTodos(MEMBER), [{ kind: 'submissions_returned', count: 1 }])
  })

  test('提交人撤销自己的：文件当场清掉（files_purged_at、各文件的 purged_at 有值，取不到）；审批人撤销的照旧留着', () => {
    assert.ok(sampleFileUrl(30, 3004).startsWith('data:'))
    const own = actOnSubmission(MEMBER, 30, 'cancel', submissionDetail(MEMBER, 30).revision, '')
    assert.equal(own.state, 'cancelled')
    assert.equal(typeof own.files_purged_at, 'number')
    assert.ok(own.files.length > 0 && own.files.every((f) => f.purged_at === own.files_purged_at))
    assert.equal(sampleFileUrl(30, 3004), '')
    assert.ok(listSubmissions(MEMBER, {}).items.find((s) => s.id === 30)?.files.every((f) => f.purged_at !== null))
    // 审批人撤销别人已批准的（要写原因）：文件不动
    const byReviewer = actOnSubmission(ADMIN, 28, 'cancel', submissionDetail(ADMIN, 28).revision, '授权有问题')
    assert.equal(byReviewer.state, 'cancelled')
    assert.equal(byReviewer.files_purged_at, null)
    assert.ok(byReviewer.files.every((f) => f.purged_at === null))
  })
})

describe('示例的上传：形状和错误代号', () => {
  test('建会话回答整个会话；传一片回 {received, size}；问进度同会话；放弃回 {ok: true}', () => {
    const session = createUpload(MEMBER, 31, { role: 'package', name: 'a.zip', size: 10 })
    assert.deepEqual(Object.keys(session).toSorted(), [
      'chunk_size',
      'expires_at',
      'max_chunk_size',
      'name',
      'received',
      'role',
      'size',
      'slot',
      'submission_id',
      'upload_id',
    ])
    assert.deepEqual(appendChunk(MEMBER, session.upload_id, 0, new Blob([new Uint8Array(4)])), { received: 4, size: 10 })
    const offset = rejected(() => appendChunk(MEMBER, session.upload_id, 0, new Blob([new Uint8Array(4)])))
    assert.deepEqual([offset.status, offset.code, offset.extra], [409, 'upload_offset', { received: 4 }])
    assert.equal(rejected(() => appendChunk(MEMBER, session.upload_id, 4, new Blob([new Uint8Array(7)]))).code, 'upload_exceeds_size')
    assert.equal(rejected(() => appendChunk(MEMBER, session.upload_id, 4, new Blob([]))).code, 'empty_chunk')
    assert.equal(uploadStatus(MEMBER, session.upload_id).received, 4)
    assert.deepEqual(dropUpload(MEMBER, session.upload_id), { ok: true })
  })

  test('宣传图：图位配置读到了时图位要在里面（400 bad_slot，说出有哪些）；没读到时不查', () => {
    const wrong = rejected(() => createUpload(MEMBER, 31, { role: 'image', slot: 2, name: 'a.png', size: 10 }))
    assert.equal(wrong.code, 'bad_slot')
    assert.equal(wrong.message, '这个账号的手机版没有图位 2（有的图位：3（迭代ICON）、5（组件ICON）、6（pos机）、1001（轮播图1）、1002（轮播图2）、1003（轮播图3））')
    const ok = createUpload(MEMBER, 31, { role: 'image', slot: 3, name: 'a.png', size: 10 })
    dropUpload(MEMBER, ok.upload_id)
    const pendingOwner = viewer(6, ['uploads.submit', 'uploads.view.own'], 'all')
    const draft = createSubmission(pendingOwner, { kind: 'new', account_id: 3, platform: 'pe' })
    assert.equal(draft.slots_status, 'pending')
    const any = createUpload(pendingOwner, draft.id, { role: 'image', slot: 42, name: 'a.png', size: 10 })
    dropUpload(pendingOwner, any.upload_id)
  })

  test('建会话时先挡：扩展名 bad_file_type、单个文件 413 file_too_large、宣传图要带图位 bad_slot', () => {
    assert.equal(rejected(() => createUpload(MEMBER, 31, { role: 'package', name: 'a.rar', size: 10 })).code, 'bad_file_type')
    const big = rejected(() => createUpload(MEMBER, 31, { role: 'video', name: 'a.mp4', size: 60 << 20 }))
    assert.deepEqual([big.status, big.code], [413, 'file_too_large'])
    assert.equal(rejected(() => createUpload(MEMBER, 31, { role: 'image', name: 'a.png', size: 10 })).code, 'bad_slot')
  })

  test('删文件回答提交新的 revision', () => {
    const before = submissionDetail(MEMBER, 29)
    const image = before.files.find((f) => f.role === 'image')
    assert.ok(image)
    const { revision } = deleteSubmissionFile(MEMBER, 29, image.id)
    assert.equal(revision, before.revision + 1)
  })
})

/** 把示例的时钟往后拨（假服务端按 Date.now 走）。 */
function later<T>(seconds: number, run: () => T): T {
  const real = Date.now
  Date.now = () => real() + seconds * 1000
  try {
    return run()
  } finally {
    Date.now = real
  }
}

describe('示例的提交：资料表单的选项、网易现状（同 b44）', () => {
  test('options 照真机的形状：次类别 6、模组类别 9、43 个版本、两组推荐标签（上限 3）、11 个档位按价格排（rank 是原下标）', () => {
    const o = submissionDetail(ADMIN, 30).options
    assert.equal(o.status, 'ready')
    assert.equal(o.supported, true)
    assert.equal(o.sub_types.length, 6)
    assert.equal(o.mod_second_types.length, 9)
    assert.equal(o.mod_versions.length, 43)
    assert.deepEqual(
      o.label_groups.map((g) => [g.group, g.title, g.items.length]),
      [
        [1, '玩法', 8],
        [2, '主题', 9],
      ],
    )
    assert.equal(o.label_limit, 3)
    assert.ok(o.tags.length >= 40)
    assert.deepEqual(
      o.price_types.map((t) => t.id),
      ['diamond', 'free'],
    )
    assert.equal(o.price_ranks.length, 11)
    assert.ok(o.price_ranks.every((r, i, all) => i === 0 || (all[i - 1]?.price ?? 0) <= r.price))
    assert.equal(o.price_ranks.find((r) => r.price === 1300)?.rank, 7)
    // 电脑版不支持；账号 3 的配置还没读齐
    const pc = submissionDetail(ADMIN, 26).options
    assert.deepEqual([pc.status, pc.supported, pc.sub_types], ['pending', false, []])
  })

  test('base 只有更新类的有：读到的现状（资料、图位、视频、资源包、版本和状态）；新建作品的没有这个键', () => {
    const d = submissionDetail(ADMIN, 30)
    assert.equal(d.base?.status, 'ready')
    assert.equal(d.base?.form?.sub_type, 6)
    assert.deepEqual(
      d.base?.images.map((x) => x.slot),
      [3, 5, 6, 1001, 1002, 1003],
    )
    assert.equal(d.base?.item_status, 'online')
    assert.equal(d.base?.packages.length, 1)
    assert.equal(typeof d.base?.refresh_after, 'number')
    assert.equal('base' in submissionDetail(MEMBER, 31), false)
    // 最近一次审批动作
    assert.equal(submissionDetail(MEMBER, 29).review_decision, 'returned')
    assert.equal(submissionDetail(ADMIN, 30).review_decision, null)
  })

  test('在读的现状过几秒读到，没动过的键预填成现状（revision 加 1）；读到之前、读失败过的有 base_unread', () => {
    const before = submissionDetail(ADMIN, 25)
    assert.equal(before.base?.status, 'pending')
    assert.ok(before.blockers.includes('base_unread'))
    const after = later(10, () => submissionDetail(ADMIN, 25))
    assert.equal(after.base?.status, 'ready')
    assert.equal(after.revision, before.revision + 1)
    assert.deepEqual([after.form.sub_type, after.form.price_type, after.form.mod_version], [9, 'free', '3.2'])
    // 原样提交没改的更新仍被 no_change 挡住；现状读到了，base_unread 没了
    assert.deepEqual(after.blockers, ['no_change'])
  })

  test('重读：读失败的能重读，按提交、按人限频（429 refresh_too_soon 带 retry_after）；读到后预填', () => {
    const failed = submissionDetail(ADMIN, 24)
    assert.deepEqual([failed.base?.status, failed.base?.error !== undefined, failed.blockers.includes('base_unread')], ['failed', true, true])
    const started = later(20, () => refreshBase(ADMIN, 24))
    assert.equal(started.base?.status, 'pending')
    const again = later(21, () => rejected(() => refreshBase(ADMIN, 24)))
    assert.deepEqual([again.status, again.code], [429, 'refresh_too_soon'])
    assert.equal(typeof (again.extra as { retry_after?: unknown }).retry_after, 'number')
    // 按人：同一个人马上重读别的提交也挡
    assert.equal(later(22, () => rejected(() => refreshBase(ADMIN, 25))).code, 'refresh_too_soon')
    const done = later(30, () => submissionDetail(ADMIN, 24))
    assert.equal(done.base?.status, 'ready')
    assert.equal(done.form.sub_type, 6)
    assert.equal(done.blockers.includes('base_unread'), false)
    // 新建作品的没有现状；不是提交人的不能重读
    assert.equal(rejected(() => refreshBase(MEMBER, 31)).code, 'bad_kind')
    assert.equal(rejected(() => refreshBase(ADMIN, 29)).code, 'forbidden')
  })

  test('新键只查类型和形状（400 bad_<键名>）；模组标签的 source 由服务端定；更新里改定价进 price_locked', () => {
    const d = submissionDetail(MEMBER, 31)
    assert.equal(rejected(() => patchSubmission(MEMBER, 31, d.revision, { sub_type: '6' })).code, 'bad_sub_type')
    assert.equal(rejected(() => patchSubmission(MEMBER, 31, d.revision, { tags: [{ name: '有 空白' }] })).code, 'bad_tags')
    assert.equal(rejected(() => patchSubmission(MEMBER, 31, d.revision, { is_original: 1 })).code, 'bad_is_original')
    assert.equal(rejected(() => patchSubmission(MEMBER, 31, d.revision, { label_type_list: [1, 'x'] })).code, 'bad_label_type_list')
    const saved = patchSubmission(MEMBER, 31, d.revision, { tags: [{ name: '机械' }, { name: '自创标签' }], sub_type: 6, mod_second_type: 202, mod_version: '2.7', label_type_list: [106], price_type: 'free', price: 0 })
    assert.deepEqual(saved.form.tags, [
      { name: '机械', source: 1 },
      { name: '自创标签', source: 0 },
    ])
    assert.ok(saved.blockers.includes('labels'))
    assert.equal(saved.blockers.includes('price'), false)
    const u = submissionDetail(MEMBER, 29)
    const changed = patchSubmission(MEMBER, 29, u.revision, { price_type: 'free', price: 0 })
    assert.ok(changed.blockers.includes('price_locked'))
    const r = rejected(() => actOnSubmission(MEMBER, 29, 'submit', changed.revision, ''))
    assert.ok(r.message.includes('定价（更新里不能改，网易上是钻石 300、档位 0）'))
    const back = patchSubmission(MEMBER, 29, changed.revision, { price_type: 'diamond', price: 300 })
    assert.equal(back.blockers.includes('price_locked'), false)
  })
})

describe('示例的提交：视频、授权证明跟着资料走（同服务端的 video、proof）', () => {
  test('新建作品选了钻石定价：视频和封面都要；免费、没选不要求；只传了一个也算缺', () => {
    const d = createSubmission(MEMBER, { kind: 'new', account_id: 1, platform: 'pe' })
    assert.equal(d.blockers.includes('video'), false)
    const diamond = patchSubmission(MEMBER, d.id, d.revision, { price_type: 'diamond', price: 600, price_rank: 1 })
    assert.ok(diamond.blockers.includes('video'))
    const free = patchSubmission(MEMBER, d.id, diamond.revision, { price_type: 'free', price: 0, price_rank: null })
    assert.equal(free.blockers.includes('video'), false)
  })

  test('非原创要授权证明：新建一律要；更新只有从原创改成非原创才要，本来就是非原创的沿用', () => {
    const d = createSubmission(MEMBER, { kind: 'new', account_id: 1, platform: 'pe' })
    const own = patchSubmission(MEMBER, d.id, d.revision, { is_original: true })
    assert.equal(own.blockers.includes('proof'), false)
    const notOwn = patchSubmission(MEMBER, d.id, own.revision, { is_original: false })
    assert.ok(notOwn.blockers.includes('proof'))
    // 更新：#29 的现状是原创，这次改成非原创才要
    const u = submissionDetail(MEMBER, 29)
    assert.equal(u.blockers.includes('proof'), false)
    const changed = patchSubmission(MEMBER, 29, u.revision, { is_original: false })
    assert.ok(changed.blockers.includes('proof'))
    const back = patchSubmission(MEMBER, 29, changed.revision, { is_original: true })
    assert.equal(back.blockers.includes('proof'), false)
  })
})

describe('限时折扣（示例的假服务端）', () => {
  test('更新类：现状带折扣（不含平台活动）、平台活动另给；预填进资料；形状不对 400 bad_discount；规则不对进 blockers；能改、能去掉', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    const pixel = submissionOptions(ADMIN).listings.find((l) => l.component_id === 7 && l.platform === 'pe')
    assert.ok(pixel && !pixel.has_open_submission)
    const made = createSubmission(ADMIN, { kind: 'update', account_id: 1, platform: 'pe', listing_id: pixel.id })
    t.mock.timers.tick(6000)
    const d = submissionDetail(ADMIN, made.id)
    assert.equal(d.base?.status, 'ready')
    // 两段：已经结束的七折（网易上的、没动的不查）和六折
    const was = d.base?.form?.discount ?? []
    assert.deepEqual(
      was.map((x) => [x.discount, x.vip_discount]),
      [
        [70, 70],
        [60, 60],
      ],
    )
    assert.deepEqual(d.base?.activity_discounts?.map((x) => [x.discount, x.is_activity_discount]), [[80, 1]])
    assert.deepEqual(d.form.discount, was)
    assert.ok(!d.blockers.includes('discount'))
    const [old, span] = was
    assert.ok(old && span)
    assert.equal(rejected(() => patchSubmission(ADMIN, d.id, d.revision, { discount: [{ begin_at: span.begin_at }] })).code, 'bad_discount')
    assert.equal(rejected(() => patchSubmission(ADMIN, d.id, d.revision, { discount: [{ ...span, is_activity_discount: 1 }] })).code, 'bad_discount')
    assert.equal(rejected(() => patchSubmission(ADMIN, d.id, d.revision, { discount: Array.from({ length: 11 }, () => span) })).code, 'bad_discount')
    assert.equal(rejected(() => patchSubmission(ADMIN, d.id, d.revision, { discount: 60 })).code, 'bad_discount')
    // vip_discount 不用传（取同 discount）；存成按开始排好的
    const day = 86_400
    const next = { begin_at: span.end_at + 1, end_at: span.end_at + 7 * day, discount: 90 }
    const added = patchSubmission(ADMIN, d.id, d.revision, { discount: [next, old, span] })
    assert.deepEqual(added.form.discount?.map((x) => [x.begin_at, x.vip_discount]), [[old.begin_at, 70], [span.begin_at, 60], [next.begin_at, 90]])
    assert.ok(!added.blockers.includes('discount'))
    // 低于档位的范围、和别的段重叠：进 blockers
    const low = patchSubmission(ADMIN, d.id, added.revision, { discount: [old, { ...span, discount: 55, vip_discount: 55 }] })
    assert.ok(low.blockers.includes('discount'))
    const overlap = patchSubmission(ADMIN, d.id, low.revision, { discount: [old, span, { begin_at: span.begin_at + 3 * day, end_at: span.end_at + 3 * day, discount: 90 }] })
    assert.ok(overlap.blockers.includes('discount'))
    const gone = patchSubmission(ADMIN, d.id, overlap.revision, { discount: [] })
    assert.deepEqual([gone.form.discount, gone.blockers.includes('discount')], [[], false])
    // 折扣的全局限制总是有（配置没读到时也给）
    assert.deepEqual(Object.keys(gone.options.discount).toSorted(), ['max', 'max_segments', 'today_begin_at', 'utc_offset'])
  })

  test('新建作品：300 那一档不能打折', () => {
    const made = createSubmission(ADMIN, { kind: 'new', account_id: 1, platform: 'pe' })
    const span = { begin_at: 1_797_696_000, end_at: 1_798_732_799, discount: 60, vip_discount: 60 }
    const cheap = patchSubmission(ADMIN, made.id, made.revision, { price_type: 'diamond', price: 300, price_rank: 0, discount: [span] })
    assert.ok(cheap.blockers.includes('discount'))
    const fine = patchSubmission(ADMIN, made.id, cheap.revision, { price: 600, price_rank: 1 })
    assert.ok(!fine.blockers.includes('discount'))
  })
})
