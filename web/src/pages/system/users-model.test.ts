import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { AdminUser } from '@/types/admin'

import { PERMISSION_REGISTRY, ROLES, USERS, componentOptions, memberOptions, roleView, userView } from '../../fixtures/admin.ts'
import { NOW } from '../../fixtures/now.ts'
import { resolveWith } from '../../lib/perm.ts'
import type { ActorInfo } from './roles-model.ts'
import {
  SUSPICIOUS_FAILURES,
  USER_FLAGS,
  actionPlan,
  checkDraft,
  createInputOf,
  describeChanges,
  draftOf,
  editConsequences,
  explainAdminError,
  filterUsers,
  flagCounts,
  fullAdminIds,
  previewAccess,
  readUsersView,
  loginLimits,
  sortUsers,
  selfMemberMode,
  totpStatus,
  touchesAccess,
  userActions,
  userFlags,
  userPatchOf,
  writeUsersView,
} from './users-model.ts'

const registry = PERMISSION_REGISTRY
const keys = registry.map((n) => n.key)
const roles = ROLES.map(roleView)
const users = USERS.map(userView)
const user = (username: string) => users.find((u) => u.username === username) ?? assert.fail(username)
const roleId = (name: string) => roles.find((r) => r.name === name)?.id ?? assert.fail(name)
const actorOf = (patterns: string[], memberId: number | null = null, id = 100): ActorInfo => ({ id, memberId, perms: resolveWith(patterns, keys) })
const admin = actorOf(['*'], null, 1)
const lookups = { roles, members: memberOptions(), components: componentOptions() }

describe('状态标签', () => {
  test('停用、被锁、可能在被撞密码、登录限速、身份确认被锁、待改初始密码、待设置双因素身份认证', () => {
    assert.deepEqual(userFlags(user('wu')), ['inactive'])
    assert.deepEqual(userFlags(user('bing')), ['locked', 'attacked'])
    assert.deepEqual(userFlags(user('waibao')), ['throttled'])
    assert.deepEqual(userFlags(user('caiwu')), ['reauthLocked'])
    assert.deepEqual(userFlags(user('yi')), ['mustChange'])
    assert.deepEqual(userFlags(user('ding')), ['totpPending'])
    assert.deepEqual(userFlags(user('admin')), [])
    // 只锁了已识别设备：locked 是 false，单独一个标签
    assert.deepEqual(userFlags(user('guwen')), ['deviceLocked'])
    assert.deepEqual(flagCounts(users), {
      inactive: 1,
      locked: 1,
      deviceLocked: 1,
      attacked: 1,
      throttled: 1,
      reauthLocked: 1,
      mustChange: 1,
      totpPending: 1,
    })
    // 失败几次不算「在被撞」：本人手滑也会有
    assert.deepEqual(userFlags({ ...user('ding'), failed_logins_24h: SUSPICIOUS_FAILURES - 1 }), ['totpPending'])
  })

  test('登录限制：锁定、限速、身份确认锁定，各带到期时刻；没有时为空', () => {
    assert.deepEqual(loginLimits(user('bing'), NOW), [{ key: 'locked', tone: 'bad', text: '锁定 至 13:17' }])
    assert.deepEqual(loginLimits(user('waibao'), NOW), [{ key: 'throttled', tone: 'warn', text: '限速 至 13:13' }])
    assert.deepEqual(loginLimits(user('caiwu'), NOW), [{ key: 'reauthLocked', tone: 'warn', text: '身份确认锁定 至 13:16' }])
    assert.deepEqual(loginLimits(user('admin'), NOW), [])
    assert.deepEqual(loginLimits(user('guwen'), NOW), [{ key: 'deviceLocked', tone: 'warn', text: '已识别设备锁定 至 13:22' }])
    assert.deepEqual(
      loginLimits({ ...user('bing'), throttled_until: NOW + 60 }, NOW).map((l) => l.key),
      ['locked', 'throttled'],
    )
    assert.equal(USER_FLAGS.throttled.label, '登录限速')
  })

  test('双因素身份认证那一列', () => {
    assert.deepEqual(totpStatus(user('admin')), { label: '已启用', tone: 'ok' })
    assert.deepEqual(totpStatus(user('ding')), { label: '未设置', tone: 'warn' })
    assert.deepEqual(totpStatus(user('jia')), { label: '未启用', tone: 'neutral' })
  })
})

