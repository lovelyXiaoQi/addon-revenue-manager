import { fileNameFromDisposition } from '@/api/file-name'
import { rateLimitedMessage } from '@/api/rate-limit'
import { createReauthGate, type ReauthPrompt } from '@/api/reauth-gate'

export { retryWhenRateLimited } from '@/api/rate-limit'

/*
 * 调用后端接口的唯一入口。
 *
 * - 同源 Cookie 会话（credentials: same-origin）；写请求带 X-CSRF-Token（取自 /api/auth/me、登录或改密码返回的 csrf_token）。
 * - 错误体是 {code, detail}，统一转成 ApiError；detail 是可以直接给人看的中文。少数代号另带内容（409 dispute_changed 的 current、
 *   409 confirm_stale 的 confirm），整个错误体原样放在 ApiError.body 里，由用到的地方按代号取。
 * - 401：会话没了（退出了、被吊销、过期了）。去登录页，调用方拿到的 Promise 不再结束：
 *   页面马上就换成登录页，不必先闪一下错误提示。少数自己处理 401 的请求（退出登录）传 allowUnauthenticated。
 * - 403 csrf_failed：手里的令牌过时了（另一个标签页改了密码，会话换了新的）。重新取一次令牌再发一次；
 *   这个错误在服务端处理请求之前就返回，重发是安全的。重新读到的已经不是发起请求的账号（另一个标签页换了身份）时
 *   不重发，以 REAUTH_CANCELLED 结束。
 * - 403 totp_setup_required / password_change_required：账号还有必须先完成的设置，跳到对应页面。
 * - 429 rate_limited：这个登录的写请求太频繁（每个会话突发 30 个、之后每秒补 1 个）。请求在服务端处理之前就被拒了，
 *   什么都没改；说明改写成「操作太频繁，几秒后再试，刚才这一下没有执行」，免得人以为是数据出了问题。
 *   要等多久在 ApiError.retryAfter（服务端的 retry_after / Retry-After）。一次要连发很多写请求的地方用 retryWhenRateLimited。
 *   按账号的限速也是这个代号，处理相同。
 * - 403 reauth_required：高危的管理操作要这个会话最近完成过身份确认（服务端什么都没改）。请外壳弹出身份确认，确认成功后
 *   换上回复里新会话的 CSRF 令牌，再自动重发原请求，调用方只看到最后的结果；同时撞上的几个请求共用一次弹窗（见 reauth-gate.ts）。
 *   取消时、或者要重发时登录的已经不是发起请求的账号时，原请求以 REAUTH_CANCELLED 结束（isReauthCancelled），调用方不当成错误提示。
 *
 * 跳转和重新取令牌由 app/app.tsx 通过 setAuthRedirects 接到路由和查询缓存上，身份确认的弹窗由外壳（app/shell/app-shell.tsx）
 * 通过 setReauthPrompt 挂上（这里不能导入它们，否则会形成循环依赖）。
 */

export class ApiError extends Error {
  /** HTTP 状态码；0 表示没连上服务器。 */
  readonly status: number
  /** 稳定的错误代号，代码里按它判断。 */
  readonly code: string
  /** 要过一会儿再试的错误（429、503）：服务端说的多少秒之后可以再试；没说时为 null。 */
  readonly retryAfter: number | null
  /** 服务端的整个错误体（不是 JSON 时为 null）：个别代号另带的内容从这里取（见文件开头）。 */
  readonly body: Readonly<Record<string, unknown>> | null

  constructor(status: number, code: string, detail: string, retryAfter: number | null = null, body: Readonly<Record<string, unknown>> | null = null) {
    super(detail)
    this.name = 'ApiError'
    this.status = status
    this.code = code
    this.retryAfter = retryAfter
    this.body = body
  }
}

/** 错误体里的 index：出错的是请求里列表的第几项（从 0 数起），如扣除项的校验、计算时扣除算不下去；没有时为 null。 */
export function errorIndexOf(error: unknown): number | null {
  if (!(error instanceof ApiError)) return null
  const index = error.body?.index
  return typeof index === 'number' && Number.isInteger(index) && index >= 0 ? index : null
}

