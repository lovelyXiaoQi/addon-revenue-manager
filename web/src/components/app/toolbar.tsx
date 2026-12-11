import { cn } from 'cn'
import type * as React from 'react'

/**
 * 面板里表格上方的筛选栏（全站界面规范第 2 节）：左边是期间、账号、平台、状态和搜索，右边（end）是计数、「恢复默认」、导出（「清除筛选」只在无匹配的空状态里，见 mobile-filters.tsx）。
 * 窄屏时折行。语义是一个具名的分组（fieldset + 只给读屏的 legend），不是复合的 toolbar 控件：
 * 里面的控件照常用 Tab 走，不自造方向键。
 *
 *   <Toolbar label="筛选流水" end={<><span>12 个组件</span><Button variant="link" size="sm">恢复默认</Button></>}>
 *     <Select …/><ToggleGroup …/>
 *   </Toolbar>
 */
export function Toolbar({
  label,
  end,
  className,
  children,
  ...props
}: React.ComponentProps<'fieldset'> & { label: string; end?: React.ReactNode }) {
  return (
    <fieldset
      className={cn('m-0 flex min-w-0 flex-wrap items-center gap-2 border-0 border-b border-line px-(--panel-x) py-2', className)}
      {...props}
    >
      <legend className="sr-only">{label}</legend>
      {children}
      {end && <div className="ml-auto flex flex-wrap items-center gap-2 text-xs text-ink3">{end}</div>}
    </fieldset>
  )
}
