import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { PeriodSummary } from '@/types/periods'

import { defaultPeriod, overviewRange, recentRange, resolvePeriod } from './overview-range.ts'

/** 列表里的一期（只有总览用到的字段要紧）。 */
function period(id: number, year: number, month: number, start: string, end: string): PeriodSummary {
  return {
    id,
    year,
    month,
    start_day: start,
    end_day: end,
    settlement_day: Number(end.slice(8)),
    notes: '',
    created_at: 0,
    status: 'pending',
    progress: { rows: 0, entered: 0, calculated: 0, unverified: 0, accounts: 0, accounts_entered: 0, calculated_at: 0 },
    net_diamonds: 0,
    bank_total_fen: 0,
    my_earned_fen: null,
  }
}

const P2026_10 = period(10, 2026, 10, '2026-09-22', '2026-10-22')
const P2026_11 = period(11, 2026, 11, '2026-10-23', '2026-11-21')
const P2026_12 = period(12, 2026, 12, '2026-11-22', '2026-12-22')
const P2027_01 = period(13, 2027, 1, '2026-12-23', '2027-01-22')
/** 接口的顺序：新的在前。 */
const ALL = [P2027_01, P2026_12, P2026_11, P2026_10]

describe('总览的日期范围', () => {
  test('已经结束的一期：查整期的流水，和上一期比', () => {
    const r = overviewRange(P2026_11, '2026-12-08')
    assert.equal(r.phase, 'ended')
    assert.deepEqual(r.flow, { from: '2026-10-23', to: '2026-11-21' })
    assert.deepEqual(r.previous, { from: '2026-09-22', to: '2026-10-22' })
    assert.equal(r.elapsedDays, 30)
    assert.equal(r.totalDays, 30)
    assert.equal(r.periodId, 11)
    assert.equal(r.estimated, false)
  })

  test('进行中：查到今天为止', () => {
    const r = overviewRange(P2026_12, '2026-12-08')
    assert.equal(r.phase, 'open')
    assert.deepEqual(r.flow, { from: '2026-11-22', to: '2026-12-08' })
    assert.equal(r.elapsedDays, 17)
    assert.equal(r.totalDays, 31)
  })

  test('刚开始的第一天：只有今天一天', () => {
    const r = overviewRange(P2027_01, '2026-12-23')
    assert.equal(r.phase, 'open')
    assert.deepEqual(r.flow, { from: '2026-12-23', to: '2026-12-23' })
    assert.equal(r.elapsedDays, 1)
  })

  test('结算日当天还算进行中，查到结算日', () => {
    const r = overviewRange(P2026_12, '2026-12-22')
    assert.equal(r.phase, 'open')
    assert.deepEqual(r.flow, { from: '2026-11-22', to: '2026-12-22' })
    assert.equal(r.elapsedDays, r.totalDays)
  })

  test('还没开始的一期：没有流水可查（以前拿今天当终点，终点早于起点，接口回答 400）', () => {
    const r = overviewRange(P2027_01, '2026-12-08')
    assert.equal(r.phase, 'upcoming')
    assert.equal(r.flow, null)
    assert.equal(r.elapsedDays, 0)
    assert.equal(r.totalDays, 31)
    assert.deepEqual(r.previous, { from: '2026-11-22', to: '2026-12-22' })
  })

  test('没有选中的结算期：按结算日规则推算今天所在的那一期', () => {
    const r = overviewRange(undefined, '2026-12-08')
    assert.equal(r.estimated, true)
    assert.equal(r.periodId, undefined)
    assert.equal(r.name, '2026-12')
    assert.equal(r.phase, 'open')
    assert.deepEqual(r.flow, { from: '2026-11-22', to: '2026-12-08' })
  })

  test('跨年：1 月初看的是从去年 12 月开始的那一期', () => {
    const r = overviewRange(undefined, '2027-01-05')
    assert.equal(r.name, '2027-01')
    assert.deepEqual(r.flow, { from: '2026-12-23', to: '2027-01-05' })
    assert.deepEqual(r.previous, { from: '2026-11-22', to: '2026-12-22' })
  })

  test('近 90 天含今天', () => {
    assert.deepEqual(recentRange('2026-12-08'), { from: '2026-09-10', to: '2026-12-08' })
  })
})

describe('默认看哪一期', () => {
  test('已经结束的最近一期（下个月那期已经建好了也不选它）', () => {
    assert.equal(defaultPeriod(ALL, '2026-12-08')?.id, 11)
  })

  test('一期都还没结束：今天所在的那一期', () => {
    assert.equal(defaultPeriod([P2027_01, P2026_12], '2026-12-08')?.id, 12)
  })

  test('建立的都还没开始、或者一期都没有：没有默认的（按日期推算）', () => {
    assert.equal(defaultPeriod([P2027_01], '2026-12-08'), undefined)
    assert.equal(defaultPeriod([], '2026-12-08'), undefined)
  })

  test('地址栏里写了就用它（包括还没开始的）；写错了、没有这一期时用默认的', () => {
    assert.equal(resolvePeriod(ALL, '2027-01', '2026-12-08')?.id, 13)
    assert.equal(resolvePeriod(ALL, '2026-12', '2026-12-08')?.id, 12)
    assert.equal(resolvePeriod(ALL, '2025-01', '2026-12-08')?.id, 11)
    assert.equal(resolvePeriod(ALL, 'abc', '2026-12-08')?.id, 11)
    assert.equal(resolvePeriod(ALL, null, '2026-12-08')?.id, 11)
  })
})
