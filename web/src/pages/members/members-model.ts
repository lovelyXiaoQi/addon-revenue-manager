/*
 * 成员页、成员详情的纯逻辑：表单检查、打款周期的写法、名下有份的组件、各结算期应得的合计。
 * 本文件只用相对路径 + .ts 导入运行时代码，node --test 可以直接加载。
 */
import type { Bps, Day, Fen } from '@/types/common'
import type { Component } from '@/types/components'
import type { Member, MemberComponentShare, MemberCreateInput, MemberDeleted, MemberListItem, MemberPatch, MemberPeriod } from '@/types/members'

import { shareStatus, type ShareStatus } from '../periods/period-model.ts'

/** 名称最多多少个字（catalog.cleanName）。 */
export const MAX_NAME_LENGTH = 64
/** 打款周期的范围（catalog.checkCycle）和新建时的默认值（routes_members.go）。 */
export const MIN_CYCLE_DAYS = 1
export const MAX_CYCLE_DAYS = 365
const DEFAULT_CYCLE_DAYS = 15

/** 打款周期：「每 30 天」/「不提醒」。 */
export function cycleText(days: number | null): string {
  return days === null ? '不提醒' : `每 ${days} 天`
}

/** 在职的在前，各自按 id。 */
export function sortMembers<T extends Pick<Member, 'id' | 'is_active'>>(members: readonly T[]): T[] {
  return members.toSorted((a, b) => Number(b.is_active) - Number(a.is_active) || a.id - b.id)
}

// ───────────────────────── 新建、修改 ─────────────────────────

export type MemberDraft = {
  name: string
  /** 要不要按周期提醒打款。 */
  remind: boolean
  /** 周期（天），用户输入的文字。 */
  cycle: string
}

export type MemberDraftErrors = Partial<Record<'name' | 'cycle', string>>

export function draftOf(member: Pick<Member, 'name' | 'payout_cycle_days'> | null): MemberDraft {
  if (!member) return { name: '', remind: true, cycle: String(DEFAULT_CYCLE_DAYS) }
  return {
    name: member.name,
    remind: member.payout_cycle_days !== null,
    cycle: String(member.payout_cycle_days ?? DEFAULT_CYCLE_DAYS),
  }
}

/**
 * 检查表单（规则与 catalog 一致：名称去掉首尾空白后 1–64 个字，周期 1–365 天或不提醒；重名由服务端查）。
 * others 是别的成员的名字，先在这里提示重名，省得提交了才知道。
 */
export function checkMemberDraft(
  draft: MemberDraft,
  others: readonly string[],
): { ok: true; value: MemberCreateInput & { payout_cycle_days: number | null } } | { ok: false; errors: MemberDraftErrors } {
  const errors: MemberDraftErrors = {}
  const name = draft.name.trim()
  const length = [...name].length
  if (length === 0) errors.name = '请输入名称'
  else if (length > MAX_NAME_LENGTH) errors.name = `最多 ${MAX_NAME_LENGTH} 个字`
  else if (others.includes(name)) errors.name = `「${name}」已存在`

  let cycle: number | null = null
  if (draft.remind) {
    const text = draft.cycle.trim()
    const n = /^\d+$/.test(text) ? Number(text) : Number.NaN
    if (!Number.isSafeInteger(n) || n < MIN_CYCLE_DAYS || n > MAX_CYCLE_DAYS) {
      errors.cycle = `应为 ${MIN_CYCLE_DAYS}–${MAX_CYCLE_DAYS} 的整数`
    } else cycle = n
  }
  if (Object.keys(errors).length > 0) return { ok: false, errors }
  return { ok: true, value: { name, payout_cycle_days: cycle } }
}

/** 修改时只带改了的字段；什么都没改时返回 null。 */
export function memberPatchOf(
  member: Pick<Member, 'name' | 'payout_cycle_days'>,
  value: { name: string; payout_cycle_days: number | null },
): MemberPatch | null {
  const patch: MemberPatch = {}
  if (value.name !== member.name) patch.name = value.name
  if (value.payout_cycle_days !== member.payout_cycle_days) patch.payout_cycle_days = value.payout_cycle_days
  return Object.keys(patch).length > 0 ? patch : null
}

