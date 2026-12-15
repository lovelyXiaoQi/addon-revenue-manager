import { cn } from 'cn'
import { useId, useState } from 'react'

import { tooltipSurfaceClassName } from '@/components/ui/tooltip'
import { axisTicks, dayTickIndexes, niceTop } from '@/lib/chart'
import { formatAxisValue, formatDaySpan, formatDayWithWeekday, formatDiamonds, formatMonthDay } from '@/lib/format'
import type { Day } from '@/types/common'

/*
 * 每日柱状图（稿 A「每日净钻石」、稿 C 的组件每日柱）：单一序列、图表主色，不画图例（标题已经说明画的是什么）。
 *
 * - 纵轴：最高柱约占 92% 高，刻度取整（一万以上写「万」），细线网格，底线略重。
 * - 横轴：第一天、最后一天和每月 1/11/21 日（长于 45 天只标月初）。
 * - 指针经过某一天（整根柱子所在的一列都算）显示「11-07 周六 · 204,000」，那根柱子变成强调色。
 * - 键盘：图前面有一个看不见的原生滑块（<input type="range">），Tab 到图上时图外出现焦点框，
 *   左右键逐日、Home/End 到头尾、Esc 收起提示；读屏软件读滑块的 aria-valuetext（当天日期和数值），
 *   聚焦时先读一句全局概要（aria-describedby）。用原生滑块是为了键盘和读屏的行为都由浏览器保证。
 *
 * 数据由调用方给出：想看合计、手机版、电脑版，就传对应的序列（稿 C 的「合计 / PE / PC」切换）。
 * 序列应当逐日连续、按日期升序（接口的每日序列本来就是这样）。
 *
 * 柱间距平时是 2px；天数多、绘图区放不下时（流水页的一整年、窄屏上的 90 天）按可用宽度缩到 0，柱子也跟着变窄，
 * 不会挤出绘图区。放得下的时候和原来一模一样。
 */

export type DailyBarsDatum = { day: Day; value: number }

type DailyBarsProps = {
  data: readonly DailyBarsDatum[]
  /** 图的名字，读屏软件读它（如「2026-11 结算期每日净钻石」）。 */
  label: string
  /** 数值的写法，默认千分位整数。 */
  formatValue?: (value: number) => string
  /** 某一天的补充说明，显示在提示里，如今天的「今天截至 13:10」。 */
  dayNote?: (day: Day) => string | undefined
  /** 绘图区高度（px），默认 200（稿 A）；稿 C 是 180。 */
  height?: number
  /** 全是 0 时的提示。 */
  emptyText?: string
  className?: string
}

