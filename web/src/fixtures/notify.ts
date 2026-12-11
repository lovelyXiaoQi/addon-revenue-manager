import { sampleBrandName } from './brand.ts'
import type { UnixSeconds } from '@/types/common'
import type {
  Notification,
  NotifyCategory,
  NotifyChannel,
  NotifyChannelType,
  NotifyDelivery,
  NotifySettings,
  NotifySettingsInput,
  PendingNotification,
} from '@/types/notify'
import type { Todo } from '@/types/overview'

/*
 * 通知设置页的示例数据（开发服务器上选了示例身份时用）：四个渠道（正常、最近发送失败、停用、配置解不开），
 * 十几条通知，覆盖各种送达情况（已送达、安静时段推迟、等重试、发送失败、过期、正在发、暂存、
 * 发通知时没有渠道可发）；另有一个 QQ 渠道（5 号，有没有跟着 fixtures/notify-qq.ts 的示例状态走），上面有存着等 @ 的、
 * 在 QQ 回复里带出的、结果待核的（internal/notify/qq.go 的说明）。类别、渠道种类、标题和每一行照抄 internal/notify 的 kinds.go、render.go，送达情况的说明和
 * 失败原因照抄 dispatch.go、feishu.go、pending.go（这里是示例「后端」，页面上的文字只从接口来）。
 * 示例数据模式下的写操作会真的改这里的内存（刷新页面复原）；规则的模拟在 src/api/endpoints/notify.ts。
 */

/** 示例的「现在」按真实时间：通知的时间都相对它算，看起来总是最近的。 */
const nowSec = (): UnixSeconds => Math.floor(Date.now() / 1000)

const BJ_PARTS = new Intl.DateTimeFormat('en-US', {
  timeZone: 'Asia/Shanghai',
  month: '2-digit',
  day: '2-digit',
  hour: '2-digit',
  minute: '2-digit',
  hourCycle: 'h23',
})

function bjParts(t: UnixSeconds): Record<'month' | 'day' | 'hour' | 'minute', string> {
  const parts = BJ_PARTS.formatToParts(new Date(t * 1000))
  const get = (type: Intl.DateTimeFormatPartTypes) => parts.find((p) => p.type === type)?.value ?? '00'
  return { month: get('month'), day: get('day'), hour: get('hour'), minute: get('minute') }
}

/** 北京时间的「12-07 15:04」（render.go 的 clock）。 */
function stamp(t: UnixSeconds): string {
  const p = bjParts(t)
  return `${p.month}-${p.day} ${p.hour}:${p.minute}`
}

/** 北京时间的「15:04」（pending.go、dispatch.go 的 hhmm）。 */
function hhmm(t: UnixSeconds): string {
  const p = bjParts(t)
  return `${p.hour}:${p.minute}`
}

/** 北京时间的「12-07」（每日汇总里的「从哪天起」）。 */
function monthDay(t: UnixSeconds): string {
  const p = bjParts(t)
  return `${p.month}-${p.day}`
}

export const NOTIFY_CATEGORIES: readonly NotifyCategory[] = [
  { key: 'account', label: '网易账号', description: '登录失效、自动重新登录失败、检查出错、恢复', default: true },
  { key: 'sync', label: '流水拉取', description: '连续拉取失败、恢复', default: true },
  { key: 'period', label: '结算期', description: '网易开发者平台出了新的月份结算单（开票、录入新结算期）', default: true },
  { key: 'payout', label: '打款提醒', description: '到打款周期的成员、截止日', default: false },
  { key: 'shares', label: '分成比例', description: '有流水、无生效分成比例的组件', default: true },
  { key: 'review', label: '作品审核', description: '审核通过、审核未通过（含已上架作品的更新被驳回）、系统下架', default: true },
  { key: 'listing', label: '作品上架情况', description: '新作品、其他状态变化、从作品列表消失、重新出现', default: true },
  { key: 'submission', label: '上传审批', description: '新的待审批提交、批准、退回、已传到网易、发往网易失败、发往网易结果不明、文件传完超过 1 小时未确认、网易账号名下有未了结的新建', default: true },
  { key: 'announcement', label: '平台公告', description: '站内消息的系统通知、开发者平台首页新闻', default: true },
  { key: 'mailbox', label: '站内消息', description: '重要通知、问题反馈、收益通知、未识别类别', default: true },
  { key: 'system', label: '系统问题', description: '作品列表刷新失败、站内消息读取失败或数量异常、流水空回复、后台程序错误、挂到主包后主包名下的副包少了，或主包、原有副包的状态变了、作品操作结果不明', default: true },
  { key: 'digest', label: '每日汇总', description: '已提醒、未处理的事', default: true },
]

export const NOTIFY_CHANNEL_TYPES: readonly NotifyChannelType[] = [
  { type: 'feishu', label: '飞书群机器人' },
  { type: 'qq', label: 'QQ 机器人' },
]

const ALL = NOTIFY_CATEGORIES.map((c) => c.key)

let settings: NotifySettingsInput = { quiet_enabled: true, quiet_from_hour: 23, quiet_to_hour: 8, digest_enabled: true, digest_hour: 10 }

export function sampleNotifySettings(): NotifySettings {
  return { ...settings, links_enabled: true, categories: [...NOTIFY_CATEGORIES], channel_types: [...NOTIFY_CHANNEL_TYPES] }
}

export function saveSampleNotifySettings(next: NotifySettingsInput): NotifySettings {
  settings = { ...next }
  return sampleNotifySettings()
}

/** 示例渠道里「保存的」地址和密钥（只在示例内存里；页面只看得到脱敏的样子）。 */
type ChannelRecord = NotifyChannel & { secretValue: string; hook: string }

