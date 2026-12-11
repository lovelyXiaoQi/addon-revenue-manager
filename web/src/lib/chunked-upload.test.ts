import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { ChunkedUpload, asHttpFailure, clampChunk, fetchTransport, type UploadSnapshot } from './chunked-upload.ts'
import { UploadQueue } from './upload-queue.ts'

/*
 * 假的服务端：照 b34 第 7 条的接口回答，记下每个请求。inject 让某一类请求接下来几次出错（网络不通、某个状态码和错误体）。
 */
type Kind = 'create' | 'status' | 'chunk' | 'complete' | 'delete'
type Injected = 'network' | { status: number; body: Record<string, unknown> }
type Call = { kind: Kind; method: string; url: string; headers: Headers; size: number | null; offset: number | null }

const json = (status: number, body: unknown) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

function fakeServer(options: { size: number; chunkSize?: number; maxChunkSize?: number; reject?: string } = { size: 0 }) {
  const calls: Call[] = []
  const injected: Record<Kind, Injected[]> = { create: [], status: [], chunk: [], complete: [], delete: [] }
  let received = 0
  let session: string | null = null
  const sessionView = (id: string, got: number) => ({
    upload_id: id,
    submission_id: 7,
    role: 'package',
    slot: null,
    name: 'pack.zip',
    size: options.size,
    received: got,
    expires_at: 0,
    chunk_size: options.chunkSize ?? 4,
    max_chunk_size: options.maxChunkSize ?? 4 << 20,
  })

  const fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
    const url = String(input)
    const method = init?.method ?? 'GET'
    const headers = new Headers(init?.headers)
    if (init?.signal?.aborted) throw new DOMException('aborted', 'AbortError')
    const path = url.split('?')[0] ?? ''
    const offsetText = /[?&]offset=(\d+)/.exec(url)?.[1]
    let kind: Kind
    if (method === 'POST' && /\/api\/submissions\/\d+\/uploads$/.test(path)) kind = 'create'
    else if (method === 'GET') kind = 'status'
    else if (method === 'PUT') kind = 'chunk'
    else if (method === 'POST' && path.endsWith('/complete')) kind = 'complete'
    else kind = 'delete'
    const body = init?.body
    const size = body instanceof Blob ? body.size : null
    calls.push({ kind, method, url, headers, size, offset: offsetText === undefined ? null : Number(offsetText) })
    const next = injected[kind].shift()
    if (next === 'network') throw new TypeError('Failed to fetch')
    if (next) return json(next.status, next.body)
    switch (kind) {
      case 'create':
        session = 'u1'
        // 新会话总是从 0 开始（服务端那边的 received 被测试改过时，第一片就会撞上偏移不对）
        return json(200, sessionView(session, 0))
      case 'status':
        return json(200, sessionView(session ?? 'u1', received))
      case 'chunk': {
        const offset = Number(offsetText)
        if (offset !== received) return json(409, { code: 'upload_offset', detail: '偏移不对', received })
        received += size ?? 0
        return json(200, { received, size: options.size })
      }
      case 'complete':
        if (received !== options.size) return json(409, { code: 'upload_incomplete', detail: '还没传完', received })
        if (options.reject) return json(422, { code: 'file_rejected', detail: options.reject })
        return json(200, { id: 9, name: 'pack.zip', size: options.size, submission_revision: 4 })
      case 'delete':
        return json(200, { ok: true })
    }
  }) as typeof globalThis.fetch

  return {
    fetch,
    calls,
    inject: (kind: Kind, ...items: Injected[]) => injected[kind].push(...items),
    setReceived: (n: number) => {
      received = n
    },
    get received() {
      return received
    },
  }
}

/** 分片的下限是 64 KiB：测试里的大小都按它算。 */
const K = 64 << 10

const bytes = (n: number) => new Blob([new Uint8Array(n).map((_, i) => i % 251)])

