/*
 * 慢线路上传（b75）：假平台照真的最低速率规则判（每 10 秒要收满 320 KiB；一片小于 320 KiB 时 10 秒内收完这一片），假时钟
 * 按线路的速率走。看分片怎么缩、怎么长回去，被断开后自己续传、不停下，传不动时有限次数后停下、说明说得清；断线、超时、
 * 被断开、回答丢了混着来时平台收到的字节不多不少。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  ChunkSizer,
  ChunkedUpload,
  MIN_CHUNK,
  WINDOW_BYTES,
  WINDOW_SECONDS,
  rateText,
  requiredRate,
  type UploadSnapshot,
  type UploadTransport,
} from './chunked-upload.ts'

const KiB = 1 << 10
const MiB = 1 << 20

type Fault = 'network' | 'interrupt' | 'lost-reply' | 'gateway'

const failure = (status: number, code: string, message: string, body: Record<string, unknown> | null = null) => ({ status, code, message, retryAfter: null, body })

/**
 * 假平台：rateAt(已收到的字节) 是这时线路的速率（字节 / 秒）；faults 是接下来几次传一片时出的事（network 没发到、interrupt 被断开、
 * lost-reply 收下了但回答丢了、gateway 504）。时钟只由传片和 sleep 推着走。
 */
function slowPlatform(file: Uint8Array, options: { rateAt: (received: number) => number; chunkSize?: number; faults?: Fault[] }) {
  let clock = 0
  let received = 0
  const store = new Uint8Array(file.length)
  const puts: { offset: number; size: number; ok: boolean }[] = []
  const faults = [...(options.faults ?? [])]
  const session = () => ({
    upload_id: 'u1',
    submission_id: 1,
    role: 'video',
    slot: null,
    name: 'trailer.mp4',
    size: file.length,
    received,
    expires_at: 0,
    chunk_size: options.chunkSize ?? 2 * MiB,
    max_chunk_size: 4 * MiB,
  })
  const transport: UploadTransport = {
    json: async <T,>(path: string, init: { method: 'GET' | 'POST' | 'DELETE' }) => {
      if (init.method === 'POST' && path.endsWith('/uploads')) return session() as T
      if (init.method === 'GET') return session() as T
      if (init.method === 'POST' && path.endsWith('/complete')) {
        if (received !== file.length) throw failure(409, 'upload_incomplete', '还没传完', { received })
        return { id: 1, size: received } as T
      }
      return { ok: true } as T
    },
    bytes: async <T,>(_path: string, init: { offset: number; body: Blob }) => {
      const size = init.body.size
      if (init.offset !== received) throw failure(409, 'upload_offset', '偏移不对', { received })
      const fault = faults.shift()
      if (fault === 'network') {
        clock += 500
        puts.push({ offset: init.offset, size, ok: false })
        throw failure(0, 'network_error', '无法连接服务器，请检查网络后重试')
      }
      if (fault === 'gateway') {
        clock += 30_000
        puts.push({ offset: init.offset, size, ok: false })
        throw failure(504, 'http_error', '服务器出错了，请稍后再试（504）')
      }
      const rate = options.rateAt(received)
      const seconds = size / rate
      // 平台的最低速率：大片每 10 秒要收满 320 KiB；小片 10 秒内收完
      const tooSlow = size >= WINDOW_BYTES ? rate < WINDOW_BYTES / WINDOW_SECONDS : seconds > WINDOW_SECONDS
      if (fault === 'interrupt' || tooSlow) {
        clock += WINDOW_SECONDS * 1000
        puts.push({ offset: init.offset, size, ok: false })
        throw failure(400, 'upload_interrupted', '这一片太久没收到数据，已断开，请从原来的偏移重发')
      }
      clock += Math.ceil(seconds * 1000)
      store.set(new Uint8Array(await init.body.arrayBuffer()), init.offset)
      received += size
      puts.push({ offset: init.offset, size, ok: true })
      if (fault === 'lost-reply') throw failure(0, 'network_error', '无法连接服务器，请检查网络后重试')
      return { received, size: file.length } as T
    },
  }
  return {
    transport,
    puts,
    store,
    now: () => clock,
    sleep: async (ms: number) => {
      clock += ms
    },
    get received() {
      return received
    },
  }
}

