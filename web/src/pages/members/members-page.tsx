import { useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { Plus } from 'lucide-react'
import { Suspense, useState } from 'react'
import type * as React from 'react'
import { Link } from 'react-router'

import { componentsQuery } from '@/api/queries/components'
import { balancesQuery, useMembers } from '@/api/queries/members'
import { useAccess } from '@/app/access'
import { TopbarActions } from '@/app/shell/topbar-slots'
import { CopyCell } from '@/components/app/copy-cell'
import { StateLine } from '@/components/app/empty-state'
import { MobileList } from '@/components/app/mobile-list'
import { Num } from '@/components/app/num'
import { PageContent } from '@/components/app/page'
import { RowMenu } from '@/components/app/row-menu'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { ROW_LINK, ROW_LINK_ABOVE, ROW_LINK_ROW, openRowLink } from '@/components/ui/row-link'
import { Skeleton } from '@/components/ui/skeleton'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { PLACEHOLDER, fenToYuanInput } from '@/lib/format'
import type { Member, MemberAccount, MemberListItem } from '@/types/members'

import { BlockedDelete, DeleteMemberDialog } from './delete-member-dialog'
import { MemberDialog } from './member-dialog'
import { memberBlockerLabels, memberCardMeta, memberColumns, memberComponents, memberSortValue, sortMembers } from './members-model'
import { ToggleMemberDialog } from './toggle-member-dialog'

/** 窄屏（< 640px）上收起的列：打款周期和组件数在成员详情里有，省出位置给结余和操作。 */
const WIDE = 'hidden sm:table-cell'
/** 窄屏上行尾不放删除（成员详情里有）。 */
const NARROW_HIDDEN = 'hidden sm:inline-flex'

function Muted({ children = PLACEHOLDER }: { children?: React.ReactNode }) {
  return <span className="text-ink3">{children}</span>
}

type MemberTableProps = {
  members: readonly MemberListItem[]
  onEdit: ((member: Member) => void) | null
  onToggle: ((member: Member) => void) | null
  /** 删除（有 members.manage、接口给了 can_delete 时）；不能删的灰着，原因在悬停里。 */
  onDelete: ((member: MemberListItem) => void) | null
}

/** 绑定到这位成员的平台账号：显示名和用户名，停用的划掉。 */
function BoundAccounts({ accounts }: { accounts: readonly MemberAccount[] }) {
  if (accounts.length === 0) return <Muted />
  return (
    <span className="flex flex-wrap gap-x-2 gap-y-0.5">
      {accounts.map((a) => (
        <span key={a.id} title={a.is_active ? undefined : '已停用'} className={a.is_active ? 'text-ink' : 'text-ink3 line-through'}>
          {a.display_name}
          <span className="ml-1 font-mono text-xs text-ink3">{a.username}</span>
        </span>
      ))}
    </span>
  )
}

/**
 * 成员表：默认已启用的在前。能看全部结余的人多一列结余（已停用、结清了、也不在分成比例里的成员不在结余名单里，结余就是 0）；
 * 能看组件的人多一列「有份的组件」；接口给了绑定的平台账号（有 admin.users）时多一列「平台账号」。管理成员的人每行有
 * 「编辑」「停用 / 启用」「删除」（账目上出现过的不能删，原因在悬停里）。点表头排序（全部成员一次取回）。
 */
function MemberTable({ members, onEdit, onToggle, onDelete }: MemberTableProps) {
  const can = useAccess()
  const balances = useQuery({ ...balancesQuery(), enabled: can('balanceAll') })
  const components = useQuery({ ...componentsQuery(), enabled: can('components') })
  const manage = onEdit !== null || onToggle !== null || onDelete !== null
  const bound = members.some((m) => m.accounts !== undefined)
  // 默认已启用的在前（sortMembers）；点表头按那一列（地址栏 sort）
  const sort = useTableSort('sort', memberColumns({ balance: can('balanceAll'), shared: can('components'), accounts: bound }))
  const balanceOf = (m: Member) => {
    const b = balances.data?.find((x) => x.member_id === m.id)
    if (b) return b.balance_fen
    // 不在结余名单里的已停用成员：结清了，结余是 0
    return balances.data && !m.is_active ? 0 : null
  }
  const sharedOf = (m: Member) =>
    components.data ? memberComponents(components.data, m.id).filter((r) => r.ratio_bps !== null).length : null
  const rows = sort.apply(sortMembers(members), (m, key) => memberSortValue(m, key, { balance: balanceOf(m), shared: sharedOf(m) }), (m) => m.id)
  const labels = { name: '成员', status: '状态', cycle: '打款周期（天）', balance: '结余（元）', shared: '有份的组件', accounts: '平台账号' }
  return (
    <>
      <div className="max-sm:hidden">
        <SortBar by={sort} labels={labels} />
        <Table density="compact">
          <TableCaption>全部成员</TableCaption>
          <TableHeader>
            <TableRow>
              <SortHead by={sort} col="name">
                成员
              </SortHead>
              <SortHead by={sort} col="status">
                状态
              </SortHead>
              <SortHead by={sort} col="cycle" numeric className={WIDE}>
                打款周期（天）
              </SortHead>
              {can('balanceAll') && (
                <SortHead by={sort} col="balance" numeric>
                  结余（元）
                </SortHead>
              )}
              {can('components') && (
                <SortHead by={sort} col="shared" numeric className={WIDE}>
                  有份的组件
                </SortHead>
              )}
              {bound && (
                <SortHead by={sort} col="accounts" className={WIDE}>
                  平台账号
                </SortHead>
              )}
              {manage && (
                <TableHead className="text-right">
                  <span className="sr-only">操作</span>
                </TableHead>
              )}
            </TableRow>
          </TableHeader>
          <TableBody>
            {rows.map((m) => {
              const balance = balanceOf(m)
              const shared = sharedOf(m)
              return (
                <TableRow key={m.id} className={cn(ROW_LINK_ROW, !m.is_active && 'text-ink2')} onClick={openRowLink}>
                  <TableRowHeader className={m.is_active ? undefined : 'font-normal text-ink2'}>
                    <Link to={`/members/${m.id}`} data-row-link className={ROW_LINK} draggable={false}>
                      {m.name}
                    </Link>
                  </TableRowHeader>
                  <TableCell>
                    <StatusTag status={m.is_active ? 'enabled' : 'disabled'} />
                  </TableCell>
                  <TableCell numeric className={`text-ink2 ${WIDE}`}>
                    {m.payout_cycle_days === null ? <Muted>不提醒</Muted> : m.payout_cycle_days}
                  </TableCell>
                  {can('balanceAll') && (
                    <TableCell numeric>
                      {balance !== null ? (
                        <span className="inline-flex items-center gap-1.5">
                          {balance < 0 && <Badge tone="bad">已超付</Badge>}
                          <CopyCell value={fenToYuanInput(balance)} label="结余" numeric>
                            <Num value={balance} kind="fen" negative="bad" className={balance === 0 ? 'text-ink3' : undefined} />
                          </CopyCell>
                        </span>
                      ) : balances.isPending ? (
                        <Skeleton className="ml-auto h-4 w-20" />
                      ) : (
                        <Muted />
                      )}
                    </TableCell>
                  )}
                  {can('components') && (
                    <TableCell numeric className={WIDE}>
                      {shared === null ? <Skeleton className="ml-auto h-4 w-8" /> : shared === 0 ? <Muted>0</Muted> : shared}
                    </TableCell>
                  )}
                  {bound && (
                    <TableCell className={WIDE}>
                      <BoundAccounts accounts={m.accounts ?? []} />
                    </TableCell>
                  )}
                  {manage && (
                    <TableCell className="text-right">
                      <span className="inline-flex items-center gap-1">
                        {onEdit && (
                          <Button size="xs" variant="ghost" aria-label={`编辑${m.name}`} className={ROW_LINK_ABOVE} onClick={() => onEdit(m)}>
                            编辑
                          </Button>
                        )}
                        {onToggle && (
                          <Button
                            size="xs"
                            variant="ghost"
                            className={cn(ROW_LINK_ABOVE, m.is_active && 'hover:bg-badbg hover:text-bad')}
                            aria-label={m.is_active ? `停用${m.name}` : `启用${m.name}`}
                            onClick={() => onToggle(m)}
                          >
                            {m.is_active ? '停用' : '启用'}
                          </Button>
                        )}
                        {onDelete &&
                          m.can_delete !== undefined &&
                          (m.can_delete ? (
                            <Button
                              size="xs"
                              variant="ghost"
                              className={cn(ROW_LINK_ABOVE, NARROW_HIDDEN, 'hover:bg-badbg hover:text-bad')}
                              aria-label={`删除${m.name}`}
                              onClick={() => onDelete(m)}
                            >
                              删除
                            </Button>
                          ) : (
                            <BlockedDelete name={m.name} reasons={m.delete_blockers ?? []} className={cn(ROW_LINK_ABOVE, NARROW_HIDDEN)} />
                          ))}
                      </span>
                    </TableCell>
                  )}
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      </div>
      <SortBar mode="always" by={sort} labels={labels} className="sm:hidden" />
      <MobileList
        label="全部成员"
        items={rows.map((m) => {
          const balance = can('balanceAll') ? balanceOf(m) : null
          return {
            key: m.id,
            title: <span className={m.is_active ? undefined : 'font-normal text-ink2'}>{m.name}</span>,
            value:
              balance === null ? undefined : (
                <span className="inline-flex items-center gap-1.5">
                  {balance < 0 && <Badge tone="bad">已超付</Badge>}
                  <Num value={balance} kind="fen" negative="bad" className={balance === 0 ? 'text-ink3' : undefined} />
                </span>
              ),
            meta: (
              <>
                <StatusTag status={m.is_active ? 'enabled' : 'disabled'} />
                {memberCardMeta(m.payout_cycle_days, can('components') ? sharedOf(m) : null).map((s) => (
                  <span key={s}>{s}</span>
                ))}
              </>
            ),
            to: `/members/${m.id}`,
            aside: manage ? (
              <RowMenu
                label={`「${m.name}」的更多操作`}
                items={[
                  onEdit && { label: '编辑…', onSelect: () => onEdit(m) },
                  onToggle && { label: m.is_active ? '停用…' : '启用…', onSelect: () => onToggle(m), danger: m.is_active },
                  onDelete &&
                    m.can_delete !== undefined && {
                      label: '删除…',
                      onSelect: () => onDelete(m),
                      danger: true,
                      disabled: m.can_delete ? false : memberBlockerLabels(m.delete_blockers ?? []).join('、') || true,
                    },
                ]}
              />
            ) : undefined,
          }
        })}
      />
    </>
  )
}

function MemberList() {
  const can = useAccess()
  const manage = can('manageMembers')
  const members = useMembers()
  const [editing, setEditing] = useState<{ open: boolean; member: Member | null }>({ open: false, member: null })
  const [toggling, setToggling] = useState<Member | null>(null)
  const [deleting, setDeleting] = useState<MemberListItem | null>(null)
  const inactive = members.filter((m) => !m.is_active).length
  const openCreate = () => setEditing({ open: true, member: null })

  return (
    <PageContent>
      {manage && (
        <TopbarActions>
          <Button variant="primary" onClick={openCreate}>
            <Plus aria-hidden />
            新建成员
          </Button>
        </TopbarActions>
      )}
      <Panel>
        <PanelHeader
          title="全部成员"
          description={members.length > 0 ? (inactive > 0 ? `${members.length} 位 · 已停用 ${inactive}` : `${members.length} 位`) : undefined}
        />
        {members.length === 0 ? (
          <StateLine
            action={
              manage && (
                <Button size="sm" variant="primary" onClick={openCreate}>
                  新建成员
                </Button>
              )
            }
          >
            没有成员
          </StateLine>
        ) : (
          <MemberTable
            members={members}
            onEdit={manage ? (member) => setEditing({ open: true, member }) : null}
            onToggle={manage ? setToggling : null}
            onDelete={manage ? setDeleting : null}
          />
        )}
      </Panel>
      {manage && (
        <>
          <MemberDialog
            open={editing.open}
            member={editing.member}
            members={members}
            onOpenChange={(open) => setEditing((e) => ({ ...e, open }))}
          />
          <ToggleMemberDialog member={toggling} onClose={() => setToggling(null)} />
          <DeleteMemberDialog member={deleting} bound={deleting?.accounts?.length ?? null} onClose={() => setDeleting(null)} />
        </>
      )}
    </PageContent>
  )
}

function MembersSkeleton() {
  return (
    <PageContent aria-busy="true">
      <output className="sr-only">正在加载成员</output>
      <div className="rounded-lg border border-line bg-surf">
        <div className="border-b border-line px-4 py-3">
          <Skeleton className="h-5 w-24" />
        </div>
        <div className="flex flex-col gap-3 px-4 py-4">
          {[0, 1, 2, 3, 4].map((i) => (
            <Skeleton key={i} className="h-5" />
          ))}
        </div>
      </div>
    </PageContent>
  )
}

/** 成员：全部成员（含停用的）、新建、改名称和打款周期、停用与启用、删除。 */
export function MembersPage() {
  return (
    <Suspense fallback={<MembersSkeleton />}>
      <MemberList />
    </Suspense>
  )
}
