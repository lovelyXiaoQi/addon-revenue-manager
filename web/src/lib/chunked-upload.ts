/*
 * 分片上传（二期「提交」的文件）：建会话 → 按服务端建议的分片大小一片一片顺序传 → 结束（服务端核对大小、算 SHA-256、做进门检查）。
 * 不依赖 React，node --test 直接测（假的 fetch）。接口见 internal/submissions（b34 第 7 条）：
 *
 *   POST   /api/submissions/{id}/uploads   {role, slot?, name, size} → 会话 {upload_id, received, chunk_size, max_chunk_size, …}
 *   GET    /api/uploads/{upload_id}         → 会话（received 是服务端已经收到的字节数）
 *   PUT    /api/uploads/{upload_id}?offset=N   一片，原始字节（application/octet-stream）→ {received, size}
 *   POST   /api/uploads/{upload_id}/complete   → 文件对象（带 submission_revision）；不合格 422 file_rejected
 *   DELETE /api/uploads/{upload_id}            放弃 → {ok: true}
 *
 * 出错时：
 * - 409 upload_offset（偏移不对）：用错误体里的 received 接着传；409 upload_incomplete（结束时还没传完）同样从 received 续；
 * - 429 upload_busy（这个人已经有一片在传、全站满了、有别人在等而他刚传完一片、连续传满 10 分钟而有别人在等）：按
 *   retry_after（3 秒到 60 秒）等了再发同一片，不算失败、不用重试次数；等的时候交出服务端的原话（wait.detail）；
 * - 传一片时网络错误、5xx、400 upload_interrupted（平台的最低速率：每 10 秒要收满 320 KiB，一片本身小于 320 KiB 时 10 秒内
 *   收完这一片；不够就断开、这一片不收）：不停下等人点——下一片减半，先 GET 问平台已经收到多少，等一会儿从那个偏移接着传。
 *   同一个偏移上连续 MAX_STUCK 次没有进展、片也已经缩到最小时才停在「已中断」（interrupted），说明里写清是线路太慢（带现在的
 *   速率）还是网络不通；继续（resume）时同样先 GET 问服务端已经收到多少；
 * - 分片大小自适应（ChunkSizer）：从服务端建议的大小起步；被断开、或这一片的实测速率低于这个大小要的速率的 1.5 倍时减半，
 *   最小 64 KiB；连着 4 片成功、实测速率够两倍大的片要的 2 倍时加倍，最大回到建议的大小；
 * - 建会话、问进度、结束时网络错误、5xx：按 backoff 退避重试，用完了停在「已中断」；
 * - 422 file_rejected、checksum_mismatch：服务端说的原因原样交出去；410 upload_expired、404（会话过期、被收走）、
 *   409 upload_lost（临时文件丢了）和别的 4xx：失败，要重新选文件。
 * 取消时打断正在发的请求，再 DELETE 会话（失败也不管：会话 24 小时后会被收走）。
 *
 * 不在浏览器里算整个文件的 SHA-256（200 MiB 的包吃内存），由服务端边收边算。会话编号不落本地存储：页面刷新后不续传。
 */

export type UploadRole = 'package' | 'image' | 'video' | 'video_cover' | 'proof' | 'detail_image' | 'pc_image'

/**
 * 请求失败的样子（api/http 的 ApiError 就是这个形状）：状态码（网络不通时 0）、代号、给人看的说明、要等多少秒（429）、
 * 整个错误体（409 upload_offset 的 received 从这里取）。
 */
export type HttpFailure = {
  status: number
  code: string
  message: string
  retryAfter: number | null
  body: Readonly<Record<string, unknown>> | null
}

/** 认出一个请求失败；不是这种形状（比如请求被打断的 AbortError）时为 null。 */
export function asHttpFailure(error: unknown): HttpFailure | null {
  if (typeof error !== 'object' || error === null) return null
  const e = error as Partial<HttpFailure>
  if (typeof e.status !== 'number' || typeof e.code !== 'string') return null
  return {
    status: e.status,
    code: e.code,
    message: typeof e.message === 'string' ? e.message : '',
    retryAfter: typeof e.retryAfter === 'number' ? e.retryAfter : null,
    body: e.body && typeof e.body === 'object' ? e.body : null,
  }
}

