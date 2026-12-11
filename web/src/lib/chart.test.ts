import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { dayRange } from './bjtime.ts'
import { axisTicks, dayTickIndexes, niceTop, tickStep } from './chart.ts'

describe('纵轴', () => {
  test('上限让最高柱约占 92%', () => {
    assert.equal(niceTop(204_000), 220_000)
    assert.equal(niceTop(112_100), 120_000)
    assert.equal(niceTop(213_400), 230_000)
    assert.equal(niceTop(5), 6)
    assert.equal(niceTop(0), 0)
    assert.equal(niceTop(-3), 0)
    for (const max of [1, 9, 99, 101, 919, 92_000, 999_999]) assert.ok(niceTop(max) >= max, String(max))
  })

  test('刻度', () => {
    assert.equal(tickStep(220_000), 100_000)
    assert.equal(tickStep(120_000), 50_000)
    assert.equal(tickStep(6), 2)
    assert.deepEqual(axisTicks(220_000), [100_000, 200_000])
    assert.deepEqual(axisTicks(120_000), [50_000, 100_000])
    assert.deepEqual(axisTicks(0), [])
  })
})

describe('横轴日期标签', () => {
  test('一个结算期：与稿 A 相同', () => {
    const days = dayRange('2026-10-23', '2026-11-21')
    assert.deepEqual(
      dayTickIndexes(days).map((i) => days[i]),
      ['2026-10-23', '2026-11-01', '2026-11-11', '2026-11-21'],
    )
  })

  test('近 90 天只标月初，离最后一天太近的让位', () => {
    const days = dayRange('2026-09-09', '2026-12-07')
    assert.equal(days.length, 90)
    assert.deepEqual(
      dayTickIndexes(days).map((i) => days[i]),
      ['2026-09-09', '2026-10-01', '2026-11-01', '2026-12-07'],
    )
  })

  test('边界', () => {
    assert.deepEqual(dayTickIndexes([]), [])
    assert.deepEqual(dayTickIndexes(['2026-12-07']), [0])
    assert.deepEqual(dayTickIndexes(['2026-12-06', '2026-12-07']), [0, 1])
  })
})
