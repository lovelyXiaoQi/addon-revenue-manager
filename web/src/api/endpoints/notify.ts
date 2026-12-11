import { syncedSampleQqState } from '@/api/endpoints/notify-qq'
import { ApiError, apiFetch, withReauth } from '@/api/http'
import { sampleForbidden, sampleNotFound, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import {
  NOTIFY_CATEGORIES,
  addSampleChannel,
  patchSampleChannel,
  removeSampleChannel,
  resendQueuedAt,
  sampleChannelRecord,
  sampleChannels,
  sampleNotificationById,
  sampleNotifications,
  sampleNotifySettings,
  samplePendingNotifications,
  sampleTestOutcomeFor,
  saveSampleNotifySettings,
} from '@/fixtures/notify'
import { NAME_EXISTS, RETIRED_KINDS, channelNameProblem, secretProblem, settingsProblem, webhookProblem } from '@/pages/system/notify-model'
import type {
  Notification,
  NotificationPage,
  NotificationQuery,
  PendingNotification,
  NotifyChannel,
  NotifyChannelInput,
  NotifyChannelPatch,
  NotifySettings,
  NotifySettingsInput,
  NotifyTestResult,
} from '@/types/notify'

/*
 * 通知：每个函数对应 internal/api/routes_notify.go 里的一个接口，全部要 settings.notify（特权节点，要双因素身份认证）。
 *
 * 渠道的 Webhook 地址和签名密钥只出现在提交的请求体里：这里不打日志，调用方不把它们放进查询缓存的键，
 * 服务端的回答和错误说明里也没有它们（接口只给脱敏的地址）。
 *
 * 新建、删除渠道，以及改到地址、签名密钥（含去掉）、启用状态、类别的修改要身份确认（只改名称不要）：没确认时服务端回答
 * 403 reauth_required、什么都没改，请求层弹出身份确认、确认后原样重发（apiFetch 都经过 withReauth）。
 *
 * 开发服务器上选了示例身份时（见 api/sample.ts）改用示例数据（src/fixtures/notify.ts），那些分支都写成
 * `if (import.meta.env.DEV && …)`：生产构建里条件是常量 false，整段连同示例数据被删掉。
 */

type Options = { signal?: AbortSignal }

const channelPath = (id: number) => `/api/notify/channels/${encodeURIComponent(String(id))}`

/** GET /api/notify/settings：安静时段、每日汇总，加上设置页要列的全部类别和渠道种类（名字、说明都用这里给的）。 */
export async function fetchNotifySettings(options: Options = {}): Promise<NotifySettings> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireNotify()
      return sampleNotifySettings()
    })
  }
  return apiFetch<NotifySettings>('/api/notify/settings', { signal: options.signal })
}

/** PUT /api/notify/settings：五项一起提交，马上生效。400 bad_quiet_hours、bad_digest_hour。 */
export async function saveNotifySettings(input: NotifySettingsInput): Promise<NotifySettings> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireNotify()
      const problem = settingsProblem(input)
      if (problem) throw new ApiError(400, problem.field === 'quiet' ? 'bad_quiet_hours' : 'bad_digest_hour', problem.message)
      return saveSampleNotifySettings(input)
    })
  }
  return apiFetch<NotifySettings>('/api/notify/settings', { method: 'PUT', body: input })
}

/** GET /api/notify/channels：全部渠道（含停用的），按 id。 */
export async function fetchNotifyChannels(options: Options = {}): Promise<NotifyChannel[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireNotify()
      syncedSampleQqState() // 群里刚确认了目标群：先把自动建的 QQ 渠道建上
      return sampleChannels()
    })
  }
  return apiFetch<NotifyChannel[]>('/api/notify/channels', { signal: options.signal })
}

/**
 * POST /api/notify/channels：新建渠道。不传 categories 是默认的那几类（类别的 default 为真的，不含打款提醒）。
 * 启用的会补发最近 24 小时里没有任何渠道收到的通知（QQ 渠道补上的先存着）。QQ 渠道不带地址和密钥。
 * 400 bad_type、bad_name、name_exists、bad_categories、bad_webhook_url、bad_secret；
 * 409 qq_not_configured、qq_target_unconfirmed、qq_channel_exists。
 */
export async function createNotifyChannel(input: NotifyChannelInput): Promise<NotifyChannel> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleCreate(input)))
  return apiFetch<NotifyChannel>('/api/notify/channels', { method: 'POST', body: input })
}

