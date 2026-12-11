import { ApiError, apiFetch, withReauth } from '@/api/http'
import { samplePrincipal, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import {
  WorkRejection,
  checkWorkConfirm,
  checkWorkResolve,
  checkWorkStart,
  sampleCheckWork,
  sampleConfirmWorkQueue,
  sampleRefreshWorkReview,
  sampleResolveWork,
  sampleStartWork,
  sampleWork,
  sampleWorkOperation,
  sampleWorkPreview,
  sampleWorkReview,
  sampleWorkSummary,
  type WorkViewer,
} from '@/fixtures/works'
import type { WorkOperation, WorkOperationInput, WorkPreview, WorkReview, WorkSummary, WorkView } from '@/types/works'

/*
 * 作品操作（internal/api/routes_works.go，提交 c836da8 和之后的挂到主包）：提审、撤回提审、挂到主包。7 个接口都要 works.operate，
 * 不接个人访问令牌。
 * 发起、确认排队、定结论要身份确认：服务端先回答不用确认就能判定的拒绝（403 / 404 / 400 / 409），再要身份确认（403
 * reauth_required，什么都没改），请求层弹出、确认后原样重发。真的往网易发在后台做，GET 看进度。
 * 开发服务器上选了示例身份时改用示例数据（`if (import.meta.env.DEV && …)`，生产构建里整段删掉）。
 */

type Options = { signal?: AbortSignal }

const sample = () => import.meta.env.DEV && !usesBackendAuth()
const base = (listingId: number) => `/api/works/${encodeURIComponent(String(listingId))}/operations`
const opPath = (listingId: number, opId: number, action = '') => `${base(listingId)}/${encodeURIComponent(String(opId))}${action ? `/${action}` : ''}`

/** GET …/operations?before=&limit=：作品此刻的样子、能做什么、最近的操作（新的在前）。403 forbidden、404。 */
export async function fetchWork(listingId: number, page: { before?: number; limit?: number } = {}, options: Options = {}): Promise<WorkView> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => rethrow(() => sampleWork(viewer(), listingId, page.before ?? 0, page.limit ?? 20)))
  return apiFetch<WorkView>(base(listingId), { query: { before: page.before, limit: page.limit }, signal: options.signal })
}

/** GET …/operations/{operation_id}：一次操作（后台在发时轮询它）。 */
export async function fetchWorkOperation(listingId: number, opId: number, options: Options = {}): Promise<WorkOperation> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => rethrow(() => sampleWorkOperation(viewer(), listingId, opId)))
  return apiFetch<WorkOperation>(opPath(listingId, opId), { signal: options.signal })
}

/**
 * POST …/operations/preview {kind, note, submission_id, master_item_id, confirm_name, appoint_time}：提审、撤回提审不发任何请求；挂到主包、
 * 上架、预约上架、取消预约、删除作品会读网易（作品列表、
 * 主包、这件作品，慢）。400 bad_kind、bad_note、bad_master、bad_submission；404。
 */
export async function previewWorkOperation(listingId: number, input: WorkOperationInput, options: Options = {}): Promise<WorkPreview> {
  if (import.meta.env.DEV && sample()) {
    // 示例：挂到主包的预览照真的读网易那样慢一些
    if (READS_NETEASE.includes(input.kind)) await new Promise((resolve) => setTimeout(resolve, ATTACH_PREVIEW_MS))
    return sampleResponse(() => rethrow(() => sampleWorkPreview(viewer(), listingId, input)))
  }
  return apiFetch<WorkPreview>(`${base(listingId)}/preview`, { method: 'POST', body: input, signal: options.signal })
}

/** 示例：会读网易的预览（挂到主包、上架、预约上架、取消预约、删除作品、改价）多等这么久（毫秒）。 */
const READS_NETEASE: readonly string[] = ['attach_master', 'online', 'appoint_online', 'cancel_appoint', 'delete', 'change_price']
const ATTACH_PREVIEW_MS = 1400

/**
 * POST …/operations {kind, note?, submission_id?}：发起，回答排队中的操作。要身份确认。
 * 400 bad_kind / bad_note / bad_submission；409 work_blocked（错误体的 reasons 是代号）。
 */
export async function startWorkOperation(listingId: number, input: WorkOperationInput): Promise<WorkOperation> {
  if (import.meta.env.DEV && sample()) {
    return withReauth(() =>
      sampleResponse(() => {
        rethrow(() => checkWorkStart(viewer(), listingId, input))
        sampleRequireStepUp()
        return rethrow(() => sampleStartWork(viewer(), listingId, input))
      }),
    )
  }
  return apiFetch<WorkOperation>(base(listingId), { method: 'POST', body: input })
}

