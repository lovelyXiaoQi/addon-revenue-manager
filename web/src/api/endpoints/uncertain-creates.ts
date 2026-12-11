import { ApiError, apiFetch, withReauth } from '@/api/http'
import { samplePrincipal, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { ACCOUNTS } from '@/fixtures/accounts'
import { sampleClockNow, sampleSubmissionLocks } from '@/fixtures/submissions'
import {
  UncertainRejection,
  checkResolveUncertain,
  sampleResolveUncertain,
  sampleUncertainCreates,
  sampleUncertainSummary,
  type UncertainEnv,
  type UncertainViewer,
} from '@/fixtures/uncertain-creates'
import type { UncertainCreate, UncertainList, UncertainResolveInput, UncertainSummary } from '@/types/submissions'

/*
 * 账号名下未了结的新建（internal/api/routes_submissions_send.go，提交 2d570a9、80ca006）：只查库的个数（汇总）、列出（有没了结的时
 * 会读网易，慢）、手动了结（身份确认）。都要 works.operate，不接个人访问令牌。开发服务器上选了示例身份时改用示例数据（生产构建里
 * 整段删掉）。
 */

type Options = { signal?: AbortSignal }

const sample = () => import.meta.env.DEV && !usesBackendAuth()
const base = (accountId: number) => `/api/netease/accounts/${encodeURIComponent(String(accountId))}/uncertain-creates`

/** GET /api/netease/uncertain-creates/summary：全部网易账号名下没了结的新建的条数（只查库、不读网易）。403。 */
export async function fetchUncertainSummary(options: Options = {}): Promise<UncertainSummary> {
  if (import.meta.env.DEV && sample()) {
    const accounts = ACCOUNTS.toSorted((a, b) => a.sort_order - b.sort_order || a.id - b.id)
    return sampleResponse(() => rethrow(() => sampleUncertainSummary(viewer(), accounts)))
  }
  return apiFetch<UncertainSummary>('/api/netease/uncertain-creates/summary', { signal: options.signal })
}

/** GET /api/netease/accounts/{account_id}/uncertain-creates：没了结的；有的时候读一次作品列表。403、404；网易读不了时同读接口的错误。 */
export async function fetchUncertainCreates(accountId: number, options: Options = {}): Promise<UncertainList> {
  if (import.meta.env.DEV && sample()) {
    // 示例：有没了结的时照真的读网易那样慢一些
    const hasOpen = sampleHasOpen(accountId)
    if (hasOpen) await new Promise((resolve) => setTimeout(resolve, READ_MS))
    return sampleResponse(() => rethrow(() => sampleUncertainCreates(viewer(), accountId, env())))
  }
  return apiFetch<UncertainList>(base(accountId), { signal: options.signal })
}

/**
 * POST …/{create_id}/resolve {decision, item_id?, confirmed_not_on_netease?, confirmed_same_work?}：手动了结，回了结之后的这一条。要身份
 * 确认（先回答别的拒绝）。400 confirmation_required、bad_decision、bad_item_id；404；409 already_resolved、submission_open、
 * resolve_too_soon（带 Retry-After，从那份提交最后一次写算）、list_incomplete、same_name_found、same_found。
 */
export async function resolveUncertainCreate(accountId: number, createId: number, input: UncertainResolveInput): Promise<UncertainCreate> {
  if (import.meta.env.DEV && sample()) {
    return withReauth(() =>
      sampleResponse(() => {
        rethrow(() => checkResolveUncertain(viewer(), accountId, createId, input, env()))
        sampleRequireStepUp()
        return rethrow(() => sampleResolveUncertain(viewer(), accountId, createId, input, env()))
      }),
    )
  }
  return apiFetch<UncertainCreate>(`${base(accountId)}/${encodeURIComponent(String(createId))}/resolve`, { method: 'POST', body: input })
}

// ───────────────────────── 示例数据 ─────────────────────────

/** 示例：读网易要多等这么久（毫秒）。 */
const READ_MS = 1300

function sampleHasOpen(accountId: number): boolean {
  try {
    return sampleUncertainCreates(viewer(), accountId, env()).items.length > 0
  } catch {
    return true
  }
}

function env(): UncertainEnv {
  return { now: sampleClockNow, submissionState: (id) => sampleSubmissionLocks().find((x) => x.id === id)?.state ?? '' }
}

function viewer(): UncertainViewer {
  const { permissions } = sampleViewer()
  const { user } = samplePrincipal()
  return { id: user.id, operate: permissions.has('works.operate') }
}

function rethrow<T>(run: () => T): T {
  try {
    return run()
  } catch (error) {
    if (error instanceof UncertainRejection) {
      const retryAfter = typeof error.extra?.retry_after === 'number' ? error.extra.retry_after : null
      throw new ApiError(error.status, error.code, error.message, retryAfter, { code: error.code, detail: error.message, ...error.extra })
    }
    throw error
  }
}
