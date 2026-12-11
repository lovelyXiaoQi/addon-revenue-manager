import { nowSeconds } from '@/api/clock'
import { ApiError, apiFetch, withReauth } from '@/api/http'
import {
  sampleForbidden,
  sampleNotFound,
  samplePrincipal,
  sampleRequireStepUp,
  sampleResponse,
  sampleViewer,
  usesBackendAuth,
} from '@/api/sample'
import { visibleComponentIds } from '@/fixtures/components'
import { periodStatements, statementCheck } from '@/fixtures/estimate'
import { payoutsOf } from '@/fixtures/payments'
import {
  SampleRejection,
  calculatePeriod as calculateSamplePeriod,
  createPeriod as createSamplePeriod,
  finishPeriodSync,
  freshPeriodDetails,
  periodByMonth,
  periodDetailById,
  periodEvents,
  periodSyncOf,
  periodSyncRange,
  setBankAmount as setSampleBankAmount,
  setPeriodDeductions as setSamplePeriodDeductions,
  setPeriodNotes,
} from '@/fixtures/periods'
import { sampleJobRunning, startSampleJob } from '@/fixtures/sync'
import { dayOf, periodLabel } from '@/lib/bjtime'
import { formatShortDateTime } from '@/lib/format'
import type { Scope } from '@/lib/perm'
import type { Platform } from '@/types/common'
import type {
  BankAmountInput,
  CalcInput,
  CalcResult,
  DeductionsInput,
  Period,
  PeriodConfirm,
  PeriodCreateInput,
  PeriodDeductions,
  PeriodDetail,
  PeriodEvent,
  PeriodSummary,
  PeriodSyncInput,
} from '@/types/periods'
import type { SyncJob } from '@/types/sync'

/*
 * 结算期：每个函数对应 internal/api/routes_periods.go 里的一个接口（重新拉取这一期在 routes_sync.go），
 * 结算口径、错误代号和文案见 internal/ledger。
 *
 * 这一组已经接上真接口。开发服务器上选了示例身份时（见 api/sample.ts）改用示例数据，那些分支都写成
 * `if (import.meta.env.DEV && !usesBackendAuth())`：生产构建里条件是常量 false，整段连同示例数据被删掉。
 *
 * 读要 income.view.own 或 .all；本期记录要 income.view.all；写要 income.manage；重新拉取这一期要 sync.manage。
 * 录到账、计算要先完成身份确认（403 reauth_required，什么都没改）：请求层弹出、确认后原样重发。
 * 详情、列表合计越界时 422 amount_overflow（原样显示服务端的话）。
 */

type Options = { signal?: AbortSignal }

const PATH = '/api/periods'
const periodPath = (id: number, rest = '') => `${PATH}/${id}${rest}`

/**
 * GET /api/periods：全部结算期，新的在前（按年、月倒序）。
 * 只有 .own 时只列与自己有关的结算期（绑定的成员在那一期有应得，或自己能看的组件在那一期有流水），
 * net_diamonds 只算自己能看的组件，bank_total_fen 为 null；没绑定成员也没有授权组件的人得到空列表。
 */
export async function fetchPeriods(options: Options = {}): Promise<PeriodSummary[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(samplePeriods)
  return apiFetch<PeriodSummary[]>(PATH, { signal: options.signal })
}

/**
 * POST /api/periods {year, month}：新建结算期，起止日期按结算日规则算出。
 * 400 bad_period（年份 2000–2100、月份 1–12）、400 period_exists（「2026-12 的结算期已存在」）。
 */
export async function createPeriod(input: PeriodCreateInput): Promise<Period> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleCreate(input))
  return apiFetch<Period>(PATH, { method: 'POST', body: input })
}

/**
 * GET /api/periods/{id}：结算期详情。只有 .own 时：accounts 为空、合计为 0，records 只含自己能看的组件、每行的比例只留自己、
 * earned_fen 为 null，member_shares 只含自己；与自己无关的结算期和不存在的一样回答 404 not_found（「结算期不存在」）。
 * member_shares 的 paid_fen、unpaid_fen 另按打款（payments.view）或账目（balance.view）的查看范围给，对那位成员两样都没有的为 null。
 */
export async function fetchPeriod(id: number, options: Options = {}): Promise<PeriodDetail> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleDetail(id))
  return apiFetch<PeriodDetail>(periodPath(id), { signal: options.signal })
}