/** 错误体里的 reasons：机器可读的原因代号（如删除成员的 409 member_in_use：shares、earned、payments）；没有时为空数组。 */
export function errorReasonsOf(error: unknown): string[] {
  if (!(error instanceof ApiError)) return []
  const reasons = error.body?.reasons
  return Array.isArray(reasons) ? reasons.filter((r): r is string => typeof r === 'string') : []
}

export function isApiError(error: unknown): error is ApiError {
  return error instanceof ApiError
}

/** 给人看的错误说明：ApiError 用服务端的 detail，其余用 fallback。 */
export function errorMessage(error: unknown, fallback = '操作失败，请稍后再试'): string {
  return isApiError(error) && error.message ? error.message : fallback
}

let csrfToken: string | null = null

export function setCsrfToken(token: string | null): void {
  csrfToken = token
}

/** 这个页面现在以哪个账号发请求（读当前用户、改密码、设置双因素身份认证时换上）；还没读到时为 null。 */
let sessionUser: number | null = null

export function setSessionUser(id: number | null): void {
  sessionUser = id
}

/**
 * 去登录页。服务器对没有会话的浏览器、任何地址都只给登录页，所以生产环境里重新加载就是登录页，
 * 登录后又回到原来的地址。开发服务器（vite dev）不认会话，要明确打开 /login.html，并用 ?next= 带上原地址。
 *
 * where：here = 登录后回到现在这一页（会话失效时）；home = 回到首页（主动退出登录后）。
 */
export function goToLogin(where: 'here' | 'home' = 'here'): void {
  const here = `${window.location.pathname}${window.location.search}${window.location.hash}`
  if (import.meta.env.DEV) {
    const next = where === 'here' ? here : '/'
    window.location.replace(`/login.html?next=${encodeURIComponent(next)}`)
    return
  }
  if (where === 'here') window.location.reload()
  else window.location.replace('/')
}

export type SetupPath = '/setup/password' | '/setup/totp'

type AuthRedirects = {
  /** 会话失效。 */
  unauthenticated: () => void
  /** 有必须先完成的设置。 */
  setupRequired: (path: SetupPath) => void
  /** 重新取一次 CSRF 令牌（重新读当前用户）；取到了返回 true。 */
  refreshCsrf: () => Promise<boolean>
}

let redirects: AuthRedirects = {
  unauthenticated: () => goToLogin('here'),
  setupRequired: (path) => window.location.assign(path),
  refreshCsrf: async () => false,
}

export function setAuthRedirects(next: Partial<AuthRedirects>): void {
  redirects = { ...redirects, ...next }
}

/**
 * 原请求没有重发就结束时的错误代号（前端自己的，不是服务端给的）：取消了身份确认，或者要自动重发时登录的已经不是
 * 发起请求的那个账号（另一个标签页换了身份）。
 */
export const REAUTH_CANCELLED = 'reauth_cancelled'

/** 原请求因为取消了身份确认（或换了登录身份）而结束：什么都没改，页面不提示错误，对话框和填的内容留在原处。 */
export function isReauthCancelled(error: unknown): boolean {
  return isApiError(error) && error.code === REAUTH_CANCELLED
}

/** 给变更的 onError 用：「取消了身份确认」不交给页面（不写错误、不弹提示）。 */
export function skipReauthCancelled(onError?: (error: unknown) => void): { onError?: (error: unknown) => void } {
  if (!onError) return {}
  return {
    onError: (error) => {
      if (!isReauthCancelled(error)) onError(error)
    },
  }
}

const cancelled = () => new ApiError(403, REAUTH_CANCELLED, '已取消身份确认')

const reauthGate = createReauthGate({
  needsReauth: (error) => isApiError(error) && error.status === 403 && error.code === 'reauth_required',
  cancelled,
  identity: () => sessionUser,
})