describe('列表的筛选与地址栏', () => {
  test('读：不认识的值回到默认', () => {
    assert.deepEqual(readUsersView(new URLSearchParams('q=丙&show=locked&role=3')), { q: '丙', show: 'locked', role: 3 })
    assert.deepEqual(readUsersView(new URLSearchParams('show=nope&role=-1')), { q: '', show: 'all', role: null })
    assert.deepEqual(readUsersView(new URLSearchParams('role=abc')), { q: '', show: 'all', role: null })
  })

  test('写：默认值不写，别的参数保留', () => {
    const next = writeUsersView(new URLSearchParams('tab=x&q=a'), { q: ' ', show: 'inactive', role: 6 })
    assert.equal(next.toString(), 'tab=x&show=inactive&role=6')
    assert.equal(writeUsersView(next, { show: 'all', role: null }).toString(), 'tab=x')
  })

  test('按搜索词（用户名、显示名、成员）、状态、角色筛', () => {
    const names = (view: Parameters<typeof filterUsers>[1]) => filterUsers(users, view).map((u) => u.username)
    assert.deepEqual(names({ q: 'GUWEN', show: 'all', role: null }), ['guwen'])
    assert.deepEqual(names({ q: '成员丙', show: 'all', role: null }), ['bing'])
    assert.deepEqual(names({ q: '', show: 'totpPending', role: null }), ['ding'])
    assert.deepEqual(names({ q: '', show: 'all', role: roleId('ops') }), ['ding'])
    assert.equal(names({ q: '', show: 'active', role: null }).length, users.length - 1)
  })

  test('启用的在前', () => {
    assert.equal(sortUsers(users).at(-1)?.username, 'wu')
  })
})

describe('每个操作能不能做', () => {
  const ctx = { actor: admin, registry, fullAdmins: fullAdminIds(users, registry) }

  test('对自己：只能改显示名（解锁也不行，锁着也一样）', () => {
    const self = userActions(user('admin'), ctx)
    assert.ok(self.edit.ok)
    for (const a of ['resetPassword', 'resetTotp', 'unlock', 'revokeSessions', 'deactivate'] as const) {
      const v = self[a]
      assert.ok(!v.ok && v.reason === '自己的账号', a)
    }
    const lockedSelf = userActions({ ...user('admin'), reauth_locked_until: NOW + 60 }, ctx)
    assert.ok(!lockedSelf.unlock.ok && lockedSelf.unlock.reason === '自己的账号')
  })

  test('对别人：按状态给出原因', () => {
    const bing = userActions(user('bing'), ctx)
    assert.ok(bing.unlock.ok)
    assert.ok(!bing.resetTotp.ok && bing.resetTotp.reason === '未启用双因素身份认证')
    // 没有登录着的地方，但有已识别的浏览器：全部退出也要作废它们，所以能点
    assert.ok(bing.revokeSessions.ok)
    const yi = userActions(user('yi'), ctx)
    assert.ok(!yi.revokeSessions.ok && yi.revokeSessions.reason === '无会话和已识别浏览器')
    // 解锁只解登录锁定和身份确认锁定
    assert.ok(userActions(user('caiwu'), ctx).unlock.ok)
    // 只锁了已识别设备（locked 是 false）：照样能解
    assert.ok(userActions(user('guwen'), ctx).unlock.ok)
    assert.ok(!yi.unlock.ok && yi.unlock.reason === '未锁定')
    // 有失败记录但没锁着、只是成功登录限速：不能点（解锁不清限速）
    const ding = userActions(user('ding'), ctx).unlock
    assert.ok(!ding.ok && ding.reason === '未锁定')
    assert.ok(!userActions(user('waibao'), ctx).unlock.ok)
    assert.ok(!userActions({ ...user('yi'), throttled_until: NOW + 60 }, ctx).unlock.ok)
    assert.ok(userActions(user('caiwu'), ctx).resetTotp.ok)
    assert.ok(userActions(user('wu'), ctx).activate.ok)
    assert.ok(!userActions(user('wu'), ctx).deactivate.ok)
  })

  test('权限比自己多的账号：全部拦下，并说出缺什么', () => {
    const finance = actorOf([...(roles.find((r) => r.name === 'finance')?.nodes ?? []), 'admin.users'], null, 3)
    const actions = userActions(user('admin'), { actor: finance, registry, fullAdmins: ctx.fullAdmins })
    const { delete: remove, ...others } = actions
    for (const [name, v] of Object.entries(others)) assert.ok(!v.ok && v.reason.startsWith('超出你的权限：'), name)
    // 删除只写短词（差在哪，上面那几行已经写了）
    assert.ok(!remove.ok && remove.reason === '权限不足')
  })

  test('唯一的完整管理员不能被停用', () => {
    const other = { ...user('caiwu'), permissions: [...keys] }
    const all = users.map((u) => (u.id === other.id ? other : u))
    const fullAdmins = fullAdminIds(all, registry)
    assert.deepEqual([...fullAdmins].toSorted(), [1, other.id])
    assert.ok(userActions(other, { actor: admin, registry, fullAdmins }).deactivate.ok)
    const onlyOne = new Set([other.id])
    const v = userActions(other, { actor: admin, registry, fullAdmins: onlyOne }).deactivate
    assert.ok(!v.ok && v.reason === '唯一的全权限启用账号')
  })
})

