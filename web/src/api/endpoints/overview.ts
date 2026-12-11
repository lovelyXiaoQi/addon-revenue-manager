import { apiFetch } from '@/api/http'
import { samplePrincipal, sampleResponse, sampleViewer, usesBackendAuth } from '@/api/sample'
import { sampleNotifyQqTodos } from '@/api/endpoints/notify-qq'
import { sampleSubmissionTodos } from '@/api/endpoints/submissions'
import { buildTodos } from '@/fixtures/overview'
import { sampleStopTodos } from '@/fixtures/pending-stops'
import { sampleClockNow } from '@/fixtures/submissions'
import type { PermissionNode } from '@/lib/perm'
import type { StopKind, Todo, TodoKind } from '@/types/overview'

/*
 * 总览（internal/api/routes_overview.go）。待处理事项已经接上真接口；开发服务器上选了示例身份时改用示例数据，
 * 那个分支写成 `if (import.meta.env.DEV && …)`，生产构建里连同示例数据被删掉。
 */

type Options = { signal?: AbortSignal }

/** 每类事项只给能处理它的人看（示例数据模拟服务端的过滤，与 routes_overview.go 一致）。 */
const HANDLED_BY: Record<Exclude<TodoKind, StopKind>, PermissionNode> = {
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
      return [...own, ...sampleStopTodos(viewer, sampleClockNow())]
    })
  }
  return apiFetch<Todo[]>('/api/overview/todos', { signal: options.signal })
}
