import assert from 'node:assert/strict'
import { test } from 'node:test'

import { readFailedText } from './failure-text.ts'

test('读取××失败：带代号、不带代号', () => {
  assert.equal(readFailedText('打款记录', 'http_502'), '读取打款记录失败（http_502）')
  assert.equal(readFailedText('打款记录', null), '读取打款记录失败')
})

test('××以字母、数字开头或结尾时和汉字之间空一格', () => {
  assert.equal(readFailedText('QQ 绑定', null), '读取 QQ 绑定失败')
  assert.equal(readFailedText('QQ 机器人', 'HTTP 500'), '读取 QQ 机器人失败（HTTP 500）')
  assert.equal(readFailedText('网易 API', null), '读取网易 API 失败')
})
