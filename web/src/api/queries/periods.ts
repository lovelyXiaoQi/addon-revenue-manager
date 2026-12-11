import { queryOptions, useMutation, useQueryClient, useSuspenseQuery } from '@tanstack/react-query'

import {
  calculatePeriod,
  createPeriod,
  fetchPeriod,
  fetchPeriodEvents,
  fetchPeriods,
  setBankAmount,
  setBankFromStatement,
  setPeriodDeductions,
  syncPeriod,
  updatePeriodNotes,
} from '@/api/endpoints/periods'
import { skipReauthCancelled } from '@/api/http'
import { memberKeys } from '@/api/queries/members'
import { overviewKeys } from '@/api/queries/overview'
import type { Platform } from '@/types/common'
import type {
  BankAmountInput,
  CalcInput,
  DeductionsInput,
  PeriodCreateInput,
  PeriodDetail,
  PeriodEvent,
  PeriodSummary,
  PeriodSyncInput,
} from '@/types/periods'
import type { SyncJob } from '@/types/sync'

export const periodKeys = {
  all: ['periods'] as const,
  list: () => [...periodKeys.all, 'list'] as const,
  detail: (id: number) => [...periodKeys.all, 'detail', id] as const,
  /** 挂在 detail 下面：让详情失效时本期记录也跟着刷新。 */
  events: (id: number) => [...periodKeys.all, 'detail', id, 'events'] as const,
}

/** 正在跑的后台拉取（queries/sync 的 syncKeys.jobs()）。写成字面量：sync 那一组导入了这里，反过来导入会成环。 */
const SYNC_JOBS_KEY = ['sync', 'jobs'] as const

export const periodsQuery = () =>
  queryOptions({ queryKey: periodKeys.list(), queryFn: ({ signal }) => fetchPeriods({ signal }) })

export const periodQuery = (id: number) =>
  queryOptions({ queryKey: periodKeys.detail(id), queryFn: ({ signal }) => fetchPeriod(id, { signal }) })

export const periodEventsQuery = (id: number) =>
  queryOptions({ queryKey: periodKeys.events(id), queryFn: ({ signal }) => fetchPeriodEvents(id, { signal }) })

/** 全部结算期，新的在前。 */
export function usePeriods(): PeriodSummary[] {
  return useSuspenseQuery(periodsQuery()).data
}

export function usePeriod(id: number): PeriodDetail {
  return useSuspenseQuery(periodQuery(id)).data
}

/** 本期记录，新的在前。只有能看全部流水的人能取。 */
export function usePeriodEvents(id: number): PeriodEvent[] {
  return useSuspenseQuery(periodEventsQuery(id)).data
}

/*
 * 写操作。成功后先把受影响的数据刷新完、mutation 才算结束（onSuccess 返回刷新的 Promise），
 * 这样按钮的「进行中」一直持续到页面上的数字换成新的，不会先闪一下旧数字。
 *
 * 失败时默认由全局弹出服务端的说明（app/query-client.ts）；调用方要在界面里就地显示错误的，
 * 传 onError 进来，全局就不再重复弹。
 */

type MutationOptions = { onError?: (error: unknown) => void }

export function useCreatePeriod(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: PeriodCreateInput) => createPeriod(input),
    // 新的一期可能在新的一年：有数据的年份（挂在打款的键下面）也要刷新
    onSuccess: () =>
      Promise.all([
        client.invalidateQueries({ queryKey: periodKeys.list() }),
        client.invalidateQueries({ queryKey: ['payments', 'years'] }),
      ]),
    ...skipReauthCancelled(options.onError),
  })
}

/**
 * 录入、修改或清除一个「账号 × 平台」的到账金额。改已计算的行会在定格的数据上重新分配：应得、结余、打款分摊、
 * 成员详情、待处理事项（到账还没录入、该打款了）都可能变。
 */
