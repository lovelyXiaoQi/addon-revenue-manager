import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { AccountRow, Deduction, StatementCheck } from '@/types/periods'

import {
  byGroup,
  canRevertToStatement,
  checkDrafts,
  draftOf,
  errorTarget,
  frozenDeductions,
  groupOf,
  parsePercent,
  scopeText,
  showsDeductionColumns,
  statementAmount,
  statementTag,
  valueText,
  type DeductionDraft,
} from './deduction-model.ts'

const item = (o: Partial<Deduction>): Deduction => ({
  name: '增值税',
  stage: 'tax',
  kind: 'percent',
  value: 600,
  account_id: null,
  platform: null,
  component_id: null,
  component_name: null,
  ...o,
})

const check = (o: Partial<StatementCheck>): StatementCheck => ({ state: 'none', statement_id: null, amount_fen: null, count: 0, ...o })

const label = (id: number) => `账号 ${id}`

const draft = (o: Partial<DeductionDraft>): DeductionDraft => ({ key: 'k', name: '增值税', group: 'tax', kind: 'percent', value: '6', scope: 'all', ...o })

describe('扣除项的列表', () => {
  const vat = item({})
  const ads = item({ name: '广告费', stage: 'cost', kind: 'fixed', value: 200_000 })
  const promo = item({ name: '宣传', stage: 'cost', kind: 'fixed', value: 20_000, component_id: 1, component_name: '齿轮工坊' })
  const server = item({ name: '服务器', stage: 'cost', kind: 'percent', value: 625, account_id: 2, platform: 'pc' })

  test('三类、排序、方式与数值、范围', () => {
    assert.deepEqual([vat, ads, promo].map(groupOf), ['tax', 'cost', 'component'])
    assert.deepEqual(
      byGroup([promo, ads, vat, server]).map((d) => d.name),
      ['增值税', '广告费', '服务器', '宣传'],
    )
    assert.deepEqual([valueText(vat), valueText(server), valueText(ads)], ['6.00%', '6.25%', '¥ 2,000.00'])
    assert.deepEqual([scopeText(vat, label), scopeText(server, label), scopeText(promo, label), scopeText({ ...promo, component_name: '' }, label)], [
      '全部',
      '账号 2 · PC',
      '齿轮工坊',
      '组件 #1',
    ])
  })

  test('扣除列只在有扣除时显示', () => {
    assert.equal(showsDeductionColumns([], [{ tax_fen: 0, cost_fen: 0 }]), false)
    assert.equal(showsDeductionColumns(undefined, [{ tax_fen: null, cost_fen: null }]), false)
    assert.equal(showsDeductionColumns([vat], []), true)
    // 扣除项后来删了、定格的数还在
    assert.equal(showsDeductionColumns([], [{ tax_fen: 12, cost_fen: 0 }]), true)
  })

  test('定格了扣除的期（改任何一行的到账，整期需重新计算）', () => {
    const base = { calculated: true, deductions_preview: false, deductions: [{ ...vat, amount_fen: 1 }] }
    assert.equal(frozenDeductions([base]), true)
    assert.equal(frozenDeductions([{ ...base, deductions: [] }]), false)
    assert.equal(frozenDeductions([{ ...base, deductions_preview: true, calculated: false }]), false)
  })
})

const row = (c: Partial<StatementCheck>, bank: number | null = 100) =>
  ({ statement_check: check(c), bank_amount_fen: bank }) as Pick<AccountRow, 'statement_check' | 'bank_amount_fen'>

describe('到账和结算单的对照', () => {
  test('徽标：不一致、多张、用不了（按原因）、没录且未出单；一致、未填不标', () => {
    assert.deepEqual(statementTag(row({ state: 'mismatch', amount_fen: 90 })), { tone: 'warn', label: '与结算单不一致' })
    assert.deepEqual(statementTag(row({ state: 'ambiguous', count: 2 })), { tone: 'warn', label: '同月多张' })
    assert.deepEqual(
      (['bad_status', 'negative', 'too_large'] as const).map((reason) => statementTag(row({ state: 'unusable', reason }))?.label),
      ['结算单状态不可用', '结算单扣费大于税前', '结算单金额超限'],
    )
    assert.deepEqual(statementTag(row({ state: 'none' }, null)), { tone: 'neutral', label: '未出单' })
    assert.equal(statementTag(row({ state: 'none' })), null)
    assert.equal(statementTag(row({ state: 'match', amount_fen: 0 }, 0)), null)
    assert.equal(statementTag(row({ state: 'unfilled', amount_fen: 5 }, null)), null)
  })

  test('改回结算单：录了到账、和用得了的那张对不上', () => {
    assert.equal(canRevertToStatement(row({ state: 'mismatch', amount_fen: 90 })), true)
    assert.equal(canRevertToStatement(row({ state: 'match', amount_fen: 100 })), false)
    assert.equal(canRevertToStatement(row({ state: 'unusable', reason: 'bad_status' })), false)
    assert.deepEqual(
      [statementAmount(check({ state: 'mismatch', amount_fen: 90 })), statementAmount(check({ state: 'unusable', amount_fen: null })), statementAmount(check({ state: 'match', amount_fen: 0 }))],
      [90, null, 0],
    )
  })
})

