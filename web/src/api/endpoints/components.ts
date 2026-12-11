import { nowSeconds } from '@/api/clock'
import { ApiError, apiFetch, apiFetchWithStatus, withReauth } from '@/api/http'
import {
  sampleForbidden,
  sampleNotFound,
  samplePrincipal,
  sampleRequireStepUp,
  sampleResponse,
  sampleViewer,
  usesBackendAuth,
} from '@/api/sample'
import { accountById, accountLabel } from '@/fixtures/accounts'
import {
  COMPONENTS,
  componentById,
  componentFlags,
  patchComponent,
  platformListedFrom,
  platformNeverListed,
  putShareSet,
  removeShareSet,
  setPlatformSkip,
  shareHistory,
  shareSetOn,
  type ComponentRecord,
  type ComponentRecordPatch,
} from '@/fixtures/components'
import { markSamplePulledToday, withRecentDisputes } from '@/fixtures/disputes'
import { FLOW_SETTINGS, recordSyncAttempt, syncStateOf } from '@/fixtures/flow'
import { MEMBERS } from '@/fixtures/members'
import { fillVanishedGaps } from '@/fixtures/periods'
import { sampleAccountBusyUntil, sampleJobRunning, startSampleComponentJob } from '@/fixtures/sync'
import { sampleDeletedOpOf } from '@/fixtures/works'
import { addDays, dayOf, daysBetween, isDay } from '@/lib/bjtime'
import { formatShortDateTime } from '@/lib/format'
import type { Platform } from '@/types/common'
import type { Component, ComponentPatch, ComponentSyncOutcome, ComponentSyncResult, ShareSet, ShareSetInput, SyncVanishedInput } from '@/types/components'
import type { SyncState } from '@/types/flow'
import type { SyncJob } from '@/types/sync'

/*
 * 组件（自动发现的网易作品）：每个函数对应 internal/api/routes_components.go 里的一个接口
 * （立即拉取一个组件在 routes_sync.go），错误代号和文案见 internal/catalog 各方法的注释。
 *
 * 这一组已经接上真接口。开发服务器上选了示例身份时（见 api/sample.ts）改用示例数据，
 * 那些分支都写成 `if (import.meta.env.DEV && !usesBackendAuth())`：生产构建里条件是常量 false，整段连同示例数据被删掉。
 *
 * 读组件、分成比例要 items.view（看到的是全部组件和它们的比例，与流水的「只看自己的」无关）；改要 items.manage；
 * 立即拉取要 sync.manage。
 */

type Options = { signal?: AbortSignal }

const PATH = '/api/components'
const componentPath = (id: number, rest = '') => `${PATH}/${id}${rest}`

/**
 * GET /api/components：全部组件（按 id），每个带各平台的上架情况和拉取状态、负责人、今天生效的分成比例、
 * 从未上架（never_listed）、免费（free）、要设分成比例（needs_shares，同待处理事项）。
 */
export async function fetchComponents(options: Options = {}): Promise<Component[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requirePermission('items.view')
      return COMPONENTS.map(view)
    })
  }
  return apiFetch<Component[]>(PATH, { signal: options.signal })
}

/** GET /api/components/{id}：一个组件，形状同列表里的一项。404 not_found「组件不存在」。 */
export async function fetchComponent(id: number, options: Options = {}): Promise<Component> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requirePermission('items.view')
      return view(existing(id))
    })
  }
  return apiFetch<Component>(componentPath(id), { signal: options.signal })
}

/**
 * PATCH /api/components/{id}：只改带了的字段（见 ComponentPatch），返回改后的组件。
 * 400 bad_notes「备注不能超过 500 个字符」、bad_member「成员不存在」、bad_interval「拉取间隔应在 5 分钟到 24 小时之间」；
 * 400 invalid_input（请求体格式不对）；404「组件不存在」。名字跟随网易，不能改。
 */
export async function updateComponent(id: number, patch: ComponentPatch): Promise<Component> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleUpdate(id, patch))
  return apiFetch<Component>(componentPath(id), { method: 'PATCH', body: patch })
}