/** 飞书说签名校验没通过时的原因（feishu.go）。 */
const SIGN_MISMATCH = '签名校验未通过（飞书 19021）'

/** 示例里怎么回答测试消息：按渠道的名字挑一种失败（名字里带「运营」签名不对、带「关键词」关键词不对、带「白名单」IP 不在白名单）。 */
export function sampleTestOutcomeFor(name: string): { code: string; error: string; retryable: boolean } | null {
  if (name.includes('运营')) return { code: 'sign_mismatch', error: SIGN_MISMATCH, retryable: false }
  if (name.includes('关键词')) return { code: 'keyword_mismatch', error: `关键词校验未通过（飞书 19024），关键词必须设成「${sampleBrandName()}」`, retryable: false }
  if (name.includes('白名单')) return { code: 'ip_not_allowed', error: '出口 IP 不在白名单（飞书 19022）', retryable: false }
  if (name.includes('限流')) return { code: 'rate_limited', error: '飞书限流（HTTP 429）', retryable: true }
  return null
}

/** 脱敏的地址：令牌只留头尾几个字符（同 internal/notify 的 maskFeishuWebhook）。 */
export function maskHook(hook: string): string {
  const cut = hook.lastIndexOf('/') + 1
  const token = hook.slice(cut)
  return token.length <= 8 ? `${hook.slice(0, cut)}…` : `${hook.slice(0, cut)}${token.slice(0, 4)}…${token.slice(-4)}`
}

function channelRecord(id: number, name: string, over: Partial<ChannelRecord>, ago: { created: number; sent: number | null }): ChannelRecord {
  const now = nowSec()
  const hook = `https://open.feishu.cn/open-apis/bot/v2/hook/sample${id}a0b1c2d3e4f5`
  return {
    id,
    type: 'feishu',
    name,
    is_active: true,
    categories: [...ALL],
    webhook: maskHook(hook),
    secret_set: true,
    config_error: '',
    last_sent_at: ago.sent === null ? null : now - ago.sent,
    last_error: '',
    last_error_at: null,
    created_at: now - ago.created,
    updated_at: now - ago.created,
    secretValue: 'sample-secret',
    hook,
    ...over,
  }
}

const channels: ChannelRecord[] = []
let nextChannelId = 6

/** QQ 渠道的编号（示例里固定 5）。 */
export const SAMPLE_QQ_CHANNEL_ID = 5
const QQ_NAME = 'QQ 群'

/** QQ 渠道：没有地址和密钥（机器人的凭据在 QQ 机器人的设置里）。 */
function qqChannelRecord(): ChannelRecord {
  const now = nowSec()
  return {
    ...channelRecord(SAMPLE_QQ_CHANNEL_ID, QQ_NAME, {}, { created: 6 * 86_400, sent: 40 * 60 }),
    type: 'qq',
    categories: ALL.filter((k) => k !== 'payout'),
    webhook: '',
    secret_set: false,
    secretValue: '',
    hook: '',
    updated_at: now - 6 * 86_400,
  }
}

function ensureChannels(): ChannelRecord[] {
  if (channels.length > 0) return channels
  const now = nowSec()
  channels.push(
    channelRecord(1, '团队群', {}, { created: 30 * 86_400, sent: 25 * 60 }),
    channelRecord(
      2,
      '运营群',
      { categories: ['review', 'listing', 'shares', 'digest'], last_error: SIGN_MISMATCH, last_error_at: now - 40 * 60 },
      { created: 12 * 86_400, sent: 2 * 86_400 },
    ),
    channelRecord(3, '旧的财务群', { is_active: false, categories: ['period', 'payout'], secret_set: false }, { created: 60 * 86_400, sent: 20 * 86_400 }),
    channelRecord(
      4,
      '外包美术群',
      // 服务器密钥换过，存的地址和签名密钥解不开（store.go 的 errBadConfig）
      { categories: ['listing'], webhook: '', config_error: '渠道凭据无法用当前服务器密钥解密' },
      { created: 5 * 86_400, sent: null },
    ),
  )
  if (qqPresent) channels.push(qqChannelRecord())
  return channels
}

const publicView = ({ secretValue: _secret, hook: _hook, ...view }: ChannelRecord): NotifyChannel => view

export function sampleChannels(): NotifyChannel[] {
  return ensureChannels().map(publicView)
}

export function sampleChannelRecord(id: number): ChannelRecord | undefined {
  return ensureChannels().find((c) => c.id === id)
}

export function addSampleChannel(fields: { type?: string; name: string; is_active: boolean; categories: string[]; hook: string; secret: string }): NotifyChannel {
  const now = nowSec()
  const record: ChannelRecord = {
    id: nextChannelId++,
    type: fields.type ?? 'feishu',
    name: fields.name,
    is_active: fields.is_active,
    categories: fields.categories,
    webhook: fields.hook === '' ? '' : maskHook(fields.hook),
    secret_set: fields.secret !== '',
    config_error: '',
    last_sent_at: null,
    last_error: '',
    last_error_at: null,
    created_at: now,
    updated_at: now,
    secretValue: fields.secret,
    hook: fields.hook,
  }
  ensureChannels().push(record)
  return publicView(record)
}

export function patchSampleChannel(id: number, change: Partial<ChannelRecord>): NotifyChannel | null {
  const list = ensureChannels()
  const index = list.findIndex((c) => c.id === id)
  const current = list[index]
  if (!current) return null
  const next = { ...current, ...change, updated_at: nowSec() }
  if (change.hook !== undefined) next.webhook = maskHook(change.hook)
  list[index] = next
  return publicView(next)
}

export function removeSampleChannel(id: number): boolean {
  const list = ensureChannels()
  const index = list.findIndex((c) => c.id === id)
  if (index < 0) return false
  list.splice(index, 1)
  for (const n of ensureNotifications()) n.deliveries = n.deliveries.filter((d) => d.channel_id !== id)
  return true
}

