import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { ShareSet } from '@/types/components'
import type { PeriodSummary } from '@/types/periods'

import {
  TOTAL_BPS,
  bpsToPercentText,
  checkShareRows,
  defaultEffectiveDate,
  defaultShareRows,
  deletionEffect,
  describeEntries,
  describePlan,
  effectPlan,
  parsePercent,
  setUsages,
  usageText,
  shareErrorField,
  totalStatus,
  type ShareRow,
} from './share-model.ts'

/** 版式稿里的「今天」：2026-12-07，在 2026-12 结算期（11-22 至 12-22）里。 */
const TODAY = '2026-12-07'

const NAMES: Record<number, string> = { 1: '成员甲', 2: '成员乙', 3: '成员丙', 4: '成员丁' }

let nextId = 100
function set(from: string, ratios: [member: number, bps: number][], id = nextId++): ShareSet {
  return {
    id,
    component_id: 1,
    effective_from: from,
    note: '',
    created_at: 0,
    created_by: 1,
    created_by_name: '管理员',
    created_by_deleted: false,
    entries: ratios.map(([member, bps]) => ({ member_id: member, member_name: NAMES[member] ?? '', ratio_bps: bps })),
  }
}

/** 齿轮工坊的两套（示例数据）。 */
const FIRST = set('2025-09-01', [[1, 5000], [2, 3000], [3, 2000]], 1)
const SECOND = set('2026-03-01', [[1, 4000], [2, 4000], [3, 2000]], 2)
const GEARS = [SECOND, FIRST]

function period(
  year: number,
  month: number,
  start: string,
  end: string,
  status: PeriodSummary['status'],
  progress: { rows: number; entered: number; calculated: number },
): PeriodSummary {
  return {
    id: month,
    year,
    month,
    start_day: start,
    end_day: end,
    settlement_day: Number(end.slice(8)),
    notes: '',
    created_at: 0,
    status,
    progress: { unverified: 0, ...progress, accounts: 3, accounts_entered: 0, calculated_at: progress.calculated > 0 ? 1 : 0 },
    net_diamonds: 0,
    bank_total_fen: null,
    my_earned_fen: null,
  }
}

/** 示例数据的四期：09、10 已结算，11 算了一部分（账号 3 没录入），12 还没结束。 */
const PERIODS: PeriodSummary[] = [
  period(2026, 12, '2026-11-22', '2026-12-22', 'pending', { rows: 4, entered: 0, calculated: 0 }),
  period(2026, 11, '2026-10-23', '2026-11-21', 'partial', { rows: 4, entered: 3, calculated: 3 }),
  period(2026, 10, '2026-09-22', '2026-10-22', 'settled', { rows: 4, entered: 4, calculated: 4 }),
  period(2026, 9, '2026-08-23', '2026-09-21', 'settled', { rows: 4, entered: 4, calculated: 4 }),
]

/** 解析失败时的说明（解析成功了就是测试失败）。 */
function percentError(text: string): string {
  const r = parsePercent(text)
  assert.equal(r.ok, false, text)
  return r.ok ? '' : r.error
}

const row = (key: string, memberId: number | null, percent: string): ShareRow => ({ key, memberId, percent })

