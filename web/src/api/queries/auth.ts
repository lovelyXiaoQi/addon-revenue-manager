import { queryOptions, useMutation, useQuery, useQueryClient, useSuspenseQuery } from '@tanstack/react-query'
import { useCallback } from 'react'

import {
  changePassword,
  createQqBindCode,
  createToken,
  deleteQqBinding,
  disableTotp,
  enableTotp,
  fetchMe,
  fetchQqBindings,
  fetchSessions,
  fetchTokens,
  logout,
  regenerateRecoveryCodes,
  revokeOtherSessions,
  revokeSession,
  revokeToken,
  startTotpSetup,
} from '@/api/endpoints/auth'
import { skipReauthCancelled } from '@/api/http'
import type { ChangePasswordInput, Principal, SecondFactorInput, SessionView, TokenCreateInput, TotpSetupInput } from '@/types/auth'

export const authKeys = {
  all: ['auth'] as const,
  me: () => [...authKeys.all, 'me'] as const,
  sessions: () => [...authKeys.all, 'sessions'] as const,
  qqBindings: () => [...authKeys.all, 'qq-bindings'] as const,
  tokens: () => [...authKeys.all, 'tokens'] as const,
}

export const tokensQuery = () => queryOptions({ queryKey: authKeys.tokens(), queryFn: ({ signal }) => fetchTokens({ signal }), staleTime: 0 })

/** 我的访问令牌：不挂起，面板自己显示加载和出错。 */
export function useTokens() {
  return useQuery(tokensQuery())
}

/**
 * 当前账号。外壳一加载就取，之后不会因为过期而重取；但每次切回这个标签页都会再问一次服务端：
 * 在别处退出了、被吊销了，切回来就会回到登录页，而不是继续显示数据（401 的处理见 api/http.ts）。
 */
export const meQuery = () =>
  queryOptions({
    queryKey: authKeys.me(),
    queryFn: ({ signal }) => fetchMe({ signal }),
    staleTime: Number.POSITIVE_INFINITY,
    refetchOnWindowFocus: 'always',
  })

export function usePrincipal(): Principal {
  return useSuspenseQuery(meQuery()).data
}

/** 重新读一次当前账号（改了双因素身份认证之后），返回新的值。 */
export function useRefreshPrincipal(): () => Promise<Principal> {
  const client = useQueryClient()
  return useCallback(() => client.fetchQuery({ ...meQuery(), staleTime: 0 }), [client])
}

export const sessionsQuery = () =>
  queryOptions({
    queryKey: authKeys.sessions(),
    queryFn: ({ signal }) => fetchSessions({ signal }),
    staleTime: 0,
  })

/** 我的登录：不挂起，面板自己显示加载和出错。 */
export function useSessions() {
  return useQuery(sessionsQuery())
}

/** 生成了绑定码、等人在群里发的时候，多久再取一次绑定列表（切回这个标签页时也马上取一次）。 */
export const QQ_BINDINGS_POLL_MS = 3_000

export const qqBindingsQuery = () =>
  queryOptions({
    queryKey: authKeys.qqBindings(),
    queryFn: ({ signal }) => fetchQqBindings({ signal }),
    staleTime: 0,
  })

/** 我的 QQ 绑定：不挂起，面板自己显示加载和出错。watching：有码在等人用，轮询，切回标签页时也取。 */
export function useQqBindings(watching: boolean) {
  return useQuery({
    ...qqBindingsQuery(),
    refetchInterval: watching ? QQ_BINDINGS_POLL_MS : false,
    refetchOnWindowFocus: watching ? 'always' : true,
  })
}

/*
 * 写操作。请求体里有密码、动态验证码，返回值里有双因素身份认证密钥、恢复码：gcTime 设为 0，
 * 组件一卸载（离开页面、关掉表单）这些就从缓存里删掉，不会在内存里多留五分钟。
 *
 * 失败时默认由全局弹出服务端的说明（app/query-client.ts）；这里的表单都要把错误写在出错的框旁边，
 * 所以都会传 onError 进来，全局就不再重复弹。
 */

