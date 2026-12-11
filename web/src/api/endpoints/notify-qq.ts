import { ApiError, apiFetch, withReauth } from '@/api/http'
import { sampleForbidden, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import {
  ensureSampleQqChannel,
  resolveSampleQqReview,
  sampleChannels,
  sampleNotifications,
  sampleNotifyTodos,
  setSampleChannelsFor,
} from '@/fixtures/notify'
import {
  QQ_SCENARIOS,
  type QqSampleState,
  type QqScenario,
  newSampleQqCode,
  reconnectSampleQq,
  retrySampleQqActive,
  sampleQqChannelProblems,
  sampleQqProblems,
  sampleQqScenario,
  samplePanelView,
  sampleQqState,
  saveSampleQq,
  scenarioChannels,
  setSampleQqScenario,
  syncSampleQqPanel,
  takeSampleQqConfirmed,
} from '@/fixtures/notify-qq'
import { MAX_REPLIES, MIN_REPLIES } from '@/pages/system/notify-qq-model'
import type { QqBot, QqBotInput, QqTargetCode } from '@/types/notify'
import type { Todo } from '@/types/overview'

/*
 * 通知设置里的 QQ 机器人：每个函数对应 internal/api/routes_notify_qq.go 里的一个接口，全部要 settings.notify。
 *
 * AppSecret 只出现在保存的请求体里，群确认码的明文只在生成的那一次回答里：这里不打日志，调用方不把它们放进查询缓存。
 * 保存机器人、生成群确认码要身份确认：没确认时 403 reauth_required、什么都没改，请求层弹出身份确认、确认后原样重发。
 *
 * 开发服务器上选了示例身份时改用示例数据（src/fixtures/notify-qq.ts），分支写成 `if (import.meta.env.DEV && …)`，
 * 生产构建里连同示例数据被删掉。
 */

type Options = { signal?: AbortSignal }

/** GET /api/notify/qq：机器人的配置和此刻的状态。 */
export async function fetchQqBot(options: Options = {}): Promise<QqBot> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireNotify()
      return sampleBot()
    })
  }
  return apiFetch<QqBot>('/api/notify/qq', { signal: options.signal })
}

/**
 * PUT /api/notify/qq/bot：保存后按新的配置重连。回答是保存后的状态。要身份确认。
 * 400 bad_app_id、bad_secret、bad_max_replies。
 */
export async function saveQqBot(input: QqBotInput): Promise<QqBot> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleSave(input)))
  return apiFetch<QqBot>('/api/notify/qq/bot', { method: 'PUT', body: input })
}

/** POST /api/notify/qq/reconnect：断开重连，清掉记着的终态。回答是重连发起后的状态（长连接异步建立）。 */
export async function reconnectQq(): Promise<QqBot> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireNotify()
      reconnectSampleQq()
      return sampleBot()
    })
  }
  return apiFetch<QqBot>('/api/notify/qq/reconnect', { method: 'POST' })
}

/**
 * POST /api/notify/qq/target-code：群确认码（上一个立即作废）。要身份确认。
 * 409 qq_not_configured、qq_not_running（停用了或 AppSecret 用不了：码不可能被确认）。
 */
export async function createQqTargetCode(): Promise<QqTargetCode> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return withReauth(() =>
      sampleResponse(() => {
        requireNotify()
        sampleRequireStepUp()
        requireConfigured()
        if (!syncedSampleQqState().running) throw new ApiError(409, 'qq_not_running', 'QQ 机器人未运行')
        return newSampleQqCode()
      }),
    )
  }
  return apiFetch<QqTargetCode>('/api/notify/qq/target-code', { method: 'POST' })
}

/** POST /api/notify/qq/active/retry：受限、超频时恢复尝试，顺带重查一次目标群授权。409 qq_not_configured。 */
export async function retryQqActive(): Promise<QqBot> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireNotify()
      requireConfigured()
      retrySampleQqActive()
      return sampleBot()
    })
  }
  return apiFetch<QqBot>('/api/notify/qq/active/retry', { method: 'POST' })
}

/** 示例里两次手动同步至少隔多久（毫秒），再快是 429 rate_limited。 */
const SAMPLE_PANEL_GAP_MS = 10_000
let lastPanelSyncMs = 0

/**
 * POST /api/notify/qq/panel/sync：马上把指令面板同步到腾讯，做完才回答。不要身份确认。回答同 GET /api/notify/qq；腾讯那边失败
 * 不算接口错误，结果看 panel。409 qq_not_configured、qq_not_running、qq_target_unconfirmed；429 rate_limited。
 */
export async function syncQqPanel(): Promise<QqBot> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    // 示例里同步要一会儿（页面上看得到「同步中」）
    await new Promise((resolve) => setTimeout(resolve, 1200))
    return sampleResponse(() => {
      requireNotify()
      requireConfigured()
      const state = syncedSampleQqState()
      if (!state.running || state.connection.state === 'terminal') throw new ApiError(409, 'qq_not_running', 'QQ 机器人未运行')
      if (state.target.state === 'none' || state.target.state === 'removed') throw new ApiError(409, 'qq_target_unconfirmed', 'QQ 目标群未确认')
      if (Date.now() - lastPanelSyncMs < SAMPLE_PANEL_GAP_MS) throw new ApiError(429, 'rate_limited', '请求太频繁，请稍后再试')
      lastPanelSyncMs = Date.now()
      syncSampleQqPanel()
      return sampleBot()
    })
  }
  return apiFetch<QqBot>('/api/notify/qq/panel/sync', { method: 'POST' })
}

