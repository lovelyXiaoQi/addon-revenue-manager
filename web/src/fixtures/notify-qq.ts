import type { UnixSeconds } from '@/types/common'
import type { QqBot, QqPanel, QqProblem } from '@/types/notify'

/*
 * 通知设置里 QQ 机器人的示例数据（开发服务器上选了示例身份时用）：几种有代表性的状态，示例模式下可以切换（设置页上有个
 * 只在开发服务器上出现的切换）。原因、问题的说法照抄 internal/qqchan、internal/qqbot（reply.go 的 reasonOf、gateway.go 的
 * 关闭码表、grant.go、status.go）。
 *
 * QQ 渠道本身、它的送达记录（存着、待核）在 fixtures/notify.ts；渠道编号、存着和待核的条数由 api/endpoints/notify-qq.ts
 * 合起来（这里不引用 fixtures/notify.ts，免得互相引用）。
 */

export type QqScenario =
  | 'none'
  | 'online'
  | 'denied'
  | 'restricted'
  | 'stopped'
  | 'terminal'
  | 'removed'
  | 'no_channel'
  | 'channel_disabled'
  | 'no_active_channel'
  | 'panel_pending'
  | 'panel_retry'
  | 'panel_failed'
  | 'panel_credential'

export const QQ_SCENARIOS: readonly { key: QqScenario; label: string }[] = [
  { key: 'none', label: '未配置' },
  { key: 'online', label: '在线' },
  { key: 'denied', label: '目标群未授权' },
  { key: 'restricted', label: '主动发送受限' },
  { key: 'stopped', label: '主动发送暂停' },
  { key: 'terminal', label: '长连接终态' },
  { key: 'removed', label: '被移出目标群' },
  { key: 'no_channel', label: '没有 QQ 渠道' },
  { key: 'channel_disabled', label: 'QQ 渠道停用' },
  { key: 'no_active_channel', label: '没有启用的渠道' },
  { key: 'panel_pending', label: '指令面板待同步' },
  { key: 'panel_retry', label: '指令面板失败（会重试）' },
  { key: 'panel_failed', label: '指令面板失败（11253）' },
  { key: 'panel_credential', label: '指令面板失败（凭证，上线时重试）' },
]

/**
 * 这种示例状态下的通知渠道：QQ 渠道没有、启用着还是停用了；飞书渠道照原样还是全部停用（「没有启用的渠道」：QQ 没配置、
 * 飞书都停了，通知哪儿都发不出去）。
 */
export function scenarioChannels(s: QqScenario): { qq: 'none' | 'active' | 'disabled'; feishuActive: boolean } {
  switch (s) {
    case 'none':
    case 'no_channel':
      return { qq: 'none', feishuActive: true }
    case 'no_active_channel':
      return { qq: 'none', feishuActive: false }
    case 'channel_disabled':
      return { qq: 'disabled', feishuActive: true }
    default:
      return { qq: 'active', feishuActive: true }
  }
}

const nowSec = (): UnixSeconds => Math.floor(Date.now() / 1000)

/** 示例里状态的样子：接口回答去掉渠道编号、条数、问题（那三项由 endpoints 合成、按状态算）。 */
export type QqSampleState = Omit<QqBot, 'channel_id' | 'held' | 'review' | 'problems'> & {
  /** 「保存」的 AppSecret（只在示例内存里）。 */
  secretValue: string
}

/** 指令面板这一版的面板项（同 qqchan 的 panelItems，一字不差）。 */
const PANEL_ITEMS: QqPanel['items'] = [
  { name: '今日流水', desc: '今日合计和各账号流水' },
  { name: '本期流水', desc: '本期至今合计和各账号流水' },
  { name: '流水 昨天', desc: '可换成 上周、11月、最近7天' },
  { name: '账号流水', desc: '接网易账号名，可再接时间' },
  { name: '组件流水', desc: '接组件名，可再接时间' },
  { name: '排行 本期', desc: '本期流水前五，可接 按单数' },
  { name: '作品状态', desc: '各状态的作品数，可接组件名' },
  { name: '待处理事项', desc: '平台上待处理的事' },
  { name: '拉取状态', desc: '流水拉取的进度和失败' },
  { name: '帮助', desc: '能用的指令和写法' },
  { name: '绑定', desc: '接平台生成的 8 位绑定码' },
]
const PANEL_VERSION = 3

