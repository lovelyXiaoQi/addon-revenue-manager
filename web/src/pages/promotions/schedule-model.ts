import { addDays, dayOf, isDay, startOfDay, weekdayOf } from '../../lib/bjtime.ts'
import type { MaterialSummary, Participation, PromotionGrant, PromotionPreview, ScheduleInput, ScheduleSlot, SlotTarget, WeeklySchedule } from '../../types/promotions.ts'

export const weekdayNames = ['周一', '周二', '周三', '周四', '周五', '周六', '周日']

// 规则和自动申请设置里几个选项的取值（页面用切换组，不用下拉框）。值是字符串，读的时候 Number()。
export const CAP_OPTIONS = [1, 2, 3, 4, 5].map((n) => ({ value: String(n), label: n + ' 件' }))
export const LEAD_OPTIONS = [2, 3, 4].map((n) => ({ value: String(n), label: '第 ' + n + ' 周' }))
export const WEEKDAY_OPTIONS = weekdayNames.map((name, i) => ({ value: String(i + 1), label: name.slice(1) }))

export function eligibleForGrant(m: MaterialSummary) {
  return m.mode !== 'off' && !!m.version && m.has_image && (m.base_ready || m.ready_weeks.length > 0)
}

export function coveredWeeks(d: ScheduleInput, now: number) {
  const today = dayOf(now)
  const monday = addDays(today, -((weekdayOf(today) + 6) % 7))
  const end = timeNumber(d.end_time)
  const weeks: string[] = []
  if (end < 0 || !isDay(d.through) || d.through > addDays(today, 365)) return weeks
  for (let first = monday; first <= d.through; first = addDays(first, 7)) {
    const execution = addDays(first, d.rule.weekday - 1)
    if (execution > d.through || startOfDay(execution) + end * 60 < (Math.floor(now / 60) + 17) * 60) continue
    weeks.push(addDays(first, 7 * d.rule.lead_weeks))
  }
  return weeks
}

export function matchesWeeks(m: MaterialSummary, weeks: string[]) {
  return weeks.some((week) => {
    if (m.valid_from && (m.valid_from > week || m.valid_until < addDays(week, 6))) return false
    if (m.week_scope === 'selected' && !m.weeks.includes(week)) return false
    return m.weeks.includes(week) ? m.ready_weeks.includes(week) : m.base_ready
  })
}

function timeNumber(time: string) {
  if (!/^([01]\d|2[0-3]):[0-5]\d$/.test(time)) return -1
  return Number(time.slice(0, 2)) * 60 + Number(time.slice(-2))
}

export function draftSchedule(s: WeeklySchedule, library: MaterialSummary[], now: number): ScheduleInput {
  const saved = new Set(s.materials.map((m) => m.component_id))
  const today = dayOf(now)
  const draft: ScheduleInput = {
    revision: s.revision, rule: { ...s.rule },
    end_time: s.end_time || (s.rule.run_time >= '15:00' ? '23:59' : '18:00'),
    through: s.through && s.through > today ? s.through : addDays(today, 84),
    materials: [],
  }
  const weeks = coveredWeeks(draft, now)
  draft.materials = library.filter((m) => eligibleForGrant(m) && (!saved.size || saved.has(m.component_id)) && matchesWeeks(m, weeks))
    .map(({ component_id, version }) => ({ component_id, version }))
  return draft
}

export function scheduleProblem(d: ScheduleInput, now: number) {
  const begin = timeNumber(d.rule.run_time)
  const end = timeNumber(d.end_time)
  if (begin < 0 || end < 0 || end <= begin) return '请选择同一天的开始和结束时间'
  if (end - begin < d.rule.weekly_cap * 30) return '每个名额至少预留 30 分钟，共需 ' + d.rule.weekly_cap * 30 + ' 分钟'
  if (!isDay(d.through) || d.through < dayOf(now) || d.through > addDays(dayOf(now), 365)) return '授权截止日应在今天至未来 365 天内'
  if (!coveredWeeks(d, now).length) return '截止日前没有可用的提交时段'
  if (!d.materials.length) return '请至少勾选一件已备好图文的组件'
  return null
}

export type GrantChange = 'added' | 'changed' | 'removed'
export type GrantRow = {
  component_id: number
  /** 素材库里找不到这件时为空。 */
  name: string
  version: number
  /** 换版前授权的版本；没换版是 0。 */
  from: number
  mode: Participation | null
  /** 授权期内会参加的展示周（和 matchesWeeks 同一口径）。 */
  weeks: string[]
  /** 调整授权时和现有授权比的差异；没变的、首次授权的是 null。 */
  change: GrantChange | null
}

const CHANGE_ORDER: Record<GrantChange, number> = { added: 0, changed: 1, removed: 2 }

