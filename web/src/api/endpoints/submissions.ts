import { sampleSubmissionWork } from '@/api/endpoints/works'
import { ApiError, apiFetch, withReauth } from '@/api/http'
import { samplePrincipal, sampleRequireStepUp, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import {
  SAMPLE_UPLOAD_SPEED,
  SLOW_LINK_SPEED,
  SLOW_WINDOW,
  SubmissionRejection,
  actOnSubmission,
  appendChunk,
  checkSendAction,
  completeUpload,
  createSubmission as sampleCreate,
  createUpload,
  deleteCancelled as sampleDeleteCancelled,
  deleteSubmission as sampleDelete,
  deleteSubmissionFile as sampleDeleteFile,
  dropUpload,
  listSubmissions,
  patchSubmission,
  refreshBase as sampleRefreshBase,
  sampleClockNow,
  sampleFileUrl,
  sampleSlowLink,
  sampleUploadOffline,
  setSampleSlowLink,
  setSampleUploadOffline,
  submissionDetail,
  submissionOptions,
  submissionSendAction,
  submissionSendPreview,
  submissionTodos,
  uploadStatus,
  type SendAction,
  type SubmissionViewer,
} from '@/fixtures/submissions'
import type { UploadTransport } from '@/lib/chunked-upload'
import type { PermissionNode } from '@/lib/perm'
import type { Todo } from '@/types/overview'
import type {
  FileRole,
  SendPreview,
  SendResolveInput,
  SubmissionAction,
  SubmissionCreate,
  SubmissionDetail,
  SubmissionListQuery,
  SubmissionOptions,
  SubmissionPage,
  SubmissionPatch,
} from '@/types/submissions'

/*
 * 二期「提交」：每个函数对应 internal/api 里的一个接口（b34 第 7 条；后端交回最终的接口清单后对一遍）。
 *
 * - 看：uploads.view.own 看自己建的，uploads.view.all 或 uploads.review 看全部；看不到的和不存在的一样 404。
 * - 改资料、提交审批、撤回、批准、退回、撤销都带上看到的 revision，对不上 409 revision_conflict。
 * - 批准要身份确认（403 reauth_required，请求层弹出、确认后原样重发）。
 * - 文件走分片上传（lib/chunked-upload.ts），这里给它一个 transport：JSON 的请求和传一片都经过 apiFetch（鉴权、CSRF、
 *   401 去登录页照旧），传一片时请求体是原始字节。
 *
 * 开发服务器上选了示例身份时改用示例数据（src/fixtures/submissions.ts），分支写成 `if (import.meta.env.DEV && …)`，
 * 生产构建里连同示例数据被删掉。
 */

type Options = { signal?: AbortSignal }

const sample = () => import.meta.env.DEV && !usesBackendAuth()
const path = (id: number) => `/api/submissions/${encodeURIComponent(String(id))}`

/** GET /api/submissions：按范围列出，新的在前（before_id 往前翻）。 */
export async function fetchSubmissions(query: SubmissionListQuery, options: Options = {}): Promise<SubmissionPage> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => rethrow(() => listSubmissions(viewer(), query)))
  return apiFetch<SubmissionPage>('/api/submissions', {
    query: { state: query.state, mine: query.mine ? true : undefined, before_id: query.before_id, limit: query.limit },
    signal: options.signal,
  })
}

/** GET /api/submissions/{id}：一份提交（资料、文件、能做的操作、上限、图位）。404 not_found。 */
export async function fetchSubmission(id: number, options: Options = {}): Promise<SubmissionDetail> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => withWork(rethrow(() => submissionDetail(viewer(), id))))
  return apiFetch<SubmissionDetail>(path(id), { signal: options.signal })
}

/** GET /api/submissions/options：建草稿时能选的账号和上架项。 */
export async function fetchSubmissionOptions(options: Options = {}): Promise<SubmissionOptions> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => rethrow(() => submissionOptions(viewer())))
  return apiFetch<SubmissionOptions>('/api/submissions/options', { signal: options.signal })
}

