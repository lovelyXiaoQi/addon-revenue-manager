/*
 * 示例的「提交」假服务端：发往网易（同 internal/submissions 的 send.go、send_guard.go）——can、预览、发送前检查、状态流转、
 * 结果不明之后的核对与再发的条件、算成功。单独一个文件：从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { SendResolveInput } from '@/types/submissions'

import {
  SubmissionRejection,
  checkSendAction,
  sampleSentItemId,
  submissionDetail,
  submissionSendAction,
  submissionSendPreview,
  type SendAction,
  type SubmissionViewer,
} from './submissions.ts'

const viewer = (id: number, nodes: string[]): SubmissionViewer => ({ id, has: (n) => nodes.includes(n), incomeScope: 'all', memberId: null })
const ADMIN = viewer(1, ['uploads.submit', 'uploads.view.own', 'uploads.view.all', 'uploads.review', 'works.operate'])
const REVIEWER = viewer(1, ['uploads.submit', 'uploads.view.own', 'uploads.view.all', 'uploads.review'])

function rejected(run: () => unknown): { status: number; code: string; message: string; extra: unknown } {
  try {
    run()
  } catch (error) {
    if (error instanceof SubmissionRejection) return { status: error.status, code: error.code, message: error.message, extra: error.extra }
    throw error
  }
  throw new Error('没有被拒')
}

const act = (id: number, action: SendAction, input: { pause?: boolean; resolve?: SendResolveInput } = {}) =>
  submissionSendAction(ADMIN, id, submissionDetail(ADMIN, id).revision, action, input)

/** #45 算成功，选核对找到的一件。 */
const markSent45 = (item_id: string) => act(45, 'resolve', { resolve: { revision: 0, decision: 'sent', item_id } })

/** #47 放弃（confirmed 为真时带 confirmed_abandon）。 */
const abandon47 = (confirmed: boolean) => act(47, 'resolve', { resolve: { revision: 0, decision: 'abandon', ...(confirmed ? { confirmed_abandon: true } : {}) } })

describe('can 与状态', () => {
  test('有 works.operate 才有发送的动作；各状态照 sendCan', () => {
    const can = (id: number) => {
      const c = submissionDetail(ADMIN, id).can
      return (['send_preview', 'send', 'send_commit', 'send_cancel', 'send_check', 'send_resolve', 'send_retry', 'send_confirm_queue'] as const).filter((k) => c[k])
    }
    assert.deepEqual(can(35), ['send_preview', 'send'])
    assert.deepEqual(can(37), ['send_preview', 'send_cancel'])
    assert.deepEqual(can(38), ['send_preview', 'send_commit', 'send_cancel'])
    assert.deepEqual(can(39), ['send_preview'])
    assert.deepEqual(can(40), ['send_preview'])
    assert.deepEqual(can(41), ['send_preview', 'send'])
    assert.deepEqual(can(44), ['send_preview', 'send_check'])
    assert.deepEqual(can(45), ['send_preview', 'send_check', 'send_resolve'])
    assert.deepEqual(can(46), ['send_preview', 'send_check', 'send_resolve', 'send_retry'])
    // 等确认排队：不能取消（审批人也不能撤销），只能核对后定结论
    assert.deepEqual(can(47), ['send_preview', 'send_check', 'send_resolve'])
    assert.equal(submissionDetail(ADMIN, 47).can.cancel, false)
    // 放弃了的：已撤销，带着 send
    const gone = submissionDetail(ADMIN, 49)
    assert.deepEqual([gone.state, gone.send?.abandoned, gone.send?.abandoned_at !== null, can(49)], ['cancelled', true, true, []])
    // 没有 works.operate 的审批人：只看状态
    const r = submissionDetail(REVIEWER, 38).can
    assert.equal(r.send_preview || r.send_commit || r.send_cancel, false)
    // 发送失败：提交人能撤回到草稿；审批人撤销发送失败、等确认排队的要写原因；发送中、结果不明不能撤销
    assert.deepEqual([submissionDetail(ADMIN, 41).can.withdraw, submissionDetail(ADMIN, 42).can.cancel, submissionDetail(ADMIN, 42).can.cancel_needs_note], [true, true, true])
    assert.deepEqual([submissionDetail(ADMIN, 37).can.cancel, submissionDetail(ADMIN, 44).can.cancel], [false, false])
  })

  test('详情的 send：阶段、文件进度、当前文件；已传到网易的作品编号与版本；结果不明的 retry', () => {
    const up = submissionDetail(ADMIN, 37).send
    assert.deepEqual([up?.phase, up?.files_done, up?.files_total, up?.current?.name, up?.current?.sent], ['uploading', 4, 6, 'trailer.mp4', Math.floor(7.4 * (1 << 20))])
    const sent = submissionDetail(ADMIN, 40).send
    assert.deepEqual([sent?.item_id, sent?.item_status, sent?.item_version, sent?.phase], ['4620640293817465532', 'reviewing', '1.3', ''])
    const unknown = submissionDetail(ADMIN, 44).send
    assert.deepEqual([unknown?.retry?.blocked, unknown?.retry?.clean_checks, unknown?.retry?.checks_needed, unknown?.retry?.wait_seconds], ['retry_too_soon', 0, 2, 22 * 60])
    assert.equal(submissionDetail(ADMIN, 40).send?.retry, null)
  })
})

