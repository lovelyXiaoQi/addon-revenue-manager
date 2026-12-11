/*
 * 通知设置里 QQ 机器人那一块不涉及 React 的部分：各种状态的叫法和颜色、配置表单的检查和要提交的内容、新建 QQ 渠道的入口
 * 能不能用、刷新的间隔、群确认码等到确认了没有、重试主动发送那个按钮、待核的送达记录、指令面板的同步状态。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type {
  Notification,
  NotifyChannel,
  NotifyDelivery,
  QqActiveState,
  QqBot,
  QqBotInput,
  QqConnectionState,
  QqGrant,
  QqGrantState,
  QqPanel,
  QqTargetState,
} from '@/types/notify'

/** 与 components/app/status-tag 的 tone 相同（这里不能引用 .tsx）。 */
export type Tone = 'neutral' | 'ok' | 'warn' | 'bad'
export type Tag = { tone: Tone; label: string }

// ───────────────────────── 状态的叫法 ─────────────────────────

const CONNECTION: Record<QqConnectionState, Tag> = {
  offline: { tone: 'warn', label: '离线' },
  connecting: { tone: 'neutral', label: '连接中' },
  resuming: { tone: 'neutral', label: '恢复中' },
  online: { tone: 'ok', label: '在线' },
  waiting_quota: { tone: 'warn', label: '等待配额' },
  terminal: { tone: 'bad', label: '终态' },
}

/** 长连接的状态标签；没在用（没配置、停用）时离线不算问题。后端以后加的原样给出。 */
export function connectionTag(state: string, running: boolean): Tag {
  if (state === 'offline' && !running) return { tone: 'neutral', label: '离线' }
  return CONNECTION[state as QqConnectionState] ?? { tone: 'neutral', label: state }
}

const TARGET: Record<QqTargetState, Tag> = {
  none: { tone: 'warn', label: '未确认' },
  confirmed: { tone: 'ok', label: '已确认' },
  unavailable: { tone: 'bad', label: '不可用' },
  removed: { tone: 'bad', label: '已移出' },
}

export function targetTag(state: string): Tag {
  return TARGET[state as QqTargetState] ?? { tone: 'neutral', label: state }
}

const ACTIVE: Record<QqActiveState, Tag> = {
  off: { tone: 'neutral', label: '关' },
  unknown: { tone: 'neutral', label: '未试' },
  ok: { tone: 'ok', label: '正常' },
  // restricted：没有权限，或腾讯回了不认识的错误码，都是停下等人处理
  restricted: { tone: 'bad', label: '暂停' },
  // backoff：超频、结果不明、限频、内容被拒、接口故障，retry_at 之后自己再试
  backoff: { tone: 'warn', label: '退避' },
}

export function activeTag(state: string): Tag {
  return ACTIVE[state as QqActiveState] ?? { tone: 'neutral', label: state }
}

const GRANT: Record<QqGrantState, Tag> = {
  allowed: { tone: 'ok', label: '已授权' },
  denied: { tone: 'bad', label: '未授权' },
  unknown: { tone: 'neutral', label: '不明' },
}

/** 目标群授权主动发言：未授权只在主动发送开着时才是问题（关着时只是事实）。 */
export function grantTag(grant: Pick<QqGrant, 'state'>, activeSend: boolean): Tag {
  const tag = GRANT[grant.state] ?? { tone: 'neutral', label: grant.state }
  return grant.state === 'denied' && !activeSend ? { tone: 'warn', label: tag.label } : tag
}

const PROBLEM: Record<string, string> = {
  terminal: '长连接终态',
  target: '目标群不可用',
  offline: '长连接断开',
  proactive_denied: '目标群未授权主动发言',
  active_stopped: '主动发送暂停',
  channel_missing: '没有 QQ 渠道，通知不会发到群里',
  channel_disabled: 'QQ 渠道已停用，通知不会发到群里',
}

