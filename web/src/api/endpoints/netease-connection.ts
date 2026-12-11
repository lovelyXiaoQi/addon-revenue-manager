import { ApiError, apiFetch, withReauth } from '@/api/http'
import { sampleForbidden, samplePrincipal, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { appendAudit } from '@/fixtures/admin'
import {
  CONNECTION_SCENARIOS,
  patchSampleConnection,
  sampleConnection,
  sampleConnectionScenario,
  sampleProbe,
  setSampleConnectionScenario,
  type ConnectionScenario,
} from '@/fixtures/netease-connection'
import type { EgressTest, NeteaseConnection, NeteaseConnectionPatch } from '@/types/netease-connection'

/*
 * 连网易的设置（internal/api/routes_netease_conn.go）。三个接口个人访问令牌都不能用。
 * - 读：sync.manage 或 settings.netease；
 * - 改：settings.netease，要身份确认（403 reauth_required，请求层弹出、确认后重发）；取值先查（400 bad_egress、
 *   bad_min_interval_ms、invalid_input，409 relay_not_configured），这几项在身份确认之前回答；
 * - 测：settings.netease，不要身份确认，每人每分钟 3 次（429 rate_limited 带 retry_after）。
 * 开发服务器上选了示例身份时改用示例数据（src/fixtures/netease-connection.ts）。
 */

type Options = { signal?: AbortSignal }

const PATH = '/api/netease/connection'
const sample = () => import.meta.env.DEV && !usesBackendAuth()

/** GET /api/netease/connection。 */
export async function fetchNeteaseConnection(options: Options = {}): Promise<NeteaseConnection> {
  if (import.meta.env.DEV && sample()) {
    return sampleResponse(() => {
      if (!sampleViewer().permissions.hasAny('sync.manage', 'settings.netease')) sampleForbidden()
      return sampleConnection()
    })
  }
  return apiFetch<NeteaseConnection>(PATH, { signal: options.signal })
}

/**
 * PUT /api/netease/connection：没带的项不改；改了立即生效（切换出口时旧出口的空闲连接关掉，经中转连不上就是失败、不回退
 * 直连；新间隔从每个账号的下一个请求起算）。回复同读。
 */
export async function updateNeteaseConnection(patch: NeteaseConnectionPatch): Promise<NeteaseConnection> {
  if (import.meta.env.DEV && sample()) return withReauth(() => sampleResponse(() => sampleUpdate(patch)))
  return apiFetch<NeteaseConnection>(PATH, { method: 'PUT', body: patch })
}

/** POST /api/netease/connection/test：分别经直连和经中转（配置了的话）各测一次（每条最多等 10 秒）。 */
export async function testNeteaseConnection(): Promise<EgressTest> {
  if (import.meta.env.DEV && sample()) {
    return sampleResponse(() => {
      if (!sampleViewer().permissions.has('settings.netease')) sampleForbidden()
      const r = sampleProbe(Date.now())
      if (!r.ok) {
        const detail = `测得太频繁，${r.retryAfter} 秒后再试`
        throw new ApiError(429, 'rate_limited', detail, r.retryAfter, { code: 'rate_limited', detail, retry_after: r.retryAfter })
      }
      return r.test
    })
  }
  return apiFetch<EgressTest>(`${PATH}/test`, { method: 'POST' })
}

/** 示例里切换几种状态的开关；不是示例模式时为 null。 */
export function sampleConnectionScenarios(): { list: readonly { key: ConnectionScenario; label: string }[]; current: ConnectionScenario; set: (s: ConnectionScenario) => void } | null {
  if (!import.meta.env.DEV || !sample()) return null
  return { list: CONNECTION_SCENARIOS, current: sampleConnectionScenario(), set: setSampleConnectionScenario }
}

function bad(code: string, detail: string): never {
  throw new ApiError(400, code, detail)
}

function sampleUpdate(patch: NeteaseConnectionPatch): NeteaseConnection {
  if (!sampleViewer().permissions.has('settings.netease')) sampleForbidden()
  if (patch.egress !== undefined && patch.egress !== 'direct' && patch.egress !== 'relay') bad('bad_egress', '出口只能是 direct 或 relay')
  if (patch.min_interval_ms !== undefined) {
    if (!Number.isInteger(patch.min_interval_ms)) bad('invalid_input', '请求间隔要是整数')
    if (patch.min_interval_ms < 500 || patch.min_interval_ms > 10_000) bad('bad_min_interval_ms', '请求间隔要在 500–10000 毫秒之间')
  }
  if (patch.egress === 'relay' && !sampleConnection().relay_configured) {
    throw new ApiError(409, 'relay_not_configured', '没有配置中转（ARRIS_NETEASE_RELAY），不能改成经中转')
  }
  sampleRequireStepUp()
  const before = sampleConnection()
  const after = patchSampleConnection(patch)
  // 审计只带改了的项（{from, to}）；改成经中转时另带中转地址；什么都没变时不写
  const detail: Record<string, unknown> = {}
  if (after.egress !== before.egress) detail.egress = { from: before.egress, to: after.egress }
  if (after.min_interval_ms !== before.min_interval_ms) detail.min_interval_ms = { from: before.min_interval_ms, to: after.min_interval_ms }
  if (after.egress === 'relay' && detail.egress) detail.relay = after.relay_addr
  if (Object.keys(detail).length > 0) {
    const { user } = samplePrincipal()
    appendAudit({ user_id: user.id, username: user.username, action: 'settings.netease_connection_updated', target: '', detail: JSON.stringify(detail), ip: '10.8.0.12' })
  }
  return after
}
