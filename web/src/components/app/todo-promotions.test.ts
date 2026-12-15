import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { PromotionEntry, PromotionKind, PromotionTodo, Todo } from '@/types/overview'

import { formatStamp } from '../../lib/format.ts'
import {
  CONFIRM_SOON,
  PROMOTION_TITLE,
  RETRY_SOON,
  deadlineSoon,
  describePromotionEntry,
  describeTodo,
  groupEntries,
  isGroupTodo,
  isPromotionTodo,
  promotionEntryTo,
  promotionsBadge,
  todoKey,
  urgentFirst,
} from './todo-model.ts'

const NOW = 1_796_620_200

const entry = (patch: Partial<PromotionEntry> = {}): PromotionEntry => ({
  promotion_id: 'op-1',
  account_id: 1,
  account_label: '青岚工坊',
  component_id: 104,
  component_name: '林间慢车',
  item_id: '4600000000000000014',
  platform: 'pe',
  start_time: 1_797_782_400, // 北京时间 2026-12-21 周一零时
  at: NOW - 600,
  urgent: false,
  code: '',
  valid_until: null,
  release_at: null,
  application_id: '',
  ...patch,
})

const group = (kind: PromotionKind, entries: PromotionEntry[], urgent = entries.some((e) => e.urgent)): PromotionTodo => ({
  kind,
  count: entries.length,
  since: Math.min(...entries.map((e) => e.at)),
  urgent,
  entries,
})