/**
 * PATCH /api/notify/channels/{id}：只改带了的项；地址、密钥不带是沿用原值，remove_secret 去掉签名密钥。
 * 停用改启用、多订了类别时也会补发。404 not_found；400 同新建，另有 invalid_input。
 */
export async function updateNotifyChannel(id: number, patch: NotifyChannelPatch): Promise<NotifyChannel> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleUpdate(id, patch)))
  return apiFetch<NotifyChannel>(channelPath(id), { method: 'PATCH', body: patch })
}

/** DELETE /api/notify/channels/{id}：204。连同它的送达记录一起删（通知本身还在）。 */
export async function deleteNotifyChannel(id: number): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return withReauth(() =>
      sampleResponse(() => {
        requireNotify()
        sampleRequireStepUp()
        if (!removeSampleChannel(id)) sampleNotFound('通知渠道')
      }),
    )
  }
  await apiFetch<void>(channelPath(id), { method: 'DELETE' })
}

/**
 * POST /api/notify/channels/{id}/test：往这个渠道发一条测试消息，等发完才回答（最多十几秒），总是 200：
 * ok 为 false 时 error 是写给人看的原因（只写事实），code 是代号，retryable 说过一会儿再试可能就好了。停用的渠道也能测；
 * 不落库、不受安静时段影响。
 */
export async function testNotifyChannel(id: number): Promise<NotifyTestResult> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await new Promise((resolve) => setTimeout(resolve, 1500))
    return sampleResponse(() => sampleTest(id))
  }
  return apiFetch<NotifyTestResult>(`${channelPath(id)}/test`, { method: 'POST' })
}

/**
 * GET /api/notify/notifications：最近的通知，新的在前（limit 1–100，before_id 翻页）。total 是符合筛选条件的总条数。
 * 400 invalid_input、bad_category、bad_kind。
 */
export async function fetchNotifications(query: NotificationQuery, options: Options = {}): Promise<NotificationPage> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleList(query))
  return apiFetch<NotificationPage>('/api/notify/notifications', {
    query: {
      limit: query.limit,
      before_id: query.before_id,
      category: query.category,
      kind: query.kind,
      channel_id: query.channel_id,
      failed: query.failed ? true : undefined,
      review: query.review ? true : undefined,
    },
    signal: options.signal,
  })
}

/**
 * GET /api/notify/pending：已经发现、还没建成通知的事（在「最近的通知」里还看不到），按种类合在一起，预计先发的在前。只读。
 */
export async function fetchPendingNotifications(options: Options = {}): Promise<PendingNotification[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireNotify()
      return samplePendingNotifications()
    })
  }
  return apiFetch<PendingNotification[]>('/api/notify/pending', { signal: options.signal })
}

/**
 * POST /api/notify/notifications/{id}/resend：把这条通知在发送失败、过期的渠道上重新排队（不等安静时段）。
 * 带 channelId 只重发那一个渠道。只排队、不等发完，回答的是排队后的样子；结果过一会儿再取列表才看得到。
 * 404 not_found；409 channel_disabled、nothing_to_resend、kind_retired（到账未录入、到账已按结算单填入这两种已不再往外发）。
 */
export async function resendNotification(id: number, channelId?: number): Promise<Notification> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleResend(id, channelId))
  return apiFetch<Notification>(`/api/notify/notifications/${encodeURIComponent(String(id))}/resend`, {
    method: 'POST',
    body: channelId ? { channel_id: channelId } : {},
  })
}

// ───────────────────────── 示例数据 ─────────────────────────
/* 示例里也照服务端的规则拒绝，错误代号和说明与 internal/notify 一致。 */

function requireNotify() {
  if (!sampleViewer().permissions.has('settings.notify')) sampleForbidden()
}

const bad = (code: string, message: string): never => {
  throw new ApiError(400, code, message)
}

function sampleCategories(list: readonly string[] | undefined): string[] {
  if (list === undefined) return NOTIFY_CATEGORIES.filter((c) => c.default).map((c) => c.key)
  for (const key of list) if (!NOTIFY_CATEGORIES.some((c) => c.key === key)) bad('bad_categories', `未知通知类别：${key}`)
  if (list.length === 0) bad('bad_categories', '至少选一类通知')
  return NOTIFY_CATEGORIES.map((c) => c.key).filter((k) => list.includes(k))
}

