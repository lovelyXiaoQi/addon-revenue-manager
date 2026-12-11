/*
 * 待处理事项每一项怎么写（components/app/todo-list.tsx 用）：状态、对象、事实、第二行、行尾的动作和链接。服务端只给结构化的
 * 数据，文字在这里组织。不涉及 React，node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 * 发往网易、作品操作停下来等人的十二类（StopTodo）每类一行、能展开看每一件：describeStopEntry 写每一件的要点和链接。
 */
import type { UnixSeconds } from '@/types/common'
import type { StopEntry, StopKind, StopTodo, Todo } from '@/types/overview'

import { formatClock, formatDaysLeft, formatMonthDay, formatStamp } from '../../lib/format.ts'
import { problemLabel } from '../../pages/system/notify-qq-model.ts'
import { errorLabel as sendErrorLabel } from '../../pages/uploads/send-model.ts'
import { kindLabel as opKindLabel } from '../../pages/works/work-model.ts'

/** 用到的状态（components/app/status 的键）。 */
export type TodoStatus =
  | 'sessionExpired'
  | 'checkFailed'
  | 'pendingEntry'
  | 'failed'
  | 'payoutDue'
  | 'unshared'
  | 'pendingReview'
  | 'pendingApproval'
  | 'returned'

export type TodoView = {
  status: TodoStatus
  /** 状态标签上的字（不给时用状态字典的叫法）。 */
  tag?: string
  /** 对象：网易账号、结算期、组件、成员、通知后台的哪一处。 */
  object: string
  /** 事实：期限、次数、哪几个账号。 */
  fact?: string
  /** 第二行：最近一次失败的时间和原话。 */
  detail?: string
  action: string
  to: string
}

/** 通知设置里 QQ 机器人那一块。 */
export const QQ_SETTINGS = '/system/notify?tab=channels#qq'

/** 通知设置的渠道列表。 */
export const NOTIFY_CHANNELS = '/system/notify'

/** 网易账号最近一次失败的时间和原话：「12:50 · 原因」。 */
function accountDetail(todo: { last_error: string; last_error_at: UnixSeconds | null }, now: UnixSeconds): string | undefined {
  if (!todo.last_error) return undefined
  return todo.last_error_at ? `${formatStamp(todo.last_error_at, now)} · ${todo.last_error}` : todo.last_error
}

export function describeTodo(todo: Todo, now: UnixSeconds): TodoView {
  if (isStopTodo(todo)) {
    return {
      status: todo.urgent ? 'failed' : 'pendingReview',
      tag: STOP_TITLE[todo.kind],
      object: `${todo.count} ${todo.kind === 'uncertain_creates' ? '条' : '件'}`,
      fact: todo.since > 0 ? `${formatStamp(todo.since, now)} 起` : undefined,
      action: '展开',
      to: '',
    }
  }
  switch (todo.kind) {
    case 'account_expired':
      return { status: 'sessionExpired', object: `网易${todo.account_label}`, detail: accountDetail(todo, now), action: '重新登录', to: '/system/accounts' }
    case 'account_error':
      return { status: 'checkFailed', object: `网易${todo.account_label}`, detail: accountDetail(todo, now), action: '查看', to: '/system/accounts' }
    case 'bank_missing':
      return {
        status: 'pendingEntry',
        object: `${todo.period_label} 结算期`,
        fact: todo.account_labels.join('、'),
        action: '录入',
        to: `/periods/${todo.period_id}`,
      }
    case 'period_uncalculated':
      return {
        status: 'pendingEntry',
        tag: '待计算',
        object: `${todo.period_label} 结算期`,
        fact: todo.account_labels.join('、'),
        action: '计算',
        to: `/periods/${todo.period_id}`,
      }
    case 'bank_mismatch':
      return {
        status: 'pendingReview',
        tag: '到账与结算单不符',
        object: `${todo.period_label} 结算期`,
        fact: todo.account_labels.join('、'),
        action: '核对',
        to: `/periods/${todo.period_id}`,
      }
    case 'deductions_changed':
      return { status: 'pendingReview', tag: '扣除项算后改过', object: `${todo.period_label} 结算期`, action: '重新计算', to: `/periods/${todo.period_id}` }
    case 'shares_changed':
      return {
        status: 'pendingReview',
        tag: '分成算后改过',
        object: `${todo.period_label} 结算期`,
        fact: `${todo.account_labels.join('、')} · ${todo.count} 个组件`,
        action: '重新计算',
        to: `/periods/${todo.period_id}`,
      }
    case 'sync_failed':
      return {
        status: 'failed',
        tag: '拉取失败',
        // 网易没给名字的退回显示这个平台上的作品 ID
        object: `${todo.component_name || todo.item_id} · ${todo.platform.toUpperCase()}`,
        fact: `连续 ${todo.failures} 次`,
        action: '查看',
        to: `/components/${todo.component_id}?tab=sync`,
      }
    case 'payout_due':
      return {
        status: 'payoutDue',
        object: todo.member_name,
        // 实际的截止日和剩几天（已过的是「已过 N 天」）；从没打过款的没有截止日
        fact: todo.next_deadline ? `${formatMonthDay(todo.next_deadline)} · ${formatDaysLeft(todo.days_left)}` : '未打过款',
        action: '记打款',
        to: `/payments?member=${todo.member_id}`,
      }
    case 'shares_missing':
      return { status: 'unshared', object: `${todo.component_ids.length} 个组件`, action: '设置', to: '/components?filter=unshared' }
    case 'program_fault':
      // 通知后台的哪一处、连续几次、从什么时候起；通知属于「系统问题」一类，链到送达记录里的这一类
      return {
        status: 'failed',
        tag: '程序错误',
        object: todo.where,
        fact: `连续 ${todo.failures} 次 · ${formatStamp(todo.since, now)} 起`,
        action: '查看',
        to: '/system/notify?tab=history&category=system',
      }
    case 'submissions_pending':
      return { status: 'pendingApproval', object: '提交', fact: `${todo.count} 份`, action: '审批', to: '/uploads?state=pending' }
    case 'submissions_returned':
      return { status: 'returned', object: '我的提交', fact: `${todo.count} 份`, action: '修改', to: '/uploads?state=returned&mine=1' }
    case 'notify_no_channel':
      // 通知哪儿都发不出去：链到渠道列表
      return {
        status: 'failed',
        tag: '通知',
        object: '没有启用的通知渠道',
        fact: `最近 24 小时 ${todo.count} 条通知未发出`,
        action: '设置',
        to: NOTIFY_CHANNELS,
      }
    case 'qq_problem':
      // 哪一类问题、原因（固定的说法、错误码）、从什么时候起；链到通知设置里 QQ 机器人那一块
      return {
        status: 'failed',
        tag: 'QQ 机器人',
        object: problemLabel(todo.problem),
        fact: [todo.reason, `${formatStamp(todo.since, now)} 起`].filter(Boolean).join(' · '),
        action: '查看',
        to: QQ_SETTINGS,
      }
    case 'qq_review':
      return { status: 'pendingReview', object: 'QQ 渠道', fact: `${todo.count} 条`, action: '核实', to: QQ_SETTINGS }
  }
}

