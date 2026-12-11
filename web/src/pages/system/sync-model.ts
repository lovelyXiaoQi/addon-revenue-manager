/*
 * 拉取计划页里不涉及 React 的部分：后台任务的轮询与结束判断、任务和拉取记录的文字、结束后的结果、
 * 拉取状态的筛选排序和文案、拉取设置表单的解析与服务端错误的落点。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { UnixSeconds } from '@/types/common'
import type { NeteaseAccount } from '@/types/system'
import type { ListingsFast, ListingsRefresh, SyncJob, SyncJobResult, SyncRun, SyncRunKind, SyncSettings, SyncStateRow } from '@/types/sync'

import { dayOf } from '../../lib/bjtime.ts'
import { DELETED_ACCOUNT } from '../../lib/deleted.ts'
import { formatDateTime, formatMonthDay, formatStamp } from '../../lib/format.ts'

/** 与 components/app/status-tag 的 tone 相同（这里不能引用 .tsx）。 */
export type Tone = 'neutral' | 'ok' | 'warn' | 'bad'

/**
 * 服务端被打断的拉取记录的说明（internal/flow 的 abortedMessage）。服务重启时收掉上次没收尾的记录写的是「已中止：服务重启」
 * （2026-12 之前写的是「已中止：服务重启时这次拉取还没有结束」，库里还留着），都以它开头，按前缀认。
 */
export const ABORTED_MESSAGE = '已中止'

const isAborted = (error: string) => error.startsWith(ABORTED_MESSAGE)

// ───────────────────────── 后台任务 ─────────────────────────

/** 有任务在跑时，多久问一次任务、拉取记录和拉取状态。 */
export const JOB_POLL_MS = 3_000

/** 有没有任务在跑：有才定时刷新；没有就不问（打开页面、切回标签页时照常问一次）。 */
export function shouldPoll(jobs: readonly SyncJob[] | undefined): boolean {
  return (jobs?.length ?? 0) > 0
}

/**
 * 上一次还在、这一次不在了的任务：它们结束了（按任务编号认）。结束的任务按编号查得到结果
 * （GET /api/sync/jobs/{id}），服务重启过就查不到。
 */
export function finishedJobs(before: readonly SyncJob[], after: readonly SyncJob[]): SyncJob[] {
  const still = new Set(after.map((job) => job.id))
  return before.filter((job) => !still.has(job.id))
}

/** 这个任务写下的拉取记录：记录上带着任务编号（定时的、每日回补的没有）。 */
export function runsOfJob(job: Pick<SyncJob, 'id'>, runs: readonly SyncRun[]): SyncRun[] {
  return runs.filter((r) => r.job_id === job.id)
}

export type RunsSummary = {
  /** 已经结束的记录条数（一个账号一条）。 */
  finished: number
  /** 还在跑的记录条数。 */
  running: number
  /** 以下只算已经结束的。 */
  total: number
  succeeded: number
  failed: number
  /** 没拉的：账号不可用、被中止时剩下的。 */
  skipped: number
  /** 各条记录的错误（不含「已中止」），去重。 */
  errors: string[]
  aborted: boolean
}

export function summarizeRuns(runs: readonly SyncRun[]): RunsSummary {
  const s: RunsSummary = { finished: 0, running: 0, total: 0, succeeded: 0, failed: 0, skipped: 0, errors: [], aborted: false }
  for (const r of runs) {
    if (r.finished_at === null) {
      s.running++
      continue
    }
    s.finished++
    s.total += r.total
    s.succeeded += r.succeeded
    s.failed += r.failed
    s.skipped += Math.max(0, r.total - r.succeeded - r.failed)
    if (isAborted(r.error)) s.aborted = true
    else if (r.error && !s.errors.includes(r.error)) s.errors.push(r.error)
  }
  return s
}

/** 给任务、记录起名字用：账号名、组件名（拿不到时给 undefined，由这里退回编号）。 */
export type Names = {
  account: (id: number) => string
  component: (id: number) => string | undefined
}

