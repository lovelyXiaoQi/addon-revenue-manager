import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { SubmissionCan, SubmissionDetail, SubmissionFile, SubmissionLimits } from '@/types/submissions'

import {
  actionsOf,
  imageSizeProblem,
  imagesOutsideSlots,
  listingStatusLabel,
  mismatchedImages,
  missingRequiredSlots,
  sizeText,
  slowText,
  waitText,
  packageListCount,
  charCount,
  cleanUpdateSummary,
  factsLine,
  fileAt,
  fileFacts,
  formatBytes,
  formatDuration,
  formatEta,
  formatSpeed,
  localProblem,
  noteLabel,
  noteRule,
  readListView,
  uploadCard,
  uploadFilterChips,
  REVIEW_LABEL,
  reviewRound,
  withUploadedFile,
  slotKey,
  stateTag,
  writeListView,
} from './upload-model.ts'

const MB = 1 << 20

const limits: SubmissionLimits = {
  files: { package: 200 * MB, video: 50 * MB, image: 10 * MB, video_cover: 10 * MB, proof: 10 * MB, detail_image: 10 * MB, pc_image: 10 * MB },
  submission: 300 * MB,
  used: 120 * MB,
  detail_images: 20,
  chunk_size: 2 * MB,
  max_chunk_size: 4 * MB,
}

/** 一张宣传图（slot 为 null 时当成视频封面）。 */
const image = (id: number, slot: number | null, meta: Record<string, unknown>, purged_at: number | null = null): SubmissionFile => ({
  id,
  role: slot === null ? 'video_cover' : 'image',
  slot,
  name: `${id}.png`,
  size: 1,
  sha256: '',
  content_type: 'image/png',
  meta,
  uploaded_at: 0,
  purged_at,
})

const none: SubmissionCan = { edit: false, submit: false, withdraw: false, approve: false, return: false, cancel: false, cancel_needs_note: false, refresh_base: false }

describe('上传：叫法和写法', () => {
  test('状态；后端以后加的原样给出', () => {
    assert.deepEqual(stateTag('pending'), { tone: 'warn', label: '待审批' })
    assert.deepEqual(stateTag('returned'), { tone: 'bad', label: '已退回' })
    assert.deepEqual(stateTag('approved'), { tone: 'ok', label: '已批准' })
    assert.deepEqual(stateTag('something_new'), { tone: 'neutral', label: 'something_new' })
  })

  test('字节、时长、速度、剩余时间', () => {
    assert.equal(formatBytes(512), '512 B')
    assert.equal(formatBytes(1536), '1.5 KB')
    assert.equal(formatBytes(200 * MB), '200 MB')
    assert.equal(formatBytes(12.44 * MB), '12.4 MB')
    assert.equal(formatBytes(8 * 1024 * MB), '8 GB')
    assert.equal(formatDuration(42.4), '0:42')
    assert.equal(formatDuration(90), '1:30')
    assert.equal(formatDuration(3723), '1:02:03')
    assert.equal(formatSpeed(350 * 1024), '350 KB/s')
    assert.equal(formatSpeed(null), '—')
    assert.equal(formatEta(80), '剩 1:20')
    assert.equal(formatEta(null), '')
  })

  test('更新纪要：空白输入时直接滤掉，最多 200 个字（按字符算，不按 UTF-16）', () => {
    assert.equal(cleanUpdateSummary(' 修了\t两处\n方块 bug '), '修了两处方块bug')
    assert.equal(charCount('𠀀a'), 2)
    const long = '字'.repeat(250)
    assert.equal(charCount(cleanUpdateSummary(long)), 200)
    assert.equal(charCount(cleanUpdateSummary('𠀀'.repeat(201))), 200)
  })
})

