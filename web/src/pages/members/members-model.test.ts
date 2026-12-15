import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { Component } from '@/types/components'

import {
  checkMemberDraft,
  memberCardMeta,
  cycleText,
  draftOf,
  memberComponents,
  memberPatchOf,
  periodTotals,
  sortMemberShares,
  sortMembers,
} from './members-model.ts'

/** 按「每 cycle 天提醒」填的表单不通过时的各格错误（通过时是空对象）。 */
function draftErrors(name: string, cycle = '30', others: string[] = ['成员甲']) {
  const r = checkMemberDraft({ name, remind: true, cycle }, others)
  return r.ok ? {} : r.errors
}

describe('成员表单', () => {
  test('新建的默认值：每 15 天提醒（与接口不传周期时的默认相同）', () => {
    assert.deepEqual(draftOf(null), { name: '', remind: true, cycle: '15' })
    assert.deepEqual(draftOf({ name: '成员丁', payout_cycle_days: null }), { name: '成员丁', remind: false, cycle: '15' })
  })

  test('通过：名称去掉首尾空白，不提醒时周期是 null', () => {
    assert.deepEqual(checkMemberDraft({ name: '  成员己 ', remind: true, cycle: '30' }, ['成员甲']), {
      ok: true,
      value: { name: '成员己', payout_cycle_days: 30 },
    })
    assert.deepEqual(checkMemberDraft({ name: '成员己', remind: false, cycle: 'abc' }, []), {
      ok: true,
      value: { name: '成员己', payout_cycle_days: null },
    })
  })

  test('不通过：名称为空 / 太长 / 重名，周期不是 1–365 的整数', () => {
    assert.equal(draftErrors('  ').name, '请输入名称')
    assert.equal(draftErrors('字'.repeat(65)).name, '最多 64 个字')
    assert.equal(draftErrors('字'.repeat(64)).name, undefined)
    assert.equal(draftErrors('成员甲').name, '「成员甲」已存在')
    assert.equal(draftErrors('成员己', '0').cycle, '应为 1–365 的整数')
    for (const cycle of ['0', '366', '1.5', '', '-3']) assert.ok(draftErrors('成员己', cycle).cycle, cycle)
    assert.equal(draftErrors('成员己', '365').cycle, undefined)
    assert.equal(draftErrors('成员己', '1').cycle, undefined)
  })

  test('修改时只带改了的字段', () => {
    const member = { name: '成员乙', payout_cycle_days: 30 }
    assert.equal(memberPatchOf(member, { name: '成员乙', payout_cycle_days: 30 }), null)
    assert.deepEqual(memberPatchOf(member, { name: '成员乙（财务）', payout_cycle_days: 30 }), { name: '成员乙（财务）' })
    assert.deepEqual(memberPatchOf(member, { name: '成员乙', payout_cycle_days: null }), { payout_cycle_days: null })
  })

  test('打款周期的写法、在职的排前面', () => {
    assert.equal(cycleText(30), '每 30 天')
    assert.equal(cycleText(null), '不提醒')
    assert.deepEqual(
      sortMembers([
        { id: 1, is_active: false },
        { id: 3, is_active: true },
        { id: 2, is_active: true },
      ]).map((m) => m.id),
      [2, 3, 1],
    )
  })
})

const component = (id: number, owner: number | null, entries: [number, number][] | null): Component => ({
  id,
  account_id: 1,
  account_label: '账号 1',
  item_id: `46200000000000000${id}0`,
  name: `组件 ${id}`,
  owner_member_id: owner,
  owner_member_name: null,
  sync_interval_minutes: null,
  notes: '',
  platforms: [],
  never_listed: false,
  free: false,
  needs_shares: false,
  current_shares:
    entries === null
      ? null
      : {
          id,
          component_id: id,
          effective_from: '2026-03-01',
          note: '',
          created_at: 0,
          created_by: null,
          created_by_name: null,
          created_by_deleted: false,
          entries: entries.map(([member_id, ratio_bps]) => ({ member_id, member_name: '', ratio_bps })),
        },
})

test('名下的组件：有份的按比例从大到小，只是负责人的排后面', () => {
  const rows = memberComponents(
    [component(1, 1, [[1, 4000], [2, 6000]]), component(2, 2, [[1, 5000], [4, 5000]]), component(3, 1, null), component(4, 3, [[3, 10_000]])],
    1,
  )
  assert.deepEqual(
    rows.map((r) => [r.component.id, r.ratio_bps, r.effective_from, r.owner]),
    [
      [2, 5000, '2026-03-01', false],
      [1, 4000, '2026-03-01', true],
      [3, null, null, true],
    ],
  )
})

const shareRow = (component_id: number, ratio_bps: number | null) => ({ component_id, ratio_bps })
const periodRow = (earned_fen: number, paid_fen: number) => ({ earned_fen, paid_fen, unpaid_fen: earned_fen - paid_fen })

test('成员详情里名下的组件：有份的按比例从大到小，只是负责人的排后面', () => {
  assert.deepEqual(
    sortMemberShares([shareRow(4, null), shareRow(3, 2500), shareRow(1, 5000), shareRow(2, null), shareRow(5, 5000)]).map((r) => r.component_id),
    [1, 5, 3, 2, 4],
  )
})

test('各结算期应得的合计', () => {
  assert.deepEqual(periodTotals([periodRow(300, 150), periodRow(100, 100), periodRow(-1, -1)]), { earned: 399, paid: 249, unpaid: 150, count: 3 })
  assert.deepEqual(periodTotals([]), { earned: 0, paid: 0, unpaid: 0, count: 0 })
})

describe('手机上成员卡片的第二行', () => {
  test('打款周期：每几天打款，或不提醒打款', () => {
    assert.deepEqual(memberCardMeta(30, null), ['每 30 天打款'])
    assert.deepEqual(memberCardMeta(null, null), ['不提醒打款'])
  })

  test('有份的组件数取到了才写（0 个也写）', () => {
    assert.deepEqual(memberCardMeta(14, 3), ['每 14 天打款', '3 个组件'])
    assert.deepEqual(memberCardMeta(null, 0), ['不提醒打款', '0 个组件'])
  })
})
