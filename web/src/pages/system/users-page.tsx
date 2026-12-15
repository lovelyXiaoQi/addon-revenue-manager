import { useQuery, useSuspenseQueries } from '@tanstack/react-query'
import { Plus, XIcon } from 'lucide-react'
import { Suspense, useCallback, useMemo, useState } from 'react'
import { useSearchParams } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import {
  adminRolesQuery,
  adminUsersQuery,
  componentOptionsQuery,
  memberOptionsQuery,
  permissionNodesQuery,
} from '@/api/queries/admin'
import { usePrincipal } from '@/api/queries/auth'
import { useAccess } from '@/app/access'
import { TopbarActions } from '@/app/shell/topbar-slots'
import { StateLine } from '@/components/app/empty-state'
import { PageContent } from '@/components/app/page'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SearchBox } from '@/components/app/search-box'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Skeleton } from '@/components/ui/skeleton'
import { resolveWith } from '@/lib/perm'
import type { AdminUser } from '@/types/admin'

import { UserActionDialog, type ActionTarget } from './users-actions'
import { UserDetailDialog } from './users-detail'
import { UserFormDialog, type FormContext, type FormTarget } from './users-form'
import {
  SHOW_OPTIONS,
  USER_FLAGS,
  filterUsers,
  flagCounts,
  fullAdminIds,
  readUsersView,
  sortUsers,
  userActions,
  writeUsersView,
  type ConfirmAction,
  type UserFlag,
  type UsersShow,
  type UsersView,
} from './users-model'
import { UsersRolesNav } from './users-nav'
import { UsersTable } from './users-table'
import type { ActorInfo } from './roles-model'

function UsersSkeleton() {
  return (
    <PageContent aria-busy="true">
      <output className="sr-only">正在加载平台账号</output>
      <div className="rounded-lg border border-line bg-surf">
        <div className="flex items-center justify-between gap-3 border-b border-line px-4 py-3">
          <Skeleton className="h-5 w-24" />
          <Skeleton className="h-7 w-48" />
        </div>
        <div className="flex flex-col gap-3 px-4 py-4">
          {[0, 1, 2, 3, 4, 5].map((i) => (
            <Skeleton key={i} className="h-8" />
          ))}
        </div>
      </div>
    </PageContent>
  )
}

type DialogState = { kind: 'detail'; id: number } | { kind: 'form'; target: FormTarget } | { kind: 'action'; action: ConfirmAction; id: number }

const ATTENTION: readonly UserFlag[] = ['locked', 'deviceLocked', 'attacked', 'throttled', 'reauthLocked', 'mustChange', 'totpPending', 'inactive']

/** 有账号处在这些状态时出现的筛选按钮（带个数）：点一下只看它们。 */
function AttentionBar({ counts, show, onShow }: { counts: Record<UserFlag, number>; show: UsersShow; onShow: (show: UsersShow) => void }) {
  const flags = ATTENTION.filter((f) => counts[f] > 0)
  if (flags.length === 0) return null
  return (
    <fieldset className="m-0 flex flex-wrap items-center gap-2 border-0 border-b border-line px-(--panel-x) py-2 text-sm">
      <legend className="sr-only">按状态筛选</legend>
      {flags.map((f) => {
        const active = show === f
        return (
          <button
            key={f}
            type="button"
            aria-pressed={active}
            onClick={() => onShow(active ? 'all' : f)}
            className={`inline-flex h-[26px] items-center gap-1.5 rounded-md border px-2.5 text-sm transition-colors duration-(--dur-fast) ${
              active ? 'border-brandhov bg-brand font-medium text-brandink' : 'border-line2 bg-surf text-ink hover:bg-hover'
            }`}
          >
            {USER_FLAGS[f].label}
            <span className="tabular-nums">{counts[f]}</span>
          </button>
        )
      })}
    </fieldset>
  )
}

