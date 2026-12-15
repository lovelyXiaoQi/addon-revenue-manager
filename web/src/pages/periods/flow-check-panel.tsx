import { useQuery } from '@tanstack/react-query'
import { useState, type ReactNode } from 'react'
import { Link, useSearchParams } from 'react-router'

import { periodsQuery } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { NARROW_QUERY } from '@/components/app/breakpoints'
import { Hint } from '@/components/app/hint'
import { Num } from '@/components/app/num'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Button } from '@/components/ui/button'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { formatInteger, formatMonthDay, formatNumber } from '@/lib/format'
import { periodName } from '@/lib/period'
import { useMediaQuery } from '@/pages/components/use-media-query'
import { SyncVanishedDialog } from '@/pages/components/sync-vanished-dialog'
import { useVanishedSync, type VanishedTarget } from '@/pages/components/use-vanished-sync'
import { gapRangeBounds } from '@/pages/components/vanished-model'
import type { AccountRow, LinkGap, PeriodDetail } from '@/types/periods'

import { disputesLink, movedText, periodDisputedDays } from './dispute-model'
import { DisputesTable } from './disputes-table'
import { componentName, flowCheck, gapDaysText, gapLines, rowLabel, type GapLine } from './period-model'
import { DRIFT_COLUMNS, GAP_COLUMNS, LINK_COLUMNS, driftSortValue, gapSortValue, linkSortValue } from './period-sort'
import { SyncPeriodButton } from './period-sync-notice'
import type { PeriodSync } from './use-period-sync'

/*
 * 概览里的「流水检查」（只有能看全部的人，数据来自详情的 accounts[].coverage / drift），三张表：
 * - 缺失流水：每个「账号 × 平台 × 组件」一行，缺几天、哪几天、状态——拦不拦看 gap.blocking：录了到账的「阻断计算」（先重新拉取
 *   这一期，补不上的计算时确认照算），没录的「待补拉」，只提醒的「已消失 · 不阻断」排在后面；已经消失又卖过的作品在消失那天
 *   之前的缺口照样阻断，组件名后面标「作品已消失」；
 * - 计算后流水变动：定格 / 实时 / 差额。分成仍按定格的数字，要不要重新计算由人决定，页面不自动做任何事；
 * - 流水争议（disputes-table）：没有争议时不出现；地址里带 ?disputes=1（流水页、组件流水页签的入口）时滚到这张表；
 * - 争议关联日：这一期里订单变多过、而那批争议（可能在别的期）挂着期间、还没裁决完的日子，同样拦计算；每行写变多之前和此刻的
 *   单数、净钻石，对应的争议在哪一期哪天，点了去那一期的争议表。没有时不出现；
 * 缺失流水表里已经消失、拦计算的行（卖过的在消失那天及之前的缺口）有「补拉…」（要 sync.manage）：定时拉取不再拉它，按日期段
 *   定向补拉（POST /api/components/{id}/sync-vanished），日期段默认取这一行缺失的范围；
 * 这一期还没结束时写实际的结束日和剩几天。都没有要说的（拉全了、没变、已经结束）就整块不显示。
 *
 * 要不要拦计算只看各行的 coverage，不看页头的拉取情况（sync）：sync 不算停用的网易账号下的组件，计算前的检查照样算，
 * 所以页头可能显示拉全了、计算却会被拒。停用的账号那一行按后端给的 account_active 直接标出来（不要求看的人有网易账号页的权限）。
 */

const GAP_STATE: Record<GapLine['state'], { tone: 'bad' | 'warn' | 'neutral'; label: string }> = {
  blocking: { tone: 'bad', label: '阻断计算' },
  pending: { tone: 'warn', label: '待补拉' },
  vanished: { tone: 'neutral', label: '已消失 · 不阻断' },
}

/** 已经消失、拦计算的那一行能补拉（定时拉取不再拉它）。 */
const vanishedBlocking = (line: GapLine) => line.gap.vanished && line.gap.blocking