/** 外壳挂上身份确认的弹窗（确认成功 resolve(true)，取消 resolve(false)）；卸下时传 null，之后的 reauth_required 原样交给调用方。 */
export function setReauthPrompt(prompt: ReauthPrompt | null): void {
  reauthGate.setPrompt(prompt)
}

/**
 * 跑一次请求，撞上 403 reauth_required 时先完成身份确认再重发一次。apiFetch 都经过它；
 * 开发服务器上示例身份的写操作（不经过 fetch）也用它包一层，弹窗的流程与真后端相同。
 */
export function withReauth<T>(attempt: () => Promise<T>): Promise<T> {
  return reauthGate.run(attempt)
}

const SAFE_METHODS = new Set(['GET', 'HEAD', 'OPTIONS'])

export type ApiRequest = {
  method?: 'GET' | 'POST' | 'PUT' | 'PATCH' | 'DELETE'
  /** 查询参数；值为 undefined 的项不发。 */
  query?: Record<string, string | number | boolean | undefined>
  /** 请求体，按 JSON 发送。 */
  body?: unknown
  /** 原始字节的请求体（分片上传的一片）：按 application/octet-stream 发送，不当 JSON。和 body 只给一个。 */
  raw?: Blob
  /** 文件与表单原子保存。浏览器生成 multipart 的边界。 */
  form?: FormData
  signal?: AbortSignal
  /** 401 时照常抛 ApiError，不去登录页（退出登录这类本来就要离开的操作自己处理）。 */
  allowUnauthenticated?: boolean
}

/** 服务端的 Retry-After 头（整数秒）；没有或看不懂时为 null。 */
function retryAfterHeader(response: Response): number | null {
  const raw = response.headers.get('Retry-After')
  if (raw === null || !/^\d{1,6}$/.test(raw.trim())) return null
  return Number(raw.trim())
}

type ErrorBody = { code: string; detail: string; retryAfter: number | null; body: Record<string, unknown> | null }

async function readError(response: Response): Promise<ErrorBody> {
  const fallback: ErrorBody = {
    code: 'http_error',
    detail: response.status >= 500 ? `服务器出错了，请稍后再试（${response.status}）` : `请求失败（${response.status}）`,
    retryAfter: retryAfterHeader(response),
    body: null,
  }
  try {
    const payload: unknown = await response.json()
    if (payload && typeof payload === 'object') {
      const { code, detail, retry_after } = payload as { code?: unknown; detail?: unknown; retry_after?: unknown }
      return {
        code: typeof code === 'string' ? code : fallback.code,
        detail: typeof detail === 'string' && detail ? detail : fallback.detail,
        retryAfter: typeof retry_after === 'number' && Number.isSafeInteger(retry_after) && retry_after >= 0 ? retry_after : fallback.retryAfter,
        body: payload as Record<string, unknown>,
      }
    }
  } catch {
    // 不是 JSON（例如反向代理返回的 HTML 错误页）：用通用说明
  }
  return fallback
}

/** 永远不结束的 Promise：页面正在离开，调用方不必再处理结果。 */
function never<T>(): Promise<T> {
  return new Promise<T>(() => {})
}

/** 成功的响应怎么读：apiFetch 按 JSON（204 时为 undefined）；apiDownload 读成 Blob。 */
type ResponseReader<T> = { accept: string; read: (response: Response) => Promise<T> }

function jsonReader<T>(): ResponseReader<T> {
  return {
    accept: 'application/json',
    read: async (response) => {
      if (response.status === 204) return undefined as T
      const data: unknown = await response.json()
      return data as T
    },
  }
}

