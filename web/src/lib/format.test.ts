import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import {
  PLACEHOLDER,
  changeBps,
  divRound,
  fenToYuanInput,
  formatAxisValue,
  formatBps,
  formatClock,
  formatCountdown,
  formatDateTime,
  formatFullDateTime,
  formatDayStamp,
  formatDayWithWeekday,
  formatDaysLeft,
  formatDaySpan,
  formatDeltaBps,
  formatDiamonds,
  formatFen,
  formatInteger,
  formatMinutes,
  formatMonthDay,
  formatNumber,
  formatShare,
  formatSharePercent,
  formatShortDateTime,
  formatSignedInteger,
  formatStamp,
  formatWeekday,
  formatYuan,
  parseYuan,
  ratioBps,
} from './format.ts'

/** 版式稿里的「现在」：2026-12-07 13:10 北京时间。 */
const NOW = 1_796_620_200

describe('divRound', () => {
  test('四舍五入，.5 远离 0', () => {
    assert.equal(divRound(5, 2), 3)
    assert.equal(divRound(4, 2), 2)
    assert.equal(divRound(7, 3), 2)
    assert.equal(divRound(-5, 2), -3)
    assert.equal(divRound(-7, 3), -2)
    assert.equal(divRound(0, 9), 0)
  })
  test('大数也精确', () => {
    // 2^53 附近的商不会因为浮点估商差 1
    assert.equal(divRound(9_007_199_254_740_991, 1), 9_007_199_254_740_991)
    assert.equal(divRound(1_282_015_996_800, 2_010_400), 637_692)
  })
  test('拒绝非整数和非正除数', () => {
    assert.throws(() => divRound(1.5, 2))
    assert.throws(() => divRound(1, 0))
    assert.throws(() => divRound(1, -2))
  })
})