function GapTable({
  lines,
  unlisted,
  year,
  onPull,
}: {
  lines: GapLine[]
  unlisted: number
  year: number
  /** 补拉一行（有 sync.manage 时才给）。 */
  onPull: ((line: GapLine) => void) | null
}) {
  const can = useAccess()
  // 手机宽度下横着滚时固定首列（宽屏照旧，不多一条分隔线）
  const narrow = useMediaQuery(NARROW_QUERY)
  const action = onPull !== null && lines.some(vanishedBlocking)
  // 默认拦计算的在前（gapLines 的先后）
  const sort = useTableSort('gaps_sort', GAP_COLUMNS)
  const rows = sort.apply(lines, gapSortValue, (l) => `${l.row.account_id}-${l.row.platform}-${l.gap.component_id}-${l.gap.blocking ? 'b' : 'r'}`)
  return (
    <>
      <SortBar by={sort} labels={{ account: '账号 · 平台', component: '组件', days: '缺失（天）', dates: '缺失日期', state: '状态' }} />
      <Table density="compact" stickyFirst={narrow}>
        <TableCaption>缺失流水</TableCaption>
        <TableHeader>
          <TableRow>
            <SortHead by={sort} col="account">
              账号 · 平台
            </SortHead>
            <SortHead by={sort} col="component">
              组件
            </SortHead>
            <SortHead by={sort} col="days" numeric>
              缺失（天）
            </SortHead>
            <SortHead by={sort} col="dates">
              缺失日期
            </SortHead>
            <SortHead by={sort} col="state">
              状态
            </SortHead>
            {action && (
              <TableHead className="w-0">
                <span className="sr-only">操作</span>
              </TableHead>
            )}
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map(({ row, gap, state }) => (
            <TableRow key={`${row.account_id}-${row.platform}-${gap.component_id}-${gap.blocking ? 'b' : 'r'}`}>
              <TableRowHeader className="font-normal whitespace-nowrap">
                {rowLabel(row)}
                {!row.account_active && <StatusTag status="disabled" className="ml-1.5" />}
                {/* 手机宽度下状态列在很右边，跟在固定的首列里也写一份 */}
                <span className="mt-0.5 flex sm:hidden">
                  <StatusTag tone={GAP_STATE[state].tone}>{GAP_STATE[state].label}</StatusTag>
                </span>
              </TableRowHeader>
              <TableCell>
                {can('components') ? (
                  <Link to={`/components/${gap.component_id}?tab=sync`} className="text-link">
                    {componentName(gap)}
                  </Link>
                ) : (
                  componentName(gap)
                )}
                <span className="ml-1.5 text-xs text-ink3 tabular-nums">{gap.item_id}</span>
                {gap.vanished && state !== 'vanished' && <StatusTag status="vanished" className="ml-1.5" />}
                {gap.unregistered && <StatusTag status="unshared" className="ml-1.5" />}
              </TableCell>
              <TableCell numeric>
                <Num value={gap.missing_days} />
              </TableCell>
              <TableCell className="text-ink2 tabular-nums">{gapDaysText(gap, year, 5)}</TableCell>
              <TableCell>
                <StatusTag tone={GAP_STATE[state].tone}>{GAP_STATE[state].label}</StatusTag>
              </TableCell>
              {action && (
                <TableCell className="text-right">
                  {onPull && vanishedBlocking({ row, gap, state }) && (
                    <Button size="xs" onClick={() => onPull({ row, gap, state })} aria-label={`补拉 ${componentName(gap)} ${rowLabel(row)}`}>
                      补拉…
                    </Button>
                  )}
                </TableCell>
              )}
            </TableRow>
          ))}
          {unlisted > 0 && (
            <TableRow className="hover:bg-transparent">
              <TableCell colSpan={action ? 6 : 5} className="text-xs text-ink3">{`另有 ${formatInteger(unlisted)} 个组件未列出`}</TableCell>
            </TableRow>
          )}
        </TableBody>
      </Table>
    </>
  )
}

