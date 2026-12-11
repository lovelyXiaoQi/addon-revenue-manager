import { queryOptions, useMutation, useQueryClient } from '@tanstack/react-query'

import { fetchNeteaseConnection, testNeteaseConnection, updateNeteaseConnection } from '@/api/endpoints/netease-connection'
import { skipReauthCancelled } from '@/api/http'
import type { NeteaseConnection, NeteaseConnectionPatch } from '@/types/netease-connection'

/*
 * 连网易的设置。最近成败只在服务端的内存里、随拉取变，面板打开时每 30 秒重取一次；改了换上回复，审计一并刷新。
 * 改要身份确认：请求层弹出、确认后重发；取消时不交给页面的 onError。
 */

export const connectionKeys = {
  all: ['netease-connection'] as const,
}

export const neteaseConnectionQuery = () =>
  queryOptions({ queryKey: connectionKeys.all, queryFn: ({ signal }) => fetchNeteaseConnection({ signal }), refetchInterval: 30_000 })

type MutationOptions = { onError?: (error: unknown) => void }

export function useUpdateNeteaseConnection(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (patch: NeteaseConnectionPatch) => updateNeteaseConnection(patch),
    onSuccess: (next) => {
      client.setQueryData<NeteaseConnection>(connectionKeys.all, next)
      return client.invalidateQueries({ queryKey: ['admin', 'audit'] })
    },
    ...skipReauthCancelled(options.onError),
  })
}

export function useTestNeteaseConnection(options: MutationOptions = {}) {
  return useMutation({ mutationFn: () => testNeteaseConnection(), onError: options.onError })
}