async function send<T>(path: string, request: ApiRequest, mayRefreshCsrf: boolean, reader: ResponseReader<T>): Promise<T> {
  const method = request.method ?? 'GET'
  const url = new URL(path, window.location.origin)
  for (const [key, value] of Object.entries(request.query ?? {})) {
    if (value !== undefined) url.searchParams.set(key, String(value))
  }

  const headers = new Headers({ Accept: reader.accept })
  let body: string | Blob | FormData | undefined
  if (request.form !== undefined) {
    body = request.form
  } else if (request.raw !== undefined) {
    headers.set('Content-Type', 'application/octet-stream')
    body = request.raw
  } else if (request.body !== undefined) {
    headers.set('Content-Type', 'application/json')
    body = JSON.stringify(request.body)
  }
  const unsafe = !SAFE_METHODS.has(method)
  if (unsafe && csrfToken) headers.set('X-CSRF-Token', csrfToken)
  const sender = sessionUser

  let response: Response
  try {
    response = await fetch(url, { method, headers, body, credentials: 'same-origin', signal: request.signal })
  } catch (error) {
    if (request.signal?.aborted) throw error
    throw new ApiError(0, 'network_error', '无法连接服务器，请检查网络后重试')
  }

  if (response.ok) return reader.read(response)

  const { code, detail, retryAfter, body: errorBody } = await readError(response)
  if (response.status === 401 && !request.allowUnauthenticated) {
    redirects.unauthenticated()
    return never<T>()
  }
  if (response.status === 403 && code === 'csrf_failed' && unsafe && mayRefreshCsrf && (await redirects.refreshCsrf())) {
    // 令牌过时可能是因为另一个标签页换了账号：重新读到的不是发起请求的那个账号就不重发
    if (sessionUser !== sender) throw cancelled()
    return send<T>(path, request, false, reader)
  }
  if (response.status === 403 && code === 'totp_setup_required') {
    redirects.setupRequired('/setup/totp')
  } else if (response.status === 403 && code === 'password_change_required') {
    redirects.setupRequired('/setup/password')
  }
  if (response.status === 429 && code === 'rate_limited') {
    throw new ApiError(response.status, code, rateLimitedMessage(retryAfter), retryAfter)
  }
  throw new ApiError(response.status, code, detail, retryAfter, errorBody)
}

/**
 * 发一个请求，返回解析后的 JSON（204 时为 undefined）。失败时抛 ApiError（401、reauth_required 见文件开头）。
 * 返回值的形状由调用方的类型参数声明，这里不做运行时校验（接口与类型由同一个仓库维护）。
 */
export function apiFetch<T>(path: string, request: ApiRequest = {}): Promise<T> {
  return withReauth(() => send(path, request, true, jsonReader<T>()))
}

/**
 * 同 apiFetch，另外交出成功响应的状态码：给 200 和 202 的响应体形状不同的接口用（例如「立即拉取一个组件」拉完了是 200 和结果，
 * 等不及转到后台是 202 和任务本身）。
 */
export function apiFetchWithStatus<T>(path: string, request: ApiRequest = {}): Promise<{ status: number; data: T }> {
  const json = jsonReader<T>()
  return withReauth(() =>
    send(path, request, true, {
      accept: json.accept,
      read: async (response) => ({ status: response.status, data: await json.read(response) }),
    }),
  )
}

/** 下载到的文件：内容和服务端在 Content-Disposition 里给的文件名（没给时为 null）。 */
export type ApiFile = { blob: Blob; fileName: string | null }

/**
 * 下载一个文件（如导出 CSV）：先把内容取回来，成功了才交给浏览器保存。失败时与 apiFetch 一样抛 ApiError
 * （服务端的 {code, detail}，401 去登录页），不会把错误说明当成文件存下来。
 * 只用于 GET；Accept 同时写上 JSON，出错时服务端照常回答 JSON 的错误体。
 */
export function apiDownload(path: string, request: Pick<ApiRequest, 'query' | 'signal'> = {}): Promise<ApiFile> {
  return send(path, request, true, {
    accept: 'text/csv, application/octet-stream;q=0.9, application/json;q=0.8',
    read: async (response) => ({
      blob: await response.blob(),
      fileName: fileNameFromDisposition(response.headers.get('Content-Disposition')),
    }),
  })
}