describe('表单', () => {
  test('检查：用户名格式与重名（不分大小写）、显示名长度、写法', () => {
    const draft = { ...draftOf(null), username: 'Admin', display_name: ' ', nodes: ['payments..x'] }
    assert.deepEqual(checkDraft(draft, 'create', users.map((u) => u.username), keys), {
      username: '用户名已存在',
      display_name: '显示名应为 1–32 个字符',
      nodes: '权限节点格式不对：payments..x',
    })
    assert.equal(checkDraft({ ...draft, username: 'a b' }, 'create', [], keys).username, '用户名只能用 2-32 位字母、数字、下划线、点或短横线')
    assert.deepEqual(checkDraft({ ...draftOf(user('jia')) }, 'edit', [], keys), {})
  })

  test('编辑的请求体只带改了的字段；改自己只带显示名；不能给组件时不带组件', () => {
    const jia = user('jia')
    assert.equal(userPatchOf(jia, draftOf(jia), { self: false, canGrantComponents: true }), null)
    const draft = { ...draftOf(jia), display_name: ' 甲 ', role_ids: [roleId('viewer'), roleId('member')], member_id: null, component_ids: [3] }
    assert.deepEqual(userPatchOf(jia, draft, { self: false, canGrantComponents: true }), {
      display_name: '甲',
      member_id: null,
      role_ids: [roleId('member'), roleId('viewer')].toSorted((a, b) => a - b),
      component_ids: [3],
    })
    assert.deepEqual(userPatchOf(jia, draft, { self: true, canGrantComponents: true }), { display_name: '甲' })
    assert.ok(!('component_ids' in (userPatchOf(jia, draft, { self: false, canGrantComponents: false }) ?? {})))
    assert.ok(touchesAccess({ member_id: null }))
    assert.ok(!touchesAccess({ display_name: 'x' }))
  })

  test('改自己：成员按 self_member 解开，只带真的变了的字段；角色、写法、授权组件照旧不带', () => {
    const jia = user('jia')
    const any = { ...jia, self_member: 'any' as const }
    const unbind = { ...jia, self_member: 'unbind_only' as const }
    const unbound = { ...jia, member_id: null, member_name: null, self_member: 'unbind_only' as const }
    assert.equal(selfMemberMode(any), 'any')
    assert.equal(selfMemberMode(unbind), 'unbind')
    assert.equal(selfMemberMode(unbound), 'locked')
    // 别人的行是 null，后端还没给时没有这个键：都按不能改
    assert.equal(selfMemberMode({ ...jia, self_member: null }), 'locked')
    assert.equal(selfMemberMode(jia), 'locked')

    const self = { self: true, canGrantComponents: true }
    const rebind = { ...draftOf(jia), member_id: 2, role_ids: [roleId('viewer')], nodes: ['items.view'], component_ids: [3] }
    assert.deepEqual(userPatchOf(any, rebind, self), { member_id: 2 })
    assert.deepEqual(userPatchOf(any, { ...draftOf(jia), member_id: null }, self), { member_id: null })
    // 绑回原来的成员、什么都没变：不带
    assert.equal(userPatchOf(any, draftOf(jia), self), null)
    // 只能解绑：换绑不带，解绑带
    assert.equal(userPatchOf(unbind, rebind, self), null)
    assert.deepEqual(userPatchOf(unbind, { ...draftOf(jia), member_id: null, display_name: '甲' }, self), { display_name: '甲', member_id: null })
    assert.equal(userPatchOf(unbound, { ...draftOf(unbound), member_id: 2 }, self), null)
    assert.ok(touchesAccess(userPatchOf(any, rebind, self) ?? {}))
  })

  test('新建的请求体', () => {
    const draft = { ...draftOf(null), username: ' walter ', display_name: '小明', role_ids: [3, 3], nodes: [' items.view '], component_ids: [1] }
    assert.deepEqual(createInputOf(draft, { canGrantComponents: false }), {
      username: 'walter',
      display_name: '小明',
      member_id: null,
      role_ids: [3],
      nodes: ['items.view'],
    })
    assert.deepEqual(createInputOf(draft, { canGrantComponents: true }).component_ids, [1])
  })
})

