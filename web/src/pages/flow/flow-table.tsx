import { Link } from 'react-router'

import { useAccess } from '@/app/access'
import { Num } from '@/components/app/num'
import { ShareBar } from '@/components/app/share-bar'
import { matchesQuery } from '@/components/app/search'
import { SearchBox } from '@/components/app/search-box'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { useUrlQuery } from '@/components/app/use-url-query'
import { Badge } from '@/components/ui/badge'
import { Table, TableBody, TableCaption, TableCell, TableFooter, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { PLACEHOLDER, formatClock, formatDiamonds, ratioBps } from '@/lib/format'
import { useListingFlags } from '@/pages/components/use-listing-flags'

import { FLOW_COLUMNS, componentLabel, flowSortValue, sumRows, syncSummary, type FlowRange, type FlowRow, type PlatformChoice } from './flow-model'

const PLATFORM_SHORT = { pe: 'PE', pc: 'PC' } as const

/**
 * 窄屏（< 640px）只留组件、净钻石、上次拉取（全站界面规范：流水优先对象、主数值、状态）：账号和平台挪到名字下面，
 * 订单、退款在上面的统计条里有。
 */
const WIDE = 'hidden sm:table-cell'

/** 「上次拉取」一格：失败的显示失败标签和时间，否则是最早的那次成功（数字至少新到这个时候）。 */
function LastSync({ row, now }: { row: FlowRow; now: number }) {
  const summary = syncSummary(row)
  if (summary.kind === 'failed') return <StatusTag status="failed">{`失败 · ${formatClock(summary.at)}`}</StatusTag>
  if (summary.kind === 'never') return <span className="text-ink3">{PLACEHOLDER}</span>
  return <Stamp at={summary.at} now={now} className="text-ink2" />
}

type FlowTableProps = {
  rows: readonly FlowRow[]
  range: FlowRange
  platform: PlatformChoice
  now: number
}

/**
 * 按组件的表：每行一个组件，数字是选中的平台（看合计时是各平台之和，两个平台都有的在净钻石下面分开写）。
 * 默认按净钻石从多到少，点表头换列（这段时间的组件一次取回，在这里排）。最后一行是合计。组件名链到组件页。
 */
export function FlowTable({ rows: all, range, platform, now }: FlowTableProps) {
  const can = useAccess()
  const flags = useListingFlags()
  // 默认净钻石从多到少（地址栏 sort）
  const sort = useTableSort('sort', FLOW_COLUMNS, { key: 'net', dir: 'desc' })
  // 从未上架的组件不列（组件列表的 never_listed）
  const visible = all.filter((r) => !flags.unlisted.has(r.flow.component_id))
  // 表上方的搜索（地址栏 q）：按名称或作品 ID；合计跟着筛出来的行，占比仍按全部
  const [q, setQ] = useUrlQuery('q')
  const matched = visible.filter((r) => matchesQuery(q, componentLabel(r.flow), r.flow.item_id))
  const rows = sort.apply(matched, flowSortValue, (r) => r.flow.component_id)
  const total = sumRows(visible)
  const shownTotal = sumRows(matched)
  const platformText = platform === 'all' ? '' : `（${platform === 'pe' ? '手机版' : '电脑版'}）`
  return (
    <>
      <div className="flex flex-wrap items-center gap-2 border-b border-line px-(--panel-x) py-2">
        <SearchBox value={q} onChange={setQ} label="搜索组件" shown={matched.length} total={visible.length} />
      </div>
      <SortBar by={sort} labels={{ name: '组件', account: '网易账号', platform: '平台', orders: '订单', refunds: '退款（单）', refundDiamonds: '退款钻石', net: '净钻石', share: '占比', synced: '上次拉取' }} />
      <Table density="compact">
        <TableCaption>{`${range.label} ${range.span}各组件的流水${platformText}`}</TableCaption>
        <TableHeader>
          <TableRow>
            <SortHead by={sort} col="name">
              组件
            </SortHead>
            <SortHead by={sort} col="account" className={WIDE}>
              网易账号
            </SortHead>
            <SortHead by={sort} col="platform" className={WIDE}>
              平台
            </SortHead>
            <SortHead by={sort} col="orders" numeric className={WIDE}>
              订单
            </SortHead>
            <SortHead by={sort} col="refunds" numeric className={WIDE}>
              退款（单）
            </SortHead>
            <SortHead by={sort} col="refundDiamonds" numeric className={WIDE}>
              退款钻石
            </SortHead>
            <SortHead by={sort} col="net" numeric>
              净钻石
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
            const share = ratioBps(row.totals.net_diamonds, total.net_diamonds)
            const name = componentLabel(row.flow)
            const label = row.flow.name ? name : <span className="tabular-nums">{name}</span>
            const split = row.platforms.length > 1
            return (
              <TableRow key={row.flow.component_id} detail={split}>
                <TableRowHeader>
                  <span className="flex items-center gap-2">
                    {can('components') ? (
                      <Link to={`/components/${row.flow.component_id}`} className="rounded-sm hover:underline">
                        {label}
                      </Link>
                    ) : (
                      label
                    )}
                    {/* 「未设分成」照组件列表的 needs_shares（有过流水、今天没有比例）；看不到组件列表时按这段时间最后一天有没有比例 */}
                    {!row.flow.has_shares && !flags.free.has(row.flow.component_id) && (!flags.known || flags.needsShares.has(row.flow.component_id)) && (
                      <StatusTag status="unshared" />
                    )}
                    {flags.free.has(row.flow.component_id) && <StatusTag status="free" />}
                  </span>
                  {/* 窄屏把账号和平台写在名字下面，省出位置给数字 */}
                  <span className="block text-xs font-normal text-ink3 sm:hidden">
                    {`${row.flow.account_label} · ${row.platforms.map((p) => PLATFORM_SHORT[p.platform]).join(' ')}`}
                  </span>
                </TableRowHeader>
                <TableCell className={`text-ink2 ${WIDE}`}>{row.flow.account_label}</TableCell>
                <TableCell className={WIDE}>
                  <span className="flex gap-1">
                    {row.platforms.map((p) => (
                      <Badge key={p.platform}>{PLATFORM_SHORT[p.platform]}</Badge>
                    ))}
                  </span>
                </TableCell>
                <TableCell numeric className={WIDE}>
                  <Num value={row.totals.order_count} />
                </TableCell>
                <TableCell numeric className={WIDE}>
                  <Num value={row.totals.refund_count} className={row.totals.refund_count === 0 ? 'text-ink3' : undefined} />
                </TableCell>
                <TableCell numeric className={WIDE}>
                  <Num value={row.totals.refund_diamonds} kind="diamonds" className={row.totals.refund_diamonds === 0 ? 'text-ink3' : undefined} />
                </TableCell>
                <TableCell numeric>
                  <span className="block">{formatDiamonds(row.totals.net_diamonds)}</span>
                  {split && (
                    <span className="hidden text-xs text-ink3 sm:block">
                      {row.platforms.map((p) => `${PLATFORM_SHORT[p.platform]} ${formatDiamonds(p.totals.net_diamonds)}`).join(' · ')}
                    </span>
                  )}
                </TableCell>
                <TableCell className={WIDE}>{share === null ? <span className="text-ink3">{PLACEHOLDER}</span> : <ShareBar bps={share} showValue />}</TableCell>
                <TableCell>
                  <LastSync row={row} now={now} />
                </TableCell>
              </TableRow>
            )
          })}
        </TableBody>
        {rows.length > 1 && (
          <TableFooter>
            <TableRow className="hover:bg-transparent">
              <TableRowHeader>合计</TableRowHeader>
              <TableCell className={`text-ink2 tabular-nums ${WIDE}`}>{`${rows.length} 个组件`}</TableCell>
              <TableCell className={WIDE} />
              <TableCell numeric className={WIDE}>
                <Num value={shownTotal.order_count} />
              </TableCell>
              <TableCell numeric className={WIDE}>
                <Num value={shownTotal.refund_count} />
              </TableCell>
              <TableCell numeric className={WIDE}>
                <Num value={shownTotal.refund_diamonds} kind="diamonds" />
              </TableCell>
              <TableCell numeric>
                <Num value={shownTotal.net_diamonds} kind="diamonds" />
              </TableCell>
              <TableCell className={WIDE} />
              <TableCell />
            </TableRow>
          </TableFooter>
        )}
      </Table>
    </>
  )
}
