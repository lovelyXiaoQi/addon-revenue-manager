/*
 * 示例的通知（同 internal/notify，提交 106d1f6、828261a）：结算期一类只提醒网易出了新的月份结算单，那条消息末尾一行是 action
 * 「开票；录入新结算期」；到账未录入、到账已按结算单填入不再往外发（历史照旧看得到，排着没发的记成过期、写明原因，不给重发），
 * 排着的通知里也不再有这两种；网易结算单两条之间隔 2 分钟，别的种类 30 分钟。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { RETIRED_KINDS, deliveryLines, resendable } from '../pages/system/notify-model.ts'

import { NOTIFY_CATEGORIES, sampleChannels, sampleNotifications, samplePendingNotifications } from './notify.ts'

const STATEMENT_ACTION = '开票；录入新结算期'

describe('示例：结算期一类的通知', () => {
  test('类别的说明同 kinds.go', () => {
    const period = NOTIFY_CATEGORIES.find((c) => c.key === 'period')
    assert.deepEqual(period, { key: 'period', label: '结算期', description: '网易开发者平台出了新的月份结算单（开票、录入新结算期）', default: true })
  })

  test('只有网易结算单带 action，别的种类为空', () => {
    const list = sampleNotifications()
    const statements = list.filter((n) => n.kind === 'statement_new')
    assert.ok(statements.length >= 2)
    for (const n of statements) assert.equal(n.action, STATEMENT_ACTION)
    for (const n of list) if (n.kind !== 'statement_new') assert.equal(n.action, '', n.kind)
  })

  test('不再往外发的两种：历史照旧列出，没有排着、存着的送达，没发出去的是过期、说明照后端，不给重发', () => {
    const list = sampleNotifications()
    const channels = sampleChannels()
    for (const kind of RETIRED_KINDS) {
      const n = list.find((x) => x.kind === kind)
      assert.ok(n, kind)
      assert.equal(n.category, 'period')
      assert.ok(!n.deliveries.some((d) => d.status === 'pending' || d.status === 'held' || d.status === 'sending'), kind)
      const expired = n.deliveries.filter((d) => d.status === 'expired')
      assert.ok(expired.length > 0, kind)
      for (const d of expired) assert.deepEqual(deliveryLines(d, d.expires_at), ['这种通知已不再发送'])
      assert.deepEqual(resendable(n, channels), [], kind)
    }
    // 每日汇总不再带到账未录入
    const digest = list.find((n) => n.kind === 'digest')
    assert.ok(digest && !digest.lines.some((line) => line.includes('到账未录入')))
  })

  test('排着的通知：没有不再往外发的两种；网易结算单间隔 2 分钟、带 action，别的种类 30 分钟', () => {
    const pending = samplePendingNotifications()
    assert.ok(!pending.some((p) => RETIRED_KINDS.has(p.kind)))
    const statement = pending.find((p) => p.kind === 'statement_new')
    assert.ok(statement)
    assert.equal(statement.waiting, 'cooldown')
    assert.match(statement.note, /^间隔 2 分钟，/)
    assert.equal(statement.action, STATEMENT_ACTION)
    for (const p of pending) {
      if (p.kind !== 'statement_new') assert.equal(p.action, '', p.kind)
      if (p.waiting === 'cooldown' && p.kind !== 'statement_new') assert.match(p.note, /^间隔 30 分钟，/)
    }
    // 预计先发的在前
    const sendAt = pending.map((p) => p.send_at)
    assert.deepEqual(sendAt, sendAt.toSorted((a, b) => a - b))
  })
})
