import { useQueryErrorResetBoundary } from '@tanstack/react-query'
import { useLocation, useNavigate, useRouteError } from 'react-router'

import { errorMessage, isApiError } from '@/api/http'
import { EmptyState } from '@/components/app/empty-state'
import { IconAlert } from '@/components/app/icons'
import { PageContent } from '@/components/app/page'
import { Button } from '@/components/ui/button'
import { ForbiddenPage } from '@/pages/status/forbidden-page'
import { NotFoundPage } from '@/pages/status/not-found-page'

/**
 * 页面渲染或取数据出错时显示在内容区（外壳还在）。403 / 404 显示对应的页面，其余一行：服务端的说明、错误代号和「重试」。
 */
export function RouteError() {
  const error = useRouteError()
  const { reset } = useQueryErrorResetBoundary()
  const navigate = useNavigate()
  const location = useLocation()

  if (isApiError(error) && error.status === 403) return <ForbiddenPage />
  if (isApiError(error) && error.status === 404) return <NotFoundPage title={error.message || '未找到'} />

  // 出错只给事实：服务端的说明（没有时「页面加载失败」）和错误代号
  const code = isApiError(error) ? error.code || `HTTP ${error.status}` : null

  const retry = () => {
    reset()
    // 换一个 location 对象，路由的错误边界就会清掉错误、重新渲染页面
    navigate({ pathname: location.pathname, search: location.search, hash: location.hash }, { replace: true })
  }

  return (
    <PageContent>
      <div className="rounded-lg border border-line bg-surf">
        <EmptyState
          icon={<IconAlert className="size-[18px] text-bad" />}
          title={
            <span role="alert">
              {errorMessage(error, '页面加载失败')}
              {code && <code className="ml-2 font-mono text-xs font-normal text-ink3">{code}</code>}
            </span>
          }
          action={<Button onClick={retry}>重试</Button>}
        />
      </div>
    </PageContent>
  )
}
