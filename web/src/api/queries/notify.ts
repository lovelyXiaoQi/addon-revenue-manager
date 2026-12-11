import { infiniteQueryOptions, keepPreviousData, queryOptions, useInfiniteQuery, useMutation, useQuery, useQueryClient, type InfiniteData, type QueryClient } from '@tanstack/react-query'

import {
  createNotifyChannel,
  deleteNotifyChannel,
  fetchNotifications,
  fetchNotifyChannels,
  fetchPendingNotifications,
  fetchNotifySettings,
  resendNotification,
  saveNotifySettings,
  testNotifyChannel,
  updateNotifyChannel,
} from '@/api/endpoints/notify'
import { skipReauthCancelled } from '@/api/http'
import { needsPolling, pendingPollMs } from '@/pages/system/notify-model'
import type { Notification, NotificationPage, NotificationQuery, NotifyChannelInput, NotifyChannelPatch, NotifySettingsInput } from '@/types/notify'

/*
 * 通知设置页的数据。渠道的 Webhook 地址、签名密钥只在写请求的参数里：不进查询的键；新建、修改渠道的 mutation
 * 的 gcTime 为 0，调用方拿到结果就 reset()，请求体不在缓存里多留。
 *
 * 新建、删除渠道，改地址、签名密钥、启用状态、类别要身份确认：请求层弹出、确认后自动重发；取消时以 isReauthCancelled 的
 * 错误结束，不交给页面的 onError、也不弹全局提示（mutate 时给的 onError / onSettled 照常收到）。
 */

export const notifyKeys = {
  all: ['notify'] as const,
  settings: () => [...notifyKeys.all, 'settings'] as const,
  channels: () => [...notifyKeys.all, 'channels'] as const,
  historyAll: () => [...notifyKeys.all, 'history'] as const,
  pending: () => [...notifyKeys.all, 'pending'] as const,
  history: (filter: Omit<NotificationQuery, 'before_id' | 'limit'>) => [...notifyKeys.historyAll(), filter] as const,
  /** QQ 机器人的状态（api/queries/notify-qq 的 qqKeys.bot；放在这里是为了渠道变了时一起重新取，不互相引用）。 */
  qqBot: () => [...notifyKeys.all, 'qq'] as const,
}

/** 最近的通知一页取几条。 */
export const NOTIFY_PAGE_SIZE = 20

export const notifySettingsQuery = () =>
  queryOptions({ queryKey: notifyKeys.settings(), queryFn: ({ signal }) => fetchNotifySettings({ signal }) })

export const notifyChannelsQuery = () =>
  queryOptions({ queryKey: notifyKeys.channels(), queryFn: ({ signal }) => fetchNotifyChannels({ signal }) })

/** 最近的通知（按 before_id 往前翻）。 */
export const notificationsQuery = (filter: Omit<NotificationQuery, 'before_id' | 'limit'>) =>
  infiniteQueryOptions({
    queryKey: notifyKeys.history(filter),
    queryFn: ({ pageParam, signal }) => {
      const query: NotificationQuery = { ...filter, limit: NOTIFY_PAGE_SIZE }
      if (pageParam !== null) query.before_id = pageParam
      return fetchNotifications(query, { signal })
    },
    initialPageParam: null as number | null,
    getNextPageParam: (last: NotificationPage) => last.next_before_id,
  })

/** 有正在发、刚排队重发的通知时，隔这么久再取一次列表，看它后来怎样了。 */
export const NOTIFY_POLL_MS = 3_000

/** 最近的通知。列表里有正在发、刚排队重发的就每 NOTIFY_POLL_MS 再取一次，都有结果了就停。 */
export function useNotifications(filter: Omit<NotificationQuery, 'before_id' | 'limit'>) {
  return useInfiniteQuery({
    ...notificationsQuery(filter),
    placeholderData: keepPreviousData,
    refetchInterval: (query) =>
      needsPolling(query.state.data?.pages.flatMap((page) => page.items) ?? [], Math.floor(Date.now() / 1000)) ? NOTIFY_POLL_MS : false,
  })
}

/**
 * 排着的通知（已经发现、还没建成通知的事）。有排着的就到最早那件预计建成的时候再取（最长 30 秒），没有就不定时取。
 */
export function usePendingNotifications() {
  return useQuery({
    queryKey: notifyKeys.pending(),
    queryFn: ({ signal }) => fetchPendingNotifications({ signal }),
    staleTime: 0,
    refetchInterval: (query) => pendingPollMs(query.state.data, Date.now()),
  })
}

type MutationOptions = { onError?: (error: unknown) => void }

/**
 * 渠道变了：渠道列表、最近的通知（送达情况里有渠道名，删掉的渠道连送达记录一起没了；启用时会补发）、QQ 机器人的状态（里面有
 * QQ 渠道的编号和存着的条数：删掉 QQ 渠道之后「新建 QQ 渠道」马上能用）都重新取。
 */
function channelsChanged(client: QueryClient): Promise<unknown> {
  return Promise.all([
    client.invalidateQueries({ queryKey: notifyKeys.channels() }),
    client.invalidateQueries({ queryKey: notifyKeys.historyAll() }),
    client.invalidateQueries({ queryKey: notifyKeys.qqBot(), exact: true }),
  ])
}

export function useSaveNotifySettings(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: NotifySettingsInput) => saveNotifySettings(input),
    onSuccess: (saved) => client.setQueryData(notifyKeys.settings(), saved),
    ...skipReauthCancelled(options.onError),
  })
}

/** 新建渠道：请求体里有地址和密钥，gcTime 为 0，调用方成功后 reset()。 */
export function useCreateNotifyChannel(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: NotifyChannelInput) => createNotifyChannel(input),
    gcTime: 0,
    onSuccess: () => channelsChanged(client),
    ...skipReauthCancelled(options.onError),
  })
}

/** 修改渠道（含停用启用）：请求体里可能有地址和密钥，同上。 */
export function useUpdateNotifyChannel(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, patch }: { id: number; patch: NotifyChannelPatch }) => updateNotifyChannel(id, patch),
    gcTime: 0,
    onSuccess: () => channelsChanged(client),
    ...skipReauthCancelled(options.onError),
  })
}

export function useDeleteNotifyChannel(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => deleteNotifyChannel(id),
    onSuccess: () => channelsChanged(client),
    ...skipReauthCancelled(options.onError),
  })
}

/** 发测试消息：等发完才回答（最多十几秒）；结果写在渠道上，渠道的最近成功、失败也跟着变。 */
export function useTestNotifyChannel(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => testNotifyChannel(id),
    onSettled: () => client.invalidateQueries({ queryKey: notifyKeys.channels() }),
    ...skipReauthCancelled(options.onError),
  })
}

/** 把列表缓存里的这一条换成重发后的样子（排队中），页面马上看得到，再按 needsPolling 接着刷新看结果。 */
function replaceNotification(client: QueryClient, next: Notification) {
  client.setQueriesData<InfiniteData<NotificationPage>>({ queryKey: notifyKeys.historyAll() }, (data) =>
    data
      ? { ...data, pages: data.pages.map((page) => ({ ...page, items: page.items.map((n) => (n.id === next.id ? next : n)) })) }
      : data,
  )
}

export function useResendNotification(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, channelId }: { id: number; channelId?: number }) => resendNotification(id, channelId),
    onSuccess: (next) => replaceNotification(client, next),
    ...skipReauthCancelled(options.onError),
  })
}
