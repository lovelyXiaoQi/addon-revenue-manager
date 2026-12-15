import { useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { useId } from 'react'
import { Link, useLocation } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { todosQuery } from '@/api/queries/overview'
import { neteaseAccountsQuery } from '@/api/queries/system'
import { useAccess } from '@/app/access'
import { NAV_GROUPS, isNavItemActive, type NavItem } from '@/app/nav'
import { Brand } from '@/app/shell/brand'
import { UserMenu } from '@/app/shell/user-menu'
import { IconSearch } from '@/components/app/icons'
import { StatusTag } from '@/components/app/status-tag'
import { promotionsBadge, uploadsUrgent } from '@/components/app/todo-model'

/**
 * 「网易账号」后面的提醒：几个要处理——启用中、登录已失效或检查出错的（与待处理事项一致：停用的、还没登录过的不催）。
 * 网易不告诉会话什么时候过期，所以没有「快过期」。只给能管账号的人取数据。
 */
function AccountsBadge() {
  const { data } = useQuery(neteaseAccountsQuery())
  const count = data?.filter((a) => a.is_active && (a.session_state === 'expired' || a.session_state === 'error')).length ?? 0
  if (count === 0) return null
  return <StatusTag tone="bad" className="ml-auto">{`${count} 个要处理`}</StatusTag>
}

/**
 * 「上传」后面的提醒：待审批的提交有几份（只给有审批权的人）。有作品操作权限的人另把和上传有关的要紧的几件（发送结果不明、
 * 未了结的新建的条数、回执快过期的待确认）并进去，这时写成「N 个要处理」（同「网易账号」那一条的说法），悬停看各几件。
 * 数字来自待处理事项，与顶栏的通知同一份缓存。
 */
function UploadsBadge() {
  const can = useAccess()
  const review = can('reviewUploads')
  const operate = can('operateWorks')
  const { data } = useQuery({ ...todosQuery(), enabled: review || operate })
  const pending = review ? (data?.find((t) => t.kind === 'submissions_pending')?.count ?? 0) : 0
  const urgent = operate ? uploadsUrgent(data ?? []) : 0
  if (pending === 0 && urgent === 0) return null
  if (urgent === 0) return <StatusTag tone="warn" className="ml-auto">{`${pending} 待审批`}</StatusTag>
  return (
    <span className="ml-auto" title={[`${urgent} 件要紧`, pending > 0 ? `${pending} 份待审批` : ''].filter(Boolean).join('、')}>
      <StatusTag tone="bad">{`${urgent + pending} 个要处理`}</StatusTag>
    </span>
  )
}

/**
 * 「推广位」后面的提醒：要回来处理的几件（等待二次确认、确认已过期、结果不明、可重试、网易待更正，件数相加），写成「N 个要处理」
 * （同「上传」的说法），悬停看各几件；有要紧的、截止快到了的是红的。只给看得到推广位记录的人（promotions.view）取数据，数字来自
 * 待处理事项，与顶栏的通知同一份缓存。
 */
function PromotionsBadge() {
  const can = useAccess()
  const view = can('viewPromotions')
  const { data } = useQuery({ ...todosQuery(), enabled: view })
  const badge = promotionsBadge(view ? (data ?? []) : [], liveNowSeconds())
  if (badge.count === 0) return null
  return (
    <span className="ml-auto" title={badge.title}>
      <StatusTag tone={badge.urgent ? 'bad' : 'warn'}>{`${badge.count} 个要处理`}</StatusTag>
    </span>
  )
}

const isMac = typeof navigator !== 'undefined' && /Mac|iPhone|iPad/.test(navigator.userAgent)

type SidebarProps = {
  /** 打开命令面板。 */
  onSearch: () => void
  /** 点了导航链接之后（窄屏抽屉里用来关掉抽屉）。 */
  onNavigate?: () => void
  className?: string
}

/** 侧栏内容（稿 A）：品牌、搜索、分组导航、用户块。宽屏常驻，900px 以下放进抽屉。 */
export function Sidebar({ onSearch, onNavigate, className }: SidebarProps) {
  const can = useAccess()
  const { pathname } = useLocation()
  const idPrefix = useId()

  const renderItem = (item: NavItem) => {
    const to = typeof item.to === 'function' ? item.to(can) : item.to
    const active = isNavItemActive(item, to, pathname)
    return (
      <li key={item.label}>
        <Link
          to={to}
          onClick={onNavigate}
          aria-current={active ? 'page' : undefined}
          className={cn(
            'flex min-h-[34px] items-center gap-2.5 rounded-md px-2.5 text-ink2 transition-colors duration-(--dur-fast) hover:bg-hover hover:text-ink',
            active && 'bg-brand font-medium text-brandink hover:bg-brand hover:text-brandink',
          )}
        >
          <item.icon />
          <span className="min-w-0 truncate">{item.label}</span>
          {item.badge === 'accounts' && <AccountsBadge />}
          {item.badge === 'uploads' && <UploadsBadge />}
          {item.badge === 'promotions' && <PromotionsBadge />}
        </Link>
      </li>
    )
  }

  return (
    <div className={cn('flex min-h-full flex-col gap-[18px] px-3 py-3.5', className)}>
      <Brand />
      <button
        type="button"
        onClick={onSearch}
        aria-keyshortcuts="Control+K Meta+K"
        title={`搜索（${isMac ? '⌘K' : 'Ctrl+K'}）`}
        className="flex h-8 w-full items-center gap-1.5 rounded-md border border-line2 bg-surf px-3 text-left text-ink3 transition-colors duration-(--dur-fast) hover:bg-hover"
      >
        <IconSearch />
        <span className="min-w-0 truncate">搜索</span>
        <kbd aria-hidden className="ml-auto font-sans text-2xs text-ink3">
          {isMac ? '⌘K' : 'Ctrl K'}
        </kbd>
      </button>
      <nav aria-label="主导航" className="flex flex-col gap-[18px]">
        {NAV_GROUPS.map((group) => {
          const items = group.items.filter((item) => can(item.access))
          if (items.length === 0) return null
          const labelId = `${idPrefix}-${group.id}`
          return (
            <div key={group.id} className="flex flex-col">
              {group.label && (
                <p id={labelId} className="px-2.5 pb-1 text-xs text-ink3">
                  {group.label}
                </p>
              )}
              <ul aria-labelledby={group.label ? labelId : undefined} className="flex flex-col gap-0.5">
                {items.map(renderItem)}
              </ul>
            </div>
          )
        })}
      </nav>
      <UserMenu className="mt-auto" />
    </div>
  )
}