describe('百分比 ↔ 万分比', () => {
  test('常见写法', () => {
    const cases: [string, number][] = [
      ['40', 4000],
      ['40.5', 4050],
      ['33.33', 3333],
      ['0.01', 1],
      ['100', 10_000],
      ['40%', 4000],
      [' 12.5 % ', 1250],
      ['４０．５', 4050],
      ['40.', 4000],
      ['040', 4000],
    ]
    for (const [text, bps] of cases) assert.deepEqual(parsePercent(text), { ok: true, bps }, text)
  })

  test('浮点会算错的数也是精确的', () => {
    // 0.07 × 100 = 7.000000000000001、1.15 × 100 = 114.99999999999999、29.01 × 100 = 2901.0000000000005
    assert.deepEqual(parsePercent('0.07'), { ok: true, bps: 7 })
    assert.deepEqual(parsePercent('1.15'), { ok: true, bps: 115 })
    assert.deepEqual(parsePercent('29.01'), { ok: true, bps: 2901 })
    assert.deepEqual(parsePercent('33.3'), { ok: true, bps: 3330 })
  })

  test('不合法的写法说清楚哪里不对', () => {
    assert.match(percentError(''), /请填写/)
    assert.match(percentError('abc'), /要填数字/)
    assert.match(percentError('-5'), /要填数字/)
    assert.match(percentError('1e2'), /要填数字/)
    assert.match(percentError('12.345'), /两位小数/)
    assert.match(percentError('0'), /大于 0/)
    assert.match(percentError('0.00'), /大于 0/)
    assert.match(percentError('100.01'), /最多 100%/)
    assert.match(percentError('1000'), /最多 100%/)
    assert.match(percentError('99999999999999999999'), /最多 100%/)
  })

  test('写回输入框：去掉多余的 0', () => {
    assert.equal(bpsToPercentText(4000), '40')
    assert.equal(bpsToPercentText(4050), '40.5')
    assert.equal(bpsToPercentText(3333), '33.33')
    assert.equal(bpsToPercentText(5), '0.05')
    assert.equal(bpsToPercentText(10), '0.1')
    assert.equal(bpsToPercentText(10_000), '100')
  })

  test('每一个万分点都能原样来回', () => {
    for (let bps = 1; bps <= TOTAL_BPS; bps++) {
      assert.deepEqual(parsePercent(bpsToPercentText(bps)), { ok: true, bps })
    }
  })
})

describe('一套比例的各行', () => {
  test('合计正好 100% 才能提交', () => {
    const ok = checkShareRows([row('a', 1, '40'), row('b', 2, '40'), row('c', 3, '20')])
    assert.equal(ok.ok, true)
    assert.equal(ok.total, 10_000)
    assert.deepEqual(ok.entries, [
      { member_id: 1, ratio_bps: 4000 },
      { member_id: 2, ratio_bps: 4000 },
      { member_id: 3, ratio_bps: 2000 },
    ])
    assert.deepEqual(totalStatus(ok), { ok: true, text: '合计 100%' })

    const short = checkShareRows([row('a', 1, '40'), row('b', 2, '50')])
    assert.equal(short.ok, false)
    assert.deepEqual(short.entries, [])
    assert.deepEqual(totalStatus(short), { ok: false, text: '合计 90%，还差 10%' })

    const over = checkShareRows([row('a', 1, '60'), row('b', 2, '40.05')])
    assert.deepEqual(totalStatus(over), { ok: false, text: '合计 100.05%，多了 0.05%' })

    const tiny = checkShareRows([row('a', 1, '33.33'), row('b', 2, '33.33'), row('c', 3, '33.33')])
    assert.deepEqual(totalStatus(tiny), { ok: false, text: '合计 99.99%，还差 0.01%' })
  })

  test('同一位成员两次：后面那一行报错', () => {
    const check = checkShareRows([row('a', 1, '50'), row('b', 1, '50')])
    assert.equal(check.ok, false)
    assert.equal(check.rows[0]?.memberError, null)
    assert.match(check.rows[1]?.memberError ?? '', /已经有了/)
  })

  test('没选成员、比例没填好的行不算进合计，并说还有几行', () => {
    const check = checkShareRows([row('a', 1, '60'), row('b', null, '20'), row('c', 3, 'x')])
    assert.equal(check.incomplete, 2)
    assert.match(check.rows[1]?.memberError ?? '', /请选择成员/)
    assert.match(check.rows[2]?.percentError ?? '', /要填数字/)
    assert.equal(check.total, 8000)
    assert.deepEqual(totalStatus(check), { ok: false, text: '填好的 80%，还差 20%；还有 2 行没填好' })
  })

  test('一行都没有不能提交；一个比例都没填时只说合计 0%', () => {
    assert.equal(checkShareRows([]).ok, false)
    assert.deepEqual(totalStatus(checkShareRows([row('a', null, '')])), { ok: false, text: '合计 0%，还差 100%' })
  })

  test('默认填进去的行', () => {
    assert.deepEqual(
      defaultShareRows(GEARS, 1).map((r) => [r.memberId, r.percent]),
      [
        [1, '40'],
        [2, '40'],
        [3, '20'],
      ],
    )
    assert.deepEqual(defaultShareRows([], 3).map((r) => [r.memberId, r.percent]), [[3, '100']])
    assert.deepEqual(defaultShareRows([], null).map((r) => [r.memberId, r.percent]), [[null, '']])
  })
})

