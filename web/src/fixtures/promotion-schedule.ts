import { NOW } from '@/fixtures/now'
import { exampleAccounts, exampleMaterial, exampleOperations, examplePromotions, saveExampleRule } from '@/fixtures/promotions'
import { addDays, dayOf, startOfDay, weekdayOf } from '@/lib/bjtime'
import { weekCopy } from '@/lib/promotion-copy'
import type { ScheduleApproval, ScheduleInput, ScheduleReview, ScheduleSlot, WeeklySchedule } from '@/types/promotions'

const schedules = new Map<number, WeeklySchedule>()
const reviews = new Map<string, { account: number; draft: ScheduleInput; slots: ScheduleSlot[] }>()

export function demoSchedule(id: number): WeeklySchedule {
  const rule = examplePromotions(id).preview.rule
  const current = schedules.get(id)
  if (current) {
    const operations = exampleOperations(id)
    const slots = current.slots.map((slot) => {
      const op = operations.find((v) => v.scheduled_at === slot.run_at && v.start_time === slot.start_time)
      if (!op) return slot
      return { ...slot, component_id: op.component_id, item_name: op.item_name, version: op.version, operation_id: op.id,
        state: op.state, reason: op.reason, manual: true, sent_at: op.sent_at }
    })
    return { ...current, slots }
  }
  return {
    account_id: id, revision: 0, enabled: false, reason: '', approved_at: 0, rule,
    end_time: '', through: '', materials: [], slots: [], accept_recent: false, accept_repeat: false,
  }
}

function minutes(time: string) {
  return Number(time.slice(0, 2)) * 60 + Number(time.slice(3))
}

export function demoReview(account: number, d: ScheduleInput): ScheduleReview {
  const preview = examplePromotions(account).preview
  const start = minutes(d.rule.run_time)
  const end = minutes(d.end_time)
  const slots: ScheduleSlot[] = []
  const today = dayOf(NOW)
  const monday = addDays(today, -((weekdayOf(today) + 6) % 7))
  const dates: ScheduleReview['dates'] = []
  for (let week = monday; week <= d.through; week = addDays(week, 7)) {
    const day = addDays(week, d.rule.weekday - 1)
    if (day > d.through) break
    const display = startOfDay(addDays(week, d.rule.lead_weeks * 7))
    const available = d.materials.filter((m) => !weekCopy(exampleMaterial(account, m.component_id, m.version), dayOf(display)).missing.length)
    const n = Math.min(available.length, d.rule.weekly_cap)
    const plan = preview.plans.find((p) => p.start_time === display)
    const chosen = plan?.rows.filter((r) => (r.state === 'selected' || r.state === 'reserve') && available.some((m) => m.component_id === r.component_id))
      .slice(0, Math.max(0, d.rule.weekly_cap - plan.used)) ?? []
    for (let i = 0; i < n; i++) {
      const from = Math.max(startOfDay(day) + 60 * (start + Math.floor((end - start) * i / n)), NOW + 120)
      const to = startOfDay(day) + 60 * (start + Math.floor((end - start) * (i + 1) / n))
      if (to - from < 900) continue
      const row = chosen.shift()
      const runAt = from + 60 * Math.floor(Math.random() * (1 + (to - from - 900) / 60))
      const last = dates.at(-1)
      if (last?.start_time === display) last.slots++
      else dates.push({ run_at: runAt, start_time: display, slots: 1 })
      slots.push({
        execution_week: startOfDay(week), ordinal: i + 1, start_time: display,
        run_at: runAt, end_at: to, state: 'scheduled',
        component_id: row?.component_id ?? 0, version: row?.version ?? 0, item_name: row?.item_name ?? '',
        operation_id: '', reason: row ? '' : '到时核对资格和名额',
      })
    }
  }
  const ticket = String(reviews.size + 1)
  reviews.set(ticket, { account, draft: d, slots })
  return {
    account_id: account, label: exampleAccounts.find((a) => a.id === account)?.label ?? '',
    recent_tip: '近期已有手机版推广申请，后续申请的成功率可能降低。', repeat_tip: '本账号在这个推广周期已有申请，继续申请可能降低成功率。',
    dates, slots: slots.filter((s) => s.execution_week === slots[0]?.execution_week), expires_at: NOW + 600, ticket,
  }
}

export function demoEnable(id: number, a: ScheduleApproval): WeeklySchedule {
  const record = reviews.get(a.ticket)
  if (!record || record.account !== id || !a.confirmed) throw new Error('核对单已失效')
  const { draft, slots } = record
  const rule = saveExampleRule(id, draft.rule)
  const schedule = {
    ...draft, account_id: id, enabled: true, reason: '', approved_at: NOW, revision: draft.revision + 1, rule, slots,
    accept_recent: a.accept_recent, accept_repeat: a.accept_repeat,
  }
  schedules.set(id, schedule)
  return schedule
}

export function demoPause(id: number, all: boolean) {
  for (const s of schedules.values()) {
    if (s.account_id !== id && !all) continue
    s.enabled = false
    s.revision++
    s.reason = '已手动暂停'
    s.slots = []
  }
  return demoSchedule(id)
}
