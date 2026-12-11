import type { Platform, UnixSeconds } from '@/types/common'
import type { ListingsFast, ListingsRefresh, SyncJob, SyncJobResult, SyncRun, SyncStateRow, SyncUnavailable } from '@/types/sync'

import { ACCOUNTS } from './accounts.ts'
import { COMPONENTS, platformNeverListed } from './components.ts'
import { withRecentDisputes } from './disputes.ts'
import { syncStateOf } from './flow.ts'
import { NOW } from './now.ts'

/*
 * 拉取（示例数据）。拉取状态由组件（fixtures/components）和它们的拉取状态（fixtures/flow 的 SYNC_STATES）
 * 拼成接口的样子，所以和组件页看到的一致：有成功的、连续失败的（旅行背包）、跳过拉取的（核心前置库、
 * 没有名字的电脑版免费作品）、网易上找不到的（旧版材质包）。拉取记录是虚构的最近几轮。
 */

const MINUTE = 60

/**
 * 此刻作品列表按 5 分钟加快刷新的账号（routes_sync.go 的 listings_fast）：账号 1 有上架项在等网易出结果（等到结果出来，until 为 null）；
 * 账号 2 平台 22 分钟前提审过，加快到提审后一小时。
 */
export function sampleListingsFast(): ListingsFast[] {
  return [
    { account_id: 1, every_minutes: 5, reasons: ['awaiting_result'], awaiting: 2, until: null },
    { account_id: 2, every_minutes: 5, reasons: ['recent_operation'], awaiting: 0, until: NOW + 38 * 60 },
  ]
}

/** GET /api/sync/states 的样子：每个「组件 × 平台」一行（含跳过拉取的），按组件 id、手机版在前。 */
export function buildSyncStates(): SyncStateRow[] {
  const order: Record<Platform, number> = { pe: 0, pc: 1 }
  return COMPONENTS.flatMap((c) =>
    c.platforms
      .toSorted((a, b) => order[a.platform] - order[b.platform])
      .map((p) => {
        const st = syncStateOf(c.id, p.platform)
        return withRecentDisputes({
          component_id: c.id,
          component_name: c.name,
          item_id: p.item_id,
          account_id: c.account_id,
          platform: p.platform,
          skip_sync: p.skip_sync,
          missing_since: p.missing_since,
          never_listed: platformNeverListed(c.id, p),
          last_attempt_at: st?.last_attempt_at ?? 0,
          last_success_at: st?.last_success_at ?? 0,
          last_error: st?.last_error ?? '',
          last_error_code: st?.last_error_code ?? '',
          failures: st?.failures ?? 0,
          next_due_at: st?.next_due_at ?? 0,
          synced_from: st?.synced_from ?? '',
          synced_to: st?.synced_to ?? '',
          // 从没拉过的：最近 62 天（不含今天）全缺
          covered_through: st?.covered_through ?? '',
          recent_missing_days: st?.recent_missing_days ?? 61,
          recent_disputed_days: 0,
        })
      }),
  )
}

type RunSeed = Omit<SyncRun, 'id' | 'requested_by_name' | 'requested_by_deleted' | 'job_id'> & Partial<Pick<SyncRun, 'requested_by_name' | 'requested_by_deleted' | 'job_id'>>

/** 系统做的（定时、回补、定时刷新作品列表）：没有发起人，也没有后台任务编号。 */
const SYSTEM_RUN = { requested_by: null, requested_by_name: null, requested_by_deleted: false, job_id: null } as const

/**
 * 最近的拉取记录，旧的在前（编号从小到大）；接口按新的在前返回。财务小周（用户 3）手动拉过一次，记录上带着她的名字和那次任务的编号；
 * 更早一次手动拉取的发起人账号后来删掉了（requested_by 为 null、requested_by_deleted 为真）。
 */
