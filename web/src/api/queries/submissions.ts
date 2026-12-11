import {
  keepPreviousData,
  queryOptions,
  useInfiniteQuery,
  useMutation,
  useQuery,
  useQueryClient,
  type InfiniteData,
  type QueryClient,
} from '@tanstack/react-query'
import { useCallback, useRef } from 'react'

import { skipReauthCancelled } from '@/api/http'
import { overviewKeys } from '@/api/queries/overview'
import {
  cancelSend,
  checkSend,
  commitSend,
  createSubmission,
  deleteCancelledSubmissions,
  deleteSubmission,
  deleteSubmissionFile,
  fetchSubmission,
  fetchSubmissionOptions,
  fetchSendPreview,
  fetchSubmissions,
  refreshSubmissionBase,
  resolveSend,
  saveSubmissionForm,
  startSend,
  submissionAction,
} from '@/api/endpoints/submissions'
import type { SendResolveInput, SubmissionAction, SubmissionCreate, SubmissionDetail, SubmissionListQuery, SubmissionPage, SubmissionPatch } from '@/types/submissions'

/*
 * 二期「提交」的数据。列表按 before_id 往前翻；一份提交的详情单独一份缓存。改动（改资料、操作、删文件、传完文件）之后
 * 换上回答里的新详情（没有回答的重新取），列表和总览的待处理事项（待审批、被退回的份数）也重新取。
 * 批准要身份确认：请求层弹出、确认后自动重发；取消时不交给页面的 onError。
 * 更新类的提交在读网易上的现状（base.status 是 pending）时，隔几秒重取详情，读完（ready / failed）就停；只是重取详情，
 * 不会去要求重读（重读只由人点）。
 * 发往网易时（state 是 sending：传文件中、写作品中）每秒重取一次详情，看阶段和字节进度；停下（待确认、结果出来）之后照旧。
 */

/** 现状在读时重取详情的间隔。 */
export const BASE_POLL_MS = 3000

/** 发送中重取详情的间隔。 */
export const SEND_POLL_MS = 1000

export const submissionKeys = {
  all: ['submissions'] as const,
  lists: () => [...submissionKeys.all, 'list'] as const,
  list: (query: Omit<SubmissionListQuery, 'before_id' | 'limit'>) => [...submissionKeys.lists(), query] as const,
  detail: (id: number) => [...submissionKeys.all, 'detail', id] as const,
  options: () => [...submissionKeys.all, 'options'] as const,
  sendPreview: (id: number) => [...submissionKeys.all, 'send-preview', id] as const,
}

/** 列表一页取几条。 */
export const SUBMISSION_PAGE_SIZE = 30

export function useSubmissions(query: Omit<SubmissionListQuery, 'before_id' | 'limit'>) {
  return useInfiniteQuery({
    queryKey: submissionKeys.list(query),
    queryFn: ({ pageParam, signal }) =>
      fetchSubmissions({ ...query, limit: SUBMISSION_PAGE_SIZE, ...(pageParam === null ? {} : { before_id: pageParam }) }, { signal }),
    initialPageParam: null as number | null,
    getNextPageParam: (last) => last.next_before_id,
    placeholderData: keepPreviousData,
  })
}

export const submissionQuery = (id: number) =>
  queryOptions({
    queryKey: submissionKeys.detail(id),
    queryFn: ({ signal }) => fetchSubmission(id, { signal }),
    refetchInterval: (query) => {
      const d = query.state.data
      if (d?.state === 'sending' && d.send?.phase !== 'awaiting_commit') return SEND_POLL_MS
      return d?.base?.status === 'pending' ? BASE_POLL_MS : false
    },
  })

/** 发送预览（每次打开都重新取：文件传了没有、发送前检查会变）。 */
export const sendPreviewQuery = (id: number, revision: number) =>
  queryOptions({ queryKey: [...submissionKeys.sendPreview(id), revision], queryFn: ({ signal }) => fetchSendPreview(id, { signal }), staleTime: 0, gcTime: 0 })

export function useSubmission(id: number) {
  return useQuery(submissionQuery(id))
}

export function useSubmissionOptions(enabled: boolean) {
  return useQuery({ queryKey: submissionKeys.options(), queryFn: ({ signal }) => fetchSubmissionOptions({ signal }), enabled, staleTime: 0 })
}

/** 一份提交变了：换上新的详情；列表、待处理事项、建草稿的选项（「已有没结束的提交」）都重新取。 */
function changed(client: QueryClient, next: SubmissionDetail | null, id: number) {
  if (next) client.setQueryData(submissionKeys.detail(next.id), next)
  return Promise.all([
    next ? null : client.invalidateQueries({ queryKey: submissionKeys.detail(id) }),
    client.invalidateQueries({ queryKey: submissionKeys.lists() }),
    client.invalidateQueries({ queryKey: submissionKeys.options() }),
    client.invalidateQueries({ queryKey: overviewKeys.todos() }),
  ])
}

type MutationOptions = { onError?: (error: unknown) => void }

export function useCreateSubmission(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: SubmissionCreate) => createSubmission(input),
    onSuccess: (created) => changed(client, created, created.id),
    ...skipReauthCancelled(options.onError),
  })
}

