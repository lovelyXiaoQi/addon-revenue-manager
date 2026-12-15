import type { ApplicationApproval, ApplicationReview, OperationState, PromotionOperation } from '../../types/promotions.ts'

type Tone = 'neutral' | 'ok' | 'warn' | 'bad'

export const OPERATION_STATES: Record<OperationState, { label: string; tone: Tone }> = {
  checking: { label: '核对申请条件', tone: 'neutral' },
  uploading: { label: '上传宣传图', tone: 'neutral' },
  submitting: { label: '提交申请', tone: 'warn' },
  verifying: { label: '回查申请记录', tone: 'neutral' },
  confirm: { label: '等待二次确认', tone: 'warn' },
  unknown: { label: '结果不明', tone: 'bad' },
  done: { label: '已受理', tone: 'ok' },
  failed: { label: '未受理', tone: 'bad' },
  cancelled: { label: '已取消继续申请', tone: 'neutral' },
}

export function running(op: PromotionOperation) {
  return ['checking', 'uploading', 'submitting', 'verifying'].includes(op.state)
}

export function holdsAccount(op: PromotionOperation) {
  return !['done', 'failed', 'cancelled'].includes(op.state)
}

// 「核实未受理」（解除本地占位）最早可用的时刻。只有结果不明、没有回执冲突、没有申请号、服务端给了等待期的才有；
// 0 表示这一笔不能这样核实。到点之前页面照样露出这个动作（不可点）并写出时刻，免得人不知道它什么时候出现。
export function resolvableAt(op: PromotionOperation) {
  return op.state === 'unknown' && !op.receipt_conflict && !op.application_id && op.release_at > 0 ? op.release_at : 0
}

export function mayResolve(op: PromotionOperation, now: number) {
  const at = resolvableAt(op)
  return at > 0 && now >= at
}

export type HoldKind = 'unknown' | 'confirm' | 'running'
export type AccountHold = { kind: HoldKind; op: PromotionOperation; count: number }

function holdKind(op: PromotionOperation): HoldKind {
  if (running(op)) return 'running'
  return op.state === 'confirm' ? 'confirm' : 'unknown'
}

const HOLD_ORDER: Record<HoldKind, number> = { unknown: 0, confirm: 1, running: 2 }

// 占着开发者账号的那一笔：服务端见到未了结的申请就不发新的（到点的时段原地等，过了时段记「已错过」）。
// 服务端保证同一开发者至多一笔未了结；万一列表里有几笔，取最要人处理的那一种。不认识的状态按结果不明算。
export function accountHold(list: readonly PromotionOperation[]): AccountHold | null {
  const held = list.filter(holdsAccount)
  const op = held.toSorted((a, b) => HOLD_ORDER[holdKind(a)] - HOLD_ORDER[holdKind(b)])[0]
  if (!op) return null
  const kind = holdKind(op)
  return { kind, op, count: held.filter((o) => holdKind(o) === kind).length }
}

export type HoldView = {
  /** 账号横条开头，「1 笔结果不明」。 */
  title: string
  /** 横条末尾：结果不明、等确认写停到什么时候；进行中写走到哪一步。 */
  detail: string
  /** 每周自动申请的状态标签，取代「已启用」。 */
  schedule: { label: string; tone: Tone }
  /** 取代「下次 12-07 15:07」。 */
  next: string
  /** 待执行时段的状态，取代「待执行」。 */
  slot: string
  /** 「立即申请」不可点的原因。 */
  lock: string
}

// 结果不明、等二次确认要人处理，自动申请写「已停止提交」；进行中的一笔结束后会自己接着走，只写「提交中」。
export function holdView({ kind, op, count }: AccountHold): HoldView {
  switch (kind) {
    case 'unknown': return {
      title: count + ' 笔结果不明', detail: '核实前不提交新申请', schedule: { label: '已停止提交', tone: 'warn' },
      next: '核实后继续', slot: '等待核实', lock: '有 ' + count + ' 笔结果不明',
    }
    case 'confirm': return {
      title: '等待二次确认', detail: '确认或取消前不提交新申请', schedule: { label: '已停止提交', tone: 'warn' },
      next: '确认或取消后继续', slot: '等待确认', lock: '有 ' + count + ' 笔等待二次确认',
    }
    case 'running': return {
      title: '正在提交', detail: OPERATION_STATES[op.state].label,
      schedule: { label: '提交中', tone: 'neutral' }, next: '本笔结束后继续', slot: '等待中', lock: '有 ' + count + ' 笔正在提交',
    }
  }
}

