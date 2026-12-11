import assert from 'node:assert/strict'
import { test } from 'node:test'

import { deleteAllPlan, deleteOnePlan, deleteProgressText } from './upload-model.ts'

test('删除一份：标题是编号和作品名（没填作品名的只写编号），后果一句', () => {
  assert.deepEqual(deleteOnePlan({ id: 27, title: '田园厨房' }), { title: '删除 #27「田园厨房」', consequence: '删除后不可恢复。' })
  assert.equal(deleteOnePlan({ id: 20, title: '' }).title, '删除 #20')
})

test('全部删除：审批人在「全部」视图下删所有人的，否则只删自己的；列表没取完时份数是下限', () => {
  assert.deepEqual(deleteAllPlan(5, false, true), { title: '删除全部已撤销的提交', consequence: '所有人的已撤销提交共 5 份，删除后不可恢复。' })
  assert.deepEqual(deleteAllPlan(3, false, false), { title: '删除我的已撤销提交', consequence: '我的已撤销提交共 3 份，删除后不可恢复。' })
  assert.equal(deleteAllPlan(30, true, false).consequence, '我的已撤销提交至少 30 份，删除后不可恢复。')
})

test('进度：已删 / 总共（总共按 已删 + remaining，不会比已删少）', () => {
  assert.equal(deleteProgressText({ done: 2, total: 5 }), '已删除 2 / 5')
  assert.equal(deleteProgressText({ done: 4, total: 3 }), '已删除 4 / 4')
})
