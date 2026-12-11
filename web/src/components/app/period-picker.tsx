import { IconCalendar, IconChevronDown } from '@/components/app/icons'
import { Button } from '@/components/ui/button'
import {
  DropdownMenu,
  DropdownMenuContent,
  DropdownMenuRadioGroup,
  DropdownMenuRadioItem,
  DropdownMenuShortcut,
  DropdownMenuTrigger,
} from '@/components/ui/dropdown-menu'
import { formatDaySpan } from '@/lib/format'
import { periodName, periodStatusTag } from '@/lib/period'
import type { Day } from '@/types/common'
import type { PeriodSummary } from '@/types/periods'

type PeriodPickerProps = {
  /** 可选的结算期，新的在前。 */
  periods: readonly PeriodSummary[]
  /** 选中的结算期 id。 */
  value: number
  onChange: (id: number) => void
  /** 判断「进行中」用的今天。 */
  today: Day
}

/**
 * 期间选择器（稿 A 顶栏的「2026-11 结算期 · 10-23 至 11-21」）。一般放进顶栏的 TopbarPeriod 插槽。
 * 窄屏只显示名字，日期范围藏起来。
 */
function PeriodPicker({ periods, value, onChange, today }: PeriodPickerProps) {
  const selected = periods.find((p) => p.id === value)
  return (
    <DropdownMenu>
      <DropdownMenuTrigger render={<Button />}>
        <IconCalendar />
        {selected ? (
          <span>
            {periodName(selected)} 结算期
            <span className="hidden sm:inline"> · {formatDaySpan(selected.start_day, selected.end_day)}</span>
          </span>
        ) : (
          '选择结算期'
        )}
        <IconChevronDown className="text-ink3" />
      </DropdownMenuTrigger>
      <DropdownMenuContent align="end" className="min-w-72">
        <DropdownMenuRadioGroup
          value={value}
          onValueChange={(next) => {
            if (typeof next === 'number') onChange(next)
          }}
        >
          {periods.map((p) => (
            // 单选项默认点了不关菜单（Base UI 的 closeOnClick 默认 false）；选结算期是一次性的动作，选完就关
            <DropdownMenuRadioItem key={p.id} value={p.id} closeOnClick className="tabular-nums">
              {periodName(p)} 结算期 · {formatDaySpan(p.start_day, p.end_day)}
              <DropdownMenuShortcut>{periodStatusTag(p, today).label}</DropdownMenuShortcut>
            </DropdownMenuRadioItem>
          ))}
        </DropdownMenuRadioGroup>
      </DropdownMenuContent>
    </DropdownMenu>
  )
}

export { PeriodPicker }
