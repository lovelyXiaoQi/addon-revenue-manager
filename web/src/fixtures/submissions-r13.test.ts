/*
 * 示例的「提交」假服务端：评审修复 r13 带来的发往网易的变化（同 internal/submissions，提交 80ca006）——同一个资源包已经由同账号
 * 另一份提交建成了作品（package_already_created，带确认放行）、那一条已经认领了作品而资源包一样（same_work_claimed：只能放弃）、
 * 认出来的那件和这一份同名时不能定成另一件作品（same_name_as_found）、未提审而对不上的认成「不是它」。单独一个文件：从没动过的
 * 示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { SendCheck, SendCheckItem, SendResolveInput, UncertainRef } from '@/types/submissions'

import { checkResolveInput, type SendEnv, type SendSubject } from './submission-send.ts'
import { SubmissionRejection, checkSendAction, submissionDetail, submissionSendAction, submissionSendPreview, type SendAction, type SubmissionViewer } from './submissions.ts'

const viewer = (id: number, nodes: string[]): SubmissionViewer => ({ id, has: (n) => nodes.includes(n), incomeScope: 'all', memberId: null })
const ADMIN = viewer(1, ['uploads.submit', 'uploads.view.own', 'uploads.view.all', 'uploads.review', 'works.operate'])

function rejected(run: () => unknown): { status: number; code: string; message: string; extra: unknown } {
  try {
    run()
  } catch (error) {
    if (error instanceof SubmissionRejection) return { status: error.status, code: error.code, message: error.message, extra: error.extra }
    throw error
  }
  throw new Error('没有被拒')
}

const act = (id: number, action: SendAction, input: { resolve?: SendResolveInput } = {}) => submissionSendAction(ADMIN, id, submissionDetail(ADMIN, id).revision, action, input)
const resolve = (id: number, input: Omit<SendResolveInput, 'revision'>) => act(id, 'resolve', { resolve: { revision: 0, ...input } })

describe('同一个资源包已经建成了作品（package_already_created）', () => {
  test('发送前检查、预览里挡着，说出是哪份提交建成的哪件；不带确认 409 send_blocked，带 confirmed_same_package 放行', () => {
    const p = submissionSendPreview(ADMIN, 43)
    assert.deepEqual(p.blockers, ['package_already_created'])
    assert.match(p.blocker_details.package_already_created ?? '', /提交 #52 .*…0015.*在发送的确认框里勾选$/)
    const r = rejected(() => checkSendAction(ADMIN, 43, submissionDetail(ADMIN, 43).revision, 'send'))
    assert.deepEqual([r.code, r.extra], ['send_blocked', { reasons: ['package_already_created'] }])
    const d = submissionSendAction(ADMIN, 43, submissionDetail(ADMIN, 43).revision, 'send', { pause: true, confirmedSamePackage: true })
    assert.equal(d.state, 'sending')
    // 别的新建、更新都不挡
    assert.ok(!submissionSendPreview(ADMIN, 35).blockers.includes('package_already_created'))
  })
})

describe('那一条已经认领了作品、资源包一样（same_work_claimed）', () => {
  test('不能再发、不能算成功、不能定成另一件作品，只能放弃；核对之后照旧', () => {
    const d = submissionDetail(ADMIN, 58)
    assert.deepEqual(
      [d.state, d.send?.check?.uncertain_create?.claimed, d.send?.check?.can_mark_sent, d.send?.retry?.blocked, d.can.send_retry, d.can.send_different_work],
      ['unknown', true, false, 'same_work_claimed', false, false],
    )
    assert.match(d.send?.retry?.reason ?? '', /只能放弃/)
    for (const decision of ['sent', 'retry', 'different_work'] as const) {
      assert.equal(rejected(() => resolve(58, { decision, confirmed_not_on_netease: true, confirmed_different_work: true })).code, 'same_work_claimed', decision)
    }
    const checked = act(58, 'check')
    assert.deepEqual([checked.send?.check?.uncertain_create?.claimed, checked.send?.check?.found.map((x) => x.name), checked.send?.check?.can_mark_sent], [true, ['牧场仓库'], false])
    assert.equal(resolve(58, { decision: 'abandon', confirmed_abandon: true }).state, 'cancelled')
  })
})

describe('认出来的那件和这一份同名（same_name_as_found）', () => {
  const found: SendCheckItem = { item_id: '4620998812034573301', name: '像素家具 · 厨房篇', status: 'init', create_time: '', same_name: true, after_write: true, recorded: false, match: 'same', match_by: 'url', match_reason: '' }
  const ref: UncertainRef = { id: 1, submission_id: 45, item_name: '像素家具 · 厨房篇', first_write_at: 0, resolution: '', same_work: false, claimed: false }
  const subject = (title: string) =>
    ({
      kind: 'new',
      form: { item_name: title },
      send: { writes: 0, uncertainCreateId: 1, check: { found: [found], uncertain_create: ref } as unknown as SendCheck },
    }) as unknown as SendSubject
  const env = {
    now: () => 0,
    reject: (status: number, code: string, detail: string) => {
      throw new SubmissionRejection(status, code, detail)
    },
    uncertain: { ref: () => ref },
  } as unknown as SendEnv

  test('定成另一件作品：同名 409 same_name_as_found（要另建先改名）；不同名的照常往下判', () => {
    const input: SendResolveInput = { revision: 0, decision: 'different_work', confirmed_different_work: true }
    assert.equal(rejected(() => checkResolveInput(subject(' 像素家具  · 厨房篇 '), env, input)).code, 'same_name_as_found')
    assert.doesNotThrow(() => checkResolveInput(subject('像素家具 · 客厅篇'), env, input))
  })
})

describe('核对里的「不是它」', () => {
  test('未提审、资源包和文件地址都对不上的认成不是它；不是未提审的照旧认不出', () => {
    const d = submissionDetail(ADMIN, 45)
    const bedroom = d.send?.check?.found.find((x) => x.name === '像素家具 · 卧室篇')
    assert.deepEqual([bedroom?.match, bedroom?.status], ['different', 'init'])
    assert.equal(submissionDetail(ADMIN, 50).send?.error_code, 'uncertain_create_unresolved')
  })
})
