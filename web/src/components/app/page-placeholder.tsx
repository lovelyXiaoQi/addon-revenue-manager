import type * as React from 'react'

import { EmptyState } from '@/components/app/empty-state'
import { PageContent } from '@/components/app/page'

type PagePlaceholderProps = {
  /** 一行：这一页现在的状态（「发布单尚未开放」）。 */
  title: React.ReactNode
  action?: React.ReactNode
  icon?: React.ReactNode
}

/** 还没开放的页面：一行状态（加可选的操作）。真正的页面做好后整个替换掉。 */
function PagePlaceholder({ title, action, icon }: PagePlaceholderProps) {
  return (
    <PageContent>
      <div className="rounded-lg border border-line bg-surf">
        <EmptyState icon={icon} title={title} action={action} />
      </div>
    </PageContent>
  )
}

export { PagePlaceholder }
