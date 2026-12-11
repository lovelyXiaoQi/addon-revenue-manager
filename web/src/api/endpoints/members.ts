import { ApiError, apiFetch } from '@/api/http'
import { sampleForbidden, sampleNotFound, samplePrincipal, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { accountLabel } from '@/fixtures/accounts'
import { USERS, appendAudit, patchUser } from '@/fixtures/admin'
import { COMPONENTS, patchComponent, shareSetOn } from '@/fixtures/components'
import { memberDeleteBlockers } from '@/fixtures/member-delete'
import { MEMBERS, addMember, memberById, patchMember, removeMember } from '@/fixtures/members'
import { TODAY } from '@/fixtures/now'
import { BALANCES, PAYMENTS, balanceOf, paymentTotals, payoutsOf, refreshBalances } from '@/fixtures/payments'
import { PERIOD_DETAILS } from '@/fixtures/periods'
import type {
  Balance,
  Member,
  MemberAccount,
  MemberCreateInput,
  MemberDeleteBlocker,
  MemberDeleted,
  MemberDetail,
  MemberListItem,
  MemberPatch,
} from '@/types/members'

/*
 * 成员与结余（internal/api/routes_members.go、routes_balances.go）。校验的顺序和文案与 internal/catalog 一致。
 *
 * 这一组已经接上真接口。开发服务器上选了示例身份时（见 api/sample.ts）改用示例数据，那些分支都写成
 * `if (import.meta.env.DEV && !usesBackendAuth())`：生产构建里条件是常量 false，整段连同示例数据被删掉。
 */

type Options = { signal?: AbortSignal }

/**
 * GET /api/members：全部成员（含已停用），按 id。成员名单还给打款表单、分成比例、选负责人、绑定账号用，
 * 所以 members.view、payments.manage、items.manage、admin.users 有一个就能读。有 admin.users 的人每位成员另带绑定到他的
 * 平台账号（accounts，按账号 id）；没有这个权限时没有这个字段。
 */
export async function fetchMembers(options: Options = {}): Promise<MemberListItem[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      const { permissions } = sampleViewer()
      if (!permissions.hasAny('members.view', 'payments.manage', 'items.manage', 'admin.users')) sampleForbidden()
      return MEMBERS.map((m): MemberListItem => {
        const item: MemberListItem = { ...m }
        if (permissions.has('admin.users')) item.accounts = boundAccounts(m.id)
        // 能不能删只给有 members.manage 的人
        if (permissions.has('members.manage')) {
          item.delete_blockers = deleteBlockers(m.id)
          item.can_delete = item.delete_blockers.length === 0
        }
        return item
      })
    })
  }
  return apiFetch<MemberListItem[]>('/api/members', { signal: options.signal })
}

/** 绑定到这位成员的平台账号，按账号 id（routes_members.go 的 memberAccounts）。 */
function boundAccounts(memberId: number): MemberAccount[] {
  return USERS.filter((u) => u.member_id === memberId)
    .toSorted((a, b) => a.id - b.id)
    .map((u) => ({ id: u.id, username: u.username, display_name: u.display_name, is_active: u.is_active }))
}

/**
 * GET /api/members/{id}：成员详情，一次取全（见 MemberDetail）。能看全部成员的人（members.view，或者账目、打款、流水任一 .all）
 * 看任何一位；只有 .own 的人只能看自己绑定的那位，看别人的与成员不存在一样回答 404 not_found（「成员不存在」）。
 * 每一块按各自的权限给，没有权限的那一块是 null；members.view 和三个 .own/.all 都没有是 403。
 */
export async function fetchMemberDetail(id: number, options: Options = {}): Promise<MemberDetail> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleDetail(id))
  return apiFetch<MemberDetail>(`/api/members/${id}`, { signal: options.signal })
}

/**
 * POST /api/members：新建成员，返回新成员。需要 members.manage。payout_cycle_days 不传默认 15 天，传 null 是不提醒。
 * 400 bad_name（「成员名称应为 1–64 个字符」）、bad_cycle（「打款周期应为 1–365 天，或设为不提醒」）、
 * member_exists（「成员名称已存在」）。
 */
export async function createMember(input: MemberCreateInput): Promise<Member> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleCreate(input))
  return apiFetch<Member>('/api/members', { method: 'POST', body: input })
}

/**
 * PATCH /api/members/{id}：只改带了的字段（见 MemberPatch），返回改后的成员。需要 members.manage。
 * 错误同 createMember，另有 404 not_found（「成员不存在」）。
 */
export async function updateMember(id: number, patch: MemberPatch): Promise<Member> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleUpdate(id, patch))
  return apiFetch<Member>(`/api/members/${id}`, { method: 'PATCH', body: patch })
}

