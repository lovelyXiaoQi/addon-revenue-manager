import { Suspense } from 'react'
import type * as React from 'react'
import { Navigate, type RouteObject } from 'react-router'

import type { RouteHandle } from '@/app/route-handle'
import { AppShell } from '@/app/shell/app-shell'
import { ShellFallback } from '@/app/shell/fallbacks'
import { RouteError } from '@/app/shell/route-error'
import { NotFoundPage } from '@/pages/status/not-found-page'

/*
 * 全部路由集中在这里，每个页面是 src/pages/<领域>/ 下的独立文件，按需加载。
 *
 * 加一个页面：
 *   1. 在 src/pages/<领域>/ 新建 xxx-page.tsx，导出一个组件（例如 export function FlowPage()）；
 *   2. 在下面加一项：{ path: 'xxx', handle: page('标题', 'access 谓词'), lazy: load(() => import(...), (m) => m.XxxPage) }；
 *   3. 需要出现在侧栏就在 app/nav.ts 里加一项。
 * 详情页的 handle 带 back：顶栏显示返回链接，页面自己用 PageHeader 放 h1。
 */

const handle = (value: RouteHandle): RouteHandle => value

/** 按需加载页面模块，取出其中的组件。 */
function load<M>(importer: () => Promise<M>, pick: (module: M) => React.ComponentType) {
  return async () => ({ Component: pick(await importer()) })
}

