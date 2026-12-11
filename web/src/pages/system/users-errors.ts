import { errorMessage, isApiError } from '@/api/http'

import { explainAdminError, type AdminErrorView } from './users-model'

/** 账号、角色接口的错误：服务端的原话一字不改，另外标出是哪条规则（见 users-model 的 explainAdminError）。 */
export function adminErrorOf(error: unknown, fallback: string): AdminErrorView {
  if (isApiError(error)) return explainAdminError(error.status, error.code, error.message)
  return { rule: null, detail: errorMessage(error, fallback), field: null }
}
