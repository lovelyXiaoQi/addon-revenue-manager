import { useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { useEffect, useId } from 'react'
import { Link } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { balancesQuery, membersQuery } from '@/api/queries/members'
import { useAllPayments, usePaymentPage, yearsQuery, type PaymentFilter } from '@/api/queries/payments'
import { useAccess } from '@/app/access'
import { BlockError } from '@/components/app/block-boundary'
import { StateLine } from '@/components/app/empty-state'
import { Num } from '@/components/app/num'
import { ResponsiveFilters } from '@/components/app/mobile-filters'
import { Stamp } from '@/components/app/stamp'
import { useRememberedParams } from '@/components/app/use-remembered-params'
import { MobileList } from '@/components/app/mobile-list'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Panel, PanelHeader } from '@/components/app/panel'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Toolbar } from '@/components/app/toolbar'
import { AnimatedRow, AnimatedRows } from '@/components/motion/list'
import { useUserListChanges } from '@/components/motion/list-changes'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFooter,
  TableHead,
  TableHeader,
  TableRow,
  TableRowHeader,
} from '@/components/ui/table'
import { tableRowProps } from '@/components/ui/table-row'
import { dayOf } from '@/lib/bjtime'
import { formatFen, formatInteger } from '@/lib/format'
import type { Payment } from '@/types/payments'

import {
  PAGE_SIZE,
  PAYMENT_DEFAULT_SORT,
  PAYMENT_SORT_COLUMNS,
  clampPage,
  pageInfo,
  paymentSortValue,
  paymentYearOptions,
  postTaxTotal,
  serverOrdered,
  slicePage,
  type PaymentsView,
} from './payments-model'

const SORT_LABELS = { date: '打款日期', member: '成员', amount: '税前（元）', postTax: '税后（元）', created: '记录于' }

type RecordsPanelProps = {
  view: PaymentsView
  /** 只能看自己的：不按成员筛，接口只给自己的记录。 */
  own: boolean
  onChange: (change: Partial<PaymentsView>) => void
  /** 删除一笔（有 payments.manage 时才有）。 */
  onDelete: ((payment: Payment) => void) | null
  /** 「记一笔打款」的对话框开着：记好的那一笔进场时高亮一次。 */
  adding: boolean
  /** 删除的确认对话框开着，要删的是这一笔：删掉时淡出。 */
  removing: number | null
}