/**
 * GET /api/periods/{id}/events：本期记录，新的在前（最多 50 条）。要 income.view.all（记录里有各账号的到账金额）。
 * 「重新拉取这一期」每一次都列（拉完的、有账号不可用没拉的、出错的、被中止的），带上没拉的个数和原因。
 * 404「结算期不存在」。
 */
export async function fetchPeriodEvents(id: number, options: Options = {}): Promise<PeriodEvent[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      if (incomeScope().scope !== 'all') sampleForbidden()
      return (periodEvents(id) ?? sampleNotFound('结算期')).slice(0, 50)
    })
  }
  return apiFetch<PeriodEvent[]>(periodPath(id, '/events'), { signal: options.signal })
}

/**
 * PUT /api/periods/{id}/accounts/{account_id}/{platform} {bank_amount_fen}：录入、修改或清除（null）一个「账号 × 平台」的
 * 到账金额，成功 204。金额没变时什么都不做；已计算的改成另一个金额：在计算时定格的钻石和比例上按新金额重新分配，这一行一直是
 * 已计算（不看现在的流水和比例，要换用现在的得重新计算）；清除：这一行算好的分成一并作废。
 * 400 bad_platform、bad_amount（「金额格式不对」：负数或不小于 10 亿元）；404 结算期 / 网易账号不存在；
 * 409 snapshot_incomplete（定格的参与者解释不了登记的钻石）；
 * 422 amount_overflow；403 reauth_required。
 */
export async function setBankAmount(periodId: number, input: BankAmountInput): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await withReauth(() => sampleResponse(() => sampleSetBank(periodId, input)))
    return
  }
  await apiFetch<unknown>(periodPath(periodId, `/accounts/${input.account_id}/${input.platform}`), {
    method: 'PUT',
    body: { bank_amount_fen: input.bank_amount_fen },
  })
}

/**
 * POST /api/periods/{id}/calculate [{confirm_incomplete, confirm}]：对已录入到账的「账号 × 平台」按现在的流水和结算日当天生效的比例
 * 计算分成并定格（已算过的重新算）。
 * 按顺序把关：409 flow_incomplete（要算的行有拦计算的缺口、没裁决的流水争议或关联日，detail 写事实）、409 period_not_ended（这一期
 * 还没结束）、409 item_list_unverified（这一期结束之后没拿到过完整的作品列表）。确认照算带 confirm_incomplete 和 confirm（详情里的
 * 待确认内容原样带回）：和此刻的不一样时 409 confirm_stale，错误体的 confirm 是此刻的（confirmStaleOf 取出来）；一样时照算，
 * 确认了什么记进审计；
 * 400 no_bank_amount（「请先录入到账金额」）；422 amount_overflow；
 * 403 reauth_required（在把关之前，什么都没算）。
 */
export async function calculatePeriod(id: number, input: CalcInput = {}): Promise<CalcResult> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleCalculate(id, input)))
  return apiFetch<CalcResult>(periodPath(id, '/calculate'), {
    method: 'POST',
    body: input.confirm_incomplete ? { confirm_incomplete: true, confirm: input.confirm } : undefined,
  })
}

/**
 * PUT /api/periods/{id}/deductions {revision, items}：整表替换这一期的扣除项（items 的顺序就是先后），返回改后的扣除项。
 * 400 too_many_deductions、bad_deduction_name、duplicate_deduction_name、bad_deduction_stage、bad_deduction_kind、bad_deduction_value、
 * bad_deduction_scope、component_not_registered；409 deductions_stale（版本不对，什么都没改）；403 reauth_required。
 */
export async function setPeriodDeductions(periodId: number, input: DeductionsInput): Promise<PeriodDeductions> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleSetDeductions(periodId, input)))
  return apiFetch<PeriodDeductions>(periodPath(periodId, '/deductions'), { method: 'PUT', body: input })
}

/**
 * POST /api/periods/{id}/accounts/{account_id}/{platform}/statement：把这一行的到账改回网易这一期结算单的数，成功 204。
 * 409 statement_missing、statement_ambiguous、statement_unusable；403 reauth_required。
 */
export async function setBankFromStatement(periodId: number, accountId: number, platform: Platform): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await withReauth(() => sampleResponse(() => sampleBankFromStatement(periodId, accountId, platform)))
    return
  }
  await apiFetch<unknown>(periodPath(periodId, `/accounts/${accountId}/${platform}/statement`), { method: 'POST' })
}