/**
 * 发请求的那一层。应用里接 api/http（鉴权、CSRF、401 去登录页都照 apiFetch），测试里用 fetchTransport 接假的 fetch。
 * 失败时抛 HttpFailure 形状的错误；请求被打断时抛 signal 的原因（AbortError）。
 */
export type UploadTransport = {
  json<T>(path: string, init: { method: 'GET' | 'POST' | 'DELETE'; body?: unknown; signal?: AbortSignal }): Promise<T>
  /** 传一片：PUT 原始字节，?offset=N。 */
  bytes<T>(path: string, init: { offset: number; body: Blob; signal?: AbortSignal }): Promise<T>
}

class UploadHttpError extends Error implements HttpFailure {
  readonly status: number
  readonly code: string
  readonly retryAfter: number | null
  readonly body: Readonly<Record<string, unknown>> | null

  constructor(status: number, code: string, message: string, retryAfter: number | null, body: Readonly<Record<string, unknown>> | null) {
    super(message)
    this.name = 'UploadHttpError'
    this.status = status
    this.code = code
    this.retryAfter = retryAfter
    this.body = body
  }
}

async function readFailure(response: Response): Promise<UploadHttpError> {
  const header = response.headers.get('Retry-After')
  let retryAfter = header !== null && /^\d{1,6}$/.test(header.trim()) ? Number(header.trim()) : null
  let code = 'http_error'
  let detail = response.status >= 500 ? `服务器出错了，请稍后再试（${response.status}）` : `请求失败（${response.status}）`
  let body: Record<string, unknown> | null = null
  try {
    const payload: unknown = await response.json()
    if (payload && typeof payload === 'object') {
      body = payload as Record<string, unknown>
      if (typeof body.code === 'string') code = body.code
      if (typeof body.detail === 'string' && body.detail) detail = body.detail
      if (typeof body.retry_after === 'number' && Number.isSafeInteger(body.retry_after) && body.retry_after >= 0) retryAfter = body.retry_after
    }
  } catch {
    // 不是 JSON：用通用说明
  }
  return new UploadHttpError(response.status, code, detail, retryAfter, body)
}

/**
 * 用一个 fetch 实现的 transport：同源 Cookie、写请求带 X-CSRF-Token；传一片时请求体是原始字节（不当 JSON）。
 * 只处理到「成功就解析、失败就抛」为止，不做 401 跳转、令牌刷新（应用里用 api/http 那一版）。
 */
export function fetchTransport(options: { fetch: typeof fetch; csrfToken: () => string | null }): UploadTransport {
  const send = async <T>(path: string, init: RequestInit & { method: string }, signal?: AbortSignal): Promise<T> => {
    const headers = new Headers(init.headers)
    headers.set('Accept', 'application/json')
    const token = options.csrfToken()
    if (init.method !== 'GET' && token) headers.set('X-CSRF-Token', token)
    let response: Response
    try {
      response = await options.fetch(path, { ...init, headers, credentials: 'same-origin', signal })
    } catch (error) {
      if (signal?.aborted) throw error
      throw new UploadHttpError(0, 'network_error', '无法连接服务器，请检查网络后重试', null, null)
    }
    if (!response.ok) throw await readFailure(response)
    if (response.status === 204) return undefined as T
    return (await response.json()) as T
  }
  return {
    json: (path, init) => {
      const headers: Record<string, string> = {}
      let body: string | undefined
      if (init.body !== undefined) {
        headers['Content-Type'] = 'application/json'
        body = JSON.stringify(init.body)
      }
      return send(path, { method: init.method, headers, body }, init.signal)
    },
    bytes: (path, init) =>
      send(`${path}?offset=${init.offset}`, { method: 'PUT', headers: { 'Content-Type': 'application/octet-stream' }, body: init.body }, init.signal),
  }
}

// ───────────────────────── 一个文件 ─────────────────────────

/** 一个上传会话（建会话、问进度的回答）。 */
export type UploadSession = {
  upload_id: string
  submission_id: number
  role: UploadRole
  slot: number | null
  name: string
  /** 声明的大小。 */
  size: number
  /** 服务端已经收到的字节数：下一片的 offset。 */
  received: number
  expires_at: number
  /** 建议的分片大小、一片最多多少。 */
  chunk_size: number
  max_chunk_size: number
}
/** 传完一片的回答。 */
export type ChunkReceipt = { received: number; size: number }