// ───────────────────────── 通知 ─────────────────────────

/** 手动重发排队的时刻（毫秒）：过几秒示例「发送」完成。 */
export const resendQueuedAt = new Map<string, number>()

/** 平台对外的地址（示例里开着「消息带链接」）：示例用相对路径，不写外部域名（走查时点下去也只在平台里）。 */
const ORIGIN = ''

type Seed = Omit<Notification, 'id' | 'created_at' | 'audience' | 'items' | 'action' | 'deliveries' | 'waiting_for_channel'> & {
  ago: number
  items?: Notification['items']
}

const CHANNEL_NAMES: Record<number, string> = { 1: '团队群', 2: '运营群', 3: '旧的财务群', 4: '外包美术群', [SAMPLE_QQ_CHANNEL_ID]: QQ_NAME }

function delivery(channelId: number, status: NotifyDelivery['status'], over: Partial<NotifyDelivery>, createdAt: UnixSeconds): NotifyDelivery {
  return {
    channel_id: channelId,
    channel_name: CHANNEL_NAMES[channelId] ?? '',
    channel_type: channelId === SAMPLE_QQ_CHANNEL_ID ? 'qq' : 'feishu',
    status,
    attempts: status === 'sent' || status === 'failed' || status === 'expired' ? 1 : 0,
    next_attempt_at: null,
    last_attempt_at: status === 'pending' ? null : createdAt + 70,
    sent_at: status === 'sent' ? createdAt + 70 : null,
    expires_at: createdAt + 86_400,
    last_error: '',
    note: '',
    manual: false,
    needs_review: false,
    provider_code: null,
    qq_reply_id: null,
    ...over,
  }
}

/** QQ 渠道上存着的（internal/notify/qq.go：有效期从通知产生起 7 天）。 */
const QQ_HELD_TTL = 7 * 86_400
const NOTE_QQ_HELD = '等待群内 @机器人 时带出'

/** 不再往外发的种类（到账未录入、到账已按结算单填入）排着没发的送达记录收掉时写的说明（retired.go 的 noteRetired）。 */
const NOTE_RETIRED = '这种通知已不再发送'

/** 网易结算单那条消息末尾的一行（render.go 的 statementAction）；别的种类为空。 */
const STATEMENT_ACTION = '开票；录入新结算期'

function qqHeld(createdAt: UnixSeconds, over: Partial<NotifyDelivery> = {}): NotifyDelivery {
  return delivery(SAMPLE_QQ_CHANNEL_ID, 'held', { attempts: 0, last_attempt_at: null, expires_at: createdAt + QQ_HELD_TTL, note: NOTE_QQ_HELD, ...over }, createdAt)
}

/** 不再往外发的种类排着、存着没发的送达记录，升级时记成过期、写明原因（retired.go 的 retireLeftovers）。 */
function retired(channelId: number, createdAt: UnixSeconds): NotifyDelivery {
  const over: Partial<NotifyDelivery> = { attempts: 0, last_attempt_at: null, note: NOTE_RETIRED }
  if (channelId === SAMPLE_QQ_CHANNEL_ID) over.expires_at = createdAt + QQ_HELD_TTL
  return delivery(channelId, 'expired', over, createdAt)
}

/** 在 QQ 回复 #N 中带出的。 */
function qqSent(createdAt: UnixSeconds, replyId: number, after: number): NotifyDelivery {
  return delivery(
    SAMPLE_QQ_CHANNEL_ID,
    'sent',
    { attempts: 1, last_attempt_at: createdAt + after, sent_at: createdAt + after, expires_at: createdAt + QQ_HELD_TTL, qq_reply_id: replyId, note: `在 QQ 回复 #${replyId} 中带出` },
    createdAt,
  )
}

/** 回复发出去了却没拿到回执：结果待核（reply.go 的 reasonOf）。 */
function qqReview(createdAt: UnixSeconds, replyId: number, code: number | null, after: number): NotifyDelivery {
  return qqHeld(createdAt, {
    attempts: 1,
    last_attempt_at: createdAt + after,
    needs_review: true,
    qq_reply_id: replyId,
    provider_code: code,
    last_error: code === null ? 'QQ 消息的结果待核（HTTP 504）' : `QQ 消息的结果待核（${code}）`,
    note: 'QQ 回复结果待核',
  })
}

let qqPresent = true

/**
 * QQ 渠道有没有（跟着 QQ 的示例状态走：没配置时没有）：去掉时连同送达记录（确认目标群时自动建的也去掉）；加回来时
 * 送达记录照原样（已经有 QQ 渠道的不再加）。
 */
export function setSampleQqChannel(present: boolean): void {
  qqPresent = present
  if (channels.length === 0) return
  if (present) {
    if (!channels.some((c) => c.type === 'qq')) channels.push(qqChannelRecord())
    if (notifications.length > 0 && channels.some((c) => c.id === SAMPLE_QQ_CHANNEL_ID)) attachQqDeliveries()
  } else {
    for (const c of channels.filter((ch) => ch.type === 'qq')) removeSampleChannel(c.id)
  }
}

/**
 * 群里确认目标群的那一刻（同 notify.EnsureQQChannel）：还没有 QQ 渠道时建一个——启用、默认类别、名字「QQ 群」（重名时依次
 * 加「 2」「 3」……）；已经有的（不管启用没有）不动。返回建没建。
 */
