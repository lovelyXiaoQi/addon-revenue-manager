import {
  infiniteQueryOptions,
  keepPreviousData,
  queryOptions,
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
  useSuspenseQuery,
  type QueryClient,
} from '@tanstack/react-query'

import {
  createAdminRole,
  createAdminUser,
  deleteAdminRole,
  deleteAdminUser,
  fetchAdminRoles,
  fetchAdminUserTokens,
  fetchAdminUsers,
  fetchAuditPage,
  fetchPermissionNodes,
  resetAdminUserPassword,
  resetAdminUserTotp,
  revokeAdminUserSessions,
  revokeAdminUserToken,
  unlockAdminUser,
  updateAdminRole,
  updateAdminUser,
} from '@/api/endpoints/admin'
import { skipReauthCancelled } from '@/api/http'
import { authKeys } from '@/api/queries/auth'
import { componentsQuery } from '@/api/queries/components'
import { membersQuery } from '@/api/queries/members'
import type {
  AdminRole,
  AdminUser,
  AuditItem,
  AuditQuery,
  ComponentOption,
  CreateRoleInput,
  CreateUserInput,
  MemberOption,
  PermissionNodeInfo,
  RolePatch,
  UserPatch,
} from '@/types/admin'
import type { Component } from '@/types/components'
import type { Member } from '@/types/members'

export const adminKeys = {
  all: ['admin'] as const,
  nodes: () => [...adminKeys.all, 'permission-nodes'] as const,
  users: () => [...adminKeys.all, 'users'] as const,
  /** 挂在 users 下面：账号变了（强制退出、重置、停用会连带吊销）时一并刷新。 */
  userTokens: (id: number) => [...adminKeys.users(), id, 'tokens'] as const,
  roles: () => [...adminKeys.all, 'roles'] as const,
  auditAll: () => [...adminKeys.all, 'audit'] as const,
  audit: (filter: AuditFilterKey) => [...adminKeys.auditAll(), filter] as const,
}

/** 权限节点登记表：随服务端的版本固定，取一次就够了。 */
export const permissionNodesQuery = () =>
  queryOptions({
    queryKey: adminKeys.nodes(),
    queryFn: ({ signal }) => fetchPermissionNodes({ signal }),
    staleTime: Number.POSITIVE_INFINITY,
  })

export function usePermissionNodes(): PermissionNodeInfo[] {
  return useSuspenseQuery(permissionNodesQuery()).data
}

export const adminUsersQuery = () => queryOptions({ queryKey: adminKeys.users(), queryFn: ({ signal }) => fetchAdminUsers({ signal }) })

export function useAdminUsers(): AdminUser[] {
  return useSuspenseQuery(adminUsersQuery()).data
}

export const adminRolesQuery = () => queryOptions({ queryKey: adminKeys.roles(), queryFn: ({ signal }) => fetchAdminRoles({ signal }) })

export function useAdminRoles(): AdminRole[] {
  return useSuspenseQuery(adminRolesQuery()).data
}

/*
 * 选成员、选组件用的名单：就是成员、组件两组的列表（GET /api/members、GET /api/components），与组件页、命令面板
 * 共用同一份缓存，这里只挑出名单要的几个字段。读权限同那两个接口（成员：members.view、payments.manage、items.manage、
 * admin.users 任一；组件：items.view）。
 */

// 写在模块顶层：select 是同一个函数时，数据没变就不重算，拿到的名单也是同一个数组。
const selectMemberOptions = (list: Member[]): MemberOption[] =>
  list.map((m) => ({ id: m.id, name: m.name, is_active: m.is_active }))
const selectComponentOptions = (list: Component[]): ComponentOption[] =>
  list.map((c) => ({ id: c.id, name: c.name, item_id: c.item_id, account_label: c.account_label, unlisted: c.never_listed }))

/** 选成员用的名单（绑定成员、审计详情里把成员 id 说成名字）。 */
export const memberOptionsQuery = () => queryOptions({ ...membersQuery(), select: selectMemberOptions })

/** 选组件用的名单（授权组件、审计详情里把组件 id 说成名字）。 */
export const componentOptionsQuery = () => queryOptions({ ...componentsQuery(), select: selectComponentOptions })

