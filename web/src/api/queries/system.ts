import { queryOptions, useMutation, useQueryClient, useSuspenseQuery, type QueryClient } from '@tanstack/react-query'

import {
  answerNeteaseChallenge,
  checkNeteaseAccount,
  clearNeteaseCredentials,
  createNeteaseAccount,
  fetchNeteaseAccounts,
  importNeteaseCookie,
  loginNeteaseAccount,
  reloginNeteaseAccount,
  updateNeteaseAccount,
} from '@/api/endpoints/system'
import { skipReauthCancelled } from '@/api/http'
import { overviewKeys } from '@/api/queries/overview'
import type {
  NeteaseAccount,
  NeteaseAccountInput,
  NeteaseAccountPatch,
  NeteaseLoginInput,
  NeteaseLoginResult,
} from '@/types/system'

export { challengeFrameSource } from '@/api/endpoints/system'

export const systemKeys = {
  all: ['system'] as const,
  accounts: () => [...systemKeys.all, 'netease-accounts'] as const,
}

/** 网易账号列表（侧栏的提示、命令面板、组件详情也用它，只在有 settings.netease 时取）。 */
export const neteaseAccountsQuery = () =>
  queryOptions({ queryKey: systemKeys.accounts(), queryFn: ({ signal }) => fetchNeteaseAccounts({ signal }) })

export function useNeteaseAccounts(): NeteaseAccount[] {
  return useSuspenseQuery(neteaseAccountsQuery()).data
}

/** 换上一个账号的最新状态，再让列表和待处理事项（失效、出错的账号）重新取。 */
function accountChanged(client: QueryClient, account?: NeteaseAccount): Promise<unknown> {
  if (account) {
    client.setQueryData<NeteaseAccount[]>(systemKeys.accounts(), (list) =>
      list?.map((a) => (a.id === account.id ? account : a)),
    )
  }
  return Promise.all([
    client.invalidateQueries({ queryKey: systemKeys.accounts() }),
    client.invalidateQueries({ queryKey: overviewKeys.todos() }),
  ])
}

/*
 * 写操作。失败时默认由全局弹出服务端的说明（app/query-client.ts）；对话框里的表单要把错误写在出错的地方，
 * 会传 onError 进来，全局就不再重复弹。
 *
 * 登录、重新登录、回答安全验证、导入 Cookie、清除凭据要身份确认：请求层弹出、确认后自动重发；取消时以
 * isReauthCancelled 的错误结束，不交给页面的 onError、也不弹全局提示（mutate 时给的 onError / onSettled 照常收到）。
 */
type MutationOptions = { onError?: (error: unknown) => void }

export function useCreateNeteaseAccount(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: NeteaseAccountInput) => createNeteaseAccount(input),
    onSuccess: () => accountChanged(client),
    ...skipReauthCancelled(options.onError),
  })
}

/** 改名称、排序号、启用停用。停用、启用会影响待处理事项和拉取，相关的数据一并刷新。 */
export function useUpdateNeteaseAccount(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, patch }: { id: number; patch: NeteaseAccountPatch }) => updateNeteaseAccount(id, patch),
    onSuccess: (account) => accountChanged(client, account),
    ...skipReauthCancelled(options.onError),
  })
}

/** 登录类的一步：邮箱密码登录、用保存的密码重新登录、回答安全验证。 */
export type LoginStep =
  | { kind: 'login'; accountId: number; input: NeteaseLoginInput }
  | { kind: 'relogin'; accountId: number }
  | { kind: 'answer'; challengeId: string; validate: string }

function runLoginStep(step: LoginStep): Promise<NeteaseLoginResult> {
  switch (step.kind) {
    case 'login':
      return loginNeteaseAccount(step.accountId, step.input)
    case 'relogin':
      return reloginNeteaseAccount(step.accountId)
    case 'answer':
      return answerNeteaseChallenge(step.challengeId, step.validate)
  }
}

/**
 * 登录类的一步。请求体里有密码、安全验证答案：gcTime 设为 0，调用方每一步结束后 reset()，
 * 它们就从缓存里删掉，不会在内存里多留。结果和错误都由调用方（登录对话框）处理，不弹全局提示。
 * 不论成败都刷新账号列表：网易拒绝「重新登录」时，服务端会把原因记进账号的 last_error。
 */
export function useNeteaseLoginStep() {
  const client = useQueryClient()
  return useMutation({
    mutationFn: runLoginStep,
    gcTime: 0,
    onSuccess: (result) => (result.result === 'logged_in' ? accountChanged(client, result.account) : undefined),
    onError: () => accountChanged(client),
  })
}

/** 导入 Cookie：请求体里有 Cookie，同样 gcTime 为 0，成功或关掉对话框时由调用方 reset()。 */
export function useImportNeteaseCookie(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, cookie, sameAccount = false }: { id: number; cookie: string; sameAccount?: boolean }) => importNeteaseCookie(id, cookie, sameAccount),
    gcTime: 0,
    onSuccess: (account) => accountChanged(client, account),
    ...skipReauthCancelled(options.onError),
  })
}

export function useClearNeteaseCredentials(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => clearNeteaseCredentials(id),
    onSuccess: (account) => accountChanged(client, account),
    ...skipReauthCancelled(options.onError),
  })
}

/** 检查登录状态：结果看返回的 session_state 和 last_error（检查本身不会因为网易出错而失败）。 */
export function useCheckNeteaseAccount(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => checkNeteaseAccount(id),
    onSuccess: (account) => accountChanged(client, account),
    ...skipReauthCancelled(options.onError),
  })
}
