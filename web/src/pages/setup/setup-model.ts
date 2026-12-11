/*
 * 登录后必须先做完的设置（纯函数，node --test 直接加载）。
 *
 * 服务端的规则（internal/iam 的 RequireFullSession）：还没改初始密码的会话只能改密码；
 * 改过密码、但持有特权节点又还没设置双因素身份认证的，只能去绑定。两件事都没做完之前其他接口一律 403。
 * 这两步之后，能改团队信息（settings.brand）、团队名称又还没设过的，先填团队信息（这一步只在前端：服务端不拦）。
 * 外壳和几个设置页按同样的顺序把人带过去，做完再回到本来要去的地方。
 */
import type { User } from '@/types/auth'

import { normalizedPathname, sameOriginPath } from '../../login/safe-path.ts'

export type SetupStep = 'password' | 'totp' | 'brand'

type SetupUser = Pick<User, 'must_change_password' | 'totp_required' | 'totp_enabled'>

/** 团队信息那一步看的：能不能改团队名称和图标（settings.brand）、团队名称设过没有（还没取到、取不到时当设过，不挡人）。 */
export type BrandSetup = { canEdit: boolean; named: boolean }

/** 还要做的几步，按先后：改密码、设置双因素身份认证、团队信息。 */
export function setupSteps(user: SetupUser, brand?: BrandSetup): SetupStep[] {
  const steps: SetupStep[] = []
  if (user.must_change_password) steps.push('password')
  if (user.totp_required && !user.totp_enabled) steps.push('totp')
  if (brand?.canEdit && !brand.named) steps.push('brand')
  return steps
}

/** 还差哪一步（先改密码，再设置双因素身份认证，再填团队信息）；都做完了返回 null。 */
export function pendingSetup(user: SetupUser, brand?: BrandSetup): SetupStep | null {
  return setupSteps(user, brand)[0] ?? null
}

const SETUP_PATHS = { password: '/setup/password', totp: '/setup/totp', brand: '/setup/brand' } as const

export function setupPath(step: SetupStep): (typeof SETUP_PATHS)[SetupStep] {
  return SETUP_PATHS[step]
}

/** 每一步的名字（步骤条、页面标题）。 */
export const SETUP_TITLES: Record<SetupStep, string> = { password: '设置新密码', totp: '设置双因素身份认证', brand: '团队信息' }

/** 被带去设置页时，路由 state 里记着本来要去的地址。 */
export type SetupState = { from: string }

/**
 * 设置做完以后回到哪：state.from 经过和登录页 ?next= 同一个校验（src/login/safe-path.ts），
 * 用的是规范化之后的写法；不是本站路径、是设置页或登录页的，回首页。
 * 结果交给路由做应用内跳转（navigate / <Navigate>），不交给 window.location。
 */
export function returnPath(state: unknown): string {
  if (!state || typeof state !== 'object') return '/'
  const from = (state as { from?: unknown }).from
  if (typeof from !== 'string') return '/'
  const path = sameOriginPath(from)
  if (path === null) return '/'
  const pathname = normalizedPathname(path)?.replace(/\/+$/, '')
  // 登录页：服务端给没登录的人任何地址都回登录页，有人从 /login 登录，登录后这个地址在应用里没有页面
  if (pathname === undefined || pathname === '/setup' || pathname.startsWith('/setup/') || pathname === '/login.html' || pathname === '/login') return '/'
  return path
}
