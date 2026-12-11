import { nowSeconds } from '@/api/clock'
import { ApiError, apiFetch, withReauth } from '@/api/http'
import { sampleForbidden, sampleNotFound, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { memberById, memberName } from '@/fixtures/members'
import { PAYMENTS, addPayment, paymentByRequestId, paymentTotals, removePayment, yearEnd } from '@/fixtures/payments'
import { PERIOD_DETAILS } from '@/fixtures/periods'
import { addDays, dayOf, isDay } from '@/lib/bjtime'
import type { Day } from '@/types/common'
import type { Payment, PaymentInput, PaymentTotals, YearSettlement } from '@/types/payments'

/*
 * 打款记录与年终结算（internal/api/routes_payments.go、routes_settlements.go），校验的顺序和文案见 internal/ledger。
 *
 * 这一组已经接上真接口。开发服务器上选了示例身份时（见 api/sample.ts）改用示例数据，那些分支都写成
 * `if (import.meta.env.DEV && !usesBackendAuth())`：生产构建里条件是常量 false，整段连同示例数据被删掉。
 *
 * 读打款要 payments.view.own 或 .all（只有 .own 时只看绑定的那位成员的）；记、删要 payments.manage；
 * 年终结算要 balance.view.own 或 .all。
 */

type Options = { signal?: AbortSignal }

/**
 * 打款记录的筛选条件（与接口的查询参数一致）；不给的项表示不限。year 与 from/to 可以一起给，取交集。
 */
export type PaymentFilter = {
  member_id?: number
  /** 只看这一年（按打款日期），不晚于 2100（2000 年以前也行）。 */
  year?: number
  /** 打款日期范围，含两端。 */
  from?: Day
  to?: Day
  /** 每页条数，默认 50，最多 500。 */
  limit?: number
  /** 跳过前多少条。 */
  offset?: number
}

/** 一页打款记录：items 是这一页，total 是符合条件的总条数，totals 是符合条件的全部打款的合计（都不受分页影响）。 */
export type PaymentPage = { items: Payment[]; total: number; totals: PaymentTotals }

/**
 * GET /api/payments?member_id&year&from&to&limit&offset：打款记录，新的在前（按打款日期、id 倒序），带总条数和金额合计。
 * 只有 .own 时只看账号绑定的那位成员的：按别人筛选得到的是空页（和筛一个没有记录的成员一样），没绑定成员的什么都看不到。
 * 参数不对是 400 invalid_input（detail 可以直接给人看）。
 */
export async function fetchPayments(filter: PaymentFilter = {}, options: Options = {}): Promise<PaymentPage> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => samplePayments(filter))
  return apiFetch<PaymentPage>('/api/payments', {
    query: {
      member_id: filter.member_id,
      year: filter.year,
      from: filter.from,
      to: filter.to,
      limit: filter.limit,
      offset: filter.offset,
    },
    signal: options.signal,
  })
}

/**
 * POST /api/payments：记一笔打款，返回新记录（带 request_id 重复提交时回答第一次记下的那一笔）。可以给已停用的成员记。
 * 400 bad_amount（「金额格式不对」：为 0 或绝对值不小于 10 亿元，税后金额同样检查）、bad_date（格式不对，或不在
 * 2000-01-01 到今天之后 7 天之间：「打款日期应在 2000-01-01 到 … 之间」）、bad_notes、bad_request_id；
 * 404 成员不存在；409 request_id_conflict（这个请求编号已经记过另一笔，内容不一样）；409 payment_deleted（这个编号记过的
 * 那一笔已经删了，不再记）。要先完成身份确认（403 reauth_required，什么都没记、编号没有用掉）：请求层确认后原样重发，
 * 带的还是同一个 request_id。
 */
export async function createPayment(input: PaymentInput): Promise<Payment> {
  if (import.meta.env.DEV && !usesBackendAuth()) return withReauth(() => sampleResponse(() => sampleCreate(input)))
  return apiFetch<Payment>('/api/payments', { method: 'POST', body: input })
}

/**
 * DELETE /api/payments/{id}：删除一笔打款。404 not_found（「打款记录不存在」）。
 * 记录本身没了，审计日志（payments.deleted）里留下它的内容。要先完成身份确认（403 reauth_required，什么都没删）。
 */
export async function deletePayment(id: number): Promise<void> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    await withReauth(() =>
      sampleResponse(() => {
        requireManage()
        sampleRequireStepUp()
        if (!removePayment(id)) sampleNotFound('打款记录')
      }),
    )
    return
  }
  await apiFetch<unknown>(`/api/payments/${id}`, { method: 'DELETE' })
}