/**
 * 任务的范围：「全部组件」「账号 2 下的组件」「账号 2 的作品列表」「2026-11 结算期的日期范围」「组件「齿轮工坊」」。
 * 结算期、组件的名字任务里就带着（发起时的），没有时再按编号去找。
 */
export function jobScopeText(job: SyncJob, names: Names): string {
  switch (job.scope) {
    case 'all':
      return '全部组件'
    case 'account':
      return `${names.account(job.account_id ?? 0)} 下的组件`
    case 'period':
      return job.period_label ? `${job.period_label} 结算期的日期范围` : `结算期（编号 ${job.period_id ?? '—'}）的日期范围`
    case 'component': {
      const id = job.component_id ?? 0
      const name = job.component_name || job.component_item_id || names.component(id) || `#${id}`
      return `组件「${name}」`
    }
    case 'listings':
      return `${names.account(job.account_id ?? 0)} 的作品列表`
  }
}

/** 拉哪段日期的流水；刷新作品列表没有日期，返回空字符串。 */
export function jobRangeText(job: Pick<SyncJob, 'from' | 'to'>): string {
  if (!job.from || !job.to) return ''
  return `${formatMonthDay(job.from)} 至 ${formatMonthDay(job.to)} 的流水`
}

/** 已经进行了多久：「不到 1 分钟」「3 分钟」「1 小时 5 分钟」。 */
export function elapsedText(startedAt: UnixSeconds, now: UnixSeconds): string {
  const minutes = Math.floor(Math.max(0, now - startedAt) / 60)
  if (minutes < 1) return '不到 1 分钟'
  if (minutes < 60) return `${minutes} 分钟`
  const h = Math.floor(minutes / 60)
  const m = minutes % 60
  return m === 0 ? `${h} 小时` : `${h} 小时 ${m} 分钟`
}

function countsText(s: RunsSummary): string {
  const parts = [`成功 ${s.succeeded} 个`, `失败 ${s.failed} 个`]
  if (s.skipped > 0) parts.push(`${s.skipped} 个没拉`)
  return parts.join('，')
}

/** 任务还在跑时的进度一句话（按已经写下的拉取记录）。 */
export function jobProgressText(job: SyncJob, s: RunsSummary): string {
  if (s.finished === 0 && s.running === 0) return '等待中'
  if (job.scope === 'listings') return s.running > 0 ? '正在读取作品列表…' : '收尾中'
  const done = s.finished > 0 ? `已拉完 ${s.finished} 个账号（${countsText(s)}）` : ''
  const going = s.running > 0 ? `${s.running} 个账号正在拉` : ''
  return [done, going].filter(Boolean).join('；')
}

/** 任务结束了、却按编号查不到结果（只在内存里留 24 小时，服务重启过就没了）时的说法。 */
export const NO_JOB_RESULT = '无结果摘要'

/** 刷新作品列表的数字（两个平台合计）。 */
export type ListingsCounts = Omit<ListingsRefresh, 'done'>

/** 网易给的作品列表不完整（internal/flow 的 errListIncomplete）的错误代号：接口出错时的 code、任务结果里的 error_code。 */
export const LIST_INCOMPLETE_CODE = 'netease_list_incomplete'

/**
 * 刷新作品列表的结果，分成几种给人看：
 * - done：做完了（数字见 listingsCountsOf）；
 * - partial：网易给的列表不完整（error_code netease_list_incomplete）：拿到的已经更新，没拿到的这次不标消失；
 * - unavailable：网易账号不可用（没登录、会话失效），没拉——和一批拉取时的口径一样，不算出错；
 * - failed：没刷新（网易出错、服务器内部错误、被打断……），原因原样写；
 * - unknown：结束了但查不到结果（服务重启过）。
 */
export type ListingsNote =
  | { kind: 'done'; counts: ListingsCounts }
  | { kind: 'partial'; message: string; counts: ListingsCounts | null }
  | { kind: 'unavailable'; account: string; reason: string }
  | { kind: 'failed'; message: string }
  | { kind: 'unknown' }