function sampleCreate(input: NotifyChannelInput): NotifyChannel {
  requireNotify()
  sampleRequireStepUp()
  if (input.type === 'qq') return sampleCreateQq(input)
  if (input.type !== 'feishu') bad('bad_type', '渠道种类只能是 feishu 或 qq')
  const problem = channelNameProblem(input.name, sampleChannels(), null)
  if (problem) bad(problem === NAME_EXISTS ? 'name_exists' : 'bad_name', problem)
  const categories = sampleCategories(input.categories)
  const hook = webhookProblem(input.webhook_url ?? '', true)
  if (hook) bad('bad_webhook_url', hook)
  const secret = secretProblem(input.secret ?? '')
  if (secret) bad('bad_secret', secret)
  return addSampleChannel({
    name: input.name.trim(),
    is_active: input.is_active ?? true,
    categories,
    hook: (input.webhook_url ?? '').trim(),
    secret: (input.secret ?? '').trim(),
  })
}

/** QQ 渠道（同 api.checkQQChannelReady 和 notify.createQQChannel）：机器人配置过、目标群已确认、一个部署只有一个。 */
function sampleCreateQq(input: NotifyChannelInput): NotifyChannel {
  if (input.webhook_url || input.secret) bad('bad_type', 'QQ 渠道没有 Webhook 地址和签名密钥')
  // 先后同 api.checkQQChannelReady：已有 QQ 渠道（刚在群里确认时自动建的也算）、未配置、目标群未确认
  const bot = syncedSampleQqState()
  if (sampleChannels().some((c) => c.type === 'qq')) throw new ApiError(409, 'qq_channel_exists', '已有 QQ 渠道')
  if (!bot.configured) throw new ApiError(409, 'qq_not_configured', '未配置 QQ 机器人')
  if (bot.target.state !== 'confirmed') throw new ApiError(409, 'qq_target_unconfirmed', 'QQ 目标群未确认')
  const problem = channelNameProblem(input.name, sampleChannels(), null)
  if (problem) bad(problem === NAME_EXISTS ? 'name_exists' : 'bad_name', problem)
  const categories = sampleCategories(input.categories)
  return addSampleChannel({ type: 'qq', name: input.name.trim(), is_active: input.is_active ?? true, categories, hook: '', secret: '' })
}

function sampleUpdate(id: number, patch: NotifyChannelPatch): NotifyChannel {
  requireNotify()
  const current = sampleChannelRecord(id) ?? sampleNotFound('通知渠道')
  if (riskyPatch(current, patch)) sampleRequireStepUp()
  const change: Parameters<typeof patchSampleChannel>[1] = {}
  if (patch.name !== undefined) {
    const problem = channelNameProblem(patch.name, sampleChannels(), id)
    if (problem) bad(problem === NAME_EXISTS ? 'name_exists' : 'bad_name', problem)
    change.name = patch.name.trim()
  }
  if (patch.is_active !== undefined) change.is_active = patch.is_active
  if (patch.categories !== undefined) change.categories = sampleCategories(patch.categories)
  if ((patch.webhook_url?.trim() || patch.secret?.trim() || patch.remove_secret) && current.type === 'qq') {
    bad('bad_type', 'QQ 渠道没有 Webhook 地址和签名密钥')
  }
  if (patch.webhook_url) {
    const hook = webhookProblem(patch.webhook_url, true)
    if (hook) bad('bad_webhook_url', hook)
    change.hook = patch.webhook_url.trim()
    // 重新填了地址：解不开的旧配置作废
    change.config_error = ''
  }
  if (patch.secret) {
    const secret = secretProblem(patch.secret)
    if (secret) bad('bad_secret', secret)
    change.secretValue = patch.secret.trim()
    change.secret_set = true
  } else if (patch.remove_secret) {
    change.secretValue = ''
    change.secret_set = false
  }
  return patchSampleChannel(current.id, change) ?? sampleNotFound('通知渠道')
}

/** 改到了「发给谁、发不发」（同 api.channelPatchIsRisky）：带了地址或密钥、去掉设了的密钥、启停或类别变了。只改名称不算。 */
function riskyPatch(current: NotifyChannel, patch: NotifyChannelPatch): boolean {
  if (patch.webhook_url?.trim() || patch.secret?.trim()) return true
  if (patch.remove_secret && (current.secret_set || current.config_error !== '')) return true
  if (patch.is_active !== undefined && patch.is_active !== current.is_active) return true
  if (patch.categories !== undefined) {
    const next = new Set(patch.categories)
    const now = new Set(current.categories)
    return next.size !== now.size || [...next].some((k) => !now.has(k))
  }
  return false
}