describe('核对：改了什么、保存后的权限、对他的登录的影响', () => {
  test('改动逐项列出（列表类给出加了、去掉了）', () => {
    const ding = user('ding')
    const draft = { ...draftOf(ding), role_ids: [roleId('member')], member_id: 1 }
    const rows = describeChanges(ding, draft, lookups)
    assert.deepEqual(rows, [
      { kind: 'value', label: '绑定的成员', before: '成员丁', after: '成员甲' },
      { kind: 'list', label: '角色', added: [], removed: ['运营'], after: ['成员'] },
    ])
  })

  test('新建时列出填了的每一项', () => {
    const draft = { ...draftOf(null), username: 'newuser', display_name: '小明', role_ids: [roleId('viewer')], component_ids: [1] }
    const labels = describeChanges(null, draft, lookups).map((r) => r.label)
    assert.deepEqual(labels, ['用户名', '显示名', '绑定的成员', '角色', '授权组件'])
  })

  test('加上带特权节点的角色：他会被要求设置双因素身份认证，登录不退出', () => {
    const jia = user('jia')
    const draft = { ...draftOf(jia), role_ids: [roleId('member'), roleId('finance')] }
    const preview = previewAccess(jia, draft, roles, registry, admin)
    assert.ok(preview.gained.includes('payments.manage'))
    assert.ok(preview.newlyNeedsTotp)
    assert.deepEqual(preview.problems, [])
    assert.deepEqual(editConsequences(jia, draft, preview, lookups), ['需设置双因素身份认证'])
  })

  test('授予自己没有的权限、.own 指向别的成员：提前说出服务端会拒绝', () => {
    const limited = actorOf(['admin.users', 'balance.view.own', 'payments.view.own', 'income.view.own', 'uploads.submit', 'uploads.view.own'], 1)
    const jia = user('jia')
    const grant = previewAccess(jia, { ...draftOf(jia), role_ids: [roleId('finance')] }, roles, registry, limited)
    assert.match(grant.problems[0] ?? '', /^超出你的权限：/)
    const rebind = previewAccess(jia, { ...draftOf(jia), member_id: 2 }, roles, registry, limited)
    assert.match(rebind.problems[0] ?? '', /^指向别的成员：/)
    // 改自己（只改显示名）不检查
    assert.deepEqual(previewAccess(jia, draftOf(jia), roles, registry, { ...limited, id: jia.id }).problems, [])
  })

  test('只列事实：权限没变时没有；停用中、无权限、本人数据换人各一条', () => {
    const guwen = user('guwen')
    const draft = { ...draftOf(guwen), display_name: '老林' }
    assert.deepEqual(editConsequences(guwen, draft, previewAccess(guwen, draft, roles, registry, admin), lookups), [])
    const wu = user('wu')
    const none = { ...draftOf(wu), role_ids: [] }
    assert.deepEqual(editConsequences(wu, none, previewAccess(wu, none, roles, registry, admin), lookups), ['无权限', '账号已停用'])
    const jia = user('jia')
    const moved = { ...draftOf(jia), member_id: 2 }
    assert.deepEqual(editConsequences(jia, moved, previewAccess(jia, moved, roles, registry, admin), lookups), ['本人数据改看「成员乙」'])
    const unbound = { ...draftOf(jia), member_id: null }
    assert.deepEqual(editConsequences(jia, unbound, previewAccess(jia, unbound, roles, registry, admin), lookups), ['本人数据为空'])
  })
})

