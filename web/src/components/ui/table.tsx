import { cn } from 'cn'
import { ChevronDown, ChevronsUpDown, ChevronUp } from 'lucide-react'
import { useEffect, useRef } from 'react'
import type * as React from 'react'

/*
 * 数据表：13px、细分隔线（只有横线，不加斑马纹）、数字列右对齐等宽数字。
 * 表格放在面板里，窄屏时在面板内部横向滚动，不撑破页面。
 *
 * density="compact"（高密度列表，全站规范的尺寸，行高取 tokens.css 的密度令牌）：
 * - 行高 32（--table-row-compact），触屏 44（--table-row-touch）；带两行事实的行用 <TableRow detail>，48（--table-row-detail）。
 *   行高是下限，放大字体后可以撑高。单元格 px-2、上下不加 padding，首末列 12。
 * - 表头 32 高、侧栏底色、12/18 的标签。可排序的表头用 TableSortHead（整格是按钮）。
 * - 单位写在表头（「净钻石」「金额（元）」），数字列用 numeric。
 * stickyHeader：长表（约 20 行以上）单独滚动、表头固定（只在 640 以上；手机宽度下跟页面一起滚）。横纵滚动由同一个容器管（max-h-[70dvh] overflow-auto），
 * 外面不要再包一层 overflow-x-auto，否则 sticky 失效。
 * stickyFirst：横向放不下、首列是对象（名称）时固定首列；表改成 border-separate，sticky 的分隔线才不会消失。
 * 选中的行：<TableRow selected>（aria-selected、选中底色，首格左侧 2px 标记，悬停时标记还在）。
 * 首末列的留白取 --panel-x（与面板标题、工具栏对齐）。
 */

/** 横着放不下、右边还有没露出来的列时，给滚动容器标上 data-fade-end（右缘渐隐，看得出还能往右滑）。 */
function useEdgeFade() {
  const ref = useRef<HTMLDivElement>(null)
  useEffect(() => {
    const el = ref.current
    if (!el) return
    const update = () => el.toggleAttribute('data-fade-end', el.scrollWidth - el.clientWidth - el.scrollLeft > 1)
    update()
    el.addEventListener('scroll', update, { passive: true })
    const observer = new ResizeObserver(update)
    observer.observe(el)
    if (el.firstElementChild) observer.observe(el.firstElementChild)
    return () => {
      el.removeEventListener('scroll', update)
      observer.disconnect()
    }
  }, [])
  return ref
}

function Table({
  className,
  density = 'default',
  stickyHeader = false,
  stickyFirst = false,
  ...props
}: React.ComponentProps<'table'> & { density?: 'default' | 'compact'; stickyHeader?: boolean; stickyFirst?: boolean }) {
  const container = useEdgeFade()
  return (
    <div
      ref={container}
      data-slot="table-container"
      // 手机宽度下不另开纵向滚动框（上下滑会卡在表里），表跟页面一起滚，只留横向滚动
      className={cn('relative w-full data-fade-end:[mask-image:linear-gradient(to_right,#000_calc(100%-1.5rem),transparent)]', stickyHeader ? 'overflow-x-auto sm:max-h-[70dvh] sm:overflow-auto' : 'overflow-x-auto')}
    >
      <table
        data-slot="table"
        data-density={density}
        data-sticky={stickyHeader || undefined}
        data-sticky-first={stickyFirst || undefined}
        className={cn('group/table w-full text-sm', stickyFirst ? 'border-separate border-spacing-0' : 'border-collapse', className)}
        {...props}
      />
    </div>
  )
}

function TableHeader({ className, ...props }: React.ComponentProps<'thead'>) {
  return <thead data-slot="table-header" className={className} {...props} />
}

function TableBody({ className, ...props }: React.ComponentProps<'tbody'>) {
  return (
    <tbody
      data-slot="table-body"
      className={cn('[&>tr:last-child>*]:border-b-0', className)}
      {...props}
    />
  )
}

function TableFooter({ className, ...props }: React.ComponentProps<'tfoot'>) {
  return (
    <tfoot
      data-slot="table-footer"
      className={cn(
        'border-t border-line font-medium group-data-[density=compact]/table:border-line2 [&>tr>*]:border-b-0',
        className,
      )}
      {...props}
    />
  )
}

/**
 * detail：这一行有两行事实（名称加不可省略的 ID 之类），compact 时行高 48。
 * selected：选中（批量操作、当前打开的对象）。
 */
function TableRow({
  className,
  detail = false,
  selected,
  ...props
}: React.ComponentProps<'tr'> & { detail?: boolean; selected?: boolean }) {
  return (
    <tr
      data-slot="table-row"
      data-detail={detail || undefined}
      data-selected={selected || undefined}
      aria-selected={selected}
      className={cn(
        'group/row transition-colors duration-100 [tbody>&]:hover:bg-hover data-selected:bg-sel',
        'group-data-[density=compact]/table:h-[var(--table-row-compact)] pointer-coarse:group-data-[density=compact]/table:h-[var(--table-row-touch)]',
        'data-detail:group-data-[density=compact]/table:h-[var(--table-row-detail)]',
        className,
      )}
      {...props}
    />
  )
}

