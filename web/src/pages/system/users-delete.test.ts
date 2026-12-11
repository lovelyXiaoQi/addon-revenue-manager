import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { PERMISSION_REGISTRY, USERS, userView } from '../../fixtures/admin.ts'
import { resolveWith } from '../../lib/perm.ts'
import type { ActorInfo } from './roles-model.ts'
import { actionPlan, fullAdminIds, userActions, userDeletedText } from './users-model.ts'

const registry = PERMISSION_REGISTRY
const keys = registry.map((n) => n.key)
const users = USERS.map(userView)
const user = (username: string) => users.find((u) => u.username === username) ?? assert.fail(username)
const admin: ActorInfo = { id: 1, memberId: null, perms: resolveWith(['*'], keys) }
const ctx = { actor: admin, registry, fullAdmins: fullAdminIds(users, registry) }

describe('删除账号能不能做', () => {
  test('以服务端的 can_delete、delete_blocker 为准，原因和别的操作写法一致', () => {
    assert.ok(userActions({ ...user('jia'), can_delete: true, delete_blocker: null }, ctx).delete.ok)
    const self = userActions({ ...user('admin'), can_delete: false, delete_blocker: 'self' }, ctx).delete
    assert.ok(!self.ok && self.reason === '自己的账号')
    const last = userActions({ ...user('admin'), can_delete: false, delete_blocker: 'last_admin' }, { ...ctx, actor: { ...admin, id: 10 } }).delete
    assert.ok(!last.ok && last.reason === '唯一的全权限启用账号')
    // 管不了：只写短词（差在哪些权限，别的操作那几行已经写了）
    const zhanghao: ActorInfo = { id: 10, memberId: null, perms: resolveWith(['admin.users', 'members.view'], keys) }
    const caiwu = userActions({ ...user('caiwu'), can_delete: false, delete_blocker: 'not_manageable' }, { ...ctx, actor: zhanghao })
    assert.ok(!caiwu.delete.ok && caiwu.delete.reason === '权限不足')
    assert.ok(!caiwu.deactivate.ok && caiwu.deactivate.reason.startsWith('超出你的权限：'))
  })

  test('后端还没给这两个键：按自己、最后一个全权限账号、管不了自己判断', () => {
    assert.ok(userActions(user('jia'), ctx).delete.ok)
    const self = userActions(user('admin'), ctx).delete
    assert.ok(!self.ok && self.reason === '自己的账号')
    const other = userActions(user('admin'), { ...ctx, actor: { ...admin, id: 99 } }).delete
    assert.ok(!other.ok && other.reason === '唯一的全权限启用账号')
    const zhanghao: ActorInfo = { id: 10, memberId: null, perms: resolveWith(['admin.users', 'members.view'], keys) }
    const weak = userActions(user('caiwu'), { ...ctx, actor: zhanghao }).delete
    assert.ok(!weak.ok && weak.reason === '权限不足')
  })
})

describe('删除账号的确认与提示', () => {
  test('后果：会话与访问令牌一并失效（有令牌时带个数）、没结束的提交撤销、审计记录保留', () => {
    const plan = actionPlan('delete', user('bing'), 2)
    assert.deepEqual(plan, {
      title: '删除「成员丙」',
      consequence: '会话与 2 个访问令牌一并失效，没结束的提交将被撤销，审计记录保留；删除后不可恢复。',
      confirm: '删除',
      danger: true,
    })
    assert.match(actionPlan('delete', user('bing')).consequence, /^会话与访问令牌一并失效/)
  })

  test('删掉之后：连带没了的个数，非 0 的才写', () => {
    const base = { id: 4, username: 'bing', display_name: '成员丙', sessions: 0, devices: 0, tokens: 0, qq_bindings: 0, submissions_cancelled: 0 }
    assert.equal(userDeletedText(base), '已删除「成员丙」')
    assert.equal(
      userDeletedText({ ...base, sessions: 2, devices: 1, tokens: 3, qq_bindings: 1, submissions_cancelled: 2 }),
      '已删除「成员丙」；2 个会话、1 个已识别浏览器、3 个访问令牌、1 个 QQ 绑定失效；撤销 2 份提交',
    )
  })
})
