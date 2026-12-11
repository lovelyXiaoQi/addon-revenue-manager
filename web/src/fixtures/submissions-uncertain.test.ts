/*
 * 示例的「提交」假服务端：评审修复 r11 带来的发往网易的变化（同 internal/submissions，提交 2d570a9）——发起人的名字、新建传到网易
 * 之后的组件、写之前被账号名下未了结的新建挡住（认出了那次建成的作品：算成功并选中它 / 这是另一件作品；认不出：发送失败）、模组
 * 标签的上限、网易上是副包 / 主包的更新、新建的未核实清单是空的。单独一个文件：从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { SendResolveInput } from '@/types/submissions'

import { NOW } from './now.ts'
import { SubmissionRejection, sampleSubmissionLocks, submissionDetail, submissionSendAction, submissionSendPreview, type SendAction, type SubmissionViewer } from './submissions.ts'
import { sampleUncertainCreates } from './uncertain-creates.ts'

const viewer = (id: number, nodes: string[]): SubmissionViewer => ({ id, has: (n) => nodes.includes(n), incomeScope: 'all', memberId: null })
const ADMIN = viewer(1, ['uploads.submit', 'uploads.view.own', 'uploads.view.all', 'uploads.review', 'works.operate'])

function rejected(run: () => unknown): { status: number; code: string; message: string } {
  try {
    run()
  } catch (error) {
    if (error instanceof SubmissionRejection) return { status: error.status, code: error.code, message: error.message }
    throw error
  }
  throw new Error('没有被拒')
}

const act = (id: number, action: SendAction, input: { resolve?: SendResolveInput } = {}) => submissionSendAction(ADMIN, id, submissionDetail(ADMIN, id).revision, action, input)
const resolve = (id: number, input: Omit<SendResolveInput, 'revision'>) => act(id, 'resolve', { resolve: { revision: 0, ...input } })
const openOn = (accountId: number) =>
  sampleUncertainCreates({ id: 1, operate: true }, accountId, { now: () => NOW, submissionState: (id) => sampleSubmissionLocks().find((x) => x.id === id)?.state ?? '' }).items.map((x) => x.id)

describe('send 对象', () => {
  test('发起人的名字照 started_by_name；新建传到网易之后提交的组件是挂上的上架项的', () => {
    assert.equal(submissionDetail(ADMIN, 41).send?.started_by_name, '管理员')
    const conveyor = submissionDetail(ADMIN, 52)
    assert.deepEqual([conveyor.kind, conveyor.listing_id, conveyor.component_id, conveyor.component_name], ['new', null, 15, '传送带扩展包'])
  })

  test('被账号名下没了结的新建挡住、认不出：发送失败，uncertain_create_id 是哪一条', () => {
    const d = submissionDetail(ADMIN, 50)
    assert.deepEqual([d.state, d.send?.error_code, d.send?.uncertain_create_id], ['failed', 'uncertain_create_unresolved', 3])
  })
})

describe('写之前认出账号名下那次结果不明的新建建成的作品（uncertain_create_found）', () => {
  test('结果不明：核对里是那一条和认出来的那件；不能再发；资源包不一样时能定成另一件作品', () => {
    const d = submissionDetail(ADMIN, 51)
    assert.deepEqual([d.state, d.send?.writes, d.send?.error_code, d.send?.uncertain_create_id], ['unknown', 0, 'uncertain_create_found', 1])
    assert.deepEqual(d.send?.check?.uncertain_create, { id: 1, submission_id: 45, item_name: '像素家具 · 厨房篇', first_write_at: NOW - 60 * 60, resolution: '', same_work: false, claimed: false })
    // 只凭 md5 的排在前面，凭地址认出来的是后面那件
    assert.deepEqual(
      d.send?.check?.found.filter((x) => x.match === 'same').map((x) => [x.item_id, x.match_by]),
      [
        ['4620998812034572207', 'md5'],
        ['4620998812034573301', 'url'],
      ],
    )
    assert.deepEqual([d.send?.retry?.allowed, d.send?.retry?.blocked], [false, 'uncertain_create_found'])
    assert.deepEqual([d.can.send_resolve, d.can.send_different_work, d.can.send_retry], [true, true, false])
    // 资源包一样：只能算成功并选中它
    assert.equal(submissionDetail(ADMIN, 53).can.send_different_work, false)
  })

  test('算成功：那一条的提交（#45）还没定结论 409 uncertain_create_open；再发 409 uncertain_create_found', () => {
    assert.equal(rejected(() => resolve(51, { decision: 'sent' })).code, 'uncertain_create_open')
    assert.equal(rejected(() => resolve(51, { decision: 'retry', confirmed_not_on_netease: true })).code, 'uncertain_create_found')
  })

  test('这是另一件作品：要带确认；资源包一样 409 same_work；编号不是认出来的那件 400 bad_item_id；不是这种情形 409 not_applicable', () => {
    assert.equal(rejected(() => resolve(51, { decision: 'different_work' })).code, 'confirmation_required')
    assert.equal(rejected(() => resolve(51, { decision: 'different_work', item_id: '4620998812034574418', confirmed_different_work: true })).code, 'bad_item_id')
    assert.equal(rejected(() => resolve(53, { decision: 'different_work', confirmed_different_work: true })).code, 'same_work')
    assert.equal(rejected(() => resolve(45, { decision: 'different_work', confirmed_different_work: true })).code, 'not_applicable')
  })

  test('定成另一件作品：那一条了结（选中认出来的那件），这一份回到待确认、照常发', () => {
    assert.deepEqual(openOn(1), [1, 2])
    const d = resolve(51, { decision: 'different_work', confirmed_different_work: true })
    assert.deepEqual([d.state, d.send?.phase, d.send?.uncertain_create_id, d.send?.check], ['sending', 'awaiting_commit', null, null])
    assert.deepEqual(openOn(1), [2])
  })

  test('算成功并选中一件（资源包一样的那份，只凭资源包 md5 认出两件）：要用 item_id 指明、带 confirmed_platform_created；已传到网易、那一条一并了结', () => {
    const found = submissionDetail(ADMIN, 53).send?.check?.found ?? []
    assert.deepEqual(
      found.map((x) => [x.match, x.match_by]),
      [
        ['same', 'md5'],
        ['same', 'md5'],
      ],
    )
    assert.match(submissionDetail(ADMIN, 53).send?.reason ?? '', /有 2 件只凭资源包的 md5 认出来的作品/)
    const code = (input: Omit<SendResolveInput, 'revision'>) => (({ status, code: c }) => [status, c])(rejected(() => resolve(53, input)))
    assert.deepEqual(code({ decision: 'sent', confirmed_platform_created: true }), [400, 'item_id_required'])
    assert.deepEqual(code({ decision: 'sent', item_id: '4620998812034573301', confirmed_platform_created: true }), [400, 'bad_item_id'])
    assert.deepEqual(code({ decision: 'sent', item_id: '4620358102660089902' }), [400, 'confirmation_required'])
    const d = resolve(53, { decision: 'sent', item_id: '4620358102660089902', confirmed_platform_created: true })
    assert.deepEqual([d.state, d.send?.item_id], ['sent', '4620358102660089902'])
    assert.deepEqual(openOn(1), [])
  })
})

describe('发送前检查', () => {
  test('模组标签超过上限：提交审批前挡（标签那一项）、发送前挡（tags）', () => {
    const draft = submissionDetail(ADMIN, 55)
    assert.ok(draft.blockers.includes('tags'))
    assert.match(draft.blocker_details?.tags ?? '', /模组标签最多 3 个/)
    const p = submissionSendPreview(ADMIN, 54)
    assert.ok(p.blockers.includes('tags'))
    assert.match(p.blocker_details.tags ?? '', /最多 3 个（现在 5 个）/)
    assert.equal(rejected(() => act(54, 'send')).code, 'send_blocked')
  })

  test('网易上是副包 / 主包的作品不发更新（dlc_roundtrip_unverified）；新建的未核实清单是空的', () => {
    const steam = submissionDetail(ADMIN, 56)
    assert.deepEqual([steam.state, steam.send?.error_code], ['failed', 'dlc_roundtrip_unverified'])
    assert.ok(submissionSendPreview(ADMIN, 56).blockers.includes('dlc_roundtrip_unverified'))
    assert.deepEqual(submissionSendPreview(ADMIN, 54).unverified, [])
  })
})

describe('回执的年龄（r12）', () => {
  test('待确认给出最早一份回执的时刻和有效期（加 2 小时）；预览里也有', () => {
    const d = submissionDetail(ADMIN, 38)
    assert.equal(d.send?.receipts_valid_until, (d.send?.receipts_oldest_at ?? 0) + 2 * 3600)
    assert.equal(submissionSendPreview(ADMIN, 38).receipts_valid_until, d.send?.receipts_valid_until)
    assert.deepEqual([submissionDetail(ADMIN, 54).send ?? null, submissionDetail(ADMIN, 57).send?.receipts_oldest_at], [null, null])
  })

  test('过了有效期再确认：409 receipts_stale（在身份确认之前），状态收成发送失败、回执作废，能重新发送', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    t.mock.timers.tick(3 * 60 * 1000)
    const r = rejected(() => act(38, 'commit'))
    assert.equal(r.code, 'receipts_stale')
    const d = submissionDetail(ADMIN, 38)
    assert.deepEqual([d.state, d.send?.error_code, d.send?.files_done, d.can.send], ['failed', 'receipts_stale', 0, true])
    assert.equal(submissionDetail(ADMIN, 57).send?.error_code, 'receipts_stale')
  })

  test('主包 / 副包不随新建写出的提示照后端的新说法', () => {
    assert.match(submissionSendPreview(ADMIN, 35).warning_details.dlc_not_sent ?? '', /在作品操作里「挂到主包」/)
  })
})
