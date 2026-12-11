import assert from 'node:assert/strict'
import { describe, test } from 'node:test'

import type { StopEntry, StopKind, StopTodo, Todo } from '@/types/overview'

import { formatClock, formatStamp } from '../../lib/format.ts'
import { NOTIFY_CHANNELS, QQ_SETTINGS, STOP_TITLE, describeStopEntry, describeTodo, stopEntryTo, todoKey, uploadsUrgent, urgentFirst } from './todo-model.ts'

const NOW = 1_796_620_200

describe('待处理事项：通知渠道和 QQ', () => {
  test('没有启用的通知渠道：带上最近 24 小时没发出去的条数，链到通知设置的渠道列表', () => {
    const view = describeTodo({ kind: 'notify_no_channel', count: 7 }, NOW)
    assert.equal(view.object, '没有启用的通知渠道')
    assert.equal(view.fact, '最近 24 小时 7 条通知未发出')
    assert.equal(view.to, NOTIFY_CHANNELS)
    assert.equal(NOTIFY_CHANNELS, '/system/notify')
    assert.equal(view.status, 'failed')
    assert.equal(todoKey({ kind: 'notify_no_channel', count: 7 }), 'notify_no_channel')
  })

  test('QQ 没有渠道、渠道停用：文案照问题代号，reason 为空时只写从什么时候起，链到 QQ 机器人那一块', () => {
    const since = NOW - 3600
    const missing = describeTodo({ kind: 'qq_problem', problem: 'channel_missing', reason: '', since }, NOW)
    assert.equal(missing.object, '没有 QQ 渠道，通知不会发到群里')
    assert.equal(missing.fact, `${formatStamp(since, NOW)} 起`)
    assert.equal(missing.tag, 'QQ 机器人')
    assert.equal(missing.to, QQ_SETTINGS)
    const disabled = describeTodo({ kind: 'qq_problem', problem: 'channel_disabled', reason: '', since }, NOW)
    assert.equal(disabled.object, 'QQ 渠道已停用，通知不会发到群里')
    assert.equal(disabled.to, QQ_SETTINGS)
    assert.notEqual(
      todoKey({ kind: 'qq_problem', problem: 'channel_missing', reason: '', since }),
      todoKey({ kind: 'qq_problem', problem: 'channel_disabled', reason: '', since }),
    )
  })

  test('待审批的提交、被退回的提交：份数，链到上传列表按状态筛好', () => {
    const pending = describeTodo({ kind: 'submissions_pending', count: 3 }, NOW)
    assert.deepEqual([pending.status, pending.object, pending.fact, pending.action, pending.to], ['pendingApproval', '提交', '3 份', '审批', '/uploads?state=pending'])
    const returned = describeTodo({ kind: 'submissions_returned', count: 1 }, NOW)
    assert.deepEqual([returned.status, returned.fact, returned.to], ['returned', '1 份', '/uploads?state=returned&mine=1'])
    assert.notEqual(todoKey({ kind: 'submissions_pending', count: 3 }), todoKey({ kind: 'submissions_returned', count: 3 }))
  })

  test('原来的几类照旧', () => {
    const fault = describeTodo({ kind: 'program_fault', where: '读网易：看站内消息', failures: 4, since: NOW - 600 }, NOW)
    assert.equal(fault.tag, '程序错误')
    assert.equal(fault.to, '/system/notify?tab=history&category=system')
    const stopped = describeTodo({ kind: 'qq_problem', problem: 'active_stopped', reason: '错误码 40034999', since: NOW - 600 }, NOW)
    assert.equal(stopped.fact, `错误码 40034999 · ${formatStamp(NOW - 600, NOW)} 起`)
    assert.deepEqual(describeTodo({ kind: 'qq_review', count: 2, channel_id: 5 }, NOW), {
      status: 'pendingReview',
      object: 'QQ 渠道',
      fact: '2 条',
      action: '核实',
      to: QQ_SETTINGS,
    })
  })
})