/**
 * PATCH /api/components/{id}/platforms/{platform} {skip_sync}：这个平台跳过拉取（免费作品、前置模组等），
 * 跳过的平台不拉流水、也不参与结算。返回改后的组件。404「组件不存在」；组件没有在这个平台上架时也是 404。
 */
export async function setComponentSkipSync(id: number, platform: Platform, skip: boolean): Promise<Component> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleSkip(id, platform, skip))
  return apiFetch<Component>(componentPath(id, `/platforms/${platform}`), { method: 'PATCH', body: { skip_sync: skip } })
}

/** GET /api/components/{id}/shares：分成比例的全部历史，生效日期新的在前，每套带设置人的显示名。404「组件不存在」。 */
export async function fetchComponentShares(id: number, options: Options = {}): Promise<ShareSet[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requirePermission('items.view')
      existing(id)
      return shareHistory(id)
    })
  }
  return apiFetch<ShareSet[]>(componentPath(id, '/shares'), { signal: options.signal })
}

/**
 * POST /api/components/{id}/shares {effective_from, note?, entries}：设置一套从 effective_from 起生效的比例，
 * 同一天已有一套时替换它（不是错误）。返回新的一套。要先完成身份确认（403 reauth_required，什么都没改）。
 * 400 bad_date「生效日期格式应为 YYYY-MM-DD」、bad_notes「说明不能超过 200 个字符」、
 * bad_ratios（「至少要有一位成员参与分成」「同一个成员只能出现一次」「每位成员的比例应大于 0 且不超过 100%」
 * 「分成比例合计必须是 100%」「成员不存在」）、invalid_input（请求体格式不对）；404「组件不存在」。
 */
export async function setComponentShares(id: number, input: ShareSetInput): Promise<ShareSet> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleSetShares(id, input)))
  return apiFetch<ShareSet>(componentPath(id, '/shares'), { method: 'POST', body: input })
}

/**
 * DELETE /api/components/{id}/shares/{set_id}：删除一套比例。已经算过的结算期不受影响（那里存的是当时的快照）。
 * 404「分成比例不存在」（不属于这个组件的也是）。要先完成身份确认（403 reauth_required，什么都没删）。
 */
export async function deleteComponentShares(id: number, setId: number): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await withReauth(() =>
      sampleResponse(() => {
        requirePermission('items.manage')
        sampleRequireStepUp()
        if (!removeShareSet(id, setId)) sampleNotFound('分成比例')
      }),
    )
    return
  }
  await apiFetch<unknown>(componentPath(id, `/shares/${setId}`), { method: 'DELETE' })
}

/**
 * POST /api/components/{id}/sync：立即拉取这个组件要拉流水、网易作品列表里还看得到的平台最近「回补天数」那么长的流水。
 * 两种正常的回答按状态码分（见 ComponentSyncOutcome）：拉完了（200，结果）；这个网易账号正忙、等了 90 秒还没轮到，
 * 已转到后台（202，任务本身）。错误：409 netease_unavailable（detail 是原因，原样给人看）、409 sync_running（同一个组件已经在拉）、
 * 503 shutting_down、404「组件不存在」。最多要等 90 秒才回答，调用方要有等待的样子。
 */
export async function syncComponent(id: number): Promise<ComponentSyncOutcome> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    // 真实的拉取要几秒：示例数据也多等一会儿，让「进行中」看得见
    await new Promise((resolve) => setTimeout(resolve, 900))
    return sampleResponse(() => sampleSync(id))
  }
  const { status, data } = await apiFetchWithStatus<ComponentSyncResult | SyncJob>(componentPath(id, '/sync'), { method: 'POST' })
  return status === 202 ? { kind: 'background', job: data as SyncJob } : { kind: 'done', result: data as ComponentSyncResult }
}