export function ensureSampleQqChannel(): boolean {
  const list = ensureChannels()
  if (list.some((c) => c.type === 'qq')) return false
  const taken = new Set(list.map((c) => c.name))
  let name = QQ_NAME
  for (let i = 2; taken.has(name); i++) name = `${QQ_NAME} ${i}`
  const categories = NOTIFY_CATEGORIES.filter((c) => c.default).map((c) => c.key)
  addSampleChannel({ type: 'qq', name, is_active: true, categories, hook: '', secret: '' })
  return true
}

/**
 * QQ 的示例状态切换时通知渠道跟着变（见 fixtures/notify-qq.ts 的 scenarioChannels）：QQ 渠道有没有、启用还是停用；飞书渠道
 * 全部停用（记下停了哪些），或者把停掉的那些重新启用。
 */
export function setSampleChannelsFor(want: { qq: 'none' | 'active' | 'disabled'; feishuActive: boolean }): void {
  setSampleQqChannel(want.qq !== 'none')
  setSampleQqChannelActive(want.qq === 'active')
  setSampleFeishuActive(want.feishuActive)
}

/** QQ 渠道启用还是停用（变了才改，修改时间跟着变）。 */
function setSampleQqChannelActive(active: boolean): void {
  for (const c of ensureChannels()) if (c.type === 'qq' && c.is_active !== active) patchSampleChannel(c.id, { is_active: active })
}

/** 「没有启用的渠道」停掉的飞书渠道（换回别的示例状态时再启用）。 */
const silenced = new Set<number>()

/** 飞书渠道全部停用（记下停了哪些），或者把停掉的那些重新启用。 */
function setSampleFeishuActive(active: boolean): void {
  const list = ensureChannels()
  if (!active) {
    for (const c of list) {
      if (c.type === 'qq' || !c.is_active) continue
      silenced.add(c.id)
      patchSampleChannel(c.id, { is_active: false })
    }
    return
  }
  for (const id of silenced) if (list.some((c) => c.id === id)) patchSampleChannel(id, { is_active: true })
  silenced.clear()
}

/** 一个启用的渠道都没有时，最近 24 小时里产生的群通知条数（同 notify.NoActiveChannel）；有启用的渠道时为 0。 */
export function sampleUnroutedCount(): number {
  if (ensureChannels().some((c) => c.is_active)) return 0
  const since = nowSec() - 86_400
  return ensureNotifications().filter((n) => n.created_at > since && n.audience === 'group').length
}

/**
 * 总览里通知、QQ 这几类待处理事项（同 routes_overview.go）：没有启用的通知渠道排在 QQ 的前面；QQ 已经报了没有 QQ 渠道、
 * QQ 渠道已停用时不列（同一件事只报那一条）。qq 是 QQ 的几条（问题、待核）。
 */
export function sampleNotifyTodos(qq: readonly Todo[]): Todo[] {
  const specific = qq.some((t) => t.kind === 'qq_problem' && (t.problem === 'channel_missing' || t.problem === 'channel_disabled'))
  const count = specific ? 0 : sampleUnroutedCount()
  return count > 0 ? [{ kind: 'notify_no_channel', count }, ...qq] : [...qq]
}

/**
 * 各条通知在 QQ 渠道上的情况：三条存着、两条结果待核、两条在回复里带出；不再往外发的两种存着的记成了过期。
 * 网易结算单只有刚才那条在 QQ 上存着。
 */
function attachQqDeliveries() {
  const recent = nowSec() - 3600
  const qq: Record<string, (t: UnixSeconds) => NotifyDelivery | null> = {
    account_relogin_failed: (t) => qqHeld(t),
    program_fault: (t) => qqHeld(t),
    listing_new: (t) => qqSent(t, 12, 25 * 60),
    sync_failed: (t) => qqReview(t, 11, null, 18 * 60),
    mailbox_flood: (t) => qqReview(t, 10, 40054005, 9 * 60),
    bank_missing: (t) => retired(SAMPLE_QQ_CHANNEL_ID, t),
    bank_filled: (t) => retired(SAMPLE_QQ_CHANNEL_ID, t),
    statement_new: (t) => (t > recent ? qqHeld(t) : null),
    review_rejected: (t) => qqSent(t, 4, 3 * 3600),
  }
  for (const n of notifications) {
    const make = qq[n.kind]
    if (!make || n.deliveries.some((d) => d.channel_id === SAMPLE_QQ_CHANNEL_ID)) continue
    const d = make(n.created_at)
    if (d) n.deliveries = [...n.deliveries, d]
  }
}

/**
 * 处理一条结果待核的记录（internal/notify/qq.go 的 ResolveQQReview）：已送达记成 sent；没送达放回去存着、有效期重新算 7 天、
 * 下一次 @ 时带出。没有这条待核记录时返回 false。
 */
export function resolveSampleQqReview(notificationId: number, delivered: boolean): boolean {
  const n = ensureNotifications().find((x) => x.id === notificationId)
  const d = n?.deliveries.find((x) => x.channel_id === SAMPLE_QQ_CHANNEL_ID && x.needs_review && x.status === 'held')
  if (!d) return false
  const now = nowSec()
  if (delivered) Object.assign(d, { status: 'sent', sent_at: now, needs_review: false, note: '核实后记为已送达' })
  else Object.assign(d, { needs_review: false, qq_reply_id: null, expires_at: now + QQ_HELD_TTL, manual: true, note: '核实后重新带出' })
  return true
}

/** 2026-11 结算期（示例里的 3 号）：2026-10-23 至 2026-11-21。 */
const NOV = { id: 3, label: '2026-11', start: '2026-10-23', end: '2026-11-21' }

/** 结算期结束、到账没录的那一行（render.go）：账号有两个平台时名字后面带平台。 */
const BANK_LINE = `${NOV.label}（${NOV.start} 至 ${NOV.end}）：账号 1 PC、账号 3 有流水、未录入到账`

