import { queryOptions, useMutation, useSuspenseQuery } from '@tanstack/react-query'

import { exportFlow, fetchComponentFlows, fetchFlowDaily, type FlowExportFile } from '@/api/endpoints/flow'
import type { ComponentFlow, DayPoint, FlowQuery } from '@/types/flow'

export type { FlowExportFile }

/*
 * 流水。拉取计划的设置（「每 30 分钟拉取一次」）和立即拉取在 queries/sync 里（syncSettingsQuery、useStartSyncRun）。
 */

export const flowKeys = {
  all: ['flow'] as const,
  components: (query: FlowQuery) => [...flowKeys.all, 'components', query] as const,
  daily: (query: FlowQuery) => [...flowKeys.all, 'daily', query] as const,
}

/**
 * 各组件在一段时间内的流水。接口也认 component_id、platform、account_id（与每日序列相同的筛选），
 * 只给 from、to 时是能看的全部组件、两个平台合计。
 */
export const componentFlowsQuery = (query: FlowQuery) =>
  queryOptions({
    queryKey: flowKeys.components(query),
    queryFn: ({ signal }) => fetchComponentFlows(query, { signal }),
  })

export const flowDailyQuery = (query: FlowQuery) =>
  queryOptions({ queryKey: flowKeys.daily(query), queryFn: ({ signal }) => fetchFlowDaily(query, { signal }) })

/** 各组件在一段时间内的流水，按净钻石从多到少。 */
export function useComponentFlows(query: FlowQuery): ComponentFlow[] {
  return useSuspenseQuery(componentFlowsQuery(query)).data
}

/** 每日序列（每天一项）。不给 component_id 是能看的全部组件；不给 platform 是两个平台合计。 */
export function useFlowDaily(query: FlowQuery): DayPoint[] {
  return useSuspenseQuery(flowDailyQuery(query)).data
}

/**
 * 导出流水（CSV）：先把文件取回来（会话失效、参数不对、没权限时失败，不会存下错误内容），拿到浏览器里的地址和文件名，
 * 由调用方触发下载。失败时默认由全局弹出服务端的说明；调用方传了 onError 的不再重复弹。
 */
export function useExportFlow(options: { onError?: (error: unknown) => void } = {}) {
  return useMutation({
    mutationFn: (query: FlowQuery): Promise<FlowExportFile> => exportFlow(query),
    onError: options.onError,
  })
}
