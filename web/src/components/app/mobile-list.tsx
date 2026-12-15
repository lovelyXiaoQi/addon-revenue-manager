import { cn } from 'cn'
import { useId, useState } from 'react'
import type * as React from 'react'
import { Link } from 'react-router'

import { useHighlightOnChange } from '@/components/motion/highlight'
import type { AnimatedRow, AnimatedRows } from '@/components/motion/list'
import type { UserListChanges } from '@/components/motion/list-changes'
import { CollapsePanel } from '@/components/ui/collapse'

import { IconChevronDown } from './icons'
import { InsideControl } from './stamp'

/** 手机上列表的一项（宽屏上同一份数据是表格的一行）。 */
export type MobileItem = {
  key: string | number
  /** 第一行左边：对象名。 */
  title: React.ReactNode
  /** 第一行右边：主数字（等宽、右对齐）。 */
  value?: React.ReactNode
  /** 第二行：状态和一两个次要字段。 */
  meta?: React.ReactNode
  /** 有详情页的：点这一项进去。 */
  to?: string
  /** 详情在对话框里的：点这一项打开它。 */
  onOpen?: () => void
  /** 卡片右端的操作（「⋯」菜单，见 row-menu.tsx）：和点这一项分开，点它不进详情、不展开。 */
  aside?: React.ReactNode
  /** 没有详情页的：点开在原地看全部字段（和行里的操作）。 */
  details?: readonly { label: string; value: React.ReactNode }[]
  actions?: React.ReactNode
  /** 轮询带来的变化（状态）：这个值变了，整项底色闪一次（同宽屏的那一行）。 */
  changed?: string | number | null
}

/** 列表末尾的合计（宽屏上是表尾那一行）：第一行「合计 n 笔」和合计数，第二行次要的合计。 */
export type MobileTotal = Pick<MobileItem, 'title' | 'value' | 'meta'>

/**
 * 清单类的表在手机宽度（< 640）下折成两行的列表项（全站界面规范第 2 节「390 宽手机」）：第一行对象名和主数字，第二行状态和
 * 一两个次要字段；有详情页的点进去，详情在对话框里的点开对话框，都没有的点开看全部字段。表有合计行的，列表末尾也有一行合计（total）。宽屏上不出现（表格照常）。
 */
export function MobileList({
  items,
  total,
  label,
  className,
  motion,
}: {
  items: readonly MobileItem[]
  total?: MobileTotal
  label: string
  className?: string
  motion?: MobileListMotion
}) {
  const rows = items.map((item) => <MobileRow key={item.key} item={item} motion={motion} />)
  return (
    <ul aria-label={label} className={cn('flex flex-col sm:hidden', className)}>
      {motion ? <motion.Rows removed={motion.changes.removed}>{rows}</motion.Rows> : rows}
      {total && (
        <li aria-label="合计" className={cn(ROW, ITEM, 'bg-bg')}>
          {/* 能点开的项在数字后面有个箭头：合计也空出同样宽，数字对齐 */}
          <Lines item={{ key: 'total', ...total }} spacer={items.some((i) => !i.to && (i.details || i.actions))} />
        </li>
      )}
    </ul>
  )
}

function Lines({ item, open, spacer = false }: { item: MobileItem; open?: boolean; spacer?: boolean }) {
  return (
    <>
      <span className="flex items-baseline justify-between gap-3">
        <span className="min-w-0 truncate font-medium text-ink">{item.title}</span>
        <span className="flex shrink-0 items-center gap-1.5 tabular-nums">
          {item.value}
          {open !== undefined && <IconChevronDown className={cn('size-3.5 text-ink3 transition-transform duration-(--dur-fast)', !open && '-rotate-90')} />}
          {spacer && <span aria-hidden className="size-3.5" />}
        </span>
      </span>
      {item.meta && <span className="flex min-w-0 flex-wrap items-center gap-x-2 gap-y-0.5 text-xs text-ink2">{item.meta}</span>}
    </>
  )
}

const ROW = 'flex min-h-11 flex-col justify-center gap-1 px-(--panel-x) py-2.5 text-left'
const ITEM = 'border-b border-line last:border-b-0'

/**
 * 亲手增删的动效（components/motion/list）：调用方把那两个组件和 useUserListChanges 的结果递进来。
 * 这里不直接引 Motion，免得每个用手机列表的页都带上它。
 */
export type MobileListMotion = {
  Rows: typeof AnimatedRows
  Row: typeof AnimatedRow
  changes: Pick<UserListChanges<string | number>, 'removed' | 'isFresh'>
}

function MobileRow({ item, motion }: { item: MobileItem; motion: MobileListMotion | undefined }) {
  const [open, setOpen] = useState(false)
  const id = useId()
  const ref = useHighlightOnChange<HTMLLIElement>(item.changed)
  const expandable = !item.to && !item.onOpen && (item.details !== undefined || item.actions !== undefined)
  const row = cn(ROW, item.aside !== undefined && 'pr-1')
  const head = item.to ? (
    <Link to={item.to} className={cn(row, 'w-full hover:bg-hover focus-visible:outline-offset-[-2px]')}>
      <InsideControl>
        <Lines item={item} />
      </InsideControl>
    </Link>
  ) : item.onOpen ? (
    <button type="button" onClick={item.onOpen} aria-haspopup="dialog" className={cn(row, 'w-full hover:bg-hover focus-visible:outline-offset-[-2px]')}>
      <InsideControl>
        <Lines item={item} />
      </InsideControl>
    </button>
  ) : expandable ? (
    <button type="button" aria-expanded={open} aria-controls={open ? id : undefined} onClick={() => setOpen((v) => !v)} className={cn(row, 'w-full hover:bg-hover')}>
      <InsideControl>
        <Lines item={item} open={open} />
      </InsideControl>
    </button>
  ) : (
    <div className={row}>
      <Lines item={item} />
    </div>
  )
  const content = (
    <>
      {item.aside === undefined ? (
        head
      ) : (
        <div className="flex items-center">
          <div className="min-w-0 flex-1">{head}</div>
          <div className="flex shrink-0 items-center pr-(--panel-x)">{item.aside}</div>
        </div>
      )}
      {expandable && (
        <CollapsePanel open={open} id={id}>
          <div className="flex flex-col gap-2 bg-bg px-(--panel-x) py-2.5">
            {item.details && (
              <dl className="grid grid-cols-[auto_minmax(0,1fr)] gap-x-3 gap-y-1 text-sm">
                {item.details.map((d) => (
                  <div key={d.label} className="contents">
                    <dt className="text-ink3">{d.label}</dt>
                    <dd className="min-w-0 break-words text-ink tabular-nums">{d.value}</dd>
                  </div>
                ))}
              </dl>
            )}
            {item.actions && <div className="flex flex-wrap gap-2">{item.actions}</div>}
          </div>
        </CollapsePanel>
      )}
    </>
  )
  return motion ? (
    <motion.Row as="li" ref={ref} rowKey={item.key} fresh={motion.changes.isFresh(item.key)} className={ITEM}>
      {content}
    </motion.Row>
  ) : (
    <li ref={ref} className={ITEM}>
      {content}
    </li>
  )
}
