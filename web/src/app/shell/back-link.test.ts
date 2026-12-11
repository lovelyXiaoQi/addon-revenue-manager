import assert from 'node:assert/strict'
import { test } from 'node:test'

import { backHref, nextBackMemory, type BackMemory, type Visit } from './back-link.ts'

/** 按顺序走过这些地址，返回最后一页的返回链接（最后一页的 backTo 由调用方给）。 */
function walk(steps: { visit: Visit; backTo?: string }[]): string | null {
  let memory: BackMemory = null
  let previous: Visit | null = null
  for (const step of steps) {
    if (previous && previous.pathname !== step.visit.pathname) memory = nextBackMemory(previous, memory, step.backTo)
    else if (!previous) memory = null
    previous = step.visit
  }
  const last = steps.at(-1)
  return last?.backTo ? backHref(last.backTo, memory) : null
}

test('从列表点进来：返回时带上列表的筛选', () => {
  assert.equal(
    walk([
      { visit: { pathname: '/components', search: '?q=%E8%8A%B1&account=2' } },
      { visit: { pathname: '/components/7', search: '?q=%E8%8A%B1&account=2' }, backTo: '/components' },
    ]),
    '/components?q=%E8%8A%B1&account=2',
  )
})

test('直接打开详情页：返回不带参数的列表', () => {
  assert.equal(walk([{ visit: { pathname: '/components/7', search: '?q=x' }, backTo: '/components' }]), '/components')
})

test('从别的页面链过来：返回不带参数的列表', () => {
  assert.equal(
    walk([
      { visit: { pathname: '/components', search: '?q=x' } },
      { visit: { pathname: '/', search: '' } },
      { visit: { pathname: '/components/7', search: '' }, backTo: '/components' },
    ]),
    '/components',
  )
})

test('在同一个列表下的详情之间切换：保留记下的参数', () => {
  assert.equal(
    walk([
      { visit: { pathname: '/periods', search: '?year=2026' } },
      { visit: { pathname: '/periods/3', search: '' }, backTo: '/periods' },
      { visit: { pathname: '/periods/4', search: '?tab=members' }, backTo: '/periods' },
    ]),
    '/periods?year=2026',
  )
})

test('别的列表的详情不沿用', () => {
  assert.equal(
    walk([
      { visit: { pathname: '/periods', search: '?year=2026' } },
      { visit: { pathname: '/periods/3', search: '' }, backTo: '/periods' },
      { visit: { pathname: '/members/2', search: '' }, backTo: '/members' },
    ]),
    '/members',
  )
})

test('没有筛选的列表：返回的就是列表本身', () => {
  assert.equal(
    walk([
      { visit: { pathname: '/periods', search: '' } },
      { visit: { pathname: '/periods/3', search: '' }, backTo: '/periods' },
    ]),
    '/periods',
  )
})

test('没有返回链接的页面什么都不记', () => {
  assert.equal(nextBackMemory({ pathname: '/components', search: '?q=x' }, null, undefined), null)
  assert.equal(backHref('/periods', { to: '/components', search: '?q=x' }), '/periods')
})

test('路径永远是路由里写死的那个，记下的只能是 ? 开头的查询串', () => {
  assert.equal(backHref('/components', { to: '/components', search: '?q=//evil.example' }), '/components?q=//evil.example')
  assert.equal(backHref('/components', { to: '/components', search: '' }), '/components')
  for (const search of ['//evil.example', '/../..//evil.example', '\\evil.example', '#x', 'x']) {
    assert.equal(backHref('/components', { to: '/components', search }), '/components', search)
  }
})
