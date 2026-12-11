import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { AdminUser } from '@/types/admin'

import { PERMISSION_REGISTRY, ROLES, USERS, roleView, userView } from '../../fixtures/admin.ts'
import { resolveWith } from '../../lib/perm.ts'
import {
  accountPatterns,
  advancedPatterns,
  countFullAdmins,
  describePattern,
  explainNodes,
  groupNodes,
  hasAdvancedPatterns,
  holdersOf,
  isEffective,
  manageProblem,
  patternDiff,
  patternProblem,
  patternSuggestions,
  patternsOf,
  permissionDiff,
  provenanceText,
  roleChangeImpact,
  roleEditability,
  rolePatterns,
  roleSummary,
  scopeNote,
  type ActorInfo,
  type SourcedPattern,
} from './roles-model.ts'

const registry = PERMISSION_REGISTRY
const keys = registry.map((n) => n.key)
const roles = ROLES.map(roleView)
const users = USERS.map(userView)
const role = (name: string) => roles.find((r) => r.name === name) ?? assert.fail(name)
const user = (username: string) => users.find((u) => u.username === username) ?? assert.fail(username)
const fromRole = (pattern: string, name = '测试'): SourcedPattern => ({ pattern, source: { kind: 'role', id: 99, name } })
const fromUser = (pattern: string): SourcedPattern => ({ pattern, source: { kind: 'user' } })
const explain = (...patterns: SourcedPattern[]) => new Map(explainNodes(patterns, keys).map((n) => [n.key, n]))
const actorOf = (patterns: string[], memberId: number | null = null, id = 100): ActorInfo => ({ id, memberId, perms: resolveWith(patterns, keys) })

describe('explainNodes：每个节点的结论和出处', () => {
  test('通配加否定：运营角色', () => {
    const m = explain(...role('ops').nodes.map((p) => fromRole(p, '运营')))
    assert.equal(m.get('income.manage')?.state, 'denied')
    assert.deepEqual(m.get('income.manage')?.grantedBy.map((p) => p.pattern), ['income.*'])
    assert.deepEqual(m.get('income.manage')?.deniedBy.map((p) => p.pattern), ['-income.manage'])
    assert.equal(m.get('income.view.all')?.state, 'granted')
    assert.equal(m.get('items.manage')?.state, 'granted')
    assert.equal(m.get('payments.manage')?.state, 'none')
  })

  test('.all 带出 .own；.own 被否定时不带出；.all 被否定时也不带出', () => {
    let m = explain(fromRole('payments.view.all'))
    assert.equal(m.get('payments.view.own')?.state, 'derived')
    assert.equal(m.get('payments.view.own')?.derivedFrom, 'payments.view.all')
    m = explain(fromRole('payments.view.all'), fromUser('-payments.view.own'))
    assert.equal(m.get('payments.view.own')?.state, 'denied')
    assert.equal(m.get('payments.view.all')?.state, 'granted')
    m = explain(fromRole('payments.view.all'), fromUser('-payments.view.all'))
    assert.equal(m.get('payments.view.all')?.state, 'denied')
    assert.equal(m.get('payments.view.own')?.state, 'none')
  })

  test('否定来自另一个来处时，能说出是谁给的、谁去掉的', () => {
    const m = explain(...rolePatterns([role('finance').id], roles), fromUser('-payments.manage'))
    const node = m.get('payments.manage')
    assert.equal(node?.state, 'denied')
    assert.deepEqual(node?.grantedBy.map((p) => p.source), [{ kind: 'role', id: role('finance').id, name: '财务' }])
    assert.deepEqual(node?.deniedBy.map((p) => p.source), [{ kind: 'user' }])
  })

  test('生效的节点与服务端的解析一致（每个示例账号）', () => {
    for (const u of users) {
      const patterns = accountPatterns(u.roles.map((r) => r.id), u.nodes, roles)
      const effective = explainNodes(patterns, keys).filter(isEffective).map((n) => n.key).toSorted()
      assert.deepEqual(effective, u.permissions, u.username)
      assert.deepEqual(effective, [...resolveWith(patternsOf(patterns), keys)].toSorted(), u.username)
    }
  })

  test('出处说成一句话：哪个角色、哪条写法给的，被谁去掉的', () => {
    const m = explain(fromRole('payments.*', '运营'), fromRole('payments.view.all', '只读'), fromUser('-payments.manage'))
    const text = (key: string) => {
      const node = m.get(key)
      return node ? provenanceText(node, registry) : ''
    }
    assert.equal(text('payments.view.all'), '来自角色「运营」的 payments.*、角色「只读」')
    assert.equal(text('payments.view.own').trim(), '来自角色「运营」的 payments.*')
    assert.equal(text('payments.manage'), '被单独写法去掉（角色「运营」的 payments.* 给了）')
    assert.equal(text('balance.view.all'), '')
    const derived = explain(fromRole('income.view.all', '只读')).get('income.view.own')
    assert.equal(derived ? provenanceText(derived, registry) : '', '继承自「查看全部流水，含各账号到账金额」')
  })

  test('* 放行全部；-* 压过一切', () => {
    assert.ok(explainNodes([fromRole('*')], keys).every((n) => n.state === 'granted'))
    assert.ok(explainNodes([fromRole('*'), fromUser('-*')], keys).every((n) => n.state === 'denied'))
  })
})

