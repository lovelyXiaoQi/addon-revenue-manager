import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { AccessToken } from '@/types/auth'

import { activeCount, checkTokenName, createErrorTarget, createScopes, creatableScopes, reasonText, scopeItems, tokenLabel } from './token-model.ts'

/** 本人的权限：上传的节点、看提交的范围、看流水的范围（默认看不到流水）。 */
const perms = (nodes: string[], view: 'all' | 'own' | 'none', income: 'all' | 'own' | 'none' = 'none') => ({
  has: (n: string) => nodes.includes(n),
  scope: (family: 'uploads.view' | 'income.view') => (family === 'income.view' ? income : view),
})

const token = (o: Partial<AccessToken>): AccessToken => ({
  id: 1,
  name: '工作站',
  prefix: 'arris_pat_Ab3dEf9h',
  scopes: ['uploads.write'],
  effective_scopes: ['uploads.read', 'uploads.write'],
  created_at: 0,
  expires_at: 0,
  last_used_at: null,
  last_used_ip: null,
  revoked_at: null,
  revoke_reason: null,
  status: 'active',
  ...o,
})

describe('访问令牌', () => {
  test('够得着的范围：准备和提交上传要 uploads.submit；查看提交要 uploads.submit 或看提交的权限；查询流水要看流水的权限；都没有不能建', () => {
    assert.deepEqual(creatableScopes(perms(['uploads.submit'], 'own')), ['uploads.write', 'uploads.read'])
    assert.deepEqual(creatableScopes(perms([], 'own')), ['uploads.read'])
    assert.deepEqual(creatableScopes(perms([], 'all')), ['uploads.read'])
    assert.deepEqual(creatableScopes(perms([], 'none')), [])
    // 没有流水权限的人看不到「查询流水」；有的（看自己的、看全部的都算）才有
    assert.equal(creatableScopes(perms(['uploads.submit'], 'own')).includes('income.read'), false)
    assert.deepEqual(creatableScopes(perms(['uploads.submit'], 'own', 'own')), ['uploads.write', 'uploads.read', 'income.read'])
    assert.deepEqual(creatableScopes(perms([], 'none', 'all')), ['income.read'])
  })

  test('新建时要发的范围：上传二选一或不选，查询流水单独勾；一项都不选不能建', () => {
    assert.deepEqual(createScopes('uploads.write', true), ['uploads.write', 'income.read'])
    assert.deepEqual(createScopes('uploads.read', false), ['uploads.read'])
    assert.deepEqual(createScopes(null, true), ['income.read'])
    assert.deepEqual(createScopes(null, false), [])
  })

  test('范围一格：权限被撤了的标出来，被包含的还在时补上', () => {
    assert.deepEqual(
      scopeItems(token({})).map((i) => [i.label, i.lost, i.implied]),
      [['准备和提交上传', false, false]],
    )
    assert.deepEqual(
      scopeItems(token({ effective_scopes: ['uploads.read'] })).map((i) => [i.label, i.lost, i.implied]),
      [
        ['准备和提交上传', true, false],
        ['查看提交', false, true],
      ],
    )
    assert.deepEqual(
      scopeItems(token({ effective_scopes: [] })).map((i) => [i.label, i.lost]),
      [['准备和提交上传', true]],
    )
    // 几个范围并列：照声明的先后；看流水的权限被撤了只标那一项
    assert.deepEqual(
      scopeItems(token({ scopes: ['uploads.write', 'income.read'], effective_scopes: ['uploads.read', 'uploads.write'] })).map((i) => [i.label, i.lost, i.implied]),
      [
        ['准备和提交上传', false, false],
        ['查询流水', true, false],
      ],
    )
    // 吊销、过期的有效范围本来就是空的：不算被撤
    assert.deepEqual(
      scopeItems(token({ status: 'revoked', effective_scopes: [] })).map((i) => i.lost),
      [false],
    )
  })

  test('有效的个数、吊销原因、认出是哪一个', () => {
    assert.equal(activeCount([token({}), token({ status: 'expired' }), token({ status: 'revoked' }), token({})]), 2)
    assert.deepEqual(
      ['self', 'admin', 'password_changed', 'password_reset', 'totp_reset', 'totp_disabled', 'forced_logout', 'user_disabled', 'later', null].map(reasonText),
      ['本人吊销', '管理员吊销', '改密码', '重置密码', '重置双因素身份认证', '停用双因素身份认证', '强制退出', '账号停用', 'later', ''],
    )
    assert.equal(tokenLabel('工作站', 'arris_pat_Ab3dEf9h'), '工作站（arris_pat_Ab3dEf9h…）')
  })

  test('新建：名称的检查、服务端的错误落在哪', () => {
    assert.equal(checkTokenName('  工作站 '), null)
    assert.equal(checkTokenName('   '), '请填名称')
    assert.equal(checkTokenName('字'.repeat(61)), '最多 60 个字')
    assert.equal(checkTokenName('a\u0007b'), '不能有控制字符')
    assert.deepEqual(
      ['bad_token_name', 'bad_scopes', 'forbidden', 'bad_expiry', 'totp_not_enabled', 'token_limit', 'x'].map(createErrorTarget),
      ['name', 'scope', 'scope', 'expiry', 'totp', 'form', 'form'],
    )
  })
})
