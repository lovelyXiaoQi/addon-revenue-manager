import { queryOptions, useMutation, useQueryClient, useSuspenseQuery, type QueryClient } from '@tanstack/react-query'

import {
  deleteComponentShares,
  fetchComponent,
  fetchComponentShares,
  fetchComponents,
  setComponentShares,
  setComponentSkipSync,
  syncComponent,
  syncVanished,
  updateComponent,
} from '@/api/endpoints/components'
import { skipReauthCancelled } from '@/api/http'
import { flowKeys } from '@/api/queries/flow'
import { overviewKeys } from '@/api/queries/overview'
import { periodKeys } from '@/api/queries/periods'
import type { Platform } from '@/types/common'
import type { Component, ComponentPatch, ShareSet, ShareSetInput, SyncVanishedInput } from '@/types/components'

export const componentKeys = {
  all: ['components'] as const,
  list: () => [...componentKeys.all, 'list'] as const,
  detail: (id: number) => [...componentKeys.all, 'detail', id] as const,
  /** 挂在 detail 下面：让详情失效时分成历史也跟着刷新。 */
  shares: (id: number) => [...componentKeys.all, 'detail', id, 'shares'] as const,
}

export const componentsQuery = () =>
  queryOptions({ queryKey: componentKeys.list(), queryFn: ({ signal }) => fetchComponents({ signal }) })

export const componentQuery = (id: number) =>
  queryOptions({ queryKey: componentKeys.detail(id), queryFn: ({ signal }) => fetchComponent(id, { signal }) })

export const componentSharesQuery = (id: number) =>
  queryOptions({
    queryKey: componentKeys.shares(id),
    queryFn: ({ signal }) => fetchComponentShares(id, { signal }),
  })

/** 全部组件（按 id）。 */
export function useComponents(): Component[] {
  return useSuspenseQuery(componentsQuery()).data
}

/**
 * 一个组件。列表里已经有它时直接拿列表里的那份先显示（两个接口返回的形状相同），过期了再在后台刷新：
 * 在工作台里点列表换组件，页头不用等。
 */
export function useComponent(id: number): Component {
  const client = useQueryClient()
  return useSuspenseQuery({
    ...componentQuery(id),
    initialData: () => client.getQueryData(componentsQuery().queryKey)?.find((c) => c.id === id),
    initialDataUpdatedAt: () => client.getQueryState(componentsQuery().queryKey)?.dataUpdatedAt,
  }).data
}

/** 分成比例历史，生效日期新的在前；第一项是最新（可能是将来才生效）的一套。 */
export function useComponentShares(id: number): ShareSet[] {
  return useSuspenseQuery(componentSharesQuery(id)).data
}

/*
 * 写操作。成功后先把受影响的数据刷新完、mutation 才算结束（onSuccess 返回刷新的 Promise），
 * 这样按钮的「进行中」一直持续到页面上的数字换成新的。
 *
 * 失败时默认由全局弹出服务端的说明（app/query-client.ts）；调用方要在界面里就地显示错误的，
 * 传 onError 进来，全局就不再重复弹。
 */

type MutationOptions = { onError?: (error: unknown) => void }

/**
 * 组件改了之后要刷新的东西：组件本身（列表、详情、分成历史）；流水（跳过拉取的平台不算、只看自己的人能看哪些组件
 * 跟负责人和比例有关、「未设分成」）；总览的待处理（未设分成、拉取失败）；结算期（还没计算的行用的是实时的比例和平台）。
 */
function refreshAfterChange(client: QueryClient, scope: 'component' | 'settlement') {
  const jobs = [client.invalidateQueries({ queryKey: componentKeys.all }), client.invalidateQueries({ queryKey: flowKeys.all })]
  if (scope === 'settlement') {
    jobs.push(
      client.invalidateQueries({ queryKey: overviewKeys.todos() }),
      client.invalidateQueries({ queryKey: periodKeys.all }),
    )
  }
  return Promise.all(jobs)
}

/** 改负责人、拉取间隔、备注。 */
export function useUpdateComponent(id: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (patch: ComponentPatch) => updateComponent(id, patch),
    onSuccess: () => refreshAfterChange(client, 'component'),
    ...skipReauthCancelled(options.onError),
  })
}

/** 按平台设置是否跳过拉取：跳过的平台也不参与结算。 */
export function useSetSkipSync(id: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ platform, skip }: { platform: Platform; skip: boolean }) => setComponentSkipSync(id, platform, skip),
    onSuccess: () => refreshAfterChange(client, 'settlement'),
    ...skipReauthCancelled(options.onError),
  })
}

/** 设置一套分成比例（同一天已有的会被替换）。 */
export function useSetComponentShares(id: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: ShareSetInput) => setComponentShares(id, input),
    onSuccess: () => refreshAfterChange(client, 'settlement'),
    ...skipReauthCancelled(options.onError),
  })
}

/** 删除一套分成比例。 */
export function useDeleteComponentShares(id: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (setId: number) => deleteComponentShares(id, setId),
    onSuccess: () => refreshAfterChange(client, 'settlement'),
    ...skipReauthCancelled(options.onError),
  })
}

/**
 * 拉了一次流水之后要刷新的：组件（拉取状态）、流水、待处理（拉取失败）、结算期（还没计算的行用实时流水），
 * 还有拉取计划页的状态和记录、网易账号（拉取时可能发现会话失效）。后两组按键名的开头失效
 * （['sync']、['system']，与 queries/sync 的 invalidateAfterSync 相同）：sync 那一组导入了这里，反过来导入会成环。
 */
export function refreshAfterSync(client: QueryClient): Promise<unknown> {
  return Promise.all([
    refreshAfterChange(client, 'settlement'),
    client.invalidateQueries({ queryKey: ['sync'] }),
    client.invalidateQueries({ queryKey: ['system'] }),
    // 流水争议（queries/disputes 的 disputeKeys.all，它导入了这里，同样按键名失效）：拉取会产生、了结争议，关联日跟着变
    client.invalidateQueries({ queryKey: ['disputes'] }),
  ])
}

/**
 * 立即拉取这个组件。拉完了（200）才刷新数字，刷新完 mutation 才结束（按钮的「正在拉取」持续到数字换成新的）；
 * 转到后台的（202，回答的是任务本身）这时还没有新数字，由页面按任务编号盯着，结束后再刷新。
 */
export function useSyncComponent(id: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: () => syncComponent(id),
    onSuccess: (outcome) => (outcome.kind === 'done' ? refreshAfterSync(client) : undefined),
    ...skipReauthCancelled(options.onError),
  })
}

/**
 * 补拉已经从网易作品列表消失的平台（POST /api/components/{id}/sync-vanished）。同「立即拉取」：拉完了（200）刷新完数字才结束；
 * 转到后台的（202）由调用方按任务编号盯着。
 */
export function useSyncVanished(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, input }: { id: number; input: SyncVanishedInput }) => syncVanished(id, input),
    onSuccess: (outcome) => (outcome.kind === 'done' ? refreshAfterSync(client) : undefined),
    ...skipReauthCancelled(options.onError),
  })
}
