import { useQuery } from '@tanstack/react-query'
import { useNavigate } from 'react-router'

import { componentsQuery } from '@/api/queries/components'
import { membersQuery } from '@/api/queries/members'
import { periodsQuery } from '@/api/queries/periods'
import { neteaseAccountsQuery } from '@/api/queries/system'
import { liveNowSeconds } from '@/api/clock'
import { useAccess } from '@/app/access'
import { NAV_GROUPS } from '@/app/nav'
import { pageSearchText } from '@/app/shell/palette-model'
import { IconCalendar, IconComponents, IconMembers } from '@/components/app/icons'
import {
  Command,
  CommandDialog,
  CommandEmpty,
  CommandGroup,
  CommandInput,
  CommandItem,
  CommandItemMeta,
  CommandList,
} from '@/components/ui/command'
import { dayOf } from '@/lib/bjtime'
import { periodName, periodStatusTag } from '@/lib/period'

type CommandPaletteProps = {
  open: boolean
  onOpenChange: (open: boolean) => void
}

/**
 * 命令面板（Ctrl/⌘ + K，或侧栏的搜索按钮）：搜页面、组件（名称或作品 ID）、成员、结算期。
 * 只列当前账号能打开的东西；数据在面板打开时才取。这个模块按需加载。
 */
export function CommandPalette({ open, onOpenChange }: CommandPaletteProps) {
  const navigate = useNavigate()
  const can = useAccess()
  const components = useQuery({ ...componentsQuery(), enabled: open && can('components') })
  const accounts = useQuery({ ...neteaseAccountsQuery(), enabled: open && can('accounts') })
  const members = useQuery({ ...membersQuery(), enabled: open && can('members') })
  const periods = useQuery({ ...periodsQuery(), enabled: open && can('periods') })

  const go = (to: string) => {
    onOpenChange(false)
    navigate(to)
  }
  const accountLabel = (id: number) => accounts.data?.find((a) => a.id === id)?.label ?? `账号 ${id}`
  const today = dayOf(liveNowSeconds())

  const pages = NAV_GROUPS.flatMap((g) => g.items)
    .filter((item) => can(item.access))
    .map((item) => ({ ...item, href: typeof item.to === 'function' ? item.to(can) : item.to }))

  return (
    <CommandDialog open={open} onOpenChange={onOpenChange} title="搜索" description="搜索页面、组件、成员和结算期，回车打开">
      <Command label="搜索" loop>
        <CommandInput placeholder="搜索页面、组件、成员、结算期…" />
        <CommandList>
          <CommandEmpty>没有找到相关的页面或数据</CommandEmpty>
          <CommandGroup heading="页面">
            {pages.map((page) => (
              <CommandItem
                key={page.href}
                // 侧栏上的名字、地址，加上旧叫法等关键词（「设置 · 工具」搜「个人设置」也能找到）
                value={pageSearchText(page)}
                onSelect={() => go(page.href)}
              >
                <page.icon />
                {page.label}
              </CommandItem>
            ))}
          </CommandGroup>
          {components.data && components.data.length > 0 && (
            <CommandGroup heading="组件">
              {components.data.map((c) => (
                <CommandItem
                  key={c.id}
                  // 两个平台各有自己的作品 ID（电脑版的和组件的主 ID 不同），哪个都能搜到
                  value={[c.name, c.item_id, ...c.platforms.map((p) => p.item_id), `component-${c.id}`].join(' ')}
                  onSelect={() => go(`/components/${c.id}`)}
                >
                  <IconComponents />
                  {/* 网易没给名字的组件退回显示作品 ID */}
                  <span className={c.name ? 'truncate' : 'truncate tabular-nums'}>{c.name || c.item_id}</span>
                  <CommandItemMeta>
                    {accountLabel(c.account_id)} · {c.platforms.map((p) => p.platform.toUpperCase()).join(' ')}
                  </CommandItemMeta>
                </CommandItem>
              ))}
            </CommandGroup>
          )}
          {members.data && members.data.length > 0 && (
            <CommandGroup heading="成员">
              {members.data.map((m) => (
                <CommandItem key={m.id} value={`${m.name} member-${m.id}`} onSelect={() => go(`/members/${m.id}`)}>
                  <IconMembers />
                  {m.name}
                  {!m.is_active && <CommandItemMeta>已停用</CommandItemMeta>}
                </CommandItem>
              ))}
            </CommandGroup>
          )}
          {periods.data && periods.data.length > 0 && (
            <CommandGroup heading="结算期">
              {periods.data.map((p) => (
                <CommandItem
                  key={p.id}
                  value={`${periodName(p)} 结算期 period-${p.id}`}
                  onSelect={() => go(`/periods/${p.id}`)}
                >
                  <IconCalendar />
                  {periodName(p)} 结算期
                  <CommandItemMeta>{periodStatusTag(p, today).label}</CommandItemMeta>
                </CommandItem>
              ))}
            </CommandGroup>
          )}
        </CommandList>
      </Command>
    </CommandDialog>
  )
}
