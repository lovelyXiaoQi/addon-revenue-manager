import { Link } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { useBalances } from '@/api/queries/members'
import { useAccess } from '@/app/access'
import { StateLine } from '@/components/app/empty-state'
import { MobileList } from '@/components/app/mobile-list'
import { Num } from '@/components/app/num'
import { Panel, PanelHeader } from '@/components/app/panel'
import { RowMenu } from '@/components/app/row-menu'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stat, StatSkeleton, StatStrip } from '@/components/app/stat-strip'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { ChangedValue } from '@/components/motion/changed-value'
import { Button, ButtonLink } from '@/components/ui/button'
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
import { dayOf } from '@/lib/bjtime'
import { formatMonthDay, formatYuan } from '@/lib/format'
import type { Balance } from '@/types/members'

import { BalanceAmount, LastPayment, NextPayout } from './balance-cells'
import { BALANCE_COLUMNS, balanceSortValue, inactiveReason } from './payments-model'

/** 窄屏（< 640px）上收起的列（手机宽度下是卡片，这里管的是表格本身）：累计应得、已打款在成员页里有。 */
const WIDE = 'hidden sm:table-cell'

const SORT_LABELS = { name: '成员', earned: '累计应得（元）', paid: '已打款（税前，元）', balance: '结余（元）', last: '上次打款', next: '下次打款' }

type TeamBalancesProps = {
  /** 地址里 ?member= 选中的成员，这一行高亮。 */
  selected: number | null
  /** 只看这位成员的打款记录。 */
  onFilter: (memberId: number) => void
  /** 给这位成员记一笔（有 payments.manage 时才有）。 */
  onPay: ((memberId: number) => void) | null
}

/**
 * 能看全部结余的人：每位成员的累计应得、已打款、结余、上次和下次打款。名单以服务端为准：在职的，
 * 加上还有余额、或还在某个组件当前分成比例里的已停用成员（标「已停用」和还在的原因；「记一笔」照常能用，结清余款）。
 * 结余 = 各结算期已计算的应得 − 已打款（税前），为负是超付。
 */
