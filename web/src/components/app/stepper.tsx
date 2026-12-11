import { cn } from 'cn'
import type * as React from 'react'

import { IconCheck } from '@/components/app/icons'

/*
 * 步骤条（稿 B 的「拉取数据 → 录入到账 → 计算分成 → 打款」）：一个有序列表，每步一格。
 * 已完成：绿色勾；当前：品牌色圆底的序号、边框加深、aria-current="step"；未开始：灰色序号。
 * 状态除了颜色还有图标和读屏文字，副标题（detail）里写清楚进度。
 */

export type StepStatus = 'done' | 'current' | 'upcoming'

export type Step = {
  id: string
  title: React.ReactNode
  /** 小字：时间、进度说明（「已完成 · 12-07 13:10」「3 个账号已录入 2 个」）。 */
  detail?: React.ReactNode
  status: StepStatus
}

const STATUS_TEXT: Record<StepStatus, string> = { done: '已完成', current: '当前步骤', upcoming: '未开始' }

/*
 * 列数：四步时按容器宽度 1 → 2（≥26rem）→ 4（≥57rem）列，不会排成「3 + 1」（与 StatStrip 同样的做法）；
 * 其他步数每格至少 220px、放得下几格是几格（稿 B 的写法）。
 */
const FOUR_STEPS = 'grid-cols-1 @[26rem]:grid-cols-2 @[57rem]:grid-cols-4'
const AUTO_FIT = 'grid-cols-[repeat(auto-fit,minmax(min(220px,100%),1fr))]'

/**
 * 一行的步骤条（表单里的几步：验证密码 → 扫码 → 保存恢复码）：序号圆点 + 名字，中间一条短线。
 * 当前一步品牌色、已完成的绿勾、未开始的灰色；读屏同样读出「第 N 步，已完成：…」。
 */
function InlineSteps({ steps, label, className }: { steps: readonly Step[]; label: string; className?: string }) {
  return (
    <ol aria-label={label} className={cn('flex flex-wrap items-center gap-x-2 gap-y-1 text-xs', className)}>
      {steps.map((step, index) => (
        <li key={step.id} aria-current={step.status === 'current' ? 'step' : undefined} className="flex items-center gap-2">
          {index > 0 && <span aria-hidden className="h-px w-4 bg-line2" />}
          <span
            className={cn(
              'grid size-[18px] shrink-0 place-items-center rounded-full text-2xs font-semibold',
              step.status === 'done' && 'bg-okbg text-ok',
              step.status === 'current' && 'bg-brand text-brandink',
              step.status === 'upcoming' && 'bg-track text-ink3',
            )}
          >
            {step.status === 'done' ? <IconCheck className="size-3" /> : <span aria-hidden>{index + 1}</span>}
          </span>
          <span className={cn(step.status === 'current' ? 'font-medium text-ink' : 'text-ink3')}>
            <span className="sr-only">
              第 {index + 1} 步，{STATUS_TEXT[step.status]}：
            </span>
            {step.title}
          </span>
        </li>
      ))}
    </ol>
  )
}

function Stepper({ steps, label, className }: { steps: readonly Step[]; label: string; className?: string }) {
  return (
    <div className="@container">
      <ol aria-label={label} className={cn('grid gap-2.5', steps.length === 4 ? FOUR_STEPS : AUTO_FIT, className)}>
        {steps.map((step, index) => (
          <li
            key={step.id}
            aria-current={step.status === 'current' ? 'step' : undefined}
            className={cn(
              'flex min-w-0 items-center gap-2.5 rounded-lg border bg-surf px-3 py-2.5',
              step.status === 'current' ? 'border-line2' : 'border-line',
            )}
          >
            <span
              className={cn(
                'grid size-6 shrink-0 place-items-center rounded-full text-xs font-semibold',
                step.status === 'done' && 'bg-okbg text-ok',
                step.status === 'current' && 'bg-brand text-brandink',
                step.status === 'upcoming' && 'bg-track text-ink2',
              )}
            >
              {step.status === 'done' ? <IconCheck className="size-3.5" /> : <span aria-hidden>{index + 1}</span>}
            </span>
            <span className="flex min-w-0 flex-col">
              <span className={cn('text-base/[1.3] font-medium', step.status === 'upcoming' ? 'text-ink2' : 'text-ink')}>
                <span className="sr-only">
                  第 {index + 1} 步，{STATUS_TEXT[step.status]}：
                </span>
                {step.title}
              </span>
              {step.detail && <span className="text-xs/[1.3] text-ink3 tabular-nums">{step.detail}</span>}
            </span>
          </li>
        ))}
      </ol>
    </div>
  )
}

export { InlineSteps, Stepper }
