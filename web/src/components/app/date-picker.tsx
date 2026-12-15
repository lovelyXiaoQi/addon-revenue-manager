import { cn } from 'cn'
import { useLayoutEffect, useRef, useState } from 'react'
import type * as React from 'react'

import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTrigger } from '@/components/ui/popover'
import { Sheet, SheetContent, SheetTitle, SheetTrigger } from '@/components/ui/sheet'
import { isDay } from '@/lib/bjtime'
import {
  WEEK_HEADS,
  clampDay,
  clampRange,
  compareMonth,
  dayAriaLabel,
  dayDisabled,
  inRange,
  monthGrid,
  monthOf,
  monthTitle,
  moveFocus,
  orderRange,
  rangeButtonText,
  rangeDays,
  rangeShortcuts,
  shiftMonth,
  type DayLimits,
  type DayRange,
  type DayShortcut,
  type PeriodSpan,
  type RangeShortcut,
} from '@/lib/calendar'
import { formatDaySpan, formatInteger } from '@/lib/format'
import { useMediaQuery } from '@/pages/components/use-media-query'
import type { Day } from '@/types/common'

import { NARROW_QUERY } from './breakpoints'
import type { FieldAria } from './form-field'
import { IconCalendar, IconChevronDown, IconChevronLeft, IconChevronRight } from './icons'

/*
 * 日期选择器、日期范围选择器（照 Ant Design Pro 的 DatePicker / RangePicker）：按钮上写选好的日子，点开是日历。
 * 宽屏是按钮下面的浮层（范围：左边快捷项、右边两个月）；手机宽度下是底部抽屉（快捷项在上、一个月）。
 * 日子一律是北京日期 YYYY-MM-DD（和原生 <input type="date"> 的值同一个写法），计算在 lib/calendar.ts。
 *
 * 键盘：打开后焦点在选中的（或今天）那一天；方向键挪一天 / 一周，Home / End 到周一 / 周日，PageUp / PageDown 换月（加 Shift
 * 换年），回车或空格点这一天，Esc 关掉。范围：先点开始日、再点结束日（先点晚的也行），点完就用上并关掉；点了开始日之后，
 * 鼠标停在哪一天（键盘的焦点在哪一天）就先把那一段标出来。
 */

type Mode = 'single' | 'range'

type PanelProps = {
  mode: Mode
  /** 现在选着的（范围两头可以只有一头；单个日子 from = to）。 */
  value: { from: string; to: string }
  today: Day
  limits: DayLimits
  /** 并排几个月：宽屏范围 2 个，别的 1 个。 */
  months: 1 | 2
  shortcuts: readonly { key: string; label: string; range: DayRange }[]
  narrow: boolean
  onPick: (range: DayRange) => void
  onClear?: () => void
  /** 打开时焦点落在哪个按钮上（给浮层、抽屉的 initialFocus）。 */
  focusRef: React.RefObject<HTMLButtonElement | null>
}

/** 范围中间那一段的底色（两头是实心的主色块）。 */
const BAND = 'bg-sel'

function MonthGrid({
  ym,
  focus,
  shown,
  today,
  limits,
  anchor,
  committed,
  preview,
  onDay,
  onHover,
  onKey,
  focusRef,
}: {
  ym: { year: number; month: number }
  focus: Day
  /** 并排显示的几个月里有没有焦点那一天（没有时这个月的 1 号可以 Tab 进来）。 */
  shown: boolean
  today: Day
  limits: DayLimits
  anchor: Day | null
  committed: DayRange | null
  preview: DayRange | null
  onDay: (day: Day) => void
  onHover: (day: Day | null) => void
  onKey: (event: React.KeyboardEvent, day: Day) => void
  focusRef: React.RefObject<HTMLButtonElement | null>
}) {
  const grid = monthGrid(ym)
  const band = preview ?? committed
  return (
    <table className="border-separate border-spacing-y-0.5">
      <caption className="sr-only">{monthTitle(ym)}</caption>
      <thead>
        <tr>
          {WEEK_HEADS.map((w) => (
            <th key={w} scope="col" abbr={`周${w}`} className="size-9 text-center text-xs font-normal text-ink3 pointer-coarse:size-10">
              {w}
            </th>
          ))}
        </tr>
      </thead>
      <tbody>
        {grid.map((row) => (
          <tr key={row[0]?.day}>
            {row.map(({ day, inMonth }) => {
              if (!inMonth) return <td key={day} aria-hidden className="size-9 pointer-coarse:size-10" />
              const disabled = dayDisabled(day, limits, anchor)
              const edge = band !== null && (day === band.from || day === band.to)
              const within = band !== null && inRange(day, band) && !edge
              const isFocus = day === focus
              const tabbable = shown ? isFocus : day.endsWith('-01')
              return (
                <td key={day} className={cn('p-0', within && BAND, edge && band && band.from !== band.to && (day === band.from ? `rounded-l-md ${BAND}` : `rounded-r-md ${BAND}`))}>
                  <button
                    type="button"
                    data-day={day}
                    ref={isFocus ? focusRef : undefined}
                    tabIndex={tabbable ? 0 : -1}
                    disabled={disabled}
                    aria-label={dayAriaLabel(day)}
                    aria-pressed={edge || (anchor === day) || undefined}
                    aria-current={day === today ? 'date' : undefined}
                    onClick={() => onDay(day)}
                    onMouseEnter={() => onHover(day)}
                    onKeyDown={(event) => onKey(event, day)}
                    className={cn(
                      'grid size-9 place-items-center rounded-md text-sm tabular-nums outline-none pointer-coarse:size-10',
                      'focus-visible:outline-2 focus-visible:outline-offset-[-2px] focus-visible:outline-acc',
                      'enabled:hover:bg-hover disabled:cursor-not-allowed disabled:text-ink3 disabled:opacity-40',
                      day === today && 'font-semibold text-acc underline decoration-1 underline-offset-4',
                      (edge || anchor === day) && 'bg-brand font-medium text-brandink enabled:hover:bg-brandhov',
                    )}
                  >
                    {Number(day.slice(8))}
                  </button>
                </td>
              )
            })}
          </tr>
        ))}
      </tbody>
    </table>
  )
}