describe('待处理事项：结算期的几件事', () => {
  test('待计算、到账与结算单不符、扣除项和分成算后改过：都链到那一期，用词短', () => {
    const views = [
      describeTodo({ kind: 'period_uncalculated', period_id: 3, period_label: '2026-11', account_labels: ['账号 1 PE', '账号 2'] }, NOW),
      describeTodo({ kind: 'bank_mismatch', period_id: 3, period_label: '2026-11', account_labels: ['账号 1 PE'] }, NOW),
      describeTodo({ kind: 'deductions_changed', period_id: 2, period_label: '2026-10' }, NOW),
      describeTodo({ kind: 'shares_changed', period_id: 2, period_label: '2026-10', account_labels: ['账号 2'], count: 1 }, NOW),
    ]
    assert.deepEqual(
      views.map((v) => [v.tag, v.object, v.fact, v.action, v.to]),
      [
        ['待计算', '2026-11 结算期', '账号 1 PE、账号 2', '计算', '/periods/3'],
        ['到账与结算单不符', '2026-11 结算期', '账号 1 PE', '核对', '/periods/3'],
        ['扣除项算后改过', '2026-10 结算期', undefined, '重新计算', '/periods/2'],
        ['分成算后改过', '2026-10 结算期', '账号 2 · 1 个组件', '重新计算', '/periods/2'],
      ],
    )
    assert.equal(todoKey({ kind: 'bank_mismatch', period_id: 3, period_label: '2026-11', account_labels: [] }), 'bank_mismatch-3')
  })
})

/** 一件（用不到的字段是空的）。 */
const entry = (over: Partial<StopEntry> = {}): StopEntry => ({
  submission_id: null,
  submission_kind: '',
  operation_id: null,
  op_kind: '',
  listing_id: null,
  component_id: null,
  component_name: '',
  account_id: 1,
  account_label: '账号 1',
  title: '',
  platform: 'pe',
  at: NOW - 3600,
  urgent: false,
  code: '',
  fields: [],
  valid_until: null,
  count: 0,
  master_name: '',
  master_not_attached: false,
  uncertain_create_ids: [],
  related_changed_version_only: false,
  ...over,
})
const todo = (kind: StopKind, entries: StopEntry[], urgent = false): StopTodo => ({ kind, count: entries.length, since: NOW - 3600, urgent, entries })

/** 一件的要点：「颜色:文字」。 */
const points = (kind: StopKind, e: StopEntry, now = NOW) => describeStopEntry(kind, e, now).points.map((p) => `${p.tone}:${p.text}`)

