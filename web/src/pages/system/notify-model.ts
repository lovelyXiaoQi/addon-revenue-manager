/*
 * 通知设置页里不涉及 React 的部分：安静时段和每日汇总的说法与检查、渠道表单的检查和要提交的内容、
 * 渠道的状态、测试消息的结果、送达情况的标签和说明、最近通知的筛选（地址栏）。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 *
 * 类别、渠道种类的名字和说明、新建渠道默认订哪几类一律用 GET /api/notify/settings 给的，这里不写清单；通知的种类、结构化内容
 * （items）后端还会加，页面只用后端排好的 title、lines、action（整条末尾的一行，现在只有网易结算单有），没见过的种类照样显示。
 */
import type { UnixSeconds } from '@/types/common'
import type {
  Notification,
  NotificationQuery,
  NotifyCategory,
  NotifyChannel,
  NotifyChannelInput,
  NotifyChannelPatch,
  NotifyChannelType,
  NotifyDelivery,
  NotifySettingsInput,
  NotifyTestResult,
  PendingNotification,
} from '@/types/notify'

import { formatStamp } from '../../lib/format.ts'

/** 与 components/app/status-tag 的 tone 相同（这里不能引用 .tsx）。 */
export type Tone = 'neutral' | 'ok' | 'warn' | 'bad'

// ───────────────────────── 安静时段、每日汇总 ─────────────────────────

/** 0–23 点。 */
export const HOURS: readonly number[] = Array.from({ length: 24 }, (_, i) => i)

/** 钟点的写法：「08:00」。 */
export function hourText(hour: number): string {
  return `${String(hour).padStart(2, '0')}:00`
}

/** 安静时段那一段：「23:00 到次日 08:00」「01:00 到 06:00」。结束比开始早表示跨过午夜。 */
export function quietRangeText(from: number, to: number): string {
  return `${hourText(from)} 到${to < from ? '次日 ' : ' '}${hourText(to)}`
}

export type SettingsField = 'quiet' | 'digest'
export type SettingsProblem = { field: SettingsField; message: string }

const isHour = (h: number) => Number.isInteger(h) && h >= 0 && h <= 23

/** 发出去之前能查出来的问题（与 internal/notify 的 Settings.Validate 一致）。没问题时返回 null。 */
export function settingsProblem(s: NotifySettingsInput): SettingsProblem | null {
  if (!isHour(s.quiet_from_hour) || !isHour(s.quiet_to_hour)) return { field: 'quiet', message: '安静时段的开始、结束应为 0 到 23 点' }
  if (s.quiet_enabled && s.quiet_from_hour === s.quiet_to_hour) return { field: 'quiet', message: '安静时段的开始和结束不能是同一个钟点' }
  if (!isHour(s.digest_hour)) return { field: 'digest', message: '每日汇总的时间应为 0 到 23 点' }
  return null
}

/** 服务端的错误落到哪一项：bad_quiet_hours、bad_digest_hour；其余写在按钮上面。 */
export function settingsErrorField(code: string): SettingsField | null {
  if (code === 'bad_quiet_hours') return 'quiet'
  if (code === 'bad_digest_hour') return 'digest'
  return null
}

/** 五项里有没有改过（没改时「保存」不可点）。 */
export function settingsChanged(a: NotifySettingsInput, b: NotifySettingsInput): boolean {
  return (
    a.quiet_enabled !== b.quiet_enabled ||
    a.quiet_from_hour !== b.quiet_from_hour ||
    a.quiet_to_hour !== b.quiet_to_hour ||
    a.digest_enabled !== b.digest_enabled ||
    a.digest_hour !== b.digest_hour
  )
}

/** 只取要提交的五项（GET 的回答里还带着类别、渠道种类）。 */
export function settingsInputOf(s: NotifySettingsInput): NotifySettingsInput {
  return {
    quiet_enabled: s.quiet_enabled,
    quiet_from_hour: s.quiet_from_hour,
    quiet_to_hour: s.quiet_to_hour,
    digest_enabled: s.digest_enabled,
    digest_hour: s.digest_hour,
  }
}

