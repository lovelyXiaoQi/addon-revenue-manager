import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  clampDay,
  clampRange,
  compareMonth,
  dayAriaLabel,
  dayDisabled,
  dayShortcuts,
  inRange,
  lastDayOfMonth,
  monthGrid,
  monthOf,
  monthTitle,
  moveFocus,
  orderRange,
  rangeButtonText,
  rangeDays,
  rangeShortcuts,
  shiftMonth,
  weekColumn,
} from './calendar.ts'

describe('月份', () => {
  test('挪月份跨年；先后', () => {
    assert.deepEqual(shiftMonth({ year: 2026, month: 12 }, 1), { year: 2027, month: 1 })
    assert.deepEqual(shiftMonth({ year: 2026, month: 1 }, -1), { year: 2025, month: 12 })
    assert.deepEqual(shiftMonth({ year: 2026, month: 3 }, -14), { year: 2025, month: 1 })
    assert.deepEqual(shiftMonth({ year: 2026, month: 3 }, 12), { year: 2027, month: 3 })
    assert.ok(compareMonth({ year: 2026, month: 1 }, { year: 2025, month: 12 }) > 0)
    assert.equal(compareMonth({ year: 2026, month: 5 }, { year: 2026, month: 5 }), 0)
    assert.deepEqual(monthOf('2026-12-07'), { year: 2026, month: 12 })
    assert.equal(monthTitle({ year: 2026, month: 12 }), '2026 年 12 月')
    assert.equal(lastDayOfMonth({ year: 2028, month: 2 }), '2028-02-29')
  })

  test('网格固定 6 行 × 7 列，周一开头，前后用邻月补齐', () => {
    // 2026-12-01 是周二
    const grid = monthGrid({ year: 2026, month: 12 })
    assert.equal(grid.length, 6)
    assert.ok(grid.every((row) => row.length === 7))
    assert.deepEqual(grid[0]?.[0], { day: '2026-11-30', inMonth: false })
    assert.deepEqual(grid[0]?.[1], { day: '2026-12-01', inMonth: true })
    assert.deepEqual(grid[4]?.[3], { day: '2026-12-31', inMonth: true })
    assert.deepEqual(grid[5]?.[6], { day: '2027-01-10', inMonth: false })
    assert.equal(grid.flat().filter((c) => c.inMonth).length, 31)
    // 每一列都是同一个星期几
    for (const row of grid) row.forEach((cell, col) => assert.equal(weekColumn(cell.day), col))
  })

  test('月初正好是周一时第一行就是这个月', () => {
    // 2026-06-01 是周一
    const grid = monthGrid({ year: 2026, month: 6 })
    assert.deepEqual(grid[0]?.[0], { day: '2026-06-01', inMonth: true })
  })

  test('闰年二月', () => {
    assert.equal(monthGrid({ year: 2028, month: 2 }).flat().filter((c) => c.inMonth).length, 29)
    assert.equal(monthGrid({ year: 2026, month: 2 }).flat().filter((c) => c.inMonth).length, 28)
  })
})

describe('范围', () => {
  test('先点晚的也排成先后；含两端', () => {
    assert.deepEqual(orderRange('2026-12-07', '2026-12-01'), { from: '2026-12-01', to: '2026-12-07' })
    assert.deepEqual(orderRange('2026-12-01', '2026-12-01'), { from: '2026-12-01', to: '2026-12-01' })
    const r = { from: '2026-11-30', to: '2026-12-02' }
    assert.equal(inRange('2026-11-30', r), true)
    assert.equal(inRange('2026-12-02', r), true)
    assert.equal(inRange('2026-12-03', r), false)
    assert.equal(rangeDays(r), 3)
  })

  test('不能选的日子：早于 min、晚于 max；点了开始日后离它太远的', () => {
    const limits = { min: '2026-01-01', max: '2026-12-07', maxDays: 7 }
    assert.equal(dayDisabled('2025-12-31', limits), true)
    assert.equal(dayDisabled('2026-12-08', limits), true)
    assert.equal(dayDisabled('2026-12-07', limits), false)
    // 11-25 到 12-01 正好 7 天，11-24 起就是 8 天
    assert.equal(dayDisabled('2026-11-25', limits, '2026-12-01'), false)
    assert.equal(dayDisabled('2026-11-24', limits, '2026-12-01'), true)
    assert.equal(dayDisabled('2026-11-26', limits, '2026-12-02'), false)
    assert.equal(dayDisabled('2026-12-07', limits, '2026-12-01'), false)
    assert.equal(dayDisabled('2026-12-07', {}, '2026-01-01'), false)
  })

  test('收进能选的范围：截到 max、从 min 起、超过最多天数的从后往前留', () => {
    assert.deepEqual(clampRange({ from: '2026-11-23', to: '2026-12-22' }, { max: '2026-12-07' }), { from: '2026-11-23', to: '2026-12-07' })
    assert.deepEqual(clampRange({ from: '2025-12-01', to: '2026-01-10' }, { min: '2026-01-01' }), { from: '2026-01-01', to: '2026-01-10' })
    assert.equal(clampRange({ from: '2026-12-10', to: '2026-12-20' }, { max: '2026-12-07' }), null)
    assert.deepEqual(clampRange({ from: '2026-01-01', to: '2026-12-31' }, { maxDays: 30 }), { from: '2026-12-02', to: '2026-12-31' })
  })
})