/**
 * POST /api/submissions：建草稿，回答新的提交（详情）。400 bad_listing（上架项不属于这个账号和平台、已从网易作品列表消失）、
 * invalid_input；409 quota_exceeded（自己没结束的提交已有 10 份，detail 写着现在多少、上限多少）；
 * 404 账号或上架项不存在、看不到；409 account_inactive（账号停用）、submission_open（这个上架项已有一份没结束的提交，
 * 错误体里不带那份的编号：重新取 options 看 open_submission_id）。
 */
export async function createSubmission(input: SubmissionCreate): Promise<SubmissionDetail> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => rethrow(() => sampleCreate(viewer(), input)))
  return apiFetch<SubmissionDetail>('/api/submissions', { method: 'POST', body: input })
}

/**
 * PATCH /api/submissions/{id}：改资料（按键合并；更新类的提交里发 null 就是「照网易上的」）。新键只查类型和形状，值合不合规
 * 在提交审批时进 blockers。400 bad_<键名>（bad_item_name、bad_info、bad_sub_type、bad_tags……）、bad_form；
 * 409 revision_conflict（更新类的草稿读到现状后预填过，revision 加了 1）、bad_state；413 form_too_large。
 */
export async function saveSubmissionForm(id: number, patch: SubmissionPatch): Promise<SubmissionDetail> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => rethrow(() => patchSubmission(viewer(), id, patch.revision, patch.form)))
  return apiFetch<SubmissionDetail>(path(id), { method: 'PATCH', body: patch })
}

/**
 * POST /api/submissions/{id}/base/refresh：要求重读网易上的现状（不带请求体；回答是整份详情，base.status 变成 pending，
 * 由后台去读）。看 can.refresh_base。403 forbidden；409 bad_state、bad_kind（新建作品的）；429 refresh_too_soon（带 retry_after：
 * 按提交、按人都限频）。
 */
export async function refreshSubmissionBase(id: number): Promise<SubmissionDetail> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => rethrow(() => sampleRefreshBase(viewer(), id)))
  return apiFetch<SubmissionDetail>(`${path(id)}/base/refresh`, { method: 'POST' })
}

/**
 * POST /api/submissions/{id}/{submit|withdraw|approve|return|cancel} {revision, note?}：回答操作后的提交。
 * 都可能 409 revision_conflict、bad_state。提交审批：409 submission_incomplete（还差的，代号见 blockers）。批准、撤销已批准的
 * 要身份确认（403 reauth_required，请求层弹出、确认后重发）；403 self_approval；批准前核对 409 content_changed、file_missing、
 * file_changed。退回要写意见，以审批人的身份撤销要写原因（看 can.cancel_needs_note）：400 note_required；意见太长 400 bad_note。
 */
export async function submissionAction(id: number, action: SubmissionAction, body: { revision: number; note?: string }): Promise<SubmissionDetail> {
  if (import.meta.env.DEV && sample()) {
    // 批准、撤销已批准的要身份确认（同 routes_submissions.go：先看状态，确认之前什么都不改）
    const run = () =>
      sampleResponse(() => {
        if (action === 'approve' || (action === 'cancel' && rethrow(() => submissionDetail(viewer(), id)).state === 'approved')) sampleRequireStepUp()
        return rethrow(() => actOnSubmission(viewer(), id, action, body.revision, body.note ?? ''))
      })
    return withReauth(run)
  }
  return apiFetch<SubmissionDetail>(`${path(id)}/${action}`, { method: 'POST', body })
}

// ───────────────────────── 发往网易（internal/api/routes_submissions_send.go）─────────────────────────
// 都要 works.operate、不接个人访问令牌；请求体都带 revision。发送、确认写作品、定结论要身份确认：服务端先回答不用确认身份
// 就能判定的拒绝（403、404、409 revision_conflict / bad_state / send_blocked、定结论的 check_required 等），再要身份确认
// （403 reauth_required，请求层弹出、确认后原样重发）。往网易传文件、写作品都在后台做，详情的 send 里看进度。

/** GET …/send/preview：不发任何请求，给出发往网易时要做什么。403 forbidden、404、409 bad_state。 */
export async function fetchSendPreview(id: number, options: Options = {}): Promise<SendPreview> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => rethrow(() => submissionSendPreview(viewer(), id)))
  return apiFetch<SendPreview>(`${path(id)}/send/preview`, { signal: options.signal })
}

type SendBody = { revision: number; pause_before_commit?: boolean; confirmed_same_package?: boolean } | SendResolveInput

