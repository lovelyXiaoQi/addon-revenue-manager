import { Suspense } from 'react'
import { Link } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { useComponentFlows } from '@/api/queries/flow'
import { useAccess } from '@/app/access'
import { useListingFlags } from '@/pages/components/use-listing-flags'
import { BlockBoundary } from '@/components/app/block-boundary'
import { StateLine } from '@/components/app/empty-state'
import { Num } from '@/components/app/num'
import { Panel, PanelHeader } from '@/components/app/panel'
import { ShareBar } from '@/components/app/share-bar'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCaption, TableCell, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { PLACEHOLDER, formatClock, formatMonthDay, ratioBps } from '@/lib/format'
import type { ComponentFlow, FlowQuery } from '@/types/flow'

import type { OverviewRange } from './overview-range'
import { OVERVIEW_FLOW_COLUMNS, lastSyncAt, overviewFlowSortValue } from './overview-sort'

/** 窄屏（< 640px）只留组件、净钻石、上次拉取（全站界面规范：流水优先对象、主数值、状态）。 */
const WIDE = 'hidden sm:table-cell'

/**
 * 「上次拉取」一格：有平台连续失败就显示失败标签和失败时间；否则显示各平台里最早的那次成功
 * （数据至少新到这个时候）。
 */
function LastSync({ row, now }: { row: ComponentFlow; now: number }) {
  const failing = row.platforms.find((p) => p.sync && p.sync.failures > 0)
  if (failing?.sync) {
    return <StatusTag status="failed">{`失败 · ${formatClock(failing.sync.last_attempt_at)}`}</StatusTag>
  }
  const oldest = lastSyncAt(row)
  if (oldest === null) return <span className="text-ink3">{PLACEHOLDER}</span>
  return <Stamp at={oldest} now={now} className="text-ink2" />
}

function FlowTable({ range, flow }: { range: OverviewRange; flow: Pick<FlowQuery, 'from' | 'to'> }) {
  const can = useAccess()
  const flags = useListingFlags()
  // 从未上架的组件不列（组件列表的 never_listed）
  const all = useComponentFlows(flow).filter((r) => !flags.unlisted.has(r.component_id))
  // 默认净钻石从多到少（接口的先后，同流水页）
  const sort = useTableSort('flow_sort', OVERVIEW_FLOW_COLUMNS, { key: 'net', dir: 'desc' })
  const rows = sort.apply(all, overviewFlowSortValue, (r) => r.component_id)
  const now = liveNowSeconds()
  const total = rows.reduce((sum, r) => sum + r.totals.net_diamonds, 0)

  if (rows.length === 0) return <StateLine>{can('incomeAll') ? '没有组件' : '没有与你有关的组件'}</StateLine>
  if (total === 0 && rows.every((r) => r.totals.order_count === 0)) return <StateLine>{`${range.name} 结算期无流水`}</StateLine>

  return (
    <>
      <SortBar by={sort} labels={{ name: '组件', account: '账号', platform: '平台', net: '净钻石', orders: '订单', share: '占比', synced: '上次拉取' }} />
      <Table density="compact">
        <TableCaption>{`${range.name} 结算期各组件的净钻石、订单和占比`}</TableCaption>
        <TableHeader>
          <TableRow>
            <SortHead by={sort} col="name">
              组件
            </SortHead>
            <SortHead by={sort} col="account" className={WIDE}>
              账号
            </SortHead>
            <SortHead by={sort} col="platform" className={WIDE}>
              平台
            </SortHead>
            <SortHead by={sort} col="net" numeric>
              净钻石
            </SortHead>
            <SortHead by={sort} col="orders" numeric className={WIDE}>
              订单
            </SortHead>
            <SortHead by={sort} col="share" className={WIDE}>
              占比
            </SortHead>
            <SortHead by={sort} col="synced">
              上次拉取
            </SortHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {rows.map((row) => {
            const share = ratioBps(row.totals.net_diamonds, total)
            // 网易没给名字的组件退回显示作品 ID
            const name = row.name || <span className="tabular-nums">{row.item_id}</span>
            return (
              <TableRow key={row.component_id}>
                <TableRowHeader>
                  <span className="flex items-center gap-2">
                    {can('components') ? (
                      <Link to={`/components/${row.component_id}`} className="rounded-sm hover:underline">
                        {name}
                      </Link>
                    ) : (
                      name
                    )}
                    {!row.has_shares && !flags.free.has(row.component_id) && (!flags.known || flags.needsShares.has(row.component_id)) && (
                      <StatusTag status="unshared" />
                    )}
                    {flags.free.has(row.component_id) && <StatusTag status="free" />}
                  </span>
                </TableRowHeader>
                <TableCell className={WIDE}>{row.account_label}</TableCell>
                <TableCell className={WIDE}>
                  <span className="flex gap-1">
                    {row.platforms.map((p) => (
                      <Badge key={p.platform}>{p.platform.toUpperCase()}</Badge>
                    ))}
                  </span>
                </TableCell>
                <TableCell numeric>
                  <Num value={row.totals.net_diamonds} kind="diamonds" />
                </TableCell>
                <TableCell numeric className={WIDE}>
                  <Num value={row.totals.order_count} />
                </TableCell>
                <TableCell className={WIDE}>{share === null ? PLACEHOLDER : <ShareBar bps={share} showValue />}</TableCell>
                <TableCell>
                  <LastSync row={row} now={now} />
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
      </Table>
    </>
  )
}

function TableSkeleton() {
  return (
    <div aria-busy="true" className="flex flex-col gap-3 px-(--panel-x) py-4">
      {[0, 1, 2, 3, 4].map((i) => (
        <Skeleton key={i} className="h-5" />
      ))}
    </div>
  )
}

/** 稿 A「组件流水 · 本结算期」：每行一个组件，数字是各平台合计。 */
export function FlowPanel({ range, className }: { range: OverviewRange; className?: string }) {
  const can = useAccess()
  return (
    <Panel className={className}>
      <PanelHeader
        title="组件净钻石"
        description={range.name}
        actions={
          can('flow') && (
            <Link to="/flow" className="text-link text-sm">
              查看全部流水
            </Link>
          )
        }
      />
      {range.flow ? (
        <BlockBoundary what="组件流水">
          <Suspense fallback={<TableSkeleton />}>
            <FlowTable range={range} flow={range.flow} />
          </Suspense>
        </BlockBoundary>
      ) : (
        <StateLine>{`${range.name} 结算期 ${formatMonthDay(range.start)} 开始`}</StateLine>
      )}
    </Panel>
  )
}