const RUN_SEEDS: readonly RunSeed[] = [
  { kind: 'backfill', account_id: 1, ...SYSTEM_RUN, started_at: NOW - 550 * MINUTE, finished_at: NOW - 548 * MINUTE, total: 3, succeeded: 3, failed: 0, error: '' },
  { kind: 'backfill', account_id: 2, ...SYSTEM_RUN, started_at: NOW - 550 * MINUTE, finished_at: NOW - 547 * MINUTE, total: 3, succeeded: 3, failed: 0, error: '' },
  { kind: 'backfill', account_id: 3, ...SYSTEM_RUN, started_at: NOW - 550 * MINUTE, finished_at: NOW - 549 * MINUTE, total: 3, succeeded: 3, failed: 0, error: '' },
  { kind: 'manual', account_id: 2, requested_by: null, requested_by_name: null, requested_by_deleted: true, job_id: '5ca1ab1e0000d1ed', started_at: NOW - 300 * MINUTE, finished_at: NOW - 299 * MINUTE, total: 3, succeeded: 3, failed: 0, error: '' },
  { kind: 'manual', account_id: 1, requested_by: 3, requested_by_name: '财务小周', job_id: 'c0ffee00000a11ce', started_at: NOW - 200 * MINUTE, finished_at: NOW - 199 * MINUTE, total: 3, succeeded: 3, failed: 0, error: '' },
  // 刷新作品列表的出错说明前面写着是哪个平台（7071b9b 起是「手机版：」「电脑版：」，原样显示）
  { kind: 'listings', account_id: 3, ...SYSTEM_RUN, started_at: NOW - 110 * MINUTE, finished_at: NOW - 110 * MINUTE, total: 2, succeeded: 1, failed: 1, error: '电脑版：网易作品列表不完整：网易说有 5 件，只拿到 3 件' },
  { kind: 'schedule', account_id: 2, ...SYSTEM_RUN, started_at: NOW - 90 * MINUTE, finished_at: NOW - 89 * MINUTE, total: 3, succeeded: 3, failed: 0, error: '' },
  { kind: 'schedule', account_id: 2, ...SYSTEM_RUN, started_at: NOW - 60 * MINUTE, finished_at: NOW - 59 * MINUTE, total: 3, succeeded: 2, failed: 1, error: '连接网易开发者平台失败：请求超时' },
  { kind: 'schedule', account_id: 1, ...SYSTEM_RUN, started_at: NOW - 40 * MINUTE, finished_at: NOW - 40 * MINUTE, total: 3, succeeded: 3, failed: 0, error: '' },
  { kind: 'schedule', account_id: 2, ...SYSTEM_RUN, started_at: NOW - 30 * MINUTE, finished_at: NOW - 29 * MINUTE, total: 3, succeeded: 2, failed: 1, error: '连接网易开发者平台失败：请求超时' },
  { kind: 'schedule', account_id: 2, ...SYSTEM_RUN, started_at: NOW - 20 * MINUTE, finished_at: NOW - 20 * MINUTE, total: 3, succeeded: 0, failed: 0, error: '自动重新登录失败：网易要求安全验证' },
  { kind: 'schedule', account_id: 1, ...SYSTEM_RUN, started_at: NOW - 10 * MINUTE, finished_at: NOW - 10 * MINUTE, total: 2, succeeded: 2, failed: 0, error: '' },
  { kind: 'schedule', account_id: 1, ...SYSTEM_RUN, started_at: NOW, finished_at: NOW, total: 3, succeeded: 3, failed: 0, error: '' },
]

const runs: SyncRun[] = RUN_SEEDS.map((seed, index) => ({ id: index + 1, requested_by_name: null, requested_by_deleted: false, job_id: null, ...seed }))

/** 最近的拉取记录，新的在前，最多 limit 条（与 flow.Store.RecentRuns 一致）。 */
export function recentRuns(limit: number): SyncRun[] {
  return runs.toSorted((a, b) => b.id - a.id).slice(0, limit)
}

/** 删账号（迁移 0027）：他发起的拉取记录 requested_by 置空，标上 requested_by_deleted。 */
export function markRunRequesterDeleted(userId: number): void {
  for (const r of runs) {
    if (r.requested_by === userId) Object.assign(r, { requested_by: null, requested_by_name: null, requested_by_deleted: true })
  }
}

function addRun(seed: RunSeed): number {
  const id = (runs.at(-1)?.id ?? 0) + 1
  runs.push({ id, requested_by_name: null, requested_by_deleted: false, job_id: null, ...seed })
  return id
}

// ───────────────────────── 后台任务（示例） ─────────────────────────

/*
 * 示例数据里的「现在」是固定的，所以示例任务按真实时间计时：发起后几秒结束，结束时补上拉取记录、记下结果摘要
 * （与 GET /api/sync/jobs/{id} 的 result 同一个样子）。只在开发服务器的示例身份下用。
 */

type SampleJob = { job: SyncJob; key: string; endsAtMs: number; finish: () => SyncJobResult }

let sampleJobs: SampleJob[] = []
/** 结束了的示例任务，按编号（刷新页面就没了，同服务重启后查不到）。 */
const finishedJobs = new Map<string, SyncJob>()
let jobSerial = 0