export function useSetBankAmount(periodId: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: BankAmountInput) => setBankAmount(periodId, input),
    onSuccess: () =>
      Promise.all([
        client.invalidateQueries({ queryKey: periodKeys.all }),
        client.invalidateQueries({ queryKey: memberKeys.balances() }),
        client.invalidateQueries({ queryKey: memberKeys.details() }),
        client.invalidateQueries({ queryKey: ['payments'] }),
        client.invalidateQueries({ queryKey: overviewKeys.todos() }),
      ]),
    ...skipReauthCancelled(options.onError),
  })
}

/**
 * 计算分成（可以带「确认照算」）：结算期的数字、各成员的应得和结余、年终结算、待处理事项都会变。
 * 年终结算挂在打款的键下面（queries/payments 导入了这里，写成字面量免得成环）。
 */
export function useCalculatePeriod(periodId: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: CalcInput) => calculatePeriod(periodId, input),
    onSuccess: () =>
      Promise.all([
        client.invalidateQueries({ queryKey: periodKeys.all }),
        client.invalidateQueries({ queryKey: memberKeys.balances() }),
        client.invalidateQueries({ queryKey: memberKeys.details() }),
        client.invalidateQueries({ queryKey: ['payments'] }),
        client.invalidateQueries({ queryKey: overviewKeys.todos() }),
      ]),
    ...skipReauthCancelled(options.onError),
  })
}

/** 预估跟着结算期的扣除项扣（queries/estimate 的 estimateKeys.all，写成字面量免得成环）。 */
const ESTIMATE_KEY = ['estimate'] as const

/** 整表替换扣除项：详情（扣除项、各行的预览）、预估、待处理事项（扣除项算后改过）跟着变。 */
export function useSetPeriodDeductions(periodId: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: DeductionsInput) => setPeriodDeductions(periodId, input),
    onSuccess: () =>
      Promise.all([
        client.invalidateQueries({ queryKey: periodKeys.all }),
        client.invalidateQueries({ queryKey: ESTIMATE_KEY }),
        client.invalidateQueries({ queryKey: overviewKeys.todos() }),
      ]),
    ...skipReauthCancelled(options.onError),
  })
}

/** 到账改回结算单的数：同录到账（定格了扣除的期整期作废），待处理（到账与结算单不符）跟着变。 */
export function useSetBankFromStatement(periodId: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (row: { account_id: number; platform: Platform }) => setBankFromStatement(periodId, row.account_id, row.platform),
    onSuccess: () =>
      Promise.all([
        client.invalidateQueries({ queryKey: periodKeys.all }),
        client.invalidateQueries({ queryKey: memberKeys.balances() }),
        client.invalidateQueries({ queryKey: memberKeys.details() }),
        client.invalidateQueries({ queryKey: ['payments'] }),
        client.invalidateQueries({ queryKey: overviewKeys.todos() }),
      ]),
    ...skipReauthCancelled(options.onError),
  })
}

export function useUpdatePeriodNotes(periodId: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (notes: string) => updatePeriodNotes(periodId, notes),
    onSuccess: () =>
      Promise.all([
        client.invalidateQueries({ queryKey: periodKeys.detail(periodId) }),
        client.invalidateQueries({ queryKey: periodKeys.list() }),
      ]),
    ...skipReauthCancelled(options.onError),
  })
}

/**
 * 重新拉取这一期：服务端立刻回答这个后台任务、在后台跑。先把它放进「正在跑」的列表，页面马上开始盯着，
 * 再问一次服务端拿到准确的列表。拉完之后的刷新由盯着任务的地方做（pages/periods/use-period-sync）。
 */
export function useSyncPeriod(periodId: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: PeriodSyncInput) => syncPeriod(periodId, input),
    onSuccess: (job) => {
      client.setQueryData<SyncJob[]>(SYNC_JOBS_KEY, (jobs) => [...(jobs ?? []), job])
      return client.invalidateQueries({ queryKey: SYNC_JOBS_KEY })
    },
    ...skipReauthCancelled(options.onError),
  })
}
