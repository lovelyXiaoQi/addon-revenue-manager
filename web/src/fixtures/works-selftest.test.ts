/*
 * 示例的假服务端：自测、取消自测（同 internal/works/selftest_price.go，提交 384a8e0）——能做什么、预览（不读网易：方法、路径、正文、
 * 两种方式的叫法）、两种方式的成功、要排队 → 确认 → 生效、结果不明 → 核对、取消自测、自测中的作品不能提审与删除。
 * 单独一个文件：从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { WorkRejection, checkWorkStart, sampleCheckWork, sampleConfirmWorkQueue, sampleResolveWork, sampleStartWork, sampleWork, sampleWorkPreview, type WorkViewer } from './works.ts'

const ADMIN: WorkViewer = { id: 1, name: '管理员', operate: true }

function rejected(run: () => unknown): { status: number; code: string } {
  try {
    run()
  } catch (error) {
    if (error instanceof WorkRejection) return { status: error.status, code: error.code }
    throw error
  }
  throw new Error('没有被拒')
}

const LIGHTHOUSE = '4620358102665120024'
const codes = (listingId: number, kind: 'apply_review' | 'delete' | 'self_test' | 'cancel_self_test') => sampleWork(ADMIN, listingId).can.blockers[kind].map((b) => b.code)

describe('能做什么、预览', () => {
  test('未提审的能自测、不能取消自测；can 与 blockers 是十个键', () => {
    const w = sampleWork(ADMIN, 241)
    assert.deepEqual([w.can.self_test, w.can.cancel_self_test], [true, false])
    assert.deepEqual(codes(241, 'cancel_self_test'), ['status_not_allowed'])
    assert.equal(Object.keys(w.can.blockers).length, 10)
  })

  test('自测的预览：PUT …/self-test-apply，正文带选的方式；两种方式的叫法；未核实的三条（含自测的确认排队）；取消自测发 {}', () => {
    const p = sampleWorkPreview(ADMIN, 241, { kind: 'self_test' })
    assert.deepEqual([p.method, p.path, p.body, p.pass_check], ['PUT', `items/categories/pe/${LIGHTHOUSE}/self-test-apply`, { is_check_apply: false, self_test_pass_check: false }, false])
    assert.deepEqual(
      p.self_test_modes?.map((m) => [m.pass_check, m.label]),
      [
        [false, '机审自测'],
        [true, '免机审自测'],
      ],
    )
    assert.deepEqual(
      p.unverified.map((u) => u.key),
      ['self-test-apply 的正文', '两种自测的差别', '自测的确认排队（is_check_apply: true）'],
    )
    assert.deepEqual(sampleWorkPreview(ADMIN, 241, { kind: 'self_test', pass_check: true }).body, { is_check_apply: false, self_test_pass_check: true })
    const cancel = sampleWorkPreview(ADMIN, 271, { kind: 'cancel_self_test' })
    assert.deepEqual([cancel.method, cancel.path, cancel.body, cancel.self_test_modes], ['PUT', 'items/categories/pe/4620358102665120027/cancel_self_test', {}, []])
    assert.equal(rejected(() => sampleWorkPreview(ADMIN, 241, { kind: 'apply_review', pass_check: true })).code, 'bad_pass_check')
  })
})

describe('流转', () => {
  test('免机审自测 → 已生效（自测准备中）：提审、删除作品被挡住；取消自测 → 已生效（回到待提交审核）', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    const started = sampleStartWork(ADMIN, 241, { kind: 'self_test', pass_check: true })
    assert.deepEqual([started.state, started.pass_check, started.self_test_mode, started.kind_label], ['pending', true, '免机审自测', '自测'])
    t.mock.timers.tick(1600)
    assert.deepEqual(sampleWork(ADMIN, 241).operations[0]?.request, { is_check_apply: false, self_test_pass_check: true })
    t.mock.timers.tick(2100)
    const w = sampleWork(ADMIN, 241)
    assert.deepEqual([w.operations[0]?.state, w.status, w.can.cancel_self_test, w.can.apply_review, w.can.delete], ['done', 'self_test_prepare', true, false, false])
    assert.deepEqual([codes(241, 'apply_review'), codes(241, 'delete')], [['status_not_allowed'], ['status_not_allowed']])
    sampleStartWork(ADMIN, 241, { kind: 'cancel_self_test' })
    t.mock.timers.tick(1600)
    assert.deepEqual(sampleWork(ADMIN, 241).operations[0]?.request, {})
    t.mock.timers.tick(2100)
    const back = sampleWork(ADMIN, 241)
    assert.deepEqual([back.operations[0]?.kind, back.operations[0]?.state, back.status, back.can.self_test], ['cancel_self_test', 'done', 'init', true])
  })

  test('机审自测要排队确认（离第一次请求满 3 分钟）→ 确认排队 → 带 is_check_apply: true 再发 → 已生效（自测中）', (t) => {
    t.mock.timers.enable({ apis: ['Date'], now: Date.now() })
    const queued = sampleWork(ADMIN, 281).operations[0]
    assert.deepEqual([queued?.kind, queued?.state, queued?.self_test_mode, queued?.queue_length, queued?.can.confirm_queue], ['self_test', 'queue_confirm', '机审自测', 3, true])
    assert.ok(queued?.unverified.some((u) => u.key === '自测的确认排队（is_check_apply: true）'))
    sampleConfirmWorkQueue(ADMIN, 281, 26)
    t.mock.timers.tick(1600)
    assert.deepEqual(sampleWork(ADMIN, 281).operations[0]?.request, { is_check_apply: true, self_test_pass_check: false })
    t.mock.timers.tick(2100)
    const w = sampleWork(ADMIN, 281)
    assert.deepEqual([w.operations[0]?.state, w.operations[0]?.attempts, w.status], ['done', 2, 'self_test'])
  })

  test('结果不明 → 核对（网易上已是自测准备中：生效了）→ 定结论；之后能取消自测', () => {
    assert.equal(sampleWork(ADMIN, 271).can.cancel_self_test, false)
    const checked = sampleCheckWork(ADMIN, 271, 25)
    assert.deepEqual([checked.check?.outcome, checked.check?.status, checked.can.resolve_done], ['effective', 'self_test_prepare', true])
    assert.equal(sampleResolveWork(ADMIN, 271, 25, 'done').state, 'done')
    assert.equal(sampleWork(ADMIN, 271).can.cancel_self_test, true)
  })

  test('只对未提审的作品：别的状态 409 work_blocked', () => {
    assert.equal(rejected(() => checkWorkStart(ADMIN, 191, { kind: 'self_test' })).code, 'work_blocked')
  })
})
