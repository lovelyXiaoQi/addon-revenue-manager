import type { Day } from '@/types/common'
import type { Period, PeriodProgress, PeriodStatus } from '@/types/periods'

/** 与 components/app/status-tag 的 tone 相同。 */
type StatusTone = 'neutral' | 'ok' | 'warn' | 'bad'

/*
 * 结算期的显示：名字、状态标签。列表、期间选择器、命令面板、详情页都用这一套文字，免得各写各的。
 * 本文件没有运行时依赖，node --test 可以直接加载。
 */

/** "2026-11"。 */
export function periodName(period: Pick<Period, 'year' | 'month'>): string {
  return `${period.year}-${String(period.month).padStart(2, '0')}`
}

/** 结算期还没结束（今天不晚于结算日）。 */
export function isPeriodOpen(period: Pick<Period, 'end_day'>, today: Day): boolean {
  return today <= period.end_day
}

/** 结算期还没开始（今天早于第一天）。 */
export function isPeriodUpcoming(period: Pick<Period, 'start_day'>, today: Day): boolean {
  return today < period.start_day
}

/**
 * 状态标签。还没开始的是「未开始」，还没结束的是「进行中」；结束了按到账录入和计算的进度：
 * 还有「账号 × 平台」没录入到账 → 待录入；都录入了、还有没计算的 → 待计算；都算完 → 已结算；
 * 既没有流水也没录过到账 → 无流水（用词同 components/app/status.ts）。
 * 只给了 status、没给 progress 时，partial 统称「结算中」。
 */
export function periodStatusTag(
  period: Pick<Period, 'end_day'> &
    Partial<Pick<Period, 'start_day'>> & { status: PeriodStatus; progress?: PeriodProgress },
  today: Day,
): { tone: StatusTone; label: string } {
  if (period.start_day !== undefined && isPeriodUpcoming({ start_day: period.start_day }, today)) {
    return { tone: 'neutral', label: '未开始' }
  }
  if (isPeriodOpen(period, today)) return { tone: 'neutral', label: '进行中' }
  const { progress } = period
  switch (period.status) {
    case 'pending':
      return progress?.rows === 0 ? { tone: 'neutral', label: '无流水' } : { tone: 'warn', label: '待录入' }
    case 'partial':
      if (!progress) return { tone: 'warn', label: '结算中' }
      return progress.entered < progress.rows
        ? { tone: 'warn', label: '待录入' }
        : { tone: 'warn', label: '待计算' }
    case 'settled':
      return { tone: 'ok', label: '已结算' }
  }
}
