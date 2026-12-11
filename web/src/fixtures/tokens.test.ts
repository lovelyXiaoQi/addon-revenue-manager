/*
 * 示例的假服务端：新建访问令牌的范围（同 iam.CreateToken，提交 c6608a8）——查询流水要本人有看流水的权限、可以和上传的范围一起选、
 * 规整之后的先后、一项都不选 400 bad_scopes。单独一个文件：从没动过的示例数据开始。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { TokenScope } from '@/types/auth'

import { TokenRejection, checkCreate, createSampleToken, sampleTokens } from './tokens.ts'

function rejected(run: () => unknown): { status: number; code: string } {
  try {
    run()
  } catch (error) {
    if (error instanceof TokenRejection) return { status: error.status, code: error.code }
    throw error
  }
  throw new Error('没有被拒')
}

const ALL: TokenScope[] = ['uploads.read', 'uploads.write', 'income.read']

describe('新建访问令牌的范围', () => {
  test('一项都不选、不认识的 400 bad_scopes；没有看流水的权限建查询流水 403', () => {
    assert.equal(rejected(() => checkCreate('jia', { name: '空的', scopes: [] }, ALL, true)).code, 'bad_scopes')
    assert.equal(rejected(() => checkCreate('jia', { name: '不认识', scopes: ['flow.write' as TokenScope] }, ALL, true)).code, 'bad_scopes')
    const r = rejected(() => checkCreate('jia', { name: '流水', scopes: ['uploads.write', 'income.read'] }, ['uploads.read', 'uploads.write'], true))
    assert.deepEqual([r.status, r.code], [403, 'forbidden'])
  })

  test('上传和查询流水一起选：规整成 uploads.write、income.read（写了 read 和 write 只存 write）；有效范围含被包含的', () => {
    const checked = checkCreate('ding', { name: '日报与上传', scopes: ['income.read', 'uploads.read', 'uploads.write'] }, ALL, true)
    assert.deepEqual(checked.scopes, ['uploads.write', 'income.read'])
    const { token } = createSampleToken('ding', checked)
    assert.deepEqual([token.scopes, token.effective_scopes], [
      ['uploads.write', 'income.read'],
      ['uploads.read', 'uploads.write', 'income.read'],
    ])
  })

  test('示例里有只查询流水的令牌（成员丁）、上传和查询流水都有的（管理员）', () => {
    assert.deepEqual(
      sampleTokens('ding').find((t) => t.id === 307)?.scopes,
      ['income.read'],
    )
    assert.deepEqual(
      sampleTokens('admin').find((t) => t.id === 107)?.scopes,
      ['uploads.write', 'income.read'],
    )
  })
})
