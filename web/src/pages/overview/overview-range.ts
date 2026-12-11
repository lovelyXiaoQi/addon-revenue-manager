/*
 * 总览按哪个结算期看：选中的结算期（地址栏 ?period=2026-11）、它的日期范围和查流水用的范围。
 * 本文件只用相对路径 + .ts 导入运行时代码，node --test 可以直接加载。
 */
import type { Day } from '@/types/common'
import type { FlowQuery } from '@/types/flow'
import type { PeriodSummary } from '@/types/periods'

import { addDays, daysBetween, periodLabel, periodOfDay, periodRange, previousMonth } from '../../lib/bjtime.ts'

/** 还没开始（今天早于第一天）、进行中（第一天到结算日）、已结束（过了结算日）。 */
export type PeriodPhase = 'upcoming' | 'open' | 'ended'

/** 总览按哪个结算期看：整个结算期的起止、查流水的范围（截到今天）、上一期的范围。 */
export type OverviewRange = {
  /** "2026-11"。 */
  name: string
  /** 结算期记录的 id；还没建立这一期的结算期时为 undefined（只按结算日规则推算范围，见 estimated）。 */
  periodId: number | undefined
  /** 按结算日规则推算的：没有可选的结算期（一个都还没建立、只看自己的人没有与自己有关的、建立的都还没开始）。 */
  estimated: boolean
  start: Day
  end: Day
  phase: PeriodPhase
  /**
   * 查流水用：第一天到「结算日和今天里较早的那天」。还没开始的结算期没有流水可查，为 null
   * ——不能拿今天当终点，那样终点早于起点，接口会回答 400（以前的错）。
   */
  flow: Pick<FlowQuery, 'from' | 'to'> | null
  /** 上一个结算期的完整范围（算「较上期」）。 */
  previous: Pick<FlowQuery, 'from' | 'to'>
  /** 已经过了几天（还没开始的是 0）、一共几天。进行中时显示「第 3 / 31 天」。 */
  elapsedDays: number
  totalDays: number
}

export function overviewRange(selected: PeriodSummary | undefined, today: Day): OverviewRange {
  const ym = selected ? { year: selected.year, month: selected.month } : periodOfDay(today)
  const { start, end } = selected ? { start: selected.start_day, end: selected.end_day } : periodRange(ym)
  const prev = periodRange(previousMonth(ym))
  const phase: PeriodPhase = today < start ? 'upcoming' : today <= end ? 'open' : 'ended'
  const to = end < today ? end : today
  return {
    name: periodLabel(ym),
    periodId: selected?.id,
    estimated: selected === undefined,
    start,
    end,
    phase,
    flow: phase === 'upcoming' ? null : { from: start, to },
    previous: { from: prev.start, to: prev.end },
    elapsedDays: phase === 'upcoming' ? 0 : daysBetween(start, to) + 1,
    totalDays: daysBetween(start, end) + 1,
  }
}

/** 近 90 天（含今天）。 */
export function recentRange(today: Day): Pick<FlowQuery, 'from' | 'to'> {
  return { from: addDays(today, -89), to: today }
}

/**
 * 默认看哪一期（periods 新的在前）：已经结束的最近一期（稿 A 在 12-07 看的是 2026-11，数字不会再变，也是该录入到账、
 * 计算分成的那一期）；一期都还没结束就看今天所在的那一期；建立的都还没开始（或者一期都没有）时没有可选的，
 * 返回 undefined，总览按结算日规则推算今天所在的那一期。
 */
export function defaultPeriod(periods: readonly PeriodSummary[], today: Day): PeriodSummary | undefined {
  return periods.find((p) => p.end_day < today) ?? periods.find((p) => p.start_day <= today && today <= p.end_day)
}

/** 地址栏里的 ?period=2026-11 对应的结算期；没写、写错或者没有这一期时用默认的。 */
export function resolvePeriod(periods: readonly PeriodSummary[], requested: string | null, today: Day): PeriodSummary | undefined {
  const byName = requested ? periods.find((p) => periodLabel({ year: p.year, month: p.month }) === requested) : undefined
  return byName ?? defaultPeriod(periods, today)
}