/** 刷新作品列表转到后台以后，按任务编号查到的结果 → 给人看的样子（查不到时 result 为 null）。按 error_code 分，不看说明的文字。 */
export function listingsNoteOf(result: SyncJobResult | null): ListingsNote {
  if (!result) return { kind: 'unknown' }
  if (result.error) {
    return result.error_code === LIST_INCOMPLETE_CODE
      ? { kind: 'partial', message: result.error, counts: result.listings }
      : { kind: 'failed', message: result.error }
  }
  const unavailable = result.unavailable[0]
  if (unavailable) {
    return { kind: 'unavailable', account: unavailable.account_label || `账号 #${unavailable.account_id}`, reason: unavailable.reason }
  }
  if (result.aborted) return { kind: 'failed', message: '已中止（服务退出）' }
  if (result.listings) return { kind: 'done', counts: result.listings }
  return { kind: 'unknown' }
}

/** 结果里的一个数（成功 n、失败 n、未拉 n、新组件 n……），界面上是一个徽标。 */
export type ResultCount = { tone: Tone; text: string }

/**
 * 一个拉取任务结束后的结果，紧凑地给人看：counts 是几个数（徽标），lines 是要原样列出的几行
 * （不可用的账号：账号名 + 原因原文；失败的原因；整个任务出错的说明）。按编号查不到结果（服务重启过）时 job 为 null。
 */
export type JobSummary = { tone: Tone; counts: ResultCount[]; lines: string[] }

/** 刷新作品列表的数字：新组件 n · 新上架 n · 更新 n（改名、消失、这次没看到、未关联有才说）。 */
export function listingsCountsOf(c: ListingsCounts): ResultCount[] {
  const out: ResultCount[] = [
    { tone: c.new_components > 0 ? 'ok' : 'neutral', text: `新组件 ${c.new_components}` },
    { tone: 'neutral', text: `新上架 ${c.added}` },
    { tone: 'neutral', text: `更新 ${c.updated}` },
  ]
  if (c.renamed > 0) out.push({ tone: 'neutral', text: `改名 ${c.renamed}` })
  if (c.missing > 0) out.push({ tone: 'warn', text: `消失 ${c.missing}` })
  if (c.unseen > 0) out.push({ tone: 'neutral', text: `未看到 ${c.unseen}` })
  if (c.mismatched > 0) out.push({ tone: 'warn', text: `未关联 ${c.mismatched}` })
  return out
}