describe('快捷项', () => {
  // 结算日 = 当月天数 − 9：2026-12 是 11-22 至 12-22，2026-11 是 10-23 至 11-21，2026-10 是 09-22 至 10-22
  const periods = [
    { start_day: '2026-11-22', end_day: '2026-12-22' },
    { start_day: '2026-10-23', end_day: '2026-11-21' },
    { start_day: '2026-09-22', end_day: '2026-10-22' },
  ]

  test('今天、近 7 天、近 30 天都含今天；本结算期截到今天，上一结算期是完整的一期', () => {
    const list = rangeShortcuts('2026-12-07', periods, { max: '2026-12-07' })
    assert.deepEqual(
      list.map((s) => [s.key, s.label, s.range.from, s.range.to]),
      [
        ['today', '今天', '2026-12-07', '2026-12-07'],
        ['7d', '近 7 天', '2026-12-01', '2026-12-07'],
        ['30d', '近 30 天', '2026-11-08', '2026-12-07'],
        ['period', '本结算期', '2026-11-22', '2026-12-07'],
        ['previousPeriod', '上一结算期', '2026-10-23', '2026-11-21'],
      ],
    )
  })

  test('没有结算期数据（没给、一期都没有）时不列本结算期、上一结算期', () => {
    assert.deepEqual(rangeShortcuts('2026-12-07', null).map((s) => s.key), ['today', '7d', '30d'])
    assert.deepEqual(rangeShortcuts('2026-12-07', []).map((s) => s.key), ['today', '7d', '30d'])
  })

  test('今天不在任何一期里：没有本结算期，上一结算期是结束得最晚的那一期', () => {
    const list = rangeShortcuts('2027-01-05', periods)
    assert.deepEqual(list.map((s) => s.key), ['today', '7d', '30d', 'previousPeriod'])
    assert.deepEqual(list.at(-1)?.range, { from: '2026-11-22', to: '2026-12-22' })
  })

  test('只有本期、没有更早的：不列上一结算期；结算日当天本期就是完整的一期', () => {
    const only = [{ start_day: '2026-11-22', end_day: '2026-12-22' }]
    assert.deepEqual(rangeShortcuts('2026-12-07', only).map((s) => s.key), ['today', '7d', '30d', 'period'])
    assert.deepEqual(rangeShortcuts('2026-12-22', only).find((s) => s.key === 'period')?.range, { from: '2026-11-22', to: '2026-12-22' })
  })

  test('跨年：近 30 天从去年开始', () => {
    assert.deepEqual(rangeShortcuts('2027-01-05', null).find((s) => s.key === '30d')?.range, { from: '2026-12-07', to: '2027-01-05' })
  })
})

