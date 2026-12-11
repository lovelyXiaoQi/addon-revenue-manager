import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { QqBinding } from '@/types/auth'

import { QQ_CODE_TTL_SECONDS, newBindings, qqBindSentence, qqCodeDeadline, qqSceneLabel } from './qq-model.ts'

const AT_MS = 1_796_620_200_000
const AT = AT_MS / 1000

const binding = (id: number, over: Partial<QqBinding> = {}): QqBinding => ({ id, scene: 'group', nickname: '老板', created_at: AT - 600, ...over })

describe('QQ 绑定', () => {
  test('绑定码的截止时刻：收到回答的时刻加 expires_in，不看本机时钟准不准', () => {
    assert.equal(qqCodeDeadline(QQ_CODE_TTL_SECONDS, AT_MS), AT_MS + 300_000)
    assert.equal(qqCodeDeadline(298, AT_MS), AT_MS + 298_000)
    // 本机时钟差得再多也一样（只用两段时长相加）
    assert.equal(qqCodeDeadline(298, AT_MS + 3_600_000) - (AT_MS + 3_600_000), 298_000)
    assert.equal(qqCodeDeadline(-5, AT_MS), AT_MS)
  })

  test('群里要发的那一句只有码本身', () => {
    assert.equal(qqBindSentence('12345678'), '@机器人 绑定 12345678')
  })

  test('场景：群、单聊；后端以后加的原样给出', () => {
    assert.equal(qqSceneLabel('group'), '群')
    assert.equal(qqSceneLabel('c2c'), '单聊')
    assert.equal(qqSceneLabel('guild'), 'guild')
  })

  test('生成码之后新出现的绑定：已有的不算，解绑掉的也不算', () => {
    const known = new Set([3, 4])
    assert.deepEqual(newBindings(known, [binding(3), binding(4)]), [])
    assert.deepEqual(newBindings(known, [binding(3)]), [])
    assert.deepEqual(
      newBindings(known, [binding(3), binding(4), binding(7, { nickname: '' })]).map((b) => b.id),
      [7],
    )
  })
})
