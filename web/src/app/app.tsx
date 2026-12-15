import { QueryClientProvider } from '@tanstack/react-query'
import { LucideProvider } from 'lucide-react'
import { useEffect, useLayoutEffect, useSyncExternalStore } from 'react'
import { createBrowserRouter } from 'react-router'
import { RouterProvider } from 'react-router/dom'

import { brandIconSrc } from '@/api/endpoints/brand'
import { setAuthRedirects } from '@/api/http'
import { authKeys, meQuery } from '@/api/queries/auth'
import { brandQuery, useBrand } from '@/api/queries/brand'
import { accentPreview, applyAccent, cacheAccent, subscribeAccentPreview } from '@/app/accent-style'
import { createQueryClient } from '@/app/query-client'
import { routes } from '@/app/routes'
import { ThemeProvider } from '@/app/theme-provider'
import { NARROW_QUERY } from '@/components/app/breakpoints'
import { ManualCopyLayer } from '@/components/app/manual-copy'
import { Toaster } from '@/components/ui/sonner'
import { TooltipProvider } from '@/components/ui/tooltip'
import { useTheme } from '@/lib/theme'
import { useMediaQuery } from '@/pages/components/use-media-query'
import type { SetupState } from '@/pages/setup/setup-model'

const queryClient = createQueryClient()
const router = createBrowserRouter(routes)
// 团队名称、图标和主色：侧栏、标签标题、配色、设置页都要用，和当前账号一起先取（要登录，还没做完首次设置的受限会话也能取；登录页不显示站名和图标）
void queryClient.prefetchQuery(brandQuery())

/*
 * 登录状态的处理（api/http.ts 不能直接导入路由和查询缓存，在这里接上）：
 * - 401：http.ts 默认就去登录页（生产环境重新加载即可，服务器会给登录页；开发服务器上打开 /login.html）。
 * - 403 password_change_required / totp_setup_required：先重新读一次当前账号（缓存里的可能已经过时，
 *   例如管理员刚给这个账号加了特权角色），再在应用内跳到对应的设置页，记下本来所在的地址。
 * - 403 csrf_failed：重新读一次当前账号拿到新的 CSRF 令牌（另一个标签页改了密码时会这样），http.ts 再重发。
 */
setAuthRedirects({
  setupRequired: (path) => {
    const { pathname, search, hash } = router.state.location
    const state: SetupState = { from: `${pathname}${search}${hash}` }
    const go = () => router.navigate(path, { replace: true, state }).catch(() => window.location.assign(path))
    queryClient.invalidateQueries({ queryKey: authKeys.me() }).then(go, go)
  },
  refreshCsrf: async () => {
    try {
      const me = await queryClient.fetchQuery({ ...meQuery(), staleTime: 0 })
      return me.csrf_token !== ''
    } catch {
      return false
    }
  },
})

/*
 * 浏览器「后退」时可能直接从缓存里恢复整页（bfcache），不经过服务器。退出登录、或在别处被退出之后，
 * 后退不能把应用的内容原样摆出来：从缓存恢复的一律重新加载，由服务器决定给应用还是登录页。
 */
window.addEventListener('pageshow', (event) => {
  if (event.persisted) window.location.reload()
})

/** 浏览器标签上的小图标：index.html 里先是 /api/brand/icon，取到版本以后换成带版本的地址（换了图标马上跟着变）。 */
function BrandFavicon() {
  const { brand, ready } = useBrand()
  const version = brand.icon_version
  useEffect(() => {
    if (!ready) return
    const link = document.querySelector<HTMLLinkElement>('link[rel="icon"]')
    if (link) link.href = brandIconSrc(version)
  }, [ready, version])
  return null
}

/** 界面主色：取到 /api/brand 以后按它（设置页在预览时按预览的）盖到页面上，保存的那个记进缓存（见 app/accent-style.ts）。 */
function AccentStyle() {
  const { brand, loaded } = useBrand()
  const accent = brand.accent ?? ''
  const preview = useSyncExternalStore(subscribeAccentPreview, accentPreview, accentPreview)
  // 取不到品牌时留着 theme.js 按缓存放好的那一层
  useLayoutEffect(() => {
    if (loaded) applyAccent(preview ?? accent)
  }, [loaded, accent, preview])
  useEffect(() => {
    if (loaded) cacheAccent(accent)
  }, [loaded, accent])
  return null
}

/** 轻提示：宽屏在右下角；手机宽度下在顶部居中（底部是弹层的按钮、吸底的操作栏，不能盖住）。 */
function ThemedToaster() {
  const { resolved } = useTheme()
  const narrow = useMediaQuery(NARROW_QUERY)
  return <Toaster theme={resolved} position={narrow ? 'top-center' : 'bottom-right'} />
}

/** 应用根：查询缓存、主题、图标线宽（与稿子的 1.6px 线一致）、提示框、路由。 */
export function App() {
  return (
    <QueryClientProvider client={queryClient}>
      <ThemeProvider>
        <LucideProvider strokeWidth={2.4}>
          <TooltipProvider>
            <RouterProvider router={router} />
            <ThemedToaster />
            <ManualCopyLayer />
            <BrandFavicon />
            <AccentStyle />
          </TooltipProvider>
        </LucideProvider>
      </ThemeProvider>
    </QueryClientProvider>
  )
}
