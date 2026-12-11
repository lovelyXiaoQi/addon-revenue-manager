import { isApiError } from '@/api/http'

/** 出错的代号：服务端给的 code，没有时是 HTTP 状态；不是接口的错误（连不上、页面自己出错）没有代号。 */
export function failureCode(error: unknown): string | null {
  if (!isApiError(error)) return null
  return error.code || `HTTP ${error.status}`
}

/** 「读取××失败（代号）」。 */
export function failureText(what: string, error: unknown): string {
  const code = failureCode(error)
  return `读取${what}失败${code ? `（${code}）` : ''}`
}
