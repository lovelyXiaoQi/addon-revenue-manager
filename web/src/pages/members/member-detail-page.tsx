import { useQuery } from '@tanstack/react-query'
import { Suspense, useState } from 'react'
import type * as React from 'react'
import { Link, useNavigate, useParams } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { membersQuery, useMemberDetail } from '@/api/queries/members'
import { useAccess } from '@/app/access'
import { useDocumentTitle } from '@/app/shell/document-title'
import { useListingFlags } from '@/pages/components/use-listing-flags'
import { StateLine } from '@/components/app/empty-state'
import { Hint } from '@/components/app/hint'
import { MobileList } from '@/components/app/mobile-list'
import { Num } from '@/components/app/num'
import { PageContent, PageHeader } from '@/components/app/page'
import { Panel, PanelFooter, PanelHeader } from '@/components/app/panel'
import { ShareBar } from '@/components/app/share-bar'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stat, StatStrip } from '@/components/app/stat-strip'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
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
import { dayOf, daysBetween } from '@/lib/bjtime'
import { PLACEHOLDER, formatDaysLeft, formatFen, formatInteger, formatStamp, formatYuan } from '@/lib/format'
import type { Balance, Member, MemberAccount, MemberComponentShare, MemberDetail, MemberPeriod } from '@/types/members'
import type { Payment, PaymentTotals } from '@/types/payments'
import { NotFoundPage } from '@/pages/status/not-found-page'

import { PaymentDialog } from '../payments/payment-dialog'
import { inactiveReason, paymentTotalsText, shortDay } from '../payments/payments-model'
import { SHARE_STATUS_TAG, shareStatus } from '../periods/period-model'
import { BlockedDelete, DeleteMemberDialog } from './delete-member-dialog'
import { MemberDialog } from './member-dialog'
import {
  MEMBER_COMPONENT_COLUMNS,
  MEMBER_PERIODS_SHOWN,
  MEMBER_PERIOD_COLUMNS,
  cycleText,
  memberComponentSortValue,
  memberPeriodSortValue,
  periodTotals,
  sortMemberShares,
} from './members-model'
import { ToggleMemberDialog } from './toggle-member-dialog'

/*
 * 成员详情：GET /api/members/{id} 一次取全——结余（停用的成员也有）、他有应得记录的各结算期（应得、已付、未付，
 * 已付未付是服务端按「先打的款先抵最早的应得」分摊好的）、他今天有份的组件和负责的组件、最近的打款和全部打款的合计、
 * 绑定到他的平台账号。每一块按看的人的权限给，没有权限的那一块是 null，页面上就不出那一块；几十个结算期也只是这一个请求。
 */

/** 窄屏（< 640px）上收起的列，省出位置给比例和金额。 */
const WIDE = 'hidden sm:table-cell'

/** 打款面板列几笔（接口给最近 20 笔；全部的在打款记录页）。 */
const RECENT = 8

// ───────────────────────── 结余 ─────────────────────────

/** 结余那一格下面：停用的写还在算的原因，结清了、超付了用状态词；结余 = 累计应得 − 已打款。 */
function balanceNote(balance: Balance): React.ReactNode {
  const state =
    balance.balance_fen < 0 ? <StatusTag status="overpaid" /> : balance.balance_fen === 0 ? <StatusTag status="paidOff" /> : null
  if (!balance.is_active) {
    const reason = inactiveReason(balance) ?? '已停用'
    return (
      <span className="inline-flex flex-wrap items-center gap-1.5">
        {reason}
        {state}
      </span>
    )
  }
  return state ?? '应得 − 已打款'
}

function BalanceStrip({ member, balance }: { member: Member; balance: Balance }) {
  const today = dayOf(liveNowSeconds())
  const deadline = balance.next_deadline
  const left = deadline ? daysBetween(today, deadline) : null
  let nextNote: React.ReactNode = balance.payout_cycle_days === null ? undefined : `周期 ${balance.payout_cycle_days} 天`
  if (balance.overdue_soon && left !== null) {
    nextNote = <StatusTag tone={left < 0 ? 'bad' : 'warn'}>{formatDaysLeft(left)}</StatusTag>
  } else if (balance.overdue_soon) nextNote = <StatusTag status="payoutDue" />
  return (
    <StatStrip label={`${member.name}的结余`}>
      <Stat label="累计应得（元）" value={formatYuan(balance.earned_fen)} changed={balance.earned_fen} />
      <Stat
        label="已打款（税前，元）"
        value={formatYuan(balance.paid_fen)}
        changed={balance.paid_fen}
        note={
          balance.last_payment_date
            ? `上次 ${shortDay(balance.last_payment_date, today)}（${balance.days_since_payment === 0 ? '今天' : `${balance.days_since_payment} 天前`}）`
            : '未打过款'
        }
      />
      <Stat
        label="结余（元）"
        value={<Num value={balance.balance_fen} kind="fen" negative="bad" />}
        note={balanceNote(balance)}
        changed={balance.balance_fen}
      />
      <Stat
        label="下次打款"
        value={deadline ? shortDay(deadline, today) : balance.payout_cycle_days === null ? '不提醒' : '未打过款'}
        note={nextNote}
      />
    </StatStrip>
  )
}