/** POST /api/notify/qq/reviews/{notification_id}：结果待核的记录核实后，记已送达或放回去等下一次 @。204；404 not_found。 */
export async function resolveQqReview(notificationId: number, delivered: boolean): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireNotify()
      if (!resolveSampleQqReview(notificationId, delivered)) throw new ApiError(404, 'not_found', '待核的送达记录不存在')
    })
  }
  await apiFetch<void>(`/api/notify/qq/reviews/${encodeURIComponent(String(notificationId))}`, { method: 'POST', body: { delivered } })
}

export type { QqScenario }

/** 示例模式下能切的几种 QQ 机器人状态和现在是哪一种；不是示例模式时为 null。 */
export function sampleQqScenarios(): { list: readonly { key: QqScenario; label: string }[]; current: QqScenario } | null {
  if (!import.meta.env.DEV || usesBackendAuth()) return null
  return { list: QQ_SCENARIOS, current: sampleQqScenario() }
}

/**
 * 示例模式下换一种 QQ 机器人的状态，通知渠道跟着变（QQ 渠道有没有、启用没有，飞书渠道全停还是照原样，见 scenarioChannels）。
 * 只在开发服务器的示例模式里用。
 */
export function switchSampleQq(scenario: QqScenario): void {
  if (!import.meta.env.DEV || usesBackendAuth()) return
  setSampleQqScenario(scenario)
  setSampleChannelsFor(scenarioChannels(scenario))
}

/**
 * 示例里总览的通知、QQ 几类待处理事项（同 routes_overview.go）：没有启用的通知渠道（QQ 已经报了没有 QQ 渠道、QQ 渠道停用时
 * 不列）；QQ 的问题每类一条，有待核的合成一条。
 */
export function sampleNotifyQqTodos(): Todo[] {
  const bot = sampleBot()
  const qq: Todo[] = bot.problems.map((p) => ({ kind: 'qq_problem', problem: p.problem, reason: p.reason, since: p.since }))
  if (bot.review > 0 && bot.channel_id !== null) qq.push({ kind: 'qq_review', count: bot.review, channel_id: bot.channel_id })
  return sampleNotifyTodos(qq)
}

// ───────────────────────── 示例数据 ─────────────────────────

/**
 * 示例里此刻的 QQ 机器人状态。群里刚确认了目标群时，同一步里建 QQ 渠道（同 notify.EnsureQQChannel：还没有才建，已有的
 * 不动）。读状态、读渠道、新建 QQ 渠道都先经过这里，哪个先读到都一样。
 */
export function syncedSampleQqState(): QqSampleState {
  const state = sampleQqState()
  if (takeSampleQqConfirmed()) ensureSampleQqChannel()
  return state
}

function requireNotify() {
  if (!sampleViewer().permissions.has('settings.notify')) sampleForbidden()
}

function requireConfigured() {
  if (!syncedSampleQqState().configured) throw new ApiError(409, 'qq_not_configured', '未配置 QQ 机器人')
}

/** 示例的状态加上 QQ 渠道的编号、存着和待核的条数（同 notify.QQCounts）、现在的问题。 */
function sampleBot(): QqBot {
  const state = syncedSampleQqState()
  const { secretValue: _secret, ...view } = state
  const channel = sampleChannels().find((c) => c.type === 'qq')
  const now = Math.floor(Date.now() / 1000)
  let held = 0
  let review = 0
  if (channel) {
    for (const n of sampleNotifications()) {
      for (const d of n.deliveries) {
        if (d.channel_id !== channel.id || d.status !== 'held') continue
        if (d.needs_review) review++
        else if (d.qq_reply_id === null && d.expires_at > now) held++
      }
    }
  }
  // 通知不会发到群里的两类排在最后（同 qqchan.Runtime.Problems）
  const problems = [...sampleQqProblems(state), ...sampleQqChannelProblems(state, channel)]
  return { ...view, panel: samplePanelView(state), channel_id: channel?.id ?? null, held, review, problems }
}

const APP_ID = /^\d{1,20}$/
const SECRET = /^[!-~]{1,128}$/

const bad = (code: string, message: string): never => {
  throw new ApiError(400, code, message)
}

/** 同 qqchan.SaveConfig 的检查（错误代号和说明一致）。 */
function sampleSave(input: QqBotInput): QqBot {
  requireNotify()
  sampleRequireStepUp()
  const appId = input.app_id.trim()
  if (!APP_ID.test(appId)) bad('bad_app_id', 'AppID 应为数字')
  const secret = (input.app_secret ?? '').trim()
  const current = syncedSampleQqState()
  if (secret !== '' && !SECRET.test(secret)) bad('bad_secret', 'AppSecret 应为 1–128 个可见的 ASCII 字符')
  if (secret === '' && (!current.configured || appId !== current.app_id || !current.secret_set)) bad('bad_secret', '须填写 AppSecret')
  if (input.max_replies !== undefined && (input.max_replies < MIN_REPLIES || input.max_replies > MAX_REPLIES)) {
    bad('bad_max_replies', `每条 @ 的回复条数应为 ${MIN_REPLIES}–${MAX_REPLIES}`)
  }
  saveSampleQq({ app_id: appId, secret, enabled: input.enabled, max_replies: input.max_replies, active_send: input.active_send })
  return sampleBot()
}
