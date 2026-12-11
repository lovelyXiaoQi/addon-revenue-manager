/*
 * 表格上方即时搜索的匹配（search.ts）。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { matchesQuery, normalizeQuery } from './search.ts'

describe('即时搜索', () => {
  test('全角数字、空白、大小写不影响；空的都匹配', () => {
    assert.equal(normalizeQuery(' ４６２０ 9155 Abc '), '46209155abc')
    assert.equal(matchesQuery('', '齿轮工坊'), true)
    assert.equal(matchesQuery('   ', '齿轮工坊'), true)
  })
  test('名称或作品 ID 任何一个包含就算；复制来的带空格的 ID 也认', () => {
    assert.equal(matchesQuery('齿轮', '齿轮工坊', '4620358102664791375'), true)
    assert.equal(matchesQuery('4620 3581', '齿轮工坊', '4620358102664791375'), true)
    assert.equal(matchesQuery('９１３７５', '齿轮工坊', '4620358102664791375'), true)
    assert.equal(matchesQuery('矿业', '齿轮工坊', '4620358102664791375'), false)
    assert.equal(matchesQuery('x', null, undefined), false)
  })
})
