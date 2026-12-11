import { cn } from 'cn'
import { useId, useState } from 'react'
import type * as React from 'react'
import { Link } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { useAccess } from '@/app/access'
import { StateLine } from '@/components/app/empty-state'
import { Hint } from '@/components/app/hint'
import { IconChevronDown } from '@/components/app/icons'
import { Num } from '@/components/app/num'
import { Panel, PanelHeader } from '@/components/app/panel'
import { ShareBar } from '@/components/app/share-bar'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Table, TableBody, TableCaption, TableCell, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { dayOf } from '@/lib/bjtime'
import { PLACEHOLDER, formatMonthDay, formatSharePercent, ratioBps } from '@/lib/format'
import { periodName } from '@/lib/period'
import type { Day } from '@/types/common'
import type { MemberShare, PeriodDetail } from '@/types/periods'

import {
  PAYOUT_HIDDEN,
  PAYOUT_HIDDEN_NOTE,
  SHARE_STATUS_TAG,
  bankState,
  componentName,
  payoutVisible,
  rowLabel,
  shareStatus,
  sharesNote,
} from './period-model'
import { memberShareSortValue, shareColumns } from './period-sort'

/**
 * 看不到这位成员打款情况的那一格（已付、未付、打款标签）：「—」，鼠标和读屏说明原因。
 * 服务端对没有打款、账目查看权限的人给 null，不能当成 0 显示。打款标签那边也用它。
 */
export function HiddenPayout() {
  return (
    <span className="text-ink3" title={PAYOUT_HIDDEN}>
      {PLACEHOLDER}
      <span className="sr-only">{`（${PAYOUT_HIDDEN}）`}</span>
    </span>
  )
}

/** 标题旁的小字：算到哪一步了（已计算几项 / 共几项）。 */
function progressText(detail: PeriodDetail): string | undefined {
  const { rows, calculated } = detail.progress
  if (rows === 0) return undefined
  if (calculated === 0) return '未计算'
  return calculated < rows ? `已计算 ${calculated}/${rows}` : '已全部计算'
}

/** 还没有应得时的一行。结算期还没结束时写结束日。 */
function NoShares({ all, period, today }: { all: boolean; period: PeriodDetail['period']; today: Day }) {
  if (today <= period.end_day) return <StateLine>{`本期 ${formatMonthDay(period.end_day)} 结束`}</StateLine>
  return <StateLine>{all ? '未计算' : '无应得'}</StateLine>
}

/** 表格最后一行的内容（sharesNote）。还没有任何应得时，空状态已经写了，不再重复。 */
function pendingLine(detail: PeriodDetail, empty: boolean, today: Day): string | null {
  return empty ? null : sharesNote(detail, today)
}

/** 表格最后一行：还没并进应得的账号（待录入、待计算）或者结束日。 */
export function PendingRow({ text, colSpan }: { text: string; colSpan: number }) {
  return (
    <TableRow className="[tbody>&]:hover:bg-transparent">
      <TableCell colSpan={colSpan} className="text-xs whitespace-normal text-ink3 tabular-nums">
        {text}
      </TableCell>
    </TableRow>
  )
}

/** 成员名：能看成员页的人点得进去。 */
function MemberName({ share }: { share: Pick<MemberShare, 'member_id' | 'member_name'> }) {
  const can = useAccess()
  if (!can('members')) return <>{share.member_name}</>
  return (
    <Link to={`/members/${share.member_id}`} className="rounded-sm hover:underline">
      {share.member_name}
    </Link>
  )
}

/** 稿 B 右上「成员分成」：每人应得 + 公账；只看自己的人是「我的应得」。 */
export function MemberSharesPanel({ detail, className }: { detail: PeriodDetail; className?: string }) {
  const can = useAccess()
  const all = can('incomeAll')
  const today = dayOf(liveNowSeconds())
  const shares = detail.member_shares
  const empty = shares.length === 0 && !(all && detail.company_fen !== 0)
  const pending = pendingLine(detail, empty, today)
  // 和「成员分成」标签共用地址栏的 shares_sort；公账、还没并进来的那一行不参与排序，留在最后
  const sort = useTableSort('shares_sort', { name: 'asc', earned: 'desc' })
  const rows = sort.apply(shares, memberShareSortValue, (s) => s.member_id)
  return (
    <Panel className={className}>
      <PanelHeader title={all ? '成员分成' : '我的应得'} actions={progressText(detail)} />
      {empty ? (
        <NoShares all={all} period={detail.period} today={today} />
      ) : (
        <Table density="compact">
          <TableCaption>{`${periodName(detail.period)} 结算期每人应得`}</TableCaption>
          <TableHeader>
            <TableRow>
              <SortHead by={sort} col="name">
                成员
              </SortHead>
              <SortHead by={sort} col="earned" numeric>
                本期应得（元）
              </SortHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((s) => (
              <TableRow key={s.member_id}>
                <TableRowHeader>
                  <MemberName share={s} />
                </TableRowHeader>
                <TableCell numeric>
                  <Num value={s.earned_fen} kind="fen" negative="bad" />
                </TableCell>
              </TableRow>
            ))}
            {all && (
              <TableRow>
                <TableRowHeader className="font-normal text-ink2">公账</TableRowHeader>
                <TableCell numeric className="text-ink2">
                  <Num value={detail.company_fen} kind="fen" />
                </TableCell>
              </TableRow>
            )}
            {pending && <PendingRow text={pending} colSpan={2} />}
          </TableBody>
        </Table>
      )}
    </Panel>
  )
}

