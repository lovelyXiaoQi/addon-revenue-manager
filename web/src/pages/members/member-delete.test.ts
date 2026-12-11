import assert from 'node:assert/strict'
import { test } from 'node:test'

import { memberBlockerLabels, memberDeletedText, memberDeletePlan } from './members-model.ts'

test('不能删的原因写成短词，按服务端给的顺序；不认识的代号原样', () => {
  assert.deepEqual(memberBlockerLabels(['shares', 'earned', 'payments']), ['在分成比例里', '有应得', '有打款'])
  assert.deepEqual(memberBlockerLabels(['payments', 'later']), ['有打款', 'later'])
  assert.deepEqual(memberBlockerLabels([]), [])
})

test('删除的确认：绑定了账号写解除几个账号的绑定，负责组件写几个组件不再有负责人；都没有只写不可恢复', () => {
  assert.deepEqual(memberDeletePlan('成员戊', 1, 0), { title: '删除「成员戊」', consequence: '解除 1 个账号的绑定；删除后不可恢复。' })
  assert.equal(memberDeletePlan('成员辛', 2, 3).consequence, '解除 2 个账号的绑定，3 个组件不再有负责人；删除后不可恢复。')
  assert.equal(memberDeletePlan('成员辛', 0, 0).consequence, '删除后不可恢复。')
})

test('删掉之后的提示带出解除了绑定的账号', () => {
  assert.equal(memberDeletedText('成员戊', { unbound_accounts: [{ id: 8, username: 'wu' }] }), '已删除「成员戊」，已解除 wu 的绑定')
  assert.equal(memberDeletedText('成员辛', { unbound_accounts: [] }), '已删除「成员辛」')
})