describe('这套比例从哪一期开始用', () => {
  test('落在一期的第一天', () => {
    const plan = effectPlan('2026-11-22', GEARS)
    assert.equal(plan.first.label, '2026-12')
    assert.equal(plan.first.start, '2026-11-22')
    assert.equal(plan.first.end, '2026-12-22')
    assert.equal(plan.midPeriod, false)
    assert.equal(plan.previous, SECOND)
    assert.equal(plan.next, null)
    assert.equal(plan.last, null)
    const notes = describePlan(plan, { today: TODAY, periods: null, firstTime: false })
    assert.deepEqual(notes, [
      { tone: 'neutral', text: '首个适用期 2026-12（11-22 至 12-22）' },
    ])
  })

  test('落在一期中间：整期都按新比例，提示里要说清楚', () => {
    const plan = effectPlan('2026-12-07', GEARS)
    assert.equal(plan.first.label, '2026-12')
    assert.equal(plan.midPeriod, true)
    const notes = describePlan(plan, { today: TODAY, periods: null, firstTime: false })
    assert.equal(notes.length, 2)
    assert.match(notes[1]?.text ?? '', /结算日（12-22）/)
    assert.match(notes[1]?.text ?? '', /2026-12 整期（11-22 起）都按这套/)
  })

  test('结算日当天生效也算这一期', () => {
    const plan = effectPlan('2026-11-21', GEARS)
    assert.equal(plan.first.label, '2026-11')
    assert.equal(plan.midPeriod, true)
  })

  test('跨年：12-23 起是下一年 1 月的结算期', () => {
    const plan = effectPlan('2026-12-23', GEARS)
    assert.equal(plan.first.label, '2027-01')
    assert.equal(plan.first.start, '2026-12-23')
    assert.equal(plan.midPeriod, false)
  })

  test('同一天已经有一套：会覆盖它', () => {
    const plan = effectPlan('2026-03-01', GEARS)
    assert.equal(plan.replaces, SECOND)
    assert.equal(plan.previous, FIRST)
    const notes = describePlan(plan, { today: TODAY, periods: null, firstTime: false })
    const replace = notes.find((n) => n.text.includes('覆盖'))
    assert.ok(replace)
    assert.equal(replace.tone, 'warn')
    assert.equal(replace.text, '将覆盖 2026-03-01 的一套：成员甲 40.00% · 成员乙 40.00% · 成员丙 20.00%')
  })

  test('插在两套中间：用到下一套开始为止', () => {
    const plan = effectPlan('2025-12-01', GEARS)
    assert.equal(plan.first.label, '2025-12')
    assert.equal(plan.next, SECOND)
    assert.equal(plan.last?.label, '2026-02')
    assert.equal(plan.unused, false)
    const notes = describePlan(plan, { today: TODAY, periods: null, firstTime: false })
    assert.match(notes[0]?.text ?? '', /最后适用期 2026-02（2026-03-01 起改按下一套）/)
  })

  test('只用于一期', () => {
    const plan = effectPlan('2026-12-01', [set('2026-12-23', [[1, 10_000]])])
    assert.equal(plan.first.label, '2026-12')
    assert.equal(plan.last?.label, '2026-12')
    assert.match(describePlan(plan, { today: TODAY, periods: null, firstTime: false })[0]?.text ?? '', /只用于这一期/)
  })

  test('下一套在这一期结算日之前就生效：这套用不上', () => {
    const later = set('2026-12-01', [[1, 10_000]])
    const plan = effectPlan('2026-11-25', [SECOND, later])
    assert.equal(plan.unused, true)
    const notes = describePlan(plan, { today: TODAY, periods: PERIODS, firstTime: false })
    assert.equal(notes[0]?.tone, 'warn')
    assert.equal(notes[0]?.text, '无适用结算期：2026-12-01 起的一套在 2026-12 的结算日（12-22）之前生效')
    // 用不上就不必再说「已经算过的期」
    assert.ok(!notes.some((n) => n.text.includes('已计算')))
  })

  test('会用到、已经算过的结算期：结果不会自动改', () => {
    const plan = effectPlan('2026-10-23', GEARS)
    const notes = describePlan(plan, { today: TODAY, periods: PERIODS, firstTime: false })
    const recalc = notes.find((n) => n.text.includes('已计算'))
    assert.ok(recalc)
    assert.equal(recalc.text, '2026-11 结算期已计算：重新计算后才改按这套')
    // 生效日期更早时，之后已结算的期都列出来
    const older = describePlan(effectPlan('2026-09-01', GEARS), { today: TODAY, periods: PERIODS, firstTime: false })
    assert.match(older.find((n) => n.text.includes('已计算'))?.text ?? '', /^2026-09、2026-10、2026-11 结算期/)
  })

  test('第一次设比例、日期晚于还没算完的期：提醒那一期的到账留在公账，并给出改正的日期', () => {
    const plan = effectPlan('2026-12-07', [])
    const notes = describePlan(plan, { today: TODAY, periods: PERIODS, firstTime: true })
    const warn = notes.find((n) => n.text.includes('公账'))
    assert.ok(warn)
    assert.equal(warn.tone, 'warn')
    assert.match(warn.text, /^2026-11 结算期未算完、结算日早于生效日期：这个组件的到账进公账/)
    assert.match(warn.text, /生效日期不晚于 2026-11-21 才参与分成/)
    assert.deepEqual(warn.fix, { label: '改成 2026-10-23', date: '2026-10-23' })
    // 日期不晚于那一期的结算日：不再提醒
    const covered = describePlan(effectPlan('2026-11-21', []), { today: TODAY, periods: PERIODS, firstTime: true })
    assert.ok(!covered.some((n) => n.text.includes('公账')))
  })

  test('第一次设比例、看不到结算期：只说首个适用期，不加通用的提醒', () => {
    const notes = describePlan(effectPlan('2026-11-22', []), { today: TODAY, periods: null, firstTime: true })
    assert.deepEqual(notes.map((n) => n.text), ['首个适用期 2026-12（11-22 至 12-22）'])
  })
})