describe('发往网易、作品操作停下来等人的十二类', () => {

  test('每类一行：短标题、件数（未了结的新建是条数）、最早的时刻；要紧的用失败的样式', () => {
    assert.deepEqual(Object.values(STOP_TITLE), [
      '发送结果不明',
      '未了结的新建',
      '作品操作结果不明',
      '副包缺失',
      '文件已传完待确认',
      '发送失败',
      '发送等确认排队',
      '作品操作等确认排队',
      '已批准未发往网易',
      '已传到网易未提审',
      '审核通过未上架',
      '审核驳回未处理',
    ])
    const view = describeTodo(todo('send_unknown', [entry({ submission_id: 45 })], true), NOW)
    assert.deepEqual([view.status, view.tag, view.object, view.fact], ['failed', '发送结果不明', '1 件', `${formatStamp(NOW - 3600, NOW)} 起`])
    const creates: StopTodo = { kind: 'uncertain_creates', count: 5, since: NOW, urgent: true, entries: [entry({ count: 5 })] }
    assert.equal(describeTodo(creates, NOW).object, '5 条')
    assert.equal(describeTodo(todo('send_failed', [entry()]), NOW).status, 'pendingReview')
    assert.equal(todoKey(creates), 'uncertain_creates')
  })

  test('各类的要点：回执有效时刻 / 已过期、失败的短词与网易指出的字段、作品操作的三种结果、副包缺失、主包未挂、账号与条数', () => {
    const commit = entry({ submission_id: 38, title: '农场小动物', valid_until: NOW + 20 * 60, urgent: true })
    assert.deepEqual(points('send_awaiting_commit', commit), [`bad:回执有效到 ${formatClock(NOW + 20 * 60)}`])
    assert.deepEqual(points('send_awaiting_commit', { ...commit, urgent: false }, NOW - 3600), [`plain:回执有效到 ${formatClock(NOW + 20 * 60)}`])
    assert.deepEqual(points('send_awaiting_commit', commit, NOW + 20 * 60), ['bad:回执已过期，重新发送'])
    assert.deepEqual(points('send_failed', entry({ code: 'netease_rejected', fields: ['item_name', 'channel'] })), ['bad:网易拒绝', 'plain:网易指出：item_name、channel'])
    assert.deepEqual(points('send_failed', entry({ code: 'upload_failed' })), ['bad:传文件失败'])
    assert.deepEqual(
      ['slaves_missing', 'related_changed', 'unexpected_online', 'write_unknown'].map((code) => points('work_op_unknown', entry({ op_kind: 'attach_master', code }))),
      [['plain:挂到主包', 'bad:副包少了'], ['plain:挂到主包', 'bad:主包或副包变了'], ['plain:挂到主包', 'bad:取消预约后已上架'], ['plain:挂到主包']],
    )
    // 只有主包的版本号变了：平常的说法；改价读到的定价不是发出去的
    assert.deepEqual(points('work_op_unknown', entry({ op_kind: 'attach_master', code: 'related_changed', related_changed_version_only: true })), ['plain:挂到主包', 'plain:只有主包的版本号变了'])
    assert.deepEqual(points('work_op_unknown', entry({ op_kind: 'change_price', code: 'price_mismatch' })), ['plain:改价', 'bad:读到的定价不是发出去的'])
    assert.deepEqual(points('review_rejected_idle', entry({ component_name: '像素画框' })), [])
    assert.deepEqual(points('work_op_confirm_queue', entry({ op_kind: 'apply_review' })), ['plain:提审'])
    assert.deepEqual(points('dlc_missing', entry({ master_name: '田园厨房', count: 1 })), ['plain:主包 田园厨房', 'bad:缺 1 件'])
    assert.deepEqual(points('sent_not_applied', entry({ submission_id: 52, master_not_attached: true })), ['warn:主包未挂', 'plain:提交 #52'])
    assert.deepEqual(points('sent_not_applied', entry({ submission_id: 40 })), ['plain:提交 #40'])
    const account = describeStopEntry('uncertain_creates', entry({ account_label: '账号 2', count: 5, title: '矿洞探险' }), NOW)
    assert.deepEqual([account.name, account.where, account.points.map((p) => p.text)], ['账号 2', '', ['5 条', '最早「矿洞探险」']])
    // 作品名：发往网易的用提交里的，没有时组件名、提交号；作品操作的用组件名
    assert.deepEqual(
      [describeStopEntry('send_unknown', entry({ submission_id: 45, title: '像素家具' }), NOW), describeStopEntry('send_unknown', entry({ submission_id: 46 }), NOW)].map((v) => [v.name, v.ref, v.where]),
      [
        ['像素家具', '#45', '账号 1 · PE'],
        ['提交 #46', '#46', '账号 1 · PE'],
      ],
    )
  })

  test('点一件去哪：提交详情、组件页的发布标签（定位到那次操作）、上传页顶上未了结的新建（定位到账号）', () => {
    assert.equal(stopEntryTo('send_failed', entry({ submission_id: 41 })), '/uploads/41')
    assert.equal(stopEntryTo('send_approved_idle', entry({ submission_id: 48 })), '/uploads/48')
    assert.equal(stopEntryTo('work_op_unknown', entry({ component_id: 5, operation_id: 21 })), '/components/5?tab=release#work-op-21')
    assert.equal(stopEntryTo('dlc_missing', entry({ component_id: 26, operation_id: 23 })), '/components/26?tab=release#work-op-23')
    assert.equal(stopEntryTo('sent_not_applied', entry({ component_id: 15, submission_id: 52 })), '/components/15?tab=release')
    assert.equal(stopEntryTo('accepted_not_online', entry({ component_id: 19 })), '/components/19?tab=release')
    assert.equal(stopEntryTo('uncertain_creates', entry({ account_id: 2 })), '/uploads?uncertain_account=2')
    // 有编号时定位到最早那一条
    assert.equal(stopEntryTo('uncertain_creates', entry({ account_id: 2, uncertain_create_ids: [3, 5] })), '/uploads?uncertain=3')
    assert.equal(stopEntryTo('review_rejected_idle', entry({ component_id: 7, listing_id: 71 })), '/components/7?tab=release')
  })

  test('要紧的排前面；侧栏「上传」的要紧件数：发送结果不明、未了结的新建的条数、回执快过期的待确认', () => {
    const pending: Todo = { kind: 'submissions_pending', count: 2 }
    const failed = todo('send_failed', [entry()])
    const unknown = todo('send_unknown', [entry({ urgent: true }), entry({ urgent: true })], true)
    const creates: StopTodo = { kind: 'uncertain_creates', count: 3, since: NOW, urgent: true, entries: [entry({ count: 3, urgent: true })] }
    const commit = todo('send_awaiting_commit', [entry({ urgent: true }), entry()], true)
    const op = todo('work_op_unknown', [entry({ urgent: true })], true)
    assert.deepEqual(
      urgentFirst([pending, failed, unknown, creates, commit, op]).map((t) => t.kind),
      ['send_unknown', 'uncertain_creates', 'send_awaiting_commit', 'work_op_unknown', 'submissions_pending', 'send_failed'],
    )
    assert.equal(uploadsUrgent([pending, failed, unknown, creates, commit, op]), 2 + 3 + 1)
    assert.equal(uploadsUrgent([pending]), 0)
  })
})
