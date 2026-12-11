/*
 * 把结算期导出成 CSV：UTF-8 带 BOM、CRLF 换行，Excel 双击就能正确显示中文。
 * 后端以后提供导出接口时，页面改成下载那个文件，这里就不用了。
 *
 * 不经过浮点：金额用 lib/format 的 fenToYuanInput（"6634.32"），钻石、订单是整数。
 * 防公式注入：规则与后端的 csvText 相同（lib/csv.ts：= + - @、全角的 ＝＋－＠、空白开头的前面加一个 '）。
 * 本文件只用相对路径 + .ts 导入运行时代码，node --test 可以直接加载。
 */
import type { UnixSeconds } from '@/types/common'
import type { AccountRow, MemberShare, PeriodDetail, RecordRow } from '@/types/periods'

import { csvText } from '../../lib/csv.ts'
import { fenToYuanInput, formatDateTime, formatSharePercent } from '../../lib/format.ts'
import { periodName } from '../../lib/period.ts'
import {
  BANK_STATE_TAG,
  bankState,
  componentName,
  earnedView,
  payoutVisible,
  platformLabel,
  recordDrift,
  shareParts,
} from './period-model.ts'

/** 原样写出的单元格（数字、金额、给 Excel 的文本数字）。 */
type Raw = { raw: string }
type Cell = string | number | null | Raw

const BOM = '﻿'
const EOL = '\r\n'

const amount = (fen: number | null): Cell => (fen === null ? null : { raw: fenToYuanInput(fen) })

/**
 * 19 位的作品 ID 让 Excel 当数字读会变成 4.62E+18、丢掉后几位；写成 ="…" 让它按文本显示。
 * 只对纯数字这么做（别的内容不会被当成公式）。
 */
const textNumber = (digits: string): Cell => (/^\d+$/.test(digits) ? { raw: `="${digits}"` } : digits)