/** 没同步过的指令面板。 */
function panelNever(): QqPanel {
  return {
    state: 'pending',
    error: '',
    code: null,
    http_status: null,
    ok_at: null,
    attempt_at: null,
    retry_at: null,
    retry_on_online: false,
    current: false,
    version: PANEL_VERSION,
    items: PANEL_ITEMS,
  }
}

/** 目标群确认之后同步上的这一版。 */
function panelSynced(now: UnixSeconds): QqPanel {
  return { ...panelNever(), state: 'ok', ok_at: now - 6 * 86_400 + 40, attempt_at: now - 6 * 86_400 + 40, current: true }
}

/** 主动发送没有权限的错误码（同 qqchan 的 activeRefusedCodes）；受限而码不在这里的是「不认识的错误码」，进问题 active_stopped。 */
const REFUSED = new Set([40034105, 40034102])

type PendingCode = { code: string; expiresAt: UnixSeconds; confirmAtMs: number }

const APP_ID = '102345678'

let scenario: QqScenario = 'online'
let state: QqSampleState = build('online')
let pendingCode: PendingCode | null = null
/** 正在连的长连接什么时候「上线」（毫秒）。 */
let onlineAtMs: number | null = null
/** 群里刚确认了目标群，还没交给 endpoints 去建 QQ 渠道（见 takeSampleQqConfirmed）。 */
let confirmedUnseen = false

function blank(): QqSampleState {
  return {
    configured: false,
    app_id: '',
    secret_set: false,
    enabled: false,
    running: false,
    max_replies: 0,
    active_send: false,
    updated_at: null,
    connection: {
      state: 'offline',
      reason: '',
      close_code: 0,
      since: null,
      next_attempt_at: null,
      last_ready_at: null,
      last_resumed_at: null,
      last_ack_at: null,
      ack_latency_ms: 0,
    },
    gap: null,
    sessions: { remaining: null, total: null, reset_at: null },
    target: { state: 'none', group_tail: '', confirmed_at: null, problem: '', problem_code: null, problem_at: null },
    anchor: null,
    active: { state: 'off', last_ok_at: null, code: null, at: null, retry_at: null },
    sending: 0,
    grant: { state: 'unknown', checked_at: null, denied_since: null, queried_at: null, queryable: true, error: '' },
    panel: panelNever(),
    last_error: null,
    counts: { other_group: 0, c2c: 0, from_bot: 0, duplicate: 0, busy: 0 },
    secretValue: '',
  }
}

/** 在线、目标群已确认、已授权主动发言（别的状态都从它改）。 */
function online(now: UnixSeconds): QqSampleState {
  const base = blank()
  return {
    ...base,
    configured: true,
    app_id: APP_ID,
    secret_set: true,
    enabled: true,
    running: true,
    max_replies: 5,
    active_send: true,
    updated_at: now - 3 * 86_400,
    connection: {
      state: 'online',
      reason: '连接到期',
      close_code: 4009,
      since: now - 2 * 3600,
      next_attempt_at: null,
      last_ready_at: now - 5 * 3600,
      last_resumed_at: now - 2 * 3600,
      last_ack_at: now - 18,
      ack_latency_ms: 46,
    },
    gap: { from: now - 2 * 3600 - 41, to: now - 2 * 3600 },
    sessions: { remaining: 997, total: 1000, reset_at: now + 19 * 3600 },
    target: { state: 'confirmed', group_tail: '7315', confirmed_at: now - 6 * 86_400, problem: '', problem_code: null, problem_at: null },
    anchor: { remaining_seconds: 41 * 60, seq_left: 3 },
    active: { state: 'ok', last_ok_at: now - 50 * 60, code: null, at: null, retry_at: null },
    sending: 1,
    grant: { state: 'allowed', checked_at: now - 2 * 3600, denied_since: null, queried_at: now - 2 * 3600, queryable: true, error: '' },
    // 目标群确认之后同步上的这一版
    panel: panelSynced(now),
    counts: { other_group: 3, c2c: 1, from_bot: 0, duplicate: 2, busy: 1 },
    secretValue: 'sample-app-secret',
  }
}