/** 示例的 18 位作品 ID。 */
const ITEM = { star: '4620915573026481193', arm: '4620716638290145572', signpost: '4620388104726653310', gear: '4620358102664791375', steam: '4620358102665120016' }

/** 挂到主包之后主包或原有副包变了的那一句（同 cmd/arris 的 relatedChangedItem）。 */
const RELATED_REASON = `把 4620358102665120017 挂到主包之后：齿轮工坊（${ITEM.gear}）的 item_version：1.4 → 1.5；蒸汽机关扩展（${ITEM.steam}）的 apply_review_time： → 2026-12-07T04:58:30.000000+00:00（作品操作 12）。到网易开发者平台看主包和副包是不是被重新送审了`

const notifications: Notification[] = []

function seedsAt(now: UnixSeconds): Seed[] {
  const ago = (seconds: number) => now - seconds
  return [
    {
      // 网易结算单：每个账号 × 平台读到就发，两条之间隔 2 分钟（kinds.go 的 statementCooldown）；末尾一行是 action
      ago: 50,
      kind: 'statement_new',
      category: 'period',
      title: '网易结算单',
      lines: ['网易已出 2026-11 的结算单（账号 2 · 手机版）'],
      link: `${ORIGIN}/periods`,
      items: [{ account_id: 2, account_label: '账号 2', platform: 'pe', period_label: '2026-11' }],
    },
    {
      ago: 60,
      kind: 'account_expired',
      category: 'account',
      title: '网易账号登录已失效',
      lines: [`账号 3：网易登录已失效（${stamp(ago(4 * 60))}）`],
      link: `${ORIGIN}/system/accounts`,
      items: [{ account_id: 3, account_label: '账号 3', reason: '网易登录已失效', since: ago(4 * 60) }],
    },
    {
      ago: 3 * 60,
      kind: 'account_relogin_failed',
      category: 'account',
      title: '网易账号自动重新登录失败',
      lines: [`账号 2：自动重新登录失败：网易要求安全验证（${stamp(ago(4 * 60))}）`],
      link: `${ORIGIN}/system/accounts`,
      items: [{ account_id: 2, account_label: '账号 2', reason: '自动重新登录失败：网易要求安全验证', has_password: true, since: ago(4 * 60) }],
    },
    {
      ago: 8 * 60,
      kind: 'program_fault',
      category: 'system',
      title: '通知后台处理程序错误',
      lines: [`读网易：看站内消息：连续 4 次（从 ${stamp(ago(38 * 60))} 起）`],
      link: '',
      items: [{ reason: '读网易：看站内消息', failures: 4, since: ago(38 * 60) }],
    },
    {
      ago: 40 * 60,
      kind: 'listing_new',
      category: 'listing',
      title: '发现新作品（共 2 件）',
      lines: [
        `账号 1：新组件「星空观测台」，手机版（作品 ID ${ITEM.star}），状态：审核中`,
        `账号 2：「机械臂工具箱」新上架了电脑版（作品 ID ${ITEM.arm}），状态：已上架`,
      ],
      link: `${ORIGIN}/components`,
      items: [
        { account_id: 1, account_label: '账号 1', component_id: 11, component_name: '星空观测台', item_id: ITEM.star, platform: 'pe', status: 'reviewing', new_component: true },
        { account_id: 2, account_label: '账号 2', component_id: 13, component_name: '机械臂工具箱', item_id: ITEM.arm, platform: 'pc', status: 'online' },
      ],
    },
    // 发往网易、作品操作停下来等人的五种（同 internal/notify 的 render.go：sendLine、未了结的新建、作品操作结果不明）
    {
      ago: 6 * 60,
      kind: 'send_commit_waiting',
      category: 'submission',
      title: '文件已传完，待确认',
      lines: [`「农场小动物」（账号 2）：文件已传完，待确认，回执 ${stamp(ago(-90))} 前有效`],
      link: `${ORIGIN}/uploads/38`,
      items: [{ submission_id: 38, submission_kind: 'new', title: '农场小动物', account_id: 2, account_label: '账号 2', platform: 'pe', since: ago(2 * 3600 - 90), valid_until: ago(-90) }],
    },
    {
      ago: 12 * 60,
      kind: 'work_op_unknown',
      category: 'system',
      title: '作品操作结果不明',
      lines: [`方块家具（手机版，账号 3）：取消预约（作品操作 #21）结果不明，取消预约后已上架（${stamp(ago(25 * 60))}）`],
      link: `${ORIGIN}/components/5`,
      items: [
        { component_id: 5, component_name: '方块家具', platform: 'pe', account_id: 3, account_label: '账号 3', op_kind: 'cancel_appoint', operation: 'cancel_appoint', operation_id: 21, code: 'unexpected_online', since: ago(25 * 60) },
      ],
    },
    {
      ago: 18 * 60,
      kind: 'send_unknown',
      category: 'submission',
      title: '发往网易结果不明',
      lines: [`「像素家具 · 厨房篇」（账号 1）：结果不明（${stamp(ago(55 * 60))}）`],
      link: `${ORIGIN}/uploads/45`,
      items: [{ submission_id: 45, submission_kind: 'new', title: '像素家具 · 厨房篇', account_id: 1, account_label: '账号 1', platform: 'pe', since: ago(55 * 60) }],
    },
    {
      ago: 25 * 60,
      kind: 'uncertain_create_open',
      category: 'submission',
      title: '网易账号名下有未了结的新建',
      lines: [`账号 2：未了结的新建 5 条，最早「矿洞探险」（${stamp(ago(3 * 24 * 3600 - 90))}）`],
      link: `${ORIGIN}/system/accounts`,
      items: [{ account_id: 2, account_label: '账号 2', count: 5, title: '矿洞探险', since: ago(3 * 24 * 3600 - 90) }],
    },
    {
      ago: 2 * 3600 - 90,
      kind: 'send_failed',
      category: 'submission',
      title: '发往网易失败',
      lines: ['「红石电路教学包」（账号 1）：发送失败（netease_rejected），网易指出的字段：item_name、channel、mod_version'],
      link: `${ORIGIN}/uploads/41`,
      items: [
        {
          submission_id: 41,
          submission_kind: 'new',
          title: '红石电路教学包',
          account_id: 1,
          account_label: '账号 1',
          platform: 'pe',
          code: 'netease_rejected',
          fields: ['item_name', 'channel', 'mod_version'],
          since: ago(2 * 3600 - 90),
        },
      ],
    },
    {
      // 作品操作「挂到主包」之后读主包和原有副包，状态、提审时刻、版本变了（同 cmd/arris 的 relatedChangedItem）
      ago: 40 * 60,
      kind: 'dlc_related_changed',
      category: 'system',
      title: '挂到主包之后主包或副包变了',
      lines: [`齿轮工坊（手机版，账号 1）：${RELATED_REASON}`],
      link: `${ORIGIN}/components/1`,
      items: [
        {
          account_id: 1,
          account_label: '账号 1',
          component_id: 1,
          component_name: '齿轮工坊',
          item_id: ITEM.gear,
          platform: 'pe',
          reason: RELATED_REASON,
        },
      ],
    },
    {
      // 作品操作「挂到主包」之后读主包，名单里原有的一件不见了（同 cmd/arris 的 slavesMissingItem）
      ago: 50 * 60,
      kind: 'dlc_slaves_missing',
      category: 'system',
      title: '主包名下的副包少了',
      lines: [`齿轮工坊（手机版，账号 1）：把 ${ITEM.steam} 挂到主包之后，名单里原有的 齿轮工坊 · 发条玩具（4620358102663380902）不见了（作品操作 11）：平台没有自动补，到网易开发者平台核对`],
      link: `${ORIGIN}/components/1`,
      items: [
        {
          account_id: 1,
          account_label: '账号 1',
          component_id: 1,
          component_name: '齿轮工坊',
          item_id: ITEM.gear,
          platform: 'pe',
          reason: `把 ${ITEM.steam} 挂到主包之后，名单里原有的 齿轮工坊 · 发条玩具（4620358102663380902）不见了（作品操作 11）：平台没有自动补，到网易开发者平台核对`,
        },
      ],
    },
    {
      ago: 3 * 3600 - 60,
      kind: 'submission_sent',
      category: 'submission',
      title: '提交已传到网易',
      lines: ['「迷你农场」（成员丁提交）：已传到网易'],
      link: `${ORIGIN}/uploads/40`,
      items: [{ submission_id: 40, submission_kind: 'update', title: '迷你农场', submitter: '成员丁' }],
    },
    {
      ago: 2 * 3600,
      kind: 'sync_failed',
      category: 'sync',
      title: '流水拉取连续失败（共 2 件）',
      lines: [
        '旅行背包（手机版，账号 2）：连续失败 2 次，最近一次：连接网易开发者平台失败：请求超时',
        '齿轮工坊（电脑版，账号 1）：连续失败 3 次，最近一次：连接网易开发者平台失败：请求超时',
      ],
      link: `${ORIGIN}/system/sync`,
    },
    {
      ago: 3 * 3600,
      kind: 'mailbox_flood',
      category: 'system',
      title: '站内消息数量异常',
      lines: ['账号 1：一轮读到 48 封未见过的消息，未逐条发送（上一轮的 20 封都不在列表里）'],
      link: '',
      items: [{ account_id: 1, account_label: '账号 1', mail_count: 48, reason: '上一轮的 20 封都不在列表里' }],
    },
    {
      // 结算期到账未录入（升级前的；这种已不再往外发）
      ago: 5 * 3600,
      kind: 'bank_missing',
      category: 'period',
      title: '结算期到账未录入',
      lines: [BANK_LINE],
      link: `${ORIGIN}/periods/${NOV.id}`,
    },
    {
      ago: 9 * 3600,
      kind: 'listing_status',
      category: 'listing',
      title: '作品状态变化',
      lines: ['方块路标（手机版，账号 3）：从审核中直接变成已上架（审核中 → 已上架）'],
      link: `${ORIGIN}/components/12`,
    },
    {
      ago: 14 * 3600,
      kind: 'payout_due',
      category: 'payout',
      title: '打款提醒',
      lines: ['成员乙：打款周期 30 天，上次打款 2026-11-08，截止 2026-12-08（还有 1 天）'],
      link: `${ORIGIN}/payments`,
    },
    {
      ago: 20 * 3600,
      kind: 'account_recovered',
      category: 'account',
      title: '网易账号恢复正常',
      lines: ['账号 1：登录正常'],
      link: `${ORIGIN}/system/accounts`,
    },
    {
      ago: 26 * 3600,
      kind: 'digest',
      category: 'digest',
      title: '每日待处理汇总（共 1 件）',
      lines: [`【没有分成比例】机械臂工具箱（账号 2）（${monthDay(ago(4 * 86_400))} 起）`],
      link: `${ORIGIN}/`,
    },
    {
      ago: 30 * 3600,
      kind: 'shares_missing',
      category: 'shares',
      title: '有流水的组件没有分成比例',
      lines: ['机械臂工具箱（账号 2）'],
      link: `${ORIGIN}/components/13`,
    },
    {
      ago: 46 * 3600,
      kind: 'qq_recovered',
      category: 'system',
      title: 'QQ 机器人恢复正常',
      lines: ['长连接断开超过 2 分钟：已恢复'],
      link: `${ORIGIN}/system/notify`,
    },
    {
      // 到账已按网易结算单填入（升级前的；这种已不再往外发）：同一轮的几件合成一条，不带金额（render.go）
      ago: 46 * 3600 + 35 * 60,
      kind: 'bank_filled',
      category: 'period',
      title: '到账已按网易结算单填入',
      lines: ['2026-10 结算期的到账已按网易结算单填入（账号 2 · 电脑版）'],
      link: `${ORIGIN}/periods/2`,
      items: [{ period_id: 2, period_label: '2026-10', account_id: 2, account_label: '账号 2', platform: 'pc' }],
    },
    {
      // 网易出了 2026-11 的结算单：同一轮读到的几张合成一条，不带金额，末尾一行是 action（render.go）
      ago: 46 * 3600 + 40 * 60,
      kind: 'statement_new',
      category: 'period',
      title: '网易结算单',
      lines: [
        '网易已出 2026-11 的结算单（账号 1 · 手机版）',
        '网易已出 2026-11 的结算单（账号 1 · 电脑版）',
        '网易已出 2026-11 的结算单（账号 3 · 手机版）',
      ],
      link: `${ORIGIN}/periods`,
      items: [
        { account_id: 1, account_label: '账号 1', platform: 'pe', period_label: '2026-11' },
        { account_id: 1, account_label: '账号 1', platform: 'pc', period_label: '2026-11' },
        { account_id: 3, account_label: '账号 3', platform: 'pe', period_label: '2026-11' },
      ],
    },
    {
      ago: 47 * 3600,
      kind: 'qq_down',
      category: 'system',
      title: 'QQ 机器人异常',
      lines: [`长连接断开超过 2 分钟：连接到期（从 ${stamp(ago(47 * 3600 + 160))} 起）`],
      link: `${ORIGIN}/system/notify`,
      items: [{ problem: '长连接断开超过 2 分钟', reason: '连接到期', since: ago(47 * 3600 + 160) }],
    },
    {
      ago: 50 * 3600,
      kind: 'listings_refresh_failed',
      category: 'system',
      title: '作品列表连续刷新失败',
      lines: [`账号 3：连续 3 次刷新失败（从 ${stamp(ago(53 * 3600))} 起），最近一次：网易账号未登录`],
      link: `${ORIGIN}/system/sync`,
    },
    {
      ago: 60 * 3600,
      kind: 'review_rejected',
      category: 'review',
      title: '作品审核未通过',
      lines: [`星空观测台（电脑版，账号 1）：审核中 → 审核未通过。原因（${stamp(ago(61 * 3600))}）：图标尺寸不符合要求（打包错误码 41）`],
      link: `${ORIGIN}/components/11`,
    },
  ]
}

