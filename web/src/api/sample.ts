import { useSyncExternalStore } from 'react'

import { ApiError } from '@/api/http'
import { SAMPLE_IDENTITIES, isSampleIdentity, samplePrincipalOf, sampleReauthFresh, type SampleIdentity } from '@/fixtures/auth'
import { makePermissions, type Permissions } from '@/lib/perm'
import type { Principal } from '@/types/auth'

/*
 * 示例数据模式：开发服务器上选了示例身份时，endpoints 里的函数从 src/fixtures 取数据（全部业务接口都已经接上真接口，
 * 示例数据只是开发时没有后端也能看页面、截图用的）。
 *
 * - 任何一个接口返回了示例数据，顶栏就显示「示例数据」标签。真实后端（正式构建、开发时的 ?as=backend）不调用
 *   sampleResponse，所以不会有这个标签。
 * - 账号身份：
 *   - 生产构建：一律是真实登录（/api/auth/me），业务数据全部来自真接口；
 *     下面这些开发用的分支连同示例身份的数据在构建时就被删掉了（import.meta.env.DEV 是常量 false）。
 *   - 开发服务器（vite dev）：默认用示例身份，没有后端也能看页面、截图。可以切换：
 *       ?as=admin / ?as=member   示例身份（管理员 / 成员甲）
 *       ?as=backend              真实后端：/api 经开发服务器转到本机的后端，没登录会被带到 /login.html
 *     选择会记住（localStorage），用户菜单里也能切换。
 */

/** 开发时账号从哪里来：示例身份之一，或者真实后端。 */
export type DevIdentity = SampleIdentity | 'backend'

const IDENTITY_KEY = 'arris-sample-identity'
/** 模拟网络延迟，让加载状态在开发时也看得见。 */
const LATENCY_MS = 120

/*
 * 下面几个写成函数而不是模块顶层的常量：生产构建里没人调用，连同示例身份的数据一起被删掉
 * （顶层的数组展开在打包工具看来可能有副作用，会被留下来）。
 */

/** 用户菜单里列出的选择（只在开发服务器上出现）。 */
export function devIdentityOptions(): readonly { value: DevIdentity; label: string }[] {
  return [...SAMPLE_IDENTITIES, { value: 'backend', label: '真实后端（要登录）' }]
}

export function isDevIdentity(value: unknown): value is DevIdentity {
  return value === 'backend' || isSampleIdentity(value)
}

function readDevIdentity(): DevIdentity {
  try {
    const url = new URL(window.location.href)
    const fromUrl = url.searchParams.get('as')
    if (isDevIdentity(fromUrl)) {
      window.localStorage.setItem(IDENTITY_KEY, fromUrl)
      url.searchParams.delete('as')
      window.history.replaceState(window.history.state, '', url)
      return fromUrl
    }
    const stored = window.localStorage.getItem(IDENTITY_KEY)
    return isDevIdentity(stored) ? stored : 'admin'
  } catch {
    return 'admin'
  }
}

// 模块加载时就读（并把 ?as= 从地址里拿掉）：要赶在路由读取地址之前，否则路由里还留着这个参数。
const identity: DevIdentity = import.meta.env.DEV ? readDevIdentity() : 'backend'

/** 当前的账号来源（生产构建里永远是 backend）。 */
export function devIdentity(): DevIdentity {
  return identity
}

/** 账号是不是来自真实后端（生产构建里永远是）。 */
export function usesBackendAuth(): boolean {
  return !import.meta.env.DEV || identity === 'backend'
}

/** 开发时切换账号来源并重新加载页面（所有数据都要按新身份重新取）。 */
export function switchDevIdentity(next: DevIdentity): void {
  try {
    window.localStorage.setItem(IDENTITY_KEY, next)
  } catch {
    // 存不下就只对这次生效
  }
  window.location.reload()
}

let sessionPrincipal: Principal | null = null

/** 记下真实登录的账号（读到 /api/auth/me、改完密码时），示例数据按它的权限过滤。 */
export function rememberPrincipal(principal: Principal): void {
  sessionPrincipal = principal
}

/**
 * 示例数据按谁的身份过滤：真实登录时是真实账号，开发时选了示例身份就是那个示例身份。
 * 业务接口都在外壳里调用，外壳先拿到账号才会渲染页面，所以真实登录时这里总有值。
 */
export function samplePrincipal(): Principal {
  if (import.meta.env.DEV && identity !== 'backend') return samplePrincipalOf(identity)
  if (!sessionPrincipal) throw new ApiError(401, 'not_authenticated', '请先登录')
  return sessionPrincipal
}

/** 当前身份的权限和绑定的成员，endpoints 用它过滤数据。 */
export function sampleViewer(): { permissions: Permissions; memberId: number | null } {
  const principal = samplePrincipal()
  return { permissions: makePermissions(principal.permissions), memberId: principal.user.member_id }
}

/** 模拟服务端的 403（文案与 internal/apperr.Forbidden 一致）。 */
export function sampleForbidden(): never {
  throw new ApiError(403, 'forbidden', '没有权限执行此操作')
}

/** 高危操作要最近完成过身份确认（服务端的 requireStepUp，403 reauth_required）；示例身份的确认按真实时间 10 分钟过期。 */
export function sampleRequireStepUp(): void {
  if (!sampleReauthFresh(Math.floor(Date.now() / 1000))) throw new ApiError(403, 'reauth_required', '请先完成身份确认')
}

/** 模拟服务端的 404（文案与 internal/apperr.NotFound 一致）。 */
export function sampleNotFound(what: string): never {
  throw new ApiError(404, 'not_found', `${what}不存在`)
}

// ───────────────────────── 「示例数据」标签 ─────────────────────────

let sampleUsed = false
const listeners = new Set<() => void>()

function subscribe(listener: () => void) {
  listeners.add(listener)
  return () => listeners.delete(listener)
}

/** 这次打开页面以来，是否有接口返回过示例数据。 */
export function useSampleDataInUse(): boolean {
  return useSyncExternalStore(subscribe, () => sampleUsed)
}

/**
 * 用示例数据模拟一次接口调用：记下「用过示例数据」，延迟一下，返回深拷贝（调用方改了也不影响示例数据）。
 * produce 里可以抛 ApiError 模拟 403、404。只有开发服务器上选了示例身份时才会被调用（各 endpoints 的
 * `if (import.meta.env.DEV && !usesBackendAuth())` 分支）：真实后端时业务数据全部走真接口，不会出现「示例数据」标签。
 */
export async function sampleResponse<T>(produce: () => T): Promise<T> {
  if (!sampleUsed) {
    sampleUsed = true
    for (const listener of listeners) listener()
  }
  await new Promise((resolve) => setTimeout(resolve, LATENCY_MS))
  return structuredClone(produce())
}