/**
 * DELETE /api/members/{id}：删除账目上从没出现过的成员，要 members.manage，不要身份确认。绑定到他的平台账号解除绑定、
 * 他负责的组件不再有负责人。404 not_found；403 forbidden；409 member_in_use（错误体 reasons：shares、earned、payments 里命中的）。
 */
export async function deleteMember(id: number): Promise<MemberDeleted> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleDelete(id))
  return apiFetch<MemberDeleted>(`/api/members/${id}`, { method: 'DELETE' })
}

/**
 * GET /api/balances：成员的应得、已付、结余和打款提醒，按 id。要 balance.view.own 或 .all。
 * balance.view.all 看在职成员，以及结余不为 0、或还在某个组件今天生效的比例里的已停用成员（is_active 为 false）；
 * 只有 .own 时只返回账号绑定的那位（停用了也照样返回），没绑定就是空列表。
 */
export async function fetchBalances(options: Options = {}): Promise<Balance[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      const { permissions, memberId } = sampleViewer()
      const scope = permissions.scope('balance.view')
      if (scope === 'none') sampleForbidden()
      // 结算期计算、打款都会改变结余：每次按现在的数据重算（总览的待处理也读同一份）
      refreshBalances()
      if (scope === 'all') return [...BALANCES]
      const mine = memberId === null ? undefined : memberById(memberId)
      return mine ? [balanceOf(mine)] : []
    })
  }
  return apiFetch<Balance[]>('/api/balances', { signal: options.signal })
}

// ───────────────────────── 示例身份下的行为（只在开发服务器上）─────────────────────────

/** 新建成员时没传打款周期的默认值（与 routes_members.go 的 defaultPayoutCycleDays 相同）。 */
const DEFAULT_PAYOUT_CYCLE_DAYS = 15
/** 打款周期的范围（catalog.checkCycle）。 */
const MIN_PAYOUT_CYCLE_DAYS = 1
const MAX_PAYOUT_CYCLE_DAYS = 365
/** 名称的长度（按字符数，去掉首尾空白后；catalog.cleanName）。 */
const MAX_MEMBER_NAME_LENGTH = 64

function badRequest(code: string, detail: string): never {
  throw new ApiError(400, code, detail)
}

function requireManage() {
  if (!sampleViewer().permissions.has('members.manage')) sampleForbidden()
}

function cleanName(raw: string): string {
  const name = raw.trim()
  const length = [...name].length
  if (length < 1 || length > MAX_MEMBER_NAME_LENGTH) badRequest('bad_name', '成员名称应为 1–64 个字符')
  return name
}

function checkCycle(days: number | null) {
  if (days !== null && (!Number.isSafeInteger(days) || days < MIN_PAYOUT_CYCLE_DAYS || days > MAX_PAYOUT_CYCLE_DAYS)) {
    badRequest('bad_cycle', '打款周期应为 1–365 天，或设为不提醒')
  }
}

function checkUnique(name: string, except?: number) {
  if (MEMBERS.some((m) => m.name === name && m.id !== except)) badRequest('member_exists', '成员名称已存在')
}

/** 成员详情最多列几笔最近的打款（routes_members.go 的 memberRecentPayments）。 */
const RECENT_PAYMENTS = 20

