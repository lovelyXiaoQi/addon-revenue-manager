/*
 * 解析规则要与 internal/perm/perm.go 一致：下面的用例照抄 perm_test.go 的 TestResolve
 * 和 TestDefaultRolesResolveAsDocumented。前端的登记表就是 Go 的 perm.registry（顺序也一样）。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  PERMISSION_NODES,
  coverageGaps,
  coversWith,
  makePermissions,
  normalizePattern,
  resolvePermissions,
  resolveWith,
  scopedFamiliesOf,
} from './perm.ts'

const resolved = (...patterns: string[]) => [...resolvePermissions(patterns)].toSorted()
const everything = [...PERMISSION_NODES].toSorted()
const without = (prefix: string) => everything.filter((k) => !k.startsWith(prefix))

describe('resolvePermissions（与 Go 的 TestResolve 相同的用例）', () => {
  const cases: [name: string, patterns: string[], want: string[]][] = [
    ['没有写法', [], []],
    ['单个节点', ['items.view'], ['items.view']],
    ['通配加否定', ['payments.*', '-payments.manage', 'items.view'], ['items.view', 'payments.view.all', 'payments.view.own']],
    ['星号是全部', ['*'], everything],
    ['未知节点不放行任何东西', ['nonexistent.node'], []],
    ['通配必须按整段匹配', ['pay.*', 'payment.*', 'payments.view'], []],
    ['中间层通配', ['balance.view.*'], ['balance.view.all', 'balance.view.own']],
    ['all 自动带出 own', ['payments.view.all'], ['payments.view.all', 'payments.view.own']],
    ['own 不会带出 all', ['payments.view.own'], ['payments.view.own']],
    ['否定 all 后 own 也不再带出', ['payments.view.all', '-payments.view.all'], []],
    ['否定 all 但单独给了 own', ['payments.view.all', '-payments.view.all', 'payments.view.own'], ['payments.view.own']],
    ['否定 own 时 all 不带出 own', ['payments.view.all', '-payments.view.own'], ['payments.view.all']],
    ['通配给出的 own 不受否定 all 影响', ['payments.*', '-payments.view.all'], ['payments.manage', 'payments.view.own']],
    ['否定与顺序无关', ['-admin.*', '*', 'admin.users'], without('admin.')],
    ['否定通配压过精确授予', ['admin.users', '-admin.*'], []],
    ['否定全部', ['*', '-*'], []],
    ['只有否定', ['-payments.manage'], []],
    ['不合规的写法被忽略', ['', '-', '--payments.manage', '.*', 'Payments.manage', 'items.view'], ['items.view']],
  ]
  for (const [name, patterns, want] of cases) {
    test(name, () => assert.deepEqual(resolved(...patterns), [...want].toSorted()))
  }

  test('已解析的节点名再解析一遍结果不变', () => {
    const once = [...resolvePermissions(['*', '-admin.audit'])]
    assert.deepEqual([...resolvePermissions(once)].toSorted(), once.toSorted())
  })
})

describe('默认角色（与迁移脚本一致）', () => {
  test('财务', () => {
    assert.deepEqual(
      resolved(
        'balance.view.all',
        'payments.view.all',
        'payments.manage',
        'income.view.all',
        'income.manage',
        'sync.manage',
        'members.view',
        'items.view',
        'settings.netease',
      ),
      [
        'balance.view.all',
        'balance.view.own',
        'income.manage',
        'income.view.all',
        'income.view.own',
        'items.view',
        'members.view',
        'payments.manage',
        'payments.view.all',
        'payments.view.own',
        'settings.netease',
        'sync.manage',
      ],
    )
  })
  test('成员、访客', () => {
    assert.deepEqual(resolved('balance.view.own', 'payments.view.own', 'income.view.own'), [
      'balance.view.own',
      'income.view.own',
      'payments.view.own',
    ])
    assert.deepEqual(resolved('income.view.own'), ['income.view.own'])
  })
})

describe('makePermissions', () => {
  test('has / hasAny / hasAll', () => {
    const p = makePermissions(['items.*', 'payments.view.own'])
    assert.ok(p.has('items.view'))
    assert.ok(p.has('items.manage'))
    assert.ok(!p.has('members.view'))
    assert.ok(p.hasAny('members.view', 'items.view'))
    assert.ok(!p.hasAny())
    assert.ok(p.hasAll('items.view', 'items.manage'))
    assert.ok(!p.hasAll('items.view', 'members.view'))
    assert.ok(p.hasAll())
  })

  test('数据范围', () => {
    const admin = makePermissions(['*'])
    assert.equal(admin.scope('payments.view'), 'all')
    const member = makePermissions(['balance.view.own', 'payments.view.own', 'income.view.own'])
    assert.equal(member.scope('income.view'), 'own')
    assert.equal(member.scope('balance.view'), 'own')
    const viewer = makePermissions(['income.view.all', '-income.view.own'])
    assert.equal(viewer.scope('income.view'), 'all')
    assert.equal(makePermissions([]).scope('income.view'), 'none')
  })

  test('settings.notify（通知设置）由 * 和 settings.* 放行，与 settings.netease 互不相干', () => {
    assert.ok(makePermissions(['*']).has('settings.notify'))
    assert.ok(!makePermissions(['settings.netease']).has('settings.notify'))
    assert.ok(makePermissions(['settings.*']).has('settings.notify'))
    assert.ok(!makePermissions(['settings.*', '-settings.notify']).has('settings.notify'))
  })

  test('上传：view.all 带出 view.own；审批、作品操作是单独的节点', () => {
    const reviewer = makePermissions(['uploads.view.all', 'uploads.review'])
    assert.equal(reviewer.scope('uploads.view'), 'all')
    assert.ok(reviewer.has('uploads.view.own'))
    assert.ok(!reviewer.has('uploads.submit'))
    const member = makePermissions(['uploads.submit', 'uploads.view.own'])
    assert.equal(member.scope('uploads.view'), 'own')
    assert.ok(!member.has('uploads.review'))
    assert.deepEqual(resolved('uploads.*'), ['uploads.review', 'uploads.submit', 'uploads.view.all', 'uploads.view.own'])
    assert.ok(makePermissions(['*']).has('works.operate'))
  })

  test('登记表的顺序与 Go 的 perm.registry 一致', () => {
    assert.deepEqual(PERMISSION_NODES.slice(-6), ['settings.netease', 'settings.notify', 'settings.brand', 'admin.users', 'admin.roles', 'admin.audit'])
  })
})

/*
 * 按服务端登记表解析的那一组（账号与角色管理用）。登记表就是 Go 的 perm.registry，
 * 用例照抄 perm_test.go 的 TestResolve、TestNormalize*、TestCovers。
 */