function UsersContent() {
  const can = useAccess()
  const principal = usePrincipal()
  const [usersQ, rolesQ, nodesQ] = useSuspenseQueries({ queries: [adminUsersQuery(), adminRolesQuery(), permissionNodesQuery()] })
  const users = usersQ.data
  const roles = rolesQ.data
  const registry = nodesQ.data
  const members = useQuery({ ...memberOptionsQuery(), enabled: can('listMembers') })
  const components = useQuery({ ...componentOptionsQuery(), enabled: can('components') })
  const now = liveNowSeconds()

  const keys = useMemo(() => registry.map((n) => n.key), [registry])
  const actor: ActorInfo = useMemo(
    () => ({ id: principal.user.id, memberId: principal.user.member_id, perms: resolveWith(principal.permissions, keys) }),
    [principal, keys],
  )
  const fullAdmins = useMemo(() => fullAdminIds(users, registry), [users, registry])
  const actionsOf = useCallback((u: AdminUser) => userActions(u, { actor, registry, fullAdmins }), [actor, registry, fullAdmins])

  const [params, setParams] = useSearchParams()
  const view = readUsersView(params)
  const update = useCallback(
    (change: Partial<UsersView>) => setParams((prev) => writeUsersView(prev, change), { replace: true, preventScrollReset: true }),
    [setParams],
  )
  const shown = sortUsers(filterUsers(users, view))
  const counts = flagCounts(users)
  const roleFilter = view.role === null ? null : roles.find((r) => r.id === view.role)
  const filtering = view.q.trim() !== '' || view.show !== 'all' || view.role !== null

  const [dialog, setDialog] = useState<DialogState | null>(null)
  const byId = (id: number) => users.find((u) => u.id === id) ?? null
  const close = useCallback(() => setDialog(null), [])

  const ctx: FormContext = {
    users,
    roles,
    registry,
    members: members.data,
    components: components.data,
    actor,
    canGrantComponents: actor.perms.has('income.view.all'),
    canListComponents: can('components'),
  }

  const detailUser = dialog?.kind === 'detail' ? byId(dialog.id) : null
  const actionUser = dialog?.kind === 'action' ? byId(dialog.id) : null
  const actionTarget: ActionTarget | null =
    dialog?.kind === 'action' && actionUser ? { action: dialog.action, user: actionUser, availability: actionsOf(actionUser)[dialog.action] } : null
  const [actionSnapshot, setActionSnapshot] = useState<ActionTarget | null>(null)
  // 对话框打开期间列表会刷新（操作成功后），对象换了会让对话框重新开始；打开时的样子固定下来
  if (actionTarget && (actionSnapshot === null || actionSnapshot.user.id !== actionTarget.user.id || actionSnapshot.action !== actionTarget.action)) {
    setActionSnapshot(actionTarget)
  }

  const openAction = (action: ConfirmAction, user: AdminUser) => setDialog({ kind: 'action', action, id: user.id })
  const openEdit = (user: AdminUser) => setDialog({ kind: 'form', target: { mode: 'edit', user } })
  const create = () => setDialog({ kind: 'form', target: { mode: 'create' } })

  return (
    <PageContent>
      <TopbarActions>
        <Button variant="primary" onClick={create}>
          <Plus aria-hidden />
          新建账号
        </Button>
      </TopbarActions>

      <Panel>
        <PanelHeader
          title="平台账号"
          description={`${users.length} 个 · 启用 ${users.filter((u) => u.is_active).length} 个`}
          actions={
            <div className="flex flex-wrap items-center gap-2">
              <SearchBox value={view.q} onChange={(q) => update({ q })} label="搜索账号" placeholder="用户名、显示名、成员" />
              <Select<UsersShow> value={view.show} onValueChange={(show) => show !== null && update({ show })}>
                <SelectTrigger aria-label="按状态筛选" className="h-7 w-36 text-sm">
                  <SelectValue>{(value: UsersShow) => SHOW_OPTIONS.find((o) => o.value === value)?.label}</SelectValue>
                </SelectTrigger>
                <SelectContent>
                  {SHOW_OPTIONS.map((o) => (
                    <SelectItem key={o.value} value={o.value}>
                      {o.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          }
        />
        <AttentionBar counts={counts} show={view.show} onShow={(show) => update({ show })} />
        {view.role !== null && (
          <div className="flex flex-wrap items-center gap-2 border-b border-line px-(--panel-x) py-1.5 text-sm">
            <span className="text-ink3">角色</span>
            <Badge>{roleFilter?.display_name ?? `#${view.role}`}</Badge>
            <Button size="xs" variant="ghost" aria-label="不限角色" onClick={() => update({ role: null })}>
              <XIcon aria-hidden className="size-3.5" />
            </Button>
          </div>
        )}
        {shown.length === 0 ? (
          <StateLine
            action={
              filtering && (
                <Button size="sm" onClick={() => update({ q: '', show: 'all', role: null })}>
                  清除筛选
                </Button>
              )
            }
          >
            无匹配账号
          </StateLine>
        ) : (
          <UsersTable
            users={shown}
            meId={actor.id}
            now={now}
            actionsOf={actionsOf}
            onOpen={(u) => setDialog({ kind: 'detail', id: u.id })}
            onEdit={openEdit}
            onAction={openAction}
          />
        )}
      </Panel>

      <UserDetailDialog
        user={detailUser}
        meId={actor.id}
        roles={roles}
        registry={registry}
        components={components.data}
        actionsOf={actionsOf}
        now={now}
        onClose={close}
        onEdit={() => detailUser && openEdit(detailUser)}
        onAction={(action) => detailUser && openAction(action, detailUser)}
      />
      <UserFormDialog target={dialog?.kind === 'form' ? dialog.target : null} ctx={ctx} onClose={close} />
      <UserActionDialog target={actionTarget ? actionSnapshot : null} onClose={close} />
    </PageContent>
  )
}

/**
 * 平台账号：能登录本平台的全部账号（角色、绑定的成员、单独写法、授权组件、状态、双因素身份认证、上次登录），
 * 新建（临时密码只显示一次）、编辑、重置密码、重置双因素身份认证、解锁、全部退出登录、停用与启用、删除。需要 admin.users。
 */
export function UsersPage() {
  return (
    <>
      <UsersRolesNav />
      <Suspense fallback={<UsersSkeleton />}>
        <UsersContent />
      </Suspense>
    </>
  )
}