/** POST …/{operation_id}/confirm-queue：确认排队、带 is_check_apply 再发一次。要身份确认。409 bad_state、work_blocked、confirm_too_soon（带 Retry-After）。 */
export async function confirmWorkQueue(listingId: number, opId: number): Promise<WorkOperation> {
  if (import.meta.env.DEV && sample()) {
    return withReauth(() =>
      sampleResponse(() => {
        rethrow(() => checkWorkConfirm(viewer(), listingId, opId))
        sampleRequireStepUp()
        return rethrow(() => sampleConfirmWorkQueue(viewer(), listingId, opId))
      }),
    )
  }
  return apiFetch<WorkOperation>(opPath(listingId, opId, 'confirm-queue'), { method: 'POST' })
}

/** POST …/{operation_id}/check：只读核对（结果不明、等确认排队）。409 bad_state、sender_unavailable、netease_unavailable；502 netease_error。 */
export async function checkWorkOperation(listingId: number, opId: number): Promise<WorkOperation> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => rethrow(() => sampleCheckWork(viewer(), listingId, opId)))
  return apiFetch<WorkOperation>(opPath(listingId, opId, 'check'), { method: 'POST' })
}

/**
 * POST …/{operation_id}/resolve {decision, confirmed_on_netease_web}：定结论（done 生效了 / not_done 没生效）。要身份确认。最近一次核对
 * 看不出来（can.resolve_needs_web）时要带 confirmed_on_netease_web: true；挂到主包少了原有的副包（missing 不空）时要带
 * missing_acknowledged: true（没带 409 missing_unacknowledged，reasons 是少了的作品编号）。400 bad_decision、confirmation_required；409 bad_state、
 * check_required、check_not_effective、check_not_conclusive、resolve_too_soon（带 Retry-After）、check_too_early。
 */
export async function resolveWorkOperation(listingId: number, opId: number, decision: 'done' | 'not_done', confirmedWeb = false, missingAcknowledged = false): Promise<WorkOperation> {
  const body = { decision, ...(confirmedWeb ? { confirmed_on_netease_web: true } : {}), ...(missingAcknowledged ? { missing_acknowledged: true } : {}) }
  if (import.meta.env.DEV && sample()) {
    return withReauth(() =>
      sampleResponse(() => {
        rethrow(() => checkWorkResolve(viewer(), listingId, opId, decision, confirmedWeb, missingAcknowledged))
        sampleRequireStepUp()
        return rethrow(() => sampleResolveWork(viewer(), listingId, opId, decision, confirmedWeb, missingAcknowledged))
      }),
    )
  }
  return apiFetch<WorkOperation>(opPath(listingId, opId, 'resolve'), { method: 'POST', body })
}

/**
 * GET /api/works/{listing_id}/review：作品的审核状态与审核意见（只查库）。items.view、works.operate、组件的负责人能看；意见原文只给
 * works.operate 和负责人（别人 feedback 为 null、feedback_hidden 为真）。403、404。
 */
export async function fetchWorkReview(listingId: number, options: Options = {}): Promise<WorkReview> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => rethrow(() => sampleWorkReview(viewer(), listingId)))
  return apiFetch<WorkReview>(`/api/works/${encodeURIComponent(String(listingId))}/review`, { signal: options.signal })
}

/**
 * POST …/review/refresh：读一次网易（作品列表、这件作品的审核反馈），回同 GET。works.operate，不要身份确认。每件每分钟最多 2 次
 * （429 review_refresh_too_often，带 Retry-After）；409 sender_unavailable、netease_unavailable；502 netease_error。
 */
export async function refreshWorkReview(listingId: number): Promise<WorkReview> {
  if (import.meta.env.DEV && sample()) {
    // 示例：照真的读网易那样慢一些
    await new Promise((resolve) => setTimeout(resolve, ATTACH_PREVIEW_MS))
    return sampleResponse(() => rethrow(() => sampleRefreshWorkReview(viewer(), listingId)))
  }
  return apiFetch<WorkReview>(`/api/works/${encodeURIComponent(String(listingId))}/review/refresh`, { method: 'POST' })
}

// ───────────────────────── 示例数据 ─────────────────────────

/** 示例：提交详情里的 work（已传到网易、看的人有 works.operate 时）；不是示例模式时为 undefined。 */
export function sampleSubmissionWork(listingId: number | null, submissionId: number | null = null): WorkSummary | undefined {
  if (!import.meta.env.DEV || !sample() || listingId === null) return undefined
  return sampleWorkSummary(viewer(), listingId, submissionId)
}

function viewer(): WorkViewer {
  const { permissions, memberId } = sampleViewer()
  const { user } = samplePrincipal()
  return { id: user.id, name: user.display_name, operate: permissions.has('works.operate'), items: permissions.has('items.view'), memberId }
}

function rethrow<T>(run: () => T): T {
  try {
    return run()
  } catch (error) {
    if (error instanceof WorkRejection) {
      const retryAfter = typeof error.extra?.retry_after === 'number' ? error.extra.retry_after : null
      throw new ApiError(error.status, error.code, error.message, retryAfter, { code: error.code, detail: error.message, ...error.extra })
    }
    throw error
  }
}
