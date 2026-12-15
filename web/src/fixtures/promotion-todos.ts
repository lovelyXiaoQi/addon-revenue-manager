import type { UnixSeconds } from '@/types/common'
import type { PromotionEntry, PromotionKind, PromotionTodo } from '@/types/overview'
import type { PromotionApplication, PromotionOperation, ScheduleSlot } from '@/types/promotions'

import { addDays, dayOf, startOfDay, weekdayOf } from '../lib/bjtime.ts'

/*
 * 示例的假服务端：总览里推广位停下来等人的五类（同 internal/pending 的 Promotions 与 routes_overview.go 的挑人，提交 afc3c5b）。
 * 从推广位的示例数据算出来：单件申请的进度（等待二次确认、确认已过期、结果不明）、排期的时段（可重试）、网易的申请记录（待更正）。
 * 推广位的示例数据一开始没有停下来的申请，promotionDemo 另给几件演示用的，让示例模式下看得到每一类和侧栏的角标。
 * 不依赖别名导入的运行时代码，node --test 可以直接加载。
 */

/** 先后同 PromotionKinds：要紧的在前。 */
export const PROMOTION_KINDS: readonly PromotionKind[] = [
  'promotion_confirm',
  'promotion_confirm_expired',
  'promotion_unknown',
  'promotion_retry',
  'promotion_to_modify',
]

/** 看的人：view 是 promotions.view，apply 是 promotions.apply。 */
export type PromotionViewer = { view: boolean; apply: boolean }

/** 推广位的示例数据，按账号取。 */
export type PromotionSource = {
  /** 启用中的网易账号（推广位页面列的那些）。 */
  accounts: readonly { id: number; label: string }[]
  operations: (account: number) => readonly PromotionOperation[]
  slots: (account: number) => readonly ScheduleSlot[]
  records: (account: number) => readonly PromotionApplication[]
}

const blank: PromotionEntry = {
  promotion_id: '',
  account_id: 0,
  account_label: '',
  component_id: null,
  component_name: '',
  item_id: '',
  platform: '',
  start_time: null,
  at: 0,
  urgent: false,
  code: '',
  valid_until: null,
  release_at: null,
  application_id: '',
}

/** GET /api/overview/todos 里推广位的几类（有的才给）。now 是此刻。 */
export function buildPromotionTodos(src: PromotionSource, viewer: PromotionViewer, now: UnixSeconds): PromotionTodo[] {
  if (!viewer.view) return []
  const by = new Map<PromotionKind, PromotionEntry[]>()
  const add = (kind: PromotionKind, e: PromotionEntry) => by.set(kind, [...(by.get(kind) ?? []), e])
  for (const a of src.accounts) {
    const base = { ...blank, account_id: a.id, account_label: a.label }
    for (const op of src.operations(a.id)) {
      const e: PromotionEntry = {
        ...base, promotion_id: op.id, component_id: op.component_id, component_name: op.item_name, item_id: op.item_id, platform: 'pe',
        start_time: op.start_time, at: op.updated_at, valid_until: op.expires_at, application_id: op.application_id,
        release_at: op.release_at > 0 ? op.release_at : null, code: op.receipt_conflict ? 'receipt_conflict' : '', urgent: true,
      }
      if (op.state === 'confirm') add(op.expires_at > now ? 'promotion_confirm' : 'promotion_confirm_expired', e)
      else if (op.state === 'unknown') add('promotion_unknown', { ...e, valid_until: null })
    }
    for (const s of src.slots(a.id)) {
      // 同排期页面的 retryable：确定没发出去、时段还没结束
      if (s.state !== 'failed' || !s.retryable || !s.operation_id || s.sent_at || s.end_at <= now) continue
      add('promotion_retry', {
        ...base, promotion_id: s.operation_id, component_id: s.component_id, component_name: s.item_name, platform: 'pe',
        start_time: s.start_time, at: s.run_at, valid_until: s.end_at,
      })
    }
    for (const r of src.records(a.id)) {
      if (r.status !== 'to_modify') continue
      add('promotion_to_modify', {
        ...base, component_name: r.item_name, item_id: r.item_id, platform: r.platform, start_time: r.start_time, at: r.apply_time,
        application_id: r.application_id,
      })
    }
  }
  const out: PromotionTodo[] = []
  for (const kind of PROMOTION_KINDS) {
    if (!viewer.apply && kind !== 'promotion_to_modify') continue
    const entries = (by.get(kind) ?? []).toSorted((x, y) => (x.valid_until ?? x.at) - (y.valid_until ?? y.at) || x.at - y.at)
    if (entries.length === 0) continue
    out.push({ kind, count: entries.length, since: Math.min(...entries.map((e) => e.at)), urgent: entries.some((e) => e.urgent), entries })
  }
  return out
}

/** 演示用的一件作品（推广位示例数据里的组件）。 */
export type DemoItem = { component_id: number; item_id: string; item_name: string }

/**
 * 演示用的停下来的申请和时段（推广位的示例数据里没有）：账号 1 一件快到截止的等待二次确认、一件结果不明（已经可以核实未受理）、
 * 一个快结束的可重试时段；账号 2 一件等待二次确认、一件确认已过期。items 是各账号的组件（至少各 7 件、2 件）。
 */
export function promotionDemo(items: (account: number) => readonly DemoItem[], now: UnixSeconds) {
  // 展示周：两周后的北京周一零时；执行周是这一周
  const today = dayOf(now)
  const monday = addDays(today, -((weekdayOf(today) + 6) % 7))
  const week = startOfDay(addDays(monday, 14))
  const op = (account: number, i: number, id: string, state: PromotionOperation['state'], patch: Partial<PromotionOperation>): PromotionOperation => {
    const it = items(account)[i] ?? { component_id: 0, item_id: '', item_name: '' }
    return {
      id, account_id: account, automatic: false, component_id: it.component_id, version: 1, start_time: week, item_id: it.item_id,
      item_name: it.item_name, state, reason: '', attempt: 1, application_id: '', receipt_conflict: false, release_at: 0,
      expires_at: now + 600, created_at: now - 1200, updated_at: now - 600, sent_at: now - 1200, ...patch,
    }
  }
  const operations = [
    op(1, 4, 'demo-confirm-1', 'confirm', { expires_at: now + 3 * 60, updated_at: now - 7 * 60 }),
    op(1, 5, 'demo-unknown-1', 'unknown', { expires_at: now - 3600, updated_at: now - 15 * 60, sent_at: now - 16 * 60, release_at: now - 6 * 60 }),
    op(2, 0, 'demo-confirm-2', 'confirm', { expires_at: now + 9 * 60, updated_at: now - 60 }),
    op(2, 1, 'demo-expired-2', 'confirm', { expires_at: now - 40 * 60, updated_at: now - 50 * 60 }),
  ]
  const retry = items(1)[6]
  const slots: (ScheduleSlot & { account_id: number })[] = retry
    ? [{
        account_id: 1, component_id: retry.component_id, version: 1, item_name: retry.item_name, execution_week: startOfDay(monday),
        ordinal: 2, start_time: week, run_at: now - 40 * 60, end_at: now + 20 * 60, state: 'failed', reason: '处理已中断，未提交本次申请',
        operation_id: 'demo-retry-1', retryable: true,
      }]
    : []
  return { operations, slots }
}
