import { ApiError, apiFetch, withReauth } from '@/api/http'
import { samplePrincipal, sampleForbidden, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { appendAudit } from '@/fixtures/admin'
import { currentPeriodLabel, estimateHistory, estimateOf, estimateSettings, saveEstimateSettings, statementList, validPeriodLabel } from '@/fixtures/estimate'
import { memberName } from '@/fixtures/members'
import type { Estimate, EstimateHistory, EstimateSettings, EstimateSettingsInput, StatementFilter, StatementList } from '@/types/estimate'

/*
 * 收益预估：每个函数对应 internal/api/routes_estimate.go 里的一个接口，公式在 internal/estimate。
 *
 * 开发服务器上选了示例身份时改用示例数据（fixtures/estimate），那些分支都写成
 * `if (import.meta.env.DEV && !usesBackendAuth())`：生产构建里条件是常量 false，整段连同示例数据被删掉。
 *
 * 本期预估要 income.view.own 或 .all；结算单要 income.view.all；设定要 income.manage，改设定要先完成身份确认
 * （403 reauth_required，什么都没改：请求层弹出、确认后原样重发）。
 */

type Options = { signal?: AbortSignal }

/**
 * GET /api/estimate[?period=YYYY-MM]：一期的收益预估（不带 period 是今天所在的结算期）。400 bad_period；422 amount_overflow。
 * 只有 .own 时 accounts 为空、company_fen 为 null，members 只有自己（没有预估应得时 estimated_fen 为 0、items 为空；
 * 没绑定成员时 members 为空）。
 */
export async function fetchEstimate(period: string | null, options: Options = {}): Promise<Estimate> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleEstimate(period ?? ''))
  return apiFetch<Estimate>('/api/estimate', { query: { period: period ?? undefined }, signal: options.signal })
}

/** GET /api/statements[?account_id=&platform=]：网易结算单（带两种时间窗的对照）和读取的进度。400 bad_platform。 */
export async function fetchStatements(filter: StatementFilter = {}, options: Options = {}): Promise<StatementList> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleStatements(filter))
  return apiFetch<StatementList>('/api/statements', {
    query: { account_id: filter.account_id, platform: filter.platform },
    signal: options.signal,
  })
}

/**
 * GET /api/estimate/history：按月份（新的在前）、账号列出每个「账号 × 手机版」的结算单、反推的生态费率、生态费金额、按 30% 会估成多少
 * 与差额（最多 48 个月，网易没出的月份也列）。要 income.view.all；每人每分钟 30 次（429 rate_limited）。
 */
export async function fetchEstimateHistory(options: Options = {}): Promise<EstimateHistory> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      if (sampleViewer().permissions.scope('income.view') !== 'all') sampleForbidden()
      return estimateHistory()
    })
  }
  return apiFetch<EstimateHistory>('/api/estimate/history', { signal: options.signal })
}

/** GET /api/estimate/settings。 */
export async function fetchEstimateSettings(options: Options = {}): Promise<EstimateSettings> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      requireManage()
      return estimateSettings()
    })
  }
  return apiFetch<EstimateSettings>('/api/estimate/settings', { signal: options.signal })
}

/**
 * PUT /api/estimate/settings：没带的项不改；eco_rate_ppm 带 null 是改回自动。返回改后的设定。
 * 400 bad_window、bad_eco_rate（0–999999）；403 reauth_required。
 */
export async function updateEstimateSettings(input: EstimateSettingsInput): Promise<EstimateSettings> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleUpdateSettings(input)))
  return apiFetch<EstimateSettings>('/api/estimate/settings', { method: 'PUT', body: input })
}

// ───────────────────────── 示例身份下的行为（只在开发服务器上）─────────────────────────

function requireManage() {
  if (!sampleViewer().permissions.has('income.manage')) sampleForbidden()
}

function sampleEstimate(period: string): Estimate {
  const { permissions, memberId } = sampleViewer()
  const scope = permissions.scope('income.view')
  if (scope === 'none') sampleForbidden()
  const label = period === '' ? currentPeriodLabel() : period
  if (!validPeriodLabel(label)) throw new ApiError(400, 'bad_period', '结算期应写成 YYYY-MM，如 2026-12')
  const full = estimateOf(label)
  if (scope === 'all') return full
  // 只有 .own：看不到各账号和公账；成员只有自己（没有预估应得时金额为 0）
  const own = memberId === null ? [] : [full.members.find((m) => m.member_id === memberId) ?? { member_id: memberId, member_name: memberName(memberId), estimated_fen: 0, items: [] }]
  return { ...full, accounts: [], members: own, company_fen: null, deductions: null }
}

function sampleStatements(filter: StatementFilter): StatementList {
  if (sampleViewer().permissions.scope('income.view') !== 'all') sampleForbidden()
  if (filter.platform !== undefined && filter.platform !== 'pe' && filter.platform !== 'pc') {
    throw new ApiError(400, 'bad_platform', '平台只能是 pe 或 pc')
  }
  return statementList(filter)
}

function sampleUpdateSettings(input: EstimateSettingsInput): EstimateSettings {
  requireManage()
  sampleRequireStepUp()
  const next = { ...estimateSettings() }
  if (input.window !== undefined) next.window = input.window
  if (input.eco_rate_ppm !== undefined) next.eco_rate_ppm = input.eco_rate_ppm
  if (next.window !== 'period' && next.window !== 'natural') {
    throw new ApiError(400, 'bad_window', '结算单月份的时间窗只能是 period（结算期）或 natural（自然月）')
  }
  const ppm = next.eco_rate_ppm
  if (ppm !== null && (!Number.isSafeInteger(ppm) || ppm < 0 || ppm >= 1_000_000)) {
    throw new ApiError(400, 'bad_eco_rate', '生态费率应在 0 到 1 之间（不含 1）')
  }
  const changes = saveEstimateSettings(next)
  if (changes) {
    const { user } = samplePrincipal()
    appendAudit({
      user_id: user.id,
      username: user.username,
      action: 'income.estimate_settings_updated',
      target: null,
      detail: JSON.stringify(changes),
      ip: '10.8.0.12',
    })
  }
  return estimateSettings()
}
