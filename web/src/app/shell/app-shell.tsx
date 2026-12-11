import { useQueryClient } from '@tanstack/react-query'
import { Suspense, lazy, useEffect, useMemo, useRef, useState } from 'react'
import { Navigate, Outlet, ScrollRestoration, useLocation, useMatches } from 'react-router'

import { authKeys, usePrincipal } from '@/api/queries/auth'
import { useBrand } from '@/api/queries/brand'
import { useAccess } from '@/app/access'
import { isRouteHandle } from '@/app/route-handle'
import { backHref, nextBackMemory, type BackMemory } from '@/app/shell/back-link'
import { DocumentTitleContext } from '@/app/shell/document-title'
import { PageFallback, ShellFallback } from '@/app/shell/fallbacks'
import { ReauthDialog } from '@/app/shell/reauth-dialog'
import { Sidebar } from '@/app/shell/sidebar'
import { Topbar } from '@/app/shell/topbar'
import { TopbarSlotContext } from '@/app/shell/topbar-slot-context'
import { IconMenu } from '@/components/app/icons'
import { UnsavedGuardProvider } from '@/components/app/unsaved-guard'
import { Button } from '@/components/ui/button'
import { Sheet, SheetContent, SheetTitle, SheetTrigger } from '@/components/ui/sheet'
import { brandName, tabTitle } from '@/lib/brand'
import { pendingSetup, setupPath, type SetupState } from '@/pages/setup/setup-model'
import { useBrandSetup } from '@/pages/setup/use-brand-setup'
import { ForbiddenPage } from '@/pages/status/forbidden-page'

// cmdk 连带 Radix Dialog，不放进首屏的包：第一次打开时才加载。
const CommandPalette = lazy(() =>
  import('@/app/shell/command-palette').then((m) => ({ default: m.CommandPalette })),
)

/**
 * 布局 A 的外壳：左侧栏（900px 以下收进抽屉）+ 顶栏 + 内容区。
 * - 顶栏标题取路由 handle 的 title；路由链上任何一层的 access 不满足，内容区显示「无权访问」。
 *   浏览器标签的标题同它，详情页报了对象名（useDocumentTitle）时用对象名。
 * - 详情页的返回链接：从列表页点进来的，返回时带上列表当时的筛选（见 back-link.ts）。
 * - 账号还有必须先完成的设置（改初始密码、设置双因素身份认证）时，先跳过去，记下本来要去的地址，做完再回来。
 * - Ctrl/⌘ + K 打开命令面板。
 * - 高危的管理操作撞上 403 reauth_required 时弹出身份确认（ReauthDialog，由 api/http.ts 调用）。
 */
