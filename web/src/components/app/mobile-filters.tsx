import { XIcon } from 'lucide-react'
import { useRef, useState } from 'react'
import type * as React from 'react'
import { useSearchParams } from 'react-router'

import { Button } from '@/components/ui/button'
import { Sheet, SheetContent, SheetTitle } from '@/components/ui/sheet'
import { useMediaQuery } from '@/pages/components/use-media-query'

import { NARROW_QUERY } from './breakpoints'
import { clearParams, pickParams } from './remembered-params'

/** 已生效的一个条件：小标签上的字，去掉时删哪几个地址栏参数。 */
export type FilterChip = { label: string; keys: readonly string[] }

type FilterSheetProps = {
  /** 弹层里的条件对应的地址栏参数（「重置」去掉它们；没点「应用」就关掉时还原成打开时的）。 */
  keys: readonly string[]
  /** 已生效的条件数（按钮上的 n）。 */
  count: number
  /** 弹层里最上面的一块（手机上列表的排序放这里）。 */
  before?: React.ReactNode
  /** 弹层里的条件：照常改地址栏（列表跟着变，看得到效果）。 */
  children: React.ReactNode
}

/**
 * 手机上收起的筛选：「筛选（n）」按钮，点开是底部弹层，底部「重置」「应用」。弹层里的条件照常即时生效（背后的列表跟着变）；
 * 「应用」收起弹层留下；没点「应用」就关掉（点遮罩、下滑、返回）还原成打开时的样子；「重置」只去掉弹层里的条件（keys），
 * 弹层外的搜索、时间范围、排序不动，没有可去掉的时不能点。宽屏上不用它，条件照常摆在工具栏里。
 *
 * 全站的几个出口（各管各的，不重复）：工具行右端「恢复默认」回到列表的默认样子（筛选、搜索、排序、时间范围、标签页一起，本机记住的
 * 也跟着回去）；弹层「重置」；小标签的 × 去掉一个条件；「清除筛选」只在「无匹配」的空状态里，去掉筛选条件和搜索词。
 */
export function FilterSheet({ keys, count, before, children }: FilterSheetProps) {
  const [params, setParams] = useSearchParams()
  const [open, setOpen] = useState(false)
  const snapshot = useRef<Record<string, string>>({})
  const applied = useRef(false)
  const restore = () =>
    setParams(
      (prev) => {
        const next = clearParams(prev, keys)
        for (const [key, value] of Object.entries(snapshot.current)) next.set(key, value)
        return next
      },
      { replace: true, preventScrollReset: true },
    )
  return (
    <Sheet
      open={open}
      onOpenChange={(next) => {
        if (next) {
          snapshot.current = pickParams(params, keys)
          applied.current = false
        } else if (!applied.current) restore()
        setOpen(next)
      }}
    >
      <Button size="sm" onClick={() => setOpen(true)} aria-haspopup="dialog">
        {count > 0 ? `筛选（${count}）` : '筛选'}
      </Button>
      <SheetContent side="bottom" closeLabel="关闭筛选">
        <SheetTitle className="border-b border-line px-(--panel-x) py-3 pr-12 text-md font-semibold">筛选</SheetTitle>
        <div className="flex min-h-0 flex-1 flex-col gap-4 overflow-y-auto px-(--panel-x) py-4">
          {before}
          {children}
        </div>
        <div className="flex items-center justify-end gap-2 border-t border-line px-(--panel-x) py-3">
          <Button
            disabled={Object.keys(pickParams(params, keys)).length === 0}
            onClick={() => setParams((prev) => clearParams(prev, keys), { replace: true, preventScrollReset: true })}
          >
            重置
          </Button>
          <Button
            variant="primary"
            onClick={() => {
              applied.current = true
              setOpen(false)
            }}
          >
            应用
          </Button>
        </div>
      </SheetContent>
    </Sheet>
  )
}

/** 列表上方已生效的条件，一个一个小标签，各自能去掉（手机上；宽屏上条件就在工具栏里，不用它）。 */
export function FilterChips({ chips }: { chips: readonly FilterChip[] }) {
  const [, setParams] = useSearchParams()
  if (chips.length === 0) return null
  return (
    <ul aria-label="已生效的筛选" className="flex flex-wrap gap-1.5 pointer-coarse:gap-x-2 pointer-coarse:gap-y-[18px]">
      {chips.map((chip) => (
        <li key={chip.label}>
          <button
            type="button"
            aria-label={`去掉「${chip.label}」`}
            onClick={() => setParams((prev) => clearParams(prev, chip.keys), { replace: true, preventScrollReset: true })}
            className="inline-flex h-7 items-center gap-1 rounded-md border border-line2 bg-sel px-2 text-sm text-ink"
          >
            {chip.label}
            <XIcon aria-hidden className="size-3.5 text-ink3" />
          </button>
        </li>
      ))}
    </ul>
  )
}

/**
 * 包住工具栏里「时间范围、搜索以外」的那些条件：宽屏照常摆着；手机宽度下收进「筛选（n）」弹层，下面列出已生效的条件。
 */
export function ResponsiveFilters({
  keys,
  count,
  chips,
  before,
  children,
}: Omit<FilterSheetProps, 'children'> & { chips: readonly FilterChip[]; children: React.ReactNode }) {
  const narrow = useMediaQuery(NARROW_QUERY)
  if (!narrow) return <>{children}</>
  return (
    <div className="flex flex-col items-start gap-2">
      <FilterSheet keys={keys} count={count} before={before}>
        {children}
      </FilterSheet>
      <FilterChips chips={chips} />
    </div>
  )
}