/**
 * GET /api/settlements/{year}：年终结算。成员按 id：全部在职成员，加上这一年里有过应得或打款的已停用成员。
 * 只有 balance.view.own 时只有自己那一行，没绑定成员的是空的。年份是 2000–2100，有更早的数据时放宽到有数据的最早一年，
 * 否则 400 bad_year；合计越界时 422 amount_overflow。
 */
export async function fetchSettlement(year: number, options: Options = {}): Promise<YearSettlement> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleSettlement(year))
  return apiFetch<YearSettlement>(`/api/settlements/${year}`, { signal: options.signal })
}

/**
 * GET /api/years：有结算期或打款的年份（结算期按它的年份，打款按打款日期），新的在前；年终结算、打款记录的年份下拉用。
 * balance.view、payments.view、income.view 有一个就能读，两种年份各按各的权限：结算期的年份要 income.view 或 balance.view，
 * 打款的年份要 payments.view 或 balance.view（只有收益权限的人拿不到只有打款的年份，反过来也是）；有 .all 时看全部，
 * 只有 .own 时只看与自己绑定的那位有关的（他有应得记录的结算期、给他的打款），没绑定成员的那一种没有。
 */
export async function fetchYears(options: Options = {}): Promise<number[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(sampleYears)
  return (await apiFetch<{ years: number[] }>('/api/years', { signal: options.signal })).years
}

// ───────────────────────── 示例身份下的行为（只在开发服务器上）─────────────────────────

/** 金额上限（与 ledger 的 maxFen 一致）：绝对值小于 10 亿元。 */
const MAX_PAYMENT_FEN = 100_000_000_000
/** 备注最多多少个字（ledger.CreatePayment）。 */
const MAX_PAYMENT_NOTES = 500
/** 一页最多多少条（接口的 limit 上限）。 */
const MAX_PAGE_SIZE = 500
/** 年份的范围（接口和 ledger.YearEnd 都这样限制）。 */
const MIN_YEAR = 2000
const MAX_YEAR = 2100
/** 打款日期的范围（ledger.CreatePayment）：不早于 2000-01-01，不晚于今天之后 7 天。 */
const EARLIEST_PAYMENT_DAY = '2000-01-01'
const PAYMENT_DAYS_AHEAD = 7

function badRequest(code: string, detail: string): never {
  throw new ApiError(400, code, detail)
}

function requireManage() {
  if (!sampleViewer().permissions.has('payments.manage')) sampleForbidden()
}

/** year、from、to 合成一段打款日期（空串表示不限），与 routes_payments.go 的 paymentRange 一致。 */
function paymentRange(filter: PaymentFilter): { from: Day; to: Day } {
  let from = filter.from ?? ''
  let to = filter.to ?? ''
  if (from && !isDay(from)) badRequest('invalid_input', '请求参数不正确：query.from')
  if (to && !isDay(to)) badRequest('invalid_input', '请求参数不正确：query.to')
  if (from && to && from > to) badRequest('invalid_input', '开始日期不能晚于结束日期')
  if (filter.year !== undefined) {
    if (!Number.isSafeInteger(filter.year) || filter.year < MIN_YEAR || filter.year > MAX_YEAR) {
      badRequest('invalid_input', '请求参数不正确：query.year')
    }
    const first = `${filter.year}-01-01`
    const last = `${filter.year}-12-31`
    if (!from || from < first) from = first
    if (!to || to > last) to = last
  }
  return { from, to }
}

/** 名字跟着成员走（服务端是查询时连表取的）：改了名的成员，旧记录上也是新名字。 */
const withCurrentName = (p: Payment): Payment => ({ ...p, member_name: memberName(p.member_id) })

function samplePayments(filter: PaymentFilter): PaymentPage {
  const { permissions, memberId } = sampleViewer()
  const scope = permissions.scope('payments.view')
  if (scope === 'none') sampleForbidden()
  const { from, to } = paymentRange(filter)
  let member = filter.member_id
  if (scope === 'own') {
    if (memberId === null || (member !== undefined && member !== memberId)) return { items: [], total: 0, totals: paymentTotals([]) }
    member = memberId
  }
  const matched = PAYMENTS.filter(
    (p) => (member === undefined || p.member_id === member) && (!from || p.payment_date >= from) && (!to || p.payment_date <= to),
  )
  const offset = Math.max(0, filter.offset ?? 0)
  const limit = Math.min(Math.max(1, filter.limit ?? 50), MAX_PAGE_SIZE)
  return { items: matched.slice(offset, offset + limit).map(withCurrentName), total: matched.length, totals: paymentTotals(matched) }
}

