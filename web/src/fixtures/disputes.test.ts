import assert from 'node:assert/strict'
import { test } from 'node:test'

import { accountLabel } from './accounts.ts'
import { disputeView, listDisputes, resolveDisputes } from './disputes.ts'
import { flowRowOn } from './flow.ts'
import { periodDetailById } from './periods.ts'

const NOW = 1_796_620_200
const BY = { id: 1, name: '管理员' }

const a1pe = () => periodDetailById(3)?.accounts.find((a) => a.account_id === 1 && a.platform === 'pe')
/** 2026-12 期账号 1 · PE：齿轮工坊那批争议的关联日 12-01 在这一期。 */
const a1peDec = () => periodDetailById(4)?.accounts.find((a) => a.account_id === 1 && a.platform === 'pe')

/** 2026-11 期账号 2 · PC：像素旗帜 11-21 是相邻日不可信的争议。 */
const a2pcNov = () => periodDetailById(3)?.accounts.find((a) => a.account_id === 2 && a.platform === 'pc')?.coverage

/** 预览时看到的：这几条现在的编号和版本。 */
const seenOf = (ids: readonly number[]) =>
  new Map(listDisputes({ openOnly: false }).filter((d) => ids.includes(d.id)).map((d) => [d.id, d.version] as [number, number]))

test('示例的流水争议：按账号、平台、组件、日期排；带版本和关联日；没裁决的那几天只算争议、不算缺失，照样拦计算', () => {
  const open = listDisputes({ from: '2026-10-23', to: '2026-11-21', openOnly: true })
  assert.deepEqual(
    open.map((d) => [d.account_id, d.component_id, d.day, d.kind, d.version]),
    [
      [1, 1, '2026-11-14', 'shrunk', 1],
      [1, 1, '2026-11-15', 'shrunk', 1],
      [1, 7, '2026-11-03', 'shrunk', 2],
      [2, 8, '2026-10-23', 'lead_zero', 1],
      [2, 14, '2026-11-21', 'untrusted', 1],
    ],
  )
  // 相邻日不可信的那一条：库里没有这一天
  const untrusted = open.at(-1)
  assert.deepEqual([untrusted?.stored_missing, untrusted?.stored.order_count, untrusted?.stored_fetched_at, untrusted?.upstream.order_count], [true, 0, 0, 2])
  assert.ok(open.slice(0, -1).every((d) => !d.stored_missing))
  // 库里的值就是现在的流水（计算按它）
  const first = open[0]
  assert.ok(first)
  assert.equal(first.stored.order_count, flowRowOn(1, 'pe', '2026-11-14')?.order_count)
  assert.ok(first.upstream.order_count < first.stored.order_count)
  // 齿轮工坊那一批少的 6 单记到了 12-01（2026-12 期）
  assert.deepEqual(
    disputeView(first, accountLabel).linked_days.map((m) => [m.component_id, m.day, m.period, m.new_orders - m.old_orders]),
    [[1, '2026-12-01', '2026-12', 6]],
  )
  assert.deepEqual(disputeView(open[2] ?? first, accountLabel).linked_days, [])
  const row = a1pe()
  assert.deepEqual([row?.coverage?.disputed_days, row?.coverage?.incomplete, row?.coverage?.missing_days, row?.coverage?.linked_days], [3, 0, 0, 0])
  // 关联日在 2026-12 期：那一期的账号行带着它和对应的争议在哪一期哪天
  const dec = a1peDec()?.coverage
  assert.deepEqual(
    dec?.links.map((k) => [k.component_id, k.day, k.batch, k.disputes.map((d) => `${d.period} ${d.day}`)]),
    [[1, '2026-12-01', '7c1e9a40d2b35f86', ['2026-11 2026-11-14', '2026-11 2026-11-15']]],
  )
  assert.equal(dec?.linked_days, 1)
})

test('保留库里的之前要拉到今天：齿轮工坊手机版那批是 needsPull（什么都没改）；采用上游的不受限（下一个用例）', () => {
  const gears = listDisputes({ openOnly: true }).filter((d) => d.batch === '7c1e9a40d2b35f86')
  const seen = new Map(gears.map((d) => [d.id, d.version] as [number, number]))
  const behind = resolveDisputes({ batch: '7c1e9a40d2b35f86' }, 'keep', BY, NOW, seen)
  assert.ok(!Array.isArray(behind) && behind !== 'empty' && 'needsPull' in behind)
  assert.deepEqual(behind.needsPull.map((d) => d.day), ['2026-11-14', '2026-11-15'])
  assert.ok(gears.every((d) => d.resolution === null))
  // 版本先核对：看到的版本不对时是 changed，不是 needsPull
  const stale = resolveDisputes({ batch: '7c1e9a40d2b35f86' }, 'keep', BY, NOW, new Map())
  assert.ok(!Array.isArray(stale) && stale !== 'empty' && 'changed' in stale)
})