/**
 * 进行到哪一步：
 * creating 建会话；sending 传分片；waiting 在等（服务端忙、网络出错后的退避）；completing 等服务端核对、检查；
 * interrupted 网络一直不通，停下等人点「继续」；done 完成；rejected 服务端检查不合格；failed 别的失败；cancelled 取消了。
 */
export type UploadPhase = 'creating' | 'sending' | 'waiting' | 'completing' | 'interrupted' | 'done' | 'rejected' | 'failed' | 'cancelled'

export type UploadSnapshot = {
  phase: UploadPhase
  /** 服务端已经收到的字节数。 */
  sent: number
  total: number
  /** 最近一段时间的速度；还算不出来时为 null。 */
  bytesPerSecond: number | null
  /** 照最近的速度还要多少秒；算不出来时为 null。 */
  secondsLeft: number | null
  /** 现在的分片大小（字节）。 */
  chunkSize: number
  /** 线路较慢：分片已经比服务端建议的小（被断开、或实测速率不够之后缩的）。 */
  slow: boolean
  /**
   * waiting：在等什么（busy 服务端忙；retry 网络出错后重试第几次；resume 一片被断开或网络出错之后，问过平台收到多少、等一会儿
   * 从那里接着传，attempt 是这个偏移上第几次没有进展）、等到什么时刻（now() 的毫秒）、说明（busy 时是 429 的原话，如「你已
   * 连续上传 10 分钟，有别人在等，1 分钟后继续」；resume 时是「这一片被断开」「网络出错」；没有时为空串）。
   */
  wait: { reason: 'busy' | 'retry' | 'resume'; until: number; attempt: number; detail: string } | null
  /** interrupted、rejected、failed：说明（rejected 是服务端的原话）。 */
  message: string | null
  /** failed、rejected：错误代号。 */
  code: string | null
}

export type UploadOutcome<F> =
  | { kind: 'done'; file: F }
  | { kind: 'rejected'; message: string }
  | { kind: 'interrupted'; message: string }
  | { kind: 'failed'; code: string; message: string }
  | { kind: 'cancelled' }

export type UploadOptions = {
  transport: UploadTransport
  submissionId: number
  role: UploadRole
  /** 宣传图、电脑版宣传图的图位编号；别的位置不传。 */
  slot?: number | null
  file: Blob
  /** 文件名（只给服务端显示用）。 */
  name: string
  onChange?: (snapshot: UploadSnapshot) => void
  /** 网络出错时每次重试前等多久（毫秒）；次数用完停在「已中断」。 */
  backoff?: readonly number[]
  /** 等一会儿（测试里换成立即返回的）。被打断时 reject。 */
  sleep?: (ms: number, signal: AbortSignal) => Promise<void>
  /** 现在（毫秒），算速度用。 */
  now?: () => number
}

export const DEFAULT_BACKOFF: readonly number[] = [1000, 2000, 4000, 8000]
/** 服务端没说 retry_after 时，upload_busy 等多久。 */
export const BUSY_WAIT_MS = 3000
/** 分片大小：服务端建议的，夹在这个范围里（服务端上限 4 MiB）。 */
export const MIN_CHUNK = 64 << 10
export const MAX_CHUNK = 4 << 20
export const DEFAULT_CHUNK = 2 << 20
/** 速度按最近这么久算。 */
const SPEED_WINDOW_MS = 15_000
/** 连着这么多次偏移不对就当成出了问题（正常一两次就对上了）。 */
const MAX_OFFSET_JUMPS = 8
/** 同一个偏移上连着这么多次没有进展（片也已经最小）就停下。 */
export const MAX_STUCK = 8
/** 一片被断开之后等多久再接着传（毫秒）：断开本身已经等了 10 秒，不用再退避。 */
export const RESUME_WAIT_MS = 1000

/**
 * 平台对传一片的最低速率（internal/submissions/limits.go）：每 WINDOW_SECONDS 秒要收满 WINDOW_BYTES；一片本身小于
 * WINDOW_BYTES 时，WINDOW_SECONDS 秒内收完这一片就行。
 */
