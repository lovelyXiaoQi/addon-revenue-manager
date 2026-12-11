import { nowSeconds } from '@/api/clock'
import { ApiError, apiFetch, apiFetchWithStatus } from '@/api/http'
import { sampleForbidden, sampleNotFound, samplePrincipal, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { accountById } from '@/fixtures/accounts'
import { FLOW_SETTINGS } from '@/fixtures/flow'
import {
  buildSyncStates,
  recentRuns,
  runningSampleJobs,
  sampleAccountBusyUntil,
  sampleJobById,
  sampleJobRunning,
  sampleListingsFast,
  sampleListingsRefresh,
  startSampleJob,
  startSampleListingsJob,
} from '@/fixtures/sync'
import { addDays, dayOf } from '@/lib/bjtime'
import { formatShortDateTime } from '@/lib/format'
import { settingsBody } from '@/pages/system/sync-model'
import type { ListingsRefresh, ListingsRefreshOutcome, SyncJob, SyncRun, SyncRunInput, SyncSettings, SyncSettingsView, SyncStateRow } from '@/types/sync'

/*
 * 拉取：每个函数对应 internal/api/routes_sync.go 里的一个接口。读设置任何完整会话都能调；
 * 其余都要 sync.manage。
 *
 * 这一组已经接上真接口。开发服务器上选了示例身份时（见 api/sample.ts）改用示例数据，
 * 那些分支都写成 `if (import.meta.env.DEV && …)`：生产构建里条件是常量 false，整段连同示例数据被删掉。
 */

type Options = { signal?: AbortSignal }

/** GET /api/sync/settings：拉取计划，另带此刻作品列表按 5 分钟加快刷新的账号（listings_fast，只给有 sync.manage 的人）。 */
export async function fetchSyncSettings(options: Options = {}): Promise<SyncSettingsView> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleSettingsView())
  return apiFetch<SyncSettingsView>('/api/sync/settings', { signal: options.signal })
}

/**
 * PUT /api/sync/settings：五项一起提交（只带这五项；回答同 GET，另带 listings_fast）。范围以后端为准：默认间隔 5–1440 分钟，回补 1–120 天、0–23 点，
 * 作品列表刷新 10–1440 分钟。超出范围时 400，代号是 bad_ 加上出错的字段名（bad_default_interval_minutes、bad_backfill_days、
 * bad_backfill_hour、bad_listings_refresh_minutes，几项都不对时报字段顺序里的第一项）；请求体格式不对是 400 invalid_input。
 */
export async function saveSyncSettings(settings: SyncSettings): Promise<SyncSettingsView> {
  const body = settingsBody(settings)
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleSaveSettings(body))
  return apiFetch<SyncSettingsView>('/api/sync/settings', { method: 'PUT', body })
}

/** GET /api/sync/states：每个「组件 × 平台」一行（含跳过拉取的），按组件 id、手机版在前。 */
export async function fetchSyncStates(options: Options = {}): Promise<SyncStateRow[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireSync()
      return buildSyncStates()
    })
  }
  return apiFetch<SyncStateRow[]>('/api/sync/states', { signal: options.signal })
}

/** GET /api/sync/runs?limit=：最近的拉取记录，新的在前；limit 1–200。 */
export async function fetchSyncRuns(limit: number, options: Options = {}): Promise<SyncRun[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireSync()
      return recentRuns(limit)
    })
  }
  return apiFetch<SyncRun[]>('/api/sync/runs', { query: { limit }, signal: options.signal })
}

/** GET /api/sync/jobs：由人发起、还没结束的拉取，先开始的在前。结束了就不在这里，结果按编号查（fetchSyncJob）。 */
export async function fetchSyncJobs(options: Options = {}): Promise<SyncJob[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireSync()
      return runningSampleJobs(Date.now())
    })
  }
  return apiFetch<SyncJob[]>('/api/sync/jobs', { signal: options.signal })
}

/**
 * GET /api/sync/jobs/{id}：按编号查一个由人发起的拉取：还在跑的（status 为 running），或者结束了的（finished，带结果摘要
 * result）。结束了的只在内存里留 24 小时、最多 200 个，服务重启后查不到：404 not_found（「拉取任务不存在」）。要 sync.manage。
 */
export async function fetchSyncJob(id: string, options: Options = {}): Promise<SyncJob> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireSync()
      return sampleJobById(id, Date.now()) ?? sampleNotFound('拉取任务')
    })
  }
  return apiFetch<SyncJob>(`/api/sync/jobs/${encodeURIComponent(id)}`, { signal: options.signal })
}

/**
 * POST /api/sync/run：立即拉取全部组件，或某个网易账号下的组件，最近「回补天数」那么长的流水。
 * 立刻回答 202 和这个任务，实际在后台跑。
 * 错误：409 sync_running（同一范围已经在拉，detail 带开始时间）；409 netease_unavailable（账号已停用）；
 * 404 not_found（账号不存在）；503 shutting_down。
 */
export async function startSyncRun(input: SyncRunInput): Promise<SyncJob> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleStartRun(input))
  return apiFetch<SyncJob>('/api/sync/run', { method: 'POST', body: input })
}

