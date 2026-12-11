import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  addDays,
  clockOf,
  dayFromNumber,
  dayNumber,
  dayOf,
  dayRange,
  daysBetween,
  daysInMonth,
  isDay,
  parsePeriodLabel,
  periodLabel,
  periodOfDay,
  periodRange,
  settlementDay,
  startOfDay,
  weekdayOf,
} from './bjtime.ts'

describe('北京日期', () => {
  test('与 1970-01-01 起的天数互换', () => {
    assert.equal(dayNumber('1970-01-01'), 0)
    assert.equal(dayNumber('2026-12-07'), 20_794)
    assert.equal(dayFromNumber(20_794), '2026-12-07')
    for (const day of ['2000-02-29', '2024-12-31', '2026-03-01', '1999-12-31', '2100-03-01']) {
      assert.equal(dayFromNumber(dayNumber(day)), day)
    }
  })

  test('校验格式和日子是否存在', () => {
    assert.ok(isDay('2024-02-29'))
    assert.ok(!isDay('2026-02-29'))
    assert.ok(!isDay('2026-13-01'))
    assert.ok(!isDay('2026-1-01'))
    assert.ok(!isDay('2026-01-01T00:00'))
    assert.throws(() => dayNumber('bad'))
  })

  test('加减天数、跨月跨年', () => {
    assert.equal(addDays('2026-11-21', 1), '2026-11-22')
    assert.equal(addDays('2026-12-31', 1), '2027-01-01')
    assert.equal(addDays('2024-03-01', -1), '2024-02-29')
    assert.equal(daysBetween('2026-11-09', '2026-12-07'), 28)
    assert.equal(daysBetween('2026-12-07', '2026-11-09'), -28)
    assert.deepEqual(dayRange('2026-12-30', '2027-01-02'), ['2026-12-30', '2026-12-31', '2027-01-01', '2027-01-02'])
    assert.deepEqual(dayRange('2026-12-02', '2026-12-01'), [])
  })

  test('时刻与日期', () => {
    const now = 1_796_620_200 // 2026-12-07 13:10 北京时间
    assert.equal(dayOf(now), '2026-12-07')
    assert.deepEqual(clockOf(now), { hour: 13, minute: 10, second: 0 })
    assert.equal(startOfDay('2026-12-07'), now - 13 * 3600 - 10 * 60)
    // 北京时间 00:00 前后一秒
    assert.equal(dayOf(startOfDay('2026-12-08') - 1), '2026-12-07')
    assert.equal(dayOf(startOfDay('2026-12-08')), '2026-12-08')
  })

  test('星期', () => {
    assert.equal(weekdayOf('1970-01-01'), 4)
    assert.equal(weekdayOf('2026-11-07'), 6)
    assert.equal(weekdayOf('2026-12-07'), 1)
    assert.equal(weekdayOf('1969-12-28'), 0)
  })
})

describe('结算期（与 internal/ledger 一致）', () => {
  test('结算日 = 当月天数 − 9', () => {
    assert.equal(daysInMonth(2026, 11), 30)
    assert.equal(settlementDay(2026, 11), 21)
    assert.equal(settlementDay(2026, 2), 19)
    assert.equal(settlementDay(2024, 2), 20)
    assert.equal(settlementDay(2026, 12), 22)
  })

  test('起止日期', () => {
    assert.deepEqual(periodRange({ year: 2026, month: 11 }), { start: '2026-10-23', end: '2026-11-21' })
    assert.deepEqual(periodRange({ year: 2026, month: 1 }), { start: '2025-12-23', end: '2026-01-22' })
    assert.deepEqual(periodRange({ year: 2026, month: 3 }), { start: '2026-02-20', end: '2026-03-22' })
  })

  test('某天属于哪个结算期', () => {
    assert.deepEqual(periodOfDay('2026-11-21'), { year: 2026, month: 11 })
    assert.deepEqual(periodOfDay('2026-11-22'), { year: 2026, month: 12 })
    assert.deepEqual(periodOfDay('2026-12-23'), { year: 2027, month: 1 })
  })

  test('名字', () => {
    assert.equal(periodLabel({ year: 2026, month: 9 }), '2026-09')
    assert.deepEqual(parsePeriodLabel('2026-11'), { year: 2026, month: 11 })
    assert.equal(parsePeriodLabel('2026-13'), null)
    assert.equal(parsePeriodLabel('2026-1'), null)
  })
})