test('整组采用上游的：写进上游的值，那几天算拉全、算过的行流水变了，关联日跟着了结；再裁决同一组是 dispute_changed（此刻没有），什么都没选是 empty', () => {
  const ids = listDisputes({ openOnly: true }).filter((d) => d.batch === '7c1e9a40d2b35f86').map((d) => d.id)
  const before = flowRowOn(1, 'pe', '2026-11-14')?.order_count ?? 0
  const out = resolveDisputes({ batch: '7c1e9a40d2b35f86' }, 'accept', BY, NOW, seenOf(ids))
  assert.ok(Array.isArray(out))
  assert.deepEqual(
    out.map((r) => [r.dispute.day, r.before.order_count - r.after.order_count, r.complete_before, r.complete_after, r.dispute.resolution]),
    [
      ['2026-11-14', 3, false, true, 'accept'],
      ['2026-11-15', 3, false, true, 'accept'],
    ],
  )
  assert.equal(flowRowOn(1, 'pe', '2026-11-14')?.order_count, before - 3)
  const row = a1pe()
  assert.deepEqual([row?.coverage?.disputed_days, row?.coverage?.incomplete, row?.coverage?.missing_days], [1, 0, 0])
  assert.equal(row?.drift?.components, 1)
  assert.deepEqual([a1peDec()?.coverage?.linked_days, a1peDec()?.coverage?.links], [0, []])
  assert.deepEqual(resolveDisputes({ batch: '7c1e9a40d2b35f86' }, 'accept', BY, NOW, seenOf(ids)), { changed: [] })
  assert.equal(resolveDisputes({}, 'keep', BY, NOW, new Map()), 'empty')
})

test('版本对不上不裁决：像素画框 11-03 的候选值在第一次裁决时又变了，回答此刻的一条；带上新版本再裁决才成', () => {
  const sel = { componentId: 7, platform: 'pe', from: '2026-11-01', to: '2026-11-05' } as const
  const [pixel] = listDisputes({ componentId: 7, openOnly: true })
  assert.ok(pixel)
  const before = flowRowOn(7, 'pe', '2026-11-03')?.order_count
  const changed = resolveDisputes(sel, 'keep', BY, NOW, new Map([[pixel.id, 2]]))
  assert.ok(!Array.isArray(changed) && changed !== 'empty' && 'changed' in changed)
  assert.deepEqual(
    changed.changed.map((d) => [d.id, d.version, d.upstream_fetched_at, d.resolution]),
    [[pixel.id, 3, NOW, null]],
  )
  // 保留库里的：流水不变，那一天算拉全；裁决过的只在 status=all 里
  const out = resolveDisputes(sel, 'keep', BY, NOW, new Map([[pixel.id, 3]]))
  assert.ok(Array.isArray(out))
  assert.deepEqual(out.map((r) => [r.dispute.component_id, r.before.order_count === r.after.order_count]), [[7, true]])
  assert.equal(flowRowOn(7, 'pe', '2026-11-03')?.order_count, before)
  assert.deepEqual([a1pe()?.coverage?.disputed_days, a1pe()?.coverage?.incomplete], [0, 0])
  assert.equal(listDisputes({ openOnly: true }).length, 2)
  assert.equal(listDisputes({ openOnly: false }).filter((d) => d.resolved_by === BY.id).length, 3)
})

test('相邻日不可信的只能采用上游的：保留库里的是 badDecision（什么都没改）；采用上游的写进那一天，之后算拉全', () => {
  const [u] = listDisputes({ componentId: 14, openOnly: true })
  assert.ok(u)
  assert.equal(u.kind, 'untrusted')
  // 没裁决之前：11-21 只算争议，缺的是 11-19、11-20
  assert.deepEqual([a2pcNov()?.disputed_days, a2pcNov()?.missing_days, a2pcNov()?.disputes.map((d) => [d.kind, d.stored_missing])], [1, 2, [['untrusted', true]]])
  assert.deepEqual(resolveDisputes({ ids: [u.id] }, 'keep', BY, NOW, new Map([[u.id, u.version]])), { badDecision: '2026-11-21' })
  assert.equal(u.resolution, null)
  const out = resolveDisputes({ ids: [u.id] }, 'accept', BY, NOW, new Map([[u.id, u.version]]))
  assert.ok(Array.isArray(out))
  assert.deepEqual(out.map((r) => [r.before.order_count, r.after.order_count]), [[0, 2]])
  assert.equal(flowRowOn(14, 'pc', '2026-11-21')?.order_count, 2)
  assert.deepEqual([a2pcNov()?.disputed_days, a2pcNov()?.missing_days], [0, 2])
})