/**
 * 有数据的年份（ledger.Years，routes_settlements.go 的 yearScopeOf）：结算期的年份按收益或账目的范围，打款的年份按打款或账目的
 * 范围，各自是全部、只看与这位成员有关的（他有应得记录的结算期、给他的打款），或者没有。
 */
function sampleYears(): number[] {
  const { permissions, memberId } = sampleViewer()
  const nodes = ['balance.view', 'payments.view', 'income.view'] as const
  if (nodes.every((node) => permissions.scope(node) === 'none')) sampleForbidden()
  /** 一种年份给看的人看谁的：全部（'all'）、绑定的那位、或者谁的都不看（null）。 */
  const scopeOf = (...bases: (typeof nodes)[number][]): 'all' | number | null => {
    const scopes = bases.map((node) => permissions.scope(node))
    if (scopes.includes('all')) return 'all'
    return scopes.includes('own') ? memberId : null
  }
  const periodScope = scopeOf('income.view', 'balance.view')
  const paymentScope = scopeOf('payments.view', 'balance.view')
  const years = new Set<number>()
  if (periodScope !== null) {
    for (const d of PERIOD_DETAILS) {
      if (periodScope === 'all' || d.member_shares.some((s) => s.member_id === periodScope)) years.add(d.period.year)
    }
  }
  if (paymentScope !== null) {
    for (const p of PAYMENTS) {
      if (paymentScope === 'all' || p.member_id === paymentScope) years.add(Number(p.payment_date.slice(0, 4)))
    }
  }
  return [...years].toSorted((a, b) => b - a)
}

function sampleCreate(input: PaymentInput): Payment {
  requireManage()
  sampleRequireStepUp()
  const amount = input.amount_fen
  if (!Number.isSafeInteger(amount) || amount === 0 || amount <= -MAX_PAYMENT_FEN || amount >= MAX_PAYMENT_FEN) {
    badRequest('bad_amount', '金额格式不对')
  }
  const postTax = input.post_tax_fen ?? null
  if (postTax !== null && (!Number.isSafeInteger(postTax) || postTax <= -MAX_PAYMENT_FEN || postTax >= MAX_PAYMENT_FEN)) {
    badRequest('bad_amount', '金额格式不对')
  }
  if (!isDay(input.payment_date)) badRequest('bad_date', '打款日期格式应为 YYYY-MM-DD')
  const latest = addDays(dayOf(nowSeconds()), PAYMENT_DAYS_AHEAD)
  if (input.payment_date < EARLIEST_PAYMENT_DAY || input.payment_date > latest) {
    badRequest('bad_date', `打款日期应在 ${EARLIEST_PAYMENT_DAY} 到 ${latest} 之间`)
  }
  const requestId = input.request_id ?? ''
  if (requestId && !/^[A-Za-z0-9\-_.:]{1,64}$/.test(requestId)) badRequest('bad_request_id', '请求编号应为 1–64 个字母、数字或 -_.:')
  const notes = (input.notes ?? '').trim()
  if ([...notes].length > MAX_PAYMENT_NOTES) badRequest('bad_notes', '备注不能超过 500 个字符')
  const fields = { member_id: input.member_id, amount_fen: amount, post_tax_fen: postTax, payment_date: input.payment_date, notes }
  if (requestId) {
    const previous = paymentByRequestId(requestId, fields)
    if (previous === 'conflict') {
      throw new ApiError(409, 'request_id_conflict', '这个请求编号已经用来记过另一笔打款，内容和这次不一样')
    }
    if (previous === 'deleted') throw new ApiError(409, 'payment_deleted', '这个请求编号记过的打款已经删除')
    if (previous) return withCurrentName(previous) // 重复提交：不再记，回答第一次记下的那一笔
  }
  const member = memberById(input.member_id) ?? sampleNotFound('成员')
  return addPayment({ ...fields, member_name: member.name }, nowSeconds(), requestId)
}

function sampleSettlement(year: number): YearSettlement {
  const { permissions, memberId } = sampleViewer()
  const scope = permissions.scope('balance.view')
  if (scope === 'none') sampleForbidden()
  if (scope === 'own' && memberId === null) return { year, members: [], total_surplus_fen: 0 }
  if (!Number.isSafeInteger(year) || year < MIN_YEAR || year > MAX_YEAR) badRequest('bad_year', '年份应在 2000–2100 之间')
  const members = yearEnd(year, scope === 'all' ? null : memberId)
  return { year, members, total_surplus_fen: members.reduce((a, r) => a + r.surplus_fen, 0) }
}
