/*
 * 结算期一组页面里各张表排序时每一列取的值（纯函数，node --test 直接加载）。规则见 components/app/sort.ts：
 * 每一列按它显示的那个量排——显示成「元」的按分、钻石按钻石数、日期按日期、文字按中文排序规则；显示成「—」「待算」的是空值，
 * 排在最后。状态列按「要处理的在前」的先后（第一次点就是这个顺序）。
 */
import type { SortColumns, SortValue } from '@/components/app/sort'
import type { DayPoint, FlowDispute } from '@/types/flow'
import type { NeteaseStatement, StatementWindow } from '@/types/estimate'
import type { Day } from '@/types/common'
import type { AccountRow, LinkGap, MemberShare, PeriodSummary, RecordRow } from '@/types/periods'

import { isPeriodOpen, isPeriodUpcoming, periodStatusTag } from '../../lib/period.ts'

import { DISPUTE_KIND_LABEL } from './dispute-model.ts'
import { accountPlatform, payTypeLabel, statementStatus } from './estimate-model.ts'
import { componentName, listedBankTotal, recordDrift, rowLabel, shareStatus, type BankState, type EarnedView, type GapLine, type ShareStatus } from './period-model.ts'
import type { ActualRow, ModuleRow } from './profit-model.ts'

/** 名称、文字列第一次点升序，数额、时间第一次点降序，状态列第一次点「要处理的在前」（升序）。 */
const ASC = 'asc' as const
const DESC = 'desc' as const

// ───────────────────────── 组件明细 ─────────────────────────

export type RecordSortKey =
  | 'name'
  | 'account'
  | 'orders'
  | 'refunds'
  | 'gross'
  | 'refundDiamonds'
  | 'net'
  | 'live'
  | 'diff'
  | 'mine'
  | 'allotted'
  | 'cost'
  | 'earned'

/** 组件明细的一行：记录和它「分得」那一格（金额，或进公账、待计算之类的状态词）。 */
export type RecordLine = { record: RecordRow; earned: EarnedView }

/**
 * 组件明细能排的列（此刻显示的才放进来）：full 完整表多订单、退款单、总钻石；drifted 多当前、差额；own 只看自己的人的「我的比例」；
 * costs 多分到、组件成本。「分成结构」是几个人的比例，不是一个量，不排。
 */
export function recordColumns(opts: { full: boolean; drifted: boolean; own: boolean; costs: boolean }): SortColumns<RecordSortKey> {
  return {
    name: ASC,
    account: ASC,
    ...(opts.full ? { orders: DESC, refunds: DESC, gross: DESC } : {}),
    refundDiamonds: DESC,
    net: DESC,
    ...(opts.drifted ? { live: DESC, diff: DESC } : {}),
    ...(opts.own ? { mine: DESC } : {}),
    ...(opts.costs ? { allotted: DESC, cost: DESC } : {}),
    earned: DESC,
  }
}

/**
 * 组件明细一行在某一列上的值。当前、差额只在算过之后流水变了的行有（别的行显示「—」）；组件成本按成本的数额排（表里写成负数，
 * 降序是成本最多的在前）；分得只有金额的行有值，进公账、待计算的是空值。
 */
export function recordSortValue(line: RecordLine, key: RecordSortKey): SortValue {
  const r = line.record
  switch (key) {
    case 'name':
      return componentName(r)
    case 'account':
      return rowLabel(r)
    case 'orders':
      return r.totals.order_count
    case 'refunds':
      return r.totals.refund_count
    case 'gross':
      return r.totals.gross_diamonds
    case 'refundDiamonds':
      return r.totals.refund_diamonds
    case 'net':
      return r.totals.net_diamonds
    case 'live':
      return recordDrift(r) === null ? null : r.live_net_diamonds
    case 'diff':
      return recordDrift(r)
    case 'mine':
      return r.shares.length === 0 ? null : r.shares.reduce((t, s) => t + s.ratio_bps, 0)
    case 'allotted':
      return r.allotted_fen
    case 'cost':
      return r.component_cost_fen
    case 'earned':
      return line.earned.kind !== 'amount' ? null : line.earned.fen
  }
}


/** 组件明细值相等时的先后：组件编号、平台。 */
export const recordTie = (line: RecordLine): string => `${line.record.component_id}-${line.record.platform}`

// ───────────────────────── 成员分成（概览、标签）、本期打款 ─────────────────────────

export type ShareSortKey = 'name' | 'earned' | 'paid' | 'unpaid' | 'share' | 'status'

/** 打款状态的先后：没付的在前，部分付的、付清的、不用打款的在后。 */
const SHARE_STATUS_RANK: Record<ShareStatus, number> = { unpaid: 0, partial: 1, paid: 2, none: 3 }

