import type { Egress, EgressProbe, EgressTest, NeteaseConnection } from '@/types/netease-connection'

import { NOW } from './now.ts'

/*
 * 连网易的设置的示例（只在开发服务器上选了示例身份时用）：几种状态可以在面板底下切换——
 * 经中转（刚切换）、直连（配置了中转）、没配置中转、经中转最近失败。测出口的结果跟着状态变，每人每分钟最多测 3 次（第 4 次 429）。
 * 写操作改这里的内存（刷新页面复原）。都写成函数，不在模块顶层调用（生产构建里连同示例数据一起删掉）。
 */

export type ConnectionScenario = 'relay' | 'direct' | 'unconfigured' | 'relay_failing'

export const CONNECTION_SCENARIOS: readonly { key: ConnectionScenario; label: string }[] = [
  { key: 'relay', label: '经中转（刚切换）' },
  { key: 'direct', label: '直连（配置了中转）' },
  { key: 'unconfigured', label: '没配置中转' },
  { key: 'relay_failing', label: '经中转最近失败' },
]

const RELAY_ADDR = '10.8.0.1:8443'
const RELAY_HOSTS = ['mc-launcher.webapp.163.com', 'dl.reg.163.com', 'mcdev.webapp.163.com']
export const PROBE_TARGET = 'https://mcdev.webapp.163.com/arris-egress-probe'

/** 请求间隔的默认值和范围（同 accounts.DefaultMinIntervalMS 等）。 */
export const MIN_INTERVAL = { default: 2000, min: 500, max: 10_000 } as const

function seed(scenario: ConnectionScenario): NeteaseConnection {
  const base: NeteaseConnection = {
    egress: 'direct',
    relay_configured: true,
    relay_addr: RELAY_ADDR,
    relay_hosts: [...RELAY_HOSTS],
    switched_at: 0,
    last_ok_at: NOW - 40,
    last_fail_at: 0,
    last_fail_reason: '',
    min_interval_ms: MIN_INTERVAL.default,
    min_interval_default_ms: MIN_INTERVAL.default,
    min_interval_min_ms: MIN_INTERVAL.min,
    min_interval_max_ms: MIN_INTERVAL.max,
  }
  switch (scenario) {
    case 'relay':
      return { ...base, egress: 'relay', switched_at: NOW - 3 * 60, last_ok_at: NOW - 25, min_interval_ms: 1200 }
    case 'direct':
      return { ...base, last_fail_at: NOW - 2 * 3600, last_fail_reason: '连接网易超时（10 秒）' }
    case 'unconfigured':
      return { ...base, relay_configured: false, relay_addr: '' }
    case 'relay_failing':
      return {
        ...base,
        egress: 'relay',
        switched_at: NOW - 50 * 60,
        last_ok_at: NOW - 48 * 60,
        last_fail_at: NOW - 90,
        last_fail_reason: `经中转连接网易失败：dial tcp ${RELAY_ADDR}: i/o timeout`,
      }
  }
}

let state: { scenario: ConnectionScenario; conn: NeteaseConnection; tests: number[] } | null = null

function current() {
  state ??= { scenario: 'relay', conn: seed('relay'), tests: [] }
  return state
}

export function sampleConnectionScenario(): ConnectionScenario {
  return current().scenario
}

export function setSampleConnectionScenario(scenario: ConnectionScenario): void {
  state = { scenario, conn: seed(scenario), tests: current().tests }
}

export function sampleConnection(): NeteaseConnection {
  return { ...current().conn, relay_hosts: [...current().conn.relay_hosts] }
}

/** 改设置（调用方先查过取值、身份确认）：切换出口记下时刻；返回改后的。 */
export function patchSampleConnection(patch: { egress?: Egress; min_interval_ms?: number }): NeteaseConnection {
  const s = current()
  const next = { ...s.conn }
  if (patch.egress !== undefined && patch.egress !== next.egress) {
    next.egress = patch.egress
    next.switched_at = NOW
    // 经新的出口还没有成败记录
    next.last_ok_at = 0
    next.last_fail_at = 0
    next.last_fail_reason = ''
  }
  if (patch.min_interval_ms !== undefined) next.min_interval_ms = patch.min_interval_ms
  s.conn = next
  return sampleConnection()
}

/**
 * 测一次（同 Egress.Probe）：直连约 300 毫秒、经中转约 120 毫秒（拿到 404 就算连通）；经中转最近失败的那个状态里中转连不上。
 * 每人每分钟最多 3 次：超了返回要等几秒。nowMs 是真实时间（毫秒）。
 */
export function sampleProbe(nowMs: number): { ok: true; test: EgressTest } | { ok: false; retryAfter: number } {
  const s = current()
  s.tests = s.tests.filter((t) => nowMs - t < 60_000)
  if (s.tests.length >= 3) {
    const oldest = s.tests[0] ?? nowMs
    return { ok: false, retryAfter: Math.max(1, Math.ceil((oldest + 60_000 - nowMs) / 1000)) }
  }
  s.tests.push(nowMs)
  const jitter = (n: number) => n + Math.round(((nowMs / 7) % 40) - 20)
  const results: EgressProbe[] = [{ egress: 'direct', ok: true, status: 404, elapsed_ms: jitter(312), error: '' }]
  if (s.conn.relay_configured) {
    results.push(
      s.scenario === 'relay_failing'
        ? { egress: 'relay', ok: false, status: 0, elapsed_ms: 10_000, error: `经中转连接网易失败：dial tcp ${RELAY_ADDR}: i/o timeout` }
        : { egress: 'relay', ok: true, status: 404, elapsed_ms: jitter(118), error: '' },
    )
  }
  return { ok: true, test: { target: PROBE_TARGET, tested_at: NOW, results } }
}