// ───────────────────────── 渠道 ─────────────────────────

export const MAX_CHANNEL_NAME = 32
const MAX_WEBHOOK_LENGTH = 512
const MAX_SECRET_LENGTH = 128
const HOOK_PATH = '/open-apis/bot/v2/hook/'
const WEBHOOK_HOSTS = new Set(['open.feishu.cn', 'open.larksuite.com'])
const TOKEN_RE = /^[A-Za-z0-9_-]{8,128}$/

function hasControl(s: string): boolean {
  for (const ch of s) {
    const code = ch.codePointAt(0) ?? 0
    if (code < 0x20 || code === 0x7f) return true
  }
  return false
}

/** 渠道重名（name_exists）的说明，同 internal/notify。 */
export const NAME_EXISTS = '渠道名称已存在'

/** 渠道名称：去掉首尾空白后 1–32 个字符、一行、不和别的渠道重名（同 internal/notify 的 cleanName）。 */
export function channelNameProblem(raw: string, channels: readonly Pick<NotifyChannel, 'id' | 'name'>[], selfId: number | null): string | null {
  const name = raw.trim()
  if (name === '') return '请填写渠道名称'
  if ([...name].length > MAX_CHANNEL_NAME || hasControl(name)) return `渠道名称应为 1–${MAX_CHANNEL_NAME} 个字符、一行`
  if (channels.some((c) => c.id !== selfId && c.name === name)) return NAME_EXISTS
  return null
}

/**
 * Webhook 地址（同 internal/notify 的 parseFeishuWebhook，说明也用它的）：最多 512 个字符、https、飞书或 Lark 的主机、
 * 不带端口和用户名密码、不带 ? 和 #、路径是 /open-apis/bot/v2/hook/ 加令牌。required 为假（修改时）空着表示不改。
 * 说明里不回显填的地址（里面有令牌）。
 */
export function webhookProblem(raw: string, required: boolean): string | null {
  const s = raw.trim()
  if (s === '') return required ? 'Webhook 地址为空' : null
  if (s.length > MAX_WEBHOOK_LENGTH) return `Webhook 地址超过 ${MAX_WEBHOOK_LENGTH} 个字符`
  let url: URL
  try {
    url = new URL(s)
  } catch {
    return 'Webhook 地址格式不对'
  }
  if (url.protocol !== 'https:') return 'Webhook 地址须为 https'
  if (url.username !== '' || url.password !== '') return 'Webhook 地址不能含用户名或密码'
  if (!WEBHOOK_HOSTS.has(url.hostname.toLowerCase())) return '主机须为 open.feishu.cn 或 open.larksuite.com'
  if (url.port !== '' || /^https:\/\/[^/]*:\d*(\/|$)/i.test(s)) return 'Webhook 地址不能带端口'
  if (s.includes('?') || s.includes('#')) return 'Webhook 地址不能带 ? 或 #'
  const token = url.pathname.startsWith(HOOK_PATH) ? url.pathname.slice(HOOK_PATH.length) : ''
  if (!TOKEN_RE.test(token)) return '不是群机器人的 Webhook 地址'
  return null
}

/** 签名密钥（同 internal/notify 的 checkFeishuSecret）：可以不填；填了就是 1–128 个可见的 ASCII 字符（不含空格）。 */
export function secretProblem(raw: string): string | null {
  const s = raw.trim()
  if (s === '') return null
  if (s.length > MAX_SECRET_LENGTH || !/^[!-~]+$/.test(s)) return `签名密钥应为 1–${MAX_SECRET_LENGTH} 个可见 ASCII 字符`
  return null
}

export type ChannelField = 'name' | 'webhook' | 'secret' | 'categories'
export type ChannelProblem = { field: ChannelField | null; message: string }