/** 把到时间的示例任务收尾（补拉取记录、记下结果），返回还在跑的。 */
export function runningSampleJobs(nowMs: number): SyncJob[] {
  const done = sampleJobs.filter((j) => j.endsAtMs <= nowMs)
  for (const j of done) {
    const result = j.finish()
    finishedJobs.set(j.job.id, { ...j.job, status: 'finished', finished_at: j.job.started_at, result })
  }
  sampleJobs = sampleJobs.filter((j) => j.endsAtMs > nowMs)
  return sampleJobs.map((j) => j.job)
}

/** 按编号查一个示例任务：还在跑的，或者结束了的（带结果）；没有时 undefined。 */
export function sampleJobById(id: string, nowMs: number): SyncJob | undefined {
  return runningSampleJobs(nowMs).find((j) => j.id === id) ?? finishedJobs.get(id)
}

/** 发起示例任务时调用方给的部分（编号、状态、结果由这里填）。 */
export type NewSampleJob = Omit<SyncJob, 'id' | 'status' | 'finished_at' | 'result'>

/** 同一范围正在跑的示例任务。 */
export function sampleJobRunning(key: string): SyncJob | undefined {
  return sampleJobs.find((j) => j.key === key)?.job
}

/**
 * 这个网易账号手上正在跑的示例拉取什么时候结束（真实时间，毫秒）：全部、这个账号、结算期的批量拉取都算；没有时为 null。
 * 立即拉取一个组件、刷新作品列表撞上它时要排队，示例里借它演示「等不及，转到后台」（202）。
 */
export function sampleAccountBusyUntil(accountId: number, nowMs: number): number | null {
  const busy = sampleJobs.filter(
    (j) => j.endsAtMs > nowMs && (j.job.scope === 'all' || j.job.scope === 'period' || j.job.account_id === accountId),
  )
  return busy.length > 0 ? Math.max(...busy.map((j) => j.endsAtMs)) : null
}

function newJobId(): string {
  jobSerial++
  return jobSerial.toString(16).padStart(16, '0')
}

/**
 * 发起一个示例任务，结束时由 finish 补拉取记录、给出结果摘要（立即拉取一个组件、刷新作品列表转到后台时用）。
 * 按真实时间 durationMs 之后结束。返回任务本身（202 的响应体）。
 */
export function startCustomSampleJob(
  fields: NewSampleJob,
  key: string,
  nowMs: number,
  durationMs: number,
  finish: (job: SyncJob) => SyncJobResult,
): SyncJob {
  const job: SyncJob = { ...fields, id: newJobId(), status: 'running', finished_at: null, result: null }
  sampleJobs.push({ job, key, endsAtMs: nowMs + durationMs, finish: () => finish(job) })
  return job
}

/**
 * 发起一批示例拉取（全部、某个账号，或者一个结算期的日期范围）：startedAt 是示例时刻，按真实时间 durationMs 之后结束。
 * 结束时每个启用、会话正常的账号记一条成功的手动拉取；会话不正常的记一条「账号不可用」（不算失败，结果里写进 unavailable）。
 * 拉取记录带着发起人的名字和这个任务的编号。
 * onFinish 在补完拉取记录之后调用，拿到的是这个任务的结果摘要（结算期的示例数据借它补上没拉全的日子、照着它记一条本期记录）。
 * 返回任务本身（202 的响应体）。
 */
export function startSampleJob(
  fields: NewSampleJob,
  key: string,
  nowMs: number,
  durationMs: number,
  onFinish?: (result: SyncJobResult) => void,
): SyncJob {
  const job: SyncJob = { ...fields, id: newJobId(), status: 'running', finished_at: null, result: null }
  const states = buildSyncStates()
  const finish = (): SyncJobResult => {
    const result: SyncJobResult = { total: 0, succeeded: 0, failed: 0, skipped: 0, unavailable: [], errors: [], aborted: false, error: '', error_code: '', run_ids: [], listings: null }
    for (const account of ACCOUNTS) {
      if (!account.is_active) continue
      if (job.account_id !== null && account.id !== job.account_id) continue
      const pullable = states.filter((s) => s.account_id === account.id && !s.skip_sync && s.missing_since === null)
      if (pullable.length === 0) continue
      const usable = account.session_state === 'ok'
      const failed = usable ? pullable.filter((s) => s.failures > 0).length : 0
      const reason =
        account.session_state === 'none'
          ? '网易账号未登录'
          : account.last_error || '网易登录已失效'
      const runId = addRun({
        kind: 'manual',
        account_id: account.id,
        requested_by: job.requested_by,
        requested_by_name: job.requested_by_name,
        job_id: job.id,
        started_at: job.started_at,
        finished_at: job.started_at,
        total: pullable.length,
        succeeded: usable ? pullable.length - failed : 0,
        failed,
        error: usable ? (failed > 0 ? '连接网易开发者平台失败：请求超时' : '') : reason,
      })
      result.run_ids.push(runId)
      result.total += pullable.length
      if (usable) {
        result.succeeded += pullable.length - failed
        result.failed += failed
        if (failed > 0) result.errors.push('连接网易开发者平台失败：请求超时')
      } else {
        const unavailable: SyncUnavailable = { account_id: account.id, account_label: account.label, reason, skipped: pullable.length }
        result.unavailable.push(unavailable)
        result.errors.push(reason)
      }
    }
    result.skipped = Math.max(0, result.total - result.succeeded - result.failed)
    onFinish?.(result)
    return result
  }
  sampleJobs.push({ job, key, endsAtMs: nowMs + durationMs, finish })
  return job
}