function sampleTest(id: number): NotifyTestResult {
  requireNotify()
  const channel = sampleChannelRecord(id) ?? sampleNotFound('通知渠道')
  const at = Math.floor(Date.now() / 1000)
  if (channel.type === 'qq') return sampleQqTest()
  if (channel.config_error) {
    return { ok: false, code: 'bad_config', error: channel.config_error, retryable: false }
  }
  const failure = sampleTestOutcomeFor(channel.name)
  if (failure) {
    patchSampleChannel(id, { last_error: failure.error, last_error_at: at })
    return { ok: false, code: failure.code as NotifyTestResult['code'], error: failure.error, retryable: failure.retryable }
  }
  patchSampleChannel(id, { last_sent_at: at })
  return { ok: true, code: '', error: '', retryable: false }
}

const notSent = (code: NotifyTestResult['code'], error: string, retryable: boolean): NotifyTestResult => ({ ok: false, code, error, retryable })

/**
 * QQ 渠道的测试（同 qqchan.Runtime.SendTest）：主动发送关着、没连上、没有目标群、目标群未授权 passive_only；还没查到授权结果
 * grant_unchecked；暂停中 active_paused；退避中 active_backoff；都不是时真发一条（示例里总是成功）。
 */
function sampleQqTest(): NotifyTestResult {
  const bot = syncedSampleQqState()
  if (bot.connection.state !== 'online' || !bot.active_send || bot.target.state !== 'confirmed' || bot.grant.state === 'denied') {
    return notSent('passive_only', 'QQ 渠道只在群里有人 @机器人 时回复', false)
  }
  if (bot.grant.state !== 'allowed') return notSent('grant_unchecked', '还没查到目标群的主动发言授权', true)
  if (bot.active.state === 'restricted') return notSent('active_paused', '主动发送暂停中', false)
  if (bot.active.state === 'backoff' && bot.active.retry_at !== null && bot.active.retry_at > Math.floor(Date.now() / 1000)) {
    return notSent('active_backoff', '主动发送退避中', true)
  }
  return { ok: true, code: '', error: '', retryable: false }
}

function sampleList(query: NotificationQuery): NotificationPage {
  requireNotify()
  if (query.category && !NOTIFY_CATEGORIES.some((c) => c.key === query.category)) bad('bad_category', '未知通知类别')
  const limit = Math.min(Math.max(query.limit ?? 20, 1), 100)
  const matched = sampleNotifications().filter((n) => {
    if (query.category && n.category !== query.category) return false
    if (query.kind && n.kind !== query.kind) return false
    const mine = query.channel_id ? n.deliveries.filter((d) => d.channel_id === query.channel_id) : n.deliveries
    if (query.channel_id && mine.length === 0) return false
    if (query.failed && !mine.some((d) => d.status === 'failed' || d.status === 'expired')) return false
    if (query.review && !mine.some((d) => d.needs_review && d.status === 'held')) return false
    return true
  })
  const page = matched.filter((n) => query.before_id === undefined || n.id < query.before_id).slice(0, limit)
  const last = page.at(-1)
  const more = last !== undefined && matched.some((n) => n.id < last.id)
  return { items: page, next_before_id: more ? last.id : null, total: matched.length }
}

function sampleResend(id: number, channelId: number | undefined): Notification {
  requireNotify()
  const n = sampleNotificationById(id) ?? sampleNotFound('通知')
  if (RETIRED_KINDS.has(n.kind)) throw new ApiError(409, 'kind_retired', '这种通知已不再发送')
  const targets = n.deliveries.filter((d) => (channelId ? d.channel_id === channelId : true) && (d.status === 'failed' || d.status === 'expired'))
  if (channelId && !n.deliveries.some((d) => d.channel_id === channelId)) sampleNotFound('通知')
  const active = targets.filter((d) => sampleChannelRecord(d.channel_id)?.is_active)
  if (channelId && targets.length > 0 && active.length === 0) throw new ApiError(409, 'channel_disabled', '渠道已停用')
  if (active.length === 0) throw new ApiError(409, 'nothing_to_resend', '没有发送失败或过期的渠道')
  const now = Math.floor(Date.now() / 1000)
  for (const d of active) {
    if (d.channel_type === 'qq') {
      // QQ 渠道：放回去存着，等群里有人 @机器人 时带出（store.go 的 Resend）
      Object.assign(d, { status: 'held', attempts: 0, next_attempt_at: null, manual: true, qq_reply_id: null, needs_review: false, expires_at: now + 7 * 86_400, note: '手动重发，等待群内 @机器人 时带出' })
      continue
    }
    Object.assign(d, { status: 'pending', attempts: 0, manual: true, next_attempt_at: now, expires_at: now + 86_400, note: '手动重发' })
    resendQueuedAt.set(`${n.id}:${d.channel_id}`, Date.now())
  }
  return n
}
