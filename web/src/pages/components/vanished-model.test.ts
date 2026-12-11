import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { startOfDay } from '../../lib/bjtime.ts'
import { defaultVanishedRange, gapRangeBounds, vanishedRangeProblem } from './vanished-model.ts'

describe('补拉已消失的平台', () => {
  test('日期段：要填全、从早到晚、最多 120 天（含两端）', () => {
    assert.equal(vanishedRangeProblem('2026-11-01', '2026-11-21'), null)
    assert.equal(vanishedRangeProblem('2026-11-21', '2026-11-21'), null)
    assert.equal(vanishedRangeProblem('', '2026-11-21'), '请填写开始和结束日期')
    assert.equal(vanishedRangeProblem('2026-11-22', '2026-11-21'), '日期要从早到晚，最多 120 天')
    // 2026-08-04 到 2026-12-01 是 120 天：可以；再早一天就是 121 天
    assert.equal(vanishedRangeProblem('2026-08-04', '2026-12-01'), null)
    assert.equal(vanishedRangeProblem('2026-08-03', '2026-12-01'), '日期要从早到晚，最多 120 天')
  })

  test('流水检查里那一行缺口的日期段：第一段的开始到最后一段的结束', () => {
    assert.deepEqual(gapRangeBounds(['2026-11-21']), { from: '2026-11-21', to: '2026-11-21' })
    assert.deepEqual(gapRangeBounds(['2026-11-03', '2026-11-20~2026-11-21']), { from: '2026-11-03', to: '2026-11-21' })
    assert.equal(gapRangeBounds([]), null)
  })

  test('组件详情：默认补拉消失那天和之前的 30 天', () => {
    assert.deepEqual(defaultVanishedRange(startOfDay('2026-12-07') + 13 * 3600), { from: '2026-11-08', to: '2026-12-07' })
  })
})
