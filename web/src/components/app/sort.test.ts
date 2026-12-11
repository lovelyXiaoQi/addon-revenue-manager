import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { ariaSort, compareValues, formatSort, nextSort, parseSort, sameSort, sortRows, sortedAs, writeSortParam } from './sort.ts'

describe('点表头', () => {
  test('点当前的列换方向；点别的列用这一列的默认方向', () => {
    assert.deepEqual(nextSort(null, 'last'), { key: 'last', dir: 'desc' })
    assert.deepEqual(nextSort({ key: 'last', dir: 'desc' }, 'last'), { key: 'last', dir: 'asc' })
    assert.deepEqual(nextSort({ key: 'last', dir: 'asc' }, 'last'), { key: 'last', dir: 'desc' })
    assert.deepEqual(nextSort({ key: 'last', dir: 'asc' }, 'name', 'asc'), { key: 'name', dir: 'asc' })
  })
  test('表头的状态', () => {
    assert.equal(sortedAs({ key: 'a', dir: 'asc' }, 'a'), 'asc')
    assert.equal(sortedAs({ key: 'a', dir: 'asc' }, 'b'), false)
    assert.equal(sortedAs(null, 'b'), false)
    assert.equal(ariaSort('asc'), 'ascending')
    assert.equal(ariaSort('desc'), 'descending')
    assert.equal(ariaSort(false), 'none')
  })
})

describe('排序', () => {
  const rows = [
    { id: 1, n: 30, name: '组件10' },
    { id: 2, n: null, name: '组件2' },
    { id: 3, n: 10, name: '甲' },
    { id: 4, n: 30, name: '组件1' },
    { id: 5, n: Number.NaN, name: '' },
  ]
  const by = (key: 'n' | 'name') => (row: (typeof rows)[number]) => row[key]
  test('数字升降；相等的保持原来的先后；空值始终在最后', () => {
    assert.deepEqual(sortRows(rows, { key: 'n', dir: 'asc' }, (r) => by('n')(r)).map((r) => r.id), [3, 1, 4, 2, 5])
    assert.deepEqual(sortRows(rows, { key: 'n', dir: 'desc' }, (r) => by('n')(r)).map((r) => r.id), [1, 4, 3, 2, 5])
  })
  test('文字按中文规则，数字部分按数值', () => {
    const ids = sortRows(rows.slice(0, 4), { key: 'name', dir: 'asc' }, (r) => by('name')(r)).map((r) => r.name)
    assert.deepEqual(ids.filter((n) => n.startsWith('组件')), ['组件1', '组件2', '组件10'])
  })
  test('值相等时按稳定的编号打破平局', () => {
    const tied = [
      { id: 9, t: 5 },
      { id: 2, t: 5 },
      { id: 4, t: 7 },
    ]
    assert.deepEqual(sortRows(tied, { key: 't', dir: 'desc' }, (r) => r.t, (r) => r.id).map((r) => r.id), [4, 2, 9])
    assert.deepEqual(sortRows(tied, { key: 't', dir: 'asc' }, (r) => r.t, (r) => r.id).map((r) => r.id), [2, 9, 4])
  })
  test('不改原数组', () => {
    const copy = rows.map((r) => r.id)
    sortRows(rows, { key: 'n', dir: 'desc' }, (r) => r.n)
    assert.deepEqual(rows.map((r) => r.id), copy)
  })
  test('比较：数字在文字前面，空值最后', () => {
    assert.ok(compareValues(1, 'a') < 0)
    assert.ok(compareValues('a', 1) > 0)
    assert.ok(compareValues(null, 1) > 0)
    assert.equal(compareValues(undefined, null), 0)
    assert.equal(compareValues(2, 2), 0)
  })
})

describe('地址栏里的排序', () => {
  const columns = { name: 'asc', net: 'desc' } as const
  test('「列.方向」；只写列名用这一列第一次点的方向；认不出的、这张表此刻没有的列按默认', () => {
    assert.deepEqual(parseSort('net.asc', columns), { key: 'net', dir: 'asc' })
    assert.deepEqual(parseSort('name', columns), { key: 'name', dir: 'asc' })
    assert.deepEqual(parseSort('net', columns), { key: 'net', dir: 'desc' })
    assert.equal(parseSort(null, columns), null)
    assert.equal(parseSort('', columns), null)
    assert.equal(parseSort('orders.desc', columns), null)
    assert.equal(parseSort('net.up', columns), null)
    assert.equal(parseSort('net.desc.x', columns), null)
    assert.equal(parseSort('toString', columns), null)
    assert.equal(formatSort({ key: 'net', dir: 'desc' }), 'net.desc')
  })
  test('写回地址栏：和页面默认一样时去掉，别的参数原样留着', () => {
    const params = new URLSearchParams('tab=components&records_sort=name.asc')
    assert.equal(writeSortParam(params, 'records_sort', { key: 'net', dir: 'desc' }, null).toString(), 'tab=components&records_sort=net.desc')
    assert.equal(writeSortParam(params, 'records_sort', { key: 'net', dir: 'desc' }, { key: 'net', dir: 'desc' }).toString(), 'tab=components')
    assert.equal(params.toString(), 'tab=components&records_sort=name.asc')
    assert.equal(sameSort(null, null), true)
    assert.equal(sameSort({ key: 'a', dir: 'asc' }, null), false)
    assert.equal(sameSort({ key: 'a', dir: 'asc' }, { key: 'a', dir: 'desc' }), false)
  })
})
