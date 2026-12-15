import { useQuery, useSuspenseQueries } from '@tanstack/react-query'
import { Plus } from 'lucide-react'
import { Fragment, Suspense, useCallback, useMemo, useState } from 'react'
import { Link } from 'react-router'

import { adminRolesQuery, adminUsersQuery, permissionNodesQuery } from '@/api/queries/admin'
import { usePrincipal } from '@/api/queries/auth'
import { useAccess } from '@/app/access'
import { TopbarActions } from '@/app/shell/topbar-slots'
import { StateLine } from '@/components/app/empty-state'
import { MobileList } from '@/components/app/mobile-list'
import { PageContent } from '@/components/app/page'
import { Panel, PanelHeader } from '@/components/app/panel'
import { RowMenu } from '@/components/app/row-menu'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { useTableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableHead,
  TableHeader,
  TableRow,
  TableRowHeader,
} from '@/components/ui/table'
import { resolveWith } from '@/lib/perm'
import type { AdminRole, PermissionNodeInfo } from '@/types/admin'

import { DeleteRoleDialog } from './roles-delete'
import { RoleEditorDialog, type RoleContext, type RoleTarget } from './roles-editor'
import {
  ROLE_COLUMNS,
  advancedPatterns,
  describePattern,
  explainNodes,
  groupNodes,
  roleEditability,
  roleSortValue,
  roleSummary,
  type ActorInfo,
  type NodeExplain,
} from './roles-model'
import { PatternCode, PrivilegedBadge } from './roles-perm-view'
import { UsersRolesNav } from './users-nav'

function RolesSkeleton() {
  return (
    <PageContent aria-busy="true">
      <output className="sr-only">正在加载角色</output>
      {[0, 1].map((p) => (
        <div key={p} className="rounded-lg border border-line bg-surf">
          <div className="border-b border-line px-4 py-3">
            <Skeleton className="h-5 w-24" />
          </div>
          <div className="flex flex-col gap-3 px-4 py-4">
            {[0, 1, 2, 3, 4].map((i) => (
              <Skeleton key={i} className="h-7" />
            ))}
          </div>
        </div>
      ))}
    </PageContent>
  )
}

type RolesTableProps = {
  roles: readonly AdminRole[]
  registry: readonly PermissionNodeInfo[]
  ctx: RoleContext
  onOpen: (role: AdminRole) => void
  onDelete: (role: AdminRole) => void
}