type MutationOptions = { onError?: (error: unknown) => void }

/** 改密码：换上新的当前用户（含新的 CSRF 令牌）；别处的会话都失效了，会话列表要刷新。 */
export function useChangePassword(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: ChangePasswordInput) => changePassword(input),
    gcTime: 0,
    // 改密码一并吊销本人全部的访问令牌
    onSuccess: (me) => {
      client.setQueryData(authKeys.me(), me)
      return Promise.all([client.invalidateQueries({ queryKey: authKeys.sessions() }), client.invalidateQueries({ queryKey: authKeys.tokens() })])
    },
    onError: options.onError,
  })
}

export function useStartTotpSetup(options: MutationOptions = {}) {
  return useMutation({ mutationFn: (input: TotpSetupInput) => startTotpSetup(input), gcTime: 0, onError: options.onError })
}

/**
 * 确认设置。服务端换发了会话：新的 CSRF 令牌在 enableTotp 里已经换上，这里把返回的当前用户放进缓存
 * （设置页、设置 · 工具在打开时就记下了是启用还是更换身份验证器，「已启用」不会让它们以为事情办完了、跳过保存恢复码）。
 * 其他地方的登录都被退出了，会话列表重新取。
 */
export function useEnableTotp(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (code: string) => enableTotp(code),
    gcTime: 0,
    onSuccess: (result) => {
      client.setQueryData(authKeys.me(), result.me)
      return client.invalidateQueries({ queryKey: authKeys.sessions() })
    },
    onError: options.onError,
  })
}

export function useDisableTotp(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: SecondFactorInput) => disableTotp(input),
    gcTime: 0,
    // 停用一并吊销本人全部的访问令牌
    onSuccess: () => Promise.all([client.invalidateQueries({ queryKey: authKeys.me() }), client.invalidateQueries({ queryKey: authKeys.tokens() })]),
    onError: options.onError,
  })
}

export function useRegenerateRecoveryCodes(options: MutationOptions = {}) {
  return useMutation({
    mutationFn: (input: SecondFactorInput) => regenerateRecoveryCodes(input),
    gcTime: 0,
    onError: options.onError,
  })
}

export function useRevokeOtherSessions(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: () => revokeOtherSessions(),
    onSuccess: () => client.invalidateQueries({ queryKey: authKeys.sessions() }),
    onError: options.onError,
  })
}

/** 退出某一个会话。退出的是当前这个时，调用方接着去登录页（会话列表不用再刷新）。 */
export function useRevokeSession(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (session: Pick<SessionView, 'id' | 'current'>) => revokeSession(session.id),
    onSuccess: (_result, session) => (session.current ? undefined : client.invalidateQueries({ queryKey: authKeys.sessions() })),
    onError: options.onError,
  })
}

/** 生成 QQ 绑定码：返回值里有码的明文，gcTime 为 0，调用方拿到就 reset()，码只留在组件状态里。 */
export function useCreateQqBindCode(options: MutationOptions = {}) {
  return useMutation({ mutationFn: () => createQqBindCode(), gcTime: 0, onError: options.onError })
}

export function useDeleteQqBinding(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => deleteQqBinding(id),
    onSuccess: () => client.invalidateQueries({ queryKey: authKeys.qqBindings() }),
    onError: options.onError,
  })
}

/**
 * 新建访问令牌：回复里有明文，gcTime 为 0，调用方拿到就 reset()，明文只留在对话框自己的状态里（不进查询缓存）。
 * 身份确认由请求层弹出；取消身份确认不算出错。
 */
export function useCreateToken(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: TokenCreateInput) => createToken(input),
    gcTime: 0,
    onSuccess: () => client.invalidateQueries({ queryKey: authKeys.tokens() }),
    ...skipReauthCancelled(options.onError),
  })
}

export function useRevokeToken(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => revokeToken(id),
    onSuccess: () => client.invalidateQueries({ queryKey: authKeys.tokens() }),
    onError: options.onError,
  })
}

export function useLogout(options: MutationOptions = {}) {
  return useMutation({ mutationFn: () => logout(), onError: options.onError })
}