describe('上传：文件信息', () => {
  test('图片、视频、资源包的关键信息', () => {
    assert.equal(factsLine('video_cover', fileFacts({ format: 'png', width: 992, height: 558 })), 'PNG · 992×558')
    assert.equal(factsLine('proof', fileFacts({ width: 1240, height: 1754 })), '1240×1754')
    assert.equal(factsLine('video', fileFacts({ duration_ms: 42500, codec: 'avc1', width: 1920, height: 1080 })), '0:43 · avc1 · 1920×1080')
    assert.equal(factsLine('video', fileFacts({ duration_ms: 90000 })), '1:30')
    assert.equal(factsLine('package', fileFacts({ entries: 412, unpacked_size: 38.2 * MB })), '412 个条目 · 解压后 38.2 MB')
    assert.equal(factsLine('image', fileFacts({})), '')
  })

  test('资源包的清单、manifest：类型不对的略过，版本号数组写成 1.2.0', () => {
    const facts = fileFacts({
      files: [{ path: 'behavior_packs/a/manifest.json', size: 512 }, { path: 3 }, null, { path: 'x.png' }],
      manifests: [{ path: 'bp/manifest.json', name: '齿轮工坊 行为包', uuid: 'u-1', version: [1, 2, 0], modules: ['data', 7] }, 'bad', { name: 'R', version: '2.0' }],
    })
    assert.deepEqual(facts.files, [
      { path: 'behavior_packs/a/manifest.json', size: 512 },
      { path: 'x.png', size: 0 },
    ])
    assert.deepEqual(facts.manifests, [
      { path: 'bp/manifest.json', name: '齿轮工坊 行为包', uuid: 'u-1', version: '1.2.0', modules: ['data'] },
      { path: '', name: 'R', uuid: '', version: '2.0', modules: [] },
    ])
    assert.deepEqual(fileFacts(null).files, [])
    assert.equal(fileFacts(null).truncated, false)
  })

  test('包内文件清单的表头照实写：只列了一部分写「前 100 个 / 412」；截过的标出来', () => {
    const listed = Array.from({ length: 100 }, (_, i) => ({ path: `f${i}`, size: 1 }))
    const facts = fileFacts({ entries: 412, files: listed, truncated: true })
    assert.equal(packageListCount(facts), '前 100 个 / 412')
    assert.equal(facts.truncated, true)
    assert.equal(packageListCount(fileFacts({ entries: 2, files: listed.slice(0, 2) })), '2')
  })
})

describe('上传：选文件时先挡一次', () => {
  test('扩展名、单个文件上限、一份提交的合计上限（替换时减掉旧的）', () => {
    assert.equal(localProblem({ name: 'a.ZIP', size: 10 * MB }, 'package', limits), null)
    assert.equal(localProblem({ name: 'a.rar', size: 10 * MB }, 'package', limits), '资源包只收 zip、mcpack、mcaddon、mcworld')
    assert.equal(localProblem({ name: 'a.mov', size: MB }, 'video', limits), '视频只收 mp4')
    assert.equal(localProblem({ name: 'a.mp4', size: 60 * MB }, 'video', limits), '视频不能超过 50 MB（这个 60 MB）')
    assert.equal(localProblem({ name: 'a.png', size: 0 }, 'image', limits), '文件是空的')
    assert.equal(localProblem({ name: 'a.zip', size: 190 * MB }, 'package', limits), '一份提交合计不能超过 300 MB（已用 120 MB）')
    assert.equal(localProblem({ name: 'a.zip', size: 190 * MB }, 'package', limits, 20 * MB), null)
    assert.equal(localProblem({ name: 'noext', size: 1 }, 'proof', limits), '授权证明只收 png、jpg、jpeg')
  })

  test('上传位的键、这个位置上的文件', () => {
    assert.equal(slotKey('package'), 'package')
    assert.equal(slotKey('image', 2), 'image:2')
    const files = [
      { id: 1, role: 'image', slot: 1 },
      { id: 2, role: 'image', slot: 2 },
      { id: 3, role: 'package', slot: null },
    ] as unknown as Parameters<typeof fileAt>[0]
    assert.equal(fileAt(files, 'image', 2)?.id, 2)
    assert.equal(fileAt(files, 'package')?.id, 3)
    assert.equal(fileAt(files, 'video'), undefined)
  })
})

