import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import { sortRows } from '../../components/app/sort.ts'
import {
  MAX_PAYMENT_FEN,
  PAYMENT_DEFAULT_SORT,
  paymentSortValue,
  serverOrdered,
  slicePage,
  balanceState,
  checkDraft as checkDraftOn,
  clampPage,
  inactiveReason,
  paymentTotalsText,
  postTaxTotal,
  deletePaymentEffect,
  latestPaymentDay,
  newRequestId,
  pageInfo,
  paymentErrorTarget,
  paymentYearOptions,
  readPaymentsView,
  reviewWarnings,
  shortDay,
  writePaymentsView,
  type PaymentDraft,
} from './payments-model.ts'

const TODAY = '2026-12-07'
const checkDraft = (d: PaymentDraft) => checkDraftOn(d, TODAY)

const draft = (over: Partial<PaymentDraft> = {}): PaymentDraft => ({
  member: 2,
  amount: '2864.50',
  postTax: '',
  date: '2026-12-07',
  notes: '  2026-11 结算期分成 ',
  ...over,
})

/** 应当不通过的表单，返回各格的错误。 */
function errorsOf(d: PaymentDraft) {
  const r = checkDraft(d)
  assert.equal(r.ok, false)
  return r.ok ? {} : r.errors
}

describe('地址栏', () => {
  test('?member= 从待处理事项链过来；不认识的值按没写', () => {
    assert.deepEqual(readPaymentsView(new URLSearchParams('member=2')), { member: 2, year: null, page: 1 })
    assert.deepEqual(readPaymentsView(new URLSearchParams('member=x&year=999&page=0')), { member: null, year: null, page: 1 })
    // 2000 年以前的年份也认（只挡明显写错的）
    assert.equal(readPaymentsView(new URLSearchParams('year=1999')).year, 1999)
    assert.deepEqual(readPaymentsView(new URLSearchParams('year=2026&page=3')), { member: null, year: 2026, page: 3 })
  })

  test('换成员或年份回到第 1 页；默认值不写', () => {
    const start = new URLSearchParams('member=2&page=3&as=admin')
    assert.equal(writePaymentsView(start, { year: 2026 }).toString(), 'member=2&as=admin&year=2026')
    assert.equal(writePaymentsView(start, { member: null }).toString(), 'as=admin')
    assert.equal(writePaymentsView(start, { page: 1 }).toString(), 'member=2&as=admin')
    assert.equal(writePaymentsView(start, { page: 4 }).toString(), 'member=2&page=4&as=admin')
  })

  test('年份下拉以实际的数据为准：有数据的年份加上今年，地址里别的年份也列上', () => {
    // 接口给的年份（有结算期或打款的），加上今年；中间没数据的年份不列
    assert.deepEqual(paymentYearOptions([2026, 2025, 2023], TODAY, null), [2026, 2025, 2023])
    assert.deepEqual(paymentYearOptions([2025, 2024], TODAY, 2019), [2026, 2025, 2024, 2019])
    // 还没有数据、还没取到：只有今年
    assert.deepEqual(paymentYearOptions([], TODAY, null), [2026])
    assert.deepEqual(paymentYearOptions(null, TODAY, null), [2026])
    // 跨年前几天可能记了明年的（今天之后 7 天以内）
    assert.deepEqual(paymentYearOptions([2027, 2026], '2026-12-28', null), [2027, 2026])
  })
})

describe('分页', () => {
  test('第几笔到第几笔', () => {
    assert.deepEqual(pageInfo(1, 57), { first: 1, last: 20, pages: 3, hasPrev: false, hasNext: true })
    assert.deepEqual(pageInfo(3, 57), { first: 41, last: 57, pages: 3, hasPrev: true, hasNext: false })
    assert.deepEqual(pageInfo(1, 0), { first: 0, last: 0, pages: 1, hasPrev: false, hasNext: false })
    assert.deepEqual(pageInfo(1, 20), { first: 1, last: 20, pages: 1, hasPrev: false, hasNext: false })
  })

  test('页码超出时回到最后一页', () => {
    assert.equal(clampPage(4, 57), 3)
    assert.equal(clampPage(2, 20), 1)
    assert.equal(clampPage(5, 0), 1)
    assert.equal(clampPage(2, 57), 2)
  })
})