// ───────────────────────── 删除 ─────────────────────────
//
// 只有账目上从没出现过的成员能删（catalog.DeleteMember）：服务端给 can_delete 和不能删的原因（delete_blockers；列表过期时
// 409 member_in_use 的 reasons 也是这几样），页面用短词列出来；这样的成员仍然可以停用。

const BLOCKER_LABEL: Readonly<Record<string, string>> = { shares: '在分成比例里', earned: '有应得', payments: '有打款' }

/** 不能删的原因，短词（按服务端给的顺序；不认识的代号原样）。 */
export function memberBlockerLabels(reasons: readonly string[]): string[] {
  return reasons.map((r) => BLOCKER_LABEL[r] ?? r)
}

/**
 * 删除的确认：标题写动作和对象，后果一句——绑定了平台账号的写解除几个账号的绑定，负责组件的写几个组件不再有负责人
 * （不知道的不写：没有 admin.users 看不到绑定，没有组件的查看权限看不到负责人）。
 */
export function memberDeletePlan(name: string, bound: number, owned: number): { title: string; consequence: string } {
  const parts = [bound > 0 ? `解除 ${bound} 个账号的绑定` : '', owned > 0 ? `${owned} 个组件不再有负责人` : ''].filter(Boolean)
  return { title: `删除「${name}」`, consequence: `${parts.length > 0 ? `${parts.join('，')}；` : ''}删除后不可恢复。` }
}

/** 删掉之后的提示：带出解除了绑定的账号（用户名）。 */
export function memberDeletedText(name: string, result: Pick<MemberDeleted, 'unbound_accounts'>): string {
  const unbound = result.unbound_accounts.map((a) => a.username)
  return unbound.length > 0 ? `已删除「${name}」，已解除 ${unbound.join('、')} 的绑定` : `已删除「${name}」`
}

// ───────────────────────── 名下的组件 ─────────────────────────

export type MemberComponentRow = {
  component: Component
  /** 今天生效的比例里这位成员的那一份；没有份（只是负责人）时为 null。 */
  ratio_bps: Bps | null
  /** 这套比例从哪天起生效。 */
  effective_from: Day | null
  /** 是不是负责人。 */
  owner: boolean
}

/** 这位成员今天有分成比例的组件，以及他负责的组件；有份的在前，比例大的在前。 */
export function memberComponents(components: readonly Component[], memberId: number): MemberComponentRow[] {
  const rows: MemberComponentRow[] = []
  for (const component of components) {
    const entry = component.current_shares?.entries.find((e) => e.member_id === memberId)
    const owner = component.owner_member_id === memberId
    if (!entry && !owner) continue
    rows.push({
      component,
      ratio_bps: entry?.ratio_bps ?? null,
      effective_from: entry ? (component.current_shares?.effective_from ?? null) : null,
      owner,
    })
  }
  return rows.toSorted(
    (a, b) => (b.ratio_bps ?? -1) - (a.ratio_bps ?? -1) || a.component.id - b.component.id,
  )
}

// ───────────────────────── 各结算期的应得 ─────────────────────────
//
// 成员详情（GET /api/members/{id}）一次给出他有应得记录的每一期（新的在前），已付、未付是服务端按「先打的款先抵最早的应得」
// 分摊好的（ledger.Payouts），页面不再自己分摊，也不用逐个结算期去取详情。用了几年会有几十期：先列最近的
// MEMBER_PERIODS_SHOWN 期，要看更早的再展开（数据都已经在手上，不再发请求）。未付的总是落在最近的几期，所以先看最新的最有用。

/** 成员详情里先列几期。 */
export const MEMBER_PERIODS_SHOWN = 12

export type PeriodTotals = { earned: Fen; paid: Fen; unpaid: Fen; count: number }

/** 各期应得、已付、未付的合计。 */
export function periodTotals(periods: readonly Pick<MemberPeriod, 'earned_fen' | 'paid_fen' | 'unpaid_fen'>[]): PeriodTotals {
  const totals: PeriodTotals = { earned: 0, paid: 0, unpaid: 0, count: periods.length }
  for (const p of periods) {
    totals.earned += p.earned_fen
    totals.paid += p.paid_fen
    totals.unpaid += p.unpaid_fen
  }
  return totals
}