// ───────────────────────── 审计 ─────────────────────────

/** 审计的筛选条件（不含翻页游标和每页条数）。空的不筛。 */
export type AuditFilterKey = Required<Pick<AuditQuery, 'action' | 'exact_action' | 'username' | 'target'>> & Pick<AuditQuery, 'from' | 'to'>

/** 一页多少条。 */
export const AUDIT_PAGE_SIZE = 50

export const auditQuery = (filter: AuditFilterKey) =>
  infiniteQueryOptions({
    queryKey: adminKeys.audit(filter),
    queryFn: ({ pageParam, signal }) => {
      const query: AuditQuery = { ...filter, limit: AUDIT_PAGE_SIZE }
      if (pageParam !== null) query.before_id = pageParam
      return fetchAuditPage(query, { signal })
    },
    initialPageParam: null as number | null,
    getNextPageParam: (last) => last.next_before_id,
    // 审计只增不改：看过的那几页不必反复重取，但换了筛选条件、回到页面时要看到最新的
    staleTime: 15_000,
  })

/**
 * 审计日志，按页往下加载（「加载更早的记录」）。不挂起：换筛选条件时先留着上一份列表（淡一点），新的到了再换。
 */
export function useAuditLog(filter: AuditFilterKey, enabled = true) {
  return useInfiniteQuery({ ...auditQuery(filter), placeholderData: keepPreviousData, enabled })
}

/** 按别的先后排时，符合条件的超过这么多条就不取（要先缩小时间段或加条件）。 */
export const AUDIT_SORT_MAX = 2000

/** 取回全部时一次要多少条（audit.MaxLimit）。 */
const AUDIT_CHUNK = 200

/**
 * 符合条件的全部审计记录（按时间倒序以外的先后看时用）。一次要 200 条，翻到底为止；超过 AUDIT_SORT_MAX 条时只取第一次，
 * complete 为假（页面不排，提示缩小条件）。
 */
export function useAuditEverything(filter: AuditFilterKey, enabled: boolean) {
  return useQuery({
    queryKey: [...adminKeys.audit(filter), 'everything'] as const,
    queryFn: async ({ signal }): Promise<{ items: AuditItem[]; total: number; complete: boolean }> => {
      const items: AuditItem[] = []
      let before: number | null = null
      for (;;) {
        const query: AuditQuery = { ...filter, limit: AUDIT_CHUNK }
        if (before !== null) query.before_id = before
        const page = await fetchAuditPage(query, { signal })
        if (page.total > AUDIT_SORT_MAX) return { items: [], total: page.total, complete: false }
        items.push(...page.items)
        before = page.next_before_id
        if (before === null) return { items, total: page.total, complete: true }
      }
    },
    placeholderData: keepPreviousData,
    staleTime: 15_000,
    enabled,
  })
}

// ───────────────────────── 写操作 ─────────────────────────
/*
 * 失败时默认由全局弹出服务端的说明（app/query-client.ts）；这里的对话框都要把错误写在里面（并说明是哪条规则），
 * 会传 onError 进来，全局就不再重复弹。
 *
 * 新建账号、重置密码的返回值里有临时密码：gcTime 设为 0，调用方拿到后立即把它放进自己的状态并 reset()，
 * 不在查询缓存里多留。
 *
 * 高危操作撞上 reauth_required 时，请求层弹出身份确认、确认后自动重发，变更一直是「进行中」；取消时变更以
 * isReauthCancelled 的错误结束：不交给页面的 onError（不写错误、不弹提示），mutate 时给的 onError / onSettled 照常收到，
 * 对话框退出「忙」，填的内容都在。
 */

type MutationOptions = { onError?: (error: unknown) => void }

/** 页面的 onError 不收「取消了身份确认」。 */
const skipCancelled = (options: MutationOptions): MutationOptions => skipReauthCancelled(options.onError)

/** 账号变了：账号列表、角色的在用人数、审计都要重新取；改的可能是自己（显示名），当前账号也重读一次。 */
function usersChanged(client: QueryClient): Promise<unknown> {
  return Promise.all([
    client.invalidateQueries({ queryKey: adminKeys.users() }),
    client.invalidateQueries({ queryKey: adminKeys.roles() }),
    client.invalidateQueries({ queryKey: adminKeys.auditAll() }),
  ])
}

