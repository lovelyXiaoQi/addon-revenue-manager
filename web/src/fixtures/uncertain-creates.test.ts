/*
 * 示例的假服务端：账号名下未了结的新建（同 internal/submissions/send_uncertain.go）——列出（读网易）、不能了结的各种原因、两种了结
 * 与它们的拒绝。单独一个文件：从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { NOW } from './now.ts'
import {
  UncertainRejection,
  checkResolveUncertain,
  sampleOpenCreateCounts,
  sampleResolveUncertain,
  sampleUncertainCreates,
  sampleUncertainSummary,
  type UncertainEnv,
  type UncertainViewer,
} from './uncertain-creates.ts'

const ADMIN: UncertainViewer = { id: 1, operate: true }
const READER: UncertainViewer = { id: 2, operate: false }
const STATES: Record<number, string> = { 44: 'unknown', 45: 'unknown', 47: 'confirm_queue', 49: 'cancelled' }
const env: UncertainEnv = { now: () => NOW, submissionState: (id) => STATES[id] ?? '' }

function rejected(run: () => unknown): { status: number; code: string; extra: unknown } {
  try {
    run()
  } catch (error) {
    if (error instanceof UncertainRejection) return { status: error.status, code: error.code, extra: error.extra }
    throw error
  }
  throw new Error('没有被拒')
}

const byId = (accountId: number, id: number) => sampleUncertainCreates(ADMIN, accountId, env).items.find((x) => x.id === id)
const codes = (list: readonly { code: string }[] | undefined) => (list ?? []).map((b) => b.code)

describe('列出', () => {
  test('没有 works.operate 403、账号不存在 404；没有没了结的不读网易（read_at 0）；读不了网易时同读接口的错误', () => {
    assert.equal(rejected(() => sampleUncertainCreates(READER, 1, env)).status, 403)
    assert.equal(rejected(() => sampleUncertainCreates(ADMIN, 99, env)).status, 404)
    assert.deepEqual(sampleUncertainCreates(ADMIN, 4, env), { account_id: 4, read_at: 0, list_complete: true, list_problem: '', items: [] })
    const r = rejected(() => sampleUncertainCreates(ADMIN, 3, env))
    assert.deepEqual([r.status, r.code], [409, 'netease_unavailable'])
  })

  test('每条：作品名、哪份提交和它此刻的状态、最后一次写、多久了、最早能了结成没建成的时刻（从最后一次写算）；同名的置顶', () => {
    const one = sampleUncertainCreates(ADMIN, 1, env)
    assert.deepEqual([one.list_complete, one.list_problem, one.read_at, one.items.map((x) => x.id)], [false, '网易说有 14 件、读到 12 件', NOW, [1, 2]])
    const kitchen = one.items[0]
    assert.deepEqual(
      [kitchen?.item_name, kitchen?.submission_id, kitchen?.submission_state, kitchen?.first_write_at, kitchen?.last_write_at, kitchen?.age_seconds, kitchen?.resolvable_at],
      ['像素家具 · 厨房篇', 45, 'unknown', NOW - 60 * 60, NOW - 55 * 60, 55 * 60, NOW - 55 * 60 + 24 * 3600],
    )
    assert.deepEqual(kitchen?.same_name, ['4620998812034572207', '4620998812034573301', '4620998812034574418'])
    assert.equal(byId(2, 6)?.submission_id, null)
  })

  test('不能了结的原因：那份提交还没定结论、未满 24 小时、列表不完整、有同名的、认出了那次建成的、没有能选的', () => {
    const kitchen = byId(1, 1)
    assert.deepEqual(codes(kitchen?.blockers.not_created), ['submission_open', 'resolve_too_soon', 'list_incomplete', 'same_name_found', 'same_found'])
    assert.deepEqual(codes(kitchen?.blockers.matched), ['submission_open'])
    assert.deepEqual([kitchen?.can.not_created, kitchen?.can.matched], [false, false])
    // 一天以上、提交删了：账号 1 的列表不完整，只能选中
    const minecart = byId(1, 2)
    assert.deepEqual([codes(minecart?.blockers.not_created), minecart?.can.matched], [['list_incomplete', 'same_name_found', 'same_found'], true])
    // 只凭资源包 md5 认出了两件：same_found 的说明分开写（选中确实是那次建的那一件）；选中哪一件都要带 confirmed_platform_created
    assert.match(minecart?.blockers.not_created.find((b) => b.code === 'same_found')?.detail ?? '', /有只凭资源包的 md5 认出来的作品（4620358102660088801、4620358102660089902）：可能是那次建成的.*选中确实是那次建的那一件/)
    assert.deepEqual(
      minecart?.found.map((x) => [x.match, x.match_by]),
      [
        ['same', 'md5'],
        ['same', 'md5'],
      ],
    )
    assert.equal(rejected(() => sampleResolveUncertain(ADMIN, 1, 2, { decision: 'matched', item_id: '4620358102660089902' }, env)).code, 'confirmation_required')
    // 传动齿轮组：只凭 md5 的排前面、凭地址的在后——说明只说凭地址的那件；选只凭 md5 的 400 bad_item_id（带了确认也不行）
    const gear = byId(2, 10)
    assert.match(gear?.blockers.not_created.find((b) => b.code === 'same_found')?.detail ?? '', /认出了那次建成的作品（4620192837460771348：文件的地址和回执一样）：只能选中它/)
    assert.equal(gear?.can.matched, true)
    assert.equal(rejected(() => sampleResolveUncertain(ADMIN, 2, 10, { decision: 'matched', item_id: '4620192837460771120', confirmed_platform_created: true }, env)).code, 'bad_item_id')
    const island = byId(2, 4)
    assert.deepEqual([codes(island?.blockers.not_created), codes(island?.blockers.matched)], [['submission_open', 'resolve_too_soon'], ['submission_open', 'nothing_found']])
    const cave = byId(2, 5)
    assert.deepEqual([cave?.can.not_created, cave?.can.matched], [true, true])
    const old = byId(2, 6)
    assert.deepEqual([old?.can.not_created, old?.can.matched, codes(old?.blockers.matched)], [true, false, ['nothing_found']])
    // 3 小时前的、有一件认不出的：没建成未满 24 小时；就是这一件能点（选中认不出的那件另有门槛，见了结）
    const mill = byId(2, 8)
    assert.deepEqual([codes(mill?.blockers.not_created), mill?.can.matched], [['resolve_too_soon'], true])
  })
})

describe('了结', () => {
  test('先回答的拒绝：没带确认、decision 不对、编号不对、不存在 / 不是这个账号的、那份提交还没定结论、未满 24 小时（带 retry_after）', () => {
    assert.equal(rejected(() => checkResolveUncertain(ADMIN, 2, 6, { decision: 'not_created' }, env)).code, 'confirmation_required')
    assert.equal(rejected(() => checkResolveUncertain(ADMIN, 2, 6, { decision: 'sent' as 'matched' }, env)).code, 'bad_decision')
    assert.equal(rejected(() => checkResolveUncertain(ADMIN, 2, 5, { decision: 'matched', item_id: '123' }, env)).code, 'bad_item_id')
    assert.equal(rejected(() => checkResolveUncertain(ADMIN, 1, 5, { decision: 'matched', item_id: '4620192837460440017' }, env)).status, 404)
    assert.equal(rejected(() => checkResolveUncertain(ADMIN, 2, 3, { decision: 'matched', item_id: '4620192837465905512' }, env)).code, 'submission_open')
    const soon = rejected(() => checkResolveUncertain(ADMIN, 1, 1, { decision: 'not_created', confirmed_not_on_netease: true }, { ...env, submissionState: () => 'sent' }))
    assert.equal(soon.code, 'resolve_too_soon')
    assert.ok(((soon.extra as { retry_after?: number }).retry_after ?? 0) > 0)
  })

  test('选中不是认出来的、也不同名的：要带 confirmed_same_work、离最后一次写满 24 小时（带 retry_after）', () => {
    assert.equal(rejected(() => sampleResolveUncertain(ADMIN, 2, 5, { decision: 'matched', item_id: '4620192837460440017' }, env)).code, 'confirmation_required')
    const soon = rejected(() => sampleResolveUncertain(ADMIN, 2, 8, { decision: 'matched', item_id: '4620192837460552206', confirmed_same_work: true }, env))
    assert.equal(soon.code, 'resolve_too_soon')
    assert.ok(((soon.extra as { retry_after?: number }).retry_after ?? 0) > 20 * 3600)
  })

  test('再读一次列表之后的拒绝：列表不完整；选的不在基线之后新出现的里', () => {
    assert.equal(rejected(() => sampleResolveUncertain(ADMIN, 1, 2, { decision: 'not_created', confirmed_not_on_netease: true }, env)).code, 'list_incomplete')
    assert.equal(rejected(() => sampleResolveUncertain(ADMIN, 2, 5, { decision: 'matched', item_id: '4620192837460440099' }, env)).code, 'bad_item_id')
  })

  test('没建成（带确认）、就是这一件：回了结之后的这一条；之后不在列表里，再了结 409 already_resolved', () => {
    const old = sampleResolveUncertain(ADMIN, 2, 6, { decision: 'not_created', confirmed_not_on_netease: true }, env)
    assert.deepEqual([old.resolution, old.matched_item_id, old.resolved_at, codes(old.blockers.not_created)], ['not_created', '', NOW, ['already_resolved']])
    const cave = sampleResolveUncertain(ADMIN, 2, 5, { decision: 'matched', item_id: '4620192837460440017', confirmed_same_work: true }, env)
    assert.deepEqual([cave.resolution, cave.matched_item_id], ['matched', '4620192837460440017'])
    assert.deepEqual(
      sampleUncertainCreates(ADMIN, 2, env).items.map((x) => x.id),
      [10, 3, 4, 8],
    )
    // 传动齿轮组：选凭地址认出来的那件，不用另外确认
    const gear = sampleResolveUncertain(ADMIN, 2, 10, { decision: 'matched', item_id: '4620192837460771348' }, env)
    assert.deepEqual([gear.resolution, gear.matched_item_id], ['matched', '4620192837460771348'])
    assert.equal(rejected(() => checkResolveUncertain(ADMIN, 2, 6, { decision: 'not_created', confirmed_not_on_netease: true }, env)).code, 'already_resolved')
  })
})

describe('只查库的个数', () => {
  test('每个账号没了结的条数；汇总只列有的账号，按给的先后；没有 works.operate 403', () => {
    // 上面了结了账号 2 的三条（矿洞探险、旧版测试包、传动齿轮组）
    assert.deepEqual(sampleOpenCreateCounts(), { 1: 2, 2: 3, 3: 1 })
    const accounts = [
      { id: 1, label: '账号 1' },
      { id: 2, label: '账号 2' },
      { id: 3, label: '账号 3' },
      { id: 4, label: '账号 4' },
    ]
    assert.deepEqual(sampleUncertainSummary(ADMIN, accounts), {
      total: 6,
      accounts: [
        { account_id: 1, account_label: '账号 1', open: 2 },
        { account_id: 2, account_label: '账号 2', open: 3 },
        { account_id: 3, account_label: '账号 3', open: 1 },
      ],
    })
    assert.equal(rejected(() => sampleUncertainSummary({ id: 2, operate: false }, accounts)).status, 403)
  })
})
