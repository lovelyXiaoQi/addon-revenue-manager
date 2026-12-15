import { useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { Suspense, useDeferredValue } from 'react'
import { Link, useSearchParams } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { useSettlement, yearsQuery } from '@/api/queries/payments'
import { useAccess } from '@/app/access'
import { TopbarPeriod } from '@/app/shell/topbar-slots'
import { StateLine } from '@/components/app/empty-state'
import { IconChevronLeft, IconChevronRight } from '@/components/app/icons'
import { MobileList } from '@/components/app/mobile-list'
import { Num } from '@/components/app/num'
import { PageContent } from '@/components/app/page'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stat, StatSkeleton, StatStrip } from '@/components/app/stat-strip'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCaption, TableCell, TableFooter, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { dayOf } from '@/lib/bjtime'
import { PLACEHOLDER } from '@/lib/format'

import { balanceState } from '../payments/payments-model'
import { SETTLEMENT_COLUMNS, adjacentYear, currentYear, readYear, settlementSortValue, writeYear, yearChoices, yearTotals } from './settlement-model'

/** 年末结余的状态（用词同 components/app/status.ts）：还欠着是常态，打多了要显眼。 */
const STATE_TAG = {
  over: { status: 'overpaid' },
  settled: { status: 'paidOff' },
  owed: { status: 'payoutDue' },
} as const

/**
 * 顶栏的年份：‹ 2026 年 ›，中间是下拉；只在有数据的年份（GET /api/years，加上今年）之间翻，没有数据的年份跳过。
 * 年份还没取到时先列今年往前 10 年。
 */