export function AppShell() {
  const { user } = usePrincipal()
  const can = useAccess()
  const matches = useMatches()
  const location = useLocation()

  const [navOpen, setNavOpen] = useState(false)
  const [paletteOpen, setPaletteOpen] = useState(false)
  const [paletteLoaded, setPaletteLoaded] = useState(false)
  const [periodSlot, setPeriodSlot] = useState<HTMLElement | null>(null)
  const [actionsSlot, setActionsSlot] = useState<HTMLElement | null>(null)
  const slots = useMemo(() => ({ period: periodSlot, actions: actionsSlot }), [periodSlot, actionsSlot])
  const [objectTitle, setObjectTitle] = useState<string | null>(null)

  useEffect(() => {
    const onKeyDown = (event: KeyboardEvent) => {
      if (!(event.ctrlKey || event.metaKey) || event.altKey || event.shiftKey) return
      if (event.key.toLowerCase() !== 'k') return
      event.preventDefault()
      setNavOpen(false)
      setPaletteLoaded(true)
      setPaletteOpen((open) => !open)
    }
    window.addEventListener('keydown', onKeyDown)
    return () => window.removeEventListener('keydown', onKeyDown)
  }, [])

  // 窗口拉宽到侧栏常驻的宽度时，抽屉没有意义了，收起来
  useEffect(() => {
    const wide = window.matchMedia('(min-width: 56.25rem)')
    const onChange = (event: MediaQueryListEvent) => {
      if (event.matches) setNavOpen(false)
    }
    wide.addEventListener('change', onChange)
    return () => wide.removeEventListener('change', onChange)
  }, [])

  const handles = matches.map((m) => m.handle).filter(isRouteHandle)
  const current = handles.at(-1)
  const denied = handles.some((h) => h.access !== undefined && !can(h.access))
  const { brand } = useBrand()
  const brandSetup = useBrandSetup()
  const title = denied ? '无权访问' : (current?.title ?? brandName(brand))
  const back = denied ? undefined : current?.back

  // 上一个地址（路径变了才算离开）和它给返回链接记下的列表参数。按"记住上一次渲染的值"的写法在渲染时更新。
  const [trail, setTrail] = useState<{ pathname: string; search: string; memory: BackMemory }>(() => ({
    pathname: location.pathname,
    search: location.search,
    memory: null,
  }))
  if (trail.pathname !== location.pathname) {
    setTrail({ pathname: location.pathname, search: location.search, memory: nextBackMemory(trail, trail.memory, back?.to) })
  } else if (trail.search !== location.search) {
    setTrail({ ...trail, search: location.search })
  }
  const backLink = back ? { ...back, to: backHref(back.to, trail.memory) } : undefined

  const pageTitle = denied ? title : (objectTitle ?? current?.title)
  const documentTitle = tabTitle(pageTitle, brand)
  useEffect(() => {
    document.title = documentTitle
  }, [documentTitle])

  // 每换一页问一次服务端会话还在不在：在别处退出、被吊销之后，下一次换页就回到登录页（401 见 api/http.ts），
  // 而不是继续显示缓存里的数据。第一次进来时账号刚取过，不重复问。
  const queryClient = useQueryClient()
  const visited = useRef(location.pathname)
  useEffect(() => {
    if (visited.current === location.pathname) return
    visited.current = location.pathname
    void queryClient.refetchQueries({ queryKey: authKeys.me(), type: 'active' })
  }, [location.pathname, queryClient])

  // 能改团队信息的人：等团队信息取到了再决定要不要先去填（免得先进了平台又被带走）
  if (!brandSetup.ready) return <ShellFallback />
  const setup = pendingSetup(user, brandSetup)
  if (setup) {
    const state: SetupState = { from: `${location.pathname}${location.search}${location.hash}` }
    return <Navigate to={setupPath(setup)} replace state={state} />
  }

  const openPalette = () => {
    setNavOpen(false)
    setPaletteLoaded(true)
    setPaletteOpen(true)
  }

  return (
    <TopbarSlotContext value={slots}>
      <DocumentTitleContext value={setObjectTitle}>
        <a
          href="#main"
          className="sr-only z-50 rounded-md bg-surf px-3 py-2 text-ink shadow-overlay focus:not-sr-only focus:fixed focus:top-2 focus:left-2"
        >
          跳到正文
        </a>
        <Sheet open={navOpen} onOpenChange={setNavOpen}>
          {/* 表单改过没保存时，跳页、刷新、关对话框先问（components/app/unsaved-guard） */}
          <UnsavedGuardProvider>
            <div className="flex min-h-dvh bg-bg text-ink">
              <aside className="sticky top-0 hidden h-dvh w-[232px] shrink-0 overflow-y-auto border-r border-line bg-side shell:block">
                <Sidebar onSearch={openPalette} />
              </aside>
              <div className="flex min-w-0 flex-1 flex-col">
                <Topbar
                  title={title}
                  back={backLink}
                  periodSlotRef={setPeriodSlot}
                  actionsSlotRef={setActionsSlot}
                  navTrigger={
                    <SheetTrigger
                      render={<Button variant="ghost" size="icon" className="-ml-1.5 shell:hidden" aria-label="打开导航" />}
                    >
                      <IconMenu />
                    </SheetTrigger>
                  }
                />
                <main id="main" tabIndex={-1} className="min-w-0 flex-1 outline-none">
                  <Suspense fallback={<PageFallback />}>{denied ? <ForbiddenPage /> : <Outlet />}</Suspense>
                </main>
              </div>
            </div>
            <SheetContent className="overflow-y-auto">
              <SheetTitle className="sr-only">导航</SheetTitle>
              <Sidebar onSearch={openPalette} onNavigate={() => setNavOpen(false)} />
            </SheetContent>
          </UnsavedGuardProvider>
        </Sheet>
        {paletteLoaded && (
          <Suspense fallback={null}>
            <CommandPalette open={paletteOpen} onOpenChange={setPaletteOpen} />
          </Suspense>
        )}
        <ReauthDialog />
        <ScrollRestoration />
      </DocumentTitleContext>
    </TopbarSlotContext>
  )
}
