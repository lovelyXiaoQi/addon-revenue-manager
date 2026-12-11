/*
 * 回到列表还是上次的样子：本机记的读写、什么时候套用（remembered-params.ts）。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { MEMORY_VERSION, clearParams, pickParams, readMemory, restoreFrom, writeMemory } from './remembered-params.ts'

const KEYS = ['range', 'account', 'sort'] as const

describe('本机记住的条件', () => {
  test('只取这张列表的键，空的不算；写成带版本号的，读回来一样', () => {
    const params = new URLSearchParams('range=last90&account=2&q=齿轮&sort=&tab=x')
    const picked = pickParams(params, KEYS)
    assert.deepEqual(picked, { range: 'last90', account: '2' })
    assert.deepEqual(readMemory(writeMemory(picked), KEYS), picked)
    assert.match(writeMemory(picked), new RegExp(`"v":${MEMORY_VERSION}`))
  })
  test('读不懂的一律丢掉：版本不对、不是 JSON、有不认识的键、值不是短字符串、空的', () => {
    assert.equal(readMemory(null, KEYS), null)
    assert.equal(readMemory('{', KEYS), null)
    assert.equal(readMemory(JSON.stringify({ v: 0, params: { range: 'last90' } }), KEYS), null)
    assert.equal(readMemory(JSON.stringify({ v: MEMORY_VERSION, params: { member_name: '成员甲' } }), KEYS), null)
    assert.equal(readMemory(JSON.stringify({ v: MEMORY_VERSION, params: { account: 2 } }), KEYS), null)
    assert.equal(readMemory(JSON.stringify({ v: MEMORY_VERSION, params: { account: 'x'.repeat(65) } }), KEYS), null)
    assert.equal(readMemory(JSON.stringify({ v: MEMORY_VERSION, params: {} }), KEYS), null)
    assert.equal(readMemory(JSON.stringify({ v: MEMORY_VERSION, params: [] }), KEYS), null)
  })
})

describe('进来时套不套用', () => {
  const memory = { range: 'last90', sort: 'net.asc' }
  test('地址栏没带这张列表的条件：套用上次的，别的参数留着', () => {
    assert.equal(restoreFrom(new URLSearchParams('tab=history'), KEYS, memory)?.toString(), 'tab=history&range=last90&sort=net.asc')
  })
  test('地址栏带了（别人发来的链接、从详情返回）：以地址栏为准；本机没有：不动', () => {
    assert.equal(restoreFrom(new URLSearchParams('account=3'), KEYS, memory), null)
    assert.equal(restoreFrom(new URLSearchParams(''), KEYS, null), null)
  })
  test('恢复默认：去掉这张列表的条件，别的参数留着', () => {
    assert.equal(clearParams(new URLSearchParams('tab=runs&range=last90&q=齿轮&sort=net.asc'), [...KEYS, 'q']).toString(), 'tab=runs')
  })
})