/** 成员详情（routes_members.go 的 getMemberDetail）：先看能不能看这一位，再按各块的权限拼。 */
function sampleDetail(id: number): MemberDetail {
  const { permissions, memberId } = sampleViewer()
  const balanceScope = permissions.scope('balance.view')
  const paymentsScope = permissions.scope('payments.view')
  const incomeScope = permissions.scope('income.view')
  if (!permissions.has('members.view') && [balanceScope, paymentsScope, incomeScope].every((s) => s === 'none')) sampleForbidden()
  const seesAny = permissions.has('members.view') || [balanceScope, paymentsScope, incomeScope].includes('all')
  // 只能看自己的人看别人：与成员不存在回答得一模一样
  if (!seesAny && memberId !== id) sampleNotFound('成员')
  const member = memberById(id) ?? sampleNotFound('成员')
  const sees = (scope: 'all' | 'own' | 'none') => scope === 'all' || (scope === 'own' && memberId === id)

  const detail: MemberDetail = {
    member: { ...member },
    balance: null,
    periods: null,
    shares: null,
    payments: null,
    accounts: null,
    can_delete: null,
    delete_blockers: null,
  }
  if (permissions.has('members.manage')) {
    detail.delete_blockers = deleteBlockers(id)
    detail.can_delete = detail.delete_blockers.length === 0
  }
  if (sees(balanceScope)) {
    detail.balance = balanceOf(member)
    const payouts = payoutsOf(id)
    detail.periods = PERIOD_DETAILS.flatMap((d) => {
      const share = d.member_shares.find((s) => s.member_id === id)
      if (!share) return []
      const payout = payouts.get(d.period.id) ?? { paid: 0, unpaid: share.earned_fen }
      const { year, month } = d.period
      return [
        {
          period_id: d.period.id,
          label: `${year}-${String(month).padStart(2, '0')}`,
          year,
          month,
          earned_fen: share.earned_fen,
          paid_fen: payout.paid,
          unpaid_fen: payout.unpaid,
        },
      ]
    }).toSorted((a, b) => b.year - a.year || b.month - a.month)
  }
  if (permissions.has('items.view') || sees(incomeScope)) {
    detail.shares = COMPONENTS.flatMap((c) => {
      const set = shareSetOn(c.id, TODAY)
      const entry = set?.entries.find((e) => e.member_id === id)
      const owner = c.owner_member_id === id
      if (!entry && !owner) return []
      return [
        {
          component_id: c.id,
          name: c.name,
          item_id: c.item_id,
          account_id: c.account_id,
          account_label: accountLabel(c.account_id),
          ratio_bps: entry?.ratio_bps ?? null,
          effective_from: entry && set ? set.effective_from : null,
          is_owner: owner,
        },
      ]
    })
  }
  if (sees(paymentsScope)) {
    const mine = PAYMENTS.filter((p) => p.member_id === id)
    detail.payments = { recent: mine.slice(0, RECENT_PAYMENTS).map((p) => ({ ...p, member_name: member.name })), totals: paymentTotals(mine) }
  }
  if (permissions.has('admin.users')) {
    detail.accounts = USERS.filter((u) => u.member_id === id).map((u) => ({
      id: u.id,
      username: u.username,
      display_name: u.display_name,
      is_active: u.is_active,
    }))
  }
  return detail
}

function sampleCreate(input: MemberCreateInput): Member {
  requireManage()
  const name = cleanName(input.name)
  const cycle = input.payout_cycle_days === undefined ? DEFAULT_PAYOUT_CYCLE_DAYS : input.payout_cycle_days
  checkCycle(cycle)
  checkUnique(name)
  const member = addMember(name, cycle)
  refreshBalances()
  return member
}

function sampleUpdate(id: number, patch: MemberPatch): Member {
  requireManage()
  const current = memberById(id) ?? sampleNotFound('成员')
  const next: Parameters<typeof patchMember>[1] = {}
  if (patch.name !== undefined) next.name = cleanName(patch.name)
  if (patch.is_active !== undefined) next.is_active = patch.is_active
  if (patch.payout_cycle_days !== undefined) {
    checkCycle(patch.payout_cycle_days)
    next.payout_cycle_days = patch.payout_cycle_days
  }
  // 重名是写库时撞唯一约束才发现的，所以排在其余检查之后（与 catalog.UpdateMember 的顺序一致）
  if (next.name !== undefined) checkUnique(next.name, current.id)
  const member = patchMember(id, next) ?? sampleNotFound('成员')
  refreshBalances()
  return member
}

/** 不能删的原因（catalog.memberBlockersSQL；示例里的算法在 fixtures/member-delete.ts）。 */
const deleteBlockers = memberDeleteBlockers

const BLOCKER_LABEL: Record<MemberDeleteBlocker, string> = { shares: '分成比例', earned: '应得', payments: '打款' }

/** 删除成员（catalog.DeleteMember）：审计 members.deleted（详情 member_id、name、unbound_accounts 用户名、cleared_components）。 */
function sampleDelete(id: number): MemberDeleted {
  requireManage()
  const member = memberById(id) ?? sampleNotFound('成员')
  const blockers = deleteBlockers(id)
  if (blockers.length > 0) {
    const detail = `成员有账目，不能删除：${blockers.map((b) => BLOCKER_LABEL[b]).join('、')}`
    throw new ApiError(409, 'member_in_use', detail, null, { code: 'member_in_use', detail, reasons: blockers })
  }
  const unbound = USERS.filter((u) => u.member_id === id)
    .toSorted((a, b) => a.id - b.id)
    .map((u) => ({ id: u.id, username: u.username }))
  for (const u of unbound) patchUser(u.id, { member_id: null })
  const cleared = COMPONENTS.filter((c) => c.owner_member_id === id).map((c) => c.id)
  for (const c of cleared) patchComponent(c, { owner_member_id: null })
  removeMember(id)
  refreshBalances()
  const { user } = samplePrincipal()
  appendAudit({
    user_id: user.id,
    username: user.username,
    action: 'members.deleted',
    target: member.name,
    detail: JSON.stringify({ member_id: id, name: member.name, unbound_accounts: unbound.map((u) => u.username), cleared_components: cleared }),
    ip: '10.8.0.12',
  })
  return { ok: true, unbound_accounts: unbound, cleared_components: cleared }
}
