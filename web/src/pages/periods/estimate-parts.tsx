import { cn } from 'cn'
import { useId, useState } from 'react'
import type * as React from 'react'
import { Link } from 'react-router'

import { useAccess } from '@/app/access'
import { IconChevronDown } from '@/components/app/icons'
import { Num } from '@/components/app/num'
import { ShareBar } from '@/components/app/share-bar'
import { SortHead } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { CollapseRow } from '@/components/ui/collapse'
import { Popover, PopoverContent, PopoverTitle, PopoverTrigger } from '@/components/ui/popover'
import { Table, TableBody, TableCaption, TableCell, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { PLACEHOLDER, formatMonthDay, formatSharePercent, ratioBps } from '@/lib/format'
import type { AccountEstimate, Estimate, EstimateMember, EstimateModel } from '@/types/estimate'

import { accountPlatform, ecoRateText, flowGapFacts, incompleteAccounts, reversalText, WINDOW_LABEL } from './estimate-model'
import { componentName } from './period-model'
import { ESTIMATE_COLUMNS, estimateMemberSortValue } from './period-sort'

/*
 * 收益预估的展示件，收益速算卡片、收益详情和结算期页共用：标题旁的「预估」徽标、「流水不齐」、生态费率与来源（点开看往前
 * 找过的月份）、每人预估应得（可以展开到组件）。来源、时间窗、含不含激励都写成数据，不写说明。
 */

/** 面板标题：名字加一个「预估」徽标（在 h2 里，读出来是「本期收益 预估」）。 */
export function EstimateTitle({ children }: { children: React.ReactNode }) {
  return (
    <span className="inline-flex items-center gap-2">
      {children}
      <Badge>预估</Badge>
    </span>
  )
}

/** 「流水不齐」：提醒色的徽标，点开看哪些「账号 × 平台」缺哪些日子。periodId 给了时带一个去流水检查的链接。 */
export function FlowGapsBadge({ accounts, periodId }: { accounts: readonly AccountEstimate[]; periodId?: number }) {
  const bad = incompleteAccounts(accounts)
  if (bad.length === 0) return null
  return (
    <Popover>
      <PopoverTrigger render={<button type="button" aria-label="流水不齐" className="rounded-sm" />}>
        <StatusTag tone="warn">流水不齐</StatusTag>
      </PopoverTrigger>
      <PopoverContent align="end" className="flex w-80 flex-col gap-2 p-3">
        <PopoverTitle>流水不齐</PopoverTitle>
        <ul className="flex flex-col gap-2 text-sm">
          {bad.map((a) => (
            <li key={`${a.account_id}-${a.platform}`} className="flex flex-col gap-0.5">
              <span className="flex items-baseline justify-between gap-3">
                <span className="font-medium text-ink">{accountPlatform(a)}</span>
                <span className="text-xs text-ink3 tabular-nums">{flowGapFacts(a.flow)}</span>
              </span>
              {a.flow.gaps.map((g) => (
                <span key={g.component_id} className="flex items-baseline justify-between gap-3 text-xs">
                  <span className="min-w-0 truncate text-ink2">{componentName(g)}</span>
                  <span className="shrink-0 text-ink3 tabular-nums">{g.ranges.join('、')}</span>
                </span>
              ))}
            </li>
          ))}
        </ul>
        {periodId !== undefined && (
          <Link to={`/periods/${periodId}`} className="w-fit text-link text-xs">
            流水检查
          </Link>
        )}
      </PopoverContent>
    </Popover>
  )
}

/** 往前找过的月份：月份、时间窗的起止、A、W、反推出的费率（无效写原因）。 */
function LookbackTable({ model }: { model: EstimateModel }) {
  return (
    <table className="w-full text-xs tabular-nums">
      <caption className="sr-only">往前找过的月份的反推</caption>
      <thead>
        <tr className="text-left text-ink3">
          <th scope="col" className="pb-1 pr-2 font-normal">
            月份
          </th>
          <th scope="col" className="pb-1 pr-2 font-normal">
            时间窗
          </th>
          <th scope="col" className="pb-1 pr-2 text-right font-normal">
            A（元）
          </th>
          <th scope="col" className="pb-1 pr-2 text-right font-normal">
            W（元）
          </th>
          <th scope="col" className="pb-1 text-right font-normal">
            反推
          </th>
        </tr>
      </thead>
      <tbody>
        {model.lookback.map((r) => {
          const used = model.eco_rate_derived?.month === r.month
          return (
            <tr key={r.month} className={cn('border-t border-line', used && 'font-medium text-ink')}>
              <th scope="row" className="py-1 pr-2 text-left font-normal">
                {r.month}
              </th>
              <td className="py-1 pr-2 whitespace-nowrap text-ink2">{`${WINDOW_LABEL[r.window]} ${formatMonthDay(r.from)}~${formatMonthDay(r.to)}`}</td>
              <td className="py-1 pr-2 text-right">
                <Num value={r.a_fen} kind="fen" />
              </td>
              <td className="py-1 pr-2 text-right">
                <Num value={r.w_fen} kind="fen" />
              </td>
              <td className={cn('py-1 text-right whitespace-nowrap', !r.valid && 'text-ink3')}>{reversalText(r)}</td>
            </tr>
          )
        })}
      </tbody>
    </table>
  )
}

/** 生态费率与来源；自动的（反推、默认）点开看往前找过的月份。 */
export function EcoRate({ model }: { model: EstimateModel }) {
  const text = ecoRateText(model)
  if (model.lookback.length === 0) return <span className="whitespace-nowrap tabular-nums">{text}</span>
  return (
    <Popover>
      <PopoverTrigger
        render={
          <button
            type="button"
            aria-label={`生态费率 ${text}`}
            className="rounded-sm whitespace-nowrap tabular-nums underline decoration-line2 decoration-dotted underline-offset-3 hover:decoration-ink3"
          />
        }
      >
        {text}
      </PopoverTrigger>
      <PopoverContent align="start" className="flex w-[26rem] max-w-[calc(100vw-2rem)] flex-col gap-2 p-3">
        <PopoverTitle>生态费率 · 反推</PopoverTitle>
        <LookbackTable model={model} />
      </PopoverContent>
    </Popover>
  )
}

/** 展开、收起的小箭头（成员分成表里的同一种）。 */
function ExpandButton({ open, controls, onToggle, label }: { open: boolean; controls: string; onToggle: () => void; label: string }) {
  return (
    <button
      type="button"
      aria-expanded={open}
      aria-controls={open ? controls : undefined}
      aria-label={`${open ? '收起' : '展开'}${label}`}
      onClick={onToggle}
      className="-ml-1 inline-flex items-center rounded-sm px-1 hover:text-acc"
    >
      <IconChevronDown className={cn('size-3.5 text-ink3 transition-transform duration-(--dur-fast)', !open && '-rotate-90')} />
    </button>
  )
}

type Breakdown = { key: string; what: string; title?: string; where: string; ratio: string; fen: number }

function BreakdownRow({ open, id, items, colSpan }: { open: boolean; id: string; items: readonly Breakdown[]; colSpan: number }) {
  return (
    <CollapseRow open={open} id={id} colSpan={colSpan} bodyClassName="bg-bg px-(--panel-x) py-2 text-sm whitespace-normal">
      <BreakdownTable items={items} />
    </CollapseRow>
  )
}

function BreakdownTable({ items }: { items: readonly Breakdown[] }) {
  return (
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
            <th scope="row" className="py-1.5 pr-3 text-left font-normal text-ink" title={item.title}>
              {item.what}
            </th>
            <td className="py-1.5 pr-3 whitespace-nowrap text-ink2">{item.where}</td>
            <td className="py-1.5 pr-3 text-right whitespace-nowrap text-ink2 tabular-nums">{item.ratio}</td>
            <td className="py-1.5 text-right">
              <Num value={item.fen} kind="fen" />
            </td>
          </tr>
        ))}
      </tbody>
    </table>
  )
}