/** 服务端的错误落到哪个框；其余（限速、没有权限、渠道不存在……）写在按钮上面。 */
export function channelErrorField(code: string): ChannelField | null {
  switch (code) {
    case 'bad_name':
    case 'name_exists':
      return 'name'
    case 'bad_webhook_url':
      return 'webhook'
    case 'bad_secret':
      return 'secret'
    case 'bad_categories':
      return 'categories'
    default:
      return null
  }
}

/** 渠道表单。地址和密钥不放进 React 状态：提交时从表单里读，交给这里检查、拼请求体，用完就丢。 */
export type ChannelForm = {
  name: string
  categories: readonly string[]
  webhook: string
  secret: string
  /** 修改时：去掉签名密钥。 */
  removeSecret: boolean
  /** 新建时：建好就启用。 */
  active: boolean
}

/** QQ 渠道（没有地址和密钥，机器人的凭据在 QQ 机器人的设置里）。 */
export const QQ_CHANNEL = 'qq'

/** 发出去之前能查出来的问题。selfId：修改的是哪个渠道（新建时为 null，地址必填）。QQ 渠道没有地址和密钥两项。 */
export function channelFormProblem(
  form: ChannelForm,
  channels: readonly Pick<NotifyChannel, 'id' | 'name'>[],
  selfId: number | null,
  type = 'feishu',
): ChannelProblem | null {
  const name = channelNameProblem(form.name, channels, selfId)
  if (name) return { field: 'name', message: name }
  if (form.categories.length === 0) return { field: 'categories', message: '至少选一类通知' }
  if (type === QQ_CHANNEL) return null
  const webhook = webhookProblem(form.webhook, selfId === null)
  if (webhook) return { field: 'webhook', message: webhook }
  const secret = secretProblem(form.secret)
  if (secret) return { field: 'secret', message: secret }
  return null
}

/** 按设置页的顺序排好类别（后端给的顺序），去掉不认识的。 */
export function orderedCategories(keys: readonly string[], categories: readonly NotifyCategory[]): string[] {
  const chosen = new Set(keys)
  return categories.filter((c) => chosen.has(c.key)).map((c) => c.key)
}

/** 新建渠道的请求体（QQ 渠道不带地址和密钥）。 */
export function channelInput(form: ChannelForm, type: string, categories: readonly NotifyCategory[]): NotifyChannelInput {
  const input: NotifyChannelInput = {
    type,
    name: form.name.trim(),
    is_active: form.active,
    categories: orderedCategories(form.categories, categories),
  }
  if (type === QQ_CHANNEL) return input
  input.webhook_url = form.webhook.trim()
  const secret = form.secret.trim()
  if (secret !== '') input.secret = secret
  return input
}

const sameSet = (a: readonly string[], b: readonly string[]) => a.length === b.length && a.every((x) => b.includes(x))

/** 修改渠道的请求体：只带改了的项；地址、密钥空着是不改（QQ 渠道没有这两项）。什么都没改时返回 null（不发请求）。 */
export function channelPatch(channel: NotifyChannel, form: ChannelForm, categories: readonly NotifyCategory[]): NotifyChannelPatch | null {
  const patch: NotifyChannelPatch = {}
  const name = form.name.trim()
  if (name !== channel.name) patch.name = name
  const cats = orderedCategories(form.categories, categories)
  if (!sameSet(cats, channel.categories)) patch.categories = cats
  if (channel.type === QQ_CHANNEL) return Object.keys(patch).length > 0 ? patch : null
  const webhook = form.webhook.trim()
  if (webhook !== '') patch.webhook_url = webhook
  const secret = form.secret.trim()
  if (secret !== '') patch.secret = secret
  else if (form.removeSecret && channel.secret_set) patch.remove_secret = true
  return Object.keys(patch).length > 0 ? patch : null
}