export const WINDOW_BYTES = 320 << 10
export const WINDOW_SECONDS = 10
/** 实测速率要有这么多倍的余量才不缩；加倍要够大一倍的片要的 GROW_HEADROOM 倍、并且连着 GROW_AFTER 片成功。 */
export const SAFETY = 1.5
export const GROW_HEADROOM = 2
export const GROW_AFTER = 4
/** 实测速率按最近这么多片算。 */
const RATE_SAMPLES = 3

export const INTERRUPTED_MESSAGE = '网络中断'
const EXPIRED_MESSAGE = '上传会话已失效，请重新选择文件'

/** 分片大小：服务端建议的，不超过它说的一片上限（没说时 4 MiB），不小于 64 KiB；看不懂的用 2 MiB。 */
export function clampChunk(size: unknown, max: unknown = MAX_CHUNK): number {
  const ceiling = typeof max === 'number' && Number.isFinite(max) && max >= MIN_CHUNK ? Math.min(Math.floor(max), MAX_CHUNK) : MAX_CHUNK
  if (typeof size !== 'number' || !Number.isFinite(size) || size <= 0) return Math.min(DEFAULT_CHUNK, ceiling)
  return Math.min(ceiling, Math.max(MIN_CHUNK, Math.floor(size)))
}

/** 网络不通、服务端 5xx、这一片没传完（400 upload_interrupted）：过一会儿再试可能就好了。 */
function transient(f: HttpFailure): boolean {
  return f.status === 0 || f.status >= 500 || f.code === 'upload_interrupted'
}

/** 一片大小 size 的字节，平台要的最低速率（字节 / 秒）。 */
export function requiredRate(size: number): number {
  return Math.min(size, WINDOW_BYTES) / WINDOW_SECONDS
}

/** 速率的写法：「4.2 KB/s」「1.3 MB/s」。 */
export function rateText(bytesPerSecond: number): string {
  if (bytesPerSecond >= 1 << 20) return `${(bytesPerSecond / (1 << 20)).toFixed(1)} MB/s`
  return `${(bytesPerSecond / 1024).toFixed(1)} KB/s`
}

/**
 * 分片大小自适应：从 ceiling（服务端建议的大小，不超过它说的一片上限）起步。
 * - 一片失败（被断开、网络出错、5xx）：下一片减半（从这一片实际的大小减），最小 MIN_CHUNK；
 * - 一片成功但实测速率（最近 RATE_SAMPLES 片的「字节数 ÷ 耗时」）不到这个大小要的速率的 SAFETY 倍：同样减半；
 * - 连着 GROW_AFTER 片成功、实测速率够大一倍的片要的 GROW_HEADROOM 倍：加倍，最大回到 ceiling。
 */
export class ChunkSizer {
  readonly ceiling: number
  size: number
  private streak = 0
  private samples: { bytes: number; ms: number }[] = []

  constructor(ceiling: number) {
    this.ceiling = Math.max(MIN_CHUNK, ceiling)
    this.size = this.ceiling
  }

  /** 最近几片的实测速率（字节 / 秒）；还没有时为 null。 */
  get rate(): number | null {
    const bytes = this.samples.reduce((n, x) => n + x.bytes, 0)
    const ms = this.samples.reduce((n, x) => n + x.ms, 0)
    return this.samples.length > 0 && ms > 0 ? (bytes * 1000) / ms : null
  }

  /** 比建议的小：线路较慢。 */
  get slow(): boolean {
    return this.size < this.ceiling
  }

  /** 一片传完：bytes 字节用了 ms 毫秒。 */
  success(bytes: number, ms: number): void {
    if (bytes > 0 && ms > 0) {
      this.samples.push({ bytes, ms })
      if (this.samples.length > RATE_SAMPLES) this.samples.shift()
    }
    const rate = this.rate
    if (rate !== null && rate < SAFETY * requiredRate(this.size)) {
      this.shrink()
      return
    }
    this.streak++
    const bigger = Math.min(this.ceiling, this.size * 2)
    if (this.streak >= GROW_AFTER && bigger > this.size && rate !== null && rate >= GROW_HEADROOM * requiredRate(bigger)) {
      this.size = bigger
      this.streak = 0
    }
  }

  /** 一片没传上（sent 是这一片实际的大小：文件末尾的一片可能比现在的片小，从它减半）。 */
  failure(sent = this.size): void {
    this.shrink(Math.min(this.size, sent))
  }

  private shrink(from = this.size) {
    this.size = Math.max(MIN_CHUNK, Math.floor(from / 2))
    this.streak = 0
  }
}

