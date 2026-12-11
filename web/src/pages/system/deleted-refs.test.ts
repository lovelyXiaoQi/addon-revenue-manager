import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { AuditItem } from '@/types/admin'

import { ACTOR_BADGE, actionLabel, actorOf, describeDetail, detailSummary, targetText } from './audit-model.ts'
import { runRequester } from './sync-model.ts'

const item = (over: Partial<AuditItem>): AuditItem => ({
  id: 1,
  created_at: 0,
  user_id: 1,
  username: 'admin',
  user_deleted: false,
  action: 'auth.login',
  target: null,
  detail: null,
  ip: '10.8.0.12',
  token_id: null,
  token_name: null,
  token_prefix: null,
  ...over,
})

describe('审计：四个新动作', () => {
  test('显示名', () => {
    assert.deepEqual(
      ['uploads.submission_deleted', 'uploads.submissions_deleted', 'members.deleted', 'admin.user_deleted', 'uploads.cancelled'].map(actionLabel),
      ['删除提交', '全部删除已撤销的提交', '删除成员', '删除账号', '撤销提交'],
    )
  })

  test('删除提交：对象是提交编号，摘要先写作品名和提交人；提交人账号已删除的写已删除的账号', () => {
    const one = item({
      action: 'uploads.submission_deleted',
      target: '13',
      detail: JSON.stringify({ account_id: 2, account_label: '账号 2', created_by: null, creator_name: '', ended_at: 0, kind: 'new', platform: 'pe', submission_id: 13, title: '雪地探险' }),
    })
    assert.equal(targetText(one), '提交 #13')
    const view = describeDetail(one)
    assert.equal(detailSummary(view), '作品名：雪地探险 · 提交人：已删除的账号 · 另 7 项')
    assert.deepEqual(
      view.fields.filter((f) => ['kind', 'created_by', 'platform'].includes(f.key)).map((f) => [f.label, f.value]),
      [
        ['提交人账号', '已删除的账号'],
        ['种类', '新建'],
        ['平台', '手机版'],
      ],
    )
  })

  test('全部删除：没有对象，摘要是份数和范围', () => {
    const batch = item({ action: 'uploads.submissions_deleted', target: '', detail: JSON.stringify({ all: true, count: 3, ids: [10, 11, 12] }) })
    assert.equal(targetText(batch), null)
    const view = describeDetail(batch)
    assert.equal(detailSummary(view), '删除的提交：3 份 · 范围：所有人的 · 另 1 项')
    assert.equal(view.fields.find((f) => f.key === 'ids')?.value, '#10、#11、#12')
  })

  test('删除成员：解除绑定的账号、不再有负责人的组件；成员编号对不上名单写已删除', () => {
    const m = item({ action: 'members.deleted', target: '成员壬', detail: JSON.stringify({ cleared_components: [6], member_id: 9, name: '成员壬', unbound_accounts: ['ren'] }) })
    assert.equal(targetText(m), '成员 成员壬')
    const view = describeDetail(m, { members: new Map([[1, '成员甲']]), components: new Map([[6, '星辉矿业']]) })
    assert.equal(detailSummary(view), '解除绑定的账号：ren · 不再有负责人的组件：星辉矿业 · 另 2 项')
    assert.equal(view.fields.find((f) => f.key === 'member_id')?.value, '成员 #9（已删除）')
  })

  test('删除账号：连带没了的个数', () => {
    const u = item({
      action: 'admin.user_deleted',
      target: 'ren',
      detail: JSON.stringify({ devices: 1, display_name: '成员壬', member_id: null, qq_bindings: 0, roles: ['member'], sessions: 1, submissions_cancelled: 1, tokens: 2, username: 'ren' }),
    })
    assert.equal(targetText(u), '账号 ren')
    const fields = Object.fromEntries(describeDetail(u).fields.map((f) => [f.key, `${f.label}：${f.value}`]))
    assert.deepEqual(
      [fields.submissions_cancelled, fields.tokens, fields.sessions, fields.member_id, fields.roles],
      ['撤销的提交：1 份', '失效的访问令牌：2 个', '失效的会话：1 个', '绑定的成员：不绑定', '角色：member'],
    )
  })

  test('删账号时自动撤销的提交：原因写「账号已删除」，说明不重复列；状态说成中文', () => {
    const c = item({ action: 'uploads.cancelled', target: '18', detail: JSON.stringify({ from: 'pending', note: '账号已删除', reason: 'user_deleted', revision: 5, to: 'cancelled' }) })
    const view = describeDetail(c)
    assert.deepEqual(
      view.fields.map((f) => [f.label, f.value]),
      [
        ['原因', '账号已删除'],
        ['从', '待审批'],
        ['版本', '5'],
        ['到', '已撤销'],
      ],
    )
    // 审批人撤销的：说明照常列
    const byReviewer = describeDetail(item({ action: 'uploads.cancelled', target: '23', detail: JSON.stringify({ from: 'pending', note: '重复', to: 'cancelled' }) }))
    assert.equal(byReviewer.fields[0]?.value, '重复')
  })
})

describe('别处的引用：对象删了之后', () => {
  test('审计的操作人：只认 user_deleted——账号删了（user_id 置空、用户名留着）是已删除的账号；user_id 为空而标志为假的不是', () => {
    const gone = actorOf(item({ user_id: null, username: 'ren', user_deleted: true, action: 'uploads.submitted' }))
    assert.deepEqual([gone.kind, gone.name, gone.note], ['deleted', 'ren', null])
    assert.equal(ACTOR_BADGE.deleted, '已删除的账号')
    // 删掉的账号做的登录失败（旧写法记了操作人）：也是已删除的账号
    assert.equal(actorOf(item({ user_id: null, username: 'ren', user_deleted: true, action: 'auth.login_failed' })).kind, 'deleted')
    // 登录失败里输入的用户名照旧
    assert.equal(actorOf(item({ user_id: null, username: 'root', action: 'auth.login_failed' })).kind, 'unknown')
    // 0027 之前删掉的账号：有用户名、没有账号 id、标志为假——不标成已删除
    const unmatched = actorOf(item({ user_id: null, username: 'laozhang', action: 'members.created' }))
    assert.deepEqual([unmatched.kind, unmatched.name, unmatched.note, ACTOR_BADGE[unmatched.kind as 'unmatched']], ['unmatched', 'laozhang', '没有对应的账号', '无对应账号'])
    // 系统、命令行、登录限次照旧
    assert.deepEqual(
      [actorOf(item({ user_id: null, username: 'system' })).kind, actorOf(item({ user_id: null, username: 'cli' })).kind, actorOf(item({ user_id: null, username: null, action: 'auth.user_locked' })).kind],
      ['system', 'cli', 'throttle'],
    )
  })

  test('拉取记录的发起人：只认 requested_by_deleted——为真写已删除的账号；发起人为空而标志为假的是系统', () => {
    assert.equal(runRequester({ requested_by: null, requested_by_name: null, requested_by_deleted: true }, 1), '已删除的账号')
    assert.equal(runRequester({ requested_by: null, requested_by_name: null, requested_by_deleted: false }, 1), '系统')
  })
})