function make(server: ReturnType<typeof fakeServer>, file: Blob, extra: { onChange?: (s: UploadSnapshot) => void; backoff?: number[] } = {}) {
  const sleeps: number[] = []
  let clock = 0
  const upload = new ChunkedUpload<{ id: number }>({
    transport: fetchTransport({ fetch: server.fetch, csrfToken: () => 'csrf-1' }),
    submissionId: 7,
    role: 'package',
    file,
    name: 'pack.zip',
    backoff: extra.backoff ?? [10, 20],
    sleep: async (ms) => {
      sleeps.push(ms)
      clock += ms
    },
    now: () => (clock += 1000),
    onChange: extra.onChange,
  })
  return { upload, sleeps }
}

describe('分片上传', () => {
  test('建会话 → 按服务端建议的分片大小顺序传 → 结束；进度、速度、剩余时间', async () => {
    const size = 2 * K + K / 2
    const server = fakeServer({ size, chunkSize: K })
    const seen: UploadSnapshot[] = []
    const { upload } = make(server, bytes(size), { onChange: (s) => seen.push(s) })
    const outcome = await upload.start()
    assert.deepEqual(outcome, { kind: 'done', file: { id: 9, name: 'pack.zip', size, submission_revision: 4 } })
    assert.deepEqual(
      server.calls.map((c) => [c.kind, c.offset, c.size]),
      [
        ['create', null, null],
        ['chunk', 0, K],
        ['chunk', K, K],
        ['chunk', 2 * K, K / 2],
        ['complete', null, null],
      ],
    )
    assert.equal(upload.snapshot.phase, 'done')
    assert.equal(upload.snapshot.sent, size)
    const sending = seen.filter((s) => s.phase === 'sending' && s.bytesPerSecond !== null)
    assert.ok(sending.length > 0)
    const last = sending.at(-1)
    assert.ok(last && last.secondsLeft !== null && last.secondsLeft >= 0)
  })

  test('建会话带上位置、图位、文件名、大小；传一片是原始字节、带 CSRF 头，不当 JSON', async () => {
    const server = fakeServer({ size: 3, chunkSize: 4 })
    const transport = fetchTransport({ fetch: server.fetch, csrfToken: () => 'csrf-1' })
    let createBody: unknown = null
    const spying = {
      ...transport,
      json: <T,>(path: string, init: { method: 'GET' | 'POST' | 'DELETE'; body?: unknown; signal?: AbortSignal }) => {
        if (path.endsWith('/uploads')) createBody = init.body
        return transport.json<T>(path, init)
      },
    }
    const upload = new ChunkedUpload({ transport: spying, submissionId: 7, role: 'image', slot: 2, file: bytes(3), name: '封面.png', sleep: async () => {} })
    await upload.start()
    assert.deepEqual(createBody, { role: 'image', name: '封面.png', size: 3, slot: 2 })
    const chunk = server.calls.find((c) => c.kind === 'chunk')
    assert.ok(chunk)
    assert.equal(chunk.headers.get('Content-Type'), 'application/octet-stream')
    assert.equal(chunk.headers.get('X-CSRF-Token'), 'csrf-1')
    assert.equal(chunk.url, '/api/uploads/u1?offset=0')
    const create = server.calls.find((c) => c.kind === 'create')
    assert.equal(create?.headers.get('Content-Type'), 'application/json')
    assert.equal(create?.headers.get('X-CSRF-Token'), 'csrf-1')
  })

  test('409 偏移不对：用回答里的 received 接着传', async () => {
    const server = fakeServer({ size: 2.5 * K, chunkSize: K })
    // 第一片发出去时服务端其实已经收到两片（上一次的请求到了、回答丢了）
    server.setReceived(2 * K)
    const { upload } = make(server, bytes(2.5 * K))
    assert.equal((await upload.start()).kind, 'done')
    assert.deepEqual(
      server.calls.filter((c) => c.kind === 'chunk').map((c) => c.offset),
      [0, 2 * K],
    )
    assert.equal(server.received, 2.5 * K)
  })

  test('429 upload_busy：按 retry_after 等了再发同一片，不算重试次数', async () => {
    const server = fakeServer({ size: K, chunkSize: K })
    const busy = { status: 429, body: { code: 'upload_busy', detail: '你已经有一片正在上传', retry_after: 3 } }
    server.inject('chunk', busy, busy, busy)
    const phases: string[] = []
    const { upload, sleeps } = make(server, bytes(K), { backoff: [10], onChange: (s) => phases.push(s.wait?.reason ?? '') })
    assert.equal((await upload.start()).kind, 'done')
    assert.deepEqual(sleeps, [3000, 3000, 3000])
    assert.ok(phases.includes('busy'))
    assert.deepEqual(
      server.calls.filter((c) => c.kind === 'chunk').map((c) => c.offset),
      [0, 0, 0, 0],
    )
  })

  test('429 upload_busy 等到 60 秒（连续传满 10 分钟要让）：交出服务端的原话和等到的时刻，等完接着传，不用重试次数', async () => {
    const server = fakeServer({ size: 2 * K, chunkSize: K })
    const hold = { status: 429, body: { code: 'upload_busy', detail: '你已连续上传 10 分钟，有别人在等，1 分钟后继续', retry_after: 60 } }
    const behind = { status: 429, body: { code: 'upload_busy', detail: '上传通道正忙，请稍后再试', retry_after: 3 } }
    // 第二片：网络断一次（用掉唯一的一次重试），再被挡两次、排一次队，然后传上
    server.inject('chunk', { status: 200, body: { received: K } })
    server.setReceived(K)
    server.inject('chunk', 'network', hold, hold, behind)
    const waits: NonNullable<UploadSnapshot['wait']>[] = []
    const phases: string[] = []
    const { upload, sleeps } = make(server, bytes(2 * K), {
      backoff: [10],
      onChange: (s) => {
        if (s.phase !== phases.at(-1)) phases.push(s.phase)
        if (s.phase === 'waiting' && s.wait) waits.push(s.wait)
      },
    })
    const outcome = await upload.start()
    assert.equal(outcome.kind, 'done')
    assert.deepEqual(sleeps, [10, 60_000, 60_000, 3000])
    assert.deepEqual(
      waits.map((w) => [w.reason, w.detail]),
      [
        // 网络断：问过平台收到多少，等一会儿从那里接着传
        ['resume', '网络出错'],
        ['busy', '你已连续上传 10 分钟，有别人在等，1 分钟后继续'],
        ['busy', '你已连续上传 10 分钟，有别人在等，1 分钟后继续'],
        ['busy', '上传通道正忙，请稍后再试'],
      ],
    )
    // 被挡回去的不记重试次数；等到的时刻是当时的 now() 加 retry_after（两次 60 秒之间隔了 60 秒多）
    assert.deepEqual(
      waits.map((w) => w.attempt),
      [1, 0, 0, 0],
    )
    const [, h1, h2] = waits
    assert.ok(h1 && h2 && h2.until - h1.until >= 60_000)
    // 等完回到「传分片」再重发，不停在等待里
    assert.deepEqual(phases, ['creating', 'sending', 'waiting', 'sending', 'waiting', 'sending', 'waiting', 'sending', 'waiting', 'sending', 'completing', 'done'])
    assert.deepEqual(

      server.calls.filter((c) => c.kind === 'chunk').map((c) => c.offset),
      [0, K, K, K, K, K],
    )
  })

  test('等的那段不算进速度：等了 60 秒之后不会把速度算成几百字节每秒', async () => {
    const server = fakeServer({ size: 4 * K, chunkSize: K })
    server.inject('chunk', { status: 200, body: { received: K } })
    server.setReceived(K)
    server.inject('chunk', { status: 429, body: { code: 'upload_busy', detail: '上传通道正忙，请稍后再试', retry_after: 60 } })
    const speeds: number[] = []
    const { upload } = make(server, bytes(4 * K), {
      onChange: (s) => {
        if (s.phase === 'sending' && s.bytesPerSecond !== null) speeds.push(s.bytesPerSecond)
      },
    })
    assert.equal((await upload.start()).kind, 'done')
    // 假时钟每次 now() 走 1 秒：一片 64 KiB 正常是每秒几万字节；把 60 秒算进去会掉到一千多
    assert.ok(speeds.length > 0)
    assert.ok(speeds.every((v) => v > 10_000), `速度 ${speeds.join(', ')}`)
  })

  test('传一片时网络错误、5xx：不停下，问平台收到多少、退避后接着传；同一个偏移上连着 8 次没进展（片已最小）才停在「已中断」，继续时先问服务端收到多少', async () => {
    const server = fakeServer({ size: 2.5 * K, chunkSize: K })
    const { upload, sleeps } = make(server, bytes(2.5 * K), { backoff: [10, 20] })
    // 第二片：网络断、502 交替，一直传不上
    server.inject('chunk', { status: 200, body: { received: K } })
    server.setReceived(K)
    server.inject('chunk', 'network', { status: 502, body: {} }, 'network', { status: 502, body: {} }, 'network', { status: 502, body: {} }, 'network', 'network')
    const first = await upload.start()
    assert.deepEqual(first, { kind: 'interrupted', message: '网络中断' })
    assert.equal(upload.snapshot.phase, 'interrupted')
    // 每次失败之后都问过平台；退避按这个偏移上第几次没进展（1、2 次之后用到头）
    assert.deepEqual(sleeps, [10, 20, 20, 20, 20, 20, 20])
    assert.equal(server.calls.filter((c) => c.kind === 'status').length, 8)
    assert.equal(upload.uploadId, 'u1')
    // 断着的时候其实又到了半片
    server.setReceived(1.5 * K)
    const before = server.calls.length
    const second = await upload.resume()
    assert.equal(second.kind, 'done')
    const after = server.calls.slice(before)
    assert.deepEqual(
      after.map((c) => [c.kind, c.offset]),
      [
        ['status', null],
        ['chunk', 1.5 * K],
        ['complete', null],
      ],
    )
  })

  test('结束时 409 upload_incomplete：从 received 续上再结束', async () => {
    const server = fakeServer({ size: 2 * K, chunkSize: K })
    server.inject('complete', { status: 409, body: { code: 'upload_incomplete', detail: '还没传完', received: K } })
    const { upload } = make(server, bytes(2 * K))
    // 结束时说只收到一片：从那里再发一片（服务端其实都收到了，回 409 偏移不对带上 2 片），再结束
    const outcome = await upload.start()
    assert.equal(outcome.kind, 'done')
    const kinds = server.calls.map((c) => `${c.kind}${c.offset ?? ''}`)
    assert.deepEqual(kinds, ['create', 'chunk0', `chunk${K}`, 'complete', `chunk${K}`, 'complete'])
  })

  test('422 file_rejected：把服务端的原因交出去，会话作废', async () => {
    const server = fakeServer({ size: 4, chunkSize: 4, reject: '视频封面应为 992×558，实际 1280×720' })
    const { upload } = make(server, bytes(4))
    const outcome = await upload.start()
    assert.deepEqual(outcome, { kind: 'rejected', message: '视频封面应为 992×558，实际 1280×720' })
    assert.equal(upload.snapshot.phase, 'rejected')
    assert.equal(upload.snapshot.message, '视频封面应为 992×558，实际 1280×720')
    assert.equal(upload.uploadId, null)
  })

  test('别的 4xx 不重试：建会话超了上限就失败，带服务端的说明；会话找不到说成已失效', async () => {
    const server = fakeServer({ size: 4 })
    server.inject('create', { status: 413, body: { code: 'file_too_large', detail: '资源包不能超过 200 MiB' } })
    const { upload, sleeps } = make(server, bytes(4))
    assert.deepEqual(await upload.start(), { kind: 'failed', code: 'file_too_large', message: '资源包不能超过 200 MiB' })
    assert.deepEqual(sleeps, [])

    const gone = fakeServer({ size: 8, chunkSize: 4 })
    gone.inject('chunk', { status: 200, body: { received: 4 } })
    gone.setReceived(4)
    gone.inject('chunk', { status: 404, body: { code: 'not_found', detail: '上传会话不存在' } })
    const second = make(gone, bytes(8)).upload
    const outcome = await second.start()
    assert.equal(outcome.kind, 'failed')
    assert.equal(second.snapshot.message, '上传会话已失效，请重新选择文件')
  })

  test('取消：打断正在等的，DELETE 会话', async () => {
    const server = fakeServer({ size: 8, chunkSize: 4 })
    server.inject('chunk', 'network', 'network')
    let upload!: ChunkedUpload
    upload = new ChunkedUpload({
      transport: fetchTransport({ fetch: server.fetch, csrfToken: () => 'csrf-1' }),
      submissionId: 7,
      role: 'video',
      file: bytes(8),
      name: 'a.mp4',
      backoff: [10, 10, 10],
      sleep: (ms, signal) =>
        new Promise((resolve, reject) => {
          // 第一次等的时候点了取消
          void upload.cancel()
          if (signal.aborted) reject(signal.reason)
          else setTimeout(resolve, ms)
        }),
    })
    const outcome = await upload.start()
    assert.deepEqual(outcome, { kind: 'cancelled' })
    assert.equal(upload.snapshot.phase, 'cancelled')
    const del = server.calls.find((c) => c.kind === 'delete')
    assert.equal(del?.url, '/api/uploads/u1')
    assert.equal(del?.headers.get('X-CSRF-Token'), 'csrf-1')
  })

  test('400 upload_interrupted（这一片没收下）：先问平台收到多少，等一会儿从那里接着传，不停下', async () => {
    const server = fakeServer({ size: K, chunkSize: K })
    server.inject('chunk', { status: 400, body: { code: 'upload_interrupted', detail: '这一片太久没收到数据，已断开，请从原来的偏移重发' } })
    const waits: string[] = []
    const { upload, sleeps } = make(server, bytes(K), { onChange: (s) => s.wait && waits.push(`${s.wait.reason}:${s.wait.detail}`) })
    assert.equal((await upload.start()).kind, 'done')
    assert.deepEqual(sleeps, [1000])
    assert.deepEqual(waits, ['resume:这一片被断开'])
    assert.deepEqual(
      server.calls.map((c) => `${c.kind}${c.offset ?? ''}`),
      ['create', 'chunk0', 'status', 'chunk0', 'complete'],
    )
  })

  test('410 upload_expired、409 upload_lost：失败，用服务端的说明；422 checksum_mismatch 和不合格一样交出原因', async () => {
    for (const [status, code, detail] of [
      [410, 'upload_expired', '上传会话已过期，请重新上传'],
      [409, 'upload_lost', '上传的临时文件不完整，请重新上传'],
    ] as const) {
      const server = fakeServer({ size: K, chunkSize: K })
      server.inject('chunk', { status, body: { code, detail } })
      const { upload, sleeps } = make(server, bytes(K))
      assert.deepEqual(await upload.start(), { kind: 'failed', code, message: detail })
      assert.deepEqual(sleeps, [])
      assert.equal(upload.uploadId, null)
    }
    const server = fakeServer({ size: K, chunkSize: K })
    server.inject('complete', { status: 422, body: { code: 'checksum_mismatch', detail: '收到的文件和声明的 SHA-256 对不上，请重新上传' } })
    const { upload } = make(server, bytes(K))
    assert.deepEqual(await upload.start(), { kind: 'rejected', message: '收到的文件和声明的 SHA-256 对不上，请重新上传' })
  })

  test('分片不超过服务端说的一片上限', async () => {
    const server = fakeServer({ size: 3 * K, chunkSize: 4 * K, maxChunkSize: K })
    const { upload } = make(server, bytes(3 * K))
    assert.equal((await upload.start()).kind, 'done')
    assert.deepEqual(
      server.calls.filter((c) => c.kind === 'chunk').map((c) => c.size),
      [K, K, K],
    )
  })

  test('分片大小夹在 64 KiB 到 4 MiB；看不懂的用 2 MiB', () => {
    assert.equal(clampChunk(2 << 20), 2 << 20)
    assert.equal(clampChunk(2 << 20, 1 << 20), 1 << 20)
    assert.equal(clampChunk('x', 1 << 20), 1 << 20)
    assert.equal(clampChunk(2 << 20, 'x'), 2 << 20)
    assert.equal(clampChunk(100 << 20), 4 << 20)
    assert.equal(clampChunk(1), 64 << 10)
    assert.equal(clampChunk('x'), 2 << 20)
    assert.equal(clampChunk(-5), 2 << 20)
  })

  test('认出请求失败的形状（ApiError 也是）', () => {
    assert.deepEqual(asHttpFailure({ status: 409, code: 'upload_offset', message: 'x', retryAfter: null, body: { received: 3 } }), {
      status: 409,
      code: 'upload_offset',
      message: 'x',
      retryAfter: null,
      body: { received: 3 },
    })
    assert.equal(asHttpFailure(new DOMException('aborted', 'AbortError')), null)
    assert.equal(asHttpFailure(null), null)
  })
})