/** 角色变了：持有它的账号的生效权限跟着变（可能包括自己），一并重读。 */
function rolesChanged(client: QueryClient): Promise<unknown> {
  return Promise.all([
    client.invalidateQueries({ queryKey: adminKeys.roles() }),
    client.invalidateQueries({ queryKey: adminKeys.users() }),
    client.invalidateQueries({ queryKey: adminKeys.auditAll() }),
    client.invalidateQueries({ queryKey: authKeys.me() }),
  ])
}

export function useCreateAdminUser(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: CreateUserInput) => createAdminUser(input),
    gcTime: 0,
    onSuccess: () => usersChanged(client),
    ...skipCancelled(options),
  })
}

export function useUpdateAdminUser(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, patch }: { id: number; patch: UserPatch }) => updateAdminUser(id, patch),
    onSuccess: (user, { patch }) => {
      client.setQueryData<AdminUser[]>(adminKeys.users(), (list) => list?.map((u) => (u.id === user.id ? user : u)))
      // 改了自己绑定的成员（self_member 只在自己那一行有）：「本人」的数据全换了，全部重读
      if ('member_id' in patch && user.self_member != null) return client.invalidateQueries()
      return Promise.all([usersChanged(client), client.invalidateQueries({ queryKey: authKeys.me() })])
    },
    ...skipCancelled(options),
  })
}

export function useResetAdminUserPassword(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => resetAdminUserPassword(id),
    gcTime: 0,
    onSuccess: () => usersChanged(client),
    ...skipCancelled(options),
  })
}

export function useResetAdminUserTotp(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({ mutationFn: (id: number) => resetAdminUserTotp(id), onSuccess: () => usersChanged(client), ...skipCancelled(options) })
}

export function useUnlockAdminUser(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({ mutationFn: (id: number) => unlockAdminUser(id), onSuccess: () => usersChanged(client), ...skipCancelled(options) })
}

/** 某个账号的访问令牌：不挂起，账号详情里自己显示加载和出错。enabled 为假时不取（对话框没打开）。 */
export function useAdminUserTokens(id: number | null) {
  return useQuery({
    queryKey: adminKeys.userTokens(id ?? 0),
    queryFn: ({ signal }) => fetchAdminUserTokens(id ?? 0, { signal }),
    enabled: id !== null,
    staleTime: 0,
  })
}

/** 吊销某个账号的一个访问令牌（身份确认由请求层弹出）。 */
export function useRevokeAdminUserToken(userId: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (tokenId: number) => revokeAdminUserToken(userId, tokenId),
    onSuccess: () =>
      Promise.all([client.invalidateQueries({ queryKey: adminKeys.userTokens(userId) }), client.invalidateQueries({ queryKey: adminKeys.auditAll() })]),
    ...skipCancelled(options),
  })
}

/**
 * 删除账号（身份确认由请求层弹出）。连带变的很多（绑定的成员名下的账号、提交的提交人、审计），全部重新取；删掉的那个账号的
 * 令牌列表除外（再取就是 404）。
 */
export function useDeleteAdminUser(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => deleteAdminUser(id),
    onSuccess: (_, id) => {
      const tokens = JSON.stringify(adminKeys.userTokens(id))
      return client.invalidateQueries({ predicate: (q) => JSON.stringify(q.queryKey) !== tokens })
    },
    ...skipCancelled(options),
  })
}

export function useRevokeAdminUserSessions(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => revokeAdminUserSessions(id),
    onSuccess: () => usersChanged(client),
    ...skipCancelled(options),
  })
}

export function useCreateAdminRole(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({ mutationFn: (input: CreateRoleInput) => createAdminRole(input), onSuccess: () => rolesChanged(client), ...skipCancelled(options) })
}

export function useUpdateAdminRole(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, patch }: { id: number; patch: RolePatch }) => updateAdminRole(id, patch),
    onSuccess: () => rolesChanged(client),
    ...skipCancelled(options),
  })
}

export function useDeleteAdminRole(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({ mutationFn: (id: number) => deleteAdminRole(id), onSuccess: () => rolesChanged(client), ...skipCancelled(options) })
}