type Breakdown = { key: string; what: string; where: string; ratio: string; fen: number }

function memberBreakdown(share: MemberShare): Breakdown[] {
  return share.items.map((item, i) => ({
    key: `${item.component_id ?? 'none'}-${item.platform}-${i}`,
    what: item.component_id === null ? '不分组件（按平台合计）' : componentName(item),
    where: rowLabel(item),
    ratio: item.ratio_bps === null ? '—' : formatSharePercent(item.ratio_bps),
    fen: item.earned_fen,
  }))
}

/** 公账来自哪里：各个已计算的「账号 × 平台」留下的部分（没设比例的组件那份）。 */
function companyBreakdown(detail: PeriodDetail): Breakdown[] {
  return detail.accounts
    .filter((a) => bankState(a) === 'calculated' && (a.company_fen ?? 0) !== 0)
    .map((a) => {
      const names = detail.records
        .filter((r) => r.account_id === a.account_id && r.platform === a.platform && r.frozen && r.earned_fen === null && r.totals.net_diamonds > 0)
        .map(componentName)
      return {
        key: `${a.account_id}-${a.platform}`,
        what: names.length > 0 ? names.join('、') : '不参与分成的部分',
        where: rowLabel(a),
        ratio: '—',
        fen: a.company_fen ?? 0,
      }
    })
}

/** 展开后的一行：这个人（或公账）的钱来自哪些组件。 */
function BreakdownRow({ id, items, colSpan }: { id: string; items: Breakdown[]; colSpan: number }) {
  return (
    <TableRow id={id} className="[tbody>&]:hover:bg-transparent">
      <TableCell colSpan={colSpan} className="bg-bg px-(--panel-x) py-2 whitespace-normal">
        <table className="w-full border-collapse text-sm">
          <thead>
            <tr className="text-left text-xs text-ink3">
              <th scope="col" className="py-1 pr-3 font-medium">
                组件
              </th>
              <th scope="col" className="py-1 pr-3 font-medium">
                账号 · 平台
              </th>
              <th scope="col" className="py-1 pr-3 text-right font-medium">
                比例
              </th>
              <th scope="col" className="py-1 text-right font-medium">
                金额（元）
              </th>
            </tr>
          </thead>
          <tbody>
            {items.map((item) => (
              <tr key={item.key} className="border-t border-line">
                <th scope="row" className="py-1.5 pr-3 text-left font-normal text-ink">
                  {item.what}
                </th>
                <td className="py-1.5 pr-3 whitespace-nowrap text-ink2">{item.where}</td>
                <td className="py-1.5 pr-3 text-right whitespace-nowrap text-ink2 tabular-nums">{item.ratio}</td>
                <td className="py-1.5 text-right">
                  <Num value={item.fen} kind="fen" negative="bad" />
                </td>
              </tr>
            ))}
          </tbody>
        </table>
      </TableCell>
    </TableRow>
  )
}

type ExpandableRowProps = {
  name: React.ReactNode
  fen: number
  /** 占已分配总额的万分比；公账那一行不画。 */
  share: number | null
  items: Breakdown[]
  /** 这一期的应得打没打（服务端按先后分摊，看不到的是 null）；公账那一行没有。 */
  payout: Pick<MemberShare, 'earned_fen' | 'paid_fen' | 'unpaid_fen'> | null
  /** 有已付、未付、打款三列（谁的打款情况都看不到时整列不要）。 */
  payoutColumns: boolean
  muted?: boolean
  defaultOpen?: boolean
}

/** 已付或未付一格：公账那一行空着，看不到的是「—」。 */
function PayoutAmount({ payout, pick }: { payout: ExpandableRowProps['payout']; pick: 'paid_fen' | 'unpaid_fen' }) {
  if (!payout) return null
  const fen = payout[pick]
  return fen === null ? <HiddenPayout /> : <Num value={fen} kind="fen" />
}