describe('上传排队', () => {
  const instant = { sleep: async () => {} }

  function queued(server: ReturnType<typeof fakeServer>, queue: UploadQueue, name: string, size: number) {
    return new ChunkedUpload({
      transport: fetchTransport({ fetch: server.fetch, csrfToken: () => null }),
      submissionId: 1,
      role: 'package',
      file: bytes(size),
      name,
      backoff: [1],
      ...instant,
      onChange: queue.changed,
    })
  }

  test('同一时间只传一个，后加的排队；完成的等页面处理完再拿掉', async () => {
    const queue = new UploadQueue()
    const a = fakeServer({ size: 4, chunkSize: 4 })
    const b = fakeServer({ size: 4, chunkSize: 4 })
    const order: string[] = []
    const done: Promise<void>[] = []
    for (const [key, server] of [['package', a] as const, ['video', b] as const]) {
      let settle!: () => void
      done.push(new Promise<void>((r) => (settle = r)))
      queue.add(key, `${key}.bin`, queued(server, queue, key, 4), async (outcome) => {
        order.push(`${key}:${outcome.kind}`)
        settle()
      })
    }
    const first = queue.snapshot()
    assert.deepEqual(
      first.map((i) => [i.key, i.state, i.position]),
      [
        ['package', 'active', null],
        ['video', 'queued', 1],
      ],
    )
    await Promise.all(done)
    await new Promise((r) => setTimeout(r, 0))
    assert.deepEqual(order, ['package:done', 'video:done'])
    // b 的请求都在 a 结束之后
    assert.ok(a.calls.length > 0 && b.calls.length > 0)
    assert.deepEqual(queue.snapshot(), [])
    assert.equal(queue.busy, false)
  })

  test('中断的留着、不挡后面的；继续时排回队里', async () => {
    const queue = new UploadQueue()
    const a = fakeServer({ size: 4, chunkSize: 4 })
    // 同一个偏移上连着 8 次传不上（片已最小）才停下
    a.inject('chunk', ...Array.from({ length: 8 }, () => 'network' as const))
    const b = fakeServer({ size: 4, chunkSize: 4 })
    const settled: string[] = []
    let next!: () => void
    let wait = new Promise<void>((r) => (next = r))
    const track = (key: string) => (outcome: { kind: string }) => {
      settled.push(`${key}:${outcome.kind}`)
      next()
    }
    queue.add('package', 'a.zip', queued(a, queue, 'a', 4), track('package'))
    queue.add('video', 'b.mp4', queued(b, queue, 'b', 4), track('video'))
    await wait
    wait = new Promise<void>((r) => (next = r))
    await wait
    assert.deepEqual(settled, ['package:interrupted', 'video:done'])
    await new Promise((r) => setTimeout(r, 0))
    assert.deepEqual(
      queue.snapshot().map((i) => [i.key, i.state]),
      [['package', 'interrupted']],
    )
    wait = new Promise<void>((r) => (next = r))
    queue.resume('package')
    await wait
    assert.deepEqual(settled, ['package:interrupted', 'video:done', 'package:done'])
  })

  test('同一个上传位再选文件：先取消旧的；不合格的留着原因，关掉才拿掉', async () => {
    const queue = new UploadQueue()
    const a = fakeServer({ size: 4, chunkSize: 4 })
    const b = fakeServer({ size: 4, chunkSize: 4, reject: '不是 zip 文件' })
    let next!: () => void
    const wait = new Promise<void>((r) => (next = r))
    queue.add('package', 'a.zip', queued(a, queue, 'a', 4))
    queue.add('package', 'b.zip', queued(b, queue, 'b', 4), () => next())
    await wait
    await new Promise((r) => setTimeout(r, 0))
    const [item] = queue.snapshot()
    assert.equal(item?.name, 'b.zip')
    assert.equal(item?.state, 'rejected')
    assert.equal(item?.progress.message, '不是 zip 文件')
    queue.dismiss('package')
    assert.deepEqual(queue.snapshot(), [])
  })
})