/** 订了哪几类：「全部 8 类」或者类别名（按设置页的顺序），一类都没有时说一句。 */
export function categoriesText(keys: readonly string[], categories: readonly NotifyCategory[]): string {
  const known = orderedCategories(keys, categories)
  if (known.length === 0) return '一类都没订'
  if (categories.length > 0 && known.length === categories.length) return `全部 ${categories.length} 类`
  return known.map((k) => categories.find((c) => c.key === k)?.label ?? k).join('、')
}

/** 新建渠道时预先勾上的类别：后端给的 default 为真的（打款提醒不在里面），按设置页的顺序。 */
export function defaultChannelCategories(categories: readonly NotifyCategory[]): string[] {
  return categories.filter((c) => c.default).map((c) => c.key)
}

/** 「全选」：default 为真的类别都勾上；不默认的（打款提醒）要人自己勾，已经勾了的留着。 */
export function selectDefaultCategories(current: readonly string[], categories: readonly NotifyCategory[]): string[] {
  const defaults = defaultChannelCategories(categories)
  return [...defaults, ...current.filter((key) => !defaults.includes(key))]
}

/** 类别的名字（后端给的）；不认识的原样给出。 */
export function categoryLabel(key: string, categories: readonly NotifyCategory[]): string {
  return categories.find((c) => c.key === key)?.label ?? key
}

/** 渠道种类的名字（后端给的）；不认识的原样给出。 */
export function channelTypeLabel(type: string, types: readonly NotifyChannelType[]): string {
  return types.find((t) => t.type === type)?.label ?? type
}

export type ChannelHealth = { tone: Tone; label: string }

/**
 * 渠道现在的情况（标签）：配置用不了（最要紧，要重新填地址）、停用、最近一次发送失败（比最近一次成功晚）、正常、还没发过。
 * 原因、时间在渠道的其余几项里（配置的问题、最近成功、最近失败），这里不再说一遍。
 */
export function channelHealth(c: NotifyChannel): ChannelHealth {
  if (c.config_error) return { tone: 'bad', label: '配置用不了' }
  if (!c.is_active) return { tone: 'neutral', label: '已停用' }
  if (c.last_error && (c.last_error_at ?? 0) >= (c.last_sent_at ?? 0)) return { tone: 'bad', label: '最近发送失败' }
  if (c.last_sent_at) return { tone: 'ok', label: '正常' }
  return { tone: 'neutral', label: '还没发过' }
}


// ───────────────────────── 测试消息 ─────────────────────────

/**
 * label：标签上的字（发失败时飞书是「失败」，QQ 按代号给一个短说法；没发时是没发的原因）。
 * passive：QQ 渠道这次没有真发（不算失败，标签用中性色）。
 */
export type TestOutcome = { ok: boolean; code: string; text: string; retryable: boolean; passive?: boolean; label?: string }

/**
 * QQ 渠道这次没有真发的几种（不是发失败）：主动发送关着、目标群未授权、没连上、没有目标群 passive_only；这次运行还没查到
 * 目标群的授权结果 grant_unchecked；主动发送暂停中 active_paused；退避中 active_backoff。
 */
const QQ_NOT_SENT: Readonly<Record<string, string>> = {
  passive_only: '仅被动回复',
  grant_unchecked: '授权未查到',
  active_paused: '主动发送暂停中',
  active_backoff: '主动发送退避中',
}

/**
 * QQ 渠道真发了却没成功时的短说法（同飞书的代号）。成功、可重试沿用飞书的「已送达」「可重试」。
 */
const QQ_TEST_LABEL: Readonly<Record<string, string>> = {
  rejected: '腾讯拒绝',
  network: '网络错误',
  timeout: '超时',
  http_status: 'HTTP 错误',
  rate_limited: '限频',
}

/**
 * 测试消息的结果：成功只有一个状态；失败是代号、服务端给的原因（原样一行）和过一会儿再试可能就好了（retryable）。
 * QQ 渠道（type 为 qq）：没有真发的（passive_only、grant_unchecked、active_paused、active_backoff）不算失败，给一个短的本地说法，
 * 可重试的照样标出；真发了的失败在标签上写短说法（腾讯拒绝、网络错误……），服务端的原因照样一行。
 */