/** 409 confirm_stale 的错误体里此刻的待确认内容；不是这个错误、或者没带时为 null。 */
export function confirmStaleOf(error: unknown): PeriodConfirm | null {
  if (!(error instanceof ApiError) || error.code !== 'confirm_stale') return null
  const confirm = error.body?.confirm
  return confirm && typeof confirm === 'object' ? (confirm as PeriodConfirm) : null
}

/**
 * PATCH /api/periods/{id} {notes}：改备注（空字符串是清空），返回改后的结算期。
 * 400 bad_notes（「备注不能超过 500 个字符」）；404「结算期不存在」。
 */
export async function updatePeriodNotes(id: number, notes: string): Promise<Period> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleNotes(id, notes))
  return apiFetch<Period>(periodPath(id), { method: 'PATCH', body: { notes } })
}

/**
 * POST /api/periods/{id}/sync [{confirm_old}]：把这一期日期范围内（到今天为止）全部要拉流水的「组件 × 平台」从网易重新拉一遍。
 * 立刻回答 202 和这个后台任务，进度看 /api/sync/jobs、/api/sync/runs；拉完后本期记录里多一条。已计算的仍用定格的数字。
 * 400 period_not_started；409 old_period_confirm（结束超过 60 天要带 confirm_old；detail 是写给人看的说明，原样显示）；
 * 409 sync_running（这一期已经在拉）；503 shutting_down；404「结算期不存在」。
 */
export async function syncPeriod(id: number, input: PeriodSyncInput = {}): Promise<SyncJob> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleSync(id, input))
  return apiFetch<SyncJob>(periodPath(id, '/sync'), {
    method: 'POST',
    body: input.confirm_old ? { confirm_old: true } : undefined,
  })
}

// ───────────────────────── 示例身份下的行为（只在开发服务器上）─────────────────────────
// 权限、校验的顺序和文案与 internal/ledger、internal/api 一致；写操作会真的改动内存里的示例数据（刷新页面复原）。

/** 金额上限（与 ledger 的 maxFen 一致）：10 亿元。 */
const MAX_BANK_FEN = 100_000_000_000
/** 备注最多多少个字（ledger.SetNotes）。 */
const MAX_NOTES = 500
/** 示例的「重新拉取这一期」按真实时间跑这么久。 */
const SAMPLE_SYNC_MS = 7_000

function incomeScope(): { scope: Exclude<Scope, 'none'>; memberId: number | null } {
  const { permissions, memberId } = sampleViewer()
  const scope = permissions.scope('income.view')
  if (scope === 'none') sampleForbidden()
  return { scope, memberId }
}

function requirePermission(node: 'income.manage' | 'sync.manage') {
  if (!sampleViewer().permissions.has(node)) sampleForbidden()
}

function badRequest(code: string, detail: string): never {
  throw new ApiError(400, code, detail)
}

/** 示例数据里的拒绝换成和服务端一样的 ApiError。 */
function rethrow<T>(run: () => T): T {
  try {
    return run()
  } catch (error) {
    if (error instanceof SampleRejection) {
      throw new ApiError(error.status, error.code, error.message, null, error.extra && { code: error.code, detail: error.message, ...error.extra })
    }
    throw error
  }
}

/** 示例数据里记在「本期记录」上的操作人。 */
const actor = () => samplePrincipal().user.display_name

/**
 * 成员应得补上按打款分摊的已付、未付（ledger.Payouts）。打款的情况不归收益的权限管：只给对那位成员有打款或账目查看权限的人
 * （routes_periods.go 的 paidScope），别人看到的是 null。
 */
function withPayouts(detail: PeriodDetail): PeriodDetail {
  const { permissions, memberId } = sampleViewer()
  const sees = (member: number) =>
    (['payments.view', 'balance.view'] as const).some((node) => {
      const scope = permissions.scope(node)
      return scope === 'all' || (scope === 'own' && memberId === member)
    })
  return {
    ...detail,
    member_shares: detail.member_shares.map((s) => {
      if (!sees(s.member_id)) return { ...s, paid_fen: null, unpaid_fen: null }
      // 有应得记录就一定分摊到了这一期；以防万一按「一分没付」给（同服务端）
      const payout = payoutsOf(s.member_id).get(detail.period.id) ?? { paid: 0, unpaid: s.earned_fen }
      return { ...s, paid_fen: payout.paid, unpaid_fen: payout.unpaid }
    }),
  }
}