/**
 * POST /api/components/{id}/sync-vanished：补拉这个组件已经从网易作品列表消失的平台（定时拉取不再拉它，消失那天及之前的缺口
 * 拦着计算）。from、to 是北京日期，含两端，最多 120 天；每个平台只拉到它消失的那一天，消失那天早于 from 的、还在列表里的不拉
 * （不算失败，total 为 0）。回答同「立即拉取一个组件」：拉完了 200，等了 90 秒还没完 202 和任务本身。
 * 错误：400 invalid_input（日期不对、超过 120 天）；404（组件不存在、这个平台上没有作品）；409 netease_unavailable（账号停用）；
 * 409 netease_identity_mismatch（账号发现过另一个网易身份、还没核对成功，取数暂停）；409 sync_running。要 sync.manage。
 */
export async function syncVanished(id: number, input: SyncVanishedInput): Promise<ComponentSyncOutcome> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await new Promise((resolve) => setTimeout(resolve, 900))
    return sampleResponse(() => sampleSyncVanished(id, input))
  }
  const { status, data } = await apiFetchWithStatus<ComponentSyncResult | SyncJob>(componentPath(id, '/sync-vanished'), { method: 'POST', body: input })
  return status === 202 ? { kind: 'background', job: data as SyncJob } : { kind: 'done', result: data as ComponentSyncResult }
}

// ───────────────────────── 示例身份下的行为（只在开发服务器上）─────────────────────────
// 权限、校验的顺序和文案与 internal/catalog、internal/api 一致；写操作会真的改动内存里的示例数据（刷新页面复原）。

/** 单个组件拉取间隔的范围（分钟），与 catalog.MinSyncIntervalMinutes / MaxSyncIntervalMinutes 一致。 */
const MIN_INTERVAL = 5
const MAX_INTERVAL = 24 * 60
/** 备注、比例说明的字数上限（按字符数，与 catalog 一致）。 */
const MAX_NOTES = 500
const MAX_SHARE_NOTE = 200

function requirePermission(node: 'items.view' | 'items.manage' | 'sync.manage') {
  if (!sampleViewer().permissions.has(node)) sampleForbidden()
}

function badRequest(code: string, detail: string): never {
  throw new ApiError(400, code, detail)
}

function existing(id: number): ComponentRecord {
  return componentById(id) ?? sampleNotFound('组件')
}

const runes = (text: string) => [...text].length

/** 从没拉过的「组件 × 平台」：时间是 0、日期是空字符串、最近 62 天（不含今天）全缺（与 /api/sync/states 一致）。 */
const neverSynced = (componentId: number, platform: Platform): SyncState => ({
  component_id: componentId,
  platform,
  last_attempt_at: 0,
  last_success_at: 0,
  last_error: '',
  last_error_code: '',
  failures: 0,
  next_due_at: 0,
  synced_from: '',
  synced_to: '',
  covered_through: '',
  recent_missing_days: 61,
  recent_disputed_days: 0,
})

/**
 * 库里的组件 → 接口返回的样子（componentLookups.view）：拼上账号名、负责人名、今天生效的比例、各平台的拉取状态，
 * 和从未上架、免费、要设分成比例这几个标记。
 */
function view(c: ComponentRecord): Component {
  const owner = c.owner_member_id === null ? undefined : MEMBERS.find((m) => m.id === c.owner_member_id)
  const today = dayOf(nowSeconds())
  return {
    ...componentFlags(c, today),
    id: c.id,
    account_id: c.account_id,
    account_label: accountLabel(c.account_id),
    item_id: c.item_id,
    name: c.name,
    owner_member_id: c.owner_member_id,
    owner_member_name: owner?.name ?? null,
    sync_interval_minutes: c.sync_interval_minutes,
    notes: c.notes,
    platforms: c.platforms.map((p) => {
      const deleted = sampleDeletedOpOf(c.id * 10 + (p.platform === 'pe' ? 1 : 2))
      return {
        ...p,
        missing_since: p.missing_since ?? deleted?.at ?? null,
        // 上架项编号（示例里按组件和平台拼：组件 1 的手机版是 11，同 fixtures/submissions、fixtures/works）
        listing_id: c.id * 10 + (p.platform === 'pe' ? 1 : 2),
        never_listed: platformNeverListed(c.id, p),
        listed_from: platformListedFrom(c.id, p.platform),
        free: p.price_type === 'free',
        deleted_on_netease: deleted?.id ?? null,
        sync: p.skip_sync ? null : withRecentDisputes(syncStateOf(c.id, p.platform) ?? neverSynced(c.id, p.platform)),
      }
    }),
    current_shares: shareSetOn(c.id, today),
  }
}