function build(s: QqScenario): QqSampleState {
  const now = nowSec()
  switch (s) {
    case 'none':
    case 'no_active_channel':
      return blank()
    case 'online':
    case 'no_channel':
    case 'channel_disabled':
      return online(now)
    case 'panel_pending': {
      // 上线时腾讯那边还不是这一版（没同步上）
      const base = online(now)
      return { ...base, panel: { ...panelSynced(now), state: 'pending', current: false, version: PANEL_VERSION } }
    }
    case 'panel_retry': {
      // 临时的失败（腾讯在处理）：退避之后自己再试
      const base = online(now)
      const at = now - 4 * 60
      return {
        ...base,
        panel: { ...panelSynced(now), state: 'failed', error: 'rejected', code: 40030009, http_status: 400, attempt_at: at, retry_at: at + 5 * 60, current: false },
      }
    }
    case 'panel_failed': {
      // 永久的失败（应用没有这个接口的权限）：不自动重试，等手动重新同步
      const base = online(now)
      return {
        ...base,
        panel: { ...panelSynced(now), state: 'failed', error: 'rejected', code: 11253, http_status: 403, ok_at: null, attempt_at: now - 3 * 3600, retry_at: null, current: false },
      }
    }
    case 'panel_credential': {
      // 凭证校验不过：不按时间重试，长连接下一次上线时再试
      const base = online(now)
      return {
        ...base,
        panel: {
          ...panelSynced(now),
          state: 'failed',
          error: 'rejected',
          code: 11243,
          http_status: 401,
          attempt_at: now - 25 * 60,
          retry_at: null,
          retry_on_online: true,
          current: false,
        },
      }
    }
    case 'denied': {
      const base = online(now)
      // 未授权时不做主动尝试，主动发送的状态保持原样；锚点用完了，新通知存着
      return {
        ...base,
        anchor: null,
        active: { state: 'unknown', last_ok_at: null, code: null, at: null, retry_at: null },
        sending: 0,
        // 最近一次查询失败：保留上一次查到的未授权，原因在 error 里
        grant: { state: 'denied', checked_at: now - 25 * 60, denied_since: now - 3 * 3600, queried_at: now - 4 * 60, queryable: true, error: '查询失败：HTTP 504' },
      }
    }
    case 'restricted': {
      const base = online(now)
      return {
        ...base,
        anchor: null,
        active: { state: 'restricted', last_ok_at: now - 2 * 86_400, code: 40034105, at: now - 4 * 3600, retry_at: null },
        sending: 0,
        grant: { state: 'unknown', checked_at: null, denied_since: null, queried_at: now - 4 * 3600, queryable: false, error: '应用无权查询（11253）' },
        last_error: { code: 40035001, reason: 'QQ 返回未识别的错误（40035001）', at: now - 26 * 3600 },
      }
    }
    case 'stopped': {
      // 腾讯回了不认识的错误码：主动发送暂停（restricted，code 是那个码），问题里有 active_stopped
      const base = online(now)
      return {
        ...base,
        anchor: null,
        sending: 0,
        active: { state: 'restricted', last_ok_at: now - 3 * 3600, code: 40034999, at: now - 90 * 60, retry_at: null },
        last_error: { code: 40034999, reason: 'QQ 返回未识别的错误（40034999）', at: now - 90 * 60 },
      }
    }
    case 'terminal': {
      const base = online(now)
      return {
        ...base,
        connection: { ...base.connection, state: 'terminal', reason: '机器人被封禁', close_code: 4915, since: now - 35 * 60, last_ack_at: now - 35 * 60 - 30 },
        anchor: null,
        sending: 0,
        grant: { state: 'allowed', checked_at: now - 26 * 3600, denied_since: null, queried_at: now - 36 * 60, queryable: true, error: '查询失败：HTTP 401' },
      }
    }
    case 'removed': {
      const base = online(now)
      return {
        ...base,
        target: { state: 'removed', group_tail: '7315', confirmed_at: now - 6 * 86_400, problem: '机器人被移出群', problem_code: null, problem_at: now - 70 * 60 },
        anchor: null,
        active: { state: 'unknown', last_ok_at: now - 50 * 60, code: null, at: null, retry_at: null },
        sending: 0,
        grant: { state: 'unknown', checked_at: null, denied_since: null, queried_at: null, queryable: true, error: '' },
      }
    }
  }
}

export function sampleQqScenario(): QqScenario {
  return scenario
}

/** 换一种示例状态（示例模式下设置页上的切换）。 */
export function setSampleQqScenario(s: QqScenario): void {
  scenario = s
  state = build(s)
  pendingCode = null
  onlineAtMs = null
  confirmedUnseen = false
}

/**
 * 示例里此刻的状态：正在连的过一会儿上线；群确认码在群里「发了」之后目标群确认（QQ 渠道由 endpoints 接着建，
 * 见 takeSampleQqConfirmed）。
 */