const GO_KEYS: readonly string[] = PERMISSION_NODES
const goResolved = (...patterns: string[]) => [...resolveWith(patterns, GO_KEYS)].toSorted()
const goSet = (...patterns: string[]) => resolveWith(patterns, GO_KEYS)

describe('resolveWith（对照服务端登记表）', () => {
  test('与前端登记表的解析一致', () => {
    const cases: string[][] = [
      [],
      ['payments.*', '-payments.manage', 'items.view'],
      ['*'],
      ['payments.view.all', '-payments.view.all', 'payments.view.own'],
      ['payments.*', '-payments.view.all'],
      ['-admin.*', '*', 'admin.users'],
      ['', '-', '--payments.manage', '.*', 'Payments.manage', 'items.view'],
    ]
    for (const patterns of cases) {
      assert.deepEqual(
        goResolved(...patterns),
        resolved(...patterns),
        patterns.join(' '),
      )
    }
  })

  test('* 只放行登记表里的节点', () => {
    assert.deepEqual(goResolved('*'), [...GO_KEYS].toSorted())
    assert.ok(goSet('*').has('settings.notify'))
    assert.ok(!goSet('*').has('settings.qq'))
  })

  test('数据范围族由登记表推出', () => {
    assert.deepEqual(scopedFamiliesOf(GO_KEYS).toSorted(), ['balance.view', 'income.view', 'payments.view', 'promotions.materials', 'uploads.view'])
    assert.deepEqual(scopedFamiliesOf(['a.own', 'b.own', 'b.all']), ['b'])
  })
})