// 一笔申请进行中的四段，和服务端 internal/promotions/send.go 的状态一一对应（不另外编阶段）：
//   核对条件 checking：建单就是它；二次确认之后重发也从这里开始。
//   上传宣传图 uploading：发上传请求之前切过来。二次确认之后重发沿用第一次上传的图，不经过这一段。
//   提交申请 submitting：发申请请求之前切过来，同时记下 sent_at、attempt 加一。从这一段起网易可能已经收到。
//   回查记录 verifying：有了回复，回读「我的申请」核对。
// 之后落到 done（已受理）、confirm（等二次确认）、unknown（结果不明）、failed（未受理 / 未提交）。
// 服务中断时 checking、uploading 记成未提交，submitting、verifying 记成结果不明（send.go 的 interrupt）。
export const STEPS = [
  { state: 'checking', label: '核对条件' },
  { state: 'uploading', label: '上传宣传图' },
  { state: 'submitting', label: '提交申请' },
  { state: 'verifying', label: '回查记录' },
] as const

export type Step = {
  state: (typeof STEPS)[number]['state']
  label: string
  status: 'done' | 'current' | 'todo'
  /** 这一段的时刻；服务端没有单独记的为 0（不编）。 */
  at: number
  /** 二次确认之后重发，沿用第一次上传的图。 */
  reused: boolean
  /** 从提交申请起网易可能已经收到。 */
  received: boolean
}

// 进行中的申请展开成四段；不在进行中的返回 null。时刻只写记下来的：建单（核对条件）、发出申请（sent_at）、当前这一段
// （进入它的时刻 updated_at）；上传完成、重发前重新核对的时刻服务端没有单独记，写 0。
export function operationSteps(op: PromotionOperation): Step[] | null {
  const current = STEPS.findIndex((s) => s.state === op.state)
  if (current < 0) return null
  // attempt 在提交时加一：第一次是 checking / uploading 时 0、submitting / verifying 时 1；重发是 checking 时 1、之后 2。
  const resend = op.state === 'checking' ? op.attempt >= 1 : op.attempt >= 2
  return STEPS.map((s, i) => {
    const reused = resend && s.state === 'uploading'
    const status = i === current ? 'current' : i < current || reused ? 'done' : 'todo'
    const at = status === 'current' ? op.updated_at
      : status === 'done' && s.state === 'checking' && !resend ? op.created_at
        : status === 'done' && s.state === 'submitting' ? op.sent_at : 0
    return { state: s.state, label: s.label, status, at, reused, received: i >= 2 }
  })
}

// 和上一次读到的比变了的那几笔：状态变了、或者是这次才出现的（轮询带来的，也有自己刚提交的）。
// seen 为空（刚打开页面、第一次读到）不算，免得把早就有的当成新的。
export function changedOperations(seen: ReadonlyMap<string, string> | null, list: readonly PromotionOperation[]): PromotionOperation[] {
  if (!seen) return []
  return list.filter((op) => seen.get(op.id) !== op.state)
}

export function operationStates(list: readonly PromotionOperation[]): Map<string, string> {
  return new Map(list.map((op) => [op.id, op.state]))
}

// 页面开着时有了结果的申请（已受理、未受理、进入二次确认）：变了的那几笔里落到这几种状态的。
export const RESULT_STATES: readonly OperationState[] = ['done', 'failed', 'confirm']

export function newResults(seen: ReadonlyMap<string, string> | null, list: readonly PromotionOperation[]): PromotionOperation[] {
  return changedOperations(seen, list).filter((op) => RESULT_STATES.includes(op.state))
}

// 结果提醒的一句话：「林间慢车」已受理 / 未受理（一次都没发出的写未提交）/ 等待二次确认。
export function resultText(op: PromotionOperation) {
  const what = op.state === 'done' ? '已受理' : op.state === 'confirm' ? '等待二次确认' : op.attempt === 0 ? '未提交' : '未受理'
  return '「' + op.item_name + '」' + what
}

export type Countdown = { text: string; tone: 'neutral' | 'warn' | 'bad'; expired: boolean }

// 核对单、二次确认的截止写成倒计时：还剩几分（不到 1 分写秒），少于 2 分变警告色，到点写已过期。分钟向下取整，宁可少报。
export function countdown(deadline: number, now: number): Countdown {
  const left = deadline - now
  if (left <= 0) return { text: '已过期', tone: 'bad', expired: true }
  return { text: left < 60 ? '还剩 ' + left + ' 秒' : '还剩 ' + Math.floor(left / 60) + ' 分', tone: left < 120 ? 'warn' : 'neutral', expired: false }
}

export function approvalFor(review: ApplicationReview, confirmed: boolean, acknowledged: boolean): ApplicationApproval {
  return {
    ticket: review.ticket,
    confirmed,
    recent_acknowledged: !!review.recent_tip && acknowledged,
    repeat_acknowledged: !!review.repeat_tip && acknowledged,
  }
}

export function addProgress(list: PromotionOperation[] | undefined, op: PromotionOperation) {
  return [op, ...(list ?? []).filter((old) => old.id !== op.id)].slice(0, 30)
}