/** 名下的组件（成员详情的 shares）：有份的在前、比例大的在前，只是负责人的排后面，同样的按组件 id。 */
export function sortMemberShares<T extends Pick<MemberComponentShare, 'component_id' | 'ratio_bps'>>(rows: readonly T[]): T[] {
  return rows.toSorted((a, b) => (b.ratio_bps ?? -1) - (a.ratio_bps ?? -1) || a.component_id - b.component_id)
}

// ───────────────────────── 成员表的排序 ─────────────────────────

export type MemberSortKey = 'name' | 'status' | 'cycle' | 'balance' | 'shared' | 'accounts'

/** 成员表能排的列：结余、有份的组件、平台账号只在显示时才有（balance、shared、accounts）。打款周期第一次点短的在前。 */
/** 手机上成员卡片的第二行（状态之后）：打款周期（「每 30 天打款」「不提醒打款」）、有份的组件数（取到了才写）。 */
export function memberCardMeta(cycleDays: number | null, shared: number | null): string[] {
  const out = [cycleDays === null ? '不提醒打款' : `每 ${cycleDays} 天打款`]
  if (shared !== null) out.push(`${shared} 个组件`)
  return out
}

export function memberColumns(opts: { balance: boolean; shared: boolean; accounts: boolean }) {
  return {
    name: 'asc',
    status: 'asc',
    cycle: 'asc',
    ...(opts.balance ? { balance: 'desc' } : {}),
    ...(opts.shared ? { shared: 'desc' } : {}),
    ...(opts.accounts ? { accounts: 'asc' } : {}),
  } as const satisfies Partial<Record<MemberSortKey, 'asc' | 'desc'>>
}

/**
 * 成员表一行的值：状态已启用的在前；打款周期不提醒的是空值；结余、有份的组件由页面算好传进来（取不到的是空值）；
 * 平台账号按第一个绑定的显示名。
 */
export function memberSortValue(m: MemberListItem, key: MemberSortKey, ctx: { balance: number | null; shared: number | null }): string | number | null {
  switch (key) {
    case 'name':
      return m.name
    case 'status':
      return m.is_active ? 0 : 1
    case 'cycle':
      return m.payout_cycle_days
    case 'balance':
      return ctx.balance
    case 'shared':
      return ctx.shared
    case 'accounts':
      return m.accounts?.[0]?.display_name ?? null
  }
}

// ───────────────────────── 成员详情里两张表的排序 ─────────────────────────

export type MemberComponentSortKey = 'name' | 'account' | 'ratio' | 'from'

export const MEMBER_COMPONENT_COLUMNS = { name: 'asc', account: 'asc', ratio: 'desc', from: 'desc' } as const

/** 有份的组件一行的值：名字没有时是作品 ID；当前比例、生效日期没有的（只是负责人）是空值。 */
export function memberComponentSortValue(r: MemberComponentShare, key: MemberComponentSortKey): string | number | null {
  switch (key) {
    case 'name':
      return r.name || r.item_id
    case 'account':
      return r.account_label
    case 'ratio':
      return r.ratio_bps
    case 'from':
      return r.effective_from
  }
}

export type MemberPeriodSortKey = 'period' | 'earned' | 'paid' | 'unpaid' | 'status'

export const MEMBER_PERIOD_COLUMNS = { period: 'desc', earned: 'desc', paid: 'desc', unpaid: 'desc', status: 'asc' } as const

/** 打款状态的先后：没付的在前（同结算期的成员分成）。 */
const PERIOD_STATUS_RANK: Record<ShareStatus, number> = { unpaid: 0, partial: 1, paid: 2, none: 3 }

/** 各结算期应得一行的值：结算期按年月。 */
export function memberPeriodSortValue(r: MemberPeriod, key: MemberPeriodSortKey): number {
  switch (key) {
    case 'period':
      return r.year * 100 + r.month
    case 'earned':
      return r.earned_fen
    case 'paid':
      return r.paid_fen
    case 'unpaid':
      return r.unpaid_fen
    case 'status':
      return PERIOD_STATUS_RANK[shareStatus(r)]
  }
}