/** 成员分成的列（payout：有已付、未付、打款三列）。占比和应得是同一个顺序，照样能点。 */
export function shareColumns(payout: boolean): SortColumns<ShareSortKey> {
  return { name: ASC, earned: DESC, ...(payout ? { paid: DESC, unpaid: DESC, status: ASC } : {}), share: DESC }
}

/**
 * 成员分成一行的值：已付、未付看不到的（null）、占比没有条的（应得不是正数）是空值；打款状态看不到的是空值。
 */
export function memberShareSortValue(s: MemberShare, key: ShareSortKey): SortValue {
  switch (key) {
    case 'name':
      return s.member_name
    case 'earned':
      return s.earned_fen
    case 'paid':
      return s.paid_fen
    case 'unpaid':
      return s.unpaid_fen
    case 'share':
      return s.earned_fen > 0 ? s.earned_fen : null
    case 'status': {
      const status = shareStatus(s)
      return status === null ? null : SHARE_STATUS_RANK[status]
    }
  }
}

export type PayoutSortKey = ShareSortKey | 'balance'

/** 本期打款的一行：这一期的应得，加上这位成员此刻的结余（能看结余、取到了才有）。 */
export type PayoutLine = { share: MemberShare; balance: number | null }

export function payoutColumns(balance: boolean): SortColumns<PayoutSortKey> {
  return { name: ASC, earned: DESC, paid: DESC, unpaid: DESC, ...(balance ? { balance: DESC } : {}), status: ASC }
}

export function payoutSortValue(line: PayoutLine, key: PayoutSortKey): SortValue {
  return key === 'balance' ? line.balance : memberShareSortValue(line.share, key)
}

export type EstimateSortKey = 'name' | 'estimated' | 'share'

export const ESTIMATE_COLUMNS: SortColumns<EstimateSortKey> = { name: ASC, estimated: DESC, share: DESC }

/** 每人预估应得一行的值（占比只有预估为正的人有条）。 */
export function estimateMemberSortValue(m: { member_name: string; estimated_fen: number }, key: EstimateSortKey): SortValue {
  switch (key) {
    case 'name':
      return m.member_name
    case 'estimated':
      return m.estimated_fen
    case 'share':
      return m.estimated_fen > 0 ? m.estimated_fen : null
  }
}

// ───────────────────────── 各账号到账 ─────────────────────────

export type AccountSortKey = 'account' | 'total' | 'registered' | 'bank' | 'tax' | 'cost' | 'distributable' | 'company' | 'status'

/** 各账号到账一行：行、这一行的状态（结算期还没结束、没录到账的是 open）、名字（账号 · 平台）。 */
export type AccountLine = { row: AccountRow; state: BankState | 'open'; label: string }

/** 状态的先后：待录入、待核对在前，然后未结束、待计算、已计算，无流水在后。 */
const ACCOUNT_STATE_RANK: Record<AccountLine['state'], number> = { missing: 0, unverified: 1, open: 2, entered: 3, calculated: 4, idle: 5 }

/**
 * deductions：有扣除项的期（多税费、共有成本两列，两种钻石并成一列「参与 / 全部钻石」，按参与分成的排）。
 */
export function accountColumns(deductions: boolean): SortColumns<AccountSortKey> {
  return {
    account: ASC,
    ...(deductions ? {} : { total: DESC }),
    registered: DESC,
    bank: DESC,
    ...(deductions ? { tax: DESC, cost: DESC } : {}),
    distributable: DESC,
    company: DESC,
    status: ASC,
  }
}

/** 各账号到账一行的值：没录到账的税费和共有成本显示「—」，是空值；待算的是空值。 */
export function accountSortValue(line: AccountLine, key: AccountSortKey): SortValue {
  const r = line.row
  const deduction = (fen: number | null) => (r.bank_amount_fen === null ? null : fen)
  switch (key) {
    case 'account':
      return line.label
    case 'total':
      return r.total_diamonds
    case 'registered':
      return r.registered_diamonds
    case 'bank':
      return r.bank_amount_fen
    case 'tax':
      return deduction(r.tax_fen)
    case 'cost':
      return deduction(r.cost_fen)
    case 'distributable':
      return r.distributable_fen
    case 'company':
      return r.company_fen
    case 'status':
      return ACCOUNT_STATE_RANK[line.state]
  }
}

export const accountTie = (line: AccountLine): string => `${line.row.account_id}-${line.row.platform}`

// ───────────────────────── 每日数据 ─────────────────────────

export type DailySortKey = 'day' | 'orders' | 'refunds' | 'refundDiamonds' | 'net'

