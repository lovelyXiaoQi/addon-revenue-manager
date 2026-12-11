import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  codeForRequest,
  codeProblem,
  normalizeCodeInput,
  normalizeRecoveryInput,
  normalizeTotpInput,
  recoveryCodeCore,
} from './one-time-code.ts'

describe('动态验证码输入', () => {
  test('只留数字，最多 6 位', () => {
    assert.equal(normalizeTotpInput('123456'), '123456')
    assert.equal(normalizeTotpInput('123 456'), '123456')
    assert.equal(normalizeTotpInput('123-456'), '123456')
    assert.equal(normalizeTotpInput(' 12a3b4 '), '1234')
    assert.equal(normalizeTotpInput('1234567890'), '123456')
    assert.equal(normalizeTotpInput(''), '')
  })
  test('全角数字转半角', () => {
    assert.equal(normalizeTotpInput('１２３４５６'), '123456')
    assert.equal(normalizeTotpInput('１２３ ４５６'), '123456')
  })
  test('提交前的检查', () => {
    assert.equal(codeProblem('totp', ''), '请输入动态验证码')
    assert.equal(codeProblem('totp', '   '), '请输入动态验证码')
    assert.equal(codeProblem('totp', '12345'), '动态验证码应为 6 位')
    assert.equal(codeProblem('totp', '123456'), null)
    assert.equal(codeProblem('totp', '123 456'), null)
  })
  test('发给服务端的写法', () => {
    assert.equal(codeForRequest('totp', '123 456'), '123456')
  })
})

describe('恢复码输入', () => {
  test('转小写，只留字母、数字和短横线', () => {
    assert.equal(normalizeRecoveryInput('ABCDE-FGHJK'), 'abcde-fghjk')
    assert.equal(normalizeRecoveryInput(' abcde fghjk '), 'abcdefghjk')
    assert.equal(normalizeRecoveryInput('abc_de.fg'), 'abcdefg')
  })
  test('全角字母数字转半角', () => {
    assert.equal(normalizeRecoveryInput('ＡＢＣ２３－ｆｇ'), 'abc23-fg')
  })
  test('限制长度', () => {
    assert.equal(normalizeRecoveryInput('a'.repeat(40)).length, 16)
  })
  test('核心部分只看字母数字', () => {
    assert.equal(recoveryCodeCore('abcde-fghjk'), 'abcdefghjk')
    assert.equal(recoveryCodeCore('ABCDE FGHJK'), 'abcdefghjk')
  })
  test('提交前的检查', () => {
    assert.equal(codeProblem('recovery', ''), '请输入恢复码')
    assert.equal(codeProblem('recovery', '--'), '请输入恢复码')
    assert.equal(codeProblem('recovery', 'abcde-fghj'), '恢复码应为 10 个字母或数字')
    assert.equal(codeProblem('recovery', 'abcde-fghjk'), null)
    assert.equal(codeProblem('recovery', 'abcdefghjk'), null)
  })
  test('发给服务端的写法：规整成 abcde-fghjk', () => {
    assert.equal(codeForRequest('recovery', 'ABCDEFGHJK'), 'abcde-fghjk')
    assert.equal(codeForRequest('recovery', 'abcde fghjk'), 'abcde-fghjk')
    assert.equal(codeForRequest('recovery', 'abc'), 'abc')
  })
})

test('按种类选规整方式', () => {
  assert.equal(normalizeCodeInput('totp', 'ab12'), '12')
  assert.equal(normalizeCodeInput('recovery', 'AB12'), 'ab12')
})