describe('数字', () => {
  test('整数千分位', () => {
    assert.equal(formatInteger(0), '0')
    assert.equal(formatInteger(999), '999')
    assert.equal(formatInteger(1000), '1,000')
    assert.equal(formatDiamonds(4_268_000), '4,268,000')
    assert.equal(formatInteger(-12_946), '-12,946')
    assert.equal(formatInteger(1.5), PLACEHOLDER)
    assert.equal(formatInteger(Number.NaN), PLACEHOLDER)
  })

  test('金额', () => {
    assert.equal(formatFen(1_328_217), '¥ 13,282.17')
    assert.equal(formatFen(931_250), '¥ 9,312.50')
    assert.equal(formatFen(0), '¥ 0.00')
    assert.equal(formatFen(5), '¥ 0.05')
    assert.equal(formatFen(-1200), '-¥ 12.00')
    assert.equal(formatFen(100_000_000_000), '¥ 1,000,000,000.00')
    assert.equal(formatFen(0.5), PLACEHOLDER)
  })

  test('金额输入', () => {
    assert.equal(fenToYuanInput(663_432), '6634.32')
    assert.equal(fenToYuanInput(-5), '-0.05')
    assert.equal(parseYuan('6634.32'), 663_432)
    assert.equal(parseYuan(' 6,634.3 '), 663_430)
    assert.equal(parseYuan('¥ 6634'), 663_400)
    assert.equal(parseYuan('￥0.05'), 5)
    assert.equal(parseYuan('-12'), -1200)
    assert.equal(parseYuan('-0'), 0)
    assert.equal(parseYuan('1.234'), null)
    assert.equal(parseYuan('1.'), null)
    assert.equal(parseYuan('abc'), null)
    assert.equal(parseYuan(''), null)
    assert.equal(parseYuan('99999999999999999999'), null)
  })

  test('万分比', () => {
    assert.equal(formatBps(4000), '40.0%')
    assert.equal(formatBps(4527), '45.3%')
    assert.equal(formatBps(4525), '45.3%')
    assert.equal(formatBps(10_000), '100.0%')
    assert.equal(formatBps(5), '0.1%')
    assert.equal(formatBps(4), '0.0%')
    assert.equal(formatBps(-310), '-3.1%')
    assert.equal(formatDeltaBps(820), '+8.2%')
    assert.equal(formatDeltaBps(-310), '-3.1%')
    assert.equal(formatDeltaBps(0), '0.0%')
    assert.equal(formatDeltaBps(4), '0.0%')
  })

  test('占比与变化率', () => {
    // 稿 A：齿轮工坊手机版 1,932,400 / 4,268,000 = 45.3%
    assert.equal(ratioBps(1_932_400, 4_268_000), 4528)
    assert.equal(formatBps(ratioBps(1_932_400, 4_268_000) ?? 0), '45.3%')
    // 退款率 149 / 13,554 = 1.1%
    assert.equal(formatBps(ratioBps(149, 13_554) ?? 0), '1.1%')
    assert.equal(ratioBps(1, 0), null)
    assert.equal(changeBps(4_463_800, 4_125_600), 820)
    assert.equal(changeBps(90, 100), -1000)
    assert.equal(changeBps(1, 0), null)
  })

  test('坐标轴刻度', () => {
    assert.equal(formatAxisValue(0), '0')
    assert.equal(formatAxisValue(5000), '5,000')
    assert.equal(formatAxisValue(10_000), '1 万')
    assert.equal(formatAxisValue(100_000), '10 万')
    assert.equal(formatAxisValue(200_000), '20 万')
    assert.equal(formatAxisValue(25_000), '2.5 万')
    assert.equal(formatAxisValue(120_000_000), '1.2 亿')
  })

  test('带符号的整数', () => {
    assert.equal(formatSignedInteger(1234), '+1,234')
    assert.equal(formatSignedInteger(-1234), '-1,234')
    assert.equal(formatSignedInteger(0), '0')
    assert.equal(formatSignedInteger(0.5), PLACEHOLDER)
  })

  test('不带货币符号的元（单位在表头）', () => {
    assert.equal(formatYuan(1_328_217), '13,282.17')
    assert.equal(formatYuan(5), '0.05')
    assert.equal(formatYuan(0), '0.00')
    assert.equal(formatYuan(-1200), '-12.00')
    assert.equal(formatYuan(1200, { signed: true }), '+12.00')
    assert.equal(formatYuan(0, { signed: true }), '0.00')
    assert.equal(formatYuan(-5, { signed: true }), '-0.05')
    assert.equal(formatYuan(100_000_000_000), '1,000,000,000.00')
    assert.equal(formatYuan(Number.NaN), PLACEHOLDER)
  })

  test('分成比例：两位小数，精确到万分之一', () => {
    assert.equal(formatShare(4527), '45.27')
    assert.equal(formatShare(5), '0.05')
    assert.equal(formatShare(1), '0.01')
    assert.equal(formatShare(4000), '40.00')
    assert.equal(formatShare(4530), '45.30')
    assert.equal(formatShare(10_000), '100.00')
    assert.equal(formatShare(0), '0.00')
    assert.equal(formatShare(-250), '-2.50')
    assert.equal(formatShare(1.5), PLACEHOLDER)
    // 33.33 + 33.33 + 33.34 = 100.00
    assert.deepEqual([3333, 3333, 3334].map(formatShare), ['33.33', '33.33', '33.34'])
    assert.equal(formatSharePercent(4527), '45.27%')
    assert.equal(formatSharePercent(Number.NaN), PLACEHOLDER)
  })

  test('按种类格式化', () => {
    assert.equal(formatNumber(4_268_000, 'diamonds'), '4,268,000')
    assert.equal(formatNumber(12, 'int', { signed: true }), '+12')
    assert.equal(formatNumber(1_328_217, 'fen'), '13,282.17')
    assert.equal(formatNumber(-1200, 'fen', { signed: true }), '-12.00')
    assert.equal(formatNumber(820, 'bps'), '8.2%')
    assert.equal(formatNumber(820, 'bps', { signed: true }), '+8.2%')
    assert.equal(formatNumber(4527, 'share'), '45.27')
    assert.equal(formatNumber(4527, 'share', { signed: true }), '45.27')
    assert.equal(formatNumber(0, 'fen'), '0.00')
    assert.equal(formatNumber(0, 'diamonds'), '0')
    assert.equal(formatNumber(null, 'fen'), PLACEHOLDER)
    assert.equal(formatNumber(undefined, 'int'), PLACEHOLDER)
    assert.equal(formatNumber(0.5, 'diamonds'), PLACEHOLDER)
  })

  test('分钟', () => {
    assert.equal(formatMinutes(30), '30 分钟')
    assert.equal(formatMinutes(120), '2 小时')
    assert.equal(formatMinutes(90), '1 小时 30 分钟')
    assert.equal(formatMinutes(-1), PLACEHOLDER)
  })
})

