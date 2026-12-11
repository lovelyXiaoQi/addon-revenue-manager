import { useMutation, useQuery, useQueryClient, type QueryClient } from '@tanstack/react-query'
import { useCallback } from 'react'

import { createQqTargetCode, fetchQqBot, reconnectQq, resolveQqReview, retryQqActive, saveQqBot, syncQqPanel } from '@/api/endpoints/notify-qq'
import { skipReauthCancelled } from '@/api/http'
import { notifyKeys } from '@/api/queries/notify'
import { overviewKeys } from '@/api/queries/overview'
import { qqPollMs } from '@/pages/system/notify-qq-model'
import type { QqBot, QqBotInput } from '@/types/notify'

/*
 * 通知设置里 QQ 机器人的数据。AppSecret 只在保存的请求体里、群确认码只在生成的回答里：这两个 mutation 的 gcTime 为 0，
 * 调用方用完就 reset()，不在缓存里多留。保存、生成群确认码要身份确认（请求层弹出、确认后原样重发；取消时不弹全局提示）。
 *
 * 页面开着时定时刷新状态（等群里确认时更勤）；页面不可见时查询库不刷新（refetchIntervalInBackground 默认关）。
 */

export const qqKeys = {
  bot: () => notifyKeys.qqBot(),
}

/** QQ 机器人的状态。waitingTarget：刚生成了群确认码、在等群里确认。 */
export function useQqBot(options: { waitingTarget?: boolean; enabled?: boolean } = {}) {
  const waiting = options.waitingTarget ?? false
  return useQuery({
    queryKey: qqKeys.bot(),
    queryFn: ({ signal }) => fetchQqBot({ signal }),
    enabled: options.enabled ?? true,
    refetchInterval: (query) => qqPollMs(query.state.data, waiting),
  })
}

type MutationOptions = { onError?: (error: unknown) => void }

/** 状态变了：存着、待核的条数和问题也在总览的待处理事项里。 */
function botChanged(client: QueryClient, next: QqBot) {
  client.setQueryData(qqKeys.bot(), next)
  return client.invalidateQueries({ queryKey: overviewKeys.todos() })
}

/**
 * 保存机器人：请求体里可能有 AppSecret，gcTime 为 0。第一次保存成功后表单随「已配置」卸掉，mutate 时给的回调就收不到了：
 * 成功后要做的用这里的 onSuccess（在换上新状态之前调）。
 */
export function useSaveQqBot(options: MutationOptions & { onSuccess?: () => void } = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: QqBotInput) => saveQqBot(input),
    gcTime: 0,
    onSuccess: (next) => {
      options.onSuccess?.()
      return botChanged(client, next)
    },
    ...skipReauthCancelled(options.onError),
  })
}

export function useReconnectQq(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: () => reconnectQq(),
    onSuccess: (next) => botChanged(client, next),
    ...skipReauthCancelled(options.onError),
  })
}

/** 重新同步指令面板：做完才回来，回答是整份状态（结果看 panel），拿它更新缓存。 */
export function useSyncQqPanel(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: () => syncQqPanel(),
    onSuccess: (next) => botChanged(client, next),
    ...skipReauthCancelled(options.onError),
  })
}

export function useRetryQqActive(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: () => retryQqActive(),
    onSuccess: (next) => botChanged(client, next),
    ...skipReauthCancelled(options.onError),
  })
}

/**
 * 群里确认了目标群之后：还没有 QQ 渠道时服务端在确认的那一刻自动建了一个（启用、默认类别，补上的通知先存着）。渠道列表、
 * QQ 状态（渠道编号、存着的条数）、最近的通知、总览的待处理事项都重新取。
 */
export function useRefreshAfterTargetConfirmed() {
  const client = useQueryClient()
  return useCallback(
    () =>
      Promise.all([
        client.invalidateQueries({ queryKey: notifyKeys.channels() }),
        client.invalidateQueries({ queryKey: qqKeys.bot(), exact: true }),
        client.invalidateQueries({ queryKey: notifyKeys.historyAll() }),
        client.invalidateQueries({ queryKey: overviewKeys.todos() }),
      ]),
    [client],
  )
}

/** 群确认码：明文只在这一次回答里，gcTime 为 0；调用方把它放进组件自己的状态，确认了、过期了就丢掉。 */
export function useCreateQqTargetCode(options: MutationOptions = {}) {
  return useMutation({
    mutationFn: () => createQqTargetCode(),
    gcTime: 0,
    ...skipReauthCancelled(options.onError),
  })
}

/**
 * 处理一条待核：状态（条数）、最近的通知（送达情况）、总览都重新取。最后一条处理完时待核那一块会随条数归零卸掉，
 * mutate 时给的回调就收不到了：成功的提示用这里的 onSuccess（在重新取之前调）。
 */
export function useResolveQqReview(options: MutationOptions & { onSuccess?: (delivered: boolean) => void } = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ notificationId, delivered }: { notificationId: number; delivered: boolean }) => resolveQqReview(notificationId, delivered),
    onSuccess: (_, { delivered }) => {
      options.onSuccess?.(delivered)
      return Promise.all([
        client.invalidateQueries({ queryKey: qqKeys.bot() }),
        client.invalidateQueries({ queryKey: notifyKeys.historyAll() }),
        client.invalidateQueries({ queryKey: overviewKeys.todos() }),
      ])
    },
    ...skipReauthCancelled(options.onError),
  })
}