function ExpandableRow({ name, fen, share, items, payout, payoutColumns, muted = false, defaultOpen = false }: ExpandableRowProps) {
  const [open, setOpen] = useState(defaultOpen)
  const id = useId()
  const status = payout ? shareStatus(payout) : null
  const tag = status ? SHARE_STATUS_TAG[status] : null
  return (
    <>
      <TableRow>
        <TableRowHeader className={muted ? 'font-normal text-ink2' : undefined}>
          <span className="inline-flex items-center gap-1">
            <button
              type="button"
              aria-expanded={open}
              aria-controls={open ? id : undefined}
              aria-label={open ? '收起明细' : '展开明细'}
              onClick={() => setOpen((v) => !v)}
              className="-ml-1 inline-flex items-center rounded-sm px-1 hover:text-acc"
            >
              <IconChevronDown className={cn('size-3.5 text-ink3 transition-transform duration-150', !open && '-rotate-90')} />
            </button>
            {name}
          </span>
        </TableRowHeader>
        <TableCell numeric className={muted ? 'text-ink2' : undefined}>
          <Num value={fen} kind="fen" negative="bad" />
        </TableCell>
        {payoutColumns && (
          <>
            <TableCell numeric className="text-ink2">
              <PayoutAmount payout={payout} pick="paid_fen" />
            </TableCell>
            <TableCell numeric>
              <PayoutAmount payout={payout} pick="unpaid_fen" />
            </TableCell>
          </>
        )}
        <TableCell>{share === null ? null : <ShareBar bps={share} showValue />}</TableCell>
        {payoutColumns && (
          <TableCell>
            {tag ? (
              <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
            ) : payout ? (
              <HiddenPayout />
            ) : (
              <span className="text-ink3">{items.length} 笔</span>
            )}
          </TableCell>
        )}
      </TableRow>
      {open && <BreakdownRow id={id} items={items} colSpan={payoutColumns ? 6 : 3} />}
    </>
  )
}

/** 「成员分成」标签：每人应得、这一期的应得已付未付（服务端分摊），点开看来自哪些组件、哪个平台、按多少比例。 */
export function MemberSharesTab({ detail }: { detail: PeriodDetail }) {
  const can = useAccess()
  const all = can('incomeAll')
  const today = dayOf(liveNowSeconds())
  const shares = detail.member_shares
  const distributed = shares.reduce((t, s) => t + Math.max(0, s.earned_fen), 0)
  const company = all ? companyBreakdown(detail) : []
  const empty = shares.length === 0 && company.length === 0
  const pending = pendingLine(detail, empty, today)
  // 已付、未付是打款的情况，要有打款或结余的查看权限：谁的都看不到时这三列整个不要，只看得到一部分人的，别人那几格是「—」
  const payoutColumns = shares.some(payoutVisible)
  const hiddenPayouts = payoutColumns && shares.some((s) => !payoutVisible(s))
  const sort = useTableSort('shares_sort', shareColumns(payoutColumns))
  const rows = sort.apply(shares, memberShareSortValue, (s) => s.member_id)
  return (
    <Panel>
      <PanelHeader
        title={all ? '成员分成' : '我的应得'}
        description={progressText(detail)}
        actions={
          <>
            {payoutColumns && <Hint label="已付、未付的口径">打款按先后依次抵扣最早的应得，多打的不记到任何一期</Hint>}
            {hiddenPayouts && <Hint label="已付、未付为「—」">{PAYOUT_HIDDEN_NOTE}</Hint>}
            {can('payments') && (
              <Link to={{ search: '?tab=payout' }} className="text-link">
                打款
              </Link>
            )}
          </>
        }
      />
      {empty ? (
        <NoShares all={all} period={detail.period} today={today} />
      ) : (
        <>
          <SortBar by={sort} labels={{ name: '成员', earned: '本期应得（元）', paid: '已付（元）', unpaid: '未付（元）', share: '占比', status: '打款' }} />
          <Table density="compact" stickyFirst>
            <TableCaption>
              {payoutColumns
                ? `${periodName(detail.period)} 结算期每人应得、已付、未付，可以展开看来自哪些组件`
                : `${periodName(detail.period)} 结算期每人应得，可以展开看来自哪些组件`}
            </TableCaption>
            <TableHeader>
              <TableRow>
                <SortHead by={sort} col="name">
                  成员
                </SortHead>
                <SortHead by={sort} col="earned" numeric>
                  本期应得（元）
                </SortHead>
                {payoutColumns && (
                  <SortHead by={sort} col="paid" numeric>
                    已付（元）
                  </SortHead>
                )}
                {payoutColumns && (
                  <SortHead by={sort} col="unpaid" numeric>
                    未付（元）
                  </SortHead>
                )}
                <SortHead by={sort} col="share">
                  占比
                </SortHead>
                {payoutColumns && (
                  <SortHead by={sort} col="status">
                    打款
                  </SortHead>
                )}
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((s) => (
                <ExpandableRow
                  key={s.member_id}
                  name={<MemberName share={s} />}
                  fen={s.earned_fen}
                  share={s.earned_fen > 0 ? ratioBps(s.earned_fen, distributed) : null}
                  items={memberBreakdown(s)}
                  payout={s}
                  payoutColumns={payoutColumns}
                  defaultOpen={!all}
                />
              ))}
              {all && company.length > 0 && (
                <ExpandableRow
                  name="公账"
                  fen={detail.company_fen}
                  share={null}
                  items={company}
                  payout={null}
                  payoutColumns={payoutColumns}
                  muted
                />
              )}
              {pending && <PendingRow text={pending} colSpan={payoutColumns ? 6 : 3} />}
            </TableBody>
          </Table>
        </>
      )}
    </Panel>
  )
}