function YearPicker({ year, today, onChange }: { year: number; today: string; onChange: (year: number) => void }) {
  const current = currentYear(today)
  const years = useQuery(yearsQuery())
  const choices = yearChoices(today, year, years.data)
  const older = adjacentYear(choices, year, -1)
  const newer = adjacentYear(choices, year, 1)
  return (
    <div className="flex items-center gap-1.5">
      <Button
        size="icon"
        aria-label={older === null ? '没有更早的年份' : `上一年：${older} 年`}
        disabled={older === null}
        onClick={() => older !== null && onChange(older)}
      >
        <IconChevronLeft />
      </Button>
      <Select<number> value={year} onValueChange={(next) => next !== null && onChange(next)}>
        <SelectTrigger aria-label="年份" className="w-28">
          <SelectValue>{(value: number) => `${value} 年`}</SelectValue>
        </SelectTrigger>
        <SelectContent>
          {choices.map((y) => (
            <SelectItem key={y} value={y} className="tabular-nums">
              {y} 年{y === current ? <span className="ml-2 text-ink3">今年</span> : null}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <Button
        size="icon"
        aria-label={newer === null ? '没有更晚的年份' : `下一年：${newer} 年`}
        disabled={newer === null}
        onClick={() => newer !== null && onChange(newer)}
      >
        <IconChevronRight />
      </Button>
    </div>
  )
}

function SettlementContent({ year, today }: { year: number; today: string }) {
  const can = useAccess()
  const { members, total_surplus_fen } = useSettlement(year)
  const totals = yearTotals(members)
  const open = year === currentYear(today)
  // 全部成员一次取回：在这里排序；默认是接口的顺序（按成员）；合计行不动
  const sort = useTableSort('sort', SETTLEMENT_COLUMNS)

  if (members.length === 0) {
    return (
      <Panel>
        <PanelHeader title={`${year} 年各成员`} />
        <StateLine>{`${year} 年无成员往来`}</StateLine>
      </Panel>
    )
  }

  const rows = sort.apply(members, settlementSortValue, (r) => r.member_id)

  return (
    <>
      {/* 两个口径：应得按结算期所属的年份，已付按打款日期（税前）；12 月结算期的款常在第二年 1 月才打 */}
      <StatStrip label={`${year} 年概况`}>
        <Stat label="年度应得（元）" value={<Num value={totals.earned} kind="fen" />} note={`所属结算年 ${year}-01 至 ${year}-12`} />
        <Stat label="年内已付（税前，元）" value={<Num value={totals.paid} kind="fen" />} note={`打款日期 ${year}-01-01 至 ${year}-12-31`} />
        <Stat
          label="年末结余（元）"
          value={<Num value={total_surplus_fen} kind="fen" negative="bad" />}
          note={totals.over > 0 ? <StatusTag status="overpaid">{`已超付 ${totals.over} 位`}</StatusTag> : undefined}
        />
        <Stat label="成员" value={<Num value={totals.members} kind="int" />} note={totals.inactive > 0 ? `已停用 ${totals.inactive}` : undefined} />
      </StatStrip>
      <Panel>
        <PanelHeader
          title={`${year} 年各成员`}
          description={open ? <StatusTag status="inProgress">{`进行中 · 截至 ${today}`}</StatusTag> : undefined}
          actions={
            can('payments') && (
              <Link to="/payments" className="text-link text-sm">
                累计结余
              </Link>
            )
          }
        />
        <>
          <div className="max-sm:hidden">
            <SortBar by={sort} labels={{ name: '成员', earned: '年度应得（元）', paid: '年内已付（税前，元）', surplus: '年末结余（元）', status: '状态' }} />
            <Table density="compact">
              <TableCaption>{`${year} 年各成员的年度应得、年内已付和年末结余`}</TableCaption>
              <TableHeader>
                <TableRow>
                  <SortHead by={sort} col="name">
                    成员
                  </SortHead>
                  <SortHead by={sort} col="earned" numeric>
                    年度应得（元）
                  </SortHead>
                  <SortHead by={sort} col="paid" numeric>
                    年内已付（税前，元）
                  </SortHead>
                  <SortHead by={sort} col="surplus" numeric>
                    年末结余（元）
                  </SortHead>
                  <SortHead by={sort} col="status">
                    状态
                  </SortHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {rows.map((r) => {
                  const state = STATE_TAG[balanceState(r.surplus_fen)]
                  return (
                    <TableRow key={r.member_id}>
                      <TableRowHeader>
                        <span className="flex items-center gap-2">
                          {can('members') ? (
                            <Link to={`/members/${r.member_id}`} className="rounded-sm hover:underline">
                              {r.name}
                            </Link>
                          ) : (
                            r.name
                          )}
                          {!r.is_active && <StatusTag status="disabled" />}
                        </span>
                      </TableRowHeader>
                      <TableCell numeric>
                        <Num value={r.earned_fen} kind="fen" />
                      </TableCell>
                      <TableCell numeric>
                        <Num value={r.paid_fen} kind="fen" />
                      </TableCell>
                      <TableCell numeric className="font-medium">
                        <Num value={r.surplus_fen} kind="fen" negative="bad" />
                      </TableCell>
                      <TableCell>
                        {r.earned_fen === 0 && r.paid_fen === 0 ? <span className="text-ink3">{PLACEHOLDER}</span> : <StatusTag status={state.status} />}
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
              {members.length > 1 && (
                <TableFooter>
                  <TableRow className="hover:bg-transparent">
                    <TableRowHeader>合计</TableRowHeader>
                    <TableCell numeric>
                      <Num value={totals.earned} kind="fen" />
                    </TableCell>
                    <TableCell numeric>
                      <Num value={totals.paid} kind="fen" />
                    </TableCell>
                    <TableCell numeric>
                      <Num value={total_surplus_fen} kind="fen" negative="bad" />
                    </TableCell>
                    <TableCell />
                  </TableRow>
                </TableFooter>
              )}
            </Table>
          </div>
          <div className="sm:hidden">
            <SortBar mode="always" by={sort} labels={{ name: '成员', earned: '年度应得（元）', paid: '年内已付（税前，元）', surplus: '年末结余（元）', status: '状态' }} />
            <MobileList
              label={`${year} 年各成员`}
              items={rows.map((r) => ({
                key: r.member_id,
                to: can('members') ? `/members/${r.member_id}` : undefined,
                title: r.name,
                value: <Num value={r.surplus_fen} kind="fen" negative="bad" />,
                meta: (
                  <>
                    {!(r.earned_fen === 0 && r.paid_fen === 0) && <StatusTag status={STATE_TAG[balanceState(r.surplus_fen)].status} />}
                    <span>
                      {'应得 '}
                      <Num value={r.earned_fen} kind="fen" />
                      {' · 已付 '}
                      <Num value={r.paid_fen} kind="fen" />
                    </span>
                  </>
                ),
              }))}
              total={
                members.length > 1
                  ? {
                      title: '合计',
                      value: <Num value={total_surplus_fen} kind="fen" negative="bad" />,
                      meta: (
                        <span>
                          {'应得 '}
                          <Num value={totals.earned} kind="fen" />
                          {' · 已付 '}
                          <Num value={totals.paid} kind="fen" />
                        </span>
                      ),
                    }
                  : undefined
              }
            />
          </div>
        </>
      </Panel>
    </>
  )
}

function SettlementSkeleton() {
  return (
    <>
      <StatStrip label="正在加载年终结算">
        <StatSkeleton label="年度应得（元）" />
        <StatSkeleton label="年内已付（税前，元）" />
        <StatSkeleton label="年末结余（元）" />
        <StatSkeleton label="成员" />
      </StatStrip>
      <div aria-busy="true" className="rounded-lg border border-line bg-surf">
        <div className="border-b border-line px-4 py-3">
          <Skeleton className="h-5 w-28" />
        </div>
        <div className="flex flex-col gap-3 px-4 py-4">
          {[0, 1, 2, 3].map((i) => (
            <Skeleton key={i} className="h-5" />
          ))}
        </div>
      </div>
    </>
  )
}

/**
 * 年终结算：选一个年份，看每位成员这一年的应得、已打款、年末结余和合计（能看全部结余的人用）。
 * 年份存在地址栏 ?year=（今年不写）；换年份时旧的表淡一点留着，新数据到了再换。
 */
export function SettlementPage() {
  const today = dayOf(liveNowSeconds())
  const [params, setParams] = useSearchParams()
  const year = readYear(params, today)
  const shown = useDeferredValue(year)
  const stale = shown !== year
  const pick = (next: number) => setParams((prev) => writeYear(prev, next, today), { replace: true, preventScrollReset: true })
  return (
    <PageContent>
      <TopbarPeriod>
        <YearPicker year={year} today={today} onChange={pick} />
      </TopbarPeriod>
      <div aria-busy={stale || undefined} className={cn('flex flex-col gap-(--page-gap) transition-opacity duration-(--dur-fast)', stale && 'opacity-60')}>
        <Suspense fallback={<SettlementSkeleton />}>
          <SettlementContent year={shown} today={today} />
        </Suspense>
      </div>
    </PageContent>
  )
}