// ───────────────────────── 名下的组件 ─────────────────────────

function ComponentsPanel({ member, shares, className }: { member: Member; shares: MemberComponentShare[]; className?: string }) {
  const can = useAccess()
  const flags = useListingFlags()
  const sort = useTableSort('components_sort', MEMBER_COMPONENT_COLUMNS)
  const rows = sort.apply(
    sortMemberShares(shares).filter((r) => !flags.unlisted.has(r.component_id)),
    memberComponentSortValue,
    (r) => r.component_id,
  )
  return (
    <Panel className={className}>
      <PanelHeader title="有份的组件" description={rows.length > 0 ? `${rows.length} 个` : undefined} />
      {rows.length === 0 ? (
        <StateLine>没有组件</StateLine>
      ) : (
        <>
          <SortBar by={sort} labels={{ name: '组件', account: '网易账号', ratio: '当前比例', from: '生效日期' }} />
          <Table>
            <TableCaption>{`${member.name}有分成比例或负责的组件`}</TableCaption>
            <TableHeader>
              <TableRow>
                <SortHead by={sort} col="name">
                  组件
                </SortHead>
                <SortHead by={sort} col="account" className={WIDE}>
                  网易账号
                </SortHead>
                <SortHead by={sort} col="ratio">
                  当前比例
                </SortHead>
                <SortHead by={sort} col="from" className={WIDE}>
                  生效日期
                </SortHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {rows.map((r) => {
                const name = r.name || r.item_id
                return (
                  <TableRow key={r.component_id}>
                    <TableRowHeader>
                      <span className="flex flex-wrap items-center gap-x-2 gap-y-0.5">
                        {can('components') ? (
                          <Link to={`/components/${r.component_id}`} className={`rounded-sm hover:underline ${r.name ? '' : 'tabular-nums'}`}>
                            {name}
                          </Link>
                        ) : (
                          <span className={r.name ? undefined : 'tabular-nums'}>{name}</span>
                        )}
                        {r.is_owner && <Badge>负责人</Badge>}
                      </span>
                      <span className="mt-0.5 block text-xs font-normal text-ink3 sm:hidden">
                        {r.effective_from ? `${r.account_label} · ${r.effective_from} 起` : r.account_label}
                      </span>
                    </TableRowHeader>
                    <TableCell className={`text-ink2 ${WIDE}`}>{r.account_label}</TableCell>
                    <TableCell>{r.ratio_bps === null ? <span className="text-ink3">{PLACEHOLDER}</span> : <ShareBar bps={r.ratio_bps} showValue />}</TableCell>
                    <TableCell className={`text-ink2 tabular-nums ${WIDE}`}>{r.effective_from ?? PLACEHOLDER}</TableCell>
                  </TableRow>
                )
              })}
            </TableBody>
          </Table>
        </>
      )}
    </Panel>
  )
}

// ───────────────────────── 打款记录 ─────────────────────────

