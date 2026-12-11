import assert from 'node:assert/strict'
import { test } from 'node:test'

import { adjacentYear, readYear, writeYear, yearChoices, yearTotals } from './settlement-model.ts'

const TODAY = '2026-12-07'

test('地址里的年份：没写、写错、晚于 2100 时是今年；2000 年以前的交给服务端（有更早的数据时能打开）', () => {
  assert.equal(readYear(new URLSearchParams(''), TODAY), 2026)
  assert.equal(readYear(new URLSearchParams('year=2025'), TODAY), 2025)
  assert.equal(readYear(new URLSearchParams('year=1999'), TODAY), 1999)
  assert.equal(readYear(new URLSearchParams('year=2101'), TODAY), 2026)
  assert.equal(readYear(new URLSearchParams('year=25'), TODAY), 2026)
})

test('写回地址：今年不写，别的参数原样保留', () => {
  assert.equal(writeYear(new URLSearchParams('year=2025&x=1'), 2026, TODAY).toString(), 'x=1')
  assert.equal(writeYear(new URLSearchParams('x=1'), 2024, TODAY).toString(), 'x=1&year=2024')
})

test('年份下拉：有数据的年份还没取到（或取不到）时今年往前 10 年，地址里更早的也列上', () => {
  const years = yearChoices(TODAY, 2026)
  assert.equal(years.length, 10)
  assert.deepEqual([years[0], years.at(-1)], [2026, 2017])
  assert.equal(yearChoices(TODAY, 2010).at(-1), 2010)
  assert.deepEqual(yearChoices('2003-05-01', 2003), [2003, 2002, 2001, 2000])
  assert.equal(yearChoices(TODAY, 2026, null).length, 10)
})

test('年份下拉以实际数据为准：有结算期或打款的年份，加上今年；中间没数据的年份不列', () => {
  assert.deepEqual(yearChoices(TODAY, 2026, [2026, 2025, 2024, 2023]), [2026, 2025, 2024, 2023])
  assert.deepEqual(yearChoices(TODAY, 2026, [2026, 2022]), [2026, 2022])
  // 已经建了明年的结算期（结算期按所属的年份算）
  assert.deepEqual(yearChoices(TODAY, 2026, [2027, 2026]), [2027, 2026])
  // 还没有任何数据：只有今年；地址里带来的年份照样列上
  assert.deepEqual(yearChoices(TODAY, 2026, []), [2026])
  assert.deepEqual(yearChoices(TODAY, 2020, [2026]), [2026, 2020])
  // 有 2000 年以前的数据时也列出来
  assert.deepEqual(yearChoices(TODAY, 2026, [2026, 1998]), [2026, 1998])
})

test('‹ › 换到相邻的有数据的年份，到头了停用', () => {
  const choices = [2027, 2026, 2024, 2023]
  assert.equal(adjacentYear(choices, 2026, -1), 2024)
  assert.equal(adjacentYear(choices, 2026, 1), 2027)
  assert.equal(adjacentYear(choices, 2023, -1), null)
  assert.equal(adjacentYear(choices, 2027, 1), null)
  // 地址里带来的、不在列表里的年份：往两边找最近的
  assert.equal(adjacentYear(choices, 2025, -1), 2024)
  assert.equal(adjacentYear(choices, 2025, 1), 2026)
})

const row = (id: number, earned: number, paid: number, active = true) => ({
  member_id: id,
  name: `成员 ${id}`,
  is_active: active,
  earned_fen: earned,
  paid_fen: paid,
  surplus_fen: earned - paid,
})

test('合计、停用的人数、打多了的人数', () => {
  assert.deepEqual(yearTotals([row(1, 1000, 400), row(2, 500, 700), row(3, 0, 0, false)]), {
    earned: 1500,
    paid: 1100,
    surplus: 400,
    members: 3,
    inactive: 1,
    over: 1,
  })
  assert.deepEqual(yearTotals([]), { earned: 0, paid: 0, surplus: 0, members: 0, inactive: 0, over: 0 })
})