describe('记一笔打款', () => {
  test('通过：金额换成分，备注去掉首尾空白，税后不填是 null', () => {
    assert.deepEqual(checkDraft(draft()), {
      ok: true,
      input: { member_id: 2, amount_fen: 286_450, post_tax_fen: null, payment_date: '2026-12-07', notes: '2026-11 结算期分成' },
    })
    const withTax = checkDraft(draft({ amount: '¥ 3,000', postTax: '2760.5' }))
    assert.ok(withTax.ok)
    assert.deepEqual([withTax.input.amount_fen, withTax.input.post_tax_fen], [300_000, 276_050])
  })

  test('负数是冲正，可以记', () => {
    const r = checkDraft(draft({ amount: '-120' }))
    assert.ok(r.ok)
    assert.equal(r.input.amount_fen, -12_000)
  })

  test('不通过：没选成员、金额为空 / 为 0 / 格式不对 / 太大、税后格式不对、日期不完整、备注太长', () => {
    assert.deepEqual(Object.keys(errorsOf(draft({ member: null }))), ['member'])
    assert.match(errorsOf(draft({ amount: '' })).amount ?? '', /请填写税前金额/)
    assert.match(errorsOf(draft({ amount: '0.00' })).amount ?? '', /不能为 0/)
    assert.match(errorsOf(draft({ amount: '12.345' })).amount ?? '', /格式应为/)
    assert.match(errorsOf(draft({ amount: '1e5' })).amount ?? '', /格式应为/)
    assert.match(errorsOf(draft({ amount: String(MAX_PAYMENT_FEN / 100) })).amount ?? '', /超出上限/)
    assert.equal(checkDraft(draft({ amount: String(MAX_PAYMENT_FEN / 100 - 0.01) })).ok, true)
    assert.match(errorsOf(draft({ postTax: 'abc' })).postTax ?? '', /税后金额格式应为/)
    assert.match(errorsOf(draft({ date: '2026-12' })).date ?? '', /请选择打款日期/)
    assert.match(errorsOf(draft({ notes: '字'.repeat(501) })).notes ?? '', /超出 1 字/)
  })

  test('打款日期的范围与服务端相同：2000-01-01 到今天之后 7 天', () => {
    assert.equal(latestPaymentDay(TODAY), '2026-12-14')
    assert.equal(checkDraft(draft({ date: '2026-12-14' })).ok, true)
    assert.equal(checkDraft(draft({ date: '2000-01-01' })).ok, true)
    assert.equal(errorsOf(draft({ date: '2026-12-15' })).date, '应在 2000-01-01 至 2026-12-14 之间')
    assert.match(errorsOf(draft({ date: '1999-12-31' })).date ?? '', /2000-01-01 至 2026-12-14/)
    assert.match(errorsOf(draft({ date: '2062-12-07' })).date ?? '', /之间/) // 敲错一位年份
  })

  test('请求编号：每次不一样，只用接口认的字符', () => {
    const a = newRequestId()
    const b = newRequestId()
    assert.notEqual(a, b)
    assert.match(a, /^pay-[0-9a-f]{32}$/)
    assert.equal(newRequestId((bytes) => bytes.fill(171)), `pay-${'ab'.repeat(16)}`)
  })

  test('服务端的错误落到哪里', () => {
    assert.equal(paymentErrorTarget('bad_amount', 400), 'amount')
    assert.equal(paymentErrorTarget('bad_date', 400), 'date')
    assert.equal(paymentErrorTarget('bad_notes', 400), 'notes')
    assert.equal(paymentErrorTarget('not_found', 404), 'member')
    assert.equal(paymentErrorTarget('request_id_conflict', 409), 'conflict')
    assert.equal(paymentErrorTarget('payment_deleted', 409), 'conflict')
    assert.equal(paymentErrorTarget('network_error', 0), 'unknown', '连不上：不知道记下了没有，可以原样重试')
    assert.equal(paymentErrorTarget('http_error', 502), 'unknown')
    assert.equal(paymentErrorTarget('forbidden', 403), 'form')
    assert.equal(paymentErrorTarget('bad_request_id', 400), 'form')
  })

  test('核对时的提醒：记完超付、日期、停用、税后比税前多；冲正不提醒（核对格里标）', () => {
    const base = { member_id: 2, amount_fen: 300_000, post_tax_fen: null, payment_date: '2026-12-07', notes: '' }
    const ctx = { today: '2026-12-07', member: { name: '成员乙', is_active: true }, balance: { balance_fen: 286_450 } }
    assert.deepEqual(reviewWarnings(base, ctx), ['记下后超付 ¥ 135.50'])
    // 已经超付的人再打：超付的是记完以后的总数
    assert.deepEqual(reviewWarnings({ ...base, amount_fen: 100 }, { ...ctx, balance: { balance_fen: -50 } }), ['记下后超付 ¥ 1.50'])
    assert.deepEqual(reviewWarnings({ ...base, amount_fen: 286_450 }, ctx), [])
    assert.deepEqual(reviewWarnings({ ...base, amount_fen: -5000 }, ctx), [])
    assert.deepEqual(reviewWarnings({ ...base, amount_fen: 100, payment_date: '2026-12-08' }, ctx), ['打款日期晚于今天'])
    assert.deepEqual(reviewWarnings({ ...base, amount_fen: 100, payment_date: '2026-08-01' }, ctx), ['打款日期在 128 天前'])
    assert.deepEqual(reviewWarnings({ ...base, amount_fen: 100, payment_date: '2026-09-08' }, ctx), [])
    assert.deepEqual(reviewWarnings({ ...base, amount_fen: 100 }, { ...ctx, member: { name: '成员戊', is_active: false } }), [
      '成员戊已停用',
    ])
    assert.deepEqual(reviewWarnings({ ...base, amount_fen: 100, post_tax_fen: 120 }, ctx), ['税后高于税前'])
    // 看不到结余（没有结余权限）时不提结余
    assert.deepEqual(reviewWarnings(base, { ...ctx, balance: undefined }), [])
  })
})