function PaymentsPanel({
  member,
  payments,
  className,
}: {
  member: Member
  payments: { recent: Payment[]; totals: PaymentTotals }
  className?: string
}) {
  const can = useAccess()
  const now = liveNowSeconds()
  const { totals } = payments
  const items = payments.recent.slice(0, RECENT)
  return (
    <Panel className={className}>
      <PanelHeader
        title="打款记录"
        description={totals.count > items.length ? `最近 ${items.length} 笔` : undefined}
        actions={
          totals.count > 0 &&
          can('payments') && (
            <Link to={`/payments?member=${member.id}`} className="text-link text-sm">
              {`全部 ${formatInteger(totals.count)} 笔`}
            </Link>
          )
        }
      />
      {items.length === 0 ? (
        <StateLine>没有打款记录</StateLine>
      ) : (
        <>
          <div className="max-sm:hidden">
            <Table>
              <TableCaption>{`${member.name}最近的打款，新的在前`}</TableCaption>
              <TableHeader>
                <TableRow>
                  <TableHead>打款日期</TableHead>
                  <TableHead numeric>税前</TableHead>
                  <TableHead numeric>税后</TableHead>
                  <TableHead>备注</TableHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {items.map((p) => (
                  <TableRow key={p.id}>
                    <TableRowHeader className="font-normal tabular-nums" title={`记录于 ${formatStamp(p.created_at, now)}`}>
                      {p.payment_date}
                    </TableRowHeader>
                    <TableCell numeric className={p.amount_fen < 0 ? 'text-bad' : undefined}>
                      {formatFen(p.amount_fen)}
                    </TableCell>
                    <TableCell numeric className={p.post_tax_fen === null ? 'text-ink3' : undefined}>
                      {p.post_tax_fen === null ? PLACEHOLDER : formatFen(p.post_tax_fen)}
                    </TableCell>
                    <TableCell className="max-w-52 truncate text-ink2" title={p.notes || undefined}>
                      {p.notes || <span className="text-ink3">{PLACEHOLDER}</span>}
                    </TableCell>
                  </TableRow>
                ))}
              </TableBody>
            </Table>
          </div>
          <MobileList
            label={`${member.name}最近的打款`}
            items={items.map((p) => ({
              key: p.id,
              title: <span className="tabular-nums">{p.payment_date}</span>,
              value: <Num value={p.amount_fen} kind="fen" negative="bad" />,
              meta: (
                <>
                  <span className="tabular-nums">{p.post_tax_fen === null ? '税后 —' : `税后 ${formatFen(p.post_tax_fen)}`}</span>
                  {p.notes && <span className="truncate">{p.notes}</span>}
                </>
              ),
            }))}
          />
          <PanelFooter className="tabular-nums">{`全部 ${formatInteger(totals.count)} 笔：${paymentTotalsText(totals)}`}</PanelFooter>
        </>
      )}
    </Panel>
  )
}

// ───────────────────────── 各结算期的应得 ─────────────────────────

const PERIOD_SORT_LABELS = { period: '结算期', earned: '应得', paid: '已付', unpaid: '未付', status: '状态' }

/** 手机上一期（和合计）的第二行：应得、已付、未付。 */
function PeriodAmounts({ earned, paid, unpaid }: { earned: number; paid: number; unpaid: number }) {
  return (
    <>
      <span className="tabular-nums">{`应得 ${formatFen(earned)}`}</span>
      <span className="tabular-nums">{`已付 ${formatFen(paid)}`}</span>
      <span className="tabular-nums">{`未付 ${formatFen(unpaid)}`}</span>
    </>
  )
}