describe('上传：操作和筛选', () => {
  test('只照 can 显示操作，按固定的先后', () => {
    assert.deepEqual(actionsOf(none), [])
    assert.deepEqual(actionsOf({ ...none, cancel: true, submit: true }), ['submit', 'cancel'])
    assert.deepEqual(actionsOf({ ...none, approve: true, return: true, cancel: true }), ['return', 'approve', 'cancel'])
  })


  test('必填的图位里还没有图的（点名用；清掉的不算有图）', () => {
    const slots = [
      { id: 3, title: '迭代ICON', width: 992, height: 558, required: true },
      { id: 5, title: '组件ICON', width: 1000, height: 1000, required: true },
      { id: 1001, title: '轮播图1', width: 992, height: 558, required: false },
    ]
    assert.deepEqual(
      missingRequiredSlots(slots, [
        { role: 'image', slot: 5, purged_at: null },
        { role: 'package', slot: null, purged_at: null },
      ]).map((x) => x.id),
      [3],
    )
    assert.deepEqual(
      missingRequiredSlots(slots, [
        { role: 'image', slot: 3, purged_at: null },
        { role: 'image', slot: 5, purged_at: null },
      ]),
      [],
    )
    assert.deepEqual(
      missingRequiredSlots(slots, [
        { role: 'image', slot: 3, purged_at: 1 },
        { role: 'image', slot: 5, purged_at: null },
      ]).map((x) => x.id),
      [3],
    )
  })

  test('和图位配置不符的宣传图（同服务端 image_slots）：按图位编号排，写出现有尺寸和应有尺寸', () => {
    const slots = [
      { id: 3, title: '迭代ICON', width: 992, height: 558, required: true },
      { id: 5, title: '组件ICON', width: 1000, height: 1000, required: true },
      { id: 1001, title: '轮播图1', width: 992, height: 558, required: false },
    ]
    const files = [
      image(1, 1005, { width: 992, height: 558 }),
      image(2, 5, { width: 992, height: 558 }),
      image(3, 3, { width: 992, height: 558 }),
      image(4, 1001, {}),
      image(5, null, { width: 1, height: 1 }),
      image(6, 7, { width: 1, height: 1 }, 99),
    ]
    const wrong = mismatchedImages(slots, files)
    assert.deepEqual(
      wrong.map((m) => [m.file.id, m.slot, m.want?.id ?? null]),
      [
        [2, 5, 5],
        [4, 1001, 1001],
        [1, 1005, null],
      ],
    )
    assert.equal(sizeText(992, 558), '992×558')
    assert.equal(sizeText(null, 558), '尺寸不明')
    // 图位不在 slots 里的（配置没读到时 slots 为空：全部宣传图），清掉的也列（只读），按编号排
    assert.deepEqual(
      imagesOutsideSlots(slots, files).map((f) => f.slot),
      [7, 1005],
    )
    assert.deepEqual(
      imagesOutsideSlots([], files).map((f) => f.slot),
      [3, 5, 7, 1001, 1005],
    )
  })

  test('上传在等：服务端忙时照它的原话加剩下的秒数；网络出错写第几次重试', () => {
    const at = 1_000_000
    assert.equal(
      waitText({ reason: 'busy', until: at + 47_200, attempt: 0, detail: '你已连续上传 10 分钟，有别人在等，1 分钟后继续' }, at),
      '你已连续上传 10 分钟，有别人在等，1 分钟后继续 · 48 秒',
    )
    assert.equal(waitText({ reason: 'busy', until: at + 3000, attempt: 0, detail: '' }, at), '上传通道忙 · 3 秒')
    assert.equal(waitText({ reason: 'busy', until: at - 10, attempt: 0, detail: '上传通道正忙，请稍后再试' }, at), '上传通道正忙，请稍后再试 · 0 秒')
    assert.equal(waitText({ reason: 'retry', until: at + 2000, attempt: 1, detail: '无法连接服务器' }, at), '网络出错，2 秒后第 1 次重试')
    // 一片被断开、网络出错之后问过平台，等一会儿接着传（不停下）
    assert.equal(waitText({ reason: 'resume', until: at + 1000, attempt: 1, detail: '这一片被断开' }, at), '这一片被断开，1 秒后接着传')
    assert.equal(waitText({ reason: 'resume', until: at + 4000, attempt: 3, detail: '网络出错' }, at), '网络出错，4 秒后接着传')
    assert.equal(slowText({ slow: true, chunkSize: 128 << 10 }), '线路较慢，已改用小片（128 KB）')
    assert.equal(slowText({ slow: false, chunkSize: 2 << 20 }), '')
  })

  test('图片尺寸先挡一次：宣传图要正好是图位的宽高、视频封面 992×558（说法同服务端）', () => {
    const slot = { id: 3, title: '迭代ICON', width: 992, height: 558, required: true }
    assert.equal(imageSizeProblem({ role: 'image', slot }, 992, 558), null)
    assert.equal(imageSizeProblem({ role: 'image', slot }, 1000, 1000), '图位 3（迭代ICON）要 992×558，传的是 1000×1000')
    assert.equal(imageSizeProblem({ role: 'image', slot: { ...slot, title: '' } }, 1, 1), '图位 3要 992×558，传的是 1×1')
    assert.equal(imageSizeProblem({ role: 'video_cover' }, 992, 558), null)
    assert.equal(imageSizeProblem({ role: 'video_cover' }, 1280, 720), '视频封面要 992×558（这张 1280×720）')
  })

  test('意见：退回必须写；撤销看 cancel_needs_note；批准可写可不写', () => {
    assert.equal(noteRule('return', none), 'required')
    assert.equal(noteRule('cancel', none), 'optional')
    assert.equal(noteRule('cancel', { cancel_needs_note: true }), 'required')
    assert.equal(noteRule('approve', none), 'optional')
    assert.equal(noteRule('submit', none), 'none')
  })

  test('筛选存在地址栏：不认识的状态当成全部', () => {
    assert.deepEqual(readListView(new URLSearchParams('state=pending&mine=1')), { state: 'pending', mine: true })
    assert.deepEqual(readListView(new URLSearchParams('state=bogus')), { state: '', mine: false })
    const next = writeListView(new URLSearchParams('state=pending&tab=x'), { state: '', mine: true })
    assert.equal(next.toString(), 'tab=x&mine=1')
  })
})