/** 正文里 15 位以上的数字串（网易作品编号等）只留后 4 位（同 notify.shortenIDs，提交 a2c27d0）。 */
function shortenIDs(line: string): string {
  return line.replace(/[0-9０-９]{15,}/g, (m) => `…${Array.from(m).slice(-4).join('')}`)
}

function ensureNotifications(): Notification[] {
  if (notifications.length > 0) return notifications
  const now = nowSec()
  const seeds = seedsAt(now)
  let id = seeds.length + 100
  for (const seed of seeds) {
    const createdAt = now - seed.ago
    const { ago: _ago, items, lines, ...rest } = seed
    notifications.push({ ...rest, lines: lines.map(shortenIDs), action: rest.kind === 'statement_new' ? STATEMENT_ACTION : '', id: id--, created_at: createdAt, audience: 'group', items: items ?? [], deliveries: [], waiting_for_channel: false })
  }
  // 各条的送达情况
  /** 这一种的第几条（新的在前，从 0 起）。 */
  const byKind = (kind: string, nth = 0) => notifications.filter((n) => n.kind === kind)[nth]
  const set = (kind: string, list: (createdAt: UnixSeconds) => NotifyDelivery[], nth = 0) => {
    const n = byKind(kind, nth)
    if (n) n.deliveries = list(n.created_at)
  }
  set('account_relogin_failed', (t) => [delivery(1, 'sending', { attempts: 1, last_attempt_at: t + 60 }, t)])
  set('program_fault', (t) => [delivery(1, 'sent', {}, t)])
  set('dlc_slaves_missing', (t) => [delivery(1, 'sent', {}, t)])
  set('dlc_related_changed', (t) => [delivery(1, 'sent', {}, t)])
  set('listing_new', (t) => [delivery(1, 'sent', {}, t), delivery(2, 'pending', { attempts: 2, next_attempt_at: t + 21 * 60, last_error: '连接飞书超时' }, t)])
  set('sync_failed', (t) => [delivery(1, 'sent', {}, t)])
  set('submission_sent', (t) => [delivery(1, 'sent', {}, t)])
  set('send_commit_waiting', (t) => [delivery(1, 'sent', {}, t)])
  set('work_op_unknown', (t) => [delivery(1, 'sent', {}, t)])
  set('send_unknown', (t) => [delivery(1, 'sent', {}, t)])
  set('uncertain_create_open', (t) => [delivery(1, 'sent', {}, t)])
  set('send_failed', (t) => [delivery(1, 'sent', {}, t)])
  set('mailbox_flood', (t) => [delivery(1, 'sent', {}, t)])
  // 不再往外发的种类：已经发出去的照旧；排着的（含停用渠道上留在 pending 的）升级时记成过期（retired.go）
  set('bank_missing', (t) => [delivery(1, 'sent', {}, t), retired(3, t)])
  set('listing_status', (t) => [delivery(1, 'sent', {}, t), delivery(2, 'failed', { attempts: 1, note: '不可重试的错误，不再自动重试', last_error: SIGN_MISMATCH }, t)])
  set('payout_due', (t) => [
    delivery(1, 'expired', { attempts: 6, note: '超过 24 小时未发出', last_error: '连接飞书失败：dial tcp: i/o timeout' }, t),
    delivery(3, 'held', { note: '暂存，渠道可发时带出' }, t),
  ])
  set('account_recovered', (t) => [delivery(1, 'sent', {}, t)])
  set('statement_new', (t) => [delivery(1, 'sent', {}, t)])
  set('statement_new', (t) => [delivery(1, 'sent', {}, t), delivery(3, 'sent', {}, t)], 1)
  set('bank_filled', (t) => [delivery(1, 'sent', {}, t)])
  set('digest', (t) => [delivery(1, 'sent', {}, t), delivery(2, 'sent', {}, t)])
  set('shares_missing', (t) => [delivery(1, 'sent', {}, t), delivery(2, 'failed', { attempts: 6, note: '发送 6 次未成功，不再自动重试', last_error: '飞书限流（HTTP 429）' }, t)])
  set('review_rejected', (t) => [delivery(1, 'sent', {}, t)])
  set('qq_down', (t) => [delivery(1, 'sent', {}, t)])
  set('qq_recovered', (t) => [delivery(1, 'sent', {}, t)])
  if (qqPresent) attachQqDeliveries()
  // 发的时候没有订这一类的渠道可发：有一条还在 24 小时里（等渠道），有一条过了（没有渠道收）
  const waiting = byKind('account_expired')
  if (waiting) waiting.waiting_for_channel = true
  return notifications
}