/** 示例：先回答不用确认身份的拒绝，要身份确认的再确认，最后做（同 stepUpThen）。 */
function sampleSend(id: number, action: SendAction, body: SendBody, stepUp: boolean): Promise<SubmissionDetail> {
  const resolve = 'decision' in body ? body : undefined
  const pause = 'pause_before_commit' in body ? body.pause_before_commit : undefined
  const confirmedSamePackage = 'confirmed_same_package' in body && body.confirmed_same_package === true
  const run = () =>
    sampleResponse(() => {
      rethrow(() => checkSendAction(viewer(), id, body.revision, action, resolve, confirmedSamePackage))
      if (stepUp) sampleRequireStepUp()
      return withWork(rethrow(() => submissionSendAction(viewer(), id, body.revision, action, { pause, resolve, confirmedSamePackage })))
    })
  return stepUp ? withReauth(run) : run()
}

/**
 * POST …/send {revision, pause_before_commit, confirmed_same_package}：已批准、发送失败的 → 发送中（传文件中）。要身份确认。
 * 409 send_blocked（错误体的 reasons 是代号；package_already_created 带 confirmed_same_package: true 放行）、file_missing / file_changed、
 * send_busy、revision_conflict、bad_state。
 */
export async function startSend(id: number, revision: number, pauseBeforeCommit: boolean, confirmedSamePackage = false): Promise<SubmissionDetail> {
  const body = { revision, pause_before_commit: pauseBeforeCommit, ...(confirmedSamePackage ? { confirmed_same_package: true } : {}) }
  if (import.meta.env.DEV && sample()) return sampleSend(id, 'send', body, true)
  return apiFetch<SubmissionDetail>(`${path(id)}/send`, { method: 'POST', body })
}

/** POST …/send/commit {revision}：待确认 → 写作品中。要身份确认。 */
export async function commitSend(id: number, revision: number): Promise<SubmissionDetail> {
  if (import.meta.env.DEV && sample()) return sampleSend(id, 'commit', { revision }, true)
  return apiFetch<SubmissionDetail>(`${path(id)}/send/commit`, { method: 'POST', body: { revision } })
}

/** POST …/send/cancel {revision}：传文件中、待确认、等确认排队 → 已批准。写作品中 409 bad_state。 */
export async function cancelSend(id: number, revision: number): Promise<SubmissionDetail> {
  if (import.meta.env.DEV && sample()) return sampleSend(id, 'cancel', { revision }, false)
  return apiFetch<SubmissionDetail>(`${path(id)}/send/cancel`, { method: 'POST', body: { revision } })
}

/** POST …/send/check {revision}：结果不明、等确认排队时核对（只读网易）。409 netease_unavailable、502 netease_error。 */
export async function checkSend(id: number, revision: number): Promise<SubmissionDetail> {
  if (import.meta.env.DEV && sample()) return sampleSend(id, 'check', { revision }, false)
  return apiFetch<SubmissionDetail>(`${path(id)}/send/check`, { method: 'POST', body: { revision } })
}

/**
 * POST …/send/resolve {revision, decision, item_id?, confirmed_not_on_netease?}：核对后定结论。要身份确认（先回答别的拒绝）。
 * 409 check_required；再发的条件不够 409（代号同 send.retry.blocked，retry_too_soon 带 Retry-After）；400 confirmation_required、
 * bad_item_id、bad_decision。
 */
export async function resolveSend(id: number, input: SendResolveInput): Promise<SubmissionDetail> {
  if (import.meta.env.DEV && sample()) return sampleSend(id, 'resolve', input, true)
  return apiFetch<SubmissionDetail>(`${path(id)}/send/resolve`, { method: 'POST', body: input })
}

/**
 * DELETE /api/submissions/{id}：删除（只有已撤销的；提交人删自己的，有 uploads.review 的删任何人的），不要身份确认。
 * 404 not_found；403 forbidden；409 not_cancelled（不是已撤销）。
 */
export async function deleteSubmission(id: number): Promise<void> {
  if (import.meta.env.DEV && sample()) {
    await sampleResponse(() => rethrow(() => sampleDelete(viewer(), id)))
    return
  }
  await apiFetch<unknown>(path(id), { method: 'DELETE' })
}