/** 只看自己的人能不能看到这一期（incomeScope.seesDetail）：绑定的成员有应得，或能看的组件有流水。 */
function seesDetail(detail: PeriodDetail, scope: Exclude<Scope, 'none'>, memberId: number | null, visible: Set<number>): boolean {
  if (scope === 'all') return true
  if (memberId !== null && detail.member_shares.some((s) => s.member_id === memberId)) return true
  return detail.records.some((r) => visible.has(r.component_id) && r.totals.net_diamonds + r.totals.order_count + r.totals.refund_count > 0)
}

/**
 * 只有 income.view.own 时服务端返回的样子：看不到各账号的到账和公账；组件只含自己能看的，
 * 每行的比例只留自己那一项、分到的金额不给；成员应得只含自己；拉取情况只算看得到的行。
 */
function scoped(detail: PeriodDetail, scope: Exclude<Scope, 'none'>, memberId: number | null, visible: Set<number>): PeriodDetail {
  if (scope === 'all') return detail
  const records = detail.records
    .filter((r) => visible.has(r.component_id))
    .map((r) => ({ ...r, earned_fen: null, allotted_fen: null, component_cost_fen: null, shares: r.shares.filter((s) => s.member_id === memberId) }))
  return {
    ...detail,
    // 扣除项给能看全部或能管理收益的人
    deductions: sampleViewer().permissions.has('income.manage') ? detail.deductions : null,
    accounts: [],
    bank_total_fen: 0,
    company_fen: 0,
    records,
    sync: periodSyncOf(records, detail.period),
    member_shares: detail.member_shares.filter((s) => s.member_id === memberId),
  }
}

function visibleIds(scope: Exclude<Scope, 'none'>, memberId: number | null): Set<number> {
  return visibleComponentIds(scope, memberId, dayOf(nowSeconds()))
}

function samplePeriods(): PeriodSummary[] {
  const { scope, memberId } = incomeScope()
  const visible = visibleIds(scope, memberId)
  return freshPeriodDetails()
    .filter((d) => seesDetail(d, scope, memberId, visible))
    .map((d) => {
      const own = scoped(d, scope, memberId, visible)
      return {
        ...d.period,
        status: d.status,
        progress: d.progress,
        net_diamonds: own.records.reduce((total, r) => total + r.totals.net_diamonds, 0),
        bank_total_fen: scope === 'all' ? d.bank_total_fen : null,
        my_earned_fen: memberId === null ? null : (d.member_shares.find((s) => s.member_id === memberId)?.earned_fen ?? 0),
      }
    })
    .toSorted((a, b) => b.year - a.year || b.month - a.month)
}

function sampleDetail(id: number): PeriodDetail {
  const { scope, memberId } = incomeScope()
  const detail = periodDetailById(id) ?? sampleNotFound('结算期')
  const visible = visibleIds(scope, memberId)
  if (!seesDetail(detail, scope, memberId, visible)) sampleNotFound('结算期')
  // 待确认内容只给能计算或能看全部的人（routes_periods.go 的 getPeriod）
  const confirm = scope === 'all' || sampleViewer().permissions.has('income.manage') ? detail.confirm : null
  // 网易这一期（同年月）还列着的结算单：只有 .all 的人有账号行
  const label = periodLabel(detail.period)
  const accounts =
    scope === 'all'
      ? detail.accounts.map((a) => ({
          ...a,
          ...periodStatements(label, a.account_id, a.platform),
          statement_check: statementCheck(label, a.account_id, a.platform, a.bank_amount_fen),
        }))
      : detail.accounts
  return scoped(withPayouts({ ...detail, accounts, confirm }), scope, memberId, visible)
}

function sampleCreate(input: PeriodCreateInput): Period {
  requirePermission('income.manage')
  const { year, month } = input
  if (!Number.isInteger(year) || !Number.isInteger(month) || year < 2000 || year > 2100 || month < 1 || month > 12) {
    badRequest('bad_period', '年份应在 2000–2100 之间，月份应在 1–12 之间')
  }
  if (periodByMonth(year, month)) badRequest('period_exists', `${periodLabel({ year, month })} 的结算期已存在`)
  return createSamplePeriod({ year, month }, nowSeconds(), actor())
}