/** 成员筛选的选项：能读成员名单就用名单（含停用的），否则退回结余里的名字。 */
function useMemberChoices(enabled: boolean): { id: number; name: string; active: boolean }[] {
  const can = useAccess()
  const listable = enabled && can('listMembers')
  const members = useQuery({ ...membersQuery(), enabled: listable })
  const balances = useQuery({ ...balancesQuery(), enabled: enabled && !listable && can('balanceAll') })
  if (members.data) {
    return members.data
      .map((m) => ({ id: m.id, name: m.name, active: m.is_active }))
      .toSorted((a, b) => Number(b.active) - Number(a.active) || a.id - b.id)
  }
  return (balances.data ?? []).map((b) => ({ id: b.member_id, name: b.name, active: b.is_active }))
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

/**
 * 打款记录：按成员、年份筛选，新的在前，一页 20 笔；能按打款日期、成员、税前、税后、记录于排序（按打款日期以外的列排时，
 * 先取回符合条件的全部再排、再分页，见 payments-model.ts「打款记录的排序」）。换页、换条件时先留着上一页（淡一点），新的一页到了再换。
 * 年份下拉以实际的数据为准（GET /api/years：有结算期或打款的年份，加上今年）。表尾是符合条件的全部打款的合计（接口的 totals，
 * 不受分页影响）。负数一笔是冲正，类型列标出来。有 payments.manage 的人每行有「删除」。
 * 只能看自己的人：接口只给他自己的记录（筛选、分页的总数也只算他的），所以没有成员筛选。
 */
export function RecordsPanel({ view, own, onChange, onDelete, adding, removing }: RecordsPanelProps) {
  const can = useAccess()
  const now = liveNowSeconds()
  const today = dayOf(now)
  const memberLabelId = useId()
  const memory = useRememberedParams('payments', ['member', 'year', 'records_sort'])
  const sort = useTableSort('records_sort', own ? { ...PAYMENT_SORT_COLUMNS, member: undefined } : PAYMENT_SORT_COLUMNS, PAYMENT_DEFAULT_SORT, ['page'])
  const paged = serverOrdered(sort.sort)
  const yearLabelId = useId()
  const choices = useMemberChoices(!own)
  const years = useQuery(yearsQuery())
  const scopeFilter: PaymentFilter = {
    ...(own || view.member === null ? {} : { member_id: view.member }),
    ...(view.year === null ? {} : { year: view.year }),
  }
  const pageQuery = usePaymentPage({ ...scopeFilter, limit: PAGE_SIZE, offset: (view.page - 1) * PAGE_SIZE }, paged)
  const allQuery = useAllPayments(scopeFilter, !paged)
  // 按别的列排、全部还没取回来时：先留着眼前这一页（淡一点），取回来再换成排好的
  const query = paged || allQuery.data === undefined ? pageQuery : allQuery
  const source = paged ? pageQuery : allQuery
  const waiting = query.isPlaceholderData || (!paged && allQuery.data === undefined && !allQuery.isError)
  const total = query.data?.total ?? 0
  const page = clampPage(view.page, total)
  const info = pageInfo(page, total)
  const memberName = (id: number) => choices.find((c) => c.id === id)?.name ?? `成员 ${id}`
  const loaded = query.data?.items ?? []
  const items = paged || waiting ? loaded : slicePage(sort.apply(loaded, paymentSortValue, (p) => p.id), page)
  // 亲手记的那一笔高亮一次，删掉的那一笔淡出（翻页、筛选、排序带来的进出不动）
  const changes = useUserListChanges(items.map((p) => p.id), { adding, removing })

  // 页码超出了（删掉了最后一页的最后一笔、链接里的页码太大）：回到最后一页
  const outOfRange = query.data !== undefined && !waiting && page !== view.page
  useEffect(() => {
    if (outOfRange) onChange({ page })
  }, [outOfRange, page, onChange])

  const filtering = (!own && view.member !== null) || view.year !== null
  const scope = [
    !own && view.member !== null ? memberName(view.member) : null,
    view.year !== null ? `${view.year} 年` : null,
  ].filter(Boolean)

  let body
  if (source.isError && source.data === undefined) {
    body = <BlockError what="打款记录" error={source.error} onRetry={() => void source.refetch()} retrying={source.isFetching} />
  } else if (query.data === undefined) body = <TableSkeleton />
  else if (total === 0) {
    body = filtering ? (
      <StateLine
        action={
          <Button size="sm" onClick={() => onChange({ member: null, year: null })}>
            清除筛选
          </Button>
        }
      >
        无匹配记录
      </StateLine>
    ) : (
      <StateLine>没有打款记录</StateLine>
    )
  } else {
    const totals = query.data?.totals
    const postTax = totals ? postTaxTotal(totals) : null
    body = (
      <div
        aria-busy={waiting || undefined}
        className={cn('transition-opacity duration-(--dur-fast)', waiting && 'opacity-60')}
      >
        <div className="max-sm:hidden">
          <SortBar by={sort} labels={SORT_LABELS} />
          <Table density="compact">
            <TableCaption>{`打款记录${scope.length > 0 ? `（${scope.join('、')}）` : ''}，第 ${info.first}–${info.last} 笔，共 ${total} 笔`}</TableCaption>
            <TableHeader>
              <TableRow>
                <SortHead by={sort} col="date">
                  打款日期
                </SortHead>
                {!own && (
                  <SortHead by={sort} col="member">
                    成员
                  </SortHead>
                )}
                <TableHead>类型</TableHead>
                <SortHead by={sort} col="amount" numeric>
                  税前（元）
                </SortHead>
                <SortHead by={sort} col="postTax" numeric>
                  税后（元）
                </SortHead>
                <TableHead>备注</TableHead>
                <SortHead by={sort} col="created">
                  记录于
                </SortHead>
                {onDelete && (
                  <TableHead className="text-right">
                    <span className="sr-only">操作</span>
                  </TableHead>
                )}
              </TableRow>
            </TableHeader>
            <TableBody>
              <AnimatedRows removed={changes.removed}>
                {items.map((p) => (
                  <AnimatedRow as="tr" key={p.id} rowKey={p.id} fresh={changes.isFresh(p.id)} {...tableRowProps({})}>
                    <TableRowHeader className="font-normal tabular-nums">{p.payment_date}</TableRowHeader>
                    {!own && (
                      <TableCell>
                        {can('members') ? (
                          <Link to={`/members/${p.member_id}`} className="rounded-sm font-medium hover:underline">
                            {p.member_name}
                          </Link>
                        ) : (
                          <span className="font-medium">{p.member_name}</span>
                        )}
                      </TableCell>
                    )}
                    <TableCell>{p.amount_fen < 0 ? <StatusTag tone="warn">冲正</StatusTag> : <span className="text-ink2">打款</span>}</TableCell>
                    <TableCell numeric>
                      <Num value={p.amount_fen} kind="fen" negative="bad" />
                    </TableCell>
                    <TableCell numeric>
                      <Num value={p.post_tax_fen} kind="fen" negative="bad" />
                    </TableCell>
                    <TableCell className="max-w-72 truncate text-ink2" title={p.notes || undefined}>
                      {p.notes || <Num value={null} />}
                    </TableCell>
                    <TableCell className="text-ink3 tabular-nums">
                      <Stamp at={p.created_at} now={now} />
                    </TableCell>
                    {onDelete && (
                      <TableCell className="text-right">
                        <Button
                          size="xs"
                          variant="ghost"
                          className="hover:bg-badbg hover:text-bad"
                          aria-label={`删除 ${p.payment_date} 给${p.member_name}的打款 ${formatFen(p.amount_fen)}`}
                          onClick={() => onDelete(p)}
                        >
                          删除
                        </Button>
                      </TableCell>
                    )}
                  </AnimatedRow>
                ))}
              </AnimatedRows>
            </TableBody>
            {totals && (
              <TableFooter>
                <TableRow className="hover:bg-transparent">
                  <TableRowHeader colSpan={own ? 2 : 3}>{`合计 ${formatInteger(total)} 笔`}</TableRowHeader>
                  <TableCell numeric>
                    <Num value={totals.amount_fen} kind="fen" negative="bad" />
                  </TableCell>
                  <TableCell numeric>
                    <Num value={postTax?.fen ?? null} kind="fen" negative="bad" />
                  </TableCell>
                  <TableCell colSpan={onDelete ? 3 : 2} className="text-xs text-ink3 tabular-nums">
                    {postTax && postTax.missing > 0 ? `${formatInteger(postTax.missing)} 笔未填税后` : null}
                  </TableCell>
                </TableRow>
              </TableFooter>
            )}
          </Table>
        </div>
        <SortBar mode="always" by={sort} labels={own ? { ...SORT_LABELS, member: undefined } : SORT_LABELS} className="sm:hidden" />
        <MobileList
          label="打款记录"
          motion={{ Rows: AnimatedRows, Row: AnimatedRow, changes }}
          items={items.map((p) => ({
            key: p.id,
            title: own ? p.payment_date : `${p.payment_date} · ${p.member_name}`,
            value: <Num value={p.amount_fen} kind="fen" negative="bad" />,
            meta: (
              <>
                {p.amount_fen < 0 ? <StatusTag tone="warn">冲正</StatusTag> : <span>打款</span>}
                {p.notes && <span className="truncate">{p.notes}</span>}
              </>
            ),
            details: [
              { label: '税后（元）', value: <Num value={p.post_tax_fen} kind="fen" negative="bad" /> },
              { label: '备注', value: p.notes || <Num value={null} /> },
              { label: '记录于', value: <Stamp at={p.created_at} now={now} /> },
            ],
            actions: onDelete && (
              <Button size="sm" className="hover:bg-badbg hover:text-bad" onClick={() => onDelete(p)}>
                删除
              </Button>
            ),
          }))}
          total={
            totals && {
              title: `合计 ${formatInteger(total)} 笔`,
              value: <Num value={totals.amount_fen} kind="fen" negative="bad" />,
              meta: (
                <>
                  <span>
                    {'税后 '}
                    <Num value={postTax?.fen ?? null} kind="fen" negative="bad" />
                  </span>
                  {postTax && postTax.missing > 0 && <span className="text-ink3">{`${formatInteger(postTax.missing)} 笔未填税后`}</span>}
                </>
              ),
            }
          }
        />
        {info.pages > 1 && (
          <nav
            aria-label="打款记录翻页"
            className="flex flex-wrap items-center justify-between gap-3 border-t border-line px-(--panel-x) py-1.5 text-sm text-ink2"
          >
            <span className="tabular-nums">{`第 ${formatInteger(info.first)}–${formatInteger(info.last)} 笔`}</span>
            <span className="flex items-center gap-2">
              <Button size="sm" disabled={!info.hasPrev} onClick={() => onChange({ page: page - 1 })}>
                上一页
              </Button>
              <span className="tabular-nums" aria-current="page">{`${page} / ${info.pages}`}</span>
              <Button size="sm" disabled={!info.hasNext} onClick={() => onChange({ page: page + 1 })}>
                下一页
              </Button>
            </span>
          </nav>
        )}
      </div>
    )
  }

  return (
    <Panel>
      <PanelHeader
        title={own ? '我的打款记录' : '打款记录'}
        description={query.data ? `${scope.length > 0 ? `${scope.join(' · ')} · ` : ''}${formatInteger(total)} 笔` : undefined}
      />
      <Toolbar
        label="筛选打款记录"
        className="gap-x-5"
        end={
          memory.custom && (
            <Button variant="link" size="sm" onClick={memory.reset}>
              恢复默认
            </Button>
          )
        }
      >
        {/* 成员：手机上收进「筛选」弹层（年份留在外面） */}
        {!own && (
          <ResponsiveFilters
            keys={['member']}
            count={view.member === null ? 0 : 1}
            chips={view.member === null ? [] : [{ label: memberName(view.member), keys: ['member', 'page'] }]}
          >
            <div className="flex items-center gap-2">
              <span id={memberLabelId} className="text-sm text-ink2">
                成员
              </span>
              <Select<number | 'all'>
                value={view.member ?? 'all'}
                onValueChange={(next) => next !== null && onChange({ member: next === 'all' ? null : next })}
              >
                <SelectTrigger aria-labelledby={memberLabelId} className="h-[30px] w-40">
                  <SelectValue>{(value: number | 'all') => (value === 'all' ? '全部成员' : memberName(value))}</SelectValue>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部成员</SelectItem>
                  {choices.map((m) => (
                    <SelectItem key={m.id} value={m.id}>
                      {m.active ? m.name : `${m.name}（已停用）`}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          </ResponsiveFilters>
        )}
        <div className="flex items-center gap-2">
          <span id={yearLabelId} className="text-sm text-ink2">
            年份
          </span>
          <Select<number | 'all'>
            value={view.year ?? 'all'}
            onValueChange={(next) => next !== null && onChange({ year: next === 'all' ? null : next })}
          >
            <SelectTrigger aria-labelledby={yearLabelId} className="h-[30px] w-32">
              <SelectValue>{(value: number | 'all') => (value === 'all' ? '全部年份' : `${value} 年`)}</SelectValue>
            </SelectTrigger>
            <SelectContent>
              <SelectItem value="all">全部年份</SelectItem>
              {paymentYearOptions(years.data ?? null, today, view.year).map((y) => (
                <SelectItem key={y} value={y}>
                  {y} 年
                </SelectItem>
              ))}
            </SelectContent>
          </Select>
        </div>
      </Toolbar>
      {body}
    </Panel>
  )
}