const fileOf = (n: number): Uint8Array<ArrayBuffer> => Uint8Array.from({ length: n }, (_, i) => (i * 31 + 7) % 256)

function upload(platform: ReturnType<typeof slowPlatform>, file: Uint8Array<ArrayBuffer>, onChange?: (s: UploadSnapshot) => void) {
  return new ChunkedUpload({
    transport: platform.transport,
    submissionId: 1,
    role: 'video',
    file: new Blob([file]),
    name: 'trailer.mp4',
    backoff: [1000, 2000, 4000, 8000],
    sleep: async (ms) => platform.sleep(ms),
    now: platform.now,
    onChange,
  })
}

describe('慢线路：分片大小自适应', () => {
  test('平台要的速率：大片 32 KiB/s，小片按 10 秒传完这一片', () => {
    assert.equal(requiredRate(2 * MiB), 32 * KiB)
    assert.equal(requiredRate(128 * KiB), 12.8 * KiB)
    assert.equal(requiredRate(64 * KiB), 6.4 * KiB)
    assert.equal(rateText(4300), '4.2 KB/s')
    assert.equal(rateText(1.5 * MiB), '1.5 MB/s')
  })

  test('失败减半到 64 KiB 为止；实测速率不够 1.5 倍也减半；连着 4 片成功、够两倍时加倍，最大回到起步的大小', () => {
    const s = new ChunkSizer(2 * MiB)
    for (let i = 0; i < 8; i++) s.failure()
    assert.equal(s.size, MIN_CHUNK)
    assert.equal(s.slow, true)
    // 64 KiB、每片 1 秒：64 KiB/s，够 128 KiB 要的 12.8 KiB/s 的两倍，第 4 片之后加倍
    for (let i = 0; i < 3; i++) s.success(64 * KiB, 1000)
    assert.equal(s.size, 64 * KiB)
    s.success(64 * KiB, 1000)
    assert.equal(s.size, 128 * KiB)
    // 慢下来：40 KiB/s 不到 1 MiB 那片要的 32 KiB/s 的 1.5 倍，减半
    const t = new ChunkSizer(2 * MiB)
    t.success(2 * MiB, 50_000)
    assert.equal(t.size, MiB)
    // 不超过起步的大小
    const u = new ChunkSizer(256 * KiB)
    for (let i = 0; i < 20; i++) u.success(256 * KiB, 100)
    assert.equal(u.size, 256 * KiB)
    assert.equal(u.slow, false)
  })
})

