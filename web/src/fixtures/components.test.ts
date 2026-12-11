/*
 * 组件示例数据的写操作（示例数据模式下「调整比例」「编辑」「跳过拉取」「立即拉取」改的就是它们），
 * 口径与 internal/catalog、internal/flow 一致。每个测试文件在单独的进程里跑，这里改了不影响别的测试。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  COMPONENTS,
  componentById,
  patchComponent,
  putShareSet,
  removeShareSet,
  setPlatformSkip,
  shareHistory,
  shareSetOn,
} from './components.ts'
import { backoffMinutes, recordSyncAttempt, syncStateOf } from './flow.ts'
import { NOW } from './now.ts'

describe('组件', () => {
  test('每个平台都有自己的作品 ID；只上架一个平台时就是组件的主 ID', () => {
    for (const c of COMPONENTS) {
      for (const p of c.platforms) assert.match(p.item_id, /^46\d{17}$/, `${c.name} ${p.platform}`)
      if (c.platforms.length === 1) assert.equal(c.platforms[0]?.item_id, c.item_id)
    }
    const gears = componentById(1)
    assert.ok(gears)
    assert.equal(gears.platforms[0]?.item_id, gears.item_id, '有手机版时主 ID 是手机版的')
    assert.notEqual(gears.platforms[1]?.item_id, gears.item_id, '电脑版是网易上的另一条作品')
    // 网易上每条作品的 ID 都不一样
    const all = COMPONENTS.flatMap((c) => c.platforms.map((p) => p.item_id))
    assert.equal(new Set(all).size, all.length)
  })

  test('只改带了的字段', () => {
    const before = componentById(2)
    assert.ok(before)
    const after = patchComponent(2, { notes: '换了图标' })
    assert.equal(after?.notes, '换了图标')
    assert.equal(after?.owner_member_id, before.owner_member_id)
    assert.equal(after?.sync_interval_minutes, before.sync_interval_minutes)
    assert.equal(patchComponent(2, { owner_member_id: null })?.owner_member_id, null)
    assert.equal(patchComponent(999, { notes: 'x' }), undefined)
  })

  test('跳过拉取：没上架的平台改不了', () => {
    assert.equal(setPlatformSkip(2, 'pc', true), false)
    assert.equal(setPlatformSkip(2, 'pe', true), true)
    assert.equal(componentById(2)?.platforms[0]?.skip_sync, true)
  })
})

describe('分成比例', () => {
  test('同一天重设是替换：只留新的一套，id 是新的', () => {
    const before = shareHistory(1).length
    const first = putShareSet(1, { effective_from: '2026-11-22', note: '', entries: [{ member_id: 2, ratio_bps: 10_000 }] }, NOW, 1)
    assert.equal(first.replaced, false)
    const again = putShareSet(
      1,
      {
        effective_from: '2026-11-22',
        note: '改正',
        entries: [
          { member_id: 3, ratio_bps: 5000 },
          { member_id: 1, ratio_bps: 5000 },
        ],
      },
      NOW,
      1,
    )
    assert.equal(again.replaced, true)
    assert.notEqual(again.set.id, first.set.id)
    assert.equal(shareHistory(1).length, before + 1)
    // 与 catalog.loadEntries 一样按成员 id 排
    assert.deepEqual(again.set.entries.map((e) => e.member_id), [1, 3])
    assert.equal(shareSetOn(1, '2026-12-07')?.id, again.set.id)
    assert.equal(shareSetOn(1, '2026-11-21')?.effective_from, '2026-03-01')
  })

  test('历史新的在前；删除后前一套重新生效', () => {
    const history = shareHistory(1)
    assert.deepEqual(
      history.map((s) => s.effective_from),
      history.map((s) => s.effective_from).toSorted().toReversed(),
    )
    const latest = history[0]
    assert.ok(latest)
    assert.equal(removeShareSet(1, latest.id), true)
    assert.equal(removeShareSet(1, latest.id), false, '不能删两次')
    assert.equal(removeShareSet(2, history[1]?.id ?? 0), false, '不属于这个组件')
    assert.equal(shareSetOn(1, '2026-12-07')?.effective_from, '2026-03-01')
  })
})

describe('立即拉取', () => {
  test('成功：清零失败次数、扩展已拉取的日期、按间隔排下一次', () => {
    const state = recordSyncAttempt(1, 'pc', NOW + 60, { ok: true, from: '2026-11-03', to: '2026-12-07', intervalMinutes: 30 })
    assert.equal(state.failures, 0)
    assert.equal(state.last_success_at, NOW + 60)
    assert.equal(state.next_due_at, NOW + 60 + 30 * 60)
    assert.equal(state.synced_from, '2026-08-23', '不会把已经拉过的更早日期缩回去')
    assert.equal(syncStateOf(1, 'pc')?.last_attempt_at, NOW + 60)
  })

  test('失败：记下原因，失败次数加一，等待时间逐次加倍、最长 6 小时', () => {
    const before = syncStateOf(3, 'pe')
    assert.ok(before)
    const state = recordSyncAttempt(3, 'pe', NOW, { ok: false, error: '超时', intervalMinutes: 30 })
    assert.equal(state.failures, before.failures + 1)
    assert.equal(state.last_success_at, before.last_success_at)
    assert.equal(state.next_due_at, NOW + backoffMinutes(30, state.failures) * 60)
    assert.deepEqual([1, 2, 3, 4, 5].map((n) => backoffMinutes(30, n)), [30, 60, 120, 240, 360])
    assert.equal(backoffMinutes(240, 9), 360)
  })

  test('从没拉过的平台：新建一条', () => {
    const state = recordSyncAttempt(6, 'pe', NOW, { ok: true, from: '2026-11-03', to: '2026-12-07', intervalMinutes: 30 })
    assert.equal(state.synced_from, '2026-11-03')
    assert.equal(state.synced_to, '2026-12-07')
    assert.equal(syncStateOf(6, 'pe')?.failures, 0)
  })
})