/** 列表里每一项的键：同一类里分得开就行。 */
export function todoKey(todo: Todo): string {
  if (isStopTodo(todo)) return todo.kind
  switch (todo.kind) {
    case 'account_expired':
    case 'account_error':
      return `${todo.kind}-${todo.account_id}`
    case 'bank_missing':
    case 'period_uncalculated':
    case 'bank_mismatch':
    case 'deductions_changed':
    case 'shares_changed':
      return `${todo.kind}-${todo.period_id}`
    case 'sync_failed':
      return `${todo.kind}-${todo.component_id}-${todo.platform}`
    case 'payout_due':
      return `${todo.kind}-${todo.member_id}`
    case 'shares_missing':
      return todo.kind
    case 'program_fault':
      return `${todo.kind}-${todo.where}`
    case 'notify_no_channel':
    case 'submissions_pending':
    case 'submissions_returned':
      return todo.kind
    case 'qq_problem':
      return `${todo.kind}-${todo.problem}`
    case 'qq_review':
      return todo.kind
  }
}

// ───────────────────────── 发往网易、作品操作停下来等人的十二类 ─────────────────────────

/** 十二类的短标题（统一术语）。 */
export const STOP_TITLE: Readonly<Record<StopKind, string>> = {
  send_unknown: '发送结果不明',
  uncertain_creates: '未了结的新建',
  work_op_unknown: '作品操作结果不明',
  dlc_missing: '副包缺失',
  send_awaiting_commit: '文件已传完待确认',
  send_failed: '发送失败',
  send_confirm_queue: '发送等确认排队',
  work_op_confirm_queue: '作品操作等确认排队',
  send_approved_idle: '已批准未发往网易',
  sent_not_applied: '已传到网易未提审',
  accepted_not_online: '审核通过未上架',
  review_rejected_idle: '审核驳回未处理',
}

export const isStopTodo = (todo: Todo): todo is StopTodo => Object.hasOwn(STOP_TITLE, todo.kind)

const isUrgent = (t: Todo) => isStopTodo(t) && t.urgent

/** 要紧的排前面（同一档里照服务端给的先后）：发往网易、作品操作里有要紧的那几类。 */
export function urgentFirst(todos: readonly Todo[]): Todo[] {
  return [...todos.filter(isUrgent), ...todos.filter((t) => !isUrgent(t))]
}

