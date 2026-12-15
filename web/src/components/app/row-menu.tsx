import { Ellipsis } from 'lucide-react'

import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'

/** 「⋯」菜单里的一项。disabled 为字符串时是不能点的原因，小字写在这一项下面（同账号表的「⋯」）。 */
export type RowMenuItem = { label: string; onSelect: () => void; danger?: boolean; disabled?: boolean | string }

/**
 * 一行（手机上一张卡片）的操作收进「⋯」菜单（MobileList 的 aside）。label：读屏读的「××的更多操作」。没有能列的项时什么都不画。
 */
export function RowMenu({ label, items }: { label: string; items: readonly (RowMenuItem | null | false | undefined)[] }) {
  const list = items.filter((x): x is RowMenuItem => Boolean(x))
  if (list.length === 0) return null
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button size="icon-sm" variant="ghost" aria-label={label} />}>
        <Ellipsis aria-hidden />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="max-w-72">
        {list.map((item) => (
          <DropdownMenuItem
            key={item.label}
            disabled={Boolean(item.disabled)}
            onClick={item.onSelect}
            className={item.danger && !item.disabled ? 'text-bad' : undefined}
          >
            <span className="flex min-w-0 flex-col">
              <span>{item.label}</span>
              {typeof item.disabled === 'string' && <span className="text-xs whitespace-normal text-ink3">{item.disabled}</span>}
            </span>
          </DropdownMenuItem>
        ))}
      </DropdownMenuContent>
    </DropdownMenu>
  )
}