describe('生效日期的默认值', () => {
  test('已经有比例：今天所在结算期的第一天', () => {
    assert.equal(defaultEffectiveDate({ today: TODAY, history: GEARS, periods: PERIODS }), '2026-11-22')
  })

  test('这一期或以后已经排了一套：默认就是它（会覆盖）', () => {
    const scheduled = set('2026-12-15', [[1, 10_000]])
    assert.equal(defaultEffectiveDate({ today: TODAY, history: [scheduled, ...GEARS], periods: PERIODS }), '2026-12-15')
  })

  test('第一次设：还没算完的最早那一期的第一天', () => {
    assert.equal(defaultEffectiveDate({ today: TODAY, history: [], periods: PERIODS }), '2026-10-23')
  })

  test('第一次设、之前的期都算完了或看不到结算期：今天所在结算期的第一天', () => {
    const settled = PERIODS.map((p) => ({ ...p, status: 'settled' as const }))
    assert.equal(defaultEffectiveDate({ today: TODAY, history: [], periods: settled }), '2026-11-22')
    assert.equal(defaultEffectiveDate({ today: TODAY, history: [], periods: null }), '2026-11-22')
  })

  test('没有流水的期（rows = 0）不算还没算完', () => {
    const empty = PERIODS.map((p) => (p.month === 11 ? { ...p, status: 'pending' as const, progress: { ...p.progress, rows: 0 } } : p))
    assert.equal(defaultEffectiveDate({ today: TODAY, history: [], periods: empty }), '2026-11-22')
  })
})