/** 问题类别的叫法（设置页、总览共用）；后端以后加的原样给出。 */
export function problemLabel(problem: string): string {
  return PROBLEM[problem] ?? problem
}

/** 群确认时要在群里发的那一句（@机器人 之后的部分）。 */
export function confirmSentence(code: string): string {
  return `确认群 ${code}`
}

// ───────────────────────── 配置表单 ─────────────────────────

export type QqForm = {
  appId: string
  /** 只在提交时从输入框读，不放进 React 状态；这里是读到的值。 */
  secret: string
  enabled: boolean
  maxReplies: string
  activeSend: boolean
}

export type QqField = 'app_id' | 'secret' | 'max_replies'
export type QqFormProblem = { field: QqField | null; message: string }

/** 每条 @ 的回复上限的允许范围（同 qqchan.SaveConfig；库里已有的 1、2 后端按 3 返回）。 */
export const MIN_REPLIES = 3
export const MAX_REPLIES = 50

/** 第一次保存时的默认值（同后端：停用、5、主动发送开）。 */
export const QQ_DEFAULTS = { enabled: false, maxReplies: 5, activeSend: true } as const

/** 表单的初始值：保存过的照现在的配置，没保存过的照默认值。AppSecret 从不回填。 */
export function qqFormInitial(bot: Pick<QqBot, 'configured' | 'app_id' | 'enabled' | 'max_replies' | 'active_send'>): QqForm {
  if (!bot.configured) {
    return { appId: '', secret: '', enabled: QQ_DEFAULTS.enabled, maxReplies: String(QQ_DEFAULTS.maxReplies), activeSend: QQ_DEFAULTS.activeSend }
  }
  return { appId: bot.app_id, secret: '', enabled: bot.enabled, maxReplies: String(bot.max_replies), activeSend: bot.active_send }
}

/** AppSecret 这次必须填：第一次保存、换了 AppID、原来的已经用不了（secret_set 为假）。 */
export function secretRequired(bot: Pick<QqBot, 'configured' | 'app_id' | 'secret_set'>, appId: string): boolean {
  return !bot.configured || appId.trim() !== bot.app_id || !bot.secret_set
}

const APP_ID = /^\d{1,20}$/
/** 可见的 ASCII 字符（不含空格）。 */
const SECRET = /^[!-~]{1,128}$/

/** 发出去之前能查出来的问题（同 internal/qqchan 的 SaveConfig，说明用它的）。没问题时返回 null。 */
export function qqFormProblem(form: QqForm, bot: Pick<QqBot, 'configured' | 'app_id' | 'secret_set'>): QqFormProblem | null {
  if (!APP_ID.test(form.appId.trim())) return { field: 'app_id', message: 'AppID 应为数字' }
  const secret = form.secret.trim()
  if (secret === '' && secretRequired(bot, form.appId)) return { field: 'secret', message: '须填写 AppSecret' }
  if (secret !== '' && !SECRET.test(secret)) return { field: 'secret', message: 'AppSecret 应为 1–128 个可见的 ASCII 字符' }
  const max = Number(form.maxReplies.trim())
  if (!/^\d+$/.test(form.maxReplies.trim()) || max < MIN_REPLIES || max > MAX_REPLIES) {
    return { field: 'max_replies', message: `每条 @ 的回复条数应为 ${MIN_REPLIES}–${MAX_REPLIES}` }
  }
  return null
}

/** 要提交的内容：四项都带上（AppSecret 空着是沿用，不带）。 */
export function qqBotInput(form: QqForm): QqBotInput {
  const input: QqBotInput = {
    app_id: form.appId.trim(),
    enabled: form.enabled,
    max_replies: Number(form.maxReplies.trim()),
    active_send: form.activeSend,
  }
  const secret = form.secret.trim()
  if (secret !== '') input.app_secret = secret
  return input
}

