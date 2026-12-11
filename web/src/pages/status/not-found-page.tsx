import { Link } from 'react-router'

import { EmptyState } from '@/components/app/empty-state'
import { IconCompass } from '@/components/app/icons'
import { PageContent } from '@/components/app/page'
import { ButtonLink } from '@/components/ui/button'

/**
 * 地址不存在，或者要找的东西（结算期、组件、成员）已经没有了：一行事实加「返回」。
 * title：找不到的是什么（服务端的说明，如「结算期不存在」）；back：返回到哪，默认总览。
 */
export function NotFoundPage({ title = '页面不存在', back = { to: '/', label: '返回总览' } }: { title?: string; back?: { to: string; label: string } }) {
  return (
    <PageContent>
      <div className="rounded-lg border border-line bg-surf">
        <EmptyState
          icon={<IconCompass className="size-[18px]" />}
          title={title}
          action={<ButtonLink render={<Link to={back.to} />}>{back.label}</ButtonLink>}
        />
      </div>
    </PageContent>
  )
}
