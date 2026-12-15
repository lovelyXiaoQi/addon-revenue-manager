import { cn } from 'cn'

export type RowLook = { className?: string; detail?: boolean; selected?: boolean }

/** 表格一行的属性和样式（TableRow 用它；亲手增删要动效的行用 components/motion/list 的 <AnimatedRow as="tr" {...tableRowProps(…)}>，和 TableRow 一个样）。 */
export function tableRowProps({ className, detail = false, selected }: RowLook) {
  return {
    'data-slot': 'table-row',
    'data-detail': detail || undefined,
    'data-selected': selected || undefined,
    'aria-selected': selected,
    className: cn(
      'group/row transition-colors duration-(--dur-quick) [tbody>&]:hover:bg-hover data-selected:bg-sel',
      'group-data-[density=compact]/table:h-[var(--table-row-compact)] pointer-coarse:group-data-[density=compact]/table:h-[var(--table-row-touch)]',
      'data-detail:group-data-[density=compact]/table:h-[var(--table-row-detail)]',
      className,
    ),
  }
}
