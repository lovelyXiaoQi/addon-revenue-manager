import { apiFetch } from '@/api/http'
import { samplePrincipal, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { sampleNotifyQqTodos } from '@/api/endpoints/notify-qq'
import { sampleSubmissionTodos } from '@/api/endpoints/submissions'
import { buildTodos } from '@/fixtures/overview'
import { sampleStopTodos } from '@/fixtures/pending-stops'
import { demoSchedule } from '@/fixtures/promotion-schedule'
import { buildPromotionTodos, promotionDemo, type PromotionSource } from '@/fixtures/promotion-todos'
import { exampleAccounts, exampleOperations, examplePromotions } from '@/fixtures/promotions'
import { sampleClockNow } from '@/fixtures/submissions'
import type { PermissionNode } from '@/lib/perm'
import type { UnixSeconds } from '@/types/common'
import type { PromotionKind, StopKind, Todo, TodoKind } from '@/types/overview'

/*
 * 总览（internal/api/routes_overview.go）。待处理事项已经接上真接口；开发服务器上选了示例身份时改用示例数据，
 * 那个分支写成 `if (import.meta.env.DEV && …)`，生产构建里连同示例数据被删掉。
 */

type Options = { signal?: AbortSignal }

/** 每类事项只给能处理它的人看（示例数据模拟服务端的过滤，与 routes_overview.go 一致）。 */
const HANDLED_BY: Record<Exclude<TodoKind, StopKind | PromotionKind>, PermissionNode> = {
  account_expired: 'settings.netease',
  account_error: 'settings.netease',
  bank_missing: 'income.manage',
  period_uncalculated: 'income.manage',
  bank_mismatch: 'income.manage',
  deductions_changed: 'income.manage',
  shares_changed: 'income.manage',
  sync_failed: 'sync.manage',
  payout_due: 'payments.manage',
  shares_missing: 'items.manage',
  program_fault: 'settings.notify',
  submissions_pending: 'uploads.review',
  submissions_returned: 'uploads.submit',
  notify_no_channel: 'settings.notify',
  qq_problem: 'settings.notify',
  qq_review: 'settings.notify',
}

/** GET /api/overview/todos：当前账号能处理的待办事项。任何完整会话都能调（没有能处理的就是空列表）。 */
export async function fetchTodos(options: Options = {}): Promise<Todo[]> {
  if (import.meta.env.DEV && !usesBackendAuth()) {
    return sampleResponse(() => {
      const { permissions, memberId } = sampleViewer()
      // 先后同 routes_overview.go：业务事项、没有启用的通知渠道、QQ 机器人的两类、上传的两类（待审批、被退回），最后是发往网易、
      // 作品操作停下来等人的几类（works.operate；已批准没发的另给提交人、审批人，审核驳回未处理的另给有 items.view 的组件负责人）
      const own = [...buildTodos(), ...sampleNotifyQqTodos(), ...sampleSubmissionTodos()].filter((t) => t.kind in HANDLED_BY && permissions.has(HANDLED_BY[t.kind as keyof typeof HANDLED_BY]))
      const viewer = { id: samplePrincipal().user.id, operate: permissions.has('works.operate'), submit: permissions.has('uploads.submit'), review: permissions.has('uploads.review'), memberId, items: permissions.has('items.view') }
      // 最后是推广位的几类（promotions.view；网易待更正之外的另要 promotions.apply）
      const now = sampleClockNow()
      const promotions = buildPromotionTodos(samplePromotionSource(now), { view: permissions.has('promotions.view'), apply: permissions.has('promotions.apply') }, now)
      return [...own, ...sampleStopTodos(viewer, now), ...promotions]
    })
  }
  return apiFetch<Todo[]>('/api/overview/todos', { signal: options.signal })
}

/** 推广位示例数据里一个账号的组件（组件编号同 examplePromotions 里的素材：账号 × 100 + 第几件）。 */
const promotionItems = (id: number) => examplePromotions(id).items.map((it, i) => ({ component_id: id * 100 + i, item_id: it.item_id, item_name: it.item_name }))

/** 推广位的示例数据（单件申请、排期的时段、网易的申请记录），加上几件演示用的停下来的申请（推广位的示例数据里本来没有）。 */
function samplePromotionSource(now: UnixSeconds): PromotionSource {
  const demo = promotionDemo(promotionItems, now)
  return {
    accounts: exampleAccounts,
    operations: (id) => [...exampleOperations(id), ...demo.operations.filter((op) => op.account_id === id)],
    slots: (id) => [...demoSchedule(id).slots, ...demo.slots.filter((s) => s.account_id === id)],
    records: (id) => examplePromotions(id).applications,
  }
}