/** 各结算期的应得、已付、未付：新的在前，先列 MEMBER_PERIODS_SHOWN 期，要看更早的再展开（数据已经在手上）。 */
function PeriodsPanel({ member, periods }: { member: Member; periods: MemberPeriod[] }) {
  const can = useAccess()
  const [expanded, setExpanded] = useState(false)
  const sort = useTableSort('periods_sort', MEMBER_PERIOD_COLUMNS, { key: 'period', dir: 'desc' })
  const byPeriod = sort.sort?.key === 'period' && sort.sort.dir === 'desc'
  const ordered = sort.apply(periods, memberPeriodSortValue, (r) => r.period_id)
  const shown = expanded || !byPeriod ? ordered : ordered.slice(0, MEMBER_PERIODS_SHOWN)
  const hidden = periods.length - shown.length
  const totals = periodTotals(periods)
  return (
    <Panel>
      <PanelHeader
        title="各结算期应得"
        description={periods.length > 0 ? `${formatInteger(periods.length)} 期` : undefined}
        actions={<Hint label="已付、未付的口径">打款按先后依次抵扣最早的应得，多打的不记到任何一期</Hint>}
      />
      {periods.length === 0 ? (
        <StateLine>没有应得</StateLine>
      ) : (
        <>
          <div className="max-sm:hidden">
            <SortBar by={sort} labels={PERIOD_SORT_LABELS} />
            <Table>
              <TableCaption>{`${member.name}各结算期的应得、已付、未付`}</TableCaption>
              <TableHeader>
                <TableRow>
                  <SortHead by={sort} col="period">
                    结算期
                  </SortHead>
                  <SortHead by={sort} col="earned" numeric>
                    应得
                  </SortHead>
                  <SortHead by={sort} col="paid" numeric className={WIDE}>
                    已付
                  </SortHead>
                  <SortHead by={sort} col="unpaid" numeric>
                    未付
                  </SortHead>
                  <SortHead by={sort} col="status">
                    状态
                  </SortHead>
                </TableRow>
              </TableHeader>
              <TableBody>
                {shown.map((r) => {
                  const status = SHARE_STATUS_TAG[shareStatus(r)]
                  return (
                    <TableRow key={r.period_id}>
                      <TableRowHeader>
                        {can('periods') ? (
                          <Link to={`/periods/${r.period_id}`} className="rounded-sm tabular-nums hover:underline">
                            {`${r.label} 结算期`}
                          </Link>
                        ) : (
                          <span className="tabular-nums">{`${r.label} 结算期`}</span>
                        )}
                      </TableRowHeader>
                      <TableCell numeric>{formatFen(r.earned_fen)}</TableCell>
                      <TableCell numeric className={`text-ink2 ${WIDE}`}>
                        {formatFen(r.paid_fen)}
                      </TableCell>
                      <TableCell numeric>{formatFen(r.unpaid_fen)}</TableCell>
                      <TableCell>
                        <StatusTag tone={status.tone}>{status.label}</StatusTag>
                      </TableCell>
                    </TableRow>
                  )
                })}
              </TableBody>
              {periods.length > 1 && (
                <TableFooter>
                  <TableRow className="hover:bg-transparent">
                    <TableRowHeader>{`全部 ${formatInteger(totals.count)} 期合计`}</TableRowHeader>
                    <TableCell numeric>{formatFen(totals.earned)}</TableCell>
                    <TableCell numeric className={WIDE}>
                      {formatFen(totals.paid)}
                    </TableCell>
                    <TableCell numeric>{formatFen(totals.unpaid)}</TableCell>
                    <TableCell />
                  </TableRow>
                </TableFooter>
              )}
            </Table>
          </div>
          <SortBar mode="always" by={sort} labels={PERIOD_SORT_LABELS} className="sm:hidden" />
          <MobileList
            label={`${member.name}各结算期的应得`}
            items={shown.map((r) => {
              const status = SHARE_STATUS_TAG[shareStatus(r)]
              return {
                key: r.period_id,
                title: <span className="tabular-nums">{`${r.label} 结算期`}</span>,
                value: <StatusTag tone={status.tone}>{status.label}</StatusTag>,
                meta: <PeriodAmounts earned={r.earned_fen} paid={r.paid_fen} unpaid={r.unpaid_fen} />,
                to: can('periods') ? `/periods/${r.period_id}` : undefined,
              }
            })}
            total={
              periods.length > 1
                ? { title: `全部 ${formatInteger(totals.count)} 期合计`, meta: <PeriodAmounts earned={totals.earned} paid={totals.paid} unpaid={totals.unpaid} /> }
                : undefined
            }
          />
          {byPeriod && (hidden > 0 || expanded) && periods.length > MEMBER_PERIODS_SHOWN && (
            <div className="border-t border-line px-(--panel-x) py-2">
              <Button size="sm" aria-expanded={expanded} onClick={() => setExpanded((e) => !e)}>
                {expanded ? `只显示最近 ${MEMBER_PERIODS_SHOWN} 期` : `显示更早 ${formatInteger(hidden)} 期`}
              </Button>
            </div>
          )}
        </>
      )}
    </Panel>
  )
}

// ───────────────────────── 页面 ─────────────────────────

/** 页头里绑定的平台账号（只有管理平台账号的人看得到）。 */
function BoundAccounts({ accounts }: { accounts: MemberAccount[] }) {
  if (accounts.length === 0) return <span>没有绑定平台账号</span>
  return (
    <span>
      绑定的平台账号{' '}
      {accounts.map((a, i) => (
        <span key={a.id}>
          {i > 0 && '、'}
          <Link to={`/system/users?q=${encodeURIComponent(a.username)}`} className="text-link">
            {a.display_name === a.username ? a.username : `${a.display_name}（${a.username}）`}
          </Link>
          {!a.is_active && <span className="text-ink3">（已停用）</span>}
        </span>
      ))}
    </span>
  )
}

/** 一块都没有权限看（只能看成员名单）时的说明。 */
function sees(detail: MemberDetail): boolean {
  return detail.balance !== null || detail.periods !== null || detail.shares !== null || detail.payments !== null
}

