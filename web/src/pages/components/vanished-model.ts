/*
 * 补拉已经从网易作品列表消失的平台（POST /api/components/{id}/sync-vanished）里不涉及 React 的部分：日期段的检查、默认日期段。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { Day, UnixSeconds } from '@/types/common'

import { addDays, dayOf, daysBetween, isDay } from '../../lib/bjtime.ts'

/** 一次补拉最多几天（routes_sync.go 的 maxVanishedDays）。 */
export const MAX_VANISHED_DAYS = 120

/** 日期段的问题（同服务端的检查）：没有问题时为 null。 */
export function vanishedRangeProblem(from: string, to: string): string | null {
  if (!isDay(from) || !isDay(to)) return '请填写开始和结束日期'
  if (from > to || daysBetween(from, to) >= MAX_VANISHED_DAYS) return `日期要从早到晚，最多 ${MAX_VANISHED_DAYS} 天`
  return null
}

/** 流水检查里一行缺口的日期段：第一段的开始到最后一段的结束（「2026-11-20~2026-11-21」这样的写法）。 */
export function gapRangeBounds(ranges: readonly string[]): { from: Day; to: Day } | null {
  const first = ranges[0]?.split('~')[0]
  const lastRange = ranges.at(-1)
  const last = lastRange?.split('~').at(-1)
  if (!first || !last || !isDay(first) || !isDay(last)) return null
  return { from: first, to: last }
}

/** 组件详情里一个已经消失的平台：默认补拉消失那天和之前的 30 天（每个平台本来就只拉到它消失的那一天）。 */
export function defaultVanishedRange(missingSince: UnixSeconds): { from: Day; to: Day } {
  const to = dayOf(missingSince)
  return { from: addDays(to, -29), to }
}

/** 补拉对话框的快捷项：按消失那天往前数（消失那天、前 7 天、前 30 天），不按今天。 */
export function vanishedShortcuts(vanished: Day): { key: string; label: string; range: { from: Day; to: Day } }[] {
  return [
    { key: 'day', label: '消失那天', range: { from: vanished, to: vanished } },
    { key: '7d', label: '消失前 7 天', range: { from: addDays(vanished, -6), to: vanished } },
    { key: '30d', label: '消失前 30 天', range: { from: addDays(vanished, -29), to: vanished } },
  ]
}
