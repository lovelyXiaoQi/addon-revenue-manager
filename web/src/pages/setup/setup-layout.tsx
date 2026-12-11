import { cn } from 'cn'
import { Suspense, useEffect, useId } from 'react'
import { useMatches } from 'react-router'
import type * as React from 'react'
import { toast } from 'sonner'

import { errorMessage, goToLogin } from '@/api/http'
import { useLogout } from '@/api/queries/auth'
import { useBrand } from '@/api/queries/brand'
import { usesBackendAuth } from '@/api/sample'
import { isRouteHandle } from '@/app/route-handle'
import { Brand } from '@/app/shell/brand'
import { IconLogOut } from '@/components/app/icons'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'
import { tabTitle } from '@/lib/brand'

/** 不是本人、或者现在不方便做完：退出登录，回到登录页。 */
function SignOutButton() {
  const signOut = useLogout({ onError: (error) => toast.error(errorMessage(error, '没能退出登录，请稍后再试')) })
  return (
    <Button
      variant="ghost"
      size="sm"
      loading={signOut.isPending}
      onClick={() =>
        signOut.mutate(undefined, {
          onSuccess: () => (usesBackendAuth() ? goToLogin('home') : window.location.assign('/')),
        })
      }
    >
      {!signOut.isPending && <IconLogOut />}
      退出登录
    </Button>
  )
}

function SetupSkeleton() {
  return (
    <div aria-busy="true" className="flex flex-col gap-4">
      <output className="sr-only">正在加载</output>
      <Skeleton className="h-4 w-full" />
      <Skeleton className="h-4 w-3/4" />
      <Skeleton className="mt-2 h-8 w-full" />
      <Skeleton className="h-8 w-full" />
    </div>
  )
}

/**
 * 不带外壳的设置页（改初始密码、设置双因素身份认证）：账号还有必须先完成的设置时，外壳会把人送到这里，
 * 完成之前不显示导航，也去不了别的页面（外壳会再送回来）。居中一张卡片，右上角可以退出登录。
 * 标题和浏览器标签页标题都取路由的 handle.title（app/routes.tsx），两处不会写成两样。
 */
export function SetupLayout({ wide = false, children }: { wide?: boolean; children: React.ReactNode }) {
  const titleId = useId()
  const title = useMatches().map((m) => m.handle).filter(isRouteHandle).at(-1)?.title ?? ''
  const { brand } = useBrand()
  const documentTitle = tabTitle(title, brand)
  useEffect(() => {
    document.title = documentTitle
  }, [documentTitle])
  return (
    <main className="flex min-h-dvh flex-col items-center bg-bg px-4 py-8 text-ink sm:justify-center sm:py-12">
      <div className={cn('flex w-full flex-col gap-5', wide ? 'max-w-[36rem]' : 'max-w-md')}>
        <div className="flex items-center justify-between gap-3">
          <Brand />
          <SignOutButton />
        </div>
        <section aria-labelledby={titleId} className="rounded-lg border border-line bg-surf">
          <h1 id={titleId} className="border-b border-line px-4 pt-3.5 pb-3 text-xl font-semibold">
            {title}
          </h1>
          <div className="p-4">
            <Suspense fallback={<SetupSkeleton />}>{children}</Suspense>
          </div>
        </section>
      </div>
    </main>
  )
}