function MemberDetailView({ id }: { id: number }) {
  const can = useAccess()
  const detail = useMemberDetail(id)
  const { member } = detail
  useDocumentTitle(`${member.name} · 成员`)
  // 改名时查重名要全部成员的名字（只有能管理成员的人才取）
  const members = useQuery({ ...membersQuery(), enabled: can('manageMembers') })
  const [paying, setPaying] = useState(false)
  const [editing, setEditing] = useState(false)
  const [toggling, setToggling] = useState<Member | null>(null)
  const [deleting, setDeleting] = useState<Member | null>(null)
  const navigate = useNavigate()

  const actions: React.ReactNode[] = []
  if (can('managePayments')) {
    actions.push(
      <Button key="pay" variant="primary" onClick={() => setPaying(true)}>
        记一笔打款
      </Button>,
    )
  }
  if (can('manageMembers')) {
    actions.push(
      <Button key="edit" onClick={() => setEditing(true)}>
        编辑
      </Button>,
      <Button key="toggle" variant={member.is_active ? 'danger' : 'default'} onClick={() => setToggling(member)}>
        {member.is_active ? '停用' : '启用'}
      </Button>,
    )
    if (detail.can_delete === true) {
      actions.push(
        <Button key="delete" variant="danger" onClick={() => setDeleting(member)}>
          删除
        </Button>,
      )
    } else if (detail.can_delete === false) {
      actions.push(<BlockedDelete key="delete" name={member.name} reasons={detail.delete_blockers ?? []} size="md" variant="danger" />)
    }
  }

  return (
    <>
      <PageHeader
        title={member.name}
        after={member.is_active ? <StatusTag tone="ok">在职</StatusTag> : <StatusTag>已停用</StatusTag>}
        meta={
          <>
            <span>
              打款提醒 <span className="text-ink">{cycleText(member.payout_cycle_days)}</span>
            </span>
            {detail.accounts && <BoundAccounts accounts={detail.accounts} />}
          </>
        }
        actions={actions.length > 0 ? actions : undefined}
      />
      <PageContent>
        {detail.balance && <BalanceStrip member={member} balance={detail.balance} />}
        {(detail.shares || detail.payments) && (
          <div className="flex flex-wrap items-start gap-5">
            {detail.shares && <ComponentsPanel member={member} shares={detail.shares} className="min-w-0 flex-[3_1_520px]" />}
            {detail.payments && <PaymentsPanel member={member} payments={detail.payments} className="min-w-0 flex-[2_1_340px]" />}
          </div>
        )}
        {detail.periods && <PeriodsPanel member={member} periods={detail.periods} />}
        {!sees(detail) && (
          <div className="rounded-lg border border-line bg-surf">
            <StateLine>无结余、组件、应得和打款的查看权限</StateLine>
          </div>
        )}
      </PageContent>
      {can('managePayments') && <PaymentDialog open={paying} onOpenChange={setPaying} defaultMember={member.id} />}
      {can('manageMembers') && (
        <>
          <MemberDialog open={editing} onOpenChange={setEditing} member={member} members={members.data ?? [member]} />
          <ToggleMemberDialog member={toggling} onClose={() => setToggling(null)} />
          <DeleteMemberDialog
            member={deleting}
            bound={detail.accounts?.length ?? null}
            onClose={() => setDeleting(null)}
            onDeleted={() => void navigate('/members', { replace: true })}
          />
        </>
      )}
    </>
  )
}

function DetailSkeleton() {
  return (
    <div aria-busy="true">
      <output className="sr-only">正在加载成员</output>
      <div className="flex flex-col gap-3 border-b border-line bg-surf px-(--page-x) py-4 shell:px-(--page-x-shell)">
        <div className="flex items-center gap-2.5">
          <Skeleton className="h-6 w-28" />
          <Skeleton className="h-[22px] w-14 rounded-sm" />
        </div>
        <Skeleton className="h-4 w-40" />
      </div>
      <PageContent>
        <Skeleton className="h-[88px] rounded-lg" />
        <div className="flex flex-wrap items-start gap-5">
          <Skeleton className="h-56 min-w-0 flex-[3_1_520px] rounded-lg" />
          <Skeleton className="h-56 min-w-0 flex-[2_1_340px] rounded-lg" />
        </div>
        <Skeleton className="h-72 rounded-lg" />
      </PageContent>
    </div>
  )
}

/**
 * 成员详情：结余、有份的组件和当前比例、最近的打款和合计、各结算期的应得（已付、未付用服务端分摊的数）、绑定的平台账号。
 * 没有这位成员时是「找不到」（接口的 404 由路由的错误边界接住）；出错时同样由错误边界给出原因和重试。
 */
export function MemberDetailPage() {
  const { memberId } = useParams()
  const id = Number(memberId)
  if (!Number.isSafeInteger(id) || id <= 0) return <NotFoundPage />
  return (
    <Suspense fallback={<DetailSkeleton />}>
      <MemberDetailView id={id} />
    </Suspense>
  )
}