export const DAILY_COLUMNS: SortColumns<DailySortKey> = { day: DESC, orders: DESC, refunds: DESC, refundDiamonds: DESC, net: DESC }

export function dailySortValue(d: DayPoint, key: DailySortKey): SortValue {
  switch (key) {
    case 'day':
      return d.day
    case 'orders':
      return d.order_count
    case 'refunds':
      return d.refund_count
    case 'refundDiamonds':
      return d.refund_diamonds
    case 'net':
      return d.net_diamonds
  }
}

// ───────────────────────── 流水检查 ─────────────────────────

export type GapSortKey = 'account' | 'component' | 'days' | 'dates' | 'state'

export const GAP_COLUMNS: SortColumns<GapSortKey> = { account: ASC, component: ASC, days: DESC, dates: DESC, state: ASC }

const GAP_STATE_RANK: Record<GapLine['state'], number> = { blocking: 0, pending: 1, vanished: 2 }

/** 缺失流水一行的值：缺失日期按第一段的起始日。 */
export function gapSortValue(line: GapLine, key: GapSortKey): SortValue {
  switch (key) {
    case 'account':
      return rowLabel(line.row)
    case 'component':
      return componentName(line.gap)
    case 'days':
      return line.gap.missing_days
    case 'dates':
      return line.gap.ranges[0] ?? null
    case 'state':
      return GAP_STATE_RANK[line.state]
  }
}

export type DriftSortKey = 'account' | 'frozen' | 'live' | 'diff' | 'components'

export const DRIFT_COLUMNS: SortColumns<DriftSortKey> = { account: ASC, frozen: DESC, live: DESC, diff: DESC, components: DESC }

export function driftSortValue(row: AccountRow, key: DriftSortKey): SortValue {
  switch (key) {
    case 'account':
      return rowLabel(row)
    case 'frozen':
      return row.total_diamonds
    case 'live':
      return row.drift?.live_total_diamonds
    case 'diff':
      return row.drift?.diff_diamonds
    case 'components':
      return row.drift?.components
  }
}

export type LinkSortKey = 'account' | 'component' | 'day' | 'orders' | 'net' | 'disputes'

/** 争议关联日一行：所在的「账号 × 平台」和这一个关联日。 */
export type LinkLine = { row: AccountRow; link: LinkGap }

export const LINK_COLUMNS: SortColumns<LinkSortKey> = { account: ASC, component: ASC, day: DESC, orders: DESC, net: DESC, disputes: DESC }

/** 争议关联日一行的值：单数、净钻石按此刻的（箭头右边那个数）；对应的争议按最早那天。 */
export function linkSortValue(line: LinkLine, key: LinkSortKey): SortValue {
  const k = line.link
  switch (key) {
    case 'account':
      return rowLabel(line.row)
    case 'component':
      return componentName(k)
    case 'day':
      return k.day
    case 'orders':
      return k.new_orders
    case 'net':
      return k.new_net_diamonds
    case 'disputes':
      return k.disputes.map((d) => d.day).toSorted()[0] ?? null
  }
}

// ───────────────────────── 流水争议 ─────────────────────────

export type DisputeSortKey = 'account' | 'component' | 'day' | 'kind' | 'stored' | 'upstream' | 'fetched'

export const DISPUTE_COLUMNS: SortColumns<DisputeSortKey> = {
  account: ASC,
  component: ASC,
  day: DESC,
  kind: ASC,
  stored: DESC,
  upstream: DESC,
  fetched: DESC,
}

/** 流水争议一行的值：库里、上游按净钻石（下面那个数是单数）；库里没有这一天的是空值。 */
export function disputeSortValue(d: FlowDispute, key: DisputeSortKey): SortValue {
  switch (key) {
    case 'account':
      return rowLabel(d)
    case 'component':
      return componentName({ name: d.component_name, item_id: d.item_id })
    case 'day':
      return d.day
    case 'kind':
      return DISPUTE_KIND_LABEL[d.kind]
    case 'stored':
      return d.stored_missing ? null : d.stored.net_diamonds
    case 'upstream':
      return d.upstream.net_diamonds
    case 'fetched':
      return d.upstream_fetched_at
  }
}

// ───────────────────────── 网易结算单 ─────────────────────────

export type StatementSortKey = 'month' | 'account' | 'income' | 'tax' | 'playPlan' | 'incentive' | 'techFee' | 'diamonds' | 'ecoRate' | 'status' | 'type' | 'opTime'

export const STATEMENT_COLUMNS: SortColumns<StatementSortKey> = {
  month: DESC,
  account: ASC,
  income: DESC,
  tax: DESC,
  playPlan: DESC,
  incentive: DESC,
  techFee: DESC,
  diamonds: DESC,
  ecoRate: DESC,
  status: ASC,
  type: ASC,
  opTime: DESC,
}

