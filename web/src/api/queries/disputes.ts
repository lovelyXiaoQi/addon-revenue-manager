import { queryOptions, useMutation, useQueryClient } from '@tanstack/react-query'

import { fetchDisputes, resolveDisputes } from '@/api/endpoints/disputes'
import { skipReauthCancelled } from '@/api/http'
import { componentKeys } from '@/api/queries/components'
import { flowKeys } from '@/api/queries/flow'
import { memberKeys } from '@/api/queries/members'
import { overviewKeys } from '@/api/queries/overview'
import { periodKeys } from '@/api/queries/periods'
import { syncKeys } from '@/api/queries/sync'
import type { DisputeQuery, ResolveDisputesInput } from '@/types/flow'

export const disputeKeys = {
  all: ['disputes'] as const,
  list: (query: DisputeQuery) => [...disputeKeys.all, query] as const,
}

/** 流水争议（默认只有没裁决的）。结算期详情的流水检查、流水页和组件流水页签上的入口用它。 */
export const disputesQuery = (query: DisputeQuery) =>
  queryOptions({ queryKey: disputeKeys.list(query), queryFn: ({ signal }) => fetchDisputes(query, { signal }) })

type MutationOptions = { onError?: (error: unknown) => void }

/**
 * 裁决流水争议。采用上游的会改流水：结算期（缺口、进度、能不能算、算过之后的变动）、流水页、成员应得之外的数字都可能变，
 * 一并刷新；拉取状态里最近的争议天数（拉取计划、组件详情）跟着变。要先完成身份确认（请求层处理），取消时不交给页面的 onError。
 */
export function useResolveDisputes(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: ResolveDisputesInput) => resolveDisputes(input),
    onSuccess: () =>
      Promise.all([
        client.invalidateQueries({ queryKey: disputeKeys.all }),
        client.invalidateQueries({ queryKey: periodKeys.all }),
        client.invalidateQueries({ queryKey: flowKeys.all }),
        client.invalidateQueries({ queryKey: memberKeys.details() }),
        client.invalidateQueries({ queryKey: overviewKeys.todos() }),
        client.invalidateQueries({ queryKey: syncKeys.states() }),
        client.invalidateQueries({ queryKey: componentKeys.all }),
      ]),
    ...skipReauthCancelled(options.onError),
  })
}