type Requester = { id: number; name: string }

/** 刷新作品列表的数字（两个平台合计）：账号 2 有一件电脑版作品没对上关联、账号 3 有一件这次没看到（还没记消失），用来演示那两句。 */
function listingsCounts(accountId: number): Omit<ListingsRefresh, 'done'> {
  return { new_components: 0, added: 0, updated: 4, renamed: 0, missing: 0, unseen: accountId === 3 ? 1 : 0, mismatched: accountId === 2 ? 1 : 0 }
}

/** 记一条刷新作品列表的拉取记录（两个平台都读到了），带着发起人和任务编号。返回记录的编号。 */
function recordListingsRun(accountId: number, by: Requester, at: UnixSeconds, jobId: string): number {
  return addRun({
    kind: 'listings',
    account_id: accountId,
    requested_by: by.id,
    requested_by_name: by.name,
    job_id: jobId,
    started_at: at,
    finished_at: at,
    total: 2,
    succeeded: 2,
    failed: 0,
    error: '',
  })
}

/** 示例的「刷新作品列表」做完了的结果（200）。做完了再回答的也是在一个任务里做的，拉取记录照样带着任务编号。 */
export function sampleListingsRefresh(accountId: number, by: Requester, at: UnixSeconds): ListingsRefresh {
  recordListingsRun(accountId, by, at, newJobId())
  return { done: true, ...listingsCounts(accountId) }
}

/** 刷新作品列表转到后台的示例任务（202）：结束时记一条刷新作品列表的拉取记录，结果里带两个平台合计的数字。 */
export function startSampleListingsJob(accountId: number, by: Requester, at: UnixSeconds, nowMs: number, durationMs: number): SyncJob {
  return startCustomSampleJob(
    {
      scope: 'listings',
      account_id: accountId,
      period_id: null,
      period_label: null,
      component_id: null,
      component_name: null,
      component_item_id: null,
      from: '',
      to: '',
      started_at: at,
      requested_by: by.id,
      requested_by_name: by.name,
    },
    `listings:${accountId}`,
    nowMs,
    durationMs,
    (job) => ({
      total: 2,
      succeeded: 2,
      failed: 0,
      skipped: 0,
      unavailable: [],
      errors: [],
      aborted: false,
      error: '',
      error_code: '',
      run_ids: [recordListingsRun(accountId, by, at, job.id)],
      listings: listingsCounts(accountId),
    }),
  )
}

/**
 * 立即拉取一个组件转到后台的示例任务（202）：结束时这个组件要拉的平台各记一次成功（recordSuccess 由调用方给，改组件的拉取状态），
 * 再记一条手动拉取的记录。
 */
export function startSampleComponentJob(
  fields: Pick<SyncJob, 'account_id' | 'component_id' | 'component_name' | 'component_item_id' | 'from' | 'to' | 'started_at'>,
  by: Requester,
  nowMs: number,
  durationMs: number,
  recordSuccess: () => number,
): SyncJob {
  return startCustomSampleJob(
    { ...fields, scope: 'component', period_id: null, period_label: null, requested_by: by.id, requested_by_name: by.name },
    `component:${fields.component_id ?? 0}`,
    nowMs,
    durationMs,
    (job) => {
      const total = recordSuccess()
      const runId = addRun({
        kind: 'manual',
        account_id: job.account_id,
        requested_by: by.id,
        requested_by_name: by.name,
        job_id: job.id,
        started_at: job.started_at,
        finished_at: job.started_at,
        total,
        succeeded: total,
        failed: 0,
        error: '',
      })
      return { total, succeeded: total, failed: 0, skipped: 0, unavailable: [], errors: [], aborted: false, error: '', error_code: '', run_ids: [runId], listings: null }
    },
  )
}
