import type { Todo } from '@/types/overview'

import { daysBetween } from '../lib/bjtime.ts'
import { ACCOUNTS } from './accounts.ts'
import { COMPONENTS, shareSetOn } from './components.ts'
import { FIRST_FLOW_DAY, SYNC_STATES, sumFlow } from './flow.ts'
import { statementCheck } from './estimate.ts'
import { NOW, TODAY } from './now.ts'
import { BALANCES } from './payments.ts'
import { PERIOD_DETAILS } from './periods.ts'

/** 连续失败这么多次才算「拉取失败」（偶尔一次超时会自动重试，不打扰人）。与 routes_overview.go 一致。 */
const FAILURES_TO_REPORT = 2

type Detail = (typeof PERIOD_DETAILS)[number]

const label = (d: Detail) => `${d.period.year}-${String(d.period.month).padStart(2, '0')}`

/** 一组「账号 × 平台」的名字：同一个账号在这一期有两个平台时带上 PE / PC（pending.RefLabels）。 */
const refLabels = (d: Detail, rows: readonly Detail['accounts'][number][]) =>
  rows.map((r) => (d.accounts.filter((x) => x.account_id === r.account_id).length > 1 ? `${r.account_label} ${r.platform.toUpperCase()}` : r.account_label))

/**
 * 全部待处理事项，不分权限；按权限过滤在 src/api/endpoints/overview.ts。顺序即显示顺序，
 * 与 internal/api/routes_overview.go 一致：网易账号（失效、出错）、到账没录、拉取失败、该打款、没设分成、通知后台的程序错误。
 */
export function buildTodos(): Todo[] {
  const todos: Todo[] = []

  // 停用的账号是有意停的，不催；没有凭据的是还没登录过，在账号页一眼就能看到，也不催
  for (const a of ACCOUNTS.toSorted((x, y) => x.sort_order - y.sort_order || x.id - y.id)) {
    if (!a.is_active) continue
    if (a.session_state !== 'expired' && a.session_state !== 'error') continue
    todos.push({
      kind: a.session_state === 'expired' ? 'account_expired' : 'account_error',
      account_id: a.id,
      account_label: a.label,
      last_error: a.last_error,
      last_error_at: a.last_error_at,
    })
  }

  for (const d of PERIOD_DETAILS) {
    if (d.period.end_day >= TODAY) continue // 还没结束的结算期不催
    // 与结算期的进度同一口径（ledger 的 AccountRow.MissingBank）
    const missing = d.accounts.filter((r) => r.bank_amount_fen === null && r.total_diamonds > 0)
    if (missing.length === 0) continue
    const platformsOf = (accountId: number) => d.accounts.filter((r) => r.account_id === accountId).length
    todos.push({
      kind: 'bank_missing',
      period_id: d.period.id,
      period_label: `${d.period.year}-${String(d.period.month).padStart(2, '0')}`,
      account_labels: missing.map((r) =>
        platformsOf(r.account_id) > 1 ? `${r.account_label} ${r.platform.toUpperCase()}` : r.account_label,
      ),
    })
  }

  // 结算期要提醒的几件事（ledger.PeriodNotes，每一期一条，早的在前）：到账已填还没算的（结束了的期）、到账与结算单不符的、
  // 扣除项算后改过的、分成算后改过的
  for (const d of PERIOD_DETAILS) {
    if (d.period.end_day >= TODAY) continue
    const rows = d.accounts.filter((r) => r.bank_amount_fen !== null && !r.calculated)
    if (rows.length > 0) todos.push({ kind: 'period_uncalculated', period_id: d.period.id, period_label: label(d), account_labels: refLabels(d, rows) })
  }
  for (const d of PERIOD_DETAILS) {
    const rows = d.accounts.filter((r) => {
      if (r.bank_amount_fen === null) return false
      const c = statementCheck(label(d), r.account_id, r.platform, r.bank_amount_fen)
      return c.state === 'mismatch' || (r.bank_source === 'statement' && c.state !== 'match')
    })
    if (rows.length > 0) todos.push({ kind: 'bank_mismatch', period_id: d.period.id, period_label: label(d), account_labels: refLabels(d, rows) })
  }
  for (const d of PERIOD_DETAILS) {
    if (d.deductions?.changed_after_calculation) todos.push({ kind: 'deductions_changed', period_id: d.period.id, period_label: label(d) })
  }
  for (const d of PERIOD_DETAILS) {
    const rows = d.accounts.filter((r) => r.shares_drift !== null)
    if (rows.length === 0) continue
    const count = rows.reduce((t, r) => t + (r.shares_drift?.components ?? 0), 0)
    todos.push({ kind: 'shares_changed', period_id: d.period.id, period_label: label(d), account_labels: refLabels(d, rows), count })
  }

  for (const s of SYNC_STATES) {
    if (s.failures < FAILURES_TO_REPORT) continue
    const component = COMPONENTS.find((c) => c.id === s.component_id)
    const listing = component?.platforms.find((p) => p.platform === s.platform)
    todos.push({
      kind: 'sync_failed',
      component_id: s.component_id,
      component_name: component?.name ?? '',
      item_id: listing?.item_id ?? component?.item_id ?? '',
      platform: s.platform,
      failures: s.failures,
      last_error: s.last_error,
      last_attempt_at: s.last_attempt_at,
    })
  }

  for (const b of BALANCES) {
    if (!b.overdue_soon) continue
    todos.push({
      kind: 'payout_due',
      member_id: b.member_id,
      member_name: b.name,
      next_deadline: b.next_deadline,
      days_left: b.next_deadline ? daysBetween(TODAY, b.next_deadline) : 0,
    })
  }

  const unshared = COMPONENTS.filter((c) => {
    if (shareSetOn(c.id, TODAY)) return false
    if (c.platforms.every((p) => p.skip_sync)) return false
    return sumFlow({ componentIds: new Set([c.id]), from: FIRST_FLOW_DAY, to: TODAY }).net_diamonds > 0
  })
  if (unshared.length > 0) todos.push({ kind: 'shares_missing', component_ids: unshared.map((c) => c.id) })

  // 通知后台读站内消息那一处连续出了程序错误（notify.Service.Faults：连续 3 次以上才列，只在内存里）
  todos.push({ kind: 'program_fault', where: '读网易：看站内消息', failures: 4, since: NOW - 38 * 60 })

  return todos
}