describe('预览', () => {
  test('新建：文件按正文的先后、回执是占位；提示新建不带折扣、主包 / 副包不随发送写出；未核实的写法', () => {
    const p = submissionSendPreview(ADMIN, 35)
    assert.deepEqual([p.kind, p.method, p.path, p.base_from, p.blockers, p.warnings], ['new', 'POST', 'items/categories/pe/upload', 'none', [], ['new_discount_not_sent', 'dlc_not_sent']])
    assert.equal(p.body?.dlc_info, undefined)
    assert.deepEqual(
      p.files.map((f) => [f.role, f.slot, f.secure, f.uploaded]),
      [
        ['package', null, true, false],
        ['image', 3, false, false],
        ['image', 5, false, false],
        ['image', 6, false, false],
        ['video', null, false, false],
        ['video_cover', null, false, false],
        ['detail_image', null, false, false],
      ],
    )
    assert.match(JSON.stringify(p.body?.res), /回执原文：文件 #3501/)
    // 新建里钻石定价、模组标签、视频、授权证明、详情插图真机核实过：不再列
    assert.deepEqual(p.unverified, [])
    assert.equal(p.sent_body, null)
  })

  test('更新：合在审批时的现状上；审批后网易那边变了的（这次也改了的会盖掉）；改的键、去掉的键', () => {
    const p = submissionSendPreview(ADMIN, 36)
    assert.deepEqual([p.kind, p.base_from], ['update', 'snapshot'])
    assert.deepEqual(
      p.drifted.map((d) => [d.key, d.overwritten]),
      [
        ['mod_version', false],
        ['tags', true],
      ],
    )
    assert.deepEqual(p.changed_keys, ['info', 'update_summary', 'tags', 'channel', 'res'])
    assert.ok(p.removed_keys.includes('dlc_info'))
    assert.ok(p.unverified.some((u) => u.key === 'channel'))
  })

  test('发送前检查：没写是否原创；网易账号停用、同步生成电脑版没核实；发送时 409 send_blocked 带 reasons', () => {
    assert.deepEqual(submissionSendPreview(ADMIN, 28).blockers, ['is_original'])
    assert.deepEqual(submissionSendPreview(ADMIN, 48).blockers, ['account_inactive', 'sync_pc_unverified'])
    const r = rejected(() => act(48, 'send'))
    assert.deepEqual([r.status, r.code, r.extra], [409, 'send_blocked', { reasons: ['account_inactive', 'sync_pc_unverified'] }])
    // 失败之后的上一次发出去的正文
    assert.equal(submissionSendPreview(ADMIN, 41).sent_body?.item_name, '红石电路教学包')
    assert.equal(rejected(() => submissionSendPreview(ADMIN, 31)).code, 'bad_state')
  })
})

describe('流转', () => {
  test('发往网易 → 传文件中 → 待确认 → 确认 → 写作品中 → 已传到网易（新建拿到作品编号）；同一个网易账号同时只发一份', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    const started = act(35, 'send', { pause: true })
    assert.deepEqual([started.state, started.send?.phase, started.send?.files_total], ['sending', 'uploading', 7])
    assert.equal(rejected(() => checkSendAction(ADMIN, 41, submissionDetail(ADMIN, 41).revision, 'send')).code, 'send_busy')
    t.mock.timers.tick(3000)
    const mid = submissionDetail(ADMIN, 35)
    assert.deepEqual([mid.send?.phase, mid.send?.files_done, mid.send?.current?.role], ['uploading', 0, 'package'])
    assert.ok((mid.send?.current?.sent ?? 0) > 8 * (1 << 20))
    t.mock.timers.tick(20_000)
    const waiting = submissionDetail(ADMIN, 35)
    assert.deepEqual([waiting.send?.phase, waiting.send?.files_done, waiting.can.send_commit, waiting.can.send_cancel], ['awaiting_commit', 7, true, true])
    assert.ok(submissionSendPreview(ADMIN, 35).files.every((f) => f.uploaded))
    assert.equal(act(35, 'commit').send?.phase, 'committing')
    t.mock.timers.tick(1500)
    assert.deepEqual([submissionDetail(ADMIN, 35).send?.phase, submissionDetail(ADMIN, 35).can.send_cancel], ['writing', false])
    t.mock.timers.tick(3000)
    const done = submissionDetail(ADMIN, 35)
    assert.deepEqual([done.state, done.send?.result, done.send?.item_id, done.send?.item_status, done.ended_at !== null], ['sent', 'ok', sampleSentItemId(35), 'init', true])
    assert.ok(submissionSendPreview(ADMIN, 35).sent_body)
  })

  test('取消：传文件中回到已批准，传过的回执留着；等确认排队不能取消，「确认排队」一律 409 queue_confirm_unverified', () => {
    const back = act(37, 'cancel')
    assert.deepEqual([back.state, back.send?.files_done, back.can.send], ['approved', 4, true])
    assert.equal(rejected(() => act(47, 'confirm-queue')).code, 'queue_confirm_unverified')
    assert.equal(rejected(() => act(47, 'cancel')).code, 'bad_state')
  })

  test('结果不明（新建）：没核对 409 check_required；等够 30 分钟、两次相隔 5 分钟的有效核对、带确认字段才能再发', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    const retry: SendResolveInput = { revision: 0, decision: 'retry', confirmed_not_on_netease: true }
    const resolve = (input: SendResolveInput) => act(44, 'resolve', { resolve: { ...input, revision: submissionDetail(ADMIN, 44).revision } })
    assert.equal(rejected(() => resolve(retry)).code, 'check_required')
    assert.equal(rejected(() => resolve({ revision: 0, decision: 'abandon', confirmed_abandon: true })).code, 'check_required')
    const early = act(44, 'check')
    assert.deepEqual([early.send?.check?.outcome, early.send?.retry?.clean_checks, early.send?.retry?.blocked], ['none', 0, 'retry_too_soon'])
    const soon = rejected(() => resolve(retry))
    assert.deepEqual([soon.code, (soon.extra as { retry_after?: number } | null)?.retry_after], ['retry_too_soon', 22 * 60])
    // 没找到作品：不能算成功（新建要选核对找到的一件）
    assert.equal(rejected(() => resolve({ revision: 0, decision: 'sent' })).code, 'bad_item_id')
    t.mock.timers.tick(23 * 60 * 1000)
    const first = act(44, 'check').send?.retry
    assert.deepEqual([first?.clean_checks, first?.blocked], [1, 'checks_required'])
    assert.ok((first?.next_check_at ?? 0) > 0)
    t.mock.timers.tick(5 * 60 * 1000)
    const second = act(44, 'check')
    assert.deepEqual([second.send?.retry?.clean_checks, second.send?.retry?.allowed, second.can.send_retry], [2, true, true])
    assert.equal(rejected(() => resolve({ revision: 0, decision: 'retry' })).code, 'confirmation_required')
    const again = resolve(retry)
    assert.deepEqual([again.state, again.send?.phase, again.send?.check], ['sending', 'awaiting_commit', null])
  })

  test('结果不明（新建）：核对找到了同名的一件，算成功选它；凭地址认出来的在，只凭 md5 的、不在核对结果里的编号都 400 bad_item_id', () => {
    // 再核对一次：平台认出来的（只凭 md5 的排前面、凭地址的）、认不出、不是它，认出来的只能算成功
    const d = act(45, 'check')
    assert.deepEqual(
      [d.send?.check?.outcome, d.send?.check?.found.map((f) => `${f.match}${f.match_by ? `/${f.match_by}` : ''}`)],
      ['matched', ['same/md5', 'same/url', 'unknown', 'different', 'different']],
    )
    assert.deepEqual([d.send?.check?.can_mark_sent, d.send?.retry?.blocked], [true, 'found_on_netease'])
    assert.equal(rejected(() => markSent45('4620000000000000001')).code, 'bad_item_id')
    // 同一次里有凭地址认出来的：只凭 md5 的那件不能选（带了确认也不行）
    assert.equal(rejected(() => act(45, 'resolve', { resolve: { revision: 0, decision: 'sent', item_id: '4620998812034572207', confirmed_platform_created: true } })).code, 'bad_item_id')
    const sent = markSent45('4620998812034573301')
    assert.deepEqual([sent.state, sent.send?.item_id], ['sent', '4620998812034573301'])
  })

  test('结果不明（更新）：核对过、没生效：带确认字段再发，回到待确认', () => {
    const d = submissionDetail(ADMIN, 46)
    assert.deepEqual([d.send?.check?.outcome, d.send?.check?.diffs.length, d.send?.retry?.allowed], ['not_applied', 3, true])
    const again = act(46, 'resolve', { resolve: { revision: 0, decision: 'retry', confirmed_not_on_netease: true } })
    assert.deepEqual([again.state, again.send?.phase], ['sending', 'awaiting_commit'])
  })

  test('等确认排队：核对时作品列表不完整（不算有效核对），再发被挡 list_incomplete；放弃要带 confirmed_abandon，之后是已撤销、带着 send', () => {
    const d = submissionDetail(ADMIN, 47)
    assert.deepEqual([d.send?.check?.list_incomplete, d.send?.retry?.blocked, d.send?.retry?.clean_checks], [true, 'list_incomplete', 0])
    assert.equal(rejected(() => abandon47(false)).code, 'confirmation_required')
    const gone = abandon47(true)
    assert.deepEqual([gone.state, gone.send?.abandoned, gone.ended_at !== null, gone.can.send_preview, gone.can.send_check], ['cancelled', true, true, false, false])
  })
})
