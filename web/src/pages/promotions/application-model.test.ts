import assert from 'node:assert/strict'
import { test } from 'node:test'

import type { ApplicationReview, OperationState, PromotionOperation } from '../../types/promotions.ts'
import { OPERATION_STATES, STEPS, accountHold, addProgress, approvalFor, changedOperations, countdown, holdView, holdsAccount, mayResolve, newResults, operationStates, operationSteps, resolvableAt, resultText, running } from './application-model.ts'

const operation: PromotionOperation = {
  id: 'operation', automatic: false, account_id: 1, component_id: 12, item_id: '4600000000000000001', item_name: '作品', version: 2,
  start_time: 1797782400, state: 'checking', reason: '', attempt: 0, application_id: '', receipt_conflict: false,
  release_at: 0, expires_at: 1500, sent_at: 0, created_at: 900, updated_at: 900,
}

const review: ApplicationReview = {
  account_id: 1, component_id: 12, item_id: operation.item_id, item_name: '作品', version: 2, start_time: 1797782400,
  used: 1, weekly_cap: 3, label: '账号', ticket: 'opaque', expires_at: 1500, image_sha256: 'a'.repeat(64),
  feature: '特色', activity: '活动', update: '更新', extra: '', recent_tip: '', repeat_tip: '',
}

test('只有发送处理中的阶段才轮询，等确认和结果不明继续锁住开发者的名额', () => {
  for (const state of Object.keys(OPERATION_STATES) as OperationState[]) {
    const op = { ...operation, state }
    assert.equal(running(op), ['checking', 'uploading', 'submitting', 'verifying'].includes(state))
    assert.equal(holdsAccount(op), !['done', 'failed', 'cancelled'].includes(state))
  }
})

test('单件确认只发送核对票据和对应的确认意愿，无法重写图文或展示周', () => {
  const first = approvalFor(review, true, true)
  assert.deepEqual(first, { ticket: 'opaque', confirmed: true, recent_acknowledged: false, repeat_acknowledged: false })
  const warned = { ...review, recent_tip: '近期提示' }
  assert.equal(approvalFor(warned, true, false).recent_acknowledged, false)
  assert.equal(approvalFor(warned, true, true).repeat_acknowledged, false)
  const repeat = { ...warned, repeat_tip: '继续申请' }
  assert.deepEqual(approvalFor(repeat, true, true), { ...first, recent_acknowledged: true, repeat_acknowledged: true })
})

test('回执冲突、已有编号或等待期未满不能直接核实未受理', () => {
  const missing: PromotionOperation = { ...operation, state: 'unknown', sent_at: 1000, release_at: 1600 }
  assert.equal(mayResolve(missing, 1599), false)
  assert.equal(mayResolve(missing, 1600), true)
  assert.equal(mayResolve({ ...missing, receipt_conflict: true }, 2000), false)
  assert.equal(mayResolve({ ...missing, application_id: 'x' }, 2000), false)
  assert.equal(mayResolve({ ...missing, release_at: 0 }, 2000), false)
  assert.equal(mayResolve({ ...missing, state: 'confirm' }, 2000), false)
})

test('等待期没满时也给出可以核实的时刻，不能这样核实的给 0', () => {
  const missing: PromotionOperation = { ...operation, state: 'unknown', sent_at: 1000, release_at: 1600 }
  assert.equal(resolvableAt(missing), 1600)
  for (const change of [{ receipt_conflict: true }, { application_id: 'x' }, { release_at: 0 }, { state: 'confirm' as const }, { state: 'done' as const }]) {
    assert.equal(resolvableAt({ ...missing, ...change }), 0)
  }
})

test('提交后不知道网易是否受理叫「结果不明」，和全站一致', () => {
  assert.deepEqual(OPERATION_STATES.unknown, { label: '结果不明', tone: 'bad' })
  assert.ok(Object.values(OPERATION_STATES).every((s) => !s.label.includes('待核实')))
})