export const routes: RouteObject[] = [
  // 从 /login 登录的（服务端对没登录的人任何地址都回登录页），登录后整页重新加载还在这个地址：回首页，不显示「页面不存在」
  { path: '/login', element: <Navigate to="/" replace /> },
  // 不带外壳的两页：账号还有必须先完成的设置时，外壳会先跳到这里。
  {
    path: '/setup/password',
    handle: handle({ title: '设置新密码' }),
    HydrateFallback: ShellFallback,
    ErrorBoundary: RouteError,
    lazy: load(() => import('@/pages/setup/setup-password-page'), (m) => m.SetupPasswordPage),
  },
  {
    path: '/setup/totp',
    handle: handle({ title: '设置双因素身份认证' }),
    HydrateFallback: ShellFallback,
    ErrorBoundary: RouteError,
    lazy: load(() => import('@/pages/setup/setup-totp-page'), (m) => m.SetupTotpPage),
  },
  {
    path: '/setup/brand',
    handle: handle({ title: '团队信息' }),
    HydrateFallback: ShellFallback,
    ErrorBoundary: RouteError,
    lazy: load(() => import('@/pages/setup/setup-brand-page'), (m) => m.SetupBrandPage),
  },
  {
    path: '/',
    element: (
      <Suspense fallback={<ShellFallback />}>
        <AppShell />
      </Suspense>
    ),
    HydrateFallback: ShellFallback,
    // 外壳自己出错（例如连不上服务器、读不到当前账号）时没有外壳可用，整页显示说明和「重试」。
    ErrorBoundary: RouteError,
    children: [
      {
        // 页面出错只替换内容区，外壳还在。
        ErrorBoundary: RouteError,
        children: [
          {
            index: true,
            handle: handle({ title: '总览' }),
            lazy: load(() => import('@/pages/overview/overview-page'), (m) => m.OverviewPage),
          },
          {
            path: 'flow',
            handle: handle({ title: '流水', access: 'flow' }),
            lazy: load(() => import('@/pages/flow/flow-page'), (m) => m.FlowPage),
          },
          {
            path: 'components',
            handle: handle({ title: '组件', access: 'components' }),
            children: [
              {
                index: true,
                lazy: load(() => import('@/pages/components/components-page'), (m) => m.ComponentsPage),
              },
              {
                path: ':componentId',
                handle: handle({ title: '组件详情', back: { to: '/components', label: '组件' } }),
                lazy: load(() => import('@/pages/components/component-detail-page'), (m) => m.ComponentDetailPage),
              },
            ],
          },
          {
            path: 'periods',
            handle: handle({ title: '结算期', access: 'periods' }),
            children: [
              {
                index: true,
                lazy: load(() => import('@/pages/periods/periods-page'), (m) => m.PeriodsPage),
              },
              {
                path: 'income',
                handle: handle({ title: '收益详情', access: 'periods' }),
                lazy: load(() => import('@/pages/periods/income-page'), (m) => m.IncomePage),
              },
              {
                path: 'statements',
                handle: handle({ title: '网易结算单', access: 'incomeAll' }),
                lazy: load(() => import('@/pages/periods/statements-page'), (m) => m.StatementsPage),
              },
              {
                path: ':periodId',
                handle: handle({ title: '结算期详情', back: { to: '/periods', label: '结算期' } }),
                lazy: load(() => import('@/pages/periods/period-detail-page'), (m) => m.PeriodDetailPage),
              },
            ],
          },
          {
            path: 'payments',
            handle: handle({ title: '打款记录', access: 'payments' }),
            lazy: load(() => import('@/pages/payments/payments-page'), (m) => m.PaymentsPage),
          },
          {
            path: 'settlement',
            handle: handle({ title: '年终结算', access: 'settlement' }),
            lazy: load(() => import('@/pages/settlement/settlement-page'), (m) => m.SettlementPage),
          },
          {
            path: 'members',
            handle: handle({ title: '成员', access: 'members' }),
            children: [
              {
                index: true,
                lazy: load(() => import('@/pages/members/members-page'), (m) => m.MembersPage),
              },
              {
                path: ':memberId',
                handle: handle({ title: '成员详情', back: { to: '/members', label: '成员' } }),
                lazy: load(() => import('@/pages/members/member-detail-page'), (m) => m.MemberDetailPage),
              },
            ],
          },
          {
            path: 'uploads',
            handle: handle({ title: '上传', access: 'uploads' }),
            children: [
              {
                index: true,
                lazy: load(() => import('@/pages/uploads/uploads-page'), (m) => m.UploadsPage),
              },
              {
                path: ':submissionId',
                handle: handle({ title: '提交', back: { to: '/uploads', label: '上传' } }),
                lazy: load(() => import('@/pages/uploads/submission-page'), (m) => m.SubmissionPage),
              },
            ],
          },
          {
            path: 'promotions',
            handle: handle({ title: '推广位', access: 'promotions' }),
            lazy: load(() => import('@/pages/promotions/promotions-page'), (m) => m.PromotionsPage),
          },
          {
            path: 'system',
            children: [
              {
                path: 'accounts',
                handle: handle({ title: '网易账号', access: 'accounts' }),
                lazy: load(() => import('@/pages/system/accounts-page'), (m) => m.AccountsPage),
              },
              {
                path: 'sync',
                handle: handle({ title: '拉取计划', access: 'sync' }),
                lazy: load(() => import('@/pages/system/sync-page'), (m) => m.SyncPage),
              },
              {
                path: 'users',
                handle: handle({ title: '平台账号', access: 'users' }),
                lazy: load(() => import('@/pages/system/users-page'), (m) => m.UsersPage),
              },
              {
                path: 'roles',
                handle: handle({ title: '角色与权限', access: 'roles' }),
                lazy: load(() => import('@/pages/system/roles-page'), (m) => m.RolesPage),
              },
              {
                path: 'audit',
                handle: handle({ title: '审计日志', access: 'audit' }),
                lazy: load(() => import('@/pages/system/audit-page'), (m) => m.AuditPage),
              },
              {
                path: 'notify',
                handle: handle({ title: '通知设置', access: 'notify' }),
                lazy: load(() => import('@/pages/system/notify-page'), (m) => m.NotifyPage),
              },
              {
                path: 'brand',
                handle: handle({ title: '团队信息', access: 'brand' }),
                lazy: load(() => import('@/pages/system/brand-page'), (m) => m.BrandPage),
              },
            ],
          },
          {
            path: 'account',
            handle: handle({ title: '设置 · 工具' }),
            lazy: load(() => import('@/pages/account/account-page'), (m) => m.AccountPage),
          },
          { path: '*', handle: handle({ title: '页面不存在' }), element: <NotFoundPage /> },
        ],
      },
    ],
  },
]