function defaultSleep(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    if (signal.aborted) {
      reject(signal.reason)
      return
    }
    const timer = setTimeout(resolve, ms)
    signal.addEventListener(
      'abort',
      () => {
        clearTimeout(timer)
        reject(signal.reason)
      },
      { once: true },
    )
  })
}

/** 重试次数用完、或线路太慢传不动：停在「已中断」（message 是说明）。 */
class Interrupted extends Error {}

/**
 * 一个文件的分片上传。start() 从头开始；停在 interrupted 之后 resume() 接着传（先问服务端收到了多少）；cancel() 取消。
 * 同一时间只能跑一个 start / resume。F 是结束时服务端回答的文件对象。
 */
export class ChunkedUpload<F = unknown> {
  private readonly o: Required<Omit<UploadOptions, 'slot' | 'onChange'>> & Pick<UploadOptions, 'slot' | 'onChange'>
  private id: string | null = null
  private sizer = new ChunkSizer(DEFAULT_CHUNK)
  private state: UploadSnapshot
  private controller: AbortController | null = null
  private cancelled = false
  private samples: { at: number; sent: number }[] = []

  constructor(options: UploadOptions) {
    this.o = {
      backoff: DEFAULT_BACKOFF,
      sleep: defaultSleep,
      now: () => Date.now(),
      ...options,
    }
    this.state = {
      phase: 'creating',
      sent: 0,
      total: options.file.size,
      bytesPerSecond: null,
      secondsLeft: null,
      chunkSize: DEFAULT_CHUNK,
      slow: false,
      wait: null,
      message: null,
      code: null,
    }
  }

  get snapshot(): UploadSnapshot {
    return this.state
  }

  /** 服务端的会话编号（建了之后才有）。 */
  get uploadId(): string | null {
    return this.id
  }

  start(): Promise<UploadOutcome<F>> {
    return this.run(false)
  }

  /** 停在 interrupted 之后接着传：先问服务端已经收到多少。 */
  resume(): Promise<UploadOutcome<F>> {
    return this.run(true)
  }

  /** 取消：打断正在发的请求，DELETE 会话。 */
  async cancel(): Promise<void> {
    if (this.cancelled) return
    this.cancelled = true
    this.controller?.abort()
    const id = this.id
    this.id = null
    this.set({ phase: 'cancelled', wait: null, bytesPerSecond: null, secondsLeft: null })
    if (id === null) return
    try {
      await this.o.transport.json(uploadPath(id), { method: 'DELETE' })
    } catch {
      // 会话 24 小时后会被收走
    }
  }

  private set(change: Partial<UploadSnapshot>) {
    this.state = { ...this.state, ...change }
    this.o.onChange?.(this.state)
  }

  private async run(resuming: boolean): Promise<UploadOutcome<F>> {
    if (this.controller) throw new Error('这个上传正在进行')
    if (this.cancelled) return { kind: 'cancelled' }
    const controller = new AbortController()
    this.controller = controller
    this.samples = []
    this.set({ message: null, code: null, wait: null })
    try {
      const file = await this.drive(resuming, controller.signal)
      this.set({ phase: 'done', sent: this.state.total, wait: null, secondsLeft: 0 })
      return { kind: 'done', file }
    } catch (error) {
      if (this.cancelled) return { kind: 'cancelled' }
      if (error instanceof Interrupted) {
        const message = error.message || INTERRUPTED_MESSAGE
        const code = message === INTERRUPTED_MESSAGE ? 'network_error' : 'link_too_slow'
        this.set({ phase: 'interrupted', wait: null, bytesPerSecond: null, secondsLeft: null, message, code })
        return { kind: 'interrupted', message }
      }
      const f = asHttpFailure(error)
      // 会话到此为止（不合格的临时文件服务端已经删了；过期、找不到的也没了）：再传要重新建
      this.id = null
      const done = { wait: null, bytesPerSecond: null, secondsLeft: null }
      if (f && f.status === 422 && (f.code === 'file_rejected' || f.code === 'checksum_mismatch')) {
        this.set({ ...done, phase: 'rejected', message: f.message, code: f.code })
        return { kind: 'rejected', message: f.message }
      }
      const code = f?.code ?? 'upload_error'
      const message = f?.status === 404 ? EXPIRED_MESSAGE : f?.message || '上传失败'
      // 410 upload_expired、409 upload_lost 用服务端的说明（都是「请重新上传」）
      this.set({ ...done, phase: 'failed', message, code })
      return { kind: 'failed', code, message }
    } finally {
      this.controller = null
    }
  }