const cellBase = cn(
  'border-b border-line px-2.5 align-middle whitespace-nowrap first:pl-(--panel-x) last:pr-(--panel-x) data-numeric:text-right data-numeric:tabular-nums',
  'group-data-[density=compact]/table:px-2 group-data-[density=compact]/table:py-0 group-data-[density=compact]/table:leading-5',
  'group-data-[density=compact]/table:first:pl-(--panel-x) group-data-[density=compact]/table:last:pr-(--panel-x)',
  // 选中行：首格左侧 2px 标记
  'group-data-selected/row:first:shadow-[inset_2px_0_0_var(--acc)]',
  // 固定首列：不透明的底色跟着行的悬停、选中走，右边一条分隔线，横滑过去的内容从它下面经过时不露出来
  'group-data-sticky-first/table:first:sticky group-data-sticky-first/table:first:left-0 group-data-sticky-first/table:first:z-10',
  'group-data-sticky-first/table:first:border-r group-data-sticky-first/table:first:border-r-line',
  'group-data-sticky-first/table:first:bg-surf group-data-sticky-first/table:group-hover/row:first:bg-hover group-data-sticky-first/table:group-data-selected/row:first:bg-sel',
)

/** 表头单元格：compact 时 32 高、侧栏底色、12 号字；stickyHeader 时固定在滚动容器顶上。 */
const headBase = cn(
  'py-[9px] text-left font-medium text-ink3',
  'group-data-[density=compact]/table:h-8 group-data-[density=compact]/table:bg-side group-data-[density=compact]/table:text-xs/[18px] group-data-[density=compact]/table:text-ink2',
  'group-data-sticky/table:sticky group-data-sticky/table:top-0 group-data-sticky/table:z-20 group-data-sticky/table:bg-side',
  // 固定首列的左上角：压在两个方向的 sticky 上面
  'group-data-sticky-first/table:first:z-30 group-data-sticky-first/table:first:bg-surf group-data-[density=compact]/table:group-data-sticky-first/table:first:bg-side',
)

type CellProps = { numeric?: boolean }

function TableHead({
  className,
  numeric,
  scope = 'col',
  ...props
}: React.ComponentProps<'th'> & CellProps) {
  return (
    <th
      data-slot="table-head"
      data-numeric={numeric || undefined}
      scope={scope}
      className={cn(cellBase, headBase, className)}
      {...props}
    />
  )
}

/**
 * 可以点着排序的表头（排序的规则和状态见 components/app/sort.ts）。整格是一个按钮（Enter、空格都能按）；
 * 按钮的 ::after 盖满整格，整格都能点。当前排序的列带 aria-sort 和 ↑/↓，其余可排序的列显示中性的双向符号、不带 aria-sort。
 * 箭头的位置一直留着（12px），换列时数字不跳位；数字列（numeric）右对齐，箭头在文字左边。
 */
function TableSortHead({
  sorted,
  onSort,
  numeric,
  className,
  children,
  ...props
}: Omit<React.ComponentProps<'th'>, 'onClick'> & CellProps & { sorted: 'asc' | 'desc' | false; onSort: () => void }) {
  const Arrow = sorted === 'asc' ? ChevronUp : sorted === 'desc' ? ChevronDown : ChevronsUpDown
  return (
    <TableHead
      numeric={numeric}
      aria-sort={sorted === 'asc' ? 'ascending' : sorted === 'desc' ? 'descending' : undefined}
      // 触屏上表头按钮的目标高 44（全站界面规范第 2 节）
      className={cn('relative pointer-coarse:group-data-[density=compact]/table:h-11', className)}
      {...props}
    >
      <button
        type="button"
        onClick={onSort}
        className={cn(
          // ::after 盖满整个表头格：整格都能点，表头的留白和别的列一致
          'inline-flex items-center gap-1 font-medium after:absolute after:inset-0 hover:text-ink',
          numeric && 'flex-row-reverse',
          sorted ? 'text-ink' : 'text-inherit',
        )}
      >
        <span>{children}</span>
        <Arrow aria-hidden className={cn('size-3 shrink-0', !sorted && 'opacity-50')} />
      </button>
    </TableHead>
  )
}

/** 行首的名称单元格：语义上是这一行的表头，读屏软件会把它和同行数字一起读出来。 */
function TableRowHeader({ className, ...props }: React.ComponentProps<'th'>) {
  return (
    <th
      data-slot="table-row-header"
      scope="row"
      className={cn(cellBase, 'py-2.5 text-left font-medium text-ink', className)}
      {...props}
    />
  )
}

function TableCell({ className, numeric, ...props }: React.ComponentProps<'td'> & CellProps) {
  return (
    <td
      data-slot="table-cell"
      data-numeric={numeric || undefined}
      className={cn(cellBase, 'py-2.5', className)}
      {...props}
    />
  )
}

function TableCaption({ className, ...props }: React.ComponentProps<'caption'>) {
  return <caption data-slot="table-caption" className={cn('sr-only', className)} {...props} />
}

export {
  Table,
  TableBody,
  TableCaption,
  TableCell,
  TableFooter,
  TableHead,
  TableHeader,
  TableRow,
  TableRowHeader,
  TableSortHead,
}