describe('推广位停下来等人的五类', () => {
  test('标题和推广位页面的说法一致；是能展开的一类', () => {
    assert.deepEqual(PROMOTION_TITLE, {
      promotion_confirm: '等待二次确认',
      promotion_confirm_expired: '确认已过期',
      promotion_unknown: '结果不明',
      promotion_retry: '可重试',
      promotion_to_modify: '网易待更正',
    })
    const t = group('promotion_unknown', [entry({ urgent: true })])
    assert.ok(isPromotionTodo(t) && isGroupTodo(t))
    assert.ok(!isPromotionTodo({ kind: 'submissions_pending', count: 1 }))
    assert.equal(todoKey(t), 'promotion_unknown')
  })

  test('等待二次确认：写最早的截止；不到 5 分钟写还剩几分钟，行和那一件都标红', () => {
    const later = entry({ promotion_id: 'b', urgent: true, valid_until: NOW + 9 * 60 })
    const calm = describeTodo(group('promotion_confirm', [later]), NOW)
    assert.deepEqual([calm.status, calm.tag, calm.object, calm.fact, calm.factUrgent], ['failed', '等待二次确认', '1 件', `最早 ${formatStamp(NOW + 9 * 60, NOW)} 截止`, undefined])
    const soon = entry({ promotion_id: 'a', urgent: true, valid_until: NOW + CONFIRM_SOON - 61 })
    const view = describeTodo(group('promotion_confirm', [soon, later]), NOW)
    assert.equal(view.fact, '还剩 4 分钟')
    assert.equal(view.factUrgent, true)
    const [first, second] = groupEntries(group('promotion_confirm', [soon, later]), NOW)
    assert.deepEqual(first?.points, [{ text: '12-21 周', tone: 'plain' }, { text: '还剩 4 分钟确认', tone: 'bad' }])
    assert.deepEqual(second?.points.at(-1), { text: `${formatStamp(NOW + 9 * 60, NOW)} 前确认`, tone: 'plain' })
    assert.equal(first?.urgent, true)
    assert.equal(first?.to, '/promotions?account=1&tab=records')
    assert.equal(first?.where, '青岚工坊 · PE')
    assert.equal(first?.name, '林间慢车')
  })

  test('确认已过期：写过期的时刻、取消后才能继续申请，链到申请记录', () => {
    const e = entry({ urgent: true, valid_until: NOW - 1800, at: NOW - 3000 })
    const view = describeTodo(group('promotion_confirm_expired', [e]), NOW)
    assert.deepEqual([view.status, view.tag, view.fact], ['failed', '确认已过期', `${formatStamp(NOW - 3000, NOW)} 起`])
    const v = describePromotionEntry('promotion_confirm_expired', e, NOW)
    assert.deepEqual(v.points.slice(1), [{ text: `${formatStamp(NOW - 1800, NOW)} 已过期`, tone: 'plain' }, { text: '取消后才能继续申请', tone: 'warn' }])
    assert.equal(v.to, '/promotions?account=1&tab=records')
  })

  test('结果不明：回执冲突标红；到了时刻写可以核实未受理，没到写几点以后', () => {
    const conflict = describePromotionEntry('promotion_unknown', entry({ urgent: true, code: 'receipt_conflict', application_id: 'r-1' }), NOW)
    assert.deepEqual(conflict.points.slice(1), [{ text: '回执和网易记录对不上', tone: 'bad' }, { text: '回执 r-1', tone: 'plain' }])
    const ready = describePromotionEntry('promotion_unknown', entry({ urgent: true, release_at: NOW - 60 }), NOW)
    assert.deepEqual(ready.points.at(-1), { text: '可以核实未受理', tone: 'plain' })
    const wait = describePromotionEntry('promotion_unknown', entry({ urgent: true, release_at: NOW + 300 }), NOW)
    assert.deepEqual(wait.points.at(-1), { text: `${formatStamp(NOW + 300, NOW)} 后可核实未受理`, tone: 'plain' })
  })

  test('可重试：时段结束前；不到 30 分钟的醒目（服务端不标要紧，这里照样标红）；链到排期预演', () => {
    const far = entry({ valid_until: NOW + 3 * 3600 })
    const calm = describeTodo(group('promotion_retry', [far]), NOW)
    assert.deepEqual([calm.status, calm.fact], ['pendingReview', `最早 ${formatStamp(NOW + 3 * 3600, NOW)} 截止`])
    assert.deepEqual(describePromotionEntry('promotion_retry', far, NOW).points.at(-1), { text: `${formatStamp(NOW + 3 * 3600, NOW)} 前可重试`, tone: 'plain' })
    const near = entry({ valid_until: NOW + RETRY_SOON - 600 })
    assert.ok(deadlineSoon('promotion_retry', near, NOW))
    const hot = describeTodo(group('promotion_retry', [near]), NOW)
    assert.deepEqual([hot.status, hot.fact, hot.factUrgent], ['failed', '还剩 20 分钟', true])
    assert.deepEqual(describePromotionEntry('promotion_retry', near, NOW).points.at(-1), { text: '还剩 20 分钟可重试', tone: 'bad' })
    assert.equal(promotionEntryTo('promotion_retry', near), '/promotions?account=1&tab=preview')
    // 过了截止的不算快到了（服务端也不会再给）
    assert.ok(!deadlineSoon('promotion_retry', entry({ valid_until: NOW - 1 }), NOW))
  })

  test('网易待更正：按「条」数，写申请号；没有截止也不写从什么时候起；找不到组件的退回作品 ID', () => {
    const e = entry({ promotion_id: '', component_id: null, component_name: '', platform: 'pc', application_id: 'app-7', at: NOW - 86400 })
    const view = describeTodo(group('promotion_to_modify', [e, { ...e, application_id: 'app-8' }]), NOW)
    assert.deepEqual([view.status, view.object, view.fact], ['pendingReview', '2 条', undefined])
    const v = describePromotionEntry('promotion_to_modify', e, NOW)
    assert.equal(v.name, '4600000000000000014')
    assert.equal(v.where, '青岚工坊 · PC')
    assert.deepEqual(v.points.at(-1), { text: '申请号 app-7', tone: 'plain' })
    assert.equal(v.to, '/promotions?account=1&tab=records')
    assert.notEqual(groupEntries(group('promotion_to_modify', [e, { ...e, application_id: 'app-8' }]), NOW).map((x) => x.key)[0], undefined)
  })

  test('侧栏角标：五类件数之和；有要紧的或截止快到了的是红的；悬停看各几件；别的类别不算', () => {
    const todos: Todo[] = [
      { kind: 'submissions_pending', count: 3 },
      group('promotion_retry', [entry({ valid_until: NOW + 3 * 3600 })]),
      group('promotion_to_modify', [entry(), entry({ application_id: 'x' })]),
    ]
    assert.deepEqual(promotionsBadge(todos, NOW), { count: 3, urgent: false, title: '1 件可重试、2 条网易待更正' })
    const urgent = [...todos, group('promotion_unknown', [entry({ urgent: true })])]
    assert.deepEqual(promotionsBadge(urgent, NOW), { count: 4, urgent: true, title: '1 件可重试、2 条网易待更正、1 件结果不明' })
    const soon = [group('promotion_retry', [entry({ valid_until: NOW + 60 })])]
    assert.equal(promotionsBadge(soon, NOW).urgent, true)
    assert.deepEqual(promotionsBadge([{ kind: 'submissions_pending', count: 3 }], NOW), { count: 0, urgent: false, title: '' })
  })

  test('要紧的排前面：推广位的要紧几类和发往网易的一样往前排，同一档里照服务端的先后', () => {
    const retry = group('promotion_retry', [entry()])
    const pending: Todo = { kind: 'submissions_pending', count: 1 }
    const confirm = group('promotion_confirm', [entry({ urgent: true, valid_until: NOW + 600 })])
    const expired = group('promotion_confirm_expired', [entry({ urgent: true, valid_until: NOW - 60 })])
    assert.deepEqual(urgentFirst([pending, retry, confirm, expired]).map((t) => t.kind), ['promotion_confirm', 'promotion_confirm_expired', 'submissions_pending', 'promotion_retry'])
  })
})
