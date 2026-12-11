import type { UnixSeconds } from '@/types/common'
import type { StopEntry, StopKind, StopTodo } from '@/types/overview'

import { accountLabel } from './accounts.ts'
import { sampleSendStops } from './submissions.ts'
import { sampleOpenCreateStops } from './uncertain-creates.ts'
import { sampleReviewStops, sampleWorkStopBase, sampleWorkStops } from './works.ts'

/*
 * 示例的假服务端：总览里发往网易、作品操作停下来等人的十一类（同 internal/pending 的 Stops 与 routes_overview.go 的挑人，提交
 * 451cce4）。从提交、作品操作、账号名下未了结的新建的示例数据里算出来，页面上做了什么（确认、定结论、上架……）这里跟着变。
 * 都给有 works.operate 的人；已批准没发的另给提交人、审批人（只列自己提交的、自己批准的），审核驳回未处理的另给有 items.view
 * （打得开组件页）的组件负责人（只列自己负责的）。
 */

/** 先后同 StopKinds：要紧的在前。 */
export const STOP_KINDS: readonly StopKind[] = [
  'send_unknown',
  'uncertain_creates',
  'work_op_unknown',
  'dlc_missing',
  'send_awaiting_commit',
  'send_failed',
  'send_confirm_queue',
  'work_op_confirm_queue',
  'send_approved_idle',
  'sent_not_applied',
  'accepted_not_online',
  'review_rejected_idle',
]

/** 已批准超过这么久没动才算（ApprovedIdleAfter）；离回执过期不到这么久的待确认是要紧的（CommitUrgentWithin）。 */
const APPROVED_IDLE = 24 * 3600
const COMMIT_URGENT = 30 * 60

/** 看的人：memberId 是绑定的成员；items 是有 items.view（打得开组件页：审核驳回未处理只给这样的负责人）。 */
export type StopViewer = { id: number; operate: boolean; submit: boolean; review: boolean; memberId?: number | null; items?: boolean }

const blank: StopEntry = {
  submission_id: null,
  submission_kind: '',
  operation_id: null,
  op_kind: '',
  listing_id: null,
  component_id: null,
  component_name: '',
  account_id: 0,
  account_label: '',
  title: '',
  platform: '',
  at: 0,
  urgent: false,
  code: '',
  fields: [],
  valid_until: null,
  count: 0,
  master_name: '',
  master_not_attached: false,
  uncertain_create_ids: [],
  related_changed_version_only: false,
}

/** GET /api/overview/todos 里这几类（有的才给）。now 是此刻。 */
export function sampleStopTodos(v: StopViewer, now: UnixSeconds): StopTodo[] {
  const member = v.memberId ?? null
  if (!v.operate && !v.submit && !v.review && member === null) return []
  type Row = StopEntry & { createdBy?: number | null; reviewedBy?: number | null; owner?: number | null }
  const by = new Map<StopKind, Row[]>()
  const add = (kind: StopKind, e: Row) => by.set(kind, [...(by.get(kind) ?? []), e])
  for (const s of sampleSendStops()) {
    const e = {
      ...blank,
      submission_id: s.id,
      submission_kind: s.kind,
      listing_id: s.listing_id,
      component_id: s.component_id,
      component_name: s.component_name,
      account_id: s.account_id,
      account_label: s.account_label,
      title: s.title,
      platform: s.platform,
      at: s.at,
      code: s.error_code,
      createdBy: s.created_by,
      reviewedBy: s.reviewed_by,
    }
    if (s.state === 'approved') {
      if (s.at <= now - APPROVED_IDLE) add('send_approved_idle', { ...e, code: '' })
    } else if (s.awaiting) {
      const until = s.receipts_valid_until
      add('send_awaiting_commit', { ...e, code: '', valid_until: until, urgent: until !== null && now >= until - COMMIT_URGENT })
    } else if (s.state === 'failed') add('send_failed', { ...e, fields: s.fields })
    else if (s.state === 'unknown') add('send_unknown', { ...e, urgent: true })
    else if (s.state === 'confirm_queue') add('send_confirm_queue', e)
  }
  for (const c of sampleOpenCreateStops()) {
    add('uncertain_creates', {
      ...blank,
      account_id: c.account_id,
      account_label: accountLabel(c.account_id),
      count: c.count,
      at: c.since,
      title: c.title,
      submission_id: c.submission_id,
      uncertain_create_ids: c.ids,
      urgent: true,
    })
  }
  for (const w of sampleWorkStops()) {
    add(w.kind, {
      ...blank,
      operation_id: w.operation_id,
      op_kind: w.op_kind,
      listing_id: w.listing_id,
      component_id: w.component_id,
      component_name: w.component_name,
      account_id: w.account_id,
      account_label: w.account_label,
      platform: w.platform,
      at: w.at,
      code: w.code,
      master_name: w.master_name,
      count: w.count,
      submission_id: w.submission_id,
      master_not_attached: w.master_not_attached,
      related_changed_version_only: w.related_changed_version_only,
      urgent: w.kind === 'work_op_unknown' || w.kind === 'dlc_missing',
    })
  }
  for (const r of sampleReviewStops(now)) {
    const w = sampleWorkStopBase(r.listing_id)
    if (w) add('review_rejected_idle', { ...blank, ...w, at: r.at, owner: r.owner })
  }
  const out: StopTodo[] = []
  for (const kind of STOP_KINDS) {
    let list = (by.get(kind) ?? []).toSorted((a, b) => a.at - b.at)
    if (!v.operate) {
      list =
        kind === 'send_approved_idle'
          ? list.filter((e) => e.createdBy === v.id || e.reviewedBy === v.id)
          : kind === 'review_rejected_idle' && member !== null && v.items === true
            ? list.filter((e) => e.owner === member)
            : []
    }
    if (list.length === 0) continue
    const entries = list.map(({ createdBy: _c, reviewedBy: _r, owner: _o, ...e }) => e)
    out.push({
      kind,
      count: kind === 'uncertain_creates' ? entries.reduce((n, e) => n + e.count, 0) : entries.length,
      since: Math.min(...entries.map((e) => e.at)),
      urgent: entries.some((e) => e.urgent),
      entries,
    })
  }
  return out
}