export function sampleQqState(): QqSampleState {
  const now = nowSec()
  if (onlineAtMs !== null && Date.now() >= onlineAtMs) {
    onlineAtMs = null
    if (state.running) {
      state.connection = {
        ...state.connection,
        state: 'online',
        since: now,
        next_attempt_at: null,
        last_ready_at: now,
        last_ack_at: now,
        ack_latency_ms: 52,
      }
      state.sessions = { remaining: (state.sessions.remaining ?? 1000) - 1, total: 1000, reset_at: state.sessions.reset_at ?? now + 86_400 }
    }
  }
  if (pendingCode && now >= pendingCode.expiresAt) pendingCode = null
  if (pendingCode && Date.now() >= pendingCode.confirmAtMs && state.connection.state === 'online') {
    pendingCode = null
    const changed = state.target.state !== 'none'
    state.target = { state: 'confirmed', group_tail: changed ? '2048' : '7315', confirmed_at: now, problem: '', problem_code: null, problem_at: null }
    // 确认之后查一次授权
    state.grant = { state: 'allowed', checked_at: now, denied_since: null, queried_at: now, queryable: true, error: '' }
    state.anchor = { remaining_seconds: 55 * 60, seq_left: 4 }
    confirmedUnseen = true
  }
  if (state.active_send && state.active.state === 'off') state.active = { ...state.active, state: 'unknown' }
  if (!state.active_send) state.active = { ...state.active, state: 'off' }
  return state
}

/**
 * 群里刚确认了目标群（取一次就清掉）。服务端在确认的同一个事务里建 QQ 渠道（notify.EnsureQQChannel）；QQ 渠道在
 * fixtures/notify.ts，由 api/endpoints/notify-qq.ts 接着建。
 */
export function takeSampleQqConfirmed(): boolean {
  const confirmed = confirmedUnseen
  confirmedUnseen = false
  return confirmed
}

/**
 * 通知不会发到群里的两类（同 qqchan.channelProblems，排在别的问题后面）：机器人在用、目标群已确认（confirmed、unavailable），
 * 却没有 QQ 渠道（从确认的时刻算起）、QQ 渠道停用了（从渠道最近一次修改算起）。channel 是 QQ 渠道，没有时 undefined。
 */
export function sampleQqChannelProblems(s: QqSampleState, channel: { is_active: boolean; updated_at: UnixSeconds } | undefined): QqProblem[] {
  if (!s.configured || !s.running) return []
  if (s.target.state !== 'confirmed' && s.target.state !== 'unavailable') return []
  if (!channel) return [{ problem: 'channel_missing', reason: '', since: s.target.confirmed_at ?? nowSec() }]
  if (!channel.is_active) return [{ problem: 'channel_disabled', reason: '', since: channel.updated_at }]
  return []
}

/** 现在的问题（同 qqchan.Health：没在用时为空；每类一条）。 */
export function sampleQqProblems(s: QqSampleState): QqProblem[] {
  if (!s.configured || !s.running) return []
  const out: QqProblem[] = []
  const c = s.connection
  if (c.state === 'terminal') out.push({ problem: 'terminal', reason: c.reason, since: c.since ?? nowSec() })
  else if (c.state === 'offline' && c.since !== null && nowSec() - c.since > 120) out.push({ problem: 'offline', reason: c.reason, since: c.since })
  if (s.target.state === 'unavailable' || s.target.state === 'removed') {
    out.push({ problem: 'target', reason: s.target.problem, since: s.target.problem_at ?? nowSec() })
  }
  if (s.active_send && s.grant.state === 'denied' && s.grant.denied_since !== null) {
    out.push({ problem: 'proactive_denied', reason: '', since: s.grant.denied_since })
  }
  const a = s.active
  // 同 qqchan.activeStoppedProblem：没有权限而目标群已授权的是「已授权仍被拒」；没有权限而授权不是已授权的不算（未授权的另有问题）
  if (a.state === 'restricted') {
    const refused = a.code !== null && REFUSED.has(a.code)
    const since = a.at ?? nowSec()
    if (refused && s.grant.state === 'allowed') out.push({ problem: 'active_stopped', reason: `已授权仍被拒（错误码 ${a.code}）`, since })
    else if (!refused) out.push({ problem: 'active_stopped', reason: a.code === null ? '未识别的回复' : `错误码 ${a.code}`, since })
  }
  return out
}

