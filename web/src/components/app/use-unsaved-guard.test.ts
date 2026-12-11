/*
 * 未保存的修改：什么时候拦、算不算改过（use-unsaved-guard.ts 里跟 React 无关的部分）。
 */
import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { blockReason, formChanged, leavesPage, type GuardEntry } from './use-unsaved-guard.ts'

const at = (pathname: string, search = '') => ({ pathname, search })
const page = (dirty: boolean): GuardEntry => ({ dirty, onPop: null })
const dialog = (dirty: boolean): GuardEntry => ({ dirty, onPop: () => {} })

describe('离开这一页', () => {
  test('换了路径、换了标签页算离开；只改排序、筛选不算', () => {
    assert.equal(leavesPage(at('/system/sync', '?tab=plan'), at('/periods')), true)
    assert.equal(leavesPage(at('/system/sync', '?tab=plan'), at('/system/sync', '?tab=runs')), true)
    assert.equal(leavesPage(at('/system/sync', '?tab=plan'), at('/system/sync', '?tab=plan&sort=next.desc')), false)
    assert.equal(leavesPage(at('/periods/3'), at('/periods/3', '?records_q=齿轮')), false)
  })
})

/** 从拉取计划页的「计划」标签往别处跳。 */
const nav = (historyAction: string, next = at('/periods')) => ({ historyAction, current: at('/system/sync', '?tab=plan'), next })

describe('拦不拦', () => {
  test('页面上的表单改过、要离开：问；没改过：不拦；没离开（换排序）：不拦', () => {
    assert.equal(blockReason([page(true)], nav('PUSH')), 'dirty')
    assert.equal(blockReason([page(true)], nav('POP')), 'dirty')
    assert.equal(blockReason([page(false)], nav('PUSH')), null)
    assert.equal(blockReason([page(true)], nav('REPLACE', at('/system/sync', '?tab=plan&sort=next.desc'))), null)
    assert.equal(blockReason([], nav('PUSH')), null)
  })
  test('开着对话框时后退（手机的返回手势）：交给对话框（等于关闭），不管改没改过', () => {
    assert.equal(blockReason([dialog(false)], nav('POP')), 'pop')
    assert.equal(blockReason([page(true), dialog(true)], nav('POP')), 'pop')
  })
  test('对话框里的表单不拦它自己提交成功后的跳转（PUSH）', () => {
    assert.equal(blockReason([dialog(true)], nav('PUSH', at('/periods/9'))), null)
  })
})

describe('改过没有', () => {
  test('键的先后不算改动；值、增删、挪动、首尾空白都算', () => {
    assert.equal(formChanged({ a: 1, b: 'x' }, { b: 'x', a: 1 }), false)
    assert.equal(formChanged({ a: 1, b: 'x' }, { a: 1, b: 'x ' }), true)
    assert.equal(formChanged([{ name: '增值税' }, { name: '广告' }], [{ name: '广告' }, { name: '增值税' }]), true)
    assert.equal(formChanged(['a'], ['a', 'b']), true)
    assert.equal(formChanged({ member: null, amount: '' }, { member: null, amount: '' }), false)
  })
})