describe('键盘', () => {
  test('左右一天、上下一周，跨月跨年', () => {
    assert.equal(moveFocus('2026-12-01', 'ArrowLeft'), '2026-11-30')
    assert.equal(moveFocus('2026-12-31', 'ArrowRight'), '2027-01-01')
    assert.equal(moveFocus('2026-12-03', 'ArrowUp'), '2026-11-26')
    assert.equal(moveFocus('2026-12-28', 'ArrowDown'), '2027-01-04')
  })

  test('Home / End 到这一周的周一、周日', () => {
    // 2026-12-09 是周三
    assert.equal(moveFocus('2026-12-09', 'Home'), '2026-12-07')
    assert.equal(moveFocus('2026-12-09', 'End'), '2026-12-13')
    assert.equal(moveFocus('2026-12-13', 'End'), '2026-12-13')
  })

  test('PageUp / PageDown 上下一个月的同一天，没有这一天落到月底；加 Shift 是一年', () => {
    assert.equal(moveFocus('2026-03-31', 'PageUp'), '2026-02-28')
    assert.equal(moveFocus('2026-01-31', 'PageDown'), '2026-02-28')
    assert.equal(moveFocus('2026-12-15', 'PageDown'), '2027-01-15')
    assert.equal(moveFocus('2028-02-29', 'PageUp', true), '2027-02-28')
    assert.equal(moveFocus('2026-12-15', 'Enter'), null)
  })

  test('焦点拉回能选的范围', () => {
    assert.equal(clampDay('2026-12-20', { max: '2026-12-07' }), '2026-12-07')
    assert.equal(clampDay('2025-01-01', { min: '2026-01-01' }), '2026-01-01')
    assert.equal(clampDay('2026-06-01', { min: '2026-01-01', max: '2026-12-07' }), '2026-06-01')
  })
})

describe('写法', () => {
  test('按钮上的字：两头、一头、同一天、没有；跨年写全', () => {
    const today = '2026-12-07'
    assert.equal(rangeButtonText('2026-10-23', '2026-11-22', today), '10-23 至 11-22')
    assert.equal(rangeButtonText('2026-11-22', '2026-10-23', today), '10-23 至 11-22')
    assert.equal(rangeButtonText('2025-12-23', '2026-01-22', today), '2025-12-23 至 2026-01-22')
    assert.equal(rangeButtonText('2026-12-01', '', today), '12-01 起')
    assert.equal(rangeButtonText('', '2026-12-07', today), '到 12-07 为止')
    assert.equal(rangeButtonText('2026-12-07', '2026-12-07', today), '12-07')
    assert.equal(rangeButtonText('2025-03-01', '', today), '2025-03-01 起')
    assert.equal(rangeButtonText('', '', today), '')
    assert.equal(rangeButtonText('不对', '2026-13-01', today), '')
  })

  test('读屏读的一天', () => {
    assert.equal(dayAriaLabel('2026-12-07'), '2026 年 12 月 7 日 周一')
    assert.equal(dayAriaLabel('2026-12-13'), '2026 年 12 月 13 日 周日')
  })
})

describe('选一个日子的快捷项', () => {
  const periods = [
    { start_day: '2026-11-22', end_day: '2026-12-22' },
    { start_day: '2026-10-23', end_day: '2026-11-21' },
  ]

  test('按场景给的几项、先后照给的；本结算期第一天、下一结算期第一天用结算期数据', () => {
    assert.deepEqual(
      dayShortcuts('2026-12-07', ['today', 'periodStart', 'nextPeriodStart'], {}, periods).map((s) => [s.label, s.day]),
      [
        ['今天', '2026-12-07'],
        ['本结算期第一天', '2026-11-22'],
        ['下一结算期第一天', '2026-12-23'],
      ],
    )
    assert.deepEqual(dayShortcuts('2026-12-07', ['today', 'yesterday', 'tomorrow']).map((s) => s.day), ['2026-12-07', '2026-12-06', '2026-12-08'])
  })

  test('没有结算期数据时按规则算（结算日 = 当月天数 − 9）', () => {
    assert.deepEqual(dayShortcuts('2026-12-07', ['periodStart', 'nextPeriodStart']).map((s) => s.day), ['2026-11-22', '2026-12-23'])
    // 结算日之后的一天算下个月的结算期：2026-12-23 属于 2027-01 结算期（12-23 至 2027-01-22）
    assert.deepEqual(dayShortcuts('2026-12-23', ['periodStart', 'nextPeriodStart']).map((s) => s.day), ['2026-12-23', '2027-01-23'])
  })

  test('点不了的日子不列', () => {
    assert.deepEqual(dayShortcuts('2026-12-07', ['today', 'yesterday'], { min: '2026-12-07' }).map((s) => s.key), ['today'])
    assert.deepEqual(dayShortcuts('2026-12-07', ['today', 'tomorrow'], { min: '2026-12-08', max: '2027-03-07' }).map((s) => s.key), ['tomorrow'])
  })
})
