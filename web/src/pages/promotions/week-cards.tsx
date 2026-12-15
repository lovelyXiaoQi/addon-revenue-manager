import { cn } from 'cn'
import { ChevronDownIcon } from 'lucide-react'

import { StatusTag } from '@/components/app/status-tag'
import { ChangedValue } from '@/components/motion/changed-value'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import { dayOf } from '@/lib/bjtime'
import { formatMonthDay, PLACEHOLDER } from '@/lib/format'

import { daySpan } from './promotions-model'
import type { WeekCard } from './week-model'

type CardProps = { card: WeekCard; active: boolean; onClick: () => void; submit: boolean }

// 一张周卡片：展示周、状态、已申请、余量、近期有申请；排期里多一行提交日。窄屏上周写成「12-21 周」。
export function WeekCardButton({ card, active, onClick, submit }: CardProps) {
  return (
    <button type="button" aria-pressed={active} onClick={onClick}
      className={cn('flex min-w-38 flex-1 shrink-0 flex-col gap-1 rounded-md border px-3 py-2 text-left hover:bg-hover focus-visible:outline-2 focus-visible:outline-acc',
        active ? 'border-acc bg-hover' : 'border-line', !card.open && 'border-dashed')}>
      <span className="flex w-full flex-wrap items-center justify-between gap-1.5">
        <span className="text-base font-medium text-ink tabular-nums">
          <span className="max-sm:hidden">{daySpan(card.start)}</span><span className="sm:hidden">{formatMonthDay(dayOf(card.start))} 周</span>
        </span>
        <StatusTag tone={card.status.tone}>{card.status.label}</StatusTag>
      </span>
      <span className="flex w-full flex-wrap items-center gap-x-3 gap-y-0.5 text-sm text-ink2 tabular-nums">
        <span>已申请 <b className="font-medium text-ink">{card.used}</b></span>
        {/* 刷新、轮询后余量变了（别人刚申请、本周名额重算）：数字底色闪一次；没变的不闪。卡片按周做 key，换选中的周不算变。 */}
        <span>余量 <ChangedValue signal={card.remaining}><b className="font-medium text-ink">{card.remaining ?? PLACEHOLDER}</b></ChangedValue></span>
        {card.recent && <span className="text-warn">近期有申请</span>}
      </span>
      {submit && <span className="text-sm text-ink2 tabular-nums">{formatMonthDay(card.submit)} 提交</span>}
      {card.reason && <span className="text-sm break-all text-ink2">{card.reason}</span>}
    </button>
  )
}

type RowProps = {
  label: string
  open: WeekCard[]
  /** 不在网易开放范围里的周（规则推出来的目标周、自动申请时段所在的周），收在行末的「其他周」里。 */
  other?: WeekCard[]
  selected: number | null
  choose: (start: number) => void
  /** 卡片上写提交日（排期用）。 */
  submit?: boolean
}

// 一行周卡片：宽屏一排放下，窄屏横着滑。选中的「其他周」临时排在开放的周后面，菜单里只留没选中的。
export function WeekRow({ label, open, other = [], selected, choose, submit = false }: RowProps) {
  const extra = other.find((c) => c.start === selected)
  const rest = other.filter((c) => c.start !== selected)
  return (
    <fieldset className="-mx-(--page-x) flex min-w-0 gap-2 overflow-x-auto px-(--page-x) pb-0.5 shell:mx-0 shell:px-0 [scrollbar-width:thin]">
      <legend className="sr-only">{label}</legend>
      {[...open, ...(extra ? [extra] : [])].map((card) => (
        <WeekCardButton key={card.start} card={card} active={card.start === selected} onClick={() => choose(card.start)} submit={submit} />
      ))}
      {rest.length > 0 && <DropdownMenu>
        <DropdownMenuTrigger render={<Button className="h-auto shrink-0 self-stretch" />}>其他周<ChevronDownIcon aria-hidden /></DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          {rest.map((c) => (
            <DropdownMenuItem key={c.start} onClick={() => choose(c.start)} className="tabular-nums">
              {daySpan(c.start)}{submit && <span className="ml-auto pl-4 text-ink3">{formatMonthDay(c.submit)} 提交</span>}
            </DropdownMenuItem>
          ))}
        </DropdownMenuContent>
      </DropdownMenu>}
    </fieldset>
  )
}
