import assert from 'node:assert/strict'
import { test } from 'node:test'

import { rateLimitWait, rateLimitedMessage, retryWhenRateLimited } from './rate-limit.ts'

const limited = (retryAfter: number | null) => Object.assign(new Error('操作太频繁'), { code: 'rate_limited', retryAfter })

test('说明：写出要等几秒，并说清刚才这一下没有执行', () => {
  assert.equal(rateLimitedMessage(3), '操作太频繁，请 3 秒后再试。刚才这一下没有执行，数据没有任何改动。')
  assert.match(rateLimitedMessage(null), /^操作太频繁，请稍等一下再试/)
  assert.match(rateLimitedMessage(0), /稍等一下/)
})

test('只认限速的错误；至少等 1 秒，要等太久的不自动等', () => {
  assert.equal(rateLimitWait(limited(2)), 2)
  assert.equal(rateLimitWait(limited(null)), 1)
  assert.equal(rateLimitWait(limited(0.2)), 1)
  assert.equal(rateLimitWait(limited(31)), null)
  assert.equal(rateLimitWait(Object.assign(new Error('x'), { code: 'too_many_attempts', retryAfter: 1 })), null)
  assert.equal(rateLimitWait(null), null)
  assert.equal(rateLimitWait('rate_limited'), null)
})

test('撞上限速就按服务端说的等一等、重发同一个请求；其余错误不重试', async () => {
  const waits: number[] = []
  const sleep = async (ms: number) => {
    waits.push(ms)
  }
  let calls = 0
  const result = await retryWhenRateLimited(
    async () => {
      calls++
      if (calls < 3) throw limited(calls)
      return 'ok'
    },
    { sleep },
  )
  assert.equal(result, 'ok')
  assert.equal(calls, 3)
  assert.deepEqual(waits, [1000, 2000])

  let other = 0
  await assert.rejects(
    retryWhenRateLimited(
      async () => {
        other++
        throw Object.assign(new Error('不对'), { code: 'bad_label' })
      },
      { sleep },
    ),
    /不对/,
  )
  assert.equal(other, 1)
})

test('重试有次数上限，超了把最后的错误交出去', async () => {
  let calls = 0
  await assert.rejects(
    retryWhenRateLimited(
      async () => {
        calls++
        throw limited(1)
      },
      { attempts: 2, sleep: async () => undefined },
    ),
    (error: unknown) => (error as { code?: string }).code === 'rate_limited',
  )
  assert.equal(calls, 3)
})