describe('上传：真后端联调补的', () => {
  test('传完的文件先放进手上的详情：同一位置的换掉、详情插图追加、revision 跟上、已用跟着变；已经在里面就不动', () => {
    const pkg = { ...image(1, null, {}), role: 'package' as const, size: 100 }
    const old = { ...image(2, 3, { width: 992, height: 558 }), size: 10 }
    const detail = { id: 7, revision: 4, files: [pkg, old], limits: { ...limits, used: 110 } } as unknown as SubmissionDetail
    const next = withUploadedFile(detail, { ...image(9, 3, { width: 992, height: 558 }), size: 30, submission_revision: 6 })
    assert.deepEqual(
      next.files.map((f) => f.id),
      [1, 9],
    )
    assert.equal(next.revision, 6)
    assert.equal(next.limits.used, 130)
    assert.equal('submission_revision' in (next.files.at(-1) ?? {}), false)
    // 详情插图不换别的，追加
    const withDetail = withUploadedFile(next, { ...image(10, null, {}), role: 'detail_image', size: 5, submission_revision: 7 })
    assert.deepEqual(
      withDetail.files.map((f) => f.id),
      [1, 9, 10],
    )
    // 重新取得更快（文件已经在里面）：原样；revision 旧的不往回改
    assert.equal(withUploadedFile(next, { ...image(9, 3, {}), submission_revision: 1 }), next)
    assert.equal(withUploadedFile(next, { ...image(11, 5, {}), submission_revision: 2 }).revision, 6)
  })

  test('审批信息是哪一轮的：退回之后改了再提交、撤回、提交人自己撤销的，是上一轮的退回', () => {
    assert.equal(reviewRound({ state: 'draft', reviewed_at: null, ended_at: null }), null)
    assert.equal(reviewRound({ state: 'returned', reviewed_at: 100, ended_at: null }), 'returned')
    assert.equal(reviewRound({ state: 'pending', reviewed_at: 100, ended_at: null }), 'previous')
    assert.equal(reviewRound({ state: 'draft', reviewed_at: 100, ended_at: null }), 'previous')
    assert.equal(reviewRound({ state: 'approved', reviewed_at: 200, ended_at: null }), 'current')
    // 审批人撤销：审批时刻和结束时刻同时写；提交人撤销已退回的：审批时刻更早
    assert.equal(reviewRound({ state: 'cancelled', reviewed_at: 300, ended_at: 300 }), 'current')
    assert.equal(reviewRound({ state: 'cancelled', reviewed_at: 100, ended_at: 300 }), 'previous')
    assert.deepEqual(REVIEW_LABEL.previous, { note: '上次的退回意见', meta: '上次退回' })
  })

  test('意见框的名字：提交人撤销自己的写撤销原因（可选），不叫审批意见', () => {
    assert.equal(noteLabel('return', 'required'), '退回原因')
    assert.equal(noteLabel('cancel', 'required'), '撤销原因')
    assert.equal(noteLabel('cancel', 'optional'), '撤销原因（可选）')
    assert.equal(noteLabel('approve', 'optional'), '审批意见（可选）')
  })
})