export function testOutcome(r: NotifyTestResult, type = 'feishu'): TestOutcome {
  if (r.ok) return { ok: true, code: '', text: '', retryable: false }
  const notSent = QQ_NOT_SENT[r.code]
  if (notSent) return { ok: false, code: r.code, text: '', retryable: r.retryable, passive: true, label: notSent }
  const label = type === QQ_CHANNEL ? (QQ_TEST_LABEL[r.code] ?? '失败') : '失败'
  return { ok: false, code: r.code, text: r.error, retryable: r.retryable, label }
}

// ───────────────────────── 送达情况 ─────────────────────────

/** 一个渠道上的送达状态的标签。 */
export function deliveryTag(d: Pick<NotifyDelivery, 'status' | 'manual' | 'attempts'> & Partial<Pick<NotifyDelivery, 'needs_review'>>): { tone: Tone; label: string } {
  // QQ 渠道上结果待核的（存着、不再自动带出）：要人核实
  if (d.needs_review) return { tone: 'warn', label: '待核' }
  switch (d.status) {
    case 'pending':
      if (d.manual) return { tone: 'neutral', label: '重发排队中' }
      return d.attempts > 0 ? { tone: 'warn', label: '等着重试' } : { tone: 'neutral', label: '等着发' }
    case 'sending':
      return { tone: 'neutral', label: '正在发' }
    case 'sent':
      return { tone: 'ok', label: '已送达' }
    case 'failed':
      return { tone: 'bad', label: '发送失败' }
    case 'held':
      return { tone: 'neutral', label: '暂存' }
    case 'expired':
      return { tone: 'warn', label: '过期没发出去' }
    default:
      return { tone: 'neutral', label: d.status }
  }
}

/**
 * 送达情况的说明，一项一行：后端写好的现状（原样：安静时段几点发送、不再自动重试、超过 24 小时未发出、暂存……）、
 * 等着发的几点发、送达时间、等重试的试过几次、失败原因。状态本身在标签上，这里不另写一句。
 */
export function deliveryLines(d: NotifyDelivery, now: UnixSeconds): string[] {
  const lines: string[] = []
  if (d.note) lines.push(d.note)
  if (d.status === 'pending' && !d.note && d.next_attempt_at) lines.push(`${formatStamp(d.next_attempt_at, now)} 发`)
  if (d.status === 'sent' && d.sent_at) lines.push(`${formatStamp(d.sent_at, now)} 送达`)
  if (d.status === 'pending' && d.attempts > 0) lines.push(`已试 ${d.attempts} 次`)
  if (d.status !== 'sent' && d.last_error) lines.push(`原因：${d.last_error}`)
  return lines
}

/**
 * 不再往外发的种类（internal/notify/kinds.go 的 retired）：到账未录入、到账已按结算单填入。历史照旧看得到，
 * 重发后端回 409 kind_retired，不给重发的按钮。
 */
export const RETIRED_KINDS: ReadonlySet<string> = new Set(['bank_missing', 'bank_filled'])

/** 能不能手动重发这一个渠道：发送失败或过期的，渠道还在、是启用的（停用的后端会拒绝），这种通知也还在往外发。 */
export function canResend(
  n: Pick<Notification, 'kind'>,
  d: Pick<NotifyDelivery, 'status' | 'channel_id'>,
  channels: readonly Pick<NotifyChannel, 'id' | 'is_active'>[],
): boolean {
  if (RETIRED_KINDS.has(n.kind)) return false
  if (d.status !== 'failed' && d.status !== 'expired') return false
  return channels.some((c) => c.id === d.channel_id && c.is_active)
}

/** 这条通知能重发的渠道。 */
export function resendable(n: Pick<Notification, 'kind' | 'deliveries'>, channels: readonly Pick<NotifyChannel, 'id' | 'is_active'>[]): NotifyDelivery[] {
  return n.deliveries.filter((d) => canResend(n, d, channels))
}