test('结余的状态', () => {
  assert.equal(balanceState(-1), 'over')
  assert.equal(balanceState(0), 'settled')
  assert.equal(balanceState(100), 'owed')
})

test('结余列表里的已停用成员为什么还在', () => {
  assert.equal(inactiveReason({ is_active: true, balance_fen: 100, in_current_shares: true }), null)
  assert.equal(inactiveReason({ is_active: false, balance_fen: 100, in_current_shares: false }), '已停用 · 有结余')
  assert.equal(inactiveReason({ is_active: false, balance_fen: -5, in_current_shares: true }), '已停用 · 超付未扣回 · 在分成比例中')
  assert.equal(inactiveReason({ is_active: false, balance_fen: 0, in_current_shares: true }), '已停用 · 在分成比例中')
  assert.equal(inactiveReason({ is_active: false, balance_fen: 0, in_current_shares: false }), '已停用')
})

test('上次、下次打款的日期：今年的写月日，别的年份写全', () => {
  assert.equal(shortDay('2026-12-16', TODAY), '12-16')
  assert.equal(shortDay('2025-01-09', TODAY), '2025-01-09')
  assert.equal(shortDay('2027-01-03', TODAY), '2027-01-03')
})

test('删除打款的后果：删正数结余增加，删冲正结余减少', () => {
  assert.equal(deletePaymentEffect({ member_name: '成员乙', amount_fen: 286_450 }), '删除这笔记录后，成员乙的结余将增加 2,864.50 元。')
  assert.equal(deletePaymentEffect({ member_name: '成员乙', amount_fen: -5_000 }), '删除这笔记录后，成员乙的结余将减少 50.00 元。')
})

test('税后合计：一笔都没填时是 null，不当成 0', () => {
  assert.equal(postTaxTotal({ count: 0, amount_fen: 0, post_tax_fen: 0, post_tax_missing: 0 }), null)
  assert.equal(postTaxTotal({ count: 3, amount_fen: 30_000, post_tax_fen: 0, post_tax_missing: 3 }), null)
  assert.deepEqual(postTaxTotal({ count: 48, amount_fen: 596_300, post_tax_fen: 66_000, post_tax_missing: 46 }), { fen: 66_000, missing: 46 })
  assert.deepEqual(postTaxTotal({ count: 2, amount_fen: 100, post_tax_fen: 0, post_tax_missing: 0 }), { fen: 0, missing: 0 })
})

