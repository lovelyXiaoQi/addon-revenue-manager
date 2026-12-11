import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { AuditItem } from '@/types/admin'

import { MIN_INTERVAL, patchSampleConnection, sampleConnection, sampleProbe, setSampleConnectionScenario } from '../../fixtures/netease-connection.ts'
import { actionLabel, describeDetail, detailSummary, egressSwitched } from './audit-model.ts'
import { egressPlan, intervalPlan, parseInterval, probeText, recentlySwitched, shortReason } from './connection-model.ts'

const conn = { min_interval_ms: 2000, min_interval_default_ms: 2000, min_interval_min_ms: 500, min_interval_max_ms: 10_000 }

describe('网易连接：出口', () => {
  test('切换后 10 分钟内算刚切换；没切换过（0）不算', () => {
    assert.equal(recentlySwitched({ switched_at: 1000 }, 1000 + 599), true)
    assert.equal(recentlySwitched({ switched_at: 1000 }, 1000 + 600), false)
    assert.equal(recentlySwitched({ switched_at: 0 }, 100), false)
  })

  test('切换的确认：动作和去向，后果一句', () => {
    assert.deepEqual(egressPlan('relay'), { title: '出口切换为经中转', consequence: '切换后现有登录状态可能失效，需重新登录。' })
    assert.equal(egressPlan('direct').title, '出口切换为直连')
  })

  test('测出口的一条：成功写耗时，失败写原因（经中转的去掉统一的前缀）', () => {
    assert.equal(probeText({ egress: 'direct', ok: true, status: 404, elapsed_ms: 312, error: '' }), '312 ms')
    assert.equal(probeText({ egress: 'relay', ok: false, status: 0, elapsed_ms: 10_000, error: '经中转连接网易失败：dial tcp 10.8.0.1:8443: i/o timeout' }), 'dial tcp 10.8.0.1:8443: i/o timeout')
    assert.equal(shortReason('连接网易超时（10 秒）'), '连接网易超时（10 秒）')
  })
})

describe('网易连接：请求间隔', () => {
  test('只认范围里的整数', () => {
    assert.deepEqual(parseInterval('800', conn), { ok: true, value: 800 })
    assert.deepEqual(parseInterval(' 10000 ', conn), { ok: true, value: 10_000 })
    assert.deepEqual(parseInterval('499', conn), { ok: false, message: '最小 500' })
    assert.deepEqual(parseInterval('10001', conn), { ok: false, message: '最大 10000' })
    assert.deepEqual(parseInterval('1.5', conn), { ok: false, message: '填整数' })
    assert.deepEqual(parseInterval('', conn), { ok: false, message: '填整数' })
  })

  test('确认框：比默认值小时多一句后果', () => {
    assert.equal(intervalPlan(conn, 800).consequence, '同一账号两次请求的最小间隔由 2000 毫秒改为 800 毫秒。间隔越短越容易被网易限流。')
    assert.equal(intervalPlan(conn, 3000).consequence, '同一账号两次请求的最小间隔由 2000 毫秒改为 3000 毫秒。')
    assert.equal(intervalPlan({ ...conn, min_interval_ms: 800 }, 2000).consequence, '同一账号两次请求的最小间隔由 800 毫秒改为 2000 毫秒。')
  })
})

const item = (action: string, detail: unknown): Pick<AuditItem, 'action' | 'detail'> => ({ action, detail: JSON.stringify(detail) })

describe('网易连接：审计', () => {
  test('改了的出口、间隔写成「从 → 到」', () => {
    const it = item('settings.netease_connection_updated', { egress: { from: 'direct', to: 'relay' }, min_interval_ms: { from: 2000, to: 800 }, relay: '10.8.0.1:8443' })
    assert.equal(actionLabel(it.action), '修改网易连接（出口、请求间隔）')
    assert.deepEqual(
      describeDetail(it).fields.map((f) => [f.label, f.value]),
      [
        ['出口', '直连 → 经中转'],
        ['请求间隔', '2000 → 800 毫秒'],
        ['中转', '10.8.0.1:8443'],
      ],
    )
    assert.equal(detailSummary(describeDetail(item('settings.netease_connection_updated', { min_interval_ms: { from: 2000, to: 1200 } }))), '请求间隔：2000 → 1200 毫秒')
  })

  test('网易事件带 egress_switched 时标出口刚切换；别的动作不看', () => {
    assert.equal(egressSwitched(item('netease.session_expired', { kind: 'session_expired', egress_switched: true })), true)
    assert.equal(egressSwitched(item('netease.keepalive_failed', { kind: 'keepalive_failed' })), false)
    assert.equal(egressSwitched(item('settings.netease_login', { egress_switched: true })), false)
  })
})

describe('网易连接：示例数据', () => {
  test('几种状态；切换出口记下时刻、清掉旧出口的成败', () => {
    setSampleConnectionScenario('unconfigured')
    assert.deepEqual([sampleConnection().relay_configured, sampleConnection().relay_addr], [false, ''])
    setSampleConnectionScenario('direct')
    const next = patchSampleConnection({ egress: 'relay', min_interval_ms: 800 })
    assert.deepEqual([next.egress, next.switched_at > 0, next.last_fail_at, next.min_interval_ms], ['relay', true, 0, 800])
    assert.equal(MIN_INTERVAL.default, 2000)
  })

  test('测出口：没配置中转只有直连；经中转最近失败的那个状态里中转失败；每分钟 3 次，第 4 次给要等几秒', () => {
    setSampleConnectionScenario('unconfigured')
    const t0 = 1_000_000
    const first = sampleProbe(t0)
    assert.ok(first.ok)
    if (first.ok) assert.deepEqual(first.test.results.map((r) => r.egress), ['direct'])
    setSampleConnectionScenario('relay_failing')
    const second = sampleProbe(t0 + 1000)
    assert.ok(second.ok)
    if (second.ok) assert.deepEqual(second.test.results.map((r) => [r.egress, r.ok]), [['direct', true], ['relay', false]])
    assert.ok(sampleProbe(t0 + 2000).ok)
    const fourth = sampleProbe(t0 + 3000)
    assert.deepEqual(fourth, { ok: false, retryAfter: 57 })
    assert.ok(sampleProbe(t0 + 61_000).ok)
  })
})