  private async drive(resuming: boolean, signal: AbortSignal): Promise<F> {
    const { transport, file } = this.o
    const total = file.size
    if (this.id === null) {
      this.set({ phase: 'creating' })
      const body: Record<string, unknown> = { role: this.o.role, name: this.o.name, size: total }
      if (this.o.slot !== undefined && this.o.slot !== null) body.slot = this.o.slot
      const session = await this.retrying(
        () => transport.json<UploadSession>(`/api/submissions/${this.o.submissionId}/uploads`, { method: 'POST', body, signal }),
        signal,
      )
      this.id = session.upload_id
      this.sizer = new ChunkSizer(clampChunk(session.chunk_size, session.max_chunk_size))
      this.set({ chunkSize: this.sizer.size, slow: false })
      this.jump(validReceived(session.received, total))
    } else if (resuming) {
      this.set({ phase: 'sending' })
      const id = this.id
      const status = await this.retrying(() => transport.json<UploadSession>(uploadPath(id), { method: 'GET', signal }), signal)
      this.jump(validReceived(status.received, total))
    }
    const id = this.id
    let jumps = 0
    // 同一个偏移上连着几次没有进展（一片被断开、网络出错之后问过平台，还在原地）
    let stuck = 0
    for (;;) {
      while (this.state.sent < total) {
        const offset = this.state.sent
        const piece = file.slice(offset, Math.min(offset + this.sizer.size, total))
        this.set({ phase: 'sending', wait: null })
        let began = this.o.now()
        try {
          const r = await this.retrying(
            () => {
              began = this.o.now()
              return transport.bytes<ChunkReceipt>(uploadPath(id), { offset, body: piece, signal })
            },
            signal,
            false,
          )
          this.sizer.success(piece.size, this.o.now() - began)
          this.set({ chunkSize: this.sizer.size, slow: this.sizer.slow })
          this.advance(validReceived(r.received, total))
          jumps = 0
          stuck = 0
        } catch (error) {
          const received = offsetOf(error, 'upload_offset')
          if (received !== null) {
            if (++jumps > MAX_OFFSET_JUMPS) throw error
            this.jump(validReceived(received, total))
            continue
          }
          const f = asHttpFailure(error)
          if (signal.aborted || !f || !transient(f)) throw error
          // 被断开、网络出错：片减半，问平台收到了多少，从那里接着传（不停下等人点）
          this.sizer.failure(piece.size)
          this.set({ chunkSize: this.sizer.size, slow: this.sizer.slow })
          const status = await this.retrying(() => transport.json<UploadSession>(uploadPath(id), { method: 'GET', signal }), signal)
          const got = validReceived(status.received, total)
          stuck = got > offset ? 0 : stuck + 1
          this.resync(got)
          if (stuck >= MAX_STUCK && this.sizer.size <= MIN_CHUNK) throw new Interrupted(this.stalledMessage(f))
          const cut = f.code === 'upload_interrupted'
          const ms = cut || stuck === 0 ? RESUME_WAIT_MS : (this.o.backoff[Math.min(stuck, this.o.backoff.length) - 1] ?? RESUME_WAIT_MS)
          await this.pause({ reason: 'resume', until: this.o.now() + ms, attempt: stuck, detail: cut ? '这一片被断开' : '网络出错' }, ms, signal, 'sending')
        }
      }
      this.set({ phase: 'completing', wait: null, secondsLeft: 0 })
      try {
        return await this.retrying(() => transport.json<F>(`${uploadPath(id)}/complete`, { method: 'POST', signal }), signal)
      } catch (error) {
        const received = offsetOf(error, 'upload_incomplete')
        if (received === null || ++jumps > MAX_OFFSET_JUMPS) throw error
        this.jump(validReceived(received, total))
      }
    }
  }