describe('编辑', () => {
  test('草稿：百分数、元、范围的写法来回', () => {
    assert.deepEqual(draftOf(item({ value: 625 }), 'a'), { key: 'a', name: '增值税', group: 'tax', kind: 'percent', value: '6.25', scope: 'all' })
    assert.deepEqual(draftOf(item({ value: 1300 }), 'a').value, '13')
    assert.deepEqual(draftOf(item({ name: '宣传', stage: 'cost', kind: 'fixed', value: 200_050, component_id: 7 }), 'b'), {
      key: 'b',
      name: '宣传',
      group: 'component',
      kind: 'fixed',
      value: '2000.50',
      scope: 'c:7',
    })
    assert.equal(draftOf(item({ account_id: 3, platform: 'pe' }), 'c').scope, '3:pe')
    assert.deepEqual(parsePercent('6.25%'), { ok: true, bps: 625 })
    assert.deepEqual(parsePercent('100'), { ok: true, bps: 10_000 })
    assert.equal(parsePercent('100.01').ok, false)
    assert.equal(parsePercent('6.255').ok, false)
    assert.equal(parsePercent('').ok, false)
  })

  test('保存前的检查：每个出错的格子一条；没错时给出请求体', () => {
    const ok = checkDrafts([
      draft({}),
      draft({ key: 'b', name: ' 广告费 ', group: 'cost', kind: 'fixed', value: '2,000.00', scope: '2:pc' }),
      draft({ key: 'c', name: '宣传', group: 'component', kind: 'fixed', value: '200', scope: 'c:1' }),
    ])
    assert.deepEqual(ok.errors, [])
    assert.deepEqual(ok.items, [
      { name: '增值税', stage: 'tax', kind: 'percent', value: 600 },
      { name: '广告费', stage: 'cost', kind: 'fixed', value: 200_000, account_id: 2, platform: 'pc' },
      { name: '宣传', stage: 'cost', kind: 'fixed', value: 20_000, component_id: 1 },
    ])
    const bad = checkDrafts([
      draft({ name: '' }),
      draft({ key: 'b', value: '120' }),
      draft({ key: 'c', name: '增值税', group: 'tax' }),
      draft({ key: 'd', name: '宣传', group: 'component', kind: 'fixed', value: '0', scope: '' }),
      // 同名但阶段不同：可以
      draft({ key: 'e', name: '增值税', group: 'cost', kind: 'fixed', value: '1' }),
    ])
    assert.deepEqual(
      bad.errors.map((e) => [e.index, e.field, e.message]),
      [
        [0, 'name', '请填名称'],
        [1, 'value', '不超过 100%'],
        [2, 'name', '同一阶段内重名'],
        [3, 'value', '要大于 0'],
        [3, 'scope', '请选组件'],
      ],
    )
  })

  test('服务端的错误按错误体的 index 对到行，按代号对到格', () => {
    assert.deepEqual(errorTarget('bad_deduction_name', 1, 3), { index: 1, field: 'name' })
    assert.deepEqual(errorTarget('duplicate_deduction_name', 2, 3), { index: 2, field: 'name' })
    assert.deepEqual(errorTarget('bad_deduction_value', 0, 3), { index: 0, field: 'value' })
    assert.deepEqual(errorTarget('bad_deduction_kind', 0, 3), { index: 0, field: 'value' })
    assert.deepEqual(errorTarget('component_not_registered', 1, 3), { index: 1, field: 'scope' })
    assert.deepEqual(errorTarget('bad_deduction_stage', 2, 3), { index: 2, field: 'scope' })
    // 不是对得到格的代号、没有 index、index 超出编辑中的行：不对到行（整个表单一行）
    assert.equal(errorTarget('deductions_stale', null, 3), null)
    assert.equal(errorTarget('bad_deduction_value', null, 3), null)
    assert.equal(errorTarget('bad_deduction_value', 5, 3), null)
  })
})
