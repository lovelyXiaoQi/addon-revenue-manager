import { cn } from 'cn'
import { Link, useLocation } from 'react-router'

import { useAccess, type AccessKey } from '@/app/access'

const ITEMS: readonly { to: string; label: string; access: AccessKey }[] = [
  { to: '/system/users', label: '平台账号', access: 'users' },
  { to: '/system/roles', label: '角色与权限', access: 'roles' },
]

/**
 * 「平台账号」和「角色与权限」之间的切换：侧栏里这两页是同一个入口「账号与角色」，所以在页面顶上放一条标签。
 * 两页里只能看一页时不显示。
 */
export function UsersRolesNav() {
  const can = useAccess()
  const { pathname } = useLocation()
  const items = ITEMS.filter((item) => can(item.access))
  if (items.length < 2) return null
  return (
    <nav aria-label="账号与角色" className="border-b border-line bg-surf px-4 shell:px-6">
      <ul className="flex flex-wrap gap-x-[22px]">
        {items.map((item) => {
          const active = pathname === item.to || pathname.startsWith(`${item.to}/`)
          return (
            <li key={item.to}>
              <Link
                to={item.to}
                aria-current={active ? 'page' : undefined}
                className={cn(
                  'inline-flex border-b-2 border-transparent py-[9px] text-base whitespace-nowrap text-ink2 transition-colors duration-(--dur-fast) hover:text-ink',
                  active && 'border-acc font-medium text-ink',
                )}
              >
                {item.label}
              </Link>
            </li>
          )
        })}
      </ul>
    </nav>
  )
}