function CalendarPanel({ mode, value, today, limits, months, shortcuts, narrow, onPick, onClear, focusRef }: PanelProps) {
  const committed: DayRange | null =
    isDay(value.from) && isDay(value.to) ? orderRange(value.from, value.to) : isDay(value.from) ? { from: value.from, to: value.from } : isDay(value.to) ? { from: value.to, to: value.to } : null
  const start = clampDay(committed?.to ?? today, limits)
  const [focus, setFocus] = useState<Day>(start)
  // 并排的第一个月：两个月时让选中的那一头落在右边
  const [view, setView] = useState(() => shiftMonth(monthOf(start), -(months - 1)))
  const [anchor, setAnchor] = useState<Day | null>(null)
  const [hover, setHover] = useState<Day | null>(null)
  const moved = useRef(false)
  const grid = useRef<HTMLDivElement>(null)
  const shownMonths = Array.from({ length: months }, (_, i) => shiftMonth(view, i))
  const focusShown = shownMonths.some((m) => compareMonth(m, monthOf(focus)) === 0)

  // 键盘挪了焦点之后，把焦点放到那一天的按钮上
  useLayoutEffect(() => {
    if (!moved.current) return
    moved.current = false
    grid.current?.querySelector<HTMLButtonElement>(`button[data-day="${focus}"]`)?.focus()
  }, [focus])

  const goTo = (day: Day) => {
    const target = clampDay(day, limits)
    setFocus(target)
    const ym = monthOf(target)
    if (compareMonth(ym, view) < 0) setView(ym)
    else if (compareMonth(ym, shiftMonth(view, months - 1)) > 0) setView(shiftMonth(ym, -(months - 1)))
    moved.current = true
  }

  const pick = (day: Day) => {
    if (dayDisabled(day, limits, anchor)) return
    if (mode === 'single') {
      onPick({ from: day, to: day })
      return
    }
    if (anchor === null) {
      setAnchor(day)
      setFocus(day)
      return
    }
    onPick(orderRange(anchor, day))
  }

  const onKey = (event: React.KeyboardEvent, day: Day) => {
    const next = moveFocus(day, event.key, event.shiftKey)
    if (next === null) return
    event.preventDefault()
    goTo(next)
    if (anchor !== null) setHover(null)
  }

  const reach = anchor !== null ? (hover ?? focus) : null
  const preview = anchor !== null && reach !== null && !dayDisabled(reach, limits, anchor) ? orderRange(anchor, reach) : null
  const shownRange = preview ?? (anchor !== null ? { from: anchor, to: anchor } : committed)

  const nav = (n: number, label: string, icon: React.ReactNode) => (
    <Button size="icon-sm" variant="ghost" aria-label={label} onClick={() => setView(shiftMonth(view, n))}>
      {icon}
    </Button>
  )

  return (
    <div className={cn('flex', narrow ? 'flex-col' : 'flex-row')}>
      {shortcuts.length > 0 && (
        <ul
          aria-label="快捷范围"
          className={cn(narrow ? 'flex flex-wrap gap-1.5 border-b border-line px-(--panel-x) py-2.5' : 'flex min-w-28 shrink-0 flex-col gap-0.5 border-r border-line p-1.5')}
        >
          {shortcuts.map((s) => {
            const active = committed !== null && anchor === null && committed.from === s.range.from && committed.to === s.range.to
            return (
              <li key={s.key}>
                <button
                  type="button"
                  aria-pressed={active}
                  title={s.range.from === s.range.to ? s.range.from : formatDaySpan(s.range.from, s.range.to, today)}
                  onClick={() => onPick(s.range)}
                  className={cn(
                    'rounded-md text-left text-sm whitespace-nowrap outline-none focus-visible:outline-2 focus-visible:outline-acc',
                    narrow ? 'h-8 border border-line2 px-2.5 pointer-coarse:h-10' : 'h-7 w-full px-2',
                    active ? 'border-brandhov bg-brand font-medium text-brandink' : 'hover:bg-hover',
                  )}
                >
                  {s.label}
                </button>
              </li>
            )
          })}
        </ul>
      )}
      <div className="flex flex-col">
        <div ref={grid} className={cn('flex gap-4 p-3', narrow && 'justify-center')} onPointerLeave={() => setHover(null)}>
          {shownMonths.map((ym, i) => (
            <div key={`${ym.year}-${ym.month}`} className="flex flex-col gap-1">
              <div className="flex h-8 items-center justify-between">
                <span className="flex">
                  {i === 0 && nav(-12, '上一年', <span aria-hidden className="text-sm">«</span>)}
                  {i === 0 && nav(-1, '上个月', <IconChevronLeft aria-hidden className="size-4" />)}
                </span>
                <span className="text-sm font-medium text-ink tabular-nums">{monthTitle(ym)}</span>
                <span className="flex">
                  {i === months - 1 && nav(1, '下个月', <IconChevronRight aria-hidden className="size-4" />)}
                  {i === months - 1 && nav(12, '下一年', <span aria-hidden className="text-sm">»</span>)}
                </span>
              </div>
              <MonthGrid
                ym={ym}
                focus={focus}
                shown={focusShown && compareMonth(ym, monthOf(focus)) === 0}
                today={today}
                limits={limits}
                anchor={anchor}
                committed={committed}
                preview={preview}
                onDay={pick}
                onHover={setHover}
                onKey={onKey}
                focusRef={focusRef}
              />
            </div>
          ))}
        </div>
        <div className={cn('flex min-h-10 items-center gap-3 border-t border-line px-3 py-1.5 text-sm', !shownRange && 'hidden')}>
          <output className="text-ink2 tabular-nums">
            {shownRange ? (mode === 'single' ? shownRange.from : `${shownRange.from} 至 ${anchor !== null && preview === null ? '…' : shownRange.to}`) : ''}
            {mode === 'range' && shownRange && (anchor === null || preview !== null) && (
              <span className="ml-2 text-ink3">{`${formatInteger(rangeDays(shownRange))} 天`}</span>
            )}
          </output>
          {onClear && (committed !== null || anchor !== null) && (
            <Button size="sm" variant="ghost" className="ml-auto" onClick={onClear}>
              清除
            </Button>
          )}
        </div>
      </div>
    </div>
  )
}

