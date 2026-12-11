/*
 * 发登录请求，把结果整理成 LoginOutcome。登录页不能引用应用的请求封装（api/http.ts 属于应用代码），
 * 所以这里自己发：POST /api/auth/login，JSON，同源 Cookie。成功时服务端写入会话 Cookie（还有「已识别设备」的
 * Cookie），响应体不需要读。
 *
 * 被限次拒绝（429）、服务器正忙（503）时服务端说了要等多久：响应体的 retry_after（秒），同 Retry-After 头；
 * 体里没有时看头。
 *
 * fetch 可以换成假的（测试用）。密码只出现在请求体里，不打日志、不存任何地方。
 */
import type { LoginOutcome } from './login-model.ts'

export type LoginBody = { username: string; password: string; code?: string }

type Fetch = (input: string, init: RequestInit) => Promise<Response>

const browserFetch: Fetch = (input, init) => fetch(input, init)

/** 要等多久（秒）：非负整数才算数。 */
function seconds(value: unknown): number | null {
  if (typeof value === 'number') return Number.isSafeInteger(value) && value >= 0 ? value : null
  if (typeof value === 'string' && /^\d{1,6}$/.test(value.trim())) return Number(value.trim())
  return null
}

export async function requestLogin(body: LoginBody, doFetch: Fetch = browserFetch): Promise<LoginOutcome> {
  let response: Response
  try {
    response = await doFetch('/api/auth/login', {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', Accept: 'application/json' },
      body: JSON.stringify(body),
      credentials: 'same-origin',
      cache: 'no-store',
    })
  } catch {
    return { kind: 'network' }
  }
  if (response.ok) return { kind: 'ok' }

  let code = ''
  let detail = ''
  let retryAfter = seconds(response.headers.get('Retry-After'))
  try {
    const payload: unknown = await response.json()
    if (payload && typeof payload === 'object') {
      const fields = payload as { code?: unknown; detail?: unknown; retry_after?: unknown }
      if (typeof fields.code === 'string') code = fields.code
      if (typeof fields.detail === 'string') detail = fields.detail
      retryAfter = seconds(fields.retry_after) ?? retryAfter
    }
  } catch {
    // 不是 JSON（反向代理的错误页之类）：只有状态码
  }
  return { kind: 'error', status: response.status, code, detail, retryAfter }
}