/** 全部通知（新的在前），手动重发排队超过 3 秒的按渠道「发送」：签名不对的渠道又失败，别的送达。 */
export function sampleNotifications(): Notification[] {
  const list = ensureNotifications()
  const nowMs = Date.now()
  for (const n of list) {
    for (const d of n.deliveries) {
      const key = `${n.id}:${d.channel_id}`
      const queued = resendQueuedAt.get(key)
      if (queued === undefined || nowMs - queued < 3000) continue
      resendQueuedAt.delete(key)
      const record = sampleChannelRecord(d.channel_id)
      const failure = record ? sampleTestOutcomeFor(record.name) : null
      const at = Math.floor(nowMs / 1000)
      Object.assign(d, {
        attempts: d.attempts + 1,
        last_attempt_at: at,
        manual: false,
        next_attempt_at: null,
        ...(failure
          ? { status: 'failed', last_error: failure.error, note: failure.retryable ? '' : '不可重试的错误，不再自动重试' }
          : { status: 'sent', sent_at: at, last_error: '', note: '' }),
      })
      if (record) patchSampleChannel(record.id, failure ? { last_error: failure.error, last_error_at: at } : { last_sent_at: at })
    }
  }
  return list.toSorted((a, b) => b.id - a.id)
}

export function sampleNotificationById(id: number): Notification | undefined {
  return ensureNotifications().find((n) => n.id === id)
}