// ───────────────────────── 写操作（规则的检查在 endpoints）─────────────────────────

/** 保存配置：换了 AppID 时目标群、确认码、锚点作废；启用且有 AppSecret 时去连（过 2 秒上线），停用时断开。 */
export function saveSampleQq(input: { app_id: string; secret: string; enabled?: boolean; max_replies?: number; active_send?: boolean }): void {
  const now = nowSec()
  const first = !state.configured
  const changedApp = !first && input.app_id !== state.app_id
  const next: QqSampleState = first ? { ...blank(), configured: true, enabled: false, max_replies: 5, active_send: true } : { ...state }
  next.app_id = input.app_id
  if (input.secret !== '') {
    next.secretValue = input.secret
    next.secret_set = true
  }
  if (input.enabled !== undefined) next.enabled = input.enabled
  if (input.max_replies !== undefined) next.max_replies = input.max_replies
  if (input.active_send !== undefined) next.active_send = input.active_send
  if (changedApp) {
    next.target = blank().target
    next.anchor = null
    next.grant = blank().grant
    next.gap = null
    pendingCode = null
  }
  next.updated_at = now
  next.running = next.enabled && next.secret_set
  if (next.running && (changedApp || first || next.connection.state !== 'online')) {
    next.connection = { ...next.connection, state: 'connecting', reason: '', close_code: 0, since: now, next_attempt_at: null }
    onlineAtMs = Date.now() + 2000
  } else if (!next.running) {
    next.connection = { ...next.connection, state: 'offline', reason: '', close_code: 0, since: now, next_attempt_at: null }
    next.anchor = null
    onlineAtMs = null
  }
  state = next
}

/** 重连：清掉终态；在用时去连（过 2 秒上线）。 */
export function reconnectSampleQq(): void {
  const now = nowSec()
  if (!state.configured) return
  if (!state.running) {
    state.connection = { ...state.connection, state: 'offline', reason: '', close_code: 0, since: now }
    return
  }
  state.connection = { ...state.connection, state: 'connecting', reason: '', close_code: 0, since: now, next_attempt_at: null }
  onlineAtMs = Date.now() + 2000
}

/** 群确认码：8 位数字，5 分钟有效；示例里过 12 秒「有人在群里发了」（长连接在线时）。 */
export function newSampleQqCode(): { code: string; expires_at: UnixSeconds; expires_in: number } {
  const now = nowSec()
  const code = String(Math.floor(10_000_000 + Math.random() * 89_999_999))
  pendingCode = { code, expiresAt: now + 300, confirmAtMs: Date.now() + 12_000 }
  return { code, expires_at: now + 300, expires_in: 300 }
}

/**
 * 回答里的指令面板（同 qqchan.panelStatus）：没有目标群（没确认过、被移出了）、机器人没在跑（停用、AppSecret 用不了、长连接终态）
 * 时是 off（不同步），存着的结果、时间照给。
 */
export function samplePanelView(s: QqSampleState): QqPanel {
  const p = s.panel ?? panelNever()
  const noTarget = s.target.state === 'none' || s.target.state === 'removed'
  if (noTarget || !s.running || s.connection.state === 'terminal') {
    return { ...p, state: 'off', error: '', code: null, http_status: null, retry_at: null, retry_on_online: false, current: noTarget ? false : p.current }
  }
  return p
}

/** 重新同步指令面板（前提由 endpoints 查过）：示例里没有接口权限、凭证校验不过的两种照样失败，别的同步成功。 */
export function syncSampleQqPanel(): void {
  const now = nowSec()
  const p = state.panel ?? panelNever()
  state.panel =
    p.state === 'failed' && (p.code === 11253 || p.code === 11243)
      ? { ...p, attempt_at: now, retry_at: null }
      : { ...p, state: 'ok', error: '', code: null, http_status: null, ok_at: now, attempt_at: now, retry_at: null, retry_on_online: false, current: true }
}

/** 重试主动发送：受限、超频的恢复尝试；顺带重查一次授权（示例里查到的和原来一样）。 */
export function retrySampleQqActive(): void {
  const now = nowSec()
  if (state.active.state === 'restricted' || state.active.state === 'backoff') state.active = { ...state.active, state: 'unknown', retry_at: null }
  if (state.target.state !== 'none') {
    state.grant = { ...state.grant, queried_at: now, checked_at: state.grant.state === 'unknown' ? state.grant.checked_at : now }
  }
}