test('占着账号的一笔：结果不明优先于等确认和进行中，不认识的状态按结果不明算', () => {
  const done = { ...operation, id: 'done', state: 'done' as const }
  assert.equal(accountHold([]), null)
  assert.equal(accountHold([done, { ...operation, state: 'failed' }, { ...operation, state: 'cancelled' }]), null)
  const uploading = { ...operation, id: 'up', state: 'uploading' as const }
  const confirm = { ...operation, id: 'confirm', state: 'confirm' as const }
  const unknown = { ...operation, id: 'unknown', state: 'unknown' as const }
  assert.deepEqual(accountHold([done, uploading]), { kind: 'running', op: uploading, count: 1 })
  assert.deepEqual(accountHold([uploading, confirm]), { kind: 'confirm', op: confirm, count: 1 })
  assert.deepEqual(accountHold([uploading, confirm, unknown, { ...unknown, id: 'other' }]), { kind: 'unknown', op: unknown, count: 2 })
  const strange = { ...operation, state: 'paused' as OperationState }
  assert.equal(accountHold([strange])?.kind, 'unknown')
})

test('占着账号时自动申请不再写「已启用 · 下次」：结果不明、等确认是已停止提交，进行中写走到哪一步', () => {
  const unknown = holdView({ kind: 'unknown', op: { ...operation, state: 'unknown' }, count: 1 })
  assert.deepEqual(unknown, {
    title: '1 笔结果不明', detail: '核实前不提交新申请', schedule: { label: '已停止提交', tone: 'warn' },
    next: '核实后继续', slot: '等待核实', lock: '有 1 笔结果不明',
  })
  const confirm = holdView({ kind: 'confirm', op: { ...operation, state: 'confirm' }, count: 1 })
  assert.deepEqual([confirm.schedule.label, confirm.next, confirm.slot, confirm.lock], ['已停止提交', '确认或取消后继续', '等待确认', '有 1 笔等待二次确认'])
  const busy = holdView({ kind: 'running', op: { ...operation, state: 'uploading' }, count: 1 })
  assert.deepEqual([busy.title, busy.detail, busy.schedule, busy.slot], ['正在提交', '上传宣传图', { label: '提交中', tone: 'neutral' }, '等待中'])
  for (const v of [unknown, confirm, busy]) assert.notEqual(v.schedule.label, '已启用')
})

test('回查更新同一笔进度并置顶，不能把二次确认当成另一次申请', () => {
  const next: PromotionOperation = { ...operation, state: 'submitting', attempt: 2 }
  const other = { ...operation, id: 'older' }
  assert.deepEqual(addProgress([other, operation], next), [next, other])
  assert.deepEqual(addProgress(undefined, operation), [operation])
})

test('核对单和二次确认的截止写成倒计时：分钟向下取整，不到 1 分写秒，少于 2 分变警告色，到点算过期', () => {
  assert.deepEqual(countdown(1600, 1000), { text: '还剩 10 分', tone: 'neutral', expired: false })
  assert.deepEqual(countdown(1600, 1121), { text: '还剩 7 分', tone: 'neutral', expired: false })
  assert.deepEqual(countdown(1600, 1480), { text: '还剩 2 分', tone: 'neutral', expired: false })
  assert.deepEqual(countdown(1600, 1481), { text: '还剩 1 分', tone: 'warn', expired: false })
  assert.deepEqual(countdown(1600, 1559), { text: '还剩 41 秒', tone: 'warn', expired: false })
  assert.deepEqual(countdown(1600, 1600), { text: '已过期', tone: 'bad', expired: true })
  assert.equal(countdown(1600, 2000).expired, true)
})