describe('危险操作的后果', () => {
  test('重置密码：一句后果，会话和已识别浏览器分开计数，清除计数、保留双因素身份认证按情况写', () => {
    const plan = actionPlan('resetPassword', user('bing'))
    assert.equal(plan.title, '重置「成员丙」的密码')
    assert.equal(plan.consequence, '「成员丙」的密码将换成临时密码，1 个已识别浏览器立即失效；登录失败计数清除。')
    assert.equal(plan.confirm, '重置密码')
    assert.equal(
      actionPlan('resetPassword', user('admin')).consequence,
      '「管理员」的密码将换成临时密码，3 个会话和 2 个已识别浏览器立即失效；双因素身份认证保留。',
    )
    // 重置密码不清成功登录的限速
    const waibao = actionPlan('resetPassword', user('waibao')).consequence
    assert.ok(waibao.includes('登录限速保留') && !waibao.includes('计数'))
    assert.ok(!actionPlan('resetPassword', user('jia')).consequence.includes('计数'))
  })

  test('重置双因素身份认证：有特权节点的下次登录须重新设置', () => {
    assert.equal(
      actionPlan('resetTotp', user('caiwu')).consequence,
      '「财务小周」的身份验证器和恢复码将失效，2 个会话和 2 个已识别浏览器立即失效；下次登录须重新设置。',
    )
    const plain = { ...user('jia'), totp_enabled: true } satisfies AdminUser
    assert.ok(!actionPlan('resetTotp', plain).consequence.includes('须重新设置'))
  })

  test('会一并吊销访问令牌的操作写上个数（是 0 不写）；解锁、启用不吊销', () => {
    assert.equal(
      actionPlan('revokeSessions', user('admin'), 2).consequence,
      '「管理员」的 3 个会话和 2 个已识别浏览器将立即失效；同时吊销 2 个访问令牌。',
    )
    assert.ok(actionPlan('resetTotp', user('caiwu'), 1).consequence.endsWith('；同时吊销 1 个访问令牌。'))
    assert.ok(actionPlan('resetPassword', user('bing'), 3).consequence.endsWith('；同时吊销 3 个访问令牌。'))
    assert.ok(actionPlan('deactivate', user('bing'), 1).consequence.endsWith('；同时吊销 1 个访问令牌。'))
    assert.ok(!actionPlan('revokeSessions', user('admin'), 0).consequence.includes('访问令牌'))
    assert.ok(!actionPlan('unlock', user('bing'), 4).consequence.includes('访问令牌'))
  })

  test('解锁：失败次数按情况写；登录限速、会话不受影响', () => {
    assert.equal(actionPlan('unlock', user('bing')).consequence, '将清除「成员丙」的登录失败计数（24 小时 23 次），会话和已识别浏览器不受影响。')
    assert.equal(
      actionPlan('unlock', { ...user('bing'), throttled_until: NOW + 60 }).consequence,
      '将清除「成员丙」的登录失败计数（24 小时 23 次），登录限速、会话和已识别浏览器不受影响。',
    )
    assert.equal(actionPlan('unlock', user('bing')).danger, false)
  })

  test('全部退出、停用、启用', () => {
    assert.equal(actionPlan('revokeSessions', user('admin')).consequence, '「管理员」的 3 个会话和 2 个已识别浏览器将立即失效。')
    assert.equal(actionPlan('revokeSessions', user('guwen')).consequence, '「顾问老林」的 1 个已识别浏览器将立即失效。')
    assert.equal(actionPlan('revokeSessions', { ...user('guwen'), known_devices: 0 }).consequence, '「顾问老林」的会话将立即失效。')
    const off = actionPlan('deactivate', user('jia'))
    assert.ok(off.danger)
    assert.equal(off.consequence, '「成员甲」将不能登录，1 个会话和 1 个已识别浏览器立即失效。')
    assert.equal(actionPlan('activate', user('wu')).consequence, '「成员戊」可用原密码登录。')
    assert.equal(actionPlan('activate', { ...user('wu'), must_change_password: true }).consequence, '「成员戊」可用原密码登录，须先改临时密码。')
  })
})

