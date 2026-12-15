import { dayOf } from '../../lib/bjtime.ts'
import type { PromotionApplication, PromotionSnapshot, WeeklySchedule } from '../../types/promotions.ts'
import { plannedDay } from './display-weeks.ts'
import { weekStatus } from './promotions-model.ts'

type Tone = 'ok' | 'warn' | 'bad' | 'neutral'

export type WeekCard = {
  start: number
  status: { label: string; tone: Tone }
  used: number
  /** 预计余量；读不出来、没开放的周为 null。 */
  remaining: number | null
  recent: boolean
  /** 网易给的原因（不可申请时）。 */
  reason: string
  /** 这一周对应的提交日（北京日期）：自动申请在这一周有时段时取时段的日子，否则按规则推算。 */
  submit: string
  /** 在网易开放的展示周里。 */
  open: boolean
}

type Source = Pick<PromotionSnapshot, 'weeks' | 'agreement_required' | 'resource_position' | 'preview' | 'applications'>

// 「排期与申请」顶上的一行周卡片：卡片是网易开放的展示周（和记录页同一种卡片）；规则推出来的目标周、自动申请时段所在的周
// 不在开放范围里的，归到行末的「其他周」，标「未开放」。选中哪一周，自动申请的时段和候选名单都看那一周。
export function weekCards(source: Source, schedule?: WeeklySchedule): { open: WeekCard[]; other: WeekCard[] } {
  const enabled = !!schedule?.enabled
  const rule = enabled && schedule ? schedule.rule : source.preview.rule
  const submit = (start: number) => {
    const slot = enabled ? schedule?.slots.find((s) => s.start_time === start) : undefined
    return slot ? dayOf(slot.run_at) : plannedDay(dayOf(start), rule)
  }
  const open = source.weeks.map((w): WeekCard => ({
    start: w.start_time, status: weekStatus(source, w), used: w.used, remaining: w.remaining, recent: !!w.recent_records,
    reason: w.reason, submit: submit(w.start_time), open: true,
  }))
  const known = new Set(source.weeks.map((w) => w.start_time))
  const starts = new Set<number>()
  for (const p of source.preview.plans) if (!known.has(p.start_time)) starts.add(p.start_time)
  if (enabled) for (const s of schedule?.slots ?? []) if (!known.has(s.start_time)) starts.add(s.start_time)
  const other = [...starts].toSorted((a, b) => a - b).map((start): WeekCard => {
    const plan = source.preview.plans.find((p) => p.start_time === start)
    return {
      start, status: { label: '未开放', tone: 'neutral' }, used: plan?.used ?? usedIn(source.applications, start), remaining: null,
      recent: !!plan?.recent_records, reason: '', submit: submit(start), open: false,
    }
  })
  return { open, other }
}

// 没开放的周按两端记录里同一个展示周起点的条数算（服务端预演没开放的周也这样数）。
function usedIn(applications: readonly PromotionApplication[], start: number) {
  return applications.filter((a) => a.start_time === start).length
}
