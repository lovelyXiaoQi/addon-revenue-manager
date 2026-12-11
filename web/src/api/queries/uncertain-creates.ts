import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import { fetchUncertainCreates, fetchUncertainSummary, resolveUncertainCreate } from '@/api/endpoints/uncertain-creates'
import { skipReauthCancelled } from '@/api/http'
import { submissionKeys } from '@/api/queries/submissions'
import { systemKeys } from '@/api/queries/system'
import type { UncertainResolveInput } from '@/types/submissions'

/*
 * 账号名下未了结的新建：每个网易账号一份（有没了结的时会读网易，慢——不自动重取、不重试）。了结之后这一份重取，提交的列表与详情
 * 也重取（被它挡住的新建可以再发了）。
 */

export const uncertainKeys = {
  all: ['uncertain-creates'] as const,
  account: (accountId: number) => [...uncertainKeys.all, accountId] as const,
  summary: () => [...uncertainKeys.all, 'summary'] as const,
}

/** 全部网易账号名下没了结的新建的条数（只查库；enabled 为假时不取：没有 works.operate）。 */
export function useUncertainSummary(enabled: boolean) {
  return useQuery({ queryKey: uncertainKeys.summary(), queryFn: ({ signal }) => fetchUncertainSummary({ signal }), enabled, staleTime: 30_000, retry: false })
}

/** 一个网易账号名下没了结的新建（enabled 为假时不取：没有 works.operate）。 */
export function useUncertainCreates(accountId: number, enabled: boolean) {
  return useQuery({
    queryKey: uncertainKeys.account(accountId),
    queryFn: ({ signal }) => fetchUncertainCreates(accountId, { signal }),
    enabled,
    staleTime: 60_000,
    refetchOnWindowFocus: false,
    retry: false,
  })
}

/** 手动了结一条（要身份确认）。 */
export function useResolveUncertain(accountId: number, options: { onError?: (error: unknown) => void } = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, input }: { id: number; input: UncertainResolveInput }) => resolveUncertainCreate(accountId, id, input),
    onSuccess: () =>
      Promise.all([
        client.invalidateQueries({ queryKey: uncertainKeys.account(accountId) }),
        client.invalidateQueries({ queryKey: uncertainKeys.summary() }),
        client.invalidateQueries({ queryKey: systemKeys.accounts() }),
        client.invalidateQueries({ queryKey: submissionKeys.all }),
      ]),
    ...skipReauthCancelled(options.onError),
  })
}