test('打款合计的写法：税后都没填时不写税后合计', () => {
  assert.equal(paymentTotalsText({ count: 0, amount_fen: 0, post_tax_fen: 0, post_tax_missing: 0 }), '税前 ¥ 0.00')
  assert.equal(paymentTotalsText({ count: 3, amount_fen: 30_000, post_tax_fen: 0, post_tax_missing: 3 }), '税前 ¥ 300.00')
  assert.equal(
    paymentTotalsText({ count: 48, amount_fen: 596_300, post_tax_fen: 66_000, post_tax_missing: 46 }),
    '税前 ¥ 5,963.00 · 税后 ¥ 660.00（46 笔未填税后）',
  )
  assert.equal(paymentTotalsText({ count: 2, amount_fen: -5_000, post_tax_fen: -4_600, post_tax_missing: 0 }), '税前 -¥ 50.00 · 税后 -¥ 46.00')
})

function pay(id: number, member_name: string, amount_fen: number, payment_date: string, post_tax_fen: number | null = null) {
  return { id, member_id: id, member_name, amount_fen, post_tax_fen, payment_date, notes: '', created_at: 1_700_000_000 + id }
}

describe('打款记录的排序', () => {
  test('按打款日期倒序时照常按页向接口要；别的列、别的方向要先取回全部', () => {
    assert.equal(serverOrdered(null), true)
    assert.equal(serverOrdered(PAYMENT_DEFAULT_SORT), true)
    assert.equal(serverOrdered({ key: 'date', dir: 'asc' }), false)
    assert.equal(serverOrdered({ key: 'amount', dir: 'desc' }), false)
    assert.equal(serverOrdered({ key: 'member', dir: 'asc' }), false)
  })

  test('排的是全部记录，再分页：第 2 页接着第 1 页往下', () => {
    const rows = Array.from({ length: 45 }, (_, i) => pay(i + 1, '成员' + (i % 3), (i % 7) * 100 + i, '2026-11-' + String((i % 28) + 1).padStart(2, '0')))
    const sorted = sortRows(rows, { key: 'amount', dir: 'desc' }, paymentSortValue, (p) => p.id)
    const first = slicePage(sorted, 1)
    const second = slicePage(sorted, 2)
    const third = slicePage(sorted, 3)
    assert.equal(first.length, 20)
    assert.equal(second.length, 20)
    assert.equal(third.length, 5)
    assert.ok(Math.min(...first.map((p) => p.amount_fen)) >= Math.max(...second.map((p) => p.amount_fen)))
    assert.deepEqual([...first, ...second, ...third].map((p) => p.id), sorted.map((p) => p.id))
  })

  test('没填税后的不论升降都排在最后；同一天的按记录编号定先后', () => {
    const rows = [pay(1, '甲', 100, '2026-11-01', null), pay(2, '乙', 200, '2026-11-01', 150), pay(3, '丙', 300, '2026-11-02', 50)]
    assert.deepEqual(sortRows(rows, { key: 'postTax', dir: 'desc' }, paymentSortValue, (p) => p.id).map((p) => p.id), [2, 3, 1])
    assert.deepEqual(sortRows(rows, { key: 'postTax', dir: 'asc' }, paymentSortValue, (p) => p.id).map((p) => p.id), [3, 2, 1])
    assert.deepEqual(sortRows(rows, { key: 'date', dir: 'asc' }, paymentSortValue, (p) => p.id).map((p) => p.id), [1, 2, 3])
  })

  test('冲正（负数）按大小排在最小', () => {
    const rows = [pay(1, '甲', 500, '2026-11-01'), pay(2, '乙', -500, '2026-11-02'), pay(3, '丙', 100, '2026-11-03')]
    assert.deepEqual(sortRows(rows, { key: 'amount', dir: 'asc' }, paymentSortValue, (p) => p.id).map((p) => p.id), [2, 3, 1])
  })
})