describe('历史上每一套用于哪些结算期', () => {
  test('齿轮工坊的两套', () => {
    const usages = setUsages(GEARS, TODAY)
    assert.deepEqual(usages.get(FIRST.id), { state: 'replaced', first: '2025-09', last: '2026-02', calculated: null })
    assert.deepEqual(usages.get(SECOND.id), { state: 'current', first: '2026-03', last: null, calculated: null })
    assert.equal(usageText(usages.get(FIRST.id) ?? { first: null, last: null }), '2025-09 至 2026-02')
    assert.equal(usageText(usages.get(SECOND.id) ?? { first: null, last: null }), '2026-03 起')
    assert.equal(usageText({ first: '2026-12', last: '2026-12' }), '2026-12')
  })

  test('将来才生效的、被盖住的', () => {
    const future = set('2027-01-05', [[1, 10_000]])
    const shadowed = set('2026-12-30', [[2, 10_000]])
    const usages = setUsages([future, shadowed, SECOND], TODAY)
    assert.equal(usages.get(future.id)?.state, 'upcoming')
    assert.equal(usages.get(SECOND.id)?.state, 'current')
    assert.equal(usageText(usages.get(shadowed.id) ?? { first: '', last: '' }), '无适用结算期')
  })

  test('适用的结算期里已经算过分成的期数（给了结算期列表时）', () => {
    const periods = [
      { end_day: '2025-12-22', progress: { calculated: 3 } },
      { end_day: '2026-02-19', progress: { calculated: 0 } },
      { end_day: '2026-03-22', progress: { calculated: 2 } },
    ] as unknown as PeriodSummary[]
    const usages = setUsages(GEARS, TODAY, periods)
    assert.equal(usages.get(FIRST.id)?.calculated, 1)
    assert.equal(usages.get(SECOND.id)?.calculated, 1)
  })

  test('删除之后的说明', () => {
    assert.equal(
      deletionEffect(SECOND, GEARS),
      `删除后，2026-03 结算期起改按前一套（2025-09-01 起：${describeEntries(FIRST.entries)}）计算。`,
    )
    assert.match(deletionEffect(FIRST, [FIRST]), /没有生效的分成比例，未计算的期里这个组件的到账进公账/)
  })
})

describe('设比例被服务端拒绝时，说明写在哪儿', () => {
  test('比例、成员的问题写在成员与比例下面（含「成员不存在」「合计必须是 100%」）', () => {
    assert.equal(shareErrorField('bad_ratios', '分成比例合计必须是 100%'), 'rows')
    assert.equal(shareErrorField('bad_ratios', '成员不存在'), 'rows')
    assert.equal(shareErrorField('bad_ratios', '同一个成员只能出现一次'), 'rows')
  })

  test('日期、说明各写在自己下面；请求体格式不对时按字段落', () => {
    assert.equal(shareErrorField('bad_date', '生效日期格式应为 YYYY-MM-DD'), 'date')
    assert.equal(shareErrorField('bad_notes', '说明不能超过 200 个字符'), 'note')
    assert.equal(shareErrorField('invalid_input', '请求参数不正确：body.effective_from'), 'date')
    assert.equal(shareErrorField('invalid_input', '请求参数不正确：body.note'), 'note')
    assert.equal(shareErrorField('invalid_input', '请求参数不正确：body.entries[0].ratio_bps'), 'rows')
  })

  test('其余（组件不存在、没权限、服务器出错）写在底部', () => {
    assert.equal(shareErrorField('not_found', '组件不存在'), 'form')
    assert.equal(shareErrorField('forbidden', '没有权限执行此操作'), 'form')
    assert.equal(shareErrorField('invalid_input', '缺少请求内容'), 'form')
    assert.equal(shareErrorField('internal', '服务器内部错误'), 'form')
  })
})

test('比例显示到 0.01%：33.33% / 33.33% / 33.34% 合计正好 100%', () => {
  const entries = [
    { member_id: 1, member_name: '甲', ratio_bps: 3333 },
    { member_id: 2, member_name: '乙', ratio_bps: 3333 },
    { member_id: 3, member_name: '丙', ratio_bps: 3334 },
  ]
  assert.equal(describeEntries(entries), '甲 33.33% · 乙 33.33% · 丙 33.34%')
  assert.equal(entries.reduce((s, e) => s + e.ratio_bps, 0), 10_000)
})