const memberItems = (m: EstimateMember): Breakdown[] =>
  m.items.map((it) => ({
    key: `${it.component_id}-${it.platform}`,
    what: componentName(it),
    title: it.item_id,
    where: accountPlatform(it),
    ratio: formatSharePercent(it.ratio_bps),
    fen: it.estimated_fen,
  }))

/** 公账来自哪些「账号 × 手机版」：模型里留在公账的部分（没设比例的组件那份）。 */
const companyItems = (accounts: readonly AccountEstimate[]): Breakdown[] =>
  accounts.flatMap((a) =>
    a.model && a.model.company_fen !== 0
      ? [{ key: `${a.account_id}-${a.platform}`, what: '不参与分成的部分', where: accountPlatform(a), ratio: PLACEHOLDER, fen: a.model.company_fen }]
      : [],
  )

function MemberLink({ member }: { member: Pick<EstimateMember, 'member_id' | 'member_name'> }) {
  const can = useAccess()
  if (!can('members')) return <>{member.member_name}</>
  return (
    <Link to={`/members/${member.member_id}`} className="rounded-sm hover:underline">
      {member.member_name}
    </Link>
  )
}

function MemberRow({ name, fen, share, items, muted = false }: { name: React.ReactNode; fen: number; share: number | null; items: Breakdown[]; muted?: boolean }) {
  const [open, setOpen] = useState(false)
  const id = useId()
  return (
    <>
      <TableRow>
        <TableRowHeader className={muted ? 'font-normal text-ink2' : undefined}>
          <span className="inline-flex items-center gap-1">
            <ExpandButton open={open} controls={id} onToggle={() => setOpen((v) => !v)} label="明细" />
            {name}
          </span>
        </TableRowHeader>
        <TableCell numeric className={muted ? 'text-ink2' : undefined}>
          <Num value={fen} kind="fen" />
        </TableCell>
        <TableCell>{share === null ? null : <ShareBar bps={share} showValue />}</TableCell>
      </TableRow>
      <BreakdownRow open={open} id={id} items={items} colSpan={3} />
    </>
  )
}

/** 每人预估应得（照「成员分成」表）：成员、预估应得、占比，可以展开到组件；能看全部的人另有公账一行。 */
export function EstimateMembersTable({ estimate, caption }: { estimate: Estimate; caption: string }) {
  const distributed = estimate.members.reduce((t, m) => t + Math.max(0, m.estimated_fen), 0)
  const company = companyItems(estimate.accounts)
  // 公账那一行不参与排序，留在最后
  const sort = useTableSort('estimate_sort', ESTIMATE_COLUMNS)
  const members = sort.apply(estimate.members, estimateMemberSortValue, (m) => m.member_id)
  return (
    <Table density="compact">
      <TableCaption>{caption}</TableCaption>
      <TableHeader>
        <TableRow>
          <SortHead by={sort} col="name">
            成员
          </SortHead>
          <SortHead by={sort} col="estimated" numeric>
            预估应得（元）
          </SortHead>
          <SortHead by={sort} col="share">
            占比
          </SortHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {members.map((m) => (
          <MemberRow
            key={m.member_id}
            name={<MemberLink member={m} />}
            fen={m.estimated_fen}
            share={m.estimated_fen > 0 ? ratioBps(m.estimated_fen, distributed) : null}
            items={memberItems(m)}
          />
        ))}
        {estimate.company_fen !== null && company.length > 0 && <MemberRow name="公账" fen={estimate.company_fen} share={null} items={company} muted />}
      </TableBody>
    </Table>
  )
}