function sampleSetBank(periodId: number, input: BankAmountInput): void {
  requirePermission('income.manage')
  sampleRequireStepUp()
  const fen = input.bank_amount_fen
  if (input.platform !== 'pe' && input.platform !== 'pc') badRequest('bad_platform', '平台只能是 pe 或 pc')
  if (fen !== null && (!Number.isSafeInteger(fen) || fen < 0 || fen >= MAX_BANK_FEN)) badRequest('bad_amount', '金额格式不对')
  rethrow(() => setSampleBankAmount(periodId, input.account_id, input.platform, fen, nowSeconds(), actor()))
}

function sampleSetDeductions(periodId: number, input: DeductionsInput): PeriodDeductions {
  requirePermission('income.manage')
  sampleRequireStepUp()
  if (input.items.length > 40) badRequest('too_many_deductions', '一期最多 40 项扣除')
  const items = input.items.map((d) => ({
    name: d.name,
    stage: d.stage,
    kind: d.kind,
    value: d.value,
    account_id: d.account_id ?? null,
    platform: d.platform ?? null,
    component_id: d.component_id ?? null,
  }))
  return rethrow(() => setSamplePeriodDeductions(periodId, input.revision, items))
}

function sampleBankFromStatement(periodId: number, accountId: number, platform: Platform): void {
  requirePermission('income.manage')
  sampleRequireStepUp()
  if (platform !== 'pe' && platform !== 'pc') badRequest('bad_platform', '平台只能是 pe 或 pc')
  const detail = periodDetailById(periodId) ?? sampleNotFound('结算期')
  const row = detail.accounts.find((a) => a.account_id === accountId && a.platform === platform)
  const check = statementCheck(periodLabel(detail.period), accountId, platform, row?.bank_amount_fen ?? null)
  if (check.state === 'none') throw new ApiError(409, 'statement_missing', '网易还没有这个月这个账号这个平台的结算单')
  if (check.state === 'ambiguous') throw new ApiError(409, 'statement_ambiguous', `网易同月列着 ${check.count} 张结算单，说不准用哪张`)
  if (check.state === 'unusable' || check.amount_fen === null || check.statement_id === null) {
    throw new ApiError(409, 'statement_unusable', '这张结算单的状态或金额不能拿来填到账')
  }
  const { amount_fen: fen, statement_id: statementId } = check
  rethrow(() => setSampleBankAmount(periodId, accountId, platform, fen, nowSeconds(), actor(), { statement_id: statementId }))
}

function sampleCalculate(id: number, input: CalcInput): CalcResult {
  requirePermission('income.manage')
  sampleRequireStepUp()
  const result = rethrow(() => calculateSamplePeriod(id, input.confirm_incomplete === true, nowSeconds(), actor(), input.confirm))
  // 能计算不等于能看全部：没有 income.view.all 的人只拿到 0 和自己的应得
  const { scope, memberId } = incomeScope()
  if (scope === 'all') return result
  return { ...result, distributable_fen: 0, company_fen: 0, by_member: result.by_member.filter((m) => m.member_id === memberId) }
}

function sampleNotes(id: number, notes: string): Period {
  requirePermission('income.manage')
  if ([...notes].length > MAX_NOTES) badRequest('bad_notes', `备注不能超过 ${MAX_NOTES} 个字符`)
  return rethrow(() => setPeriodNotes(id, notes, nowSeconds(), actor()))
}

function sampleSync(id: number, input: PeriodSyncInput): SyncJob {
  requirePermission('sync.manage')
  const range = rethrow(() => periodSyncRange(id, input.confirm_old === true))
  const key = `period:${id}`
  const running = sampleJobRunning(key)
  if (running) {
    throw new ApiError(409, 'sync_running', `同一范围的拉取正在进行（${formatShortDateTime(running.started_at)} 开始），等它结束后再试`)
  }
  const principal = samplePrincipal()
  const now = nowSeconds()
  const period = periodDetailById(id)?.period
  return startSampleJob(
    {
      scope: 'period',
      account_id: null,
      period_id: id,
      period_label: period ? periodLabel(period) : null,
      component_id: null,
      component_name: null,
      component_item_id: null,
      from: range.from,
      to: range.to,
      started_at: now,
      requested_by: principal.user.id,
      requested_by_name: principal.user.display_name,
    },
    key,
    Date.now(),
    SAMPLE_SYNC_MS,
    (result) => finishPeriodSync(id, range.from, range.to, principal.user.display_name, now, result),
  )
}