export function useSaveSubmission(id: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (patch: SubmissionPatch) => saveSubmissionForm(id, patch),
    onSuccess: (next) => changed(client, next, id),
    ...skipReauthCancelled(options.onError),
  })
}

export function useSubmissionAction(id: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ action, revision, note }: { action: SubmissionAction; revision: number; note?: string }) =>
      submissionAction(id, action, note === undefined ? { revision } : { revision, note }),
    onSuccess: (next) => changed(client, next, id),
    ...skipReauthCancelled(options.onError),
  })
}

/** 发往网易的一个动作：发往网易、确认（写作品）、取消、核对、定结论。 */
export type SendStep =
  | { kind: 'send'; revision: number; pause: boolean; confirmedSamePackage?: boolean }
  | { kind: 'commit' | 'cancel' | 'check'; revision: number }
  | { kind: 'resolve'; input: SendResolveInput }

function runSendStep(id: number, step: SendStep): Promise<SubmissionDetail> {
  switch (step.kind) {
    case 'send':
      return startSend(id, step.revision, step.pause, step.confirmedSamePackage === true)
    case 'commit':
      return commitSend(id, step.revision)
    case 'cancel':
      return cancelSend(id, step.revision)
    case 'check':
      return checkSend(id, step.revision)
    case 'resolve':
      return resolveSend(id, step.input)
  }
}

export function useSendStep(id: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (step: SendStep) => runSendStep(id, step),
    onSuccess: (next) => Promise.all([changed(client, next, id), client.invalidateQueries({ queryKey: submissionKeys.sendPreview(id) })]),
    ...skipReauthCancelled(options.onError),
  })
}

export function useDeleteSubmissionFile(id: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (fileId: number) => deleteSubmissionFile(id, fileId),
    onSuccess: () => changed(client, null, id),
    ...skipReauthCancelled(options.onError),
  })
}

/** 要求重读网易上的现状：回答是整份详情（base.status 变成 pending，之后由上面的轮询取到结果）。 */
export function useRefreshBase(id: number, options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: () => refreshSubmissionBase(id),
    onSuccess: (next) => changed(client, next, id),
    ...skipReauthCancelled(options.onError),
  })
}

/** 删掉了的提交：从已取到的各页列表里拿掉（马上消失），再重新取列表、待处理事项、建草稿的选项。 */
function removed(client: QueryClient, ids: readonly number[]) {
  const gone = new Set(ids)
  client.setQueriesData<InfiniteData<SubmissionPage>>({ queryKey: submissionKeys.lists() }, (data) =>
    data ? { ...data, pages: data.pages.map((p) => ({ ...p, items: p.items.filter((s) => !gone.has(s.id)) })) } : data,
  )
  return Promise.all([
    client.invalidateQueries({ queryKey: submissionKeys.lists() }),
    client.invalidateQueries({ queryKey: submissionKeys.options() }),
    client.invalidateQueries({ queryKey: overviewKeys.todos() }),
  ])
}

/**
 * 删除一份已撤销的提交。详情的缓存不在这里清（详情页上删的马上回列表，正在显示的详情一清就会去重取、撞上 404），
 * 没人看了自然回收。
 */
export function useDeleteSubmission(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => deleteSubmission(id),
    onSuccess: (_, id) => removed(client, [id]),
    onError: options.onError,
  })
}

/** 全部删除的进度：已删了几份，总共几份（每一轮之后按 已删 + remaining 更新）。 */
export type DeleteProgress = { done: number; total: number }

/**
 * 全部删除已撤销的提交：一次最多删 500 份，remaining 不为 0 时接着调，每一轮之后报一次进度。中途出错时已经删掉的照样从列表里
 * 拿掉（onSettled 重新取列表）。
 */
export function useDeleteCancelledSubmissions(options: MutationOptions & { onProgress?: (p: DeleteProgress) => void } = {}) {
  const client = useQueryClient()
  // 跨重渲染的同一份（onSettled 可能来自之后那一次渲染的选项）
  const deletedRef = useRef<number[]>([])
  return useMutation({
    mutationFn: async ({ mine, expected }: { mine: boolean; expected: number }) => {
      const deleted: number[] = []
      deletedRef.current = deleted
      options.onProgress?.({ done: 0, total: expected })
      for (;;) {
        const round = await deleteCancelledSubmissions(mine)
        deleted.push(...round.ids)
        options.onProgress?.({ done: deleted.length, total: deleted.length + round.remaining })
        // 一份都没删掉还说有剩的（别人刚好在改）：停下，不空转
        if (round.remaining === 0 || round.deleted === 0) break
      }
      return { deleted: deleted.length, ids: [...deleted] }
    },
    onSettled: () => removed(client, deletedRef.current),
    onError: options.onError,
  })
}

/** 一个文件传完（或别处改了）：重新取这份提交，列表跟着刷新。返回的 Promise 在详情取回来之后结束。 */
export function useRefreshSubmission(id: number) {
  const client = useQueryClient()
  return useCallback(() => changed(client, null, id), [client, id])
}
