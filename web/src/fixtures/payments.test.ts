/*
 * 打款、结余、年终结算的示例数据：口径与 internal/ledger 的 Balances、YearEnd 一致，写操作之后结余跟着变。
 * （node --test 每个文件一个进程，这里改动内存里的示例数据不会影响别的测试文件。）
 */
import assert from 'node:assert/strict'
import { test } from 'node:test'

import { MEMBERS, patchMember } from './members.ts'
import {
  BALANCES,
  PAYMENTS,
  addPayment,
  allocate,
  balanceOf,
  paymentByRequestId,
  payoutsOf,
  refreshBalances,
  removePayment,
  yearEnd,
} from './payments.ts'

const pick = (rows: readonly { member_id: number; surplus_fen: number; is_active: boolean }[]) =>
  rows.map((r) => [r.member_id, r.surplus_fen, r.is_active])

test('年终结算：今年的数字与结余一致（示例里的应得和打款都在 2026 年），停用且没有往来的成员不列', () => {
  const rows = yearEnd(2026, null)
  assert.deepEqual(pick(rows), [
    [1, 392_000, true],
    [2, 286_450, true],
    [3, 172_800, true],
    [4, 80_000, true],
    // 成员己：只有一笔预支
    [6, -50_000, true],
  ])
  for (const r of rows) assert.equal(r.surplus_fen, r.earned_fen - r.paid_fen)
  // 指定成员时停用的也列（只有 .own 的人看自己）
  assert.deepEqual(pick(yearEnd(2026, 5)), [[5, 0, false]])
})

test('年终结算：没有往来的年份列出全部在职成员，都是 0', () => {
  assert.deepEqual(pick(yearEnd(2025, null)), [
    [1, 0, true],
    [2, 0, true],
    [3, 0, true],
    [4, 0, true],
    [6, 0, true],
  ])
})

test('记一笔、删一笔：新的在前，结余跟着变，删掉之后复原', () => {
  const before = BALANCES.find((b) => b.member_id === 2)?.balance_fen
  const p = addPayment(
    { member_id: 2, member_name: '成员乙', amount_fen: 300_000, post_tax_fen: null, payment_date: '2026-12-07', notes: '' },
    1_796_620_200,
  )
  assert.equal(PAYMENTS[0]?.id, p.id, '新记录排在最前')
  const after = BALANCES.find((b) => b.member_id === 2)
  assert.equal(after?.balance_fen, (before ?? 0) - 300_000)
  assert.ok((after?.balance_fen ?? 0) < 0, '打多了，结余为负')
  assert.equal(after?.last_payment_date, '2026-12-07')
  // 年终结算按打款日期算在 2026 年
  assert.equal(yearEnd(2026, 2)[0]?.paid_fen, (after?.paid_fen ?? 0))

  assert.equal(removePayment(p.id)?.id, p.id)
  assert.equal(removePayment(p.id), undefined, '删过的再删是不存在')
  assert.equal(BALANCES.find((b) => b.member_id === 2)?.balance_fen, before)
})

test('冲正（负数）让已打款变少、结余变多', () => {
  const before = BALANCES.find((b) => b.member_id === 3)
  const p = addPayment(
    { member_id: 3, member_name: '成员丙', amount_fen: -10_000, post_tax_fen: null, payment_date: '2026-12-01', notes: '冲正' },
    1_796_620_200,
  )
  assert.equal(BALANCES.find((b) => b.member_id === 3)?.balance_fen, (before?.balance_fen ?? 0) + 10_000)
  removePayment(p.id)
})

test('停用的成员还有余额或还在分成比例里时，结余列表照样列出（标成停用）；结清了、也不在比例里的不列', () => {
  patchMember(4, { is_active: false })
  refreshBalances()
  // 丁停用了，但还有 800.00 没打、也还在田园厨房等组件的比例里：照样在名单里
  assert.deepEqual(
    BALANCES.map((b) => [b.member_id, b.is_active, b.in_current_shares]),
    [
      [1, true, true],
      [2, true, true],
      [3, true, true],
      [4, false, true],
      [6, true, false],
    ],
  )
  assert.deepEqual(pick(yearEnd(2026, null)).find((r) => r[0] === 4), [4, 80_000, false])
  const ding = MEMBERS.find((m) => m.id === 4)
  assert.ok(ding)
  assert.equal(balanceOf(ding).balance_fen, 80_000)
  // 戊：停用、结余 0、不在任何比例里 → 不列
  assert.ok(!BALANCES.some((b) => b.member_id === 5))
  patchMember(4, { is_active: true })
  refreshBalances()
})

test('「上次打款」只看正数的打款：冲正不重置打款提醒', () => {
  const before = BALANCES.find((b) => b.member_id === 1)
  const p = addPayment(
    { member_id: 1, member_name: '成员甲', amount_fen: -100, post_tax_fen: null, payment_date: '2026-12-05', notes: '冲正' },
    1_796_620_200,
  )
  const after = BALANCES.find((b) => b.member_id === 1)
  assert.equal(after?.last_payment_date, before?.last_payment_date)
  assert.equal(after?.balance_fen, (before?.balance_fen ?? 0) + 100)
  removePayment(p.id)
})

test('请求编号：同一个编号、同样的内容只记一笔；内容不一样是冲突；那一笔删掉以后再来是「已删除」（编号独立保留，不再记）', () => {
  const input = { member_id: 2, amount_fen: 1_000, post_tax_fen: null, payment_date: '2026-12-07', notes: '' }
  assert.equal(paymentByRequestId('pay-1', input), null)
  const first = addPayment({ ...input, member_name: '成员乙' }, 1_796_620_200, 'pay-1')
  assert.equal(paymentByRequestId('pay-1', input), first)
  assert.equal(paymentByRequestId('pay-1', { ...input, amount_fen: 2_000 }), 'conflict')
  removePayment(first.id)
  assert.equal(paymentByRequestId('pay-1', input), 'deleted')
  assert.equal(paymentByRequestId('pay-1', { ...input, amount_fen: 2_000 }), 'conflict')
})

test('按结算期分摊已付、未付（ledger.allocate）：先抵最早的应得，负数的期算作已付等于应得', () => {
  assert.deepEqual(allocate([100, 200, 300], 250), [100, 150, 0])
  assert.deepEqual(allocate([100, 200], 1000), [100, 200], '多付的不记到任何一期')
  assert.deepEqual(allocate([100, 0, -5, 200], 150), [100, 0, -5, 55], '负数的期算已付等于应得，它的绝对值拿去抵其它期')
  assert.deepEqual(allocate([100, 200], 0), [0, 0])
  assert.deepEqual(allocate([100, 200], -50), [0, 0], '打款合计是负数（只有冲正）时当作没付')
  // 示例数据：每位成员各期已付之和 = 打款合计与应得合计中较小的那个
  for (const memberId of [1, 2, 3, 4]) {
    const payouts = [...payoutsOf(memberId).values()]
    const paid = PAYMENTS.filter((p) => p.member_id === memberId).reduce((a, p) => a + p.amount_fen, 0)
    const earned = payouts.reduce((a, p) => a + p.paid + p.unpaid, 0)
    assert.equal(
      payouts.reduce((a, p) => a + p.paid, 0),
      Math.min(Math.max(paid, 0), earned),
      `成员 ${memberId}`,
    )
    assert.ok(payouts.every((p) => p.unpaid >= 0))
  }
})