/** 服务端的错误落到哪个框；其余（限速、没有权限……）写在按钮上面。 */
export function qqErrorField(code: string): QqField | null {
  if (code === 'bad_app_id') return 'app_id'
  if (code === 'bad_secret') return 'secret'
  if (code === 'bad_max_replies') return 'max_replies'
  return null
}

// ───────────────────────── QQ 渠道的入口 ─────────────────────────

/**
 * 新建 QQ 渠道的入口：还没有 QQ 渠道、机器人配置过、目标群已确认时才能用；否则给出不能用的原因（短词，先后同服务端的
 * 三个 409：已有 QQ 渠道、未配置、目标群未确认）。状态还没取到时也不能用（原因为空）。
 */
export function qqChannelEntry(
  bot: Pick<QqBot, 'configured' | 'channel_id' | 'target'> | undefined,
  channels: readonly Pick<NotifyChannel, 'type'>[],
): { available: boolean; reason: string | null } {
  if (!bot) return { available: false, reason: null }
  if (bot.channel_id !== null || channels.some((c) => c.type === 'qq')) return { available: false, reason: '已有 QQ 渠道' }
  if (!bot.configured) return { available: false, reason: '未配置机器人' }
  if (bot.target.state !== 'confirmed') return { available: false, reason: '目标群未确认' }
  return { available: true, reason: null }
}

/**
 * 「新建 QQ 渠道」摆在哪（只有一个）：现在的问题里有「没有 QQ 渠道」时跟在那一条后面，配置那一组的「QQ 渠道」只写「无」；
 * 否则在配置那一组。入口不能用时没有按钮（null）。
 */
export function channelEntryPlace(bot: Pick<QqBot, 'problems'>, entry: { available: boolean }): 'problem' | 'config' | null {
  if (!entry.available) return null
  return bot.problems.some((p) => p.problem === 'channel_missing') ? 'problem' : 'config'
}

// ───────────────────────── 刷新、群确认码 ─────────────────────────

/** 页面开着时多久刷新一次状态：等群确认时 3 秒；正在连、正在恢复时 5 秒；别的 15 秒。页面不可见时不刷新（由查询库管）。 */
export function qqPollMs(bot: Pick<QqBot, 'connection'> | undefined, waitingTarget: boolean): number {
  if (waitingTarget) return 3_000
  if (bot && (bot.connection.state === 'connecting' || bot.connection.state === 'resuming')) return 5_000
  return 15_000
}

/**
 * 生成群确认码之后目标群确认了没有：此刻是已确认，而且确认的时间和生成码之前不一样（换目标群时原来就是已确认）。
 */
export function targetConfirmedSince(before: { confirmed_at: number | null }, now: Pick<QqBot, 'target'>): boolean {
  return now.target.state === 'confirmed' && now.target.confirmed_at !== null && now.target.confirmed_at !== before.confirmed_at
}

/**
 * 群里确认了目标群之后的提示。生成码时还没有 QQ 渠道、此刻有了：服务端在确认的那一刻自动建的（启用、默认类别），带上这一句；
 * 原来就有的不提（服务端不动它）。
 */
export function targetConfirmedText(channelBefore: number | null, now: Pick<QqBot, 'channel_id'>): string {
  return channelBefore === null && now.channel_id !== null ? '目标群已确认，已建 QQ 渠道' : '目标群已确认'
}

/**
 * 「重试主动发送」那个按钮：主动发送受限、超频在等时叫「重试主动发送」；目标群授权不是已授权时它也会重查一次授权，
 * 叫「重新查询授权」。没配置、都不是时没有这个按钮。
 */
export function activeRetry(bot: Pick<QqBot, 'configured' | 'active' | 'grant' | 'target'>): string | null {
  if (!bot.configured) return null
  if (bot.active.state === 'restricted' || bot.active.state === 'backoff') return '重试主动发送'
  if (bot.target.state !== 'none' && bot.grant.state !== 'allowed') return '重新查询授权'
  return null
}

/**
 * 生成群确认码不能用的原因：机器人没在用这份配置时（停用了，或 AppSecret 用不了）码不可能被确认，服务端回 409 qq_not_running。
 * 能用时为 null。
 */
