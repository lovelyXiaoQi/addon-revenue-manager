import { useCallback } from 'react'

import { usePermissions } from '@/app/permissions'
import type { Permissions } from '@/lib/perm'

/*
 * 权限谓词，全部集中在这里：侧栏导航、路由守卫（没权限的页面显示「无权访问」）、命令面板、页面里的按钮
 * 都按名字引用它们。节点名与 internal/perm 一致；改规则只改这一处。
 *
 *   const can = useAccess()
 *   {can('runSync') && <Button>立即拉取</Button>}
 *
 * 前端只是不显示做不了的事，真正的检查在服务端。
 */
export const access = {
  // ── 页面 ──
  overview: () => true,
  flow: (p) => p.scope('income.view') !== 'none',
  components: (p) => p.has('items.view'),
  periods: (p) => p.scope('income.view') !== 'none',
  payments: (p) => p.scope('payments.view') !== 'none',
  /**
   * 年终结算是给能看全部结余的人对账用的。接口对只有 balance.view.own 的人也开放（只回自己那一行），
   * 但这些数在「打款记录」页的「我的结余」里已经有了，所以这一页只对能看全部结余的人开放。
   */
  settlement: (p) => p.scope('balance.view') === 'all',
  members: (p) => p.has('members.view'),
  /** 上传（二期的提交与审批）：准备提交、看自己的、看全部、审批，有一个就能进。 */
  uploads: (p) => p.hasAny('uploads.submit', 'uploads.view.own', 'uploads.view.all', 'uploads.review'),
  promotions: (p) => p.has('promotions.view') || p.scope('promotions.materials') !== 'none',
  accounts: (p) => p.has('settings.netease'),
  sync: (p) => p.has('sync.manage'),
  users: (p) => p.has('admin.users'),
  /** 角色列表 admin.roles、admin.users 都能读（给账号分配角色时要看每个角色放行了什么）；改角色只有 admin.roles（manageRoles）。 */
  roles: (p) => p.hasAny('admin.roles', 'admin.users'),
  /** 侧栏「账号与角色」：两页有一页能看就显示。 */
  usersOrRoles: (p) => p.hasAny('admin.users', 'admin.roles'),
  audit: (p) => p.has('admin.audit'),
  /** 通知设置：渠道、安静时段和每日汇总、最近的通知和重发（特权节点，要双因素身份认证）。 */
  notify: (p) => p.has('settings.notify'),
  /** 团队信息：团队名称和图标（侧栏、浏览器标签、通知标题、验证器上显示的）。 */
  brand: (p) => p.has('settings.brand'),
  /** 设置 · 工具（/account：自己的账号、密码、双因素身份认证、QQ 绑定、会话、访问令牌、命令行工具）：每个登录的人都有。 */
  account: () => true,

  // ── 数据范围 ──
  /** 看得到所有成员的流水和各账号的到账金额（只有 .own 时只看自己相关的组件）。 */
  incomeAll: (p) => p.scope('income.view') === 'all',
  /** 看得到所有成员的结余（只有 .own 时只看自己）。 */
  balanceAll: (p) => p.scope('balance.view') === 'all',
  balanceAny: (p) => p.scope('balance.view') !== 'none',
  /** 看得到所有成员的打款记录（只有 .own 时只看自己的）。 */
  paymentsAll: (p) => p.scope('payments.view') === 'all',
  /** 能读成员名单（GET /api/members）：打款表单、分成比例、选负责人、绑定账号都要用，所以这几个节点有一个就行。 */
  listMembers: (p) => p.hasAny('members.view', 'payments.manage', 'items.manage', 'admin.users'),
  /** 看得到全部提交（审批的人也是）：列表里能切「只看我的」。 */
  uploadsAll: (p) => p.scope('uploads.view') === 'all' || p.has('uploads.review'),

  // ── 操作 ──
  runSync: (p) => p.has('sync.manage'),
  manageIncome: (p) => p.has('income.manage'),
  managePayments: (p) => p.has('payments.manage'),
  manageItems: (p) => p.has('items.manage'),
  manageMembers: (p) => p.has('members.manage'),
  /** 新建、修改、删除角色。 */
  manageRoles: (p) => p.has('admin.roles'),
  /** 新建提交。 */
  submitUploads: (p) => p.has('uploads.submit'),
  /** 审批提交（侧栏显示待审批的份数）。 */
  reviewUploads: (p) => p.has('uploads.review'),
  /** 作品操作（提审、撤回提审）、发往网易。 */
  operateWorks: (p) => p.has('works.operate'),
  /** 看推广位的申请记录和单件申请（侧栏「推广位」的角标只给这样的人：推广位的待处理事项要 promotions.view）。 */
  viewPromotions: (p) => p.has('promotions.view'),
} satisfies Record<string, (p: Permissions) => boolean>

export type AccessKey = keyof typeof access

/** 返回 can(key)：当前账号是否满足某个谓词。会挂起直到账号信息到手。 */
export function useAccess(): (key: AccessKey) => boolean {
  const permissions = usePermissions()
  return useCallback((key: AccessKey) => access[key](permissions), [permissions])
}
