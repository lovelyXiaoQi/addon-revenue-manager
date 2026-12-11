import type { ReactNode } from 'react'

import { DELETED } from '@/lib/deleted'

/** 引用的对象已删除：弱化显示（不留空白）。默认写「已删除」，账号写「已删除的账号」。 */
export function DeletedRef({ children = DELETED }: { children?: ReactNode }) {
  return <span className="text-ink3">{children}</span>
}