test('进行中的四段和服务端状态一一对应：核对条件、上传宣传图、提交申请、回查记录，从提交申请起标网易可能已收到', () => {
  assert.deepEqual(STEPS.map((s) => s.state), ['checking', 'uploading', 'submitting', 'verifying'])
  const at = { ...operation, created_at: 100, updated_at: 300, sent_at: 0 }
  const view = (state: OperationState, attempt: number, sent = 0) => operationSteps({ ...at, state, attempt, sent_at: sent })
  assert.deepEqual(view('checking', 0)?.map((s) => [s.status, s.at]), [['current', 300], ['todo', 0], ['todo', 0], ['todo', 0]])
  assert.deepEqual(view('uploading', 0)?.map((s) => [s.status, s.at]), [['done', 100], ['current', 300], ['todo', 0], ['todo', 0]])
  // 上传完成的时刻服务端没有单独记：不编，写 0；发出申请的时刻是 sent_at。
  assert.deepEqual(view('submitting', 1, 250)?.map((s) => [s.status, s.at]), [['done', 100], ['done', 0], ['current', 300], ['todo', 0]])
  assert.deepEqual(view('verifying', 1, 250)?.map((s) => [s.status, s.at]), [['done', 100], ['done', 0], ['done', 250], ['current', 300]])
  assert.deepEqual(view('verifying', 1, 250)?.map((s) => s.received), [false, false, true, true])
  for (const state of ['done', 'failed', 'confirm', 'unknown', 'cancelled'] as const) assert.equal(view(state, 1), null)
})

test('二次确认之后重发沿用第一次的图：上传宣传图算已完成、不写时刻，重发前重新核对的时刻也不编', () => {
  const at = { ...operation, created_at: 100, updated_at: 900, sent_at: 0 }
  const recheck = operationSteps({ ...at, state: 'checking', attempt: 1 })
  assert.deepEqual(recheck?.map((s) => [s.status, s.at, s.reused]), [['current', 900, false], ['done', 0, true], ['todo', 0, false], ['todo', 0, false]])
  const resent = operationSteps({ ...at, state: 'submitting', attempt: 2, sent_at: 880 })
  assert.deepEqual(resent?.map((s) => [s.status, s.at, s.reused]), [['done', 0, false], ['done', 0, true], ['current', 900, false], ['todo', 0, false]])
})

test('页面开着时有了结果才提醒：和上一次读到的比，变成已受理、未受理、等二次确认的，或者这次才出现的', () => {
  const pending = { ...operation, id: 'a', state: 'uploading' as const }
  assert.deepEqual(newResults(null, [{ ...pending, state: 'done' }]), [])
  const seen = new Map([['a', 'uploading'], ['b', 'done'], ['c', 'unknown']])
  const list: PromotionOperation[] = [
    { ...pending, state: 'done' }, { ...operation, id: 'b', state: 'done' }, { ...operation, id: 'c', state: 'unknown' },
    { ...operation, id: 'd', state: 'confirm' }, { ...operation, id: 'e', state: 'checking' }, { ...operation, id: 'f', state: 'cancelled' },
  ]
  assert.deepEqual(newResults(seen, list).map((op) => op.id), ['a', 'd'])
  assert.equal(resultText({ ...operation, item_name: '林间慢车', state: 'done' }), '「林间慢车」已受理')
  assert.equal(resultText({ ...operation, item_name: '林间慢车', state: 'failed', attempt: 0 }), '「林间慢车」未提交')
  assert.equal(resultText({ ...operation, item_name: '林间慢车', state: 'failed', attempt: 1 }), '「林间慢车」未受理')
  assert.equal(resultText({ ...operation, item_name: '林间慢车', state: 'confirm' }), '「林间慢车」等待二次确认')
})

test('进度里要闪的那几行：状态变了的、这次才出现的；第一次读到的不算', () => {
  const list: PromotionOperation[] = [
    { ...operation, id: 'a', state: 'submitting' }, { ...operation, id: 'b', state: 'done' }, { ...operation, id: 'c', state: 'checking' },
  ]
  assert.deepEqual(changedOperations(null, list), [])
  const seen = operationStates([{ ...operation, id: 'a', state: 'uploading' }, { ...operation, id: 'b', state: 'done' }])
  assert.deepEqual(changedOperations(seen, list).map((op) => op.id), ['a', 'c'])
  assert.deepEqual(changedOperations(operationStates(list), list), [])
})