describe('日期与时间（北京时间）', () => {
  test('日期', () => {
    assert.equal(formatMonthDay('2026-11-07'), '11-07')
    assert.equal(formatWeekday('2026-11-07'), '周六')
    assert.equal(formatWeekday('2026-12-07'), '周一')
    assert.equal(formatDayWithWeekday('2026-11-07'), '11-07 周六')
    assert.equal(formatDaySpan('2026-10-23', '2026-11-21'), '10-23 至 11-21')
    // 跨年的写全；给了今天时，往年的区间也写全
    assert.equal(formatDaySpan('2025-12-23', '2026-01-22'), '2025-12-23 至 2026-01-22')
    assert.equal(formatDaySpan('2025-10-23', '2025-11-21', '2026-12-08'), '2025-10-23 至 2025-11-21')
    assert.equal(formatDaySpan('2026-10-23', '2026-11-21', '2026-12-08'), '10-23 至 11-21')
    assert.equal(formatMonthDay('2026-02-30'), PLACEHOLDER)
    assert.equal(formatWeekday('bad'), PLACEHOLDER)
  })

  test('时刻按北京时间显示，与运行环境的时区无关', () => {
    assert.equal(formatClock(NOW), '13:10')
    assert.equal(formatShortDateTime(NOW), '12-07 13:10')
    assert.equal(formatDateTime(NOW), '2026-12-07 13:10')
    assert.equal(formatFullDateTime(NOW + 5), '2026-12-07 13:10:05')
    assert.equal(formatFullDateTime(0.5), PLACEHOLDER)
    // UTC 16:00 已经是北京时间第二天 00:00
    assert.equal(formatDateTime(1_796_659_200), '2026-12-08 00:00')
    assert.equal(formatDateTime(0), '1970-01-01 08:00')
    assert.equal(formatClock(1.5), PLACEHOLDER)
  })

  test('越近越短的时间戳', () => {
    assert.equal(formatStamp(NOW - 30 * 60, NOW), '12:40')
    assert.equal(formatStamp(NOW - 16 * 3600 - 6 * 60, NOW), '12-06 21:04')
    assert.equal(formatStamp(NOW - 366 * 86_400, NOW), '2025-12-06 13:10')
  })

  test('紧凑的日期：今年不写年', () => {
    assert.equal(formatDayStamp('2026-12-06', '2026-12-07'), '12-06')
    assert.equal(formatDayStamp('2026-01-01', '2026-12-07'), '01-01')
    assert.equal(formatDayStamp('2025-12-31', '2026-01-01'), '2025-12-31')
    assert.equal(formatDayStamp('2026-02-30', '2026-12-07'), PLACEHOLDER)
  })

  test('倒计时', () => {
    assert.equal(formatCountdown(599_000), '09:59')
    assert.equal(formatCountdown(88_000), '01:28')
    assert.equal(formatCountdown(4_200), '00:05')
    assert.equal(formatCountdown(0), '00:00')
    assert.equal(formatCountdown(-1), '00:00')
    assert.equal(formatCountdown(3_723_000), '1:02:03')
    assert.equal(formatCountdown(Number.NaN), PLACEHOLDER)
  })

  test('剩余天数', () => {
    assert.equal(formatDaysLeft(2), '剩 2 天')
    assert.equal(formatDaysLeft(0), '今天到期')
    assert.equal(formatDaysLeft(-3), '已过 3 天')
  })
})
