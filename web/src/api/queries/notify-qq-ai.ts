import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import { fetchQqAi, saveQqAi, testQqAi } from '@/api/endpoints/notify-qq-ai'
import { skipReauthCancelled } from '@/api/http'
import { notifyKeys } from '@/api/queries/notify'
import type { QqAiInput } from '@/types/notify'

/*
 * 模糊指令识别的数据。API 密钥只在保存的请求体里：保存的 mutation 的 gcTime 为 0，调用方结束就 reset()。
 * 保存、测试连接要身份确认（请求层弹出、确认后原样重发；取消时不弹全局提示）。
 * 页面开着时每 15 秒取一次状态（暂停、冷却、计数会变）；页面不可见时不取。
 */

export const qqAiKeys = {
  config: () => [...notifyKeys.all, 'qq-ai'] as const,
}

export function useQqAi() {
  return useQuery({
    queryKey: qqAiKeys.config(),
    queryFn: ({ signal }) => fetchQqAi({ signal }),
    refetchInterval: 15_000,
  })
}

type MutationOptions = { onError?: (error: unknown) => void }

/** 保存：请求体里可能有 API 密钥，gcTime 为 0；回答就是保存后的状态，直接换上。 */
export function useSaveQqAi(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: QqAiInput) => saveQqAi(input),
    gcTime: 0,
    onSuccess: (next) => client.setQueryData(qqAiKeys.config(), next),
    ...skipReauthCancelled(options.onError),
  })
}

/** 测试连接：结果记在配置里（最近一次测试、能不能启用、运行时的暂停冷却），结束后重新取。 */
export function useTestQqAi(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (expectedRevision: number) => testQqAi(expectedRevision),
    onSettled: () => client.invalidateQueries({ queryKey: qqAiKeys.config() }),
    ...skipReauthCancelled(options.onError),
  })
}

/** 版本号对不上之后重新取一次配置。 */
export function useRefreshQqAi() {
  const client = useQueryClient()
  return () => client.invalidateQueries({ queryKey: qqAiKeys.config() })
}