export function TeamBalancesPanel({ selected, onFilter, onPay }: TeamBalancesProps) {
  const can = useAccess()
  const list = useBalances()
  const today = dayOf(liveNowSeconds())
  // 合计行不动
  const sort = useTableSort('balance_sort', BALANCE_COLUMNS)
  const balances = sort.apply(list, balanceSortValue, (b) => b.member_id)
  const sum = (pick: (b: Balance) => number) => balances.reduce((t, b) => t + pick(b), 0)
  const over = balances.filter((b) => b.balance_fen < 0).length
  const inactive = balances.filter((b) => !b.is_active).length
  return (
    <Panel>
      <PanelHeader
        title="成员结余"
        description={balances.length > 0 ? `${balances.length} 人` : undefined}
        actions={
          (over > 0 || inactive > 0) && (
            <span className="flex flex-wrap gap-x-3 tabular-nums">
              {inactive > 0 && <span>{`已停用 ${inactive}`}</span>}
              {over > 0 && <span className="text-bad">{`已超付 ${over}`}</span>}
            </span>
          )
        }
      />
      {balances.length === 0 ? (
        <StateLine action={can('members') && <ButtonLink size="sm" render={<Link to="/members" />}>成员</ButtonLink>}>没有成员</StateLine>
      ) : (
        <>
          <div className="max-sm:hidden">
            <SortBar by={sort} labels={SORT_LABELS} />
            <Table density="compact">
              <TableCaption>成员结余</TableCaption>
              <TableHeader>
                <TableRow>
                  <SortHead by={sort} col="name">
                    成员
                  </SortHead>
                  <SortHead by={sort} col="earned" numeric className={WIDE}>
                    累计应得（元）
                  </SortHead>
                  <SortHead by={sort} col="paid" numeric className={WIDE}>
                    已打款（税前，元）
                  </SortHead>
                  <SortHead by={sort} col="balance" numeric>
                    结余（元）
                  </SortHead>
                  <SortHead by={sort} col="last" className={WIDE}>
                    上次打款
                  </SortHead>
                  <SortHead by={sort} col="next">
                    下次打款
                  </SortHead>
                  <TableHead className="text-right">
                    <span className="sr-only">操作</span>
                  </TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {balances.map((b) => (
                  <TableRow key={b.member_id} data-selected={b.member_id === selected || undefined}>
                    <TableRowHeader className={b.is_active ? undefined : 'font-normal text-ink2'}>
                      <span className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
                        {can('members') ? (
                          <Link to={`/members/${b.member_id}`} className="rounded-sm hover:underline">
                            {b.name}
                          </Link>
                        ) : (
                          b.name
                        )}
                        {!b.is_active && <StatusTag>{inactiveReason(b)}</StatusTag>}
                      </span>
                    </TableRowHeader>
                    <TableCell numeric className={WIDE}>
                      <Num value={b.earned_fen} kind="fen" />
                    </TableCell>
                    <TableCell numeric className={WIDE}>
                      <Num value={b.paid_fen} kind="fen" />
                    </TableCell>
                    <TableCell numeric className="font-medium">
                      <ChangedValue signal={b.balance_fen}>
                        <BalanceAmount fen={b.balance_fen} />
                      </ChangedValue>
                    </TableCell>
                    <TableCell className={WIDE}>
                      <LastPayment balance={b} today={today} />
                    </TableCell>
                    <TableCell>
                      <NextPayout balance={b} today={today} />
                    </TableCell>
                    <TableCell className="text-right">
                      <span className="inline-flex items-center gap-1">
                        <Button
                          size="xs"
                          variant="ghost"
                          aria-pressed={b.member_id === selected}
                          aria-label={`只看${b.name}的打款记录`}
                          onClick={() => onFilter(b.member_id)}
                        >
                          看记录
                        </Button>
                        {onPay && (
                          <Button size="xs" aria-label={`给${b.name}记一笔打款`} onClick={() => onPay(b.member_id)}>
                            记一笔
                          </Button>
                        )}
                      </span>
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
              {balances.length > 1 && (
                <TableFooter>
                  <TableRow className="hover:bg-transparent">
                    <TableRowHeader>合计</TableRowHeader>
                    <TableCell numeric className={WIDE}>
                      <Num value={sum((b) => b.earned_fen)} kind="fen" />
                    </TableCell>
                    <TableCell numeric className={WIDE}>
                      <Num value={sum((b) => b.paid_fen)} kind="fen" />
                    </TableCell>
                    <TableCell numeric>
                      <ChangedValue signal={sum((b) => b.balance_fen)}>
                        <BalanceAmount fen={sum((b) => b.balance_fen)} />
                      </ChangedValue>
                    </TableCell>
                    <TableCell colSpan={3} />
                  </TableRow>
                </TableFooter>
              )}
            </Table>
          </div>
          <SortBar mode="always" by={sort} labels={SORT_LABELS} className="sm:hidden" />
          <MobileList
            label="成员结余"
            items={balances.map((b) => ({
              key: b.member_id,
              title: <span className={b.is_active ? undefined : 'font-normal text-ink2'}>{b.name}</span>,
              value: (
                <ChangedValue signal={b.balance_fen}>
                  <BalanceAmount fen={b.balance_fen} />
                </ChangedValue>
              ),
              meta: (
                <>
                  {!b.is_active && <StatusTag>{inactiveReason(b)}</StatusTag>}
                  <span className="inline-flex items-center gap-1">
                    下次
                    <NextPayout balance={b} today={today} />
                  </span>
                  <span className="inline-flex items-center gap-1">
                    上次
                    <LastPayment balance={b} today={today} />
                  </span>
                </>
              ),
              to: can('members') ? `/members/${b.member_id}` : undefined,
              aside: (
                <RowMenu
                  label={`「${b.name}」的更多操作`}
                  items={[
                    { label: '看记录', onSelect: () => onFilter(b.member_id) },
                    onPay && { label: '记一笔…', onSelect: () => onPay(b.member_id) },
                  ]}
                />
              ),
            }))}
            total={
              balances.length > 1
                ? {
                    title: '合计',
                    value: (
                      <ChangedValue signal={sum((b) => b.balance_fen)}>
                        <BalanceAmount fen={sum((b) => b.balance_fen)} />
                      </ChangedValue>
                    ),
                  }
                : undefined
            }
          />
        </>
      )}
    </Panel>
  )
}

/** 只能看自己的人：「我的结余」一条统计。没有绑定成员时说明原因。 */
export function MyBalanceStrip() {
  const [mine] = useBalances()
  if (!mine) {
    return (
      <div className="rounded-lg border border-line bg-surf">
        <StateLine>未绑定成员</StateLine>
      </div>
    )
  }
  let next = '不提醒'
  if (mine.next_deadline) next = formatMonthDay(mine.next_deadline)
  else if (mine.payout_cycle_days !== null) next = '未打过款'
  return (
    <StatStrip label="我的结余">
      <Stat label="累计应得（元）" value={formatYuan(mine.earned_fen)} changed={mine.earned_fen} />
      <Stat
        label="已打款（税前，元）"
        value={formatYuan(mine.paid_fen)}
        changed={mine.paid_fen}
        note={mine.last_payment_date ? `上次 ${formatMonthDay(mine.last_payment_date)}` : '未打过款'}
      />
      <Stat
        label="结余（元）"
        value={<Num value={mine.balance_fen} kind="fen" negative="bad" />}
        note={mine.balance_fen < 0 ? <StatusTag status="overpaid" /> : undefined}
        changed={mine.balance_fen}
      />
      <Stat
        label="下次打款"
        value={next}
        note={mine.payout_cycle_days === null ? undefined : `周期 ${mine.payout_cycle_days} 天`}
      />
    </StatStrip>
  )
}

export function TeamBalancesSkeleton() {
  return (
    <div aria-busy="true" className="rounded-lg border border-line bg-surf">
      <div className="border-b border-line px-(--panel-x) py-3">
        <Skeleton className="h-5 w-24" />
      </div>
      <div className="flex flex-col gap-3 px-(--panel-x) py-4">
        {[0, 1, 2, 3].map((i) => (
          <Skeleton key={i} className="h-5" />
        ))}
      </div>
    </div>
  )
}

export function MyBalanceSkeleton() {
  return (
    <StatStrip label="正在加载我的结余">
      <StatSkeleton label="累计应得（元）" />
      <StatSkeleton label="已打款（税前，元）" />
      <StatSkeleton label="结余（元）" />
      <StatSkeleton label="下次打款" />
    </StatStrip>
  )
}