export function targetCodeBlock(bot: Pick<QqBot, 'running' | 'enabled' | 'secret_set'>): string | null {
  if (bot.running) return null
  if (!bot.enabled) return '机器人已停用'
  if (!bot.secret_set) return 'AppSecret 不可用'
  return '机器人未运行'
}

/** 群确认码那个动作的叫法：没有目标群（含被移出、要重新确认）时是确认，已有时是换。 */
export function targetActionLabel(state: string): string {
  return state === 'none' || state === 'removed' ? '确认目标群' : '换目标群'
}

/** 还能用多久（回复锚点）：「41 分钟」「1 小时 5 分」，不到一分钟「<1 分钟」。 */
export function remainingText(seconds: number): string {
  if (seconds < 60) return '<1 分钟'
  const minutes = Math.floor(seconds / 60)
  if (minutes < 60) return `${minutes} 分钟`
  const rest = minutes % 60
  return rest === 0 ? `${Math.floor(minutes / 60)} 小时` : `${Math.floor(minutes / 60)} 小时 ${rest} 分`
}

/** 只计数、不回复的消息，有的才列：「别的群 3 · 单聊 1 · 重复 2」；都没有时为空字符串。 */
export function countsText(c: QqBot['counts']): string {
  const parts: [string, number][] = [
    ['别的群', c.other_group],
    ['单聊', c.c2c],
    ['机器人', c.from_bot],
    ['重复', c.duplicate],
    // 处理不过来（工作队列满了）丢下的
    ['丢弃', c.busy],
  ]
  return parts
    .filter(([, n]) => n > 0)
    .map(([label, n]) => `${label} ${n}`)
    .join(' · ')
}

// ───────────────────────── 待核 ─────────────────────────

export type ReviewLine = { notification: Notification; delivery: NotifyDelivery }

/** 待核的送达记录：这些通知在 QQ 渠道上结果待核的那一条（一条通知在一个渠道上只有一条记录）。 */
export function reviewLines(list: readonly Notification[], channelId: number): ReviewLine[] {
  return list.flatMap((notification) =>
    notification.deliveries.filter((d) => d.channel_id === channelId && d.needs_review).map((delivery) => ({ notification, delivery })),
  )
}

// ───────────────────────── 指令面板 ─────────────────────────

/** 腾讯错误码 → 短词（代号放括号里）。 */
const PANEL_CODES: Record<number, string> = {
  11253: '没有指令面板接口的权限',
  40030020: '腾讯判定内容有风险',
  40030013: '面板数量已达上限',
  40030009: '腾讯正在处理',
  11243: '凭证校验不过',
}

/** 同步失败的原因（短词，代号放括号里）。 */
export function panelFailure(p: Pick<QqPanel, 'error' | 'code' | 'http_status'>): string {
  switch (p.error) {
    case 'rejected': {
      if (p.code === null) return '腾讯拒绝'
      const known = PANEL_CODES[p.code]
      return known ? `${known}（${p.code}）` : `腾讯拒绝（${p.code}）`
    }
    case 'http':
      if (p.http_status === 401) return '凭证校验不过（HTTP 401）'
      return p.http_status === null ? '腾讯返回 HTTP 错误' : `腾讯返回 HTTP ${p.http_status}`
    case 'timeout':
      return '超时'
    case 'network':
      return '连不上腾讯'
    case 'bad_reply':
      return '腾讯的回复不完整'
    default:
      return p.error || '同步失败'
  }
}

/** off 的原因（锁上写的）：机器人没在跑（没配置、停用、AppSecret 用不了、长连接终态）在先，再是没有目标群。 */
export function panelOffReason(bot: Pick<QqBot, 'running' | 'connection' | 'target'>): string {
  if (!bot.running || bot.connection.state === 'terminal') return '机器人未运行'
  if (bot.target.state === 'none' || bot.target.state === 'removed') return '先确认目标群'
  return '机器人未运行'
}

