import type { MaterialDraft, WeekText } from '../types/promotions.ts'
import { addDays, isDay } from './bjtime.ts'

export function customized(row: WeekText) {
  return !!(row.activity.trim() || row.update.trim())
}

export function copyFields(d: MaterialDraft, row?: WeekText) {
  const activity = row?.activity.trim() || d.activity.trim()
  const update = row?.update.trim() || d.update.trim()
  const source = row?.activity.trim()
    ? row.update.trim() ? '当周文案' : '当周活动 · 默认更新'
    : row?.update.trim() ? '默认活动 · 当周更新' : '默认文案'
  return { source, activity, update }
}

// 参加范围和文案分开判断，逐栏回填，与服务端 Material.forWeek 一致。
export function weekCopy(d: MaterialDraft, week: string) {
  const row = d.overrides.find((w) => w.week === week)
  const excluded = d.week_scope === 'selected' && !row
  const missing: string[] = []
  if (d.week_scope === 'range' && (!isDay(d.valid_from) || !isDay(d.valid_until)
    || d.valid_from > week || d.valid_until < addDays(week, 6))) missing.push('适用期未覆盖整个展示周')
  if (!d.feature.trim()) missing.push('缺模组特色')
  if (excluded) return { source: '未选此周', activity: '', update: '', missing: [...missing, '不在选定的展示周内'] }
  const copy = copyFields(d, row)
  if (!copy.activity) missing.push('缺活动说明')
  if (!copy.update) missing.push('缺更新说明')
  return { ...copy, missing }
}

export function copyReadiness(d: MaterialDraft, hasImage: boolean) {
  const missing: string[] = []
  if (!hasImage) missing.push('缺宣传图')
  else if (!d.image_confirmed) missing.push('宣传图未确认')
  if (!d.feature.trim()) missing.push('缺模组特色')
  const selected = d.week_scope === 'selected'
  const rows = d.overrides.filter((w) => selected || customized(w))
  const complete = rows.filter((row) => {
    const copy = copyFields(d, row)
    return copy.activity && copy.update
  })
  const base_ready = !selected && !missing.length && !!d.activity.trim() && !!d.update.trim()
  const ready_weeks = missing.length ? [] : complete.map((row) => row.week)
  if (!selected) {
    if (!d.activity.trim()) missing.push('缺活动说明')
    if (!d.update.trim()) missing.push('缺更新说明')
  } else if (!rows.length) missing.push('未选择展示周')
  else if (rows.length > complete.length) missing.push((rows.length - complete.length) + ' 周缺活动或更新说明')
  return { missing, base_ready, ready_weeks, weeks: rows.map((w) => w.week) }
}
