import { Link } from 'react-router'

import { EmptyState } from '@/components/app/empty-state'
import { IconLock } from '@/components/app/icons'
import { PageContent } from '@/components/app/page'
import { ButtonLink } from '@/components/ui/button'

/** 路由守卫拦下的页面（导航里本来就不显示，通常是直接输入地址或别人分享的链接）。不说缺哪个权限、对象是什么。 */
export function ForbiddenPage() {
  return (
    <PageContent>
      <div className="rounded-lg border border-line bg-surf">
        <EmptyState
          icon={<IconLock className="size-[18px]" />}
          title="无查看权限"
          action={<ButtonLink render={<Link to="/" />}>返回总览</ButtonLink>}
        />
      </div>
    </PageContent>
  )
}