describe('服务端的错误是哪条规则', () => {
  test('防提权、最后一个管理员、不能对自己、系统角色：原话保留，只标规则', () => {
    const grant = explainAdminError(403, 'forbidden', '不能授予你自己没有的权限：payments.manage、income.manage')
    assert.deepEqual(grant, { rule: '防提权', detail: '不能授予你自己没有的权限：payments.manage、income.manage', field: null })
    assert.equal(explainAdminError(403, 'forbidden', '不能管理权限比你多的账号：admin.users').rule, '防提权')
    assert.equal(explainAdminError(403, 'forbidden', '授权组件需要「查看全部流水」权限').rule, '授权组件')
    assert.deepEqual(explainAdminError(400, 'last_admin', '至少要保留一个拥有全部权限的启用账号'), {
      rule: '最后一个全权限账号',
      detail: '至少要保留一个拥有全部权限的启用账号',
      field: null,
    })
    const self = explainAdminError(400, 'self_change', '不能对自己修改角色（role_ids）、启用状态（is_active）')
    assert.deepEqual([self.rule, self.detail], ['自己的账号', '不能对自己修改角色（role_ids）、启用状态（is_active）'])
    assert.equal(explainAdminError(400, 'system_role', '系统角色不能删除').detail, '系统角色不能删除')
    assert.equal(explainAdminError(400, 'bad_role', '角色不存在：#7').field, 'roles')
    // 给自己绑定会多看到数据：写在「绑定的成员」下面
    const bind = explainAdminError(403, 'forbidden', '不能把自己绑定到这位成员（会多看到这位成员的数据）：income.view.own（指向的不是你绑定的成员）')
    assert.deepEqual([bind.rule, bind.field], ['防提权', 'member'])
    // 新建账号、重置密码时操作人同时在算的密码太多：服务端原话写在按钮上面，对话框留着可以再点
    assert.deepEqual(explainAdminError(503, 'busy', '服务器正忙，请稍后再试'), { rule: null, detail: '服务器正忙，请稍后再试', field: null })
  })

  test('字段错误落到对应的框', () => {
    assert.equal(explainAdminError(400, 'username_taken', '用户名已存在').field, 'username')
    assert.equal(explainAdminError(400, 'bad_node', '没有匹配任何已知权限的节点：x').field, 'nodes')
    assert.equal(explainAdminError(400, 'role_exists', '角色标识已存在').field, 'name')
    assert.equal(explainAdminError(500, 'internal', '服务器内部错误').rule, null)
  })
})