// ───────────────────────── 排着的通知 ─────────────────────────

/** 安静时段里送到渠道要推迟时，说明后面加的那一句（pending.go）。 */
const quietSuffix = (deliverAt: UnixSeconds) => `；安静时段 23:00–08:00，${hhmm(deliverAt)} 送达`

/** 示例里排着的通知：按真实时间算，「现在」起几分钟后建成（安静时段里送到渠道要推迟到早上）。 */
export function samplePendingNotifications(): PendingNotification[] {
  const now = nowSec()
  const at = (minutes: number) => now + minutes * 60
  return [
    {
      kind: 'listing_new',
      category: 'listing',
      count: 2,
      waiting: 'gather',
      note: `合并中，${hhmm(at(1))} 发出`,
      send_at: at(1),
      deliver_at: at(1),
      title: '发现新作品（共 2 件）',
      lines: ['账号 1：新组件「下界传送门」，手机版（作品 ID 4620930017265548812），状态：审核中', '账号 1：新组件「末影箱」，手机版（作品 ID 4620930017265548813），状态：审核中'],
      action: '',
    },
    {
      kind: 'program_fault',
      category: 'system',
      count: 1,
      waiting: 'gather',
      note: `合并中，${hhmm(at(1))} 发出`,
      send_at: at(1),
      deliver_at: at(1),
      title: '通知后台处理程序错误',
      lines: [`读网易：看首页新闻：连续 3 次（从 ${stamp(now - 25 * 60)} 起）`],
      action: '',
    },
    {
      kind: 'statement_new',
      category: 'period',
      count: 1,
      waiting: 'cooldown',
      note: `间隔 2 分钟，上一条 ${hhmm(now - 50)}，${hhmm(now + 70)} 合并发出`,
      send_at: now + 70,
      deliver_at: now + 70,
      title: '网易结算单',
      lines: ['网易已出 2026-11 的结算单（账号 2 · 电脑版）'],
      action: STATEMENT_ACTION,
    },
    {
      kind: 'account_expired',
      category: 'account',
      count: 1,
      waiting: 'confirm',
      note: `持续到 ${hhmm(at(3))} 才发`,
      send_at: at(3),
      deliver_at: at(3),
      title: '网易账号登录已失效',
      lines: [`账号 2：网易登录已失效（${stamp(now - 60)}）`],
      action: '',
    },
    {
      kind: 'sync_failed',
      category: 'sync',
      count: 1,
      waiting: 'cooldown',
      note: `间隔 30 分钟，上一条 ${hhmm(now - 6 * 60)}，${hhmm(at(24))} 合并发出${quietSuffix(at(9 * 60))}`,
      send_at: at(24),
      deliver_at: at(9 * 60),
      title: '流水拉取连续失败',
      lines: ['齿轮工坊（手机版，账号 1）：连续失败 2 次，最近一次：连接网易开发者平台失败：请求超时'],
      action: '',
    },
  ]
}
