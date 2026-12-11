import { queryOptions, useMutation, useQueryClient } from '@tanstack/react-query'

import { fetchEstimate, fetchEstimateHistory, fetchEstimateSettings, fetchStatements, updateEstimateSettings } from '@/api/endpoints/estimate'
import { skipReauthCancelled } from '@/api/http'
import type { EstimateSettingsInput, StatementFilter } from '@/types/estimate'

export const estimateKeys = {
  all: ['estimate'] as const,
  /** period 为 null 是今天所在的结算期。 */
  estimate: (period: string | null) => [...estimateKeys.all, 'period', period ?? ''] as const,
  statements: (filter: StatementFilter) => [...estimateKeys.all, 'statements', filter.account_id ?? 0, filter.platform ?? ''] as const,
  settings: () => [...estimateKeys.all, 'settings'] as const,
  history: () => [...estimateKeys.all, 'history'] as const,
}

/**
 * 预估、结算单每人每分钟最多 30 次（429 rate_limited），服务端也缓存几分钟：进页面取一次，3 分钟内回到窗口、换页回来都不重取
 * （全站默认 30 秒就算旧了）；改了设定时整组失效重取。
 */
const FRESH_MS = 3 * 60_000

/** 一期的收益预估。 */
export const estimateQuery = (period: string | null) =>
  queryOptions({ queryKey: estimateKeys.estimate(period), queryFn: ({ signal }) => fetchEstimate(period, { signal }), staleTime: FRESH_MS })

export const statementsQuery = (filter: StatementFilter) =>
  queryOptions({ queryKey: estimateKeys.statements(filter), queryFn: ({ signal }) => fetchStatements(filter, { signal }), staleTime: FRESH_MS })

/** 历史生态费：429 时 TanStack Query 保留上一次的数据（data 不会被错误清掉），不自动重试。 */
export const estimateHistoryQuery = () =>
  queryOptions({ queryKey: estimateKeys.history(), queryFn: ({ signal }) => fetchEstimateHistory({ signal }), staleTime: FRESH_MS, retry: false })

export const estimateSettingsQuery = () =>
  queryOptions({ queryKey: estimateKeys.settings(), queryFn: ({ signal }) => fetchEstimateSettings({ signal }) })

type MutationOptions = { onError?: (error: unknown) => void }

/** 改设定：预估（费率、反推用的时间窗）、结算单的「现在用的时间窗」都跟着变，整组刷新完才算结束。 */
export function useUpdateEstimateSettings(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: EstimateSettingsInput) => updateEstimateSettings(input),
    onSuccess: (settings) => {
      client.setQueryData(estimateKeys.settings(), settings)
      return client.invalidateQueries({ queryKey: estimateKeys.all })
    },
    ...skipReauthCancelled(options.onError),
  })
}
