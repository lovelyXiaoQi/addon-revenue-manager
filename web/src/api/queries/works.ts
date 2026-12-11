import { keepPreviousData, queryOptions, useInfiniteQuery, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import {
  checkWorkOperation,
  confirmWorkQueue,
  fetchWork,
  fetchWorkOperation,
  fetchWorkReview,
  previewWorkOperation,
  refreshWorkReview,
  resolveWorkOperation,
  startWorkOperation,
} from '@/api/endpoints/works'
import { skipReauthCancelled } from '@/api/http'
import { submissionKeys } from '@/api/queries/submissions'
import type { WorkLifecycleKind, WorkOperation, WorkOperationInput, WorkOperationKind, WorkReview } from '@/types/works'

/*
 * 作品操作的数据：一件作品（上架项）的样子和最近的操作按 before 往前翻；一次操作单独一份（排队中、发送中时每 2 秒重取，
 * 到终态停）。动作之后换上回答里的操作，这件作品和（从提交上点的）提交详情重新取。
 */

/** 排队中、发送中重取一次操作的间隔。 */
export const WORK_POLL_MS = 2000

/** 一页几条。 */
export const WORK_PAGE_SIZE = 5

export const workKeys = {
  all: ['works'] as const,
  work: (listingId: number) => [...workKeys.all, listingId] as const,
  op: (listingId: number, opId: number) => [...workKeys.work(listingId), 'op', opId] as const,
  preview: (listingId: number, kind: WorkOperationKind, note: string) => [...workKeys.work(listingId), 'preview', kind, note] as const,
  selfTestPreview: (listingId: number, kind: 'self_test' | 'cancel_self_test', passCheck: boolean) => [...workKeys.work(listingId), 'self-test-preview', kind, passCheck] as const,
  attachPreview: (listingId: number, master: string, submissionId: number | null, lostAcknowledged: boolean) => [...workKeys.work(listingId), 'attach-preview', master, submissionId, lostAcknowledged] as const,
  lifecyclePreview: (listingId: number, kind: WorkLifecycleKind, appointTime: string) => [...workKeys.work(listingId), 'lifecycle-preview', kind, appointTime] as const,
  pricePreview: (listingId: number, rank: number | null) => [...workKeys.work(listingId), 'price-preview', rank] as const,
  // 审核：不挂在 work 底下（作品操作重取时不跟着重取）
  review: (listingId: number) => [...workKeys.all, 'review', listingId] as const,
}

/** 排队中、发送中（还在往前走的）。 */
export const workActive = (state: string | undefined) => state === 'pending' || state === 'writing'

/** 一件作品：最近的操作按页往前翻（enabled 为假时不取：没有 works.operate、还不知道上架项）。 */
export function useWork(listingId: number | null, enabled = true) {
  return useInfiniteQuery({
    queryKey: workKeys.work(listingId ?? 0),
    queryFn: ({ pageParam, signal }) => fetchWork(listingId ?? 0, { limit: WORK_PAGE_SIZE, ...(pageParam === null ? {} : { before: pageParam }) }, { signal }),
    initialPageParam: null as number | null,
    getNextPageParam: (last) => (last.has_more ? (last.operations.at(-1)?.id ?? null) : null),
    placeholderData: keepPreviousData,
    enabled: enabled && listingId !== null,
    // 403（没有 works.operate）静默，不重试
    retry: false,
  })
}

/** 一次操作：排队中、发送中时每 2 秒重取。initial 是列表里的那一份。 */
export function useWorkOperation(listingId: number, initial: WorkOperation | undefined) {
  return useQuery({
    queryKey: workKeys.op(listingId, initial?.id ?? 0),
    queryFn: ({ signal }) => fetchWorkOperation(listingId, initial?.id ?? 0, { signal }),
    initialData: initial,
    enabled: initial !== undefined && workActive(initial.state),
    refetchInterval: (q) => (workActive(q.state.data?.state) ? WORK_POLL_MS : false),
  })
}

/** 预览（提审、撤回提审：不发任何请求）。 */
export const workPreviewQuery = (listingId: number, kind: WorkOperationKind, note: string) =>
  queryOptions({ queryKey: workKeys.preview(listingId, kind, note), queryFn: ({ signal }) => previewWorkOperation(listingId, { kind, note }, { signal }), staleTime: 0, gcTime: 0, retry: false })

/** 自测、取消自测的预览：不发请求（不读网易）；自测带选的方式（pass_check：免机审自测为真）。 */
export const selfTestPreviewQuery = (listingId: number, kind: 'self_test' | 'cancel_self_test', passCheck: boolean) =>
  queryOptions({
    queryKey: workKeys.selfTestPreview(listingId, kind, passCheck),
    queryFn: ({ signal }) => previewWorkOperation(listingId, { kind, ...(kind === 'self_test' && passCheck ? { pass_check: true } : {}) }, { signal }),
    staleTime: 0,
    gcTime: 0,
    retry: false,
  })

/** 挂到主包的预览：会读网易（作品列表、这件作品、主包），慢；点了才取，不缓存、不重试。lostAcknowledged：放行「以前挂过的副包现在不在名单里」。 */
export const attachPreviewQuery = (listingId: number, master: string, submissionId: number | null, lostAcknowledged = false) =>
  queryOptions({
    queryKey: workKeys.attachPreview(listingId, master, submissionId, lostAcknowledged),
    queryFn: ({ signal }) =>
      previewWorkOperation(
        listingId,
        { kind: 'attach_master', master_item_id: master, ...(submissionId === null ? {} : { submission_id: submissionId }), ...(lostAcknowledged ? { lost_acknowledged: true } : {}) },
        { signal },
      ),
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
  })

/** 上架、预约上架、取消预约、删除作品的预览：会读网易（作品列表、这件作品的详情），慢；不缓存、不重试。预约带了时刻时给出发给网易的写法。 */
export const lifecyclePreviewQuery = (listingId: number, kind: WorkLifecycleKind, appointTime = '') =>
  queryOptions({
    queryKey: workKeys.lifecyclePreview(listingId, kind, appointTime),
    queryFn: ({ signal }) => previewWorkOperation(listingId, { kind, ...(appointTime ? { appoint_time: appointTime } : {}) }, { signal }),
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
  })

/** 改价的预览：会读网易（作品列表、这件作品的详情），慢；不缓存、不重试。带了档位时给出要改成的定价和要发的正文。 */
export const pricePreviewQuery = (listingId: number, rank: number | null) =>
  queryOptions({
    queryKey: workKeys.pricePreview(listingId, rank),
    queryFn: ({ signal }) => previewWorkOperation(listingId, { kind: 'change_price', ...(rank === null ? {} : { price_rank: rank }) }, { signal }),
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
  })

/** 一件作品的审核状态与审核意见（只查库）。403（看不了）静默、不重试。 */
export function useWorkReview(listingId: number, enabled = true) {
  return useQuery({
    queryKey: workKeys.review(listingId),
    queryFn: ({ signal }) => fetchWorkReview(listingId, { signal }),
    enabled,
    retry: false,
  })
}

/**
 * 刷新审核反馈（读网易）：回答的就是最新的样子，直接换上；这件作品的作品操作（状态可能变了）跟着重取。没读成的平台也记下了
 * （读的时刻、没读成），重取一次看得到。
 */
export function useRefreshReview(listingId: number, options: { onError?: (error: unknown) => void } = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: () => refreshWorkReview(listingId),
    onSuccess: (review: WorkReview) => {
      client.setQueryData(workKeys.review(listingId), review)
      return client.invalidateQueries({ queryKey: workKeys.work(listingId), exact: true })
    },
    onError: (error) => {
      options.onError?.(error)
      return client.invalidateQueries({ queryKey: workKeys.review(listingId), exact: true })
    },
  })
}

