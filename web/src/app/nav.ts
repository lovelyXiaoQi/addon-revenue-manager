import type * as React from 'react'

import type { AccessKey } from '@/app/access'
import {
  IconAudit,
  IconCalendar,
  IconComponents,
  IconFlag,
  IconFlow,
  IconKey,
  IconMegaphone,
  IconMembers,
  IconOverview,
  IconPayments,
  IconPromotion,
  IconSettings,
  IconShield,
  IconSync,
  IconUpload,
  IconYearEnd,
} from '@/components/app/icons'

/*
 * 侧栏导航（稿 A 的分组），命令面板的「页面」组也用它。
 * 加页面：先在 app/routes.tsx 注册路由，再在这里放一项（access 用 app/access.ts 里的谓词名）。
 */

export type NavItem = {
  label: string
  /** 链接地址；函数形式按权限选地址（「账号与角色」两页有一页能看就链到那一页）。 */
  to: string | ((can: (key: AccessKey) => boolean) => string)
  icon: React.ComponentType<React.SVGProps<SVGSVGElement>>
  access: AccessKey
  /** 当前地址以这些路径开头时算选中；默认就是 to。 */
  match?: readonly string[]
  /** 右侧由侧栏按数据算出的提醒：网易账号登录失效、检查出错；待审批的提交；推广位要回来处理的事。 */
  badge?: 'accounts' | 'uploads' | 'promotions'
  /** 命令面板里另外能搜到它的词（旧叫法、页里的几块），空格隔开。 */
  keywords?: string
}

export type NavGroup = { id: string; label?: string; items: readonly NavItem[] }

export const NAV_GROUPS: readonly NavGroup[] = [
  { id: 'home', items: [{ label: '总览', to: '/', icon: IconOverview, access: 'overview' }] },
  {
    id: 'data',
    label: '数据',
    items: [
      { label: '流水', to: '/flow', icon: IconFlow, access: 'flow' },
      { label: '组件', to: '/components', icon: IconComponents, access: 'components' },
    ],
  },
  {
    id: 'ledger',
    label: '账目',
    items: [
      { label: '结算期', to: '/periods', icon: IconCalendar, access: 'periods' },
      { label: '打款记录', to: '/payments', icon: IconPayments, access: 'payments' },
      { label: '年终结算', to: '/settlement', icon: IconYearEnd, access: 'settlement' },
      { label: '成员', to: '/members', icon: IconMembers, access: 'members' },
    ],
  },
  {
    id: 'release',
    label: '发布',
    items: [
      { label: '上传', to: '/uploads', icon: IconUpload, access: 'uploads', badge: 'uploads' },
      { label: '推广位', to: '/promotions', icon: IconPromotion, access: 'promotions', badge: 'promotions', keywords: '轮播图 申请记录 组件资格 宣传图 组件素材 排期预演' },
    ],
  },
  {
    id: 'system',
    label: '系统',
    items: [
      { label: '网易账号', to: '/system/accounts', icon: IconKey, access: 'accounts', badge: 'accounts' },
      { label: '拉取计划', to: '/system/sync', icon: IconSync, access: 'sync' },
      {
        label: '账号与角色',
        to: (can) => (can('users') ? '/system/users' : '/system/roles'),
        icon: IconShield,
        access: 'usersOrRoles',
        match: ['/system/users', '/system/roles'],
      },
      { label: '审计日志', to: '/system/audit', icon: IconAudit, access: 'audit' },
      { label: '通知设置', to: '/system/notify', icon: IconMegaphone, access: 'notify' },
      { label: '团队信息', to: '/system/brand', icon: IconFlag, access: 'brand', keywords: '团队名称 图标' },
    ],
  },
  {
    id: 'settings',
    label: '设置',
    items: [
      {
        label: '设置 · 工具',
        to: '/account',
        icon: IconSettings,
        access: 'account',
        // 以前叫「个人设置」（在左下角的用户菜单里），旧叫法照样搜得到
        keywords: '个人设置 我的账号 密码 双因素身份认证 恢复码 QQ 绑定 登录 会话 访问令牌 命令行工具 arrisctl',
      },
    ],
  },
]

/** 当前地址是否落在这一项上（总览只在根地址时选中）。 */
export function isNavItemActive(item: NavItem, to: string, pathname: string): boolean {
  if (to === '/') return pathname === '/'
  const prefixes = item.match ?? [to]
  return prefixes.some((p) => pathname === p || pathname.startsWith(`${p}/`))
}