function sampleUpdate(id: number, patch: ComponentPatch): Component {
  requirePermission('items.manage')
  existing(id)
  const changes: ComponentRecordPatch = {}
  if (patch.notes !== undefined) {
    const notes = patch.notes.trim()
    if (runes(notes) > MAX_NOTES) badRequest('bad_notes', `备注不能超过 ${MAX_NOTES} 个字符`)
    changes.notes = notes
  }
  if (patch.owner_member_id !== undefined) {
    const owner = patch.owner_member_id
    if (owner !== null && !MEMBERS.some((m) => m.id === owner)) badRequest('bad_member', '成员不存在')
    changes.owner_member_id = owner
  }
  if (patch.sync_interval_minutes !== undefined) {
    const minutes = patch.sync_interval_minutes
    if (minutes !== null && (!Number.isSafeInteger(minutes) || minutes < MIN_INTERVAL || minutes > MAX_INTERVAL)) {
      badRequest('bad_interval', '拉取间隔应在 5 分钟到 24 小时之间')
    }
    changes.sync_interval_minutes = minutes
  }
  return view(patchComponent(id, changes) ?? sampleNotFound('组件'))
}

function sampleSkip(id: number, platform: Platform, skip: boolean): Component {
  requirePermission('items.manage')
  if (!setPlatformSkip(id, platform, skip)) {
    existing(id)
    throw new ApiError(404, 'not_found', '组件没有在这个平台上架')
  }
  return view(existing(id))
}

function sampleSetShares(id: number, input: ShareSetInput): ShareSet {
  requirePermission('items.manage')
  sampleRequireStepUp()
  if (!isDay(input.effective_from)) badRequest('bad_date', '生效日期格式应为 YYYY-MM-DD')
  const note = (input.note ?? '').trim()
  if (runes(note) > MAX_SHARE_NOTE) badRequest('bad_notes', `说明不能超过 ${MAX_SHARE_NOTE} 个字符`)
  if (input.entries.length === 0 || input.entries.length > 50) badRequest('bad_ratios', '至少要有一位成员参与分成')
  const seen = new Set<number>()
  let total = 0
  for (const e of input.entries) {
    if (seen.has(e.member_id)) badRequest('bad_ratios', '同一个成员只能出现一次')
    seen.add(e.member_id)
    if (!Number.isSafeInteger(e.ratio_bps) || e.ratio_bps <= 0 || e.ratio_bps > 10_000) {
      badRequest('bad_ratios', '每位成员的比例应大于 0 且不超过 100%')
    }
    total += e.ratio_bps
  }
  if (total !== 10_000) badRequest('bad_ratios', '分成比例合计必须是 100%')
  existing(id)
  if (input.entries.some((e) => !MEMBERS.some((m) => m.id === e.member_id))) badRequest('bad_ratios', '成员不存在')
  const { user } = samplePrincipal()
  const created = putShareSet(id, { effective_from: input.effective_from, note, entries: input.entries }, nowSeconds(), user.id, user.display_name)
  return created.set
}

/**
 * 示例的立即拉取：账号停用、没登录、登录已失效时与服务端一样回答 409 netease_unavailable（文案同 internal/accounts）；
 * 否则拉它要拉流水、网易上还看得到的平台，按示例数据记一次成功的拉取。这个账号手上正有示例的批量拉取时排在它后面：
 * 示例里不等 90 秒，直接回答「转到后台」（202，任务本身），那批拉完再拉。
 */
/** 一次补拉最多几天（routes_sync.go 的 maxVanishedDays）。 */
const MAX_VANISHED_DAYS = 120