describe('慢线路：自己续传', () => {
  test('20 KiB/s 的线路上 3 MiB 能自己传完：片缩到 128 KiB，中途不停下，平台收到的不多不少', async () => {
    const file = fileOf(3 * MiB)
    const platform = slowPlatform(file, { rateAt: () => 20 * KiB })
    const phases = new Set<string>()
    let sawSlow = false
    const seen: UploadSnapshot[] = []
    const outcome = await upload(platform, file, (s) => {
      phases.add(s.phase)
      if (s.slow) sawSlow = true
      seen.push(s)
    }).start()
    assert.equal(outcome.kind, 'done')
    assert.equal(phases.has('interrupted'), false)
    assert.ok(sawSlow)
    // 2 MiB、1 MiB、512 KiB、256 KiB 各被断开一次，之后都是 128 KiB
    assert.deepEqual(
      platform.puts.filter((p) => !p.ok).map((p) => p.size),
      [2 * MiB, MiB, 512 * KiB, 256 * KiB],
    )
    assert.ok(platform.puts.filter((p) => p.ok).every((p) => p.size <= 128 * KiB))
    assert.deepEqual(platform.store, file)
    // 进度里有速率、剩余时间、现在的片大小
    const mid = seen.filter((s) => s.phase === 'sending' && s.bytesPerSecond !== null).at(-2)
    assert.ok(mid && mid.bytesPerSecond !== null && mid.bytesPerSecond > 15 * KiB && mid.bytesPerSecond < 25 * KiB, `速率 ${mid?.bytesPerSecond}`)
    assert.ok(mid && mid.secondsLeft !== null && mid.secondsLeft > 0)
    assert.equal(mid?.chunkSize, 128 * KiB)
    assert.equal(mid?.slow, true)
  })

  test('线路恢复后片长回去：前 1 MiB 是 20 KiB/s，之后 4 MiB/s，最后又是 2 MiB 一片、不再标慢', async () => {
    const file = fileOf(12 * MiB)
    const platform = slowPlatform(file, { rateAt: (received) => (received < MiB ? 20 * KiB : 4 * MiB) })
    let last: UploadSnapshot | null = null
    const outcome = await upload(platform, file, (s) => {
      if (s.phase === 'sending') last = s
    }).start()
    assert.equal(outcome.kind, 'done')
    const sizes = platform.puts.filter((p) => p.ok).map((p) => p.size)
    assert.ok(sizes.includes(128 * KiB))
    assert.equal(Math.max(...sizes.slice(sizes.indexOf(128 * KiB))), 2 * MiB)
    assert.equal((last as UploadSnapshot | null)?.slow, false)
    assert.deepEqual(platform.store, file)
  })

  test('慢到连 64 KiB 都过不了（5 KiB/s）：片缩到最小、同一个偏移上 8 次没进展后停下，说明写清', async () => {
    const file = fileOf(MiB)
    const platform = slowPlatform(file, { rateAt: () => 5 * KiB })
    const u = upload(platform, file)
    const outcome = await u.start()
    assert.deepEqual(outcome, { kind: 'interrupted', message: '线路太慢：平台要求每片 10 秒内传完，现在的速率不到 6.4 KB/s' })
    assert.equal(u.snapshot.code, 'link_too_slow')
    assert.deepEqual(
      platform.puts.map((p) => p.size),
      // 文件只有 1 MiB：第一片就是整个文件，从它减半
      [MiB, 512 * KiB, 256 * KiB, 128 * KiB, 64 * KiB, 64 * KiB, 64 * KiB, 64 * KiB],
    )
    assert.equal(platform.received, 0)
  })

  test('传过一些之后才慢下来：停下时说明里带上实测的速率', async () => {
    const file = fileOf(MiB)
    const platform = slowPlatform(file, { rateAt: (received) => (received < 256 * KiB ? 8 * KiB : 2 * KiB), chunkSize: 64 * KiB })
    const outcome = await upload(platform, file).start()
    assert.equal(outcome.kind, 'interrupted')
    assert.match(outcome.kind === 'interrupted' ? outcome.message : '', /^线路太慢：平台要求每片 10 秒内传完，现在的速率约 \d+\.\d KB\/s$/)
    assert.equal(platform.received, 256 * KiB)
  })

  test('断线、504、被断开、回答丢了混着来：从平台记的偏移接着传，不丢、不重复', async () => {
    const file = fileOf(1536 * KiB)
    const faults: Fault[] = ['network', 'lost-reply', 'interrupt', 'gateway', 'lost-reply', 'network', 'interrupt', 'lost-reply']
    const platform = slowPlatform(file, { rateAt: () => MiB, chunkSize: 256 * KiB, faults })
    const outcome = await upload(platform, file).start()
    assert.equal(outcome.kind, 'done')
    assert.deepEqual(platform.store, file)
    // 收下的片首尾相接、没有重叠
    const accepted = platform.puts.filter((p) => p.ok)
    let at = 0
    for (const p of accepted) {
      assert.equal(p.offset, at)
      at += p.size
    }
    assert.equal(at, file.length)
  })
})