// 授权那一勾之前列出要授权的组件和版本。调整授权（current 是现有授权）时新增、换版、去掉的排前面，没变的排最后，
// 页面把没变的折成一行。
export function grantRows(draft: ScheduleInput, library: MaterialSummary[], current: PromotionGrant[] | null, now: number): GrantRow[] {
  const byId = new Map(library.map((m) => [m.component_id, m]))
  const weeks = coveredWeeks(draft, now)
  const before = new Map(current?.map((g) => [g.component_id, g.version]))
  const rows = draft.materials.map((g): GrantRow => {
    const m = byId.get(g.component_id)
    const old = before.get(g.component_id)
    const change = !current ? null : old === undefined ? 'added' : old !== g.version ? 'changed' : null
    return {
      component_id: g.component_id, name: m?.name ?? '', version: g.version, from: change === 'changed' ? old ?? 0 : 0,
      mode: m?.mode ?? null, weeks: m ? weeks.filter((w) => matchesWeeks(m, [w])) : [], change,
    }
  })
  const kept = new Set(draft.materials.map((g) => g.component_id))
  const removed = (current ?? []).filter((g) => !kept.has(g.component_id)).map((g): GrantRow => {
    const m = byId.get(g.component_id)
    return { component_id: g.component_id, name: m?.name ?? '', version: g.version, from: 0, mode: m?.mode ?? null, weeks: [], change: 'removed' }
  })
  return [...rows, ...removed].toSorted((a, b) => (a.change ? CHANGE_ORDER[a.change] : 3) - (b.change ? CHANGE_ORDER[b.change] : 3))
}

// 「参加的周」：授权期内的展示周全都参加写「每周」，否则写月-日，多了截断。
export function weeksLabel(list: readonly string[], all: readonly string[]) {
  if (!list.length) return '—'
  if (list.length === all.length) return '每周'
  const days = list.map((w) => w.slice(5))
  return days.length > 3 ? days.slice(0, 3).join('、') + ' 等 ' + days.length + ' 周' : days.join('、')
}

export function staleGrants(schedule: WeeklySchedule, library: MaterialSummary[]) {
  const byId = new Map(library.map((m) => [m.component_id, m]))
  return schedule.materials.filter((grant) => {
    const m = byId.get(grant.component_id)
    return !m || m.version !== grant.version || m.mode === 'off'
  })
}

// 预计名单按展示周、已授权版本和剩余额度推算。实际提交由服务端重新读取网易后决定。
export function assignSlots(schedule: WeeklySchedule, preview: PromotionPreview | undefined, week: number, now = 0): ScheduleSlot[] {
  const slots = schedule.slots.filter((s) => s.execution_week === week)
  const grants = new Map(schedule.materials.map((m) => [m.component_id, m.version]))
  const start = slots.find((s) => s.state === 'scheduled')?.start_time
  const used = new Set(schedule.slots.filter((s) => s.operation_id && (s.execution_week === week || s.start_time === start)).map((s) => s.component_id))
  const plan = preview?.plans.find((p) => p.start_time === start)
  const available = Math.max(0, Math.min(plan?.capacity ?? 0, schedule.rule.weekly_cap - used.size))
  const candidates = plan && !plan.blocked ? plan.rows.filter((r) => (r.state === 'selected' || r.state === 'reserve') && !used.has(r.component_id)
    && grants.get(r.component_id) === r.version).slice(0, available) : []
  return slots.map((s) => {
    if (s.state !== 'scheduled') return s
    if (s.end_at <= now) return { ...s, state: 'missed', reason: '已错过时段' }
    const row = candidates.shift()
    return row ? { ...s, component_id: row.component_id, version: row.version, item_name: row.item_name }
      : { ...s, reason: plan?.blocked || (!plan ? '到时核对展示周' : '暂无符合条件的组件或名额') }
  })
}

// 仅传核对所需的定位字段，不传整张卡的文字或状态。选择第几件和实际时段序号可以不同。
export function immediateTarget(schedule: WeeklySchedule, slot: ScheduleSlot, now: number): SlotTarget | null {
  const retry = slot.state === 'failed' && slot.retryable && slot.operation_id && !slot.sent_at
  if (!retry && (slot.state !== 'scheduled' || slot.operation_id)) return null
  if (!schedule.enabled || slot.end_at <= now ||
    slot.component_id <= 0 || slot.version <= 0 || !schedule.materials.some((m) => m.component_id === slot.component_id && m.version === slot.version)) return null
  return {
    component_id: slot.component_id, version: slot.version, start_time: slot.start_time,
    execution_week: slot.execution_week, slot_ordinal: slot.ordinal, schedule_revision: schedule.revision, scheduled_at: slot.run_at,
    ...(retry ? { retry_operation_id: slot.operation_id } : {}),
  }
}