describe('节点和写法的说明', () => {
  test('按登记表分组，保持顺序', () => {
    assert.deepEqual(
      groupNodes(registry).map((g) => g.name),
      ['账目', '打款', '流水与结算', '成员与组件', '上传', '系统'],
    )
    assert.deepEqual(groupNodes(registry)[1]?.nodes.map((n) => n.key), ['payments.view.own', 'payments.view.all', 'payments.manage'])
  })

  test('数据范围：.own 与 .all', () => {
    assert.equal(scopeNote('balance.view.own', keys)?.scope, 'own')
    assert.equal(scopeNote('income.view.all', keys)?.scope, 'all')
    assert.equal(scopeNote('payments.manage', keys), null)
  })

  test('写法的种类、匹配到什么、说明', () => {
    const all = describePattern('*', registry)
    assert.equal(all.kind, 'all')
    assert.equal(all.matches.length, keys.length)
    const wildcard = describePattern('payments.*', registry)
    assert.equal(wildcard.kind, 'wildcard')
    assert.deepEqual(wildcard.matches, ['payments.view.own', 'payments.view.all', 'payments.manage'])
    const negated = describePattern('-income.manage', registry)
    assert.ok(negated.negated)
    assert.match(negated.text, /^去掉「创建结算期、录入到账金额、计算分成」/)
    const unknown = describePattern('legacy.thing', registry)
    assert.deepEqual(unknown.matches, [])
    assert.match(unknown.text, /不认识的写法/)
  })

  test('通配、否定、不认识的写法单独列出，不会被当成「没有权限」', () => {
    assert.deepEqual(advancedPatterns(['*'], keys), ['*'])
    assert.deepEqual(advancedPatterns(role('ops').nodes, keys), ['-income.manage', 'income.*', 'items.*'])
    assert.deepEqual(advancedPatterns(['items.view', 'legacy.thing'], keys), ['legacy.thing'])
    assert.ok(hasAdvancedPatterns(['-payments.view.all']))
    assert.ok(!hasAdvancedPatterns(['items.view']))
  })

  test('加写法的候选：通配、否定，已有的不列', () => {
    const list = patternSuggestions(keys, ['payments.*'])
    assert.ok(list.includes('*'))
    assert.ok(list.includes('balance.view.*'))
    assert.ok(list.includes('-admin.audit'))
    assert.ok(!list.includes('payments.*'))
  })

  test('能不能加：格式与服务端一致；放行的不能含自己没有的；否定总能加', () => {
    const actor = actorOf(['items.view', 'admin.roles'])
    assert.deepEqual(patternProblem(' items.view ', actor.perms, registry), { pattern: 'items.view' })
    assert.deepEqual(patternProblem('-items.manage', actor.perms, registry), { pattern: '-items.manage' })
    assert.deepEqual(patternProblem('Items.view', actor.perms, registry), { error: '权限节点格式不对：Items.view' })
    assert.deepEqual(patternProblem('foo.*', actor.perms, registry), { error: '没有匹配任何已知权限的节点：foo.*' })
    const blocked = patternProblem('items.*', actor.perms, registry)
    assert.ok('error' in blocked && blocked.error.includes('「登记组件、设置负责人和分成比例」'))
  })

  test('角色摘要：全部、项数（要双因素认证的计数）、无权限、仅否定写法', () => {
    assert.equal(roleSummary(role('admin'), registry), '全部权限')
    assert.equal(roleSummary(role('member'), registry), '5 项')
    assert.equal(roleSummary(role('finance'), registry), '12 项 · 要双因素认证 4')
    assert.equal(roleSummary({ nodes: [], permissions: [] }, registry), '无权限')
    assert.equal(roleSummary({ nodes: ['-payments.manage'], permissions: [] }, registry), '仅否定写法')
  })
})