/** 和上传有关的要紧的几件（侧栏「上传」旁的数字）：发送结果不明、未了结的新建（按条数）、回执快过期的待确认。 */
export function uploadsUrgent(todos: readonly Todo[]): number {
  let n = 0
  for (const t of todos) {
    if (!isStopTodo(t)) continue
    if (t.kind === 'send_unknown' || t.kind === 'send_awaiting_commit') n += t.entries.filter((e) => e.urgent).length
    else if (t.kind === 'uncertain_creates') n += t.count
  }
  return n
}

/** 作品操作结果不明里要单独标出的几种。 */
const OP_CODES: Readonly<Record<string, string>> = {
  slaves_missing: '副包少了',
  related_changed: '主包或副包变了',
  unexpected_online: '取消预约后已上架',
  price_mismatch: '读到的定价不是发出去的',
}

export type StopPoint = { text: string; tone: 'neutral' | 'warn' | 'bad' | 'plain' }

export type StopEntryView = {
  /** 作品名（发往网易的是提交里的；没有时组件名、提交号）；未了结的新建是账号。 */
  name: string
  /** 提交号「#45」；别的空串。 */
  ref: string
  /** 账号 · 平台；未了结的新建为空串。 */
  where: string
  /** 要点：短词（带颜色的写成标签）、说明。 */
  points: StopPoint[]
  /** 从什么时候起。 */
  at: string
  to: string
}

const platformText = (p: string) => (p === 'pe' ? 'PE' : p === 'pc' ? 'PC' : '')

/**
 * 点一件去哪：提交详情、组件页的发布标签（定位到那次操作）、上传页顶上未了结的新建的面板（定位到最早那一条；没有编号时定位到那个
 * 账号）。
 */
export function stopEntryTo(kind: StopKind, e: StopEntry): string {
  if (kind === 'uncertain_creates') {
    const first = e.uncertain_create_ids[0]
    return first === undefined ? `/uploads?uncertain_account=${e.account_id}` : `/uploads?uncertain=${first}`
  }
  const component = e.component_id === null ? '' : `/components/${e.component_id}?tab=release`
  if (kind === 'work_op_unknown' || kind === 'work_op_confirm_queue' || kind === 'dlc_missing') {
    return component ? `${component}${e.operation_id === null ? '' : `#work-op-${e.operation_id}`}` : '/components'
  }
  if (kind === 'sent_not_applied' || kind === 'accepted_not_online' || kind === 'review_rejected_idle') return component || '/components'
  return e.submission_id === null ? '/uploads' : `/uploads/${e.submission_id}`
}

/** 一件的要点。 */
export function describeStopEntry(kind: StopKind, e: StopEntry, now: UnixSeconds): StopEntryView {
  const points: StopPoint[] = []
  const point = (text: string, tone: StopPoint['tone'] = 'plain') => text && points.push({ text, tone })
  switch (kind) {
    case 'send_awaiting_commit':
      if (e.valid_until !== null) {
        if (now >= e.valid_until) point('回执已过期，重新发送', 'bad')
        else point(`回执有效到 ${formatClock(e.valid_until)}`, e.urgent ? 'bad' : 'plain')
      }
      break
    case 'send_failed':
      if (e.code) point(sendErrorLabel(e.code), 'bad')
      if (e.fields.length > 0) point(`网易指出：${e.fields.join('、')}`)
      break
    case 'send_unknown':
    case 'send_confirm_queue':
      if (e.code) point(sendErrorLabel(e.code))
      break
    case 'uncertain_creates':
      point(`${e.count} 条`)
      if (e.title) point(`最早「${e.title}」`)
      break
    case 'work_op_unknown':
      point(opKindLabel(e.op_kind))
      // 只有主包的版本号变了：平常的说法
      if (e.code === 'related_changed' && e.related_changed_version_only) point('只有主包的版本号变了')
      else if (OP_CODES[e.code]) point(OP_CODES[e.code] ?? '', 'bad')
      break
    case 'work_op_confirm_queue':
      point(opKindLabel(e.op_kind))
      break
    case 'dlc_missing':
      point(`主包 ${e.master_name || '—'}`)
      point(`缺 ${e.count} 件`, 'bad')
      break
    case 'sent_not_applied':
      if (e.master_not_attached) point('主包未挂', 'warn')
      if (e.submission_id !== null) point(`提交 #${e.submission_id}`)
      break
    case 'send_approved_idle':
    case 'accepted_not_online':
    case 'review_rejected_idle':
      break
  }
  const sending = kind.startsWith('send_')
  const name = kind === 'uncertain_creates' ? e.account_label : (sending ? e.title || e.component_name : e.component_name || e.title) || (e.submission_id === null ? '—' : `提交 #${e.submission_id}`)
  return {
    name,
    ref: sending && e.submission_id !== null ? `#${e.submission_id}` : '',
    where: kind === 'uncertain_creates' ? '' : [e.account_label, platformText(e.platform)].filter(Boolean).join(' · '),
    points,
    at: e.at > 0 ? formatStamp(e.at, now) : '',
    to: stopEntryTo(kind, e),
  }
}
