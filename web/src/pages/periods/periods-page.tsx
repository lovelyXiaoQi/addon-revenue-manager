import { Plus } from 'lucide-react'
import { Suspense, useState } from 'react'
import type * as React from 'react'
import { Link } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { usePeriods } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { TopbarActions } from '@/app/shell/topbar-slots'
import { CopyCell } from '@/components/app/copy-cell'
import { StateLine } from '@/components/app/empty-state'
import { MobileList } from '@/components/app/mobile-list'
import { Num } from '@/components/app/num'
import { PageContent } from '@/components/app/page'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useRememberedParams } from '@/components/app/use-remembered-params'
import { useTableSort } from '@/components/app/use-table-sort'
import { Button } from '@/components/ui/button'
import { ROW_LINK, ROW_LINK_ROW, openRowLink } from '@/components/ui/row-link'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { dayOf } from '@/lib/bjtime'
import { PLACEHOLDER, fenToYuanInput, formatDaySpan } from '@/lib/format'
import { isPeriodOpen, isPeriodUpcoming, periodName, periodStatusTag } from '@/lib/period'
import type { Day } from '@/types/common'
import type { PeriodSummary } from '@/types/periods'

import { CreatePeriodDialog } from './create-period-dialog'
import { PERIOD_COLUMNS, periodAmount, periodSortValue } from './period-sort'
import { PeriodsSkeleton } from './period-skeletons'
import { PeriodsNav } from './periods-nav'

function Muted({ children = PLACEHOLDER }: { children?: React.ReactNode }) {
  return <span className="text-ink3">{children}</span>
}

/** 「分成」一列：算完了没有（已算几项 / 共几项）。还没结束的、没有流水的不用算。 */
function Calculation({ period, today }: { period: PeriodSummary; today: Day }) {
  const { rows, calculated } = period.progress
  if (isPeriodOpen(period, today) || rows === 0) return <Muted />
  if (calculated === rows) return <span className="text-ink2">已算完</span>
  return <span className="text-ink2 tabular-nums">{`${calculated} / ${rows}`}</span>
}


function PeriodTable({ periods, today }: { periods: readonly PeriodSummary[]; today: Day }) {
  const can = useAccess()
  const all = can('incomeAll')
  // 默认最近的一期在前；全部结算期一次取回，在这里排序（地址栏 sort）
  const sort = useTableSort('sort', PERIOD_COLUMNS, { key: 'period', dir: 'desc' })
  const rows = sort.apply(periods, (p, key) => periodSortValue(p, key, { all, today }), (p) => p.id)
  const netLabel = all ? '净钻石' : '相关组件净钻石'
  const amountLabel = all ? '到账（元）' : '我的应得（元）'
  return (
    <>
      <div className="max-sm:hidden">
        <SortBar by={sort} labels={{ period: '结算期', status: '状态', net: netLabel, amount: amountLabel, calc: '分成' }} />
        <Table density="compact">
          <TableCaption>全部结算期</TableCaption>
          <TableHeader>
            <TableRow>
              <SortHead by={sort} col="period">
                结算期
              </SortHead>
              <TableHead>起止日期</TableHead>
              <SortHead by={sort} col="status">
                状态
              </SortHead>
              <SortHead by={sort} col="net" numeric>
                {netLabel}
              </SortHead>
              <SortHead by={sort} col="amount" numeric>
                {amountLabel}
              </SortHead>
              <SortHead by={sort} col="calc">
                分成
              </SortHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((p) => {
              const tag = periodStatusTag(p, today)
              const upcoming = isPeriodUpcoming(p, today)
            const amount = periodAmount(p, all)
              return (
                <TableRow key={p.id} className={ROW_LINK_ROW} onClick={openRowLink}>
                  <TableRowHeader className="py-0">
                    <Link to={`/periods/${p.id}`} data-row-link className={`tabular-nums ${ROW_LINK}`} draggable={false}>
                      {periodName(p)}
                    </Link>
                  </TableRowHeader>
                  <TableCell className="text-ink2 tabular-nums">{formatDaySpan(p.start_day, p.end_day, today)}</TableCell>
                  <TableCell>
                    <span className="inline-flex items-center gap-1.5">
                      <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
                    </span>
                  </TableCell>
                  <TableCell numeric>
                    {upcoming ? (
                      <Muted />
                    ) : (
                      <CopyCell value={String(p.net_diamonds)} label="净钻石" numeric>
                        <Num value={p.net_diamonds} kind="diamonds" />
                      </CopyCell>
                    )}
                  </TableCell>
                  <TableCell numeric>
                    {amount === null ? (
                      <Num value={null} kind="fen" />
                    ) : (
                      <CopyCell value={fenToYuanInput(amount)} label={all ? '到账' : '应得'} numeric>
                        <Num value={amount} kind="fen" />
                      </CopyCell>
                    )}
                  </TableCell>
                  <TableCell>
                    <Calculation period={p} today={today} />
                  </TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      </div>
      <div className="sm:hidden">
        <SortBar mode="always" by={sort} labels={{ period: '结算期', status: '状态', net: netLabel, amount: amountLabel, calc: '分成' }} />
        <MobileList
          label="全部结算期"
          items={rows.map((p) => {
            const tag = periodStatusTag(p, today)
            return {
              key: p.id,
              to: `/periods/${p.id}`,
              title: periodName(p),
              value: <Num value={periodAmount(p, all)} kind="fen" />,
              meta: (
                <>
                  <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
                  {!isPeriodUpcoming(p, today) && (
                    <span>
                      {`${netLabel} `}
                      <Num value={p.net_diamonds} kind="diamonds" />
                    </span>
                  )}
                </>
              ),
            }
          })}
        />
      </div>
    </>
  )
}

function PeriodList() {
  const can = useAccess()
  const manage = can('manageIncome')
  const periods = usePeriods()
  const memory = useRememberedParams('periods', ['sort'])
  const today = dayOf(liveNowSeconds())
  const [creating, setCreating] = useState(false)
  const openCreate = () => setCreating(true)

  return (
    <PageContent>
      {manage && (
        <TopbarActions>
          <Button variant="primary" onClick={openCreate}>
            <Plus aria-hidden />
            新建结算期
          </Button>
        </TopbarActions>
      )}
      {manage && <CreatePeriodDialog open={creating} onOpenChange={setCreating} periods={periods} />}
      <Panel>
        <PanelHeader
          title="全部结算期"
          description={periods.length > 0 ? `${periods.length} 期` : undefined}
          actions={
            memory.custom && (
              <Button variant="link" size="sm" onClick={memory.reset}>
                恢复默认
              </Button>
            )
          }
        />
        {periods.length === 0 ? (
          <StateLine
            action={
              manage && (
                <Button size="sm" variant="primary" onClick={openCreate}>
                  新建结算期
                </Button>
              )
            }
          >
            没有结算期
          </StateLine>
        ) : (
          <PeriodTable periods={periods} today={today} />
        )}
      </Panel>
    </PageContent>
  )
}

/** 结算期列表：每期一行，默认最近的在前；有权限的人可以新建（标题在顶栏）。 */
export function PeriodsPage() {
  return (
    <>
      <PeriodsNav />
      <Suspense fallback={<PeriodsSkeleton />}>
        <PeriodList />
      </Suspense>
    </>
  )
}