/** 表单里用时：FormField 给的 id、aria-invalid、aria-describedby（标签点了聚焦到按钮，校验错误读得到）。 */
type TriggerAria = Partial<FieldAria>

type TriggerProps = {
  /** 按钮上没有日子时写的字。 */
  placeholder: string
  /** 读屏读的名字（「时间」「打款日期」）。 */
  label: string
  text: string
  className?: string
  aria?: TriggerAria
  buttonRef?: React.Ref<HTMLButtonElement>
  disabled?: boolean
}

function triggerButton({ placeholder, label, text, className, aria, buttonRef, disabled }: TriggerProps) {
  return (
    <Button
      size="sm"
      {...aria}
      ref={buttonRef}
      disabled={disabled}
      aria-label={`${label}：${text || placeholder}`}
      className={cn('h-[30px] gap-1.5 tabular-nums aria-invalid:border-bad', className)}
    >
      <IconCalendar aria-hidden className="size-3.5 text-ink3" />
      <span className={text ? 'text-ink' : 'text-ink3'}>{text || placeholder}</span>
      <IconChevronDown aria-hidden className="size-3.5 text-ink3" />
    </Button>
  )
}

/** 浮层（宽屏）或底部抽屉（手机）。 */
function PickerShell({
  title,
  trigger,
  open,
  setOpen,
  focusRef,
  children,
}: {
  title: string
  trigger: React.ReactElement
  open: boolean
  setOpen: (open: boolean) => void
  focusRef: React.RefObject<HTMLButtonElement | null>
  children: (narrow: boolean) => React.ReactNode
}) {
  const narrow = useMediaQuery(NARROW_QUERY)
  const initialFocus = () => focusRef.current ?? true
  if (narrow) {
    return (
      <Sheet open={open} onOpenChange={setOpen}>
        <SheetTrigger render={trigger} />
        <SheetContent side="bottom" closeLabel="关闭日历" initialFocus={initialFocus}>
          <SheetTitle className="border-b border-line px-(--panel-x) py-3 pr-12 text-md font-semibold">{title}</SheetTitle>
          <div className="min-h-0 overflow-y-auto">{children(true)}</div>
        </SheetContent>
      </Sheet>
    )
  }
  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger render={trigger} />
      <PopoverContent align="start" className="w-auto" initialFocus={initialFocus}>
        {children(false)}
      </PopoverContent>
    </Popover>
  )
}

