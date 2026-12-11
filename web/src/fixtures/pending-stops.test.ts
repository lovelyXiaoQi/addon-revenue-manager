/*
 * 示例的假服务端：总览里发往网易、作品操作停下来等人的十二类（同 internal/pending 的 Stops 与 routes_overview.go 的挑人，提交
 * 451cce4、97b3e92、2b2a879）。单独一个文件：从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { StopKind, StopTodo } from '@/types/overview'

import { patchComponent } from './components.ts'
import { STOP_KINDS, sampleStopTodos } from './pending-stops.ts'
import { sampleClockNow } from './submissions.ts'

const OPERATE = { id: 1, operate: true, submit: true, review: true }
const now = () => sampleClockNow()
const of = (list: StopTodo[], kind: StopKind) => list.find((t) => t.kind === kind)

describe('总览里停下来等人的十二类', () => {
  test('有作品操作权限的人：十二类都有，按要紧的先后；每类的件数、最早的时刻、要紧', () => {
    const list = sampleStopTodos(OPERATE, now())
    assert.deepEqual(
      list.map((t) => t.kind),
      STOP_KINDS,
    )
    for (const t of list) {
      assert.equal(t.since, Math.min(...t.entries.map((e) => e.at)), t.kind)
      assert.deepEqual(
        t.entries.map((e) => e.at),
        t.entries.map((e) => e.at).toSorted((a, b) => a - b),
        t.kind,
      )
    }
    assert.deepEqual(
      list.map((t) => [t.kind, t.urgent]).filter(([, u]) => u),
      [
        ['send_unknown', true],
        ['uncertain_creates', true],
        ['work_op_unknown', true],
        ['dlc_missing', true],
        ['send_awaiting_commit', true],
      ],
    )
  })

  test('发往网易的几类：结果不明、待确认（回执有效时刻，离过期不到 30 分钟要紧）、失败（代号、网易指出的字段）、排队、已批准没动', () => {
    const list = sampleStopTodos(OPERATE, now())
    const unknown = of(list, 'send_unknown')
    assert.ok(unknown?.entries.some((e) => e.submission_id === 45 && e.title === '像素家具 · 厨房篇' && e.urgent))
    const commit = of(list, 'send_awaiting_commit')?.entries[0]
    assert.deepEqual([commit?.submission_id, commit?.urgent, typeof commit?.valid_until], [38, true, 'number'])
    // 早一个小时看：离过期还远，不要紧
    const earlier = of(sampleStopTodos(OPERATE, now() - 3600), 'send_awaiting_commit')
    assert.deepEqual([earlier?.urgent, earlier?.entries[0]?.urgent], [false, false])
    const failed = of(list, 'send_failed')
    const rejected = failed?.entries.find((e) => e.submission_id === 41)
    assert.deepEqual([rejected?.code, rejected?.fields], ['netease_rejected', ['item_name', 'channel', 'mod_version']])
    assert.ok(failed?.entries.some((e) => e.submission_id === 57 && e.code === 'receipts_stale' && e.fields.length === 0))
    assert.deepEqual(
      of(list, 'send_confirm_queue')?.entries.map((e) => e.submission_id),
      [47],
    )
    assert.deepEqual(
      of(list, 'send_approved_idle')?.entries.map((e) => [e.submission_id, e.account_label]),
      [
        [19, '账号 3'],
        [28, '账号 2'],
        [48, '旧账号'],
      ],
    )
  })

  test('未了结的新建按账号一件，count 是各账号条数之和', () => {
    const creates = of(sampleStopTodos(OPERATE, now()), 'uncertain_creates')
    assert.deepEqual(
      creates?.entries.map((e) => [e.account_label, e.count]),
      [
        ['账号 2', 6],
        ['账号 3', 1],
        ['账号 1', 2],
      ],
    )
    assert.equal(creates?.count, 9)
    assert.equal(creates?.entries[0]?.title, '矿洞探险')
    // 每个账号带没了结的那几条的编号（早的在前），页面定位到最早那一条
    assert.deepEqual(
      creates?.entries.map((e) => e.uncertain_create_ids.length),
      [6, 1, 2],
    )
  })

  test('作品操作的几类：结果不明标出三种代号、等确认排队、副包缺失、传到网易未提审（主包未挂）、审核通过未上架', () => {
    const list = sampleStopTodos(OPERATE, now())
    const codes = of(list, 'work_op_unknown')?.entries.map((e) => e.code) ?? []
    assert.ok(['slaves_missing', 'related_changed', 'unexpected_online', 'price_mismatch'].every((c) => codes.includes(c)))
    // 滑轮扩展挂到主包之后只有主包的版本号变了
    assert.deepEqual(
      of(list, 'work_op_unknown')
        ?.entries.filter((e) => e.related_changed_version_only)
        .map((e) => [e.component_name, e.code]),
      [['滑轮扩展', 'related_changed']],
    )
    // 审核驳回未处理：像素画框（看到驳回两天了，之后没有提审、自测、提交）
    assert.deepEqual(
      of(list, 'review_rejected_idle')?.entries.map((e) => [e.component_name, e.listing_id, e.component_id, e.urgent]),
      [['像素画框', 71, 7, false]],
    )
    assert.deepEqual(
      of(list, 'work_op_confirm_queue')?.entries.map((e) => [e.component_name, e.op_kind, e.operation_id]),
      [
        ['齿条扩展', 'self_test', 26],
        ['星空观测台', 'apply_review', 7],
      ],
    )
    const missing = of(list, 'dlc_missing')?.entries[0]
    assert.deepEqual([missing?.component_name, missing?.master_name, missing?.count, missing?.operation_id], ['风扇扩展', '田园厨房', 1, 23])
    assert.deepEqual(
      of(list, 'sent_not_applied')?.entries.map((e) => [e.component_name, e.submission_id, e.master_not_attached]),
      [['传送带扩展包', 52, true]],
    )
    assert.deepEqual(
      of(list, 'accepted_not_online')?.entries.map((e) => e.component_name),
      ['矿灯扩展', '雪灯扩展'],
    )
  })

  test('没有作品操作权限的：只看已批准没发的，且只列自己提交的、自己批准的', () => {
    assert.deepEqual(
      sampleStopTodos({ id: 2, operate: false, submit: true, review: false }, now()).map((t) => [t.kind, t.entries.map((e) => e.submission_id)]),
      [['send_approved_idle', [48]]],
    )
    assert.deepEqual(
      sampleStopTodos({ id: 1, operate: false, submit: false, review: true }, now()).map((t) => t.kind),
      ['send_approved_idle'],
    )
    assert.deepEqual(sampleStopTodos({ id: 9, operate: false, submit: true, review: false }, now()), [])
    assert.deepEqual(sampleStopTodos({ id: 2, operate: false, submit: false, review: false }, now()), [])
  })

  test('审核驳回未处理另给有 items.view 的组件负责人：只列自己负责的；没有 items.view 的负责人不给', () => {
    const owner = { id: 99, operate: false, submit: false, review: false, memberId: 3, items: true }
    // 像素画框没有负责人：谁都不给
    assert.deepEqual(sampleStopTodos(owner, now()), [])
    patchComponent(7, { owner_member_id: 3 })
    try {
      assert.deepEqual(
        sampleStopTodos(owner, now()).map((t) => [t.kind, t.entries.map((e) => e.component_name)]),
        [['review_rejected_idle', ['像素画框']]],
      )
      assert.deepEqual(sampleStopTodos({ ...owner, memberId: 1 }, now()), [])
      // 打不开组件页的负责人：不给这一类
      assert.deepEqual(sampleStopTodos({ ...owner, items: false }, now()), [])
    } finally {
      patchComponent(7, { owner_member_id: null })
    }
  })
})