export function jobSummary(job: Pick<SyncJob, 'scope' | 'result'> | null): JobSummary {
  const result = job?.result ?? null
  if (!job || !result) return { tone: 'neutral', counts: [], lines: [NO_JOB_RESULT] }
  if (job.scope === 'listings') {
    const note = listingsNoteOf(result)
    switch (note.kind) {
      case 'done':
        return { tone: note.counts.mismatched > 0 ? 'warn' : 'ok', counts: listingsCountsOf(note.counts), lines: [] }
      case 'partial':
        return { tone: 'warn', counts: note.counts ? listingsCountsOf(note.counts) : [], lines: [note.message] }
      case 'unavailable':
        return { tone: 'warn', counts: [{ tone: 'warn', text: '未拉' }], lines: [`${note.account} 不可用：${note.reason}`] }
      case 'failed':
        return { tone: 'bad', counts: [{ tone: 'bad', text: '失败' }], lines: [note.message] }
      case 'unknown':
        return { tone: 'neutral', counts: [], lines: [NO_JOB_RESULT] }
    }
  }
  if (result.error) return { tone: 'bad', counts: [{ tone: 'bad', text: '出错' }], lines: [result.error] }
  if (result.total === 0) return { tone: 'neutral', counts: [{ tone: 'neutral', text: '没有要拉的' }], lines: [] }
  const counts: ResultCount[] = [
    { tone: 'ok', text: `成功 ${result.succeeded}` },
    { tone: result.failed > 0 ? 'bad' : 'neutral', text: `失败 ${result.failed}` },
  ]
  if (result.skipped > 0) counts.push({ tone: 'warn', text: `未拉 ${result.skipped}` })
  if (result.aborted) counts.push({ tone: 'warn', text: '已中止' })
  const lines = result.unavailable.map((u) => `${u.account_label || `账号 #${u.account_id}`} 不可用：${u.reason}`)
  const unavailable = new Set(result.unavailable.map((u) => u.reason))
  lines.push(...result.errors.filter((e) => !unavailable.has(e)))
  const tone: Tone = result.failed > 0 || result.skipped > 0 || result.aborted ? (result.succeeded > 0 ? 'warn' : 'bad') : 'ok'
  return { tone, counts, lines }
}

/** 一行写完（轻提示用）：「成功 6 · 失败 1 · 未拉 1；账号 2 不可用：……」。 */
export function jobOutcome(job: Pick<SyncJob, 'scope' | 'result'> | null): { tone: Tone; description: string } {
  const s = jobSummary(job)
  const head = s.counts.map((c) => c.text).join(' · ')
  return { tone: s.tone, description: [head, ...s.lines].filter(Boolean).join('；') }
}

// ───────────────────────── 拉取记录 ─────────────────────────

const RUN_KIND: Record<SyncRunKind, string> = {
  schedule: '定时拉取',
  backfill: '每日回补',
  manual: '手动拉取',
  listings: '刷新作品列表',
}

export function runKindLabel(kind: SyncRunKind): string {
  return RUN_KIND[kind]
}

/**
 * 谁发起的：系统、你、发起人现在的显示名（记录里带着）。requested_by 为 null 时看 requested_by_deleted：发起人的账号已删除写
 * 「已删除的账号」，否则是系统发起的。
 */
export function runRequester(run: Pick<SyncRun, 'requested_by' | 'requested_by_name' | 'requested_by_deleted'>, meId: number): string {
  if (run.requested_by === null) return run.requested_by_deleted ? DELETED_ACCOUNT : '系统'
  if (run.requested_by === meId) return '你'
  return run.requested_by_name || `用户 #${run.requested_by}`
}

/** 一条记录的结果标签：进行中、已中止、账号不可用、成功 / 失败几个。 */
export function runOutcome(run: SyncRun): { tone: Tone; label: string } {
  if (run.finished_at === null) return { tone: 'neutral', label: '进行中' }
  if (isAborted(run.error)) return { tone: 'warn', label: '已中止' }
  if (run.kind === 'listings') {
    return run.failed > 0 ? { tone: 'bad', label: `${run.failed} 个平台失败` } : { tone: 'ok', label: `读了 ${run.total} 个平台` }
  }
  if (run.total === 0) return { tone: 'neutral', label: '没有要拉的' }
  const skipped = Math.max(0, run.total - run.succeeded - run.failed)
  if (run.succeeded === 0 && run.failed === 0 && skipped > 0) return { tone: 'bad', label: '账号不可用，没拉' }
  if (run.failed > 0) return { tone: 'bad', label: `失败 ${run.failed} / ${run.total}` }
  if (skipped > 0) return { tone: 'warn', label: `成功 ${run.succeeded}，没拉 ${skipped}` }
  return { tone: 'ok', label: `成功 ${run.succeeded} / ${run.total}` }
}

/** 用了多久：「不到 1 秒」「12 秒」「3 分 5 秒」；还在跑的从开始算到现在。 */
export function runDuration(run: Pick<SyncRun, 'started_at' | 'finished_at'>, now: UnixSeconds): string {
  const seconds = Math.max(0, (run.finished_at ?? now) - run.started_at)
  if (seconds < 1) return '不到 1 秒'
  if (seconds < 60) return `${seconds} 秒`
  const m = Math.floor(seconds / 60)
  const s = seconds % 60
  return s === 0 ? `${m} 分钟` : `${m} 分 ${s} 秒`
}

// ───────────────────────── 拉取状态 ─────────────────────────

/** 拉取状态先画这么多行，多的点「再显示」。 */
export const STATES_PAGE = 100

/** 正在连续失败、还在拉取的一行（跳过拉取的、网易上找不到的不算）。 */
export function isFailingRow(row: Pick<SyncStateRow, 'skip_sync' | 'missing_since' | 'failures'>, unlisted = false): boolean {
  return !unlisted && !row.skip_sync && row.missing_since === null && row.failures > 0
}

/** 这个「组件 × 平台」从未上架（拉取状态的行自带 never_listed，由页面传进来）；不知道时当成上过架。 */
export type IsUnlisted = (row: Pick<SyncStateRow, 'component_id' | 'platform' | 'never_listed'>) => boolean

const NEVER: IsUnlisted = () => false

export type StateFilter = {
  /** 只看这个网易账号；null = 全部。 */
  account: number | null
  /** 只看失败的。 */
  failing: boolean
  /** 搜索：组件名或这个平台的作品 ID。 */
  q: string
}

/** 地址栏里的筛选：?account=2&failing=1&q=…（网易账号页的「拉取状态」链接带着 account 过来）。 */
export function readStateFilter(params: URLSearchParams): StateFilter {
  const account = Number(params.get('account'))
  return {
    account: Number.isSafeInteger(account) && account > 0 ? account : null,
    failing: params.get('failing') === '1',
    q: params.get('q') ?? '',
  }
}

/** 把筛选写回地址栏（其余参数原样保留，默认值不写）。 */
export function writeStateFilter(params: URLSearchParams, f: StateFilter): URLSearchParams {
  const next = new URLSearchParams(params)
  if (f.account !== null) next.set('account', String(f.account))
  else next.delete('account')
  if (f.failing) next.set('failing', '1')
  else next.delete('failing')
  if (f.q.trim()) next.set('q', f.q)
  else next.delete('q')
  return next
}

/** 全角数字换成半角、去掉空白（复制来的作品 ID 常带空格），比较时不分大小写。 */
function normalize(q: string): string {
  return q
    .replace(/[０-９]/g, (d) => String.fromCharCode(d.charCodeAt(0) - 0xfee0))
    .replace(/\s+/g, '')
    .toLowerCase()
}

export function filterStates(rows: readonly SyncStateRow[], f: StateFilter, isUnlisted: IsUnlisted = NEVER): SyncStateRow[] {
  const q = normalize(f.q)
  return rows.filter((r) => {
    if (f.account !== null && r.account_id !== f.account) return false
    if (f.failing && !isFailingRow(r, isUnlisted(r))) return false
    if (q === '') return true
    return r.component_name.toLowerCase().replace(/\s+/g, '').includes(q) || r.item_id.includes(q)
  })
}

/** 失败的排在前面（连续失败次数多的更前），其余按组件、手机版在前（接口的顺序）。从未上架的不算失败。 */
export function sortStates(rows: readonly SyncStateRow[], isUnlisted: IsUnlisted = NEVER): SyncStateRow[] {
  const platformOrder = { pe: 0, pc: 1 } as const
  return rows.toSorted((a, b) => {
    const fa = isFailingRow(a, isUnlisted(a)) ? a.failures : 0
    const fb = isFailingRow(b, isUnlisted(b)) ? b.failures : 0
    return fb - fa || a.component_id - b.component_id || platformOrder[a.platform] - platformOrder[b.platform]
  })
}

/**
 * 一行的状态：标签和（失败、找不到时）完整的原因。从未上架的（unlisted）只标「未上架」：
 * 没有流水是应该的，不显示成失败或「还没拉取过」。
 */
export function stateStatus(row: SyncStateRow, unlisted = false): { tone: Tone; label: string; reason: string } {
  if (row.skip_sync) return { tone: 'neutral', label: '跳过拉取', reason: '' }
  if (row.missing_since !== null) return { tone: 'warn', label: '作品已消失', reason: `消失于 ${formatDateTime(row.missing_since)}` }
  if (unlisted) return { tone: 'neutral', label: '未上架', reason: '' }
  if (row.last_attempt_at === 0) return { tone: 'neutral', label: '从未拉取', reason: '' }
  if (row.failures > 0) {
    return { tone: 'bad', label: row.failures > 1 ? `连续失败 ${row.failures} 次` : '失败 1 次', reason: row.last_error }
  }
  return { tone: 'ok', label: '成功', reason: '' }
}

/** 「下次拉取」：跳过、找不到的不再拉；账号停用、取数暂停（身份不符）、不正常时定时拉取不碰它；定时拉取关了只能手动。 */
export function nextPullText(
  row: SyncStateRow,
  ctx: { enabled: boolean; account?: Pick<NeteaseAccount, 'is_active' | 'session_state'> & Partial<Pick<NeteaseAccount, 'identity_blocked'>> },
  now: UnixSeconds,
): string {
  if (row.skip_sync) return '不拉取'
  if (row.missing_since !== null) return '不再拉取'
  const account = ctx.account
  if (account && !account.is_active) return '不拉取（账号已停用）'
  if (account?.identity_blocked) return '暂停（身份不符）'
  if (account?.session_state === 'none') return '暂停（账号无凭据）'
  if (account?.session_state === 'expired') return '暂停（账号登录失效）'
  if (account?.session_state === 'error') return '暂停（账号检查失败）'
  if (!ctx.enabled) return '定时拉取已停用'
  if (row.next_due_at === 0 || row.next_due_at <= now) return '排队中'
  const at = formatStamp(row.next_due_at, now)
  return row.failures > 0 ? `${at}（重试）` : at
}

/**
 * 「已拉全到」：最近 62 天里从第一天起连续拉全到哪天（covered_through），之后还有没拉全的日子时说缺几天（recent_missing_days，
 * 不含今天）。不看 synced_from、synced_to：它们只说拉过的范围，会把中间没拉全的日子藏起来。
 * 第一天就没拉全时只说缺几天；有缺口时语气是 warn（调度器会自己补，一直补不上的才要人管）。
 */
export function coverageText(
  c: Pick<SyncStateRow, 'covered_through' | 'recent_missing_days'>,
  now: UnixSeconds,
): { tone: Tone; text: string } {
  const today = dayOf(now)
  const day = (d: string) => (d === today ? '今天' : d.slice(0, 4) === today.slice(0, 4) ? formatMonthDay(d) : d)
  const missing = c.recent_missing_days
  if (c.covered_through === '') return { tone: 'warn', text: missing > 0 ? `最近 62 天缺 ${missing} 天` : '还没有拉全的日子' }
  if (missing === 0) return { tone: 'neutral', text: `拉全到${day(c.covered_through) === '今天' ? '今天' : ` ${day(c.covered_through)}`}` }
  return { tone: 'warn', text: `拉全到 ${day(c.covered_through)}，之后缺 ${missing} 天` }
}

// ───────────────────────── 拉取设置 ─────────────────────────

export type SettingsField = 'default_interval_minutes' | 'backfill_days' | 'backfill_hour' | 'listings_refresh_minutes'

/**
 * 表单里的四个数字框（定时拉取的开关单独放）：名字、框尾的单位、标签括号里写的（单位或时区）、范围（与服务端相同，
 * 只用作框的 min/max；超出时以服务端的说明为准，写在框下面）。
 */
export const SETTINGS_FIELDS: readonly { field: SettingsField; label: string; unit: string; note: string; min: number; max: number }[] = [
  { field: 'default_interval_minutes', label: '默认拉取间隔', unit: '分钟', note: '分钟', min: 5, max: 1440 },
  { field: 'backfill_days', label: '每日回补天数', unit: '天', note: '天', min: 1, max: 120 },
  { field: 'backfill_hour', label: '每日回补时间', unit: '时', note: '北京时间', min: 0, max: 23 },
  { field: 'listings_refresh_minutes', label: '作品列表刷新间隔', unit: '分钟', note: '分钟', min: 10, max: 1440 },
]

export type SettingsForm = Record<SettingsField, string> & { enabled: boolean }

export function settingsToForm(s: SyncSettings): SettingsForm {
  return {
    enabled: s.enabled,
    default_interval_minutes: String(s.default_interval_minutes),
    backfill_days: String(s.backfill_days),
    backfill_hour: String(s.backfill_hour),
    listings_refresh_minutes: String(s.listings_refresh_minutes),
  }
}

export type ParsedSettings = { ok: true; settings: SyncSettings } | { ok: false; field: SettingsField; message: string }

/**
 * 把表单变成要提交的设置。这里只查「是不是整数」（接口要整数）；范围由服务端检查，
 * 不合法时把服务端的说明写在对应的框下面（settingsErrorField）。
 */
export function parseSettingsForm(form: SettingsForm): ParsedSettings {
  const settings: SyncSettings = {
    enabled: form.enabled,
    default_interval_minutes: 0,
    backfill_days: 0,
    backfill_hour: 0,
    listings_refresh_minutes: 0,
  }
  for (const { field, label } of SETTINGS_FIELDS) {
    const text = form[field]
      .trim()
      .replace(/[０-９]/g, (d) => String.fromCharCode(d.charCodeAt(0) - 0xfee0))
    if (text === '') return { ok: false, field, message: `请填写${label}` }
    if (!/^\d+$/.test(text)) return { ok: false, field, message: `${label}要填整数` }
    if (text.length > 6) return { ok: false, field, message: `${label}太大了` }
    settings[field] = Number(text)
  }
  return { ok: true, settings }
}

/** PUT 的请求体：只带这五项（回答里的 listings_fast 等不发回去）。 */
export function settingsBody(s: SyncSettings): SyncSettings {
  return {
    enabled: s.enabled,
    default_interval_minutes: s.default_interval_minutes,
    backfill_days: s.backfill_days,
    backfill_hour: s.backfill_hour,
    listings_refresh_minutes: s.listings_refresh_minutes,
  }
}

const FAST_REASON: Record<string, string> = {
  recent_operation: '平台刚提审或申请自测',
  recent_apply_review: '网易上刚提审',
}

/**
 * 此刻按 5 分钟刷新作品列表的一个账号，写成一行短词：「账号 1 · 5 分钟 · 2 件等结果」「账号 2 · 5 分钟 · 平台刚提审或申请自测 · 至 13:48」。
 * 原因按后端给的顺序，不认识的原样；until 为 null 时（等到结果出来）不写。
 */
export function listingsFastText(f: ListingsFast, accountLabel: (id: number) => string, now: UnixSeconds): string {
  const parts = [accountLabel(f.account_id), f.every_minutes + ' 分钟']
  for (const reason of f.reasons) parts.push(reason === 'awaiting_result' ? f.awaiting + ' 件等结果' : (FAST_REASON[reason] ?? reason))
  if (f.until !== null) parts.push('至 ' + formatStamp(f.until, now))
  return parts.join(' · ')
}

/** 表单和已保存的设置是不是一样（一样时「保存」按钮不可点）。 */
export function settingsChanged(form: SettingsForm, saved: SyncSettings): boolean {
  const parsed = parseSettingsForm(form)
  if (!parsed.ok) return true
  const next = parsed.settings
  return (
    next.enabled !== saved.enabled ||
    SETTINGS_FIELDS.some(({ field }) => next[field] !== saved[field])
  )
}

/**
 * 服务端的错误落到哪个框：超出范围时代号是 bad_ 加上出错的字段名（bad_default_interval_minutes、bad_backfill_days、
 * bad_backfill_hour、bad_listings_refresh_minutes，routes_sync.go 的「修改拉取计划」）；请求体格式不对是 invalid_input，
 * 说明里写着参数位置（「请求参数不正确：回补时间（body.backfill_hour）」）。认不出来时返回 null，写在按钮上面。
 */
export function settingsErrorField(code: string, message: string): SettingsField | null {
  const byCode = SETTINGS_FIELDS.find(({ field }) => code === `bad_${field}`)
  if (byCode) return byCode.field
  if (code === 'invalid_input') return SETTINGS_FIELDS.find(({ field }) => message.includes(`body.${field}`))?.field ?? null
  return null
}

// ───────────────────────── 拉取状态、拉取记录的排序 ─────────────────────────

export type StateSortKey = 'component' | 'platform' | 'item' | 'account' | 'status' | 'code' | 'attempt' | 'success' | 'next' | 'coverage' | 'reason'

export const STATE_COLUMNS = {
  component: 'asc',
  platform: 'asc',
  item: 'asc',
  account: 'asc',
  status: 'asc',
  code: 'asc',
  attempt: 'desc',
  success: 'desc',
  next: 'desc',
  coverage: 'desc',
  reason: 'asc',
} as const

/**
 * 拉取状态一行的值。状态按「要处理的在前」：连续失败的（次数多的更前）、作品已消失、从未拉取，正常的、未上架、跳过拉取在后；
 * 下次拉取按排到的时刻（到点了的是现在；暂停、不拉取的是空值）；已拉全到按日期（跳过、消失、未上架、没拉全过一天的是空值）；
 * 没拉过、没有代号、没有原因的是空值。
 */
export function stateSortValue(
  row: SyncStateRow,
  key: StateSortKey,
  ctx: { label: (id: number) => string; unlisted: boolean; enabled: boolean; account?: Pick<NeteaseAccount, 'is_active' | 'session_state'> & Partial<Pick<NeteaseAccount, 'identity_blocked'>>; now: UnixSeconds },
): string | number | null {
  switch (key) {
    case 'component':
      return row.component_name || row.item_id
    case 'platform':
      return row.platform === 'pe' ? 'PE' : 'PC'
    case 'item':
      return row.item_id
    case 'account':
      return ctx.label(row.account_id)
    case 'status': {
      if (isFailingRow(row, ctx.unlisted)) return -row.failures
      if (row.skip_sync) return 5
      if (row.missing_since !== null) return 1
      if (ctx.unlisted) return 4
      return row.last_attempt_at === 0 ? 2 : 3
    }
    case 'code':
      return row.last_error_code || null
    case 'attempt':
      return row.last_attempt_at || null
    case 'success':
      return row.last_success_at || null
    case 'next': {
      // 同 nextPullText：不拉取、暂停、定时拉取停了的没有时刻
      const a = ctx.account
      if (row.skip_sync || row.missing_since !== null || !ctx.enabled) return null
      if (a && (!a.is_active || a.identity_blocked || a.session_state === 'none' || a.session_state === 'expired' || a.session_state === 'error')) return null
      return row.next_due_at === 0 || row.next_due_at <= ctx.now ? ctx.now : row.next_due_at
    }
    case 'coverage':
      return row.skip_sync || row.missing_since !== null || ctx.unlisted ? null : row.covered_through || null
    case 'reason':
      return stateStatus(row, ctx.unlisted).reason || null
  }
}

export type RunSortKey = 'started' | 'duration' | 'kind' | 'account' | 'requester' | 'outcome' | 'error'

export const RUN_COLUMNS = { started: 'desc', duration: 'desc', kind: 'asc', account: 'asc', requester: 'asc', outcome: 'asc', error: 'asc' } as const

/** 结果的先后：失败的、没拉的在前，进行中的、中止的，成功的在后（同标签的颜色）。 */
const RUN_TONE_RANK: Record<Tone, number> = { bad: 0, warn: 1, neutral: 2, ok: 3 }

/**
 * 拉取记录一行的值：用时按秒（进行中的算到现在）；网易账号「全部」也是文字；没有错误的是空值。
 */
export function runSortValue(run: SyncRun, key: RunSortKey, ctx: { label: (id: number) => string; meId: number; now: UnixSeconds }): string | number | null {
  switch (key) {
    case 'started':
      return run.started_at
    case 'duration':
      return (run.finished_at ?? ctx.now) - run.started_at
    case 'kind':
      return runKindLabel(run.kind)
    case 'account':
      return run.account_id === null ? '全部' : ctx.label(run.account_id)
    case 'requester':
      return runRequester(run, ctx.meId)
    case 'outcome':
      return RUN_TONE_RANK[runOutcome(run).tone]
    case 'error':
      return run.error || null
  }
}
