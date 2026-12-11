/*
 * 每日柱状图（components/app/daily-bars）的刻度计算。纯函数，node --test 可以直接加载。
 */
import type { Day } from '@/types/common'

import { parseDay } from './bjtime.ts'

/**
 * 纵轴上限：让最高的柱子约占 92% 高，再取两位有效数字（不低于最大值）。
 * 例：最大 204,000 → 220,000（柱高 92.7%，与稿 A 相同）。最大值不为正时返回 0。
 */
export function niceTop(max: number): number {
  if (!(max > 0)) return 0
  const raw = Math.ceil((max * 100) / 92)
  const digits = String(raw).length
  const magnitude = digits > 2 ? 10 ** (digits - 2) : 1
  const rounded = Math.round(raw / magnitude) * magnitude
  return rounded >= max ? rounded : Math.ceil(raw / magnitude) * magnitude
}

/** 刻度间隔：1、2、5 × 10ⁿ 里最大的、能在上限内放下至少两条刻度线的那个。 */
export function tickStep(top: number): number {
  if (!(top > 0)) return 1
  let best = 1
  for (let magnitude = 1; magnitude <= top; magnitude *= 10) {
    for (const m of [1, 2, 5]) {
      if (Math.floor(top / (m * magnitude)) >= 2) best = m * magnitude
    }
  }
  return best
}

/** 0 以上、不超过上限的刻度值（不含 0）。例：220,000 → [100,000, 200,000]。 */
export function axisTicks(top: number): number[] {
  if (!(top > 0)) return []
  const step = tickStep(top)
  const ticks: number[] = []
  for (let v = step; v <= top; v += step) ticks.push(v)
  return ticks
}

/**
 * 横轴要标日期的位置（下标）：第一天和最后一天总标；中间标每月 1、11、21 日（超过 45 天只标每月 1 日），
 * 相邻两个标签至少隔 n/8 天，离最后一天太近的中间标签让位。
 * 例：10-23 至 11-21 → 10-23、11-01、11-11、11-21（与稿 A 相同）。
 */
export function dayTickIndexes(days: readonly Day[]): number[] {
  const n = days.length
  if (n === 0) return []
  if (n === 1) return [0]
  const monthStartsOnly = n > 45
  const minGap = Math.max(2, Math.ceil(n / 8))
  const picked = [0]
  for (let i = 1; i < n - 1; i++) {
    const dayOfMonth = parseDay(days[i] ?? '')?.day
    const wanted = monthStartsOnly ? dayOfMonth === 1 : dayOfMonth === 1 || dayOfMonth === 11 || dayOfMonth === 21
    if (wanted && i - (picked.at(-1) ?? 0) >= minGap) picked.push(i)
  }
  while (picked.length > 1 && n - 1 - (picked.at(-1) ?? 0) < minGap) picked.pop()
  picked.push(n - 1)
  return picked
}
