import { queryOptions, useMutation, useQueryClient, type QueryClient } from '@tanstack/react-query'

import {
  fetchSyncJob,
  fetchSyncJobs,
  fetchSyncRuns,
  fetchSyncSettings,
  fetchSyncStates,
  refreshAccountListings,
  saveSyncSettings,
  startSyncRun,
} from '@/api/endpoints/sync'
import { componentKeys } from '@/api/queries/components'
import { flowKeys } from '@/api/queries/flow'
import { overviewKeys } from '@/api/queries/overview'
import { periodKeys } from '@/api/queries/periods'
import type { SyncJob, SyncRunInput, SyncSettings } from '@/types/sync'

export const syncKeys = {
  all: ['sync'] as const,
  settings: () => [...syncKeys.all, 'settings'] as const,
  states: () => [...syncKeys.all, 'states'] as const,
  runs: (limit: number) => [...syncKeys.all, 'runs', limit] as const,
  jobs: () => [...syncKeys.all, 'jobs'] as const,
  job: (id: string) => [...syncKeys.all, 'job', id] as const,
}

/** 拉取记录先取这么多条；「显示更多」取到接口的上限。 */
export const RUNS_PAGE = 50
export const RUNS_MAX = 200

export const syncSettingsQuery = () =>
  queryOptions({ queryKey: syncKeys.settings(), queryFn: ({ signal }) => fetchSyncSettings({ signal }) })

export const syncStatesQuery = () =>
  queryOptions({ queryKey: syncKeys.states(), queryFn: ({ signal }) => fetchSyncStates({ signal }) })

export const syncRunsQuery = (limit: number) =>
  queryOptions({ queryKey: syncKeys.runs(limit), queryFn: ({ signal }) => fetchSyncRuns(limit, { signal }) })

/** 正在跑的后台拉取：每次打开页面都重新问（离开再回来还看得到正在跑的）。要不要定时刷新由页面决定。 */
export const syncJobsQuery = () =>
  queryOptions({ queryKey: syncKeys.jobs(), queryFn: ({ signal }) => fetchSyncJobs({ signal }), staleTime: 0 })

/**
 * 按编号查一个后台拉取任务（还在跑的，或者结束了的、带结果摘要）。要不要定时再问由调用方决定。
 * 服务重启过就查不到（404）：调用方按「查不到」显示退回的说法，所以不弹全局的「刷新失败」（meta.quiet）。
 */
export const syncJobQuery = (id: string) =>
  queryOptions({ queryKey: syncKeys.job(id), queryFn: ({ signal }) => fetchSyncJob(id, { signal }), staleTime: 0, meta: { quiet: true } })

/**
 * 拉到了新流水以后，要重新取的数据：拉取状态与记录、待处理事项（拉取失败），以及组件、流水、结算期里的数字。
 * 网易账号的状态也可能变了（拉取时发现会话失效）。
 */
export function invalidateAfterSync(client: QueryClient): Promise<unknown> {
  return Promise.all(
    [syncKeys.states(), ['sync', 'runs'], overviewKeys.todos(), componentKeys.all, flowKeys.all, periodKeys.all, ['system']].map(
      (queryKey) => client.invalidateQueries({ queryKey }),
    ),
  )
}

type MutationOptions = { onError?: (error: unknown) => void }

/**
 * 保存拉取计划。总览（「每 30 分钟拉取一次」）、组件页（拉取规则、下次拉取）读的也是这一份，换上新值就都跟着变；
 * 改了默认间隔，各组件的下次拉取时间也会变，组件一并刷新。
 */
export function useSaveSyncSettings(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (settings: SyncSettings) => saveSyncSettings(settings),
    onSuccess: (saved) => {
      client.setQueryData(syncKeys.settings(), saved)
      return client.invalidateQueries({ queryKey: componentKeys.all })
    },
    onError: options.onError,
  })
}

/**
 * 立即拉取（全部，或某个账号）。服务端立刻回答这个任务、在后台跑：先把它放进「正在跑」的列表，
 * 页面就开始定时刷新，再问一次服务端拿到准确的列表。
 */
export function useStartSyncRun(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: SyncRunInput) => startSyncRun(input),
    onSuccess: (job) => {
      client.setQueryData<SyncJob[]>(syncKeys.jobs(), (jobs) => [...(jobs ?? []), job])
      return client.invalidateQueries({ queryKey: syncKeys.jobs() })
    },
    onError: options.onError,
  })
}

/**
 * 刷新一个账号的作品列表：新作品成了组件、消失的记下了，组件和拉取状态都要重新取。转到后台（202）时还没有新东西，
 * 由页面按任务编号盯着、结束后再刷新；它这时已经在正在跑的任务里了，那一份列表先重新取。
 * 列表不完整（502 netease_list_incomplete）时拿到的已经更新了，失败也照样刷新。
 */
export function useRefreshListings(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (accountId: number) => refreshAccountListings(accountId),
    onSettled: (outcome) =>
      outcome?.kind === 'background' ? client.invalidateQueries({ queryKey: syncKeys.jobs() }) : invalidateAfterSync(client),
    onError: options.onError,
  })
}
