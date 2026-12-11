import assert from 'node:assert/strict'
import { test } from 'node:test'

import { requestLogin } from './login-request.ts'

const json = (status: number, body: unknown) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })

test('发 JSON 到 /api/auth/login，带同源 Cookie', async () => {
  const calls: { input: string; init: RequestInit }[] = []
  const outcome = await requestLogin({ username: 'admin', password: 'p' }, async (input, init) => {
    calls.push({ input, init })
    return json(200, { user: {}, permissions: [], csrf_token: 'x' })
  })
  assert.deepEqual(outcome, { kind: 'ok' })
  assert.equal(calls.length, 1)
  const call = calls[0]
  assert.ok(call)
  const { input, init } = call
  assert.equal(input, '/api/auth/login')
  assert.equal(init.method, 'POST')
  assert.equal(init.credentials, 'same-origin')
  assert.deepEqual(JSON.parse(String(init.body)), { username: 'admin', password: 'p' })
  assert.equal(new Headers(init.headers).get('Content-Type'), 'application/json')
})

test('错误体 {code, detail, retry_after} 原样交出来', async () => {
  const outcome = await requestLogin({ username: 'a', password: 'b' }, async () =>
    json(429, { code: 'too_many_attempts', detail: '尝试次数过多，请 9 分钟后再试', retry_after: 515 }),
  )
  assert.deepEqual(outcome, { kind: 'error', status: 429, code: 'too_many_attempts', detail: '尝试次数过多，请 9 分钟后再试', retryAfter: 515 })
})

test('体里没有 retry_after 时看 Retry-After 头；都没有为 null', async () => {
  const withHeader = await requestLogin({ username: 'a', password: 'b' }, async () =>
    new Response(JSON.stringify({ code: 'busy', detail: '服务器正忙，请稍后再试' }), {
      status: 503,
      headers: { 'Content-Type': 'application/json', 'Retry-After': '2' },
    }),
  )
  assert.deepEqual(withHeader, { kind: 'error', status: 503, code: 'busy', detail: '服务器正忙，请稍后再试', retryAfter: 2 })
  const none = await requestLogin({ username: 'a', password: 'b' }, async () => json(401, { code: 'invalid_credentials', detail: '用户名或密码错误' }))
  assert.equal(none.kind === 'error' && none.retryAfter, null)
})

test('不是 JSON 的错误页只留状态码', async () => {
  const outcome = await requestLogin({ username: 'a', password: 'b' }, async () => new Response('<html>Bad Gateway</html>', { status: 502 }))
  assert.deepEqual(outcome, { kind: 'error', status: 502, code: '', detail: '', retryAfter: null })
})

test('字段类型不对的错误体不当回事', async () => {
  const outcome = await requestLogin({ username: 'a', password: 'b' }, async () => json(400, { code: 1, detail: ['x'], retry_after: -3 }))
  assert.deepEqual(outcome, { kind: 'error', status: 400, code: '', detail: '', retryAfter: null })
})

test('连不上服务器', async () => {
  const outcome = await requestLogin({ username: 'a', password: 'b' }, async () => {
    throw new TypeError('Failed to fetch')
  })
  assert.deepEqual(outcome, { kind: 'network' })
})