/** 一个单元格的 CSV 写法。 */
export function csvCell(cell: Cell): string {
  if (cell === null) return ''
  if (typeof cell === 'number') return Number.isFinite(cell) ? String(cell) : ''
  if (typeof cell === 'object') return cell.raw.includes('"') ? `"${cell.raw.replaceAll('"', '""')}"` : cell.raw
  const guarded = csvText(cell)
  return /[",\r\n]/.test(guarded) ? `"${guarded.replaceAll('"', '""')}"` : guarded
}

function csvRow(cells: readonly Cell[]): string {
  return cells.map(csvCell).join(',')
}

export type CsvOptions = {
  /** 页面上显示的状态文字（「待录入到账」等）。 */
  statusLabel: string
  exportedAt: UnixSeconds
  /** 只有 income.view.own：没有各账号到账和公账，组件明细里是自己分到的部分。 */
  own: boolean
}

function memberRows(share: MemberShare): Cell[][] {
  const rows: Cell[][] = share.items.map((item) => [
    share.member_name,
    item.component_id === null ? '（不分组件，按平台）' : item.name || item.item_id,
    item.item_id ? textNumber(item.item_id) : null,
    item.account_label,
    platformLabel(item.platform),
    item.ratio_bps === null ? null : formatSharePercent(item.ratio_bps),
    amount(item.earned_fen),
    null,
    null,
  ])
  rows.push([`${share.member_name} 合计`, null, null, null, null, null, amount(share.earned_fen), amount(share.paid_fen), amount(share.unpaid_fen)])
  return rows
}

/** 「各账号到账」里流水那一列：齐全、缺几天（拦计算的）、争议几天、关联几天。 */
function coverageCell(a: AccountRow): string {
  if (!a.coverage) return ''
  const { incomplete, missing_days: missing, disputed_days: disputed, linked_days: linked } = a.coverage
  if (a.coverage.components === 0 && incomplete === 0 && disputed === 0 && linked === 0) return ''
  if (incomplete === 0 && disputed === 0 && linked === 0) return '齐全'
  const parts: string[] = []
  if (incomplete > 0) parts.push(`${incomplete} 个组件缺 ${missing} 天`)
  if (disputed > 0) parts.push(`争议 ${disputed} 天`)
  if (linked > 0) parts.push(`关联 ${linked} 天`)
  return parts.join('；')
}

/** 组件明细里「说明」一列：分得金额的说明、定格、没拉全的天数、算过之后变了多少。 */
function recordNote(r: RecordRow, view: ReturnType<typeof earnedView>): string | null {
  const parts: string[] = []
  if (view.kind === 'muted') parts.push(view.text)
  else if (r.frozen) parts.push('计算时定格')
  if (r.missing_days > 0) parts.push(`缺 ${r.missing_days} 天`)
  const drift = recordDrift(r)
  if (drift !== null) parts.push(`现在 ${r.live_net_diamonds ?? 0} 钻（计算后变了 ${drift > 0 ? '+' : ''}${drift}）`)
  return parts.length > 0 ? parts.join('；') : null
}

/** 税费、共有成本、组件成本一格：录了到账的行没有扣除时是 0；没录的空着。 */
const zeroIfBank = (a: AccountRow, fen: number | null) => (a.bank_amount_fen === null ? fen : (fen ?? 0))

/** 整个结算期的明细：概况、各账号到账（只有能看全部的人）、组件明细、成员分成。 */
export function buildPeriodCsv(detail: PeriodDetail, options: CsvOptions): string {
  const { period } = detail
  const rows: Cell[][] = [
    [`${periodName(period)} 结算期`, `${period.start_day} 至 ${period.end_day}（北京时间）`],
    ['状态', options.statusLabel],
    ['导出时间', `${formatDateTime(options.exportedAt)}（北京时间）`],
  ]
  if (options.own) rows.push(['说明', '只含你能看的组件和你自己的应得'])
  if (period.notes) rows.push(['备注', period.notes])

  if (!options.own) {
    rows.push([], ['各账号到账'])
    rows.push([
      '网易账号',
      '平台',
      '全部组件钻石',
      '参与分成钻石',
      '到账金额（元）',
      '税费（元）',
      '共有成本（元）',
      '组件成本（元）',
      '净额（元）',
      '可分配（元）',
      '进公账（元）',
      '状态',
      '流水',
      '计算后流水变化（钻）',
    ])
    const sum = { total: 0, registered: 0, bank: 0, tax: 0, cost: 0, componentCost: 0, net: 0, distributable: 0, company: 0 }
    for (const a of detail.accounts) {
      sum.total += a.total_diamonds
      sum.registered += a.registered_diamonds
      sum.bank += a.bank_amount_fen ?? 0
      sum.tax += a.tax_fen ?? 0
      sum.cost += a.cost_fen ?? 0
      sum.componentCost += a.component_cost_fen ?? 0
      sum.net += a.net_fen ?? a.bank_amount_fen ?? 0
      sum.distributable += a.distributable_fen ?? 0
      sum.company += a.company_fen ?? 0
      rows.push([
        a.account_label,
        platformLabel(a.platform),
        a.total_diamonds,
        a.registered_diamonds,
        amount(a.bank_amount_fen),
        amount(zeroIfBank(a, a.tax_fen)),
        amount(zeroIfBank(a, a.cost_fen)),
        amount(zeroIfBank(a, a.component_cost_fen)),
        amount(a.net_fen ?? a.bank_amount_fen),
        amount(a.distributable_fen),
        amount(a.company_fen),
        BANK_STATE_TAG[bankState(a)].label,
        coverageCell(a),
        a.drift && a.drift.components > 0 ? a.drift.diff_diamonds : null,
      ])
    }
    rows.push([
      '合计',
      null,
      sum.total,
      sum.registered,
      amount(sum.bank),
      amount(sum.tax),
      amount(sum.cost),
      amount(sum.componentCost),
      amount(sum.net),
      amount(sum.distributable),
      amount(sum.company),
      null,
      null,
      null,
    ])
  }

  rows.push([], ['组件明细'])
  rows.push([
    '组件',
    '作品 ID',
    '网易账号',
    '平台',
    '订单',
    '退款单',
    '总钻石',
    '退款钻石',
    '净钻石',
    options.own ? '我的比例' : '分成比例',
    options.own ? '我分到（元）' : '分得金额（元）',
    '说明',
  ])
  const own = options.own ? (detail.member_shares[0] ?? null) : undefined
  for (const r of detail.records) {
    const view = earnedView(r, { accounts: detail.accounts, own })
    rows.push([
      componentName(r),
      textNumber(r.item_id),
      r.account_label,
      platformLabel(r.platform),
      r.totals.order_count,
      r.totals.refund_count,
      r.totals.gross_diamonds,
      r.totals.refund_diamonds,
      r.totals.net_diamonds,
      r.shares.length > 0 ? shareParts(r.shares).join(' · ') : options.own ? null : '未设分成',
      view.kind === 'amount' ? amount(view.fen) : null,
      recordNote(r, view),
    ])
  }

  rows.push([], ['成员分成'])
  rows.push(['成员', '组件', '作品 ID', '网易账号', '平台', '比例', '应得（元）', '已付（元）', '未付（元）'])
  for (const share of detail.member_shares) rows.push(...memberRows(share))
  if (!options.own) rows.push(['公账', null, null, null, null, null, amount(detail.company_fen), null, null])
  if (detail.member_shares.length === 0) rows.push(['（还没有计算分成）'])
  // 已付、未付只给看得到那位成员打款或账目的人（否则为 null，两格空着）
  const visible = detail.member_shares.filter(payoutVisible).length
  if (visible > 0) rows.push(['说明', '已付、未付按「先打的款先抵最早的应得」分摊（打款记录按成员记、不挂在某一期上）'])
  if (visible < detail.member_shares.length) {
    rows.push([
      '说明',
      visible > 0
        ? '已付、未付空着的成员，你看不到他的打款情况（要有查看打款或查看结余的权限）'
        : '已付、未付要有查看打款或查看结余的权限才看得到，这里空着',
    ])
  }

  return BOM + rows.map(csvRow).join(EOL) + EOL
}

/** 下载用的文件名：「结算期-2026-11.csv」。 */
export function csvFileName(detail: Pick<PeriodDetail, 'period'>): string {
  return `结算期-${periodName(detail.period)}.csv`
}