  /** 停下来时的说明：一片一片被断开的是线路太慢（带现在的速率），别的是网络中断。 */
  private stalledMessage(last: HttpFailure): string {
    if (last.code !== 'upload_interrupted') return INTERRUPTED_MESSAGE
    const rate = this.sizer.rate ?? this.state.bytesPerSecond
    const now = rate !== null && rate > 0 ? `约 ${rateText(rate)}` : `不到 ${rateText(requiredRate(MIN_CHUNK))}`
    return `线路太慢：平台要求每片 ${WINDOW_SECONDS} 秒内传完，现在的速率${now}`
  }

  /**
   * 发一个请求：网络错误、5xx 退避重试（用完了 Interrupted；retryTransient 为假时不重试、原样抛出，由调用方处理）；
   * 429 upload_busy 按 retry_after 等了再发（排在别人后面 3 秒、连续传满 10 分钟而有人在等时最多 60 秒），不算失败、
   * 不用重试次数，等多少次都行（取消能打断）。
   */
  private async retrying<T>(attempt: () => Promise<T>, signal: AbortSignal, retryTransient = true): Promise<T> {
    let failures = 0
    // 等完回到原来那一步（建会话、传分片、结束），不让页面在重发的这段还显示倒计时
    const phase = this.state.phase
    for (;;) {
      try {
        const result = await attempt()
        return result
      } catch (error) {
        if (signal.aborted) throw error
        const f = asHttpFailure(error)
        if (!f) throw error
        if (f.status === 429 && f.code === 'upload_busy') {
          const ms = f.retryAfter !== null ? Math.max(1, f.retryAfter) * 1000 : BUSY_WAIT_MS
          await this.pause({ reason: 'busy', until: this.o.now() + ms, attempt: 0, detail: f.message }, ms, signal, phase)
          continue
        }
        if (!transient(f) || !retryTransient) throw error
        failures++
        const ms = this.o.backoff[failures - 1]
        if (ms === undefined) throw new Interrupted(f.message)
        await this.pause({ reason: 'retry', until: this.o.now() + ms, attempt: failures, detail: f.message }, ms, signal, phase)
      }
    }
  }

  /** 停下来等，等完回到 resume 那一步：等的这段不算进速度（速度从等完重新算）。 */
  private async pause(wait: NonNullable<UploadSnapshot['wait']>, ms: number, signal: AbortSignal, resume: UploadPhase) {
    this.set({ phase: 'waiting', wait })
    await this.o.sleep(ms, signal)
    this.samples = [{ at: this.o.now(), sent: this.state.sent }]
    this.set({ phase: resume, wait: null })
  }

  /** 传完一片：记下进度和速度。 */
  private advance(sent: number) {
    const at = this.o.now()
    this.samples.push({ at, sent })
    while (this.samples.length > 2 && at - (this.samples[0]?.at ?? at) > SPEED_WINDOW_MS) this.samples.shift()
    const first = this.samples[0]
    let speed: number | null = null
    if (first && this.samples.length >= 2 && at > first.at && sent > first.sent) speed = ((sent - first.sent) * 1000) / (at - first.at)
    this.set({ sent, bytesPerSecond: speed, secondsLeft: speed ? Math.ceil((this.state.total - sent) / speed) : null })
  }

  /** 进度跳到服务端说的位置（建会话、继续、偏移不对）：速度从这里重新算。 */
  private jump(sent: number) {
    this.samples = [{ at: this.o.now(), sent }]
    this.set({ sent, bytesPerSecond: null, secondsLeft: null })
  }

  /**
   * 被断开之后问到的平台的位置：往前走了的记进进度（速度照旧按收到的字节和时间算）；往回退了（不该有）时同 jump。
   */
  private resync(sent: number) {
    if (sent < this.state.sent) this.jump(sent)
    else if (sent > this.state.sent) this.advance(sent)
  }
}

function uploadPath(id: string): string {
  return `/api/uploads/${encodeURIComponent(id)}`
}

/** 服务端说的已收到字节数：不在 0..total 之间的当成 0（从头传，服务端会用 409 纠正）。 */
function validReceived(value: unknown, total: number): number {
  return typeof value === 'number' && Number.isSafeInteger(value) && value >= 0 && value <= total ? value : 0
}

/** 409 upload_offset / upload_incomplete 带的 received；不是这种错误时为 null。 */
function offsetOf(error: unknown, code: string): number | null {
  const f = asHttpFailure(error)
  if (!f || f.status !== 409 || f.code !== code) return null
  const received = f.body?.received
  return typeof received === 'number' ? received : null
}
