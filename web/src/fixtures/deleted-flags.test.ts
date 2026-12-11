/*
 * 示例数据里五处「账号已删除」的显式标志（迁移 0027）：每处一条为真的、一条「人是 null 但标志为假」的。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { auditItems, markAuditUserDeleted } from './admin.ts'
import { markShareCreatorDeleted, shareHistory } from './components.ts'
import { listDisputes, markDisputeResolverDeleted, resolveDisputes } from './disputes.ts'
import { periodEvents } from './periods.ts'
import { markRunRequesterDeleted, recentRuns } from './sync.ts'

describe('账号已删除的标志', () => {
  test('分成比例的设置人：齿轮工坊首发那套没记设置人（标志为假），第二套设置人的账号已删除', () => {
    const [first, second] = shareHistory(1).toSorted((a, b) => (a.effective_from < b.effective_from ? -1 : 1))
    assert.deepEqual([first?.created_by, first?.created_by_name, first?.created_by_deleted], [null, null, false])
    assert.deepEqual([second?.created_by, second?.created_by_name, second?.created_by_deleted], [null, null, true])
    // 别的照旧是管理员设的
    assert.ok(shareHistory(2).every((s) => s.created_by === 1 && !s.created_by_deleted))
  })

  test('拉取记录的发起人：系统发起的为假，一次手动拉取的发起人账号已删除', () => {
    const runs = recentRuns(50)
    const gone = runs.filter((r) => r.requested_by_deleted)
    assert.deepEqual(
      gone.map((r) => [r.kind, r.requested_by, r.requested_by_name, r.job_id !== null]),
      [['manual', null, null, true]],
    )
    assert.ok(runs.some((r) => r.kind === 'schedule' && r.requested_by === null && !r.requested_by_deleted))
  })

  test('流水争议的裁决人：没裁决的为假，一条已裁决的裁决人账号已删除', () => {
    const all = listDisputes({ openOnly: false })
    const resolved = all.filter((d) => d.resolution !== null)
    assert.deepEqual(
      resolved.map((d) => [d.resolution, d.resolved_by, d.resolved_by_name, d.resolved_by_deleted]),
      [['keep', null, null, true]],
    )
    assert.ok(all.filter((d) => d.resolution === null).every((d) => d.resolved_by === null && !d.resolved_by_deleted))
  })

  test('审计的操作人：删掉的 ren 为真；系统、登录失败输入的用户名、对不上账号的历史记录为假', () => {
    const items = auditItems()
    assert.ok(items.filter((i) => i.username === 'ren').every((i) => i.user_id === null && i.user_deleted))
    const nullButNot = (name: string) => items.filter((i) => i.user_id === null && i.username === name)
    for (const name of ['system', 'root', 'laozhang']) {
      assert.ok(nullButNot(name).length > 0, name)
      assert.ok(
        nullButNot(name).every((i) => !i.user_deleted),
        name,
      )
    }
  })

  test('结算期记录的操作人：2026-10 那期改备注的人账号已删除（actor 是当时的用户名）；别的为假（定时拉取的那条见 periods.test.ts）', () => {
    const events = periodEvents(2) ?? []
    assert.deepEqual(
      events.filter((e) => e.actor_deleted).map((e) => [e.kind, e.actor]),
      [['notes_updated', 'ren']],
    )
    assert.ok([1, 3, 4].every((id) => (periodEvents(id) ?? []).every((e) => !e.actor_deleted)))
  })

  test('示例里删账号：指向他的四处置空并标上已删除（审计的用户名留着）', () => {
    // 财务小周（3）：手动拉过一次、做过审计；管理员（1）设过分成比例；先让小周裁决一条争议
    const open = listDisputes({ openOnly: true }).filter((d) => d.batch === 'e05d6b2a91c4f378')
    resolveDisputes({ batch: 'e05d6b2a91c4f378' }, 'keep', { id: 3, name: '财务小周' }, 0, new Map(open.map((d) => [d.id, d.version] as [number, number])))
    assert.ok(listDisputes({ openOnly: false }).some((d) => d.resolved_by === 3))
    markAuditUserDeleted(3)
    markRunRequesterDeleted(3)
    markDisputeResolverDeleted(3)
    markShareCreatorDeleted(1)
    const caiwu = auditItems().filter((i) => i.username === 'caiwu')
    assert.ok(caiwu.length > 0 && caiwu.every((i) => i.user_id === null && i.user_deleted))
    assert.ok(recentRuns(50).every((r) => r.requested_by !== 3))
    assert.equal(recentRuns(50).filter((r) => r.requested_by_deleted).length, 2)
    assert.ok(listDisputes({ openOnly: false }).filter((d) => d.batch === 'e05d6b2a91c4f378').every((d) => d.resolved_by === null && d.resolved_by_deleted))
    assert.ok(shareHistory(2).every((s) => s.created_by === null && s.created_by_name === null && s.created_by_deleted))
    // 没记设置人的那套照旧是假
    assert.equal(shareHistory(1).find((s) => s.effective_from === '2025-09-01')?.created_by_deleted, false)
  })
})