/** 结算单状态的先后：失败的、待更正的在前，然后进行中的，已打款的在后。 */
const TONE_RANK = { bad: 0, warn: 1, neutral: 2, ok: 3 } as const

/** 结算单一行的值：生态费率按这一页选的时间窗（反推不出来的写原因，是空值）；出单时间是网易原文（空的是空值）。 */
export function statementSortValue(s: NeteaseStatement, key: StatementSortKey, window: StatementWindow): SortValue {
  switch (key) {
    case 'month':
      return s.month
    case 'account':
      return accountPlatform(s)
    case 'income':
      return s.income_fen
    case 'tax':
      return s.tax_fen
    case 'playPlan':
      return s.play_plan_fen
    case 'incentive':
      return s.incentive_fen
    case 'techFee':
      return s.tech_service_fee_fen
    case 'diamonds':
      return s.total_diamond
    case 'ecoRate': {
      const w = s.compare[window]
      return w.valid && w.eco_rate_ppm !== null ? w.eco_rate_ppm : null
    }
    case 'status': {
      const tone = statementStatus(s.status).tone
      return tone in TONE_RANK ? TONE_RANK[tone as keyof typeof TONE_RANK] : null
    }
    case 'type':
      return s.type ? payTypeLabel(s.type) : null
    case 'opTime':
      return s.op_time || null
  }
}

// ───────────────────────── 收益预估：模组收益明细、实际收益模组小结 ─────────────────────────

export type ModuleSortKey = 'name' | 'flow' | 'share' | 'returned' | 'incentive' | 'subtotal'

export const MODULE_COLUMNS: SortColumns<ModuleSortKey> = { name: ASC, flow: DESC, share: DESC, returned: DESC, incentive: DESC, subtotal: DESC }

/** 模组收益明细一行的值：名字没有时是作品 ID；返还、激励没有的显示「—」，按 0 排（它们是 0 元，不是不知道）。 */
export function moduleSortValue(r: ModuleRow, key: ModuleSortKey): SortValue {
  switch (key) {
    case 'name':
      return r.name || r.item_id
    case 'flow':
      return r.diamonds
    case 'share':
      return r.share_fen
    case 'returned':
      return r.return_fen
    case 'incentive':
      return r.incentive_fen
    case 'subtotal':
      return r.subtotal_fen
  }
}

export type ActualSortKey = 'name' | 'ratio' | 'share' | 'incentive' | 'subtotal' | 'diff'

export const ACTUAL_COLUMNS: SortColumns<ActualSortKey> = { name: ASC, ratio: DESC, share: DESC, incentive: DESC, subtotal: DESC, diff: DESC }

export function actualSortValue(r: ActualRow, key: ActualSortKey): SortValue {
  switch (key) {
    case 'name':
      return r.name
    case 'ratio':
      return r.income_share_bps
    case 'share':
      return r.share_fen
    case 'incentive':
      return r.incentive_fen
    case 'subtotal':
      return r.subtotal_fen
    case 'diff':
      return r.subtotal_fen - r.estimated_fen
  }
}

// ───────────────────────── 全部结算期 ─────────────────────────

export type PeriodSortKey = 'period' | 'status' | 'net' | 'amount' | 'calc'

export const PERIOD_COLUMNS: SortColumns<PeriodSortKey> = { period: DESC, status: ASC, net: DESC, amount: DESC, calc: ASC }

/**
 * 结算期一行的值。金额：能看全部的是已录入的到账，只看自己的是自己已计算的应得；还没开始的期没有净钻石；
 * 分成按已算的比例（还没结束、没有流水的是空值），第一次点算得最少的在前；状态按「要处理的在前」。
 */
export function periodSortValue(p: PeriodSummary, key: PeriodSortKey, ctx: { all: boolean; today: Day }): SortValue {
  switch (key) {
    case 'period':
      return p.year * 100 + p.month
    case 'status':
      return TONE_RANK[periodStatusTag(p, ctx.today).tone as keyof typeof TONE_RANK] ?? null
    case 'net':
      return isPeriodUpcoming(p, ctx.today) ? null : p.net_diamonds
    case 'amount':
      return periodAmount(p, ctx.all)
    case 'calc':
      return isPeriodOpen(p, ctx.today) || p.progress.rows === 0 ? null : p.progress.calculated / p.progress.rows
  }
}

/** 一期的金额一列：能看全部的是已录入的到账，只看自己的是自己已计算的应得；没有时为 null。 */
export function periodAmount(p: PeriodSummary, all: boolean): number | null {
  if (all) return listedBankTotal(p)
  return p.my_earned_fen === null || p.progress.calculated === 0 ? null : p.my_earned_fen
}