/** 发这条通知时没有渠道可发的说明。 */
export const WAITING_FOR_CHANNEL_TEXT = '等待渠道（24 小时内补发）'

/** 一条通知总的情况（列表左边的标签）。 */
export function notificationState(n: Pick<Notification, 'deliveries' | 'waiting_for_channel'>): { tone: Tone; label: string } {
  if (n.deliveries.length === 0) return n.waiting_for_channel ? { tone: 'warn', label: '等渠道' } : { tone: 'neutral', label: '没有渠道收' }
  if (n.deliveries.some((d) => d.status === 'failed')) return { tone: 'bad', label: '有渠道没发出去' }
  if (n.deliveries.some((d) => d.status === 'expired')) return { tone: 'warn', label: '有渠道过期没发' }
  if (n.deliveries.some((d) => d.needs_review)) return { tone: 'warn', label: '有待核' }
  if (n.deliveries.some((d) => d.status === 'sending')) return { tone: 'neutral', label: '正在发' }
  // 等着发（含安静时段推迟、等重试）、先存着的
  if (n.deliveries.some((d) => d.status === 'pending' || d.status === 'held')) return { tone: 'neutral', label: '等着发' }
  return { tone: 'ok', label: '已送达' }
}

/** 再过多久就要发的（秒）也算「马上发」：新建渠道补发的、刚到点的重试。 */
const SOON_SECONDS = 60

/**
 * 列表里有没有正在发、刚排队重发、马上就要发的：有就隔几秒再取一次，看它后来怎样了。
 * 安静时段推迟到早上的、几十分钟后才重试的不算，不为它们一直刷新。
 */
export function needsPolling(items: readonly Pick<Notification, 'deliveries'>[], now: UnixSeconds): boolean {
  return items.some((n) =>
    n.deliveries.some(
      (d) =>
        d.status === 'sending' ||
        (d.status === 'pending' && (d.manual || d.next_attempt_at === null || d.next_attempt_at <= now + SOON_SECONDS)),
    ),
  )
}

// ───────────────────────── 最近的通知：筛选（地址栏）─────────────────────────

export type HistoryFilter = {
  /** 类别的键；空字符串是不限。 */
  category: string
  /** 渠道 id；null 是不限。 */
  channel: number | null
  /** 只看没发出去的（发送失败、过期）。 */
  failed: boolean
  /** 只看 QQ 渠道上结果待核的。 */
  review: boolean
}

export const EMPTY_FILTER: HistoryFilter = { category: '', channel: null, failed: false, review: false }

/** 从地址栏读筛选：category、channel、failed=1、review=1。不合规的值当作没写。 */
export function readHistoryFilter(params: URLSearchParams): HistoryFilter {
  const category = (params.get('category') ?? '').trim()
  const rawChannel = params.get('channel') ?? ''
  const channel = /^[1-9]\d{0,15}$/.test(rawChannel) ? Number(rawChannel) : null
  return { category: /^[a-z_]{1,32}$/.test(category) ? category : '', channel, failed: params.get('failed') === '1', review: params.get('review') === '1' }
}

/** 改筛选后的地址栏参数（不认识的参数原样留着）。 */
export function writeHistoryFilter(params: URLSearchParams, change: Partial<HistoryFilter>): URLSearchParams {
  const next = new URLSearchParams(params)
  const merged = { ...readHistoryFilter(params), ...change }
  const set = (key: string, value: string | null) => (value ? next.set(key, value) : next.delete(key))
  set('category', merged.category || null)
  set('channel', merged.channel === null ? null : String(merged.channel))
  set('failed', merged.failed ? '1' : null)
  set('review', merged.review ? '1' : null)
  return next
}