/** 批量删除一次的回答：这次删掉的（按编号）、还剩几份能删的（不为 0 时再调一次）。 */
export type DeletedSubmissions = { deleted: number; ids: number[]; remaining: number }

/**
 * POST /api/submissions/delete-cancelled?mine=：删调用者有权删的已撤销提交。mine 为真（默认）只删自己建的；为假时有
 * uploads.review 的人删全部人的。一次最多 500 份，remaining 不为 0 时再调一次。
 */
export async function deleteCancelledSubmissions(mine: boolean): Promise<DeletedSubmissions> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => rethrow(() => sampleDeleteCancelled(viewer(), mine)))
  return apiFetch<DeletedSubmissions>('/api/submissions/delete-cancelled', { method: 'POST', query: { mine } })
}

/** DELETE /api/submissions/{id}/files/{file_id}：删文件（草稿、已退回时；删详情插图时详情里的引用一起去掉）。回答提交新的 revision。 */
export async function deleteSubmissionFile(id: number, fileId: number): Promise<{ revision: number }> {
  if (import.meta.env.DEV && sample()) return sampleResponse(() => rethrow(() => sampleDeleteFile(viewer(), id, fileId)))
  return apiFetch<{ revision: number }>(`${path(id)}/files/${encodeURIComponent(String(fileId))}`, { method: 'DELETE' })
}

/**
 * 取文件的地址（img、video 直接用；download 时服务端回附件）。服务端按检查时认出的类型回答，禁止当页面执行；
 * 文件已经清掉时 410 file_purged（页面按 purged_at 不显示预览、不给下载）；资源包、视频每人同时最多取 4 个，多的 429
 * download_busy（预览按稍后重试处理），图片不限。
 * 示例数据里是本机的地址（这次传的 blob、原有图片的示意图）；示例里原有的视频没有内容，为空字符串。
 */
export function submissionFileUrl(id: number, fileId: number, options: { download?: boolean } = {}): string {
  if (import.meta.env.DEV && sample()) return sampleFileUrl(id, fileId)
  return `${path(id)}/files/${encodeURIComponent(String(fileId))}/content${options.download ? '?download=1' : ''}`
}

/** 分片上传用的 transport（lib/chunked-upload.ts）。 */
export function uploadTransport(): UploadTransport {
  if (import.meta.env.DEV && sample()) return sampleTransport()
  return {
    json: (url, init) => apiFetch(url, { method: init.method, body: init.body, signal: init.signal }),
    bytes: (url, init) => apiFetch(url, { method: 'PUT', query: { offset: init.offset }, raw: init.body, signal: init.signal }),
  }
}

// ───────────────────────── 示例数据 ─────────────────────────

/**
 * 和服务端的时刻（base.refresh_after 这类）比的「现在」（Unix 秒）：真接口是本机时间；示例数据里是假服务端的时钟（从示例的
 * 那一刻往前走），不然倒计时对不上。
 */
export function serverNowSeconds(): number {
  if (import.meta.env.DEV && sample()) return sampleClockNow()
  return Math.floor(Date.now() / 1000)
}

/** 示例的上传开关（断网、慢线路）；不是示例模式时为 null。 */
export function sampleUploadSwitch(): {
  offline: () => boolean
  setOffline: (value: boolean) => void
  slow: () => boolean
  setSlow: (value: boolean) => void
} | null {
  if (!import.meta.env.DEV || !sample()) return null
  return { offline: sampleUploadOffline, setOffline: setSampleUploadOffline, slow: sampleSlowLink, setSlow: setSampleSlowLink }
}

/** 示例里总览的两种待处理（待审批的提交、被退回的提交）。 */
export function sampleSubmissionTodos(): Todo[] {
  return submissionTodos(viewer())
}

/** 示例：已传到网易的提交带上作品操作的 work（看的人有 works.operate 时；同 routes_submissions.go 的 workSummary）。 */
function withWork(d: SubmissionDetail): SubmissionDetail {
  if (d.state !== 'sent') return d
  const work = sampleSubmissionWork(d.listing_id ?? d.send?.listing_id ?? null, d.id)
  return work ? { ...d, work } : d
}

