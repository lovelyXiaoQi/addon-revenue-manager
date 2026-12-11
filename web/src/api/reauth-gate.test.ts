import assert from 'node:assert/strict'
import { test } from 'node:test'

import { createReauthGate } from './reauth-gate.ts'

class Coded extends Error {
  code: string
  constructor(code: string) {
    super(code)
    this.code = code
  }
}

const needed = () => new Coded('reauth_required')
const gateOf = () =>
  createReauthGate({
    needsReauth: (error) => error instanceof Coded && error.code === 'reauth_required',
    cancelled: () => new Coded('reauth_cancelled'),
  })

/** 一个手动结束的弹窗：calls 是弹了几次，answer(ok) 结束当前这一次。 */
function manualPrompt() {
  const state = { calls: 0, answer: (_ok: boolean) => {} }
  const prompt = () =>
    new Promise<boolean>((resolve) => {
      state.calls += 1
      state.answer = resolve
    })
  return { state, prompt }
}

/** 第一次（或前 n 次）回答 reauth_required，之后成功。 */
function server(failures = 1) {
  const log = { sent: 0 }
  const attempt = async () => {
    log.sent += 1
    if (log.sent <= failures) throw needed()
    return `ok#${log.sent}`
  }
  return { log, attempt }
}

const tick = () => new Promise((resolve) => setTimeout(resolve, 0))
const noop = () => {}

test('撞上 reauth_required：弹一次身份确认，确认后自动重发原请求', async () => {
  const gate = gateOf()
  const { state, prompt } = manualPrompt()
  gate.setPrompt(prompt)
  const { log, attempt } = server()
  const result = gate.run(attempt)
  await tick()
  assert.equal(state.calls, 1)
  assert.equal(log.sent, 1)
  state.answer(true)
  assert.equal(await result, 'ok#2')
  assert.equal(log.sent, 2)
})

test('取消：原请求以「已取消」结束，不重发', async () => {
  const gate = gateOf()
  const { state, prompt } = manualPrompt()
  gate.setPrompt(prompt)
  const { log, attempt } = server()
  const result = gate.run(attempt)
  await tick()
  state.answer(false)
  await assert.rejects(result, (error) => error instanceof Coded && error.code === 'reauth_cancelled')
  assert.equal(log.sent, 1)
})

test('同时几个请求撞上：只弹一次，确认后各自重发；取消时都以「已取消」结束', async () => {
  const gate = gateOf()
  const { state, prompt } = manualPrompt()
  gate.setPrompt(prompt)
  const a = server()
  const b = server()
  const ra = gate.run(a.attempt)
  const rb = gate.run(b.attempt)
  await tick()
  assert.equal(state.calls, 1)
  state.answer(true)
  assert.deepEqual(await Promise.all([ra, rb]), ['ok#2', 'ok#2'])

  const c = server()
  const d = server()
  const rc = gate.run(c.attempt)
  const rd = gate.run(d.attempt)
  await tick()
  assert.equal(state.calls, 2)
  state.answer(false)
  const outcomes = await Promise.allSettled([rc, rd])
  assert.deepEqual(
    outcomes.map((o) => o.status === 'rejected' && o.reason instanceof Coded && o.reason.code),
    ['reauth_cancelled', 'reauth_cancelled'],
  )
  assert.equal(c.log.sent + d.log.sent, 2)
})

test('请求发出之后别处完成了确认、它的回答才到：直接重发，不再弹', async () => {
  const gate = gateOf()
  const { state, prompt } = manualPrompt()
  gate.setPrompt(prompt)
  // 慢请求：发出时还没确认，回答（reauth_required）要等确认完成之后才到
  let release: () => void = noop
  const late = new Promise<void>((resolve) => (release = resolve))
  let slowSent = 0
  const slow = gate.run(async () => {
    slowSent += 1
    if (slowSent === 1) {
      await late
      throw needed()
    }
    return 'slow ok'
  })
  const fast = server()
  const rf = gate.run(fast.attempt)
  await tick()
  state.answer(true)
  assert.equal(await rf, 'ok#2')
  release()
  assert.equal(await slow, 'slow ok')
  assert.equal(state.calls, 1)
  assert.equal(slowSent, 2)
})

test('每个请求只因身份确认重发一次：重发后仍要确认就把错误交出去', async () => {
  const gate = gateOf()
  const { state, prompt } = manualPrompt()
  gate.setPrompt(prompt)
  const { log, attempt } = server(2)
  const result = gate.run(attempt)
  await tick()
  state.answer(true)
  await assert.rejects(result, (error) => error instanceof Coded && error.code === 'reauth_required')
  assert.equal(log.sent, 2)
  assert.equal(state.calls, 1)
})

test('别的错误、成功的请求原样经过；没挂弹窗时交出原来的错误', async () => {
  const gate = gateOf()
  assert.equal(await gate.run(async () => 7), 7)
  await assert.rejects(
    gate.run(async () => {
      throw new Coded('forbidden')
    }),
    (error) => error instanceof Coded && error.code === 'forbidden',
  )
  const { log, attempt } = server()
  await assert.rejects(gate.run(attempt), (error) => error instanceof Coded && error.code === 'reauth_required')
  assert.equal(log.sent, 1)
})