/**
 * POST /api/sync/accounts/{id}/listings：重新读取这个账号两个平台的作品列表。按状态码分两种回答：做完了（200，结果）；
 * 这个账号手上有别的拉取、等了 90 秒还没完（202，任务本身，在后台接着做，结果按任务编号查）。
 * 错误：409 netease_unavailable（没登录、会话失效、停用，detail 是原因）；409 sync_running；
 * 502 netease_list_incomplete（网易给的列表不完整：拿到的已经新增、更新，没拿到的这次不标消失）；502 netease_error；
 * 503 shutting_down。
 */
export async function refreshAccountListings(accountId: number): Promise<ListingsRefreshOutcome> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleRefresh(accountId))
  const { status, data } = await apiFetchWithStatus<ListingsRefresh | SyncJob>(`/api/sync/accounts/${accountId}/listings`, {
    method: 'POST',
  })
  return status === 202 ? { kind: 'background', job: data as SyncJob } : { kind: 'done', result: data as ListingsRefresh }
}

// ───────────────────────── 示例身份下的行为（只在开发服务器上）─────────────────────────
// 文案与 internal/flow、internal/api 相同。

/** 示例任务按真实时间跑这么久。 */
const SAMPLE_JOB_MS = 7_000

function requireSync(): void {
  if (!sampleViewer().permissions.has('sync.manage')) sampleForbidden()
}

function badRequest(code: string, detail: string): never {
  throw new ApiError(400, code, detail)
}

function between(n: number, min: number, max: number): boolean {
  return Number.isSafeInteger(n) && n >= min && n <= max
}

/** 拉取计划的回答：有 sync.manage 的人另带此刻加快刷新的账号，别的为空数组。 */
function sampleSettingsView(): SyncSettingsView {
  return { ...FLOW_SETTINGS, listings_fast: sampleViewer().permissions.has('sync.manage') ? sampleListingsFast() : [] }
}

/** 照 flow.Settings 的检查：代号是 bad_ 加上出错的字段名，几项都不对时报字段顺序里的第一项。 */
function sampleSaveSettings(settings: SyncSettings): SyncSettingsView {
  requireSync()
  if (!between(settings.default_interval_minutes, 5, 1440)) {
    badRequest('bad_default_interval_minutes', '默认拉取间隔应在 5 分钟到 24 小时之间')
  }
  if (!between(settings.backfill_days, 1, 120)) badRequest('bad_backfill_days', '回补天数应在 1 到 120 天之间')
  if (!between(settings.backfill_hour, 0, 23)) badRequest('bad_backfill_hour', '回补时间应为 0 到 23 点')
  if (!between(settings.listings_refresh_minutes, 10, 1440)) {
    badRequest('bad_listings_refresh_minutes', '作品列表刷新间隔应在 10 分钟到 24 小时之间')
  }
  // 与组件页读到的是同一份（示例数据模式下改了马上看得到）
  Object.assign(FLOW_SETTINGS, settings)
  return sampleSettingsView()
}

function sampleStartRun(input: SyncRunInput): SyncJob {
  requireSync()
  const accountId = input.account_id ?? null
  if (accountId !== null) {
    const account = accountById(accountId) ?? sampleNotFound('网易账号')
    if (!account.is_active) throw new ApiError(409, 'netease_unavailable', '网易账号已停用')
  }
  const key = accountId === null ? 'all' : `account:${accountId}`
  const running = sampleJobRunning(key)
  if (running) {
    throw new ApiError(409, 'sync_running', `同一范围的拉取正在进行（${formatShortDateTime(running.started_at)} 开始），等它结束后再试`)
  }
  const now = nowSeconds()
  const today = dayOf(now)
  const principal = samplePrincipal()
  return startSampleJob(
    {
      scope: accountId === null ? 'all' : 'account',
      account_id: accountId,
      period_id: null,
      period_label: null,
      component_id: null,
      component_name: null,
      component_item_id: null,
      from: addDays(today, -(FLOW_SETTINGS.backfill_days - 1)),
      to: today,
      started_at: now,
      requested_by: principal.user.id,
      requested_by_name: principal.user.display_name,
    },
    key,
    Date.now(),
    SAMPLE_JOB_MS,
  )
}

/**
 * 示例的刷新作品列表：账号不可用时同服务端回答 409；这个账号手上正有示例的批量拉取时排在它后面——示例里不等 90 秒，
 * 直接回答「转到后台」（202，任务本身），等那批拉完再做；否则马上做完（200）。
 */
function sampleRefresh(accountId: number): ListingsRefreshOutcome {
  requireSync()
  const account = accountById(accountId) ?? sampleNotFound('网易账号')
  if (!account.is_active) throw new ApiError(409, 'netease_unavailable', '网易账号已停用')
  if (account.session_state === 'none') throw new ApiError(409, 'netease_unavailable', '网易账号未登录')
  if (account.session_state === 'expired') {
    throw new ApiError(409, 'netease_unavailable', account.last_error || '网易登录已失效')
  }
  const running = sampleJobRunning(`listings:${accountId}`)
  if (running) {
    throw new ApiError(409, 'sync_running', `同一范围的拉取正在进行（${formatShortDateTime(running.started_at)} 开始），等它结束后再试`)
  }
  const { user } = samplePrincipal()
  const by = { id: user.id, name: user.display_name }
  const nowMs = Date.now()
  const busyUntil = sampleAccountBusyUntil(accountId, nowMs)
  if (busyUntil !== null) {
    return { kind: 'background', job: startSampleListingsJob(accountId, by, nowSeconds(), nowMs, busyUntil - nowMs + 2_000) }
  }
  return { kind: 'done', result: sampleListingsRefresh(accountId, by, nowSeconds()) }
}
