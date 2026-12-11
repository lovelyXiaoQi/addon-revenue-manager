import { cn } from 'cn'
import { ArrowDown, ArrowUp, ArrowUpDown, ChevronDown, ChevronsUpDown, ChevronUp } from 'lucide-react'
import { useEffect, useRef, useState } from 'react'
import type * as React from 'react'

import { Button } from '@/components/ui/button'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { TableSortHead } from '@/components/ui/table'

import type { TableSort } from './use-table-sort'

/** 接在 useTableSort 上的可排序表头：<SortHead by={sort} col="net" numeric>净钻石</SortHead>。 */
export function SortHead<K extends string>({
  by,
  col,
  ...props
}: Omit<React.ComponentProps<typeof TableSortHead>, 'sorted' | 'onSort'> & { by: TableSort<K>; col: K }) {
  return <TableSortHead sorted={by.sorted(col)} onSort={() => by.toggle(col)} {...props} />
}

type SortBarProps<K extends string> = {
  by: TableSort<K>
  /** 选项的名字（同表头）；不在 by.columns 里的列不列。 */
  labels: Partial<Record<K, string>>
  /**
   * overflow（默认）：紧跟在 <Table> 前面，表格横向放不下、有能排的列要横着滚才看得到时才出现——滚走之后看不到表头，在这里看现在按
   * 哪一列、换列、换方向；
   * always：表格在窄屏折成了列表（没有表头）时放在列表上面，显示与否由 className 管。
   */
  mode?: 'overflow' | 'always'
  className?: string
}

/**
 * 排序选择器：一个列的选择框和一个方向按钮（触屏上都是 44 高）。和表头是同一份排序状态（地址栏）。
 */
export function SortBar<K extends string>({ by, labels, mode = 'overflow', className }: SortBarProps<K>) {
  const ref = useRef<HTMLDivElement>(null)
  const [overflow, setOverflow] = useState(false)
  useEffect(() => {
    if (mode !== 'overflow') return
    const target = ref.current?.nextElementSibling
    if (!(target instanceof HTMLElement)) return
    // 有能排的列要横着滚才看得到时才出现（只是操作列放不下不算）
    const check = () => {
      const heads = [...target.querySelectorAll<HTMLElement>('thead th')].filter((th) => th.offsetWidth > 0 && th.querySelector('button') !== null)
      setOverflow(heads.some((th) => th.offsetLeft + th.offsetWidth > target.clientWidth + 1))
    }
    check()
    const observer = new ResizeObserver(check)
    observer.observe(target)
    if (target.firstElementChild) observer.observe(target.firstElementChild)
    return () => observer.disconnect()
  }, [mode])

  const options = (Object.keys(labels) as K[]).filter((k) => by.columns[k] !== undefined)
  const current = by.sort
  const dir = current?.dir ?? null
  const Arrow = dir === 'asc' ? ArrowUp : ArrowDown
  return (
    <div ref={ref} hidden={mode === 'overflow' && !overflow} className={cn('flex items-center gap-1.5 border-b border-line px-(--panel-x) py-1.5', className)}>
      <Select<K> value={current?.key ?? null} onValueChange={(v) => v !== null && v !== current?.key && by.toggle(v)}>
        <SelectTrigger aria-label="排序" className="h-8 w-auto min-w-28 gap-1.5 text-sm pointer-coarse:h-11">
          <ArrowUpDown aria-hidden className="size-3.5 shrink-0 text-ink3" />
          <SelectValue placeholder="默认">{(v: K | null) => (v === null ? '默认' : (labels[v] ?? v))}</SelectValue>
        </SelectTrigger>
        <SelectContent>
          {options.map((k) => (
            <SelectItem key={k} value={k}>
              {labels[k]}
            </SelectItem>
          ))}
        </SelectContent>
      </Select>
      <Button
        size="icon"
        className="pointer-coarse:size-11"
        disabled={current === null}
        aria-label={dir === 'asc' ? '升序（改成降序）' : dir === 'desc' ? '降序（改成升序）' : '方向'}
        title={dir === 'asc' ? '升序' : dir === 'desc' ? '降序' : undefined}
        onClick={() => current && by.toggle(current.key)}
      >
        <Arrow aria-hidden />
      </Button>
    </div>
  )
}

/**
 * 不是表格的列表（组件列表之类）上面那一行的排序按钮：样子同表头，箭头同 TableSortHead；当前的方向在读屏文字里。
 * 触屏上 44 高。
 */
export function SortButton<K extends string>({
  by,
  col,
  numeric = false,
  className,
  children,
}: {
  by: TableSort<K>
  col: K
  numeric?: boolean
  className?: string
  children: React.ReactNode
}) {
  const sorted = by.sorted(col)
  const Arrow = sorted === 'asc' ? ChevronUp : sorted === 'desc' ? ChevronDown : ChevronsUpDown
  return (
    <button
      type="button"
      onClick={() => by.toggle(col)}
      className={cn(
        'inline-flex min-h-6 items-center gap-1 rounded-sm hover:text-ink pointer-coarse:min-h-11',
        numeric && 'flex-row-reverse',
        sorted ? 'font-medium text-ink' : 'text-inherit',
        className,
      )}
    >
      <span>{children}</span>
      <Arrow aria-hidden className={cn('size-3 shrink-0', !sorted && 'opacity-50')} />
      {sorted && <span className="sr-only">{sorted === 'asc' ? '（升序）' : '（降序）'}</span>}
    </button>
  )
}