function DailyBars({
  data,
  label,
  formatValue = formatDiamonds,
  dayNote,
  height = 200,
  emptyText = '这段时间没有数据',
  className,
}: DailyBarsProps) {
  const [active, setActive] = useState<number | null>(null)
  const summaryId = useId()

  const n = data.length
  let max = 0
  let total = 0
  let maxIndex = 0
  let minIndex = 0
  data.forEach((d, i) => {
    total += d.value
    if (d.value > max) {
      max = d.value
      maxIndex = i
    }
    if (d.value < (data[minIndex]?.value ?? 0)) minIndex = i
  })
  const top = niceTop(max)
  const ticks = axisTicks(top)
  const labelIndexes = dayTickIndexes(data.map((d) => d.day))
  const percent = (value: number) => (top > 0 ? (value / top) * 100 : 0)

  const describe = (d: DailyBarsDatum) => {
    const note = dayNote?.(d.day)
    return `${formatDayWithWeekday(d.day)} · ${formatValue(d.value)}${note ? `（${note}）` : ''}`
  }
  const first = data[0]
  const last = data[n - 1]
  const summary =
    first && last && max > 0
      ? `${formatDaySpan(first.day, last.day)}，共 ${n} 天，合计 ${formatValue(total)}。` +
        `最高 ${describe(data[maxIndex] ?? first)}，最低 ${describe(data[minIndex] ?? first)}。用左右方向键逐日查看。`
      : emptyText

  // 每根柱子先按 2px 算，剩下的宽度平分给柱间距，最多 2px、最少 0（百分比按这一排的宽度算）
  const barGap = n > 1 ? `clamp(0px, calc((100% - ${2 * n}px) / ${n - 1}), 2px)` : '2px'
  const position = active ?? Math.max(n - 1, 0)
  const current = active === null ? undefined : data[active]
  const anchor = active === null ? 'center' : active < n * 0.15 ? 'start' : active > n * 0.85 ? 'end' : 'center'

  return (
    <div className={cn('flex gap-2.5', className)}>
      <div aria-hidden className="relative w-9 shrink-0 text-2xs text-ink3 tabular-nums" style={{ height }}>
        {ticks.map((t) => (
          <span
            key={t}
            className="absolute right-0 translate-y-1/2 whitespace-nowrap"
            style={{ bottom: `${percent(t)}%` }}
          >
            {formatAxisValue(t)}
          </span>
        ))}
        <span className="absolute right-0 bottom-0">0</span>
      </div>

      <div className="relative flex min-w-0 flex-1 flex-col gap-1.5">
        <input
          type="range"
          min={0}
          max={Math.max(n - 1, 0)}
          step={1}
          value={position}
          disabled={n === 0}
          aria-label={label}
          aria-describedby={summaryId}
          aria-valuetext={current ? describe(current) : last ? describe(last) : emptyText}
          onChange={(event) => setActive(Number(event.target.value))}
          onFocus={(event) => {
            if (active === null && event.currentTarget.matches(':focus-visible')) setActive(position)
          }}
          onBlur={() => setActive(null)}
          onKeyDown={(event) => {
            if (event.key === 'Escape') setActive(null)
          }}
          className="peer sr-only"
        />
        <div
          aria-hidden
          className="relative rounded-sm peer-focus-visible:outline-2 peer-focus-visible:outline-offset-4 peer-focus-visible:outline-acc"
          style={{ height }}
          onPointerLeave={(event) => {
            if (event.pointerType === 'mouse') setActive(null)
          }}
        >
          {ticks.map((t) => (
            <span key={t} className="absolute inset-x-0 border-t border-line" style={{ bottom: `${percent(t)}%` }} />
          ))}
          <span className="absolute inset-x-0 bottom-0 border-t border-line2" />

          <div className="absolute inset-0 flex items-end" style={{ columnGap: barGap }}>
            {data.map((d, i) => (
              <div
                key={d.day}
                className="flex h-full min-w-0 flex-1 items-end justify-center"
                onPointerEnter={() => setActive(i)}
                onPointerDown={() => setActive(i)}
              >
                <span
                  className={cn(
                    'block w-full max-w-6 rounded-t-[3px] transition-colors duration-(--dur-quick)',
                    i === active ? 'bg-acc' : 'bg-mark',
                  )}
                  style={{ height: `${percent(d.value)}%` }}
                />
              </div>
            ))}
          </div>

          {max === 0 && <p className="absolute inset-0 grid place-items-center text-sm text-ink3">{emptyText}</p>}

          {current && active !== null && (
            <div
              className={cn(
                tooltipSurfaceClassName,
                'pointer-events-none absolute z-10 flex flex-col gap-0.5 whitespace-nowrap',
                anchor === 'center' && '-translate-x-1/2',
                anchor === 'end' && '-translate-x-full',
              )}
              style={{ left: `${((active + 0.5) / n) * 100}%`, bottom: `calc(${percent(current.value)}% + 8px)` }}
            >
              <span>
                <span className="text-ink2">{formatDayWithWeekday(current.day)}</span>
                <span className="text-ink3"> · </span>
                <span className="font-semibold tabular-nums">{formatValue(current.value)}</span>
              </span>
              {dayNote?.(current.day) && <span className="text-xs text-ink3">{dayNote(current.day)}</span>}
            </div>
          )}
        </div>

        <div aria-hidden className="relative h-4 text-2xs text-ink3 tabular-nums">
          {labelIndexes.map((i) => {
            const d = data[i]
            if (!d) return null
            const edge = i === 0 ? 'left-0' : i === n - 1 ? 'right-0' : '-translate-x-1/2'
            const style = i === 0 || i === n - 1 ? undefined : { left: `${((i + 0.5) / n) * 100}%` }
            return (
              <span key={d.day} className={cn('absolute top-0 whitespace-nowrap', edge)} style={style}>
                {formatMonthDay(d.day)}
              </span>
            )
          })}
        </div>
      </div>

      <p id={summaryId} className="sr-only">
        {summary}
      </p>
    </div>
  )
}

export { DailyBars }