describe('上传：资料接上网易配置之后', () => {

  test('审批信息是哪一轮的：有 review_decision 时照它，没有时按状态和时刻推', () => {
    assert.equal(reviewRound({ state: 'pending', reviewed_at: 100, ended_at: null, review_decision: 'returned' }), 'previous')
    assert.equal(reviewRound({ state: 'returned', reviewed_at: 100, ended_at: null, review_decision: 'returned' }), 'returned')
    assert.equal(reviewRound({ state: 'cancelled', reviewed_at: 100, ended_at: 300, review_decision: 'cancelled' }), 'current')
    assert.equal(reviewRound({ state: 'cancelled', reviewed_at: 100, ended_at: 300, review_decision: 'returned' }), 'previous')
    assert.equal(reviewRound({ state: 'approved', reviewed_at: 100, ended_at: null, review_decision: 'approved' }), 'current')
    assert.equal(reviewRound({ state: 'draft', reviewed_at: 100, ended_at: null, review_decision: null }), null)
    // 没有这个字段（后端还没给）：照旧推
    assert.equal(reviewRound({ state: 'pending', reviewed_at: 100, ended_at: null }), 'previous')
  })

  test('网易上的状态原文：驳回的是 reject', () => {
    assert.equal(listingStatusLabel('reject'), '审核未通过')
    assert.equal(listingStatusLabel('online'), '已上架')
    assert.equal(listingStatusLabel('weird'), 'weird')
  })
})

describe('上传：手机上的列表', () => {
  const base = { id: 58, kind: 'new' as const, title: '示例作品', component_name: '', account_label: '账号 2', platform: 'pe' as const }

  test('第一行作品名，第二行编号、账号 · 平台、种类', () => {
    assert.deepEqual(uploadCard(base), { title: '示例作品', untitled: false, meta: ['#58', '账号 2 · PE', '新建'] })
  })

  test('没填作品名的写「未填作品名」并标出来；更新的另带不同名的组件', () => {
    assert.deepEqual(uploadCard({ ...base, title: '' }), { title: '未填作品名', untitled: true, meta: ['#58', '账号 2 · PE', '新建'] })
    assert.deepEqual(uploadCard({ ...base, kind: 'update', platform: 'pc', component_name: '示例组件' }).meta, ['#58', '账号 2 · PC', '更新', '示例组件'])
    assert.deepEqual(uploadCard({ ...base, kind: 'update', component_name: '示例作品' }).meta, ['#58', '账号 2 · PE', '更新'])
  })

  test('筛选弹层收起后的小标签：状态、只看我的（看不了全部的人没有「只看我的」）', () => {
    assert.deepEqual(uploadFilterChips({ state: '', mine: false }, true), [])
    assert.deepEqual(uploadFilterChips({ state: 'failed', mine: true }, true), [
      { label: '发送失败', keys: ['state'] },
      { label: '只看我的', keys: ['mine'] },
    ])
    assert.deepEqual(uploadFilterChips({ state: '', mine: true }, false), [])
  })
})