/** 由人发起取数之前对账号的检查（routes_sync.go 的 fetchable）：停用的、取数暂停的直接回答，不发起。 */
function sampleFetchable(accountId: number): void {
  const account = accountById(accountId)
  if (account && !account.is_active) throw new ApiError(409, 'netease_unavailable', '网易账号已停用')
  if (account?.identity_blocked) throw new ApiError(409, 'netease_identity_mismatch', '网易身份与这个账号记录的不一致，取数已暂停')
}

function sampleSyncVanished(id: number, input: SyncVanishedInput): ComponentSyncOutcome {
  requirePermission('sync.manage')
  if (!isDay(input.from)) badRequest('invalid_input', 'body.from 格式不对')
  if (!isDay(input.to)) badRequest('invalid_input', 'body.to 格式不对')
  if (input.from > input.to || daysBetween(input.from, input.to) >= MAX_VANISHED_DAYS) {
    badRequest('invalid_input', `日期要从早到晚，最多 ${MAX_VANISHED_DAYS} 天`)
  }
  const c = existing(id)
  sampleFetchable(c.account_id)
  const platforms = c.platforms.filter((p) => input.platform === undefined || p.platform === input.platform)
  if (platforms.length === 0) sampleNotFound('这个平台上的作品')
  const running = sampleJobRunning(`component:${c.id}`)
  if (running) {
    throw new ApiError(409, 'sync_running', `同一范围的拉取正在进行（${formatShortDateTime(running.started_at)} 开始），等它结束后再试`)
  }
  // 账号没有能用的会话：同「立即拉取一个组件」，409 netease_unavailable，原因原样
  const account = accountById(c.account_id)
  if (account?.session_state === 'none') throw new ApiError(409, 'netease_unavailable', '网易账号未登录')
  if (account?.session_state === 'expired') throw new ApiError(409, 'netease_unavailable', account.last_error || '网易登录已失效')
  let total = 0
  for (const p of platforms) {
    if (p.skip_sync || p.missing_since === null) continue
    const vanished = dayOf(p.missing_since)
    if (vanished < input.from) continue
    total++
    fillVanishedGaps(c.id, p.platform, input.from, input.to < vanished ? input.to : vanished)
  }
  return { kind: 'done', result: { done: true, total, succeeded: total, failed: 0, errors: [] } }
}

function sampleSync(id: number): ComponentSyncOutcome {
  requirePermission('sync.manage')
  const c = existing(id)
  const account = accountById(c.account_id)
  sampleFetchable(c.account_id)
  if (account?.session_state === 'none') {
    throw new ApiError(409, 'netease_unavailable', '网易账号未登录')
  }
  if (account?.session_state === 'expired') {
    throw new ApiError(409, 'netease_unavailable', account.last_error || '网易登录已失效')
  }
  const running = sampleJobRunning(`component:${c.id}`)
  if (running) {
    throw new ApiError(409, 'sync_running', `同一范围的拉取正在进行（${formatShortDateTime(running.started_at)} 开始），等它结束后再试`)
  }
  const now = nowSeconds()
  const today = dayOf(now)
  const intervalMinutes = c.sync_interval_minutes ?? FLOW_SETTINGS.default_interval_minutes
  const from = addDays(today, -(FLOW_SETTINGS.backfill_days - 1))
  const pull = () => {
    let total = 0
    for (const p of c.platforms) {
      if (p.skip_sync || p.missing_since !== null) continue
      total++
      recordSyncAttempt(c.id, p.platform, now, { ok: true, from, to: today, intervalMinutes })
      markSamplePulledToday(c.id, p.platform)
    }
    return total
  }
  const nowMs = Date.now()
  const busyUntil = sampleAccountBusyUntil(c.account_id, nowMs)
  if (busyUntil !== null) {
    const { user } = samplePrincipal()
    const job = startSampleComponentJob(
      { account_id: c.account_id, component_id: c.id, component_name: c.name, component_item_id: c.item_id, from, to: today, started_at: now },
      { id: user.id, name: user.display_name },
      nowMs,
      busyUntil - nowMs + 2_000,
      pull,
    )
    return { kind: 'background', job }
  }
  const total = pull()
  return { kind: 'done', result: { done: true, total, succeeded: total, failed: 0, errors: [] } }
}