test('弹窗自己出错按取消算；卸下弹窗之后不再弹', async () => {
  const gate = gateOf()
  gate.setPrompt(async () => {
    throw new Error('弹窗坏了')
  })
  await assert.rejects(gate.run(server().attempt), (error) => error instanceof Coded && error.code === 'reauth_cancelled')
  gate.setPrompt(null)
  await assert.rejects(gate.run(server().attempt), (error) => error instanceof Coded && error.code === 'reauth_required')
})

/** 手动结束的 Promise（Promise.withResolvers 的替身）。 */
function deferred<T>() {
  let resolve: (value: T) => void = noop
  const promise = new Promise<T>((r) => (resolve = r))
  return { promise, resolve }
}

const isCancelled = (error: unknown) => error instanceof Coded && error.code === 'reauth_cancelled'

// 以下两例来自独立评审（L3），原样的调度，断言改成正确的行为
test('取消之后才到的 reauth_required（取消之前发出的慢请求）：同样取消，不再弹', async () => {
  const gate = gateOf()
  let prompts = 0
  gate.setPrompt(async () => {
    prompts++
    return false
  })
  const wait = deferred<void>()
  const slow = gate.run(async () => {
    await wait.promise
    throw needed()
  })
  await assert.rejects(
    gate.run(async () => {
      throw needed()
    }),
    isCancelled,
  )
  wait.resolve()
  await assert.rejects(slow, isCancelled)
  assert.equal(prompts, 1)
})

test('请求撞上 reauth_required 之后、弹窗被叫起之前卸下弹窗：不叫旧弹窗，请求以「已取消」结束', async () => {
  const gate = gateOf()
  let mounted = true
  let invokedAfterCleanup = false
  const release = deferred<boolean>()
  gate.setPrompt(() => {
    invokedAfterCleanup = !mounted
    return release.promise
  })
  const result = gate.run(() => Promise.reject(needed()))
  // 卸下时就结束了，不等旧弹窗回答（先挂上处理，免得它在等待期间算作没人接的拒绝）
  const outcome = assert.rejects(result, isCancelled)
  queueMicrotask(() => {
    mounted = false
    gate.setPrompt(null)
  })
  await new Promise((resolve) => setImmediate(resolve))
  assert.equal(invokedAfterCleanup, false)
  await outcome
  release.resolve(true)
})

test('弹窗开着时卸下：等它的请求都以「已取消」结束；旧弹窗之后才给的回答不算数，下一次照常弹新的', async () => {
  const gate = gateOf()
  const old = manualPrompt()
  gate.setPrompt(old.prompt)
  const a = server()
  const b = server()
  const ra = gate.run(a.attempt)
  const rb = gate.run(b.attempt)
  await tick()
  assert.equal(old.state.calls, 1)
  gate.setPrompt(null)
  const outcomes = await Promise.allSettled([ra, rb])
  assert.ok(outcomes.every((o) => o.status === 'rejected' && isCancelled(o.reason)))
  old.state.answer(true)
  assert.equal(a.log.sent + b.log.sent, 2)

  const next = manualPrompt()
  gate.setPrompt(next.prompt)
  const c = server()
  const rc = gate.run(c.attempt)
  await tick()
  assert.equal(next.state.calls, 1)
  assert.equal(old.state.calls, 1)
  next.state.answer(true)
  assert.equal(await rc, 'ok#2')
})

test('取消之后又确认了：之前发出、更晚才到的请求照最近一次的结果重发', async () => {
  const gate = gateOf()
  const { state, prompt } = manualPrompt()
  gate.setPrompt(prompt)
  const wait = deferred<void>()
  let slowSent = 0
  const slow = gate.run(async () => {
    slowSent += 1
    if (slowSent === 1) {
      await wait.promise
      throw needed()
    }
    return 'slow ok'
  })
  const first = gate.run(server().attempt)
  await tick()
  state.answer(false)
  await assert.rejects(first, isCancelled)
  const second = gate.run(server().attempt)
  await tick()
  state.answer(true)
  assert.equal(await second, 'ok#2')
  wait.resolve()
  assert.equal(await slow, 'slow ok')
  assert.equal(state.calls, 2)
})

test('换了登录身份（另一个标签页）：确认之后不重发，以「已取消」结束', async () => {
  let who = 1
  const gate = createReauthGate({
    needsReauth: (error) => error instanceof Coded && error.code === 'reauth_required',
    cancelled: () => new Coded('reauth_cancelled'),
    identity: () => who,
  })
  const { state, prompt } = manualPrompt()
  gate.setPrompt(prompt)
  const { log, attempt } = server()
  const result = gate.run(attempt)
  await tick()
  // 弹窗开着时别的标签页换了账号，这边重新读到的当前账号变了
  who = 2
  state.answer(true)
  await assert.rejects(result, isCancelled)
  assert.equal(log.sent, 1)

  // 撞上 reauth_required 时身份已经换了：不弹，直接取消
  const other = server()
  const pending = gate.run(async () => {
    who = 3
    return other.attempt()
  })
  await assert.rejects(pending, isCancelled)
  assert.equal(state.calls, 1)

  // 同一个账号（确认时换发了会话）照常重发
  const same = server()
  const ok = gate.run(same.attempt)
  await tick()
  state.answer(true)
  assert.equal(await ok, 'ok#2')
})