/** 作品操作的一步：发起、确认排队、核对、定结论。 */
export type WorkStep =
  | { kind: 'start'; input: WorkOperationInput }
  | { kind: 'confirm' | 'check'; opId: number }
  | { kind: 'resolve'; opId: number; decision: 'done' | 'not_done'; confirmedWeb?: boolean; missingAcknowledged?: boolean }

function runWorkStep(listingId: number, step: WorkStep): Promise<WorkOperation> {
  switch (step.kind) {
    case 'start':
      return startWorkOperation(listingId, step.input)
    case 'confirm':
      return confirmWorkQueue(listingId, step.opId)
    case 'check':
      return checkWorkOperation(listingId, step.opId)
    case 'resolve':
      return resolveWorkOperation(listingId, step.opId, step.decision, step.confirmedWeb ?? false, step.missingAcknowledged ?? false)
  }
}

export function useWorkStep(listingId: number, options: { submissionId?: number; onError?: (error: unknown) => void } = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (step: WorkStep) => runWorkStep(listingId, step),
    onSuccess: (op) => {
      client.setQueryData(workKeys.op(listingId, op.id), op)
      return Promise.all([
        client.invalidateQueries({ queryKey: workKeys.work(listingId), exact: true }),
        options.submissionId === undefined ? null : client.invalidateQueries({ queryKey: submissionKeys.detail(options.submissionId) }),
      ])
    },
    ...skipReauthCancelled(options.onError),
  })
}