function DriftTable({ detail }: { detail: PeriodDetail }) {
  const sort = useTableSort('drift_sort', DRIFT_COLUMNS)
  const rows = sort.apply(flowCheck(detail).drifted, driftSortValue, (r) => `${r.account_id}-${r.platform}`)
  return (
    <>
      <SortBar by={sort} labels={{ account: '账号 · 平台', frozen: '定格净钻石', live: '实时净钻石', diff: '差额', components: '变动组件' }} />
      <Table density="compact">
        <TableCaption>计算后流水变动</TableCaption>
        <TableHeader>
          <TableRow>
            <SortHead by={sort} col="account">
              账号 · 平台
            </SortHead>
            <SortHead by={sort} col="frozen" numeric>
              定格净钻石
            </SortHead>
            <SortHead by={sort} col="live" numeric>
              实时净钻石
            </SortHead>
            <SortHead by={sort} col="diff" numeric>
              差额
            </SortHead>
            <SortHead by={sort} col="components" numeric>
              变动组件
            </SortHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((row) => (
            <TableRow key={`${row.account_id}-${row.platform}`}>
              <TableRowHeader className="font-normal whitespace-nowrap">{rowLabel(row)}</TableRowHeader>
              <TableCell numeric>
                <Num value={row.total_diamonds} kind="diamonds" />
              </TableCell>
              <TableCell numeric>
                <Num value={row.drift?.live_total_diamonds} kind="diamonds" />
              </TableCell>
              <TableCell numeric>
                <Num value={row.drift?.diff_diamonds} kind="diamonds" signed negative="bad" />
              </TableCell>
              <TableCell numeric>
                <Num value={row.drift?.components} />
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    </>
  )
}

/** 关联日对应的争议在哪：同一期的点了去这一页的争议表，别的期的点了去那一期的争议表（找不到那一期时只写字）。 */
function LinkDisputes({ link, period, year }: { link: LinkGap; period: { id: number; name: string }; year: number }) {
  const periods = useQuery({ ...periodsQuery(), enabled: link.disputes.some((d) => d.period !== '' && d.period !== period.name) })
  const groups = new Map<string, string[]>()
  for (const d of link.disputes) groups.set(d.period, [...(groups.get(d.period) ?? []), d.day.slice(0, 4) === String(year) ? formatMonthDay(d.day) : d.day])
  return (
    <span className="flex flex-wrap gap-x-2">
      {[...groups.entries()].map(([name, days]) => {
        const text = name === '' || name === period.name ? days.join('、') : `${name} 期 ${days.join('、')}`
        const id = name === period.name ? period.id : periods.data?.find((x) => periodName(x) === name)?.id
        return id === undefined ? (
          <span key={name}>{text}</span>
        ) : (
          <Link key={name} to={disputesLink(id)} className="text-link">
            {text}
          </Link>
        )
      })}
    </span>
  )
}

/** 争议关联日：每个关联日一行，变多之前和此刻的单数、净钻石，对应的争议在哪一期哪天。 */
function LinksTable({ rows, period, year, unlisted }: { rows: readonly AccountRow[]; period: { id: number; name: string }; year: number; unlisted: number }) {
  const sort = useTableSort('links_sort', LINK_COLUMNS)
  const narrow = useMediaQuery(NARROW_QUERY)
  const lines = sort.apply(
    rows.flatMap((row) => (row.coverage?.links ?? []).map((link) => ({ row, link }))),
    linkSortValue,
    ({ row, link: k }) => `${row.account_id}-${row.platform}-${k.batch}-${k.component_id}-${k.day}`,
  )
  return (
    <>
      <SortBar by={sort} labels={{ account: '账号 · 平台', component: '组件', day: '日期', orders: '单数', net: '净钻石', disputes: '对应的争议' }} />
      <Table density="compact" stickyFirst={narrow}>
        <TableCaption>争议关联日</TableCaption>
        <TableHeader>
          <TableRow>
            <SortHead by={sort} col="account">
              账号 · 平台
            </SortHead>
            <SortHead by={sort} col="component">
              组件
            </SortHead>
            <SortHead by={sort} col="day">
              日期
            </SortHead>
            <SortHead by={sort} col="orders" numeric>
              单数
            </SortHead>
            <SortHead by={sort} col="net" numeric>
              净钻石
            </SortHead>
            <SortHead by={sort} col="disputes">
              对应的争议
            </SortHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {lines.map(({ row, link: k }) => (
            <TableRow key={`${row.account_id}-${row.platform}-${k.batch}-${k.component_id}-${k.day}`}>
              <TableRowHeader className="font-normal whitespace-nowrap">{rowLabel(row)}</TableRowHeader>
              <TableCell>
                {componentName(k)}
                <span className="ml-1.5 text-xs text-ink3 tabular-nums">{k.item_id}</span>
              </TableCell>
              <TableCell className="tabular-nums">{k.day.slice(0, 4) === String(year) ? formatMonthDay(k.day) : k.day}</TableCell>
              <TableCell numeric className="whitespace-nowrap">
                <span className="text-ink3">{`${formatInteger(k.old_orders)} → `}</span>
                {formatInteger(k.new_orders)}
                <span className="ml-1.5 text-ink2">{movedText(k)}</span>
              </TableCell>
              <TableCell numeric className="whitespace-nowrap">
                <span className="text-ink3">{`${formatNumber(k.old_net_diamonds, 'diamonds')} → `}</span>
                {formatNumber(k.new_net_diamonds, 'diamonds')}
                <span className="ml-1.5 text-ink2">{formatNumber(k.new_net_diamonds - k.old_net_diamonds, 'diamonds', { signed: true })}</span>
              </TableCell>
              <TableCell className="tabular-nums">
                <LinkDisputes link={k} period={period} year={year} />
              </TableCell>
            </TableRow>
          ))}
          {unlisted > 0 && (
            <TableRow className="hover:bg-transparent">
              <TableCell colSpan={6} className="text-xs text-ink3">{`另有 ${formatInteger(unlisted)} 天未列出`}</TableCell>
            </TableRow>
          )}
        </TableBody>
      </Table>
    </>
  )
}

/** 表上面的一行小标题：名称、计数和这张表对应的操作。 */
function Section({ title, count, action, children }: { title: string; count: string; action?: ReactNode; children: ReactNode }) {
  return (
    <section className="flex flex-col">
      <div className="flex min-h-9 flex-wrap items-center gap-x-2 gap-y-1 border-b border-line px-(--panel-x) py-1.5">
        <h3 className="text-sm font-medium text-ink">{title}</h3>
        <span className="text-xs text-ink3 tabular-nums">{count}</span>
        {action && <span className="ml-auto flex items-center gap-1.5">{action}</span>}
      </div>
      {children}
    </section>
  )
}

export function FlowCheckPanel({ detail, sync, onRecalculate }: { detail: PeriodDetail; sync: PeriodSync; onRecalculate: (() => void) | null }) {
  const can = useAccess()
  const [params] = useSearchParams()
  const check = flowCheck(detail)
  const { period } = detail
  const { lines, unlisted } = gapLines(check)
  const disputed = periodDisputedDays(detail)
  const linked = check.linked.reduce((n, a) => n + (a.coverage?.linked_days ?? 0), 0)
  const linkedListed = check.linked.reduce((n, a) => n + (a.coverage?.links.length ?? 0), 0)
  const unfinished = check.unfinished > 0 && detail.accounts.length > 0
  const vanished = useVanishedSync()
  const [pulling, setPulling] = useState<VanishedTarget | null>(null)
  if (lines.length === 0 && check.drifted.length === 0 && disputed === 0 && linked === 0 && !unfinished) return null
  const onPull = can('runSync')
    ? ({ row, gap }: GapLine) => {
        const range = gapRangeBounds(gap.ranges)
        if (range) setPulling({ componentId: gap.component_id, name: componentName(gap), platform: row.platform, ...range })
      }
    : null
  // 还在拉取的缺口（不算已经消失的）：重新拉取这一期能补上
  const pullable = lines.some((l) => l.state !== 'vanished')

  return (
    <Panel>
      <PanelHeader
        title="流水检查"
        actions={
          unfinished && (
            <span className="flex items-center gap-1.5 tabular-nums">
              <StatusTag status="inProgress" />
              {`${formatMonthDay(period.end_day)} 结束 · 剩 ${check.unfinished} 天`}
            </span>
          )
        }
      />
      {lines.length > 0 && (
        <Section
          title="缺失流水"
          count={`${formatInteger(lines.length + unlisted)} 项`}
          action={
            <>
              <Hint label="拉全">某天结束后拉取过一次，这一天即为拉全</Hint>
              {sync.allowed && pullable && <SyncPeriodButton sync={sync} size="sm" />}
            </>
          }
        >
          <GapTable lines={lines} unlisted={unlisted} year={period.year} onPull={onPull} />
        </Section>
      )}
      {check.drifted.length > 0 && (
        <Section
          title="计算后流水变动"
          count={`${formatInteger(check.drifted.length)} 行 · 分成按定格`}
          action={
            onRecalculate && (
              <Button size="sm" onClick={onRecalculate}>
                重新计算…
              </Button>
            )
          }
        >
          <DriftTable detail={detail} />
        </Section>
      )}
      {disputed > 0 && (
        <Section title="流水争议" count={`${formatInteger(disputed)} 天 · 阻断计算`}>
          <DisputesTable
            periodId={period.id}
            period={periodName(period)}
            year={period.year}
            days={disputed}
            manage={can('manageIncome')}
            focus={params.get('disputes') === '1'}
            accounts={detail.accounts}
            sync={sync}
          />
        </Section>
      )}
      {linked > 0 && (
        <Section title="争议关联日" count={`${formatInteger(linked)} 天 · 阻断计算`}>
          <LinksTable rows={check.linked} period={{ id: period.id, name: periodName(period) }} year={period.year} unlisted={linked - linkedListed} />
        </Section>
      )}
      <SyncVanishedDialog target={pulling} sync={vanished} onClose={() => setPulling(null)} />
    </Panel>
  )
}