function viewer(): SubmissionViewer {
  const { permissions, memberId } = sampleViewer()
  return {
    id: samplePrincipal().user.id,
    has: (node) => permissions.has(node as PermissionNode),
    incomeScope: permissions.scope('income.view'),
    memberId,
  }
}

function toApiError(error: unknown): unknown {
  if (error instanceof SubmissionRejection) {
    // 429 带 retry_after（示例的重读限频）：同真接口，交给 ApiError.retryAfter
    const retryAfter = typeof error.extra?.retry_after === 'number' ? error.extra.retry_after : null
    return new ApiError(error.status, error.code, error.message, retryAfter, { code: error.code, detail: error.message, ...error.extra })
  }
  return error
}

function rethrow<T>(run: () => T): T {
  try {
    return run()
  } catch (error) {
    throw toApiError(error)
  }
}

const networkDown = () => new ApiError(0, 'network_error', '无法连接服务器，请检查网络后重试')

function wait(ms: number, signal?: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal?.aborted) {
      reject(signal.reason)
      return
    }
    const timer = setTimeout(resolve, ms)
    signal?.addEventListener(
      'abort',
      () => {
        clearTimeout(timer)
        reject(signal.reason)
      },
      { once: true },
    )
  })
}

/** 示例的上传：传一片按 SAMPLE_UPLOAD_SPEED 花时间，断网时连不上。 */
/** 示例的上传接口：按地址分给 fixtures 里假的服务端。 */
async function sampleRoute(url: string, method: string, body: unknown): Promise<unknown> {
  const create = /^\/api\/submissions\/(\d+)\/uploads$/.exec(url)
  if (create && method === 'POST') {
    return sampleResponse(() => rethrow(() => createUpload(viewer(), Number(create[1]), body as { role: FileRole; slot?: number; name: string; size: number })))
  }
  const complete = /^\/api\/uploads\/([^/]+)\/complete$/.exec(url)
  if (complete?.[1] && method === 'POST') {
    const id = decodeURIComponent(complete[1])
    await wait(400)
    try {
      return await completeUpload(viewer(), id)
    } catch (error) {
      throw toApiError(error)
    }
  }
  const session = /^\/api\/uploads\/([^/]+)$/.exec(url)
  if (session?.[1]) {
    const id = decodeURIComponent(session[1])
    if (method === 'GET') {
      if (sampleUploadOffline()) throw networkDown()
      return sampleResponse(() => rethrow(() => uploadStatus(viewer(), id)))
    }
    if (method === 'DELETE') return sampleResponse(() => rethrow(() => dropUpload(viewer(), id)))
  }
  throw new ApiError(404, 'not_found', '接口不存在')
}

function sampleTransport(): UploadTransport {
  return {
    json: async <T,>(url: string, init: { method: 'GET' | 'POST' | 'DELETE'; body?: unknown; signal?: AbortSignal }) => (await sampleRoute(url, init.method, init.body)) as T,
    bytes: async <T,>(url: string, init: { offset: number; body: Blob; signal?: AbortSignal }) => {
      const id = decodeURIComponent(url.replace(/^\/api\/uploads\//, ''))
      if (sampleUploadOffline()) {
        await wait(300, init.signal)
        throw networkDown()
      }
      if (sampleSlowLink()) {
        // 慢线路：照平台的最低速率规则，不够就 10 秒后断开、这一片不收
        const seconds = init.body.size / SLOW_LINK_SPEED
        const tooSlow = init.body.size >= SLOW_WINDOW.bytes ? SLOW_LINK_SPEED < SLOW_WINDOW.bytes / SLOW_WINDOW.seconds : seconds > SLOW_WINDOW.seconds
        if (tooSlow) {
          await wait(SLOW_WINDOW.seconds * 1000, init.signal)
          throw new ApiError(400, 'upload_interrupted', '这一片太久没收到数据，已断开，请从原来的偏移重发')
        }
        await wait(seconds * 1000, init.signal)
        return rethrow(() => appendChunk(viewer(), id, init.offset, init.body)) as T
      }
      await wait((init.body.size / SAMPLE_UPLOAD_SPEED) * 1000, init.signal)
      if (sampleUploadOffline()) throw networkDown()
      return rethrow(() => appendChunk(viewer(), id, init.offset, init.body)) as T
    },
  }
}