describe('差异与影响', () => {
  test('写法和生效权限的增减', () => {
    assert.deepEqual(patternDiff(['a', 'b'], ['b', 'c']), { added: ['c'], removed: ['a'] })
    assert.deepEqual(permissionDiff(['items.view'], ['items.view', 'admin.audit', 'balance.view.own'], keys), {
      gained: ['balance.view.own', 'admin.audit'],
      lost: [],
    })
  })

  test('改角色：每个持有者多了什么、少了什么，谁会被要求设置双因素身份认证', () => {
    const member = role('member')
    const impact = roleChangeImpact(member.id, [...member.nodes, 'payments.manage'], users, roles, registry)
    assert.deepEqual(impact.map((i) => i.user.username), ['jia', 'yi', 'bing', 'ding', 'wu'])
    for (const i of impact) assert.deepEqual(i.gained, ['payments.manage'])
    // 都没开双因素身份认证，加了特权节点以后都要设置
    assert.ok(impact.every((i) => i.needsTotp))
  })

  test('删角色：持有者失去它给的权限；否定写法随角色一起消失时会多出权限', () => {
    const ops = role('ops')
    const impact = roleChangeImpact(ops.id, null, users, roles, registry)
    assert.deepEqual(impact.map((i) => i.user.username), ['ding'])
    assert.deepEqual(impact[0]?.lost, ['income.view.all', 'members.view', 'items.view', 'items.manage'])
    assert.equal(impact[0]?.needsTotp, false)
  })

  test('完整管理员的个数（只数启用的）', () => {
    assert.equal(countFullAdmins(users, roles, keys), 1)
    assert.equal(countFullAdmins(users, roles, keys, { roleId: role('admin').id, nodes: ['items.view'] }), 0)
  })
})

describe('谁能管谁、谁能改哪个角色', () => {
  const admin = actorOf(['*'], null, 1)
  const finance = actorOf(role('finance').nodes.concat('admin.users', 'admin.roles'), null, 3)

  test('管理不了权限比自己多的账号；授权组件要能看全部流水', () => {
    assert.equal(manageProblem(user('caiwu'), admin, registry), null)
    assert.match(manageProblem(user('admin'), finance, registry) ?? '', /^超出你的权限：/)
    const memberOnly = actorOf(['admin.users', 'balance.view.own', 'payments.view.own', 'income.view.own', 'uploads.submit', 'uploads.view.own'], 9)
    assert.match(manageProblem(user('jia'), memberOnly, registry) ?? '', /^指向另一位成员：/)
    const noIncomeAll = actorOf(['admin.users', 'income.view.own'], null)
    assert.equal(manageProblem(user('waibao'), noIncomeAll, registry), '有授权组件，需要「查看全部流水」')
  })

  test('系统角色、没有管理角色权限、持有者更强、角色里有自己没有的权限', () => {
    assert.equal(roleEditability(role('admin'), admin, true, holdersOf(role('admin').id, users), registry).meta, false)
    assert.deepEqual(roleEditability(role('member'), admin, false, holdersOf(role('member').id, users), registry).reasons, ['无管理角色权限'])
    assert.deepEqual(roleEditability(role('admin'), admin, true, holdersOf(role('admin').id, users), registry).reasons, ['系统角色'])
    const finance2 = roleEditability(role('finance'), actorOf(['admin.roles', 'items.view']), true, holdersOf(role('finance').id, users), registry)
    assert.equal(finance2.meta, false)
    assert.equal(finance2.reasons[0], '持有者权限比你多：「财务小周」')
    // 没人持有的角色里有自己没有的权限：只能改名称和说明，可以删
    const lonely = { ...role('viewer'), id: 77, name: 'lonely', user_count: 0 }
    const e = roleEditability(lonely, actorOf(['admin.roles', 'items.view']), true, [], registry)
    assert.deepEqual([e.meta, e.nodes, e.remove], [true, false, true])
    assert.match(e.reasons[0] ?? '', /^超出你的权限：/)
    assert.deepEqual(roleEditability(role('member'), admin, true, holdersOf(role('member').id, users), registry), { meta: true, nodes: true, remove: true, reasons: [] })
  })

  test('不知道持有者是谁时，持有者那一条交给服务端', () => {
    const e = roleEditability(role('finance'), actorOf(['admin.roles', ...role('finance').nodes]), true, null, registry)
    assert.deepEqual([e.meta, e.nodes, e.remove], [true, true, true])
  })
})

const pick = (f: (u: AdminUser) => boolean) => users.filter(f).map((u) => u.username)

test('示例数据里的账号能演示要求的几种情况', () => {
  assert.deepEqual(pick((u) => !u.is_active), ['wu'])
  assert.deepEqual(pick((u) => u.locked), ['bing'])
  assert.deepEqual(pick((u) => u.must_change_password), ['yi'])
  assert.deepEqual(pick((u) => u.totp_required && !u.totp_enabled), ['ding'])
  assert.ok(roles.some((r) => !r.is_system && hasAdvancedPatterns(r.nodes)))
})