/**
 * 「指令面板」那一行：
 * - off：未启用，带锁和原因（panelOffReason）；
 * - pending：同步中；腾讯那边不是这一版（current 为假）、也不是这里点了「重新同步」在等的，写待同步；
 * - ok：已同步，带同步成功的时刻；
 * - failed：同步失败，带原因和什么时候自动再试（retry：按时间的时刻，或者 online 机器人上线时，null 不会自动重试）。
 * syncing：这里点了「重新同步」、还没回来（这时除了 off 都写同步中）。
 */
export type PanelLine =
  | { state: 'off'; tag: Tag; lock: string }
  | { state: 'pending'; tag: Tag }
  | { state: 'ok'; tag: Tag; at: number | null }
  | { state: 'failed'; tag: Tag; reason: string; retry: number | 'online' | null }

export function panelLine(bot: Pick<QqBot, 'running' | 'connection' | 'target'> & { panel: QqPanel }, syncing: boolean): PanelLine {
  const p = bot.panel
  if (p.state === 'off') return { state: 'off', tag: { tone: 'neutral', label: '未启用' }, lock: panelOffReason(bot) }
  if (syncing || (p.state === 'pending' && p.current)) return { state: 'pending', tag: { tone: 'neutral', label: '同步中' } }
  if (p.state === 'pending') return { state: 'pending', tag: { tone: 'warn', label: '待同步' } }
  if (p.state === 'ok') return { state: 'ok', tag: { tone: 'ok', label: '已同步' }, at: p.ok_at }
  if (p.state === 'failed') return { state: 'failed', tag: { tone: 'bad', label: '同步失败' }, reason: panelFailure(p), retry: panelRetry(p) }
  // 后端以后加的状态原样给出
  return { state: 'pending', tag: { tone: 'neutral', label: p.state } }
}

/** 失败之后什么时候自动再试：retry_at 有值（按时间）在先，再是机器人上线时（retry_on_online，后端没给当 false），都没有是 null。 */
export function panelRetry(p: Pick<QqPanel, 'retry_at' | 'retry_on_online'>): number | 'online' | null {
  if (p.retry_at !== null) return p.retry_at
  return p.retry_on_online === true ? 'online' : null
}

/** 失败那一行重试的字：按时间的前面是紧凑时间（at），写「自动重试」；上线时、不会重试各一句。 */
export function panelRetryText(retry: number | 'online' | null): { at: number | null; text: string } {
  if (retry === null) return { at: null, text: '不会自动重试' }
  if (retry === 'online') return { at: null, text: '机器人上线时自动重试' }
  return { at: retry, text: '自动重试' }
}

/** 「重新同步」能不能点：没有 settings.notify 的不给按钮（null）；off 时不能点。 */
export function panelSyncAvailable(panel: Pick<QqPanel, 'state'>, canManage: boolean): boolean | null {
  if (!canManage) return null
  return panel.state !== 'off'
}

/** 重新同步回来之后的提示：成了、失败了（写原因）；别的（还在同步、off）不提示。 */
export function panelSyncToast(panel: QqPanel): { ok: boolean; text: string } | null {
  if (panel.state === 'ok') return { ok: true, text: '指令面板已同步' }
  if (panel.state === 'failed') return { ok: false, text: `指令面板同步失败：${panelFailure(panel)}` }
  return null
}

const PANEL_SYNC_ERRORS: Record<string, string> = {
  qq_not_configured: 'QQ 机器人未配置',
  qq_not_running: 'QQ 机器人未运行',
  qq_target_unconfirmed: '目标群未确认',
  rate_limited: '操作太频繁',
}

/** 重新同步的接口错误（409、429）按代号写；别的用服务端的原话（没有时 fallback）。 */
export function panelSyncError(code: string | null, message: string): string {
  return (code !== null && PANEL_SYNC_ERRORS[code]) || message
}