function RolesTable({ roles: list, registry, ctx, onOpen, onDelete }: RolesTableProps) {
  const can = useAccess()
  const keys = registry.map((n) => n.key)
  // 默认照接口的先后（系统角色在前）；点表头按那一列（地址栏 sort）
  const sort = useTableSort('sort', ROLE_COLUMNS)
  const roles = sort.apply(list, roleSortValue, (r) => r.id)
  const labels = { name: '角色', key: '标识', description: '说明', permissions: '权限', holders: '持有人数' }
  return (
    <>
      <div className="max-sm:hidden">
        <SortBar by={sort} labels={labels} />
        <Table density="compact">
          <TableCaption>全部角色</TableCaption>
          <TableHeader>
            <TableRow>
              <SortHead by={sort} col="name">
                角色
              </SortHead>
              <SortHead by={sort} col="key" className="hidden sm:table-cell">
                标识
              </SortHead>
              <SortHead by={sort} col="description" className="hidden md:table-cell">
                说明
              </SortHead>
              <SortHead by={sort} col="permissions">
                权限
              </SortHead>
              <SortHead by={sort} col="holders" numeric>
                持有人数
              </SortHead>
              <TableHead className="text-right">
                <span className="sr-only">操作</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {roles.map((role) => {
              const holders = ctx.users ? ctx.users.filter((u) => u.roles.some((r) => r.id === role.id)) : null
              const e = roleEditability(role, ctx.actor, ctx.canManage, holders, registry)
              const advanced = advancedPatterns(role.nodes, keys)
              return (
                <TableRow key={role.id}>
                  <TableRowHeader className="font-normal">
                    <button type="button" onClick={() => onOpen(role)} className="inline-flex items-center gap-1.5 rounded-sm text-left font-medium text-ink hover:underline">
                      {role.display_name}
                      {role.is_system && <Badge>系统角色</Badge>}
                      {!role.is_system && !e.meta && <Badge>只读</Badge>}
                    </button>
                  </TableRowHeader>
                  <TableCell className="hidden font-mono text-xs text-ink2 sm:table-cell">{role.name}</TableCell>
                  <TableCell className="hidden max-w-64 truncate text-ink2 md:table-cell" title={role.description || undefined}>
                    {role.description || <span className="text-ink3">—</span>}
                  </TableCell>
                  <TableCell>
                    <span className="inline-flex items-center gap-1.5 tabular-nums">
                      {roleSummary(role, registry)}
                      {advanced.map((p) => (
                        <span key={p} title={describePattern(p, registry).text}>
                          <PatternCode pattern={p} />
                        </span>
                      ))}
                    </span>
                  </TableCell>
                  <TableCell numeric>
                    {role.user_count === 0 ? (
                      <span className="text-ink3">0</span>
                    ) : can('users') ? (
                      <Link to={`/system/users?role=${role.id}`} className="text-link" aria-label={`持有「${role.display_name}」的 ${role.user_count} 个账号`}>
                        {role.user_count}
                      </Link>
                    ) : (
                      role.user_count
                    )}
                  </TableCell>
                  <TableCell className="text-right">
                    <span className="inline-flex items-center gap-0.5">
                      <Button size="xs" variant="ghost" onClick={() => onOpen(role)} title={e.reasons[0]}>
                        {e.meta ? '编辑' : '查看'}
                      </Button>
                      {ctx.canManage && !role.is_system && (
                        <Button
                          size="xs"
                          variant="ghost"
                          className="hover:bg-badbg hover:text-bad"
                          disabled={!e.remove}
                          title={e.remove ? undefined : e.reasons[0]}
                          aria-label={`删除角色「${role.display_name}」`}
                          onClick={() => onDelete(role)}
                        >
                          删除
                        </Button>
                      )}
                    </span>
                  </TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      </div>
      <SortBar mode="always" by={sort} labels={labels} className="sm:hidden" />
      <MobileList
        label="全部角色"
        items={roles.map((role) => {
          const holders = ctx.users ? ctx.users.filter((u) => u.roles.some((r) => r.id === role.id)) : null
          const e = roleEditability(role, ctx.actor, ctx.canManage, holders, registry)
          return {
            key: role.id,
            title: (
              <span className="inline-flex items-center gap-1.5">
                {role.display_name}
                {role.is_system && <Badge>系统角色</Badge>}
                {!role.is_system && !e.meta && <Badge>只读</Badge>}
              </span>
            ),
            value: <span className={role.user_count === 0 ? 'text-ink3' : undefined}>{`${role.user_count} 人`}</span>,
            meta: (
              <>
                <span className="font-mono">{role.name}</span>
                <span className="tabular-nums">{roleSummary(role, registry)}</span>
              </>
            ),
            onOpen: () => onOpen(role),
            aside:
              ctx.canManage && !role.is_system ? (
                <RowMenu
                  label={`角色「${role.display_name}」的更多操作`}
                  items={[
                    { label: e.meta ? '编辑…' : '查看', onSelect: () => onOpen(role) },
                    { label: '删除…', onSelect: () => onDelete(role), danger: true, disabled: e.remove ? false : (e.reasons[0] ?? true) },
                  ]}
                />
              ) : undefined,
          }
        })}
      />
    </>
  )
}

/** 一格：直接（写法放行）、继承（由同一类的 .all 带出）、否定，没有时是淡色「—」。悬停看是哪条写法。 */
function MatrixCell({ node }: { node: NodeExplain | undefined }) {
  if (!node || node.state === 'none') return <span className="text-ink3">—</span>
  if (node.state === 'denied') {
    return (
      <span className="text-xs font-medium text-bad" title={node.deniedBy.map((p) => p.pattern).join('、')}>
        否定
      </span>
    )
  }
  if (node.state === 'derived') {
    return (
      <span className="text-xs text-ink2" title={node.derivedFrom ?? undefined}>
        继承
      </span>
    )
  }
  return (
    <span className="text-xs font-medium text-ok" title={node.grantedBy.map((p) => p.pattern).join('、')}>
      直接
    </span>
  )
}

/** 权限对照：每个权限节点在各个角色里有没有（有、由 .all 带出、被否定），一眼比较角色之间的差别。 */
function PermissionMatrix({ roles, registry }: { roles: readonly AdminRole[]; registry: readonly PermissionNodeInfo[] }) {
  const keys = registry.map((n) => n.key)
  const columns = roles.map((role) => ({
    role,
    nodes: new Map(explainNodes(role.nodes.map((pattern) => ({ pattern, source: { kind: 'role', id: role.id, name: role.display_name } as const })), keys).map((n) => [n.key, n])),
  }))
  return (
    <Table density="compact" stickyHeader stickyFirst>
      <TableCaption>权限对照：行是权限节点，列是角色</TableCaption>
      <TableHeader>
        <TableRow>
          <TableHead className="min-w-36 sm:min-w-56">权限节点</TableHead>
          {columns.map(({ role }) => (
            <TableHead key={role.id} className="text-center">
              {role.display_name}
            </TableHead>
          ))}
        </TableRow>
      </TableHeader>
      <TableBody>
        {groupNodes(registry).map((group) => (
          <Fragment key={group.name}>
            <TableRow className="hover:bg-transparent">
              <TableCell colSpan={columns.length + 1} className="bg-bg text-xs font-medium text-ink3">
                <span className="sticky left-(--panel-x)">{group.name}</span>
              </TableCell>
            </TableRow>
            {group.nodes.map((info) => (
              <TableRow key={info.key}>
                <TableRowHeader className="font-normal max-sm:max-w-40 max-sm:whitespace-normal">
                  <span className="flex flex-col items-start gap-0.5 sm:flex-row sm:items-center sm:gap-2">
                    <span className="text-ink">{info.label}</span>
                    <code className="font-mono text-xs break-all text-ink3">{info.key}</code>
                    {info.privileged && <PrivilegedBadge />}
                  </span>
                </TableRowHeader>
                {columns.map(({ role, nodes }) => (
                  <TableCell key={role.id} className="text-center">
                    <MatrixCell node={nodes.get(info.key)} />
                  </TableCell>
                ))}
              </TableRow>
            ))}
          </Fragment>
        ))}
      </TableBody>
    </Table>
  )
}

function RolesContent() {
  const can = useAccess()
  const principal = usePrincipal()
  const [rolesQ, nodesQ] = useSuspenseQueries({ queries: [adminRolesQuery(), permissionNodesQuery()] })
  const roles = rolesQ.data
  const registry = nodesQ.data
  // 看得到账号列表（admin.users）才知道每个角色是谁在用、改了影响谁
  const users = useQuery({ ...adminUsersQuery(), enabled: can('users') })
  const keys = useMemo(() => registry.map((n) => n.key), [registry])
  const actor: ActorInfo = useMemo(
    () => ({ id: principal.user.id, memberId: principal.user.member_id, perms: resolveWith(principal.permissions, keys) }),
    [principal, keys],
  )
  const canManage = can('manageRoles')
  const ctx: RoleContext = { roles, registry, users: users.data ?? null, actor, canManage }

  const [editing, setEditing] = useState<RoleTarget | null>(null)
  const [deleting, setDeleting] = useState<AdminRole | null>(null)
  const closeEditor = useCallback(() => setEditing(null), [])

  return (
    <PageContent>
      {canManage && (
        <TopbarActions>
          <Button variant="primary" onClick={() => setEditing({ mode: 'create' })}>
            <Plus aria-hidden />
            新建角色
          </Button>
        </TopbarActions>
      )}
      <Panel>
        <PanelHeader title="角色" description={`${roles.length} 个`} />
        {roles.length === 0 ? (
          <StateLine>没有角色</StateLine>
        ) : (
          <RolesTable
            roles={roles}
            registry={registry}
            ctx={ctx}
            onOpen={(role) => setEditing({ mode: 'edit', role })}
            onDelete={setDeleting}
          />
        )}
      </Panel>

      <Panel>
        <PanelHeader title="权限对照" description={`${registry.length} 个节点 · ${roles.length} 个角色`} />
        <PermissionMatrix roles={roles} registry={registry} />
      </Panel>

      <RoleEditorDialog target={editing} ctx={ctx} onClose={closeEditor} />
      <DeleteRoleDialog role={deleting} ctx={ctx} onClose={() => setDeleting(null)} />
    </PageContent>
  )
}

/** 角色与权限：全部角色和各自的权限（含权限对照），新建、修改、删除自定义角色。查看要 admin.roles 或 admin.users，改要 admin.roles。 */
export function RolesPage() {
  return (
    <>
      <UsersRolesNav />
      <Suspense fallback={<RolesSkeleton />}>
        <RolesContent />
      </Suspense>
    </>
  )
}
