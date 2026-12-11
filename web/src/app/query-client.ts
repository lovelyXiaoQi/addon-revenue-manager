import { MutationCache, QueryCache, QueryClient } from '@tanstack/react-query'
import { toast } from 'sonner'

import { errorMessage, isApiError, isReauthCancelled } from '@/api/http'

/*
 * 全局的查询缓存设置：
 * - 30 秒内不重复请求同一份数据；4xx 不重试（重试也一样），网络错误和 5xx 最多再试两次。
 * - 首次加载失败交给路由的错误边界显示（useSuspenseQuery 会抛出）；已经有数据时后台刷新失败只弹提示，
 *   查询自己标了 meta.quiet 的不弹（页面自己会说，例如按编号盯着的后台任务在服务重启后查不到了）。
 * - 写操作失败默认弹出服务端给的说明；调用方自己写了 onError 的不再重复提示。取消了身份确认的不提示（什么都没改）。
 */
export function createQueryClient(): QueryClient {
  return new QueryClient({
    defaultOptions: {
      queries: {
        staleTime: 30_000,
        retry: (failureCount, error) => {
          if (isApiError(error) && error.status >= 400 && error.status < 500) return false
          return failureCount < 2
        },
      },
    },
    queryCache: new QueryCache({
      onError: (error, query) => {
        if (query.state.data !== undefined && query.meta?.quiet !== true) toast.error(`刷新失败：${errorMessage(error)}`)
      },
    }),
    mutationCache: new MutationCache({
      onError: (error, _variables, _result, mutation) => {
        if (!mutation.options.onError && !isReauthCancelled(error)) toast.error(errorMessage(error))
      },
    }),
  })
}
