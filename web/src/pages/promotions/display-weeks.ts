import { addDays, dayOf, isDay, weekdayOf } from '../../lib/bjtime.ts'
import { customized } from '../../lib/promotion-copy.ts'
import type { MaterialDraft, PromotionRule, WeekScope, WeekText } from '../../types/promotions.ts'

export const MAX_WEEKS = 26
export const fallbackRule: PromotionRule = { version: 0, lead_weeks: 2, weekday: 1, run_time: '10:00', weekly_cap: 5 }

export function monday(day: string) {
  return addDays(day, -((weekdayOf(day) + 6) % 7))
}

export function defaultWeek(now: number, preferred: string[], rule: PromotionRule) {
  return preferred.find((w) => isDay(w) && weekdayOf(w) === 1) ?? addDays(monday(dayOf(now)), 7 * rule.lead_weeks)
}

export function plannedDay(week: string, rule: PromotionRule) {
  return addDays(week, rule.weekday - 1 - 7 * rule.lead_weeks)
}

export function weekTitle(start: string) {
  const end = addDays(start, 6)
  return start + ' 至 ' + (start.slice(0, 4) === end.slice(0, 4) ? end.slice(5) : end)
}

export function changeScope(next: WeekScope, first: string): Partial<MaterialDraft> {
  return { week_scope: next, valid_from: next === 'range' ? first : '', valid_until: next === 'range' ? addDays(first, 6) : '' }
}

export function updateWeek(d: MaterialDraft, week: string, fields: Partial<Pick<WeekText, 'activity' | 'update'>>) {
  const current = d.overrides.find((row) => row.week === week)
  const row = { activity: '', update: '', ...current, week, ...fields }
  const selected = d.week_scope === 'selected'
  const rows = d.overrides.filter((w) => w.week !== week && (selected || customized(w)))
  if (selected || customized(row)) rows.push(row)
  return rows.toSorted((a, b) => a.week.localeCompare(b.week))
}

export function copyWeekChoices(d: MaterialDraft, first: string, preferred: string[]) {
  if (d.week_scope === 'selected') return d.overrides.map((w) => w.week).toSorted()
  const range = d.week_scope === 'range' && isDay(d.valid_from) && isDay(d.valid_until)
  let start = range ? monday(d.valid_from) : first
  if (range && start < d.valid_from) start = addDays(start, 7)
  const weeks = Array.from({ length: 56 }, (_, i) => addDays(start, i * 7))
  const choices = [...new Set([...preferred, ...weeks, ...d.overrides.map((w) => w.week)])]
  return choices.filter((w) => isDay(w) && weekdayOf(w) === 1 &&
    (!range || (w >= d.valid_from && addDays(w, 6) <= d.valid_until))).toSorted()
}
