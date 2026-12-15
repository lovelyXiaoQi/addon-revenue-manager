import { cn } from 'cn'
import { Link, useLocation } from 'react-router'

import { useAccess, type AccessKey } from '@/app/access'

const ITEMS: readonly { to: string; label: string; access: AccessKey }[] = [
  { to: '/periods', label: '全部结算期', access: 'periods' },
  { to: '/periods/income', label: '收益详情', access: 'periods' },
  { to: '/periods/statements', label: '网易结算单', access: 'incomeAll' },
]

/**
 * 「结算期」下的几页：全部结算期、收益详情（预估，照参考实现的收益详情页）、网易结算单（同参考实现的收益管理）。侧栏里只有
 * 一个入口「结算期」，所以在页面顶上放一条标签（同「账号与角色」）。网易结算单要 income.view.all，看不了的人没有这一项。
 */
export function PeriodsNav() {
  const can = useAccess()
  const { pathname } = useLocation()
  const items = ITEMS.filter((item) => can(item.access))
  if (items.length < 2) return null
  return (
    <nav aria-label="结算期" className="border-b border-line bg-surf px-4 shell:px-6">
      <ul className="flex flex-wrap gap-x-[22px]">
        {items.map((item) => {
          const active = pathname === item.to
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
