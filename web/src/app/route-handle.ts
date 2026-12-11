import type { AccessKey } from '@/app/access'

/**
 * 路由的 handle（写在 app/routes.tsx）：
 * - title：顶栏的 h1 和浏览器标签页标题；取最深一层有 title 的路由。
 * - access：进这个页面要满足的谓词（app/access.ts）；路由链上任何一层不满足就显示「无权访问」。
 * - back：详情页用。顶栏不显示标题，改成返回链接；h1 由页面里的 PageHeader 给出。
 */
export type RouteHandle = {
  title: string
  access?: AccessKey
  back?: { to: string; label: string }
}

export function isRouteHandle(value: unknown): value is RouteHandle {
  return typeof value === 'object' && value !== null && typeof (value as { title?: unknown }).title === 'string'
}