/**
 * 日期范围选择器。from、to 是北京日期（YYYY-MM-DD，可以只有一头、都是空字符串）；选好一段时 onChange({ from, to })，
 * clearable 时可以「清除」（onChange(null)）。periods：结算期数据（有的时候才列「本结算期」「上一结算期」）。
 */
export function DateRangePicker({
  from,
  to,
  today,
  limits = {},
  periods = null,
  clearable = false,
  label,
  placeholder = '选择日期',
  className,
  defaultOpen = false,
  shortcuts: given,
  aria,
  buttonRef,
  disabled = false,
  onChange,
}: {
  from: string
  to: string
  today: Day
  limits?: DayLimits
  periods?: readonly PeriodSpan[] | null
  clearable?: boolean
  label: string
  placeholder?: string
  className?: string
  /** 一出现就打开（流水页点「自定义」时）。 */
  defaultOpen?: boolean
  /** 按场景给的快捷项；不给时是今天、近 7 天、近 30 天和结算期的几项（rangeShortcuts）。给空数组就不列。 */
  shortcuts?: readonly RangeShortcut[]
  aria?: TriggerAria
  buttonRef?: React.Ref<HTMLButtonElement>
  disabled?: boolean
  onChange: (range: DayRange | null) => void
}) {
  const [open, setOpen] = useState(defaultOpen)
  const focusRef = useRef<HTMLButtonElement>(null)
  // 按场景给的也按 limits 收过（例如截到今天、不超过最多天数），收完是空的不列
  const shortcuts = given
    ? given.flatMap((s) => {
        const range = clampRange(s.range, limits)
        return range ? [{ ...s, range }] : []
      })
    : rangeShortcuts(today, periods, limits)
  const done = (range: DayRange | null) => {
    onChange(range)
    setOpen(false)
  }
  return (
    <PickerShell
      title={label}
      trigger={triggerButton({ placeholder, label, text: rangeButtonText(from, to, today), className, aria, buttonRef, disabled })}
      open={open}
      setOpen={setOpen}
      focusRef={focusRef}
    >
      {(narrow) => (
        <CalendarPanel
          mode="range"
          value={{ from, to }}
          today={today}
          limits={limits}
          months={narrow ? 1 : 2}
          shortcuts={shortcuts}
          narrow={narrow}
          onPick={done}
          onClear={clearable ? () => done(null) : undefined}
          focusRef={focusRef}
        />
      )}
    </PickerShell>
  )
}

/** 日期选择器（一个日子）。value 是北京日期或空字符串；选好时 onChange(日子)，clearable 时「清除」给空字符串。 */
export function DatePicker({
  value,
  today,
  limits = {},
  clearable = false,
  label,
  placeholder = '选择日期',
  className,
  shortcuts = [],
  aria,
  buttonRef,
  disabled = false,
  onChange,
}: {
  value: string
  today: Day
  limits?: DayLimits
  clearable?: boolean
  label: string
  placeholder?: string
  className?: string
  /** 按场景给的快捷项（dayShortcuts）；不给就不列。 */
  shortcuts?: readonly DayShortcut[]
  aria?: TriggerAria
  buttonRef?: React.Ref<HTMLButtonElement>
  disabled?: boolean
  onChange: (day: string) => void
}) {
  const [open, setOpen] = useState(false)
  const focusRef = useRef<HTMLButtonElement>(null)
  const done = (day: string) => {
    onChange(day)
    setOpen(false)
  }
  return (
    <PickerShell
      title={label}
      trigger={triggerButton({ placeholder, label, text: isDay(value) ? value : '', className, aria, buttonRef, disabled })}
      open={open}
      setOpen={setOpen}
      focusRef={focusRef}
    >
      {(narrow) => (
        <CalendarPanel
          mode="single"
          value={{ from: value, to: value }}
          today={today}
          limits={limits}
          months={1}
          shortcuts={shortcuts.map((s) => ({ key: s.key, label: s.label, range: { from: s.day, to: s.day } }))}
          narrow={narrow}
          onPick={(range) => done(range.from)}
          onClear={clearable ? () => done('') : undefined}
          focusRef={focusRef}
        />
      )}
    </PickerShell>
  )
}