describe('normalizePattern（与 Go 的 Normalize 相同）', () => {
  test('合法的写法：去掉首尾空白（含全角空格）', () => {
    const cases: [string, string][] = [
      ['payments.manage', 'payments.manage'],
      ['  payments.manage \t\n', 'payments.manage'],
      ['*', '*'],
      ['-*', '-*'],
      ['payments.*', 'payments.*'],
      ['-payments.*', '-payments.*'],
      ['balance.view.*', 'balance.view.*'],
      [' -admin.audit ', '-admin.audit'],
      ['　income.view.own\n', 'income.view.own'],
    ]
    for (const [raw, want] of cases) assert.deepEqual(normalizePattern(raw, GO_KEYS), { ok: true, pattern: want }, raw)
  })

  test('格式不对、匹配不到任何节点：说明与服务端一字不差', () => {
    const badFormat = ['', '   ', 'Admin.users', 'payments..view', '--payments.manage', 'pay*', 'payments.', '*.manage', 'payments.*.all', '- payments.manage', 'payments.manage2', '打款.管理']
    for (const raw of badFormat) assert.deepEqual(normalizePattern(raw, GO_KEYS), { ok: false, error: `权限节点格式不对：${raw}` }, raw)
    const noMatch = ['foo.bar', '-foo.*', 'pay.*', 'payments.view', 'admin.users.*', 'settings.qq']
    for (const raw of noMatch) {
      assert.deepEqual(normalizePattern(raw, GO_KEYS), { ok: false, error: `没有匹配任何已知权限的节点：${raw}` }, raw)
    }
  })
})

describe('coversWith / coverageGaps（与 Go 的 Covers 相同）', () => {
  const own = goSet('balance.view.own')
  const all = goSet('balance.view.all')
  const cases: [name: string, actor: Set<string>, actorMember: number | null, target: Set<string>, targetMember: number | null, want: boolean][] = [
    ['同一个成员的 own', own, 1, own, 1, true],
    ['own 不能指向别的成员', own, 1, own, 2, false],
    ['有 all 的人可以给任何成员 own', all, null, own, 2, true],
    ['有 all 的人绑定了别的成员也一样', all, 1, own, 2, true],
    ['操作人没绑定成员、只有 own，不能给绑定了成员的账号', own, null, own, 2, false],
    ['目标没绑定成员时 own 看不到数据，可以放行', own, 1, own, null, true],
    ['双方都没绑定成员', own, null, own, null, true],
    ['目标权限更多', own, 1, all, 1, false],
    ['目标有操作人没有的节点', goSet('admin.users'), null, goSet('admin.users', 'items.view'), null, false],
    ['空目标总是被覆盖', new Set(), null, new Set(), 3, true],
    ['空操作人覆盖不了任何权限', new Set(), 1, own, 1, false],
    ['全部权限覆盖一切', goSet('*'), null, goSet('*'), 9, true],
    ['每个范围族分别判断：一族有 all、另一族只有 own', goSet('balance.view.all', 'payments.view.own'), 1, goSet('balance.view.own', 'payments.view.own'), 2, false],
    ['每个范围族分别判断：都有 all', goSet('balance.view.all', 'payments.view.all'), 1, goSet('balance.view.own', 'payments.view.own'), 2, true],
    ['目标自己是 all 时不看成员', goSet('income.view.all'), 1, goSet('income.view.all'), 2, true],
    ['非范围节点不看成员', goSet('items.view', 'members.view'), 1, goSet('items.view'), 2, true],
  ]
  for (const [name, actor, actorMember, target, targetMember, want] of cases) {
    test(name, () => assert.equal(coversWith(actor, actorMember, target, targetMember, GO_KEYS), want))
  }

  test('说得出缺了什么', () => {
    assert.deepEqual(coverageGaps(goSet('admin.users'), null, goSet('admin.users', 'items.view', 'payments.manage'), null, GO_KEYS), {
      missing: ['payments.manage', 'items.view'],
      ownConflicts: [],
    })
    assert.deepEqual(coverageGaps(goSet('admin.users', 'payments.view.own'), 1, goSet('payments.view.own'), 2, GO_KEYS), {
      missing: [],
      ownConflicts: ['payments.view.own'],
    })
  })

  test('uploads.view.own 按账号（自己建的提交），不按绑定的成员比；按成员的照旧（b139）', () => {
    const actor = goSet('uploads.view.own', 'balance.view.own')
    assert.ok(coversWith(actor, 1, goSet('uploads.view.own'), 2, GO_KEYS))
    assert.ok(coversWith(actor, null, goSet('uploads.view.own'), 2, GO_KEYS))
    assert.deepEqual(coverageGaps(actor, 1, goSet('uploads.view.own', 'balance.view.own'), 2, GO_KEYS).ownConflicts, ['balance.view.own'])
    assert.deepEqual(coverageGaps(goSet('balance.view.own'), 1, goSet('uploads.view.own'), 1, GO_KEYS).missing, ['uploads.view.own'])
  })
})