/** 筛选 → 接口的查询参数（不带翻页）。 */
export function historyQueryOf(f: HistoryFilter): Omit<NotificationQuery, 'before_id' | 'limit'> {
  const q: Omit<NotificationQuery, 'before_id' | 'limit'> = {}
  if (f.category) q.category = f.category
  if (f.channel !== null) q.channel_id = f.channel
  if (f.failed) q.failed = true
  if (f.review) q.review = true
  return q
}

export function isFiltering(f: HistoryFilter): boolean {
  return f.category !== '' || f.channel !== null || f.failed || f.review
}

// ───────────────────────── 排着的通知 ─────────────────────────

const WAITING_LABEL: Record<string, string> = {
  confirm: '确认中',
  reason: '待取原因',
  gather: '合并中',
  cooldown: '间隔中',
}

/** 排着的通知在等什么（标签）；后端以后加的、不认识的原样给出。 */
export function waitingLabel(waiting: string): string {
  return WAITING_LABEL[waiting] ?? waiting
}

/** 预计几点建成通知；安静时段里送到渠道推迟时另给送达的时刻（紧凑的时间写法）。 */
export function pendingTimes(p: Pick<PendingNotification, 'send_at' | 'deliver_at'>, now: UnixSeconds): { send: string; deliver: string | null } {
  return { send: formatStamp(p.send_at, now), deliver: p.deliver_at > p.send_at ? formatStamp(p.deliver_at, now) : null }
}

/**
 * 排着的通知多久再取一次：没有排着的不取；有的话到最早那件预计建成的时候（多等 5 秒，对照每分钟一次）再取，
 * 最短 5 秒、最长 30 秒（等的时间可能变）。
 */
export function pendingPollMs(list: readonly Pick<PendingNotification, 'send_at'>[] | undefined, nowMs: number): number | false {
  if (!list || list.length === 0) return false
  const earliest = Math.min(...list.map((p) => p.send_at)) * 1000
  return Math.min(30_000, Math.max(5_000, earliest - nowMs + 5_000))
}

/**
 * 通知在平台里点过去的页面：发往网易停下来等人的几种、作品操作结果不明、未了结的新建按总览待处理的去处（提交详情、组件页的发布
 * 标签并定位到那次操作、上传页顶上未了结的新建的面板并定位到那个账号）；别的用后端给的地址（link，可能为空）。
 */
export function notificationPath(n: Pick<Notification, 'kind' | 'items'>): string | null {
  const it = n.items[0]
  if (!it) return null
  switch (n.kind) {
    case 'send_unknown':
    case 'send_failed':
    case 'send_commit_waiting':
      return it.submission_id ? `/uploads/${it.submission_id}` : null
    case 'uncertain_create_open':
      return it.account_id ? `/uploads?uncertain_account=${it.account_id}` : '/uploads'
    case 'work_op_unknown':
      return it.component_id ? `/components/${it.component_id}?tab=release${it.operation_id ? `#work-op-${it.operation_id}` : ''}` : null
  }
  return null
}

// ───────────────────────── 排着的通知的排序 ─────────────────────────

export type PendingSortKey = 'title' | 'category' | 'count' | 'waiting' | 'send' | 'deliver'

/** 默认预计先发的在前（接口的先后，预计发出升序）。 */
export const PENDING_COLUMNS = { title: 'asc', category: 'asc', count: 'desc', waiting: 'asc', send: 'desc', deliver: 'desc' } as const

/** 排着的通知一行的值：类别按显示名；送达只在安静时段推迟时有（别的显示「—」，是空值）。 */
export function pendingSortValue(p: PendingNotification, key: PendingSortKey, categories: readonly NotifyCategory[]): string | number | null {
  switch (key) {
    case 'title':
      return p.title
    case 'category':
      return categoryLabel(p.category, categories)
    case 'count':
      return p.count
    case 'waiting':
      return waitingLabel(p.waiting)
    case 'send':
      return p.send_at
    case 'deliver':
      return p.deliver_at > p.send_at ? p.deliver_at : null
  }
}
