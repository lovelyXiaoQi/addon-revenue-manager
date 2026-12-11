import { cn } from 'cn'
import { createContext, use, useId } from 'react'
import type * as React from 'react'

/*
 * 面板：白底、1px 细线、6px 圆角，不加阴影（稿 A 的 .pn）。
 *
 *   <Panel>
 *     <PanelHeader title="待处理" actions={<span>4 项</span>} />
 *     <PanelBody>…</PanelBody>
 *   </Panel>
 *
 * Panel 是一个 <section>，用 aria-labelledby 指向 PanelHeader 里的标题，所以每个 Panel 都要有 PanelHeader。
 * 表格直接放在 Panel 里（不要再包 PanelBody），表格自己的首尾列留 16px。
 */

const TitleIdContext = createContext<string | undefined>(undefined)

function Panel({ className, children, ...props }: React.ComponentProps<'section'>) {
  const titleId = useId()
  return (
    <TitleIdContext value={titleId}>
      <section
        data-slot="panel"
        aria-labelledby={titleId}
        className={cn('min-w-0 rounded-lg border border-line bg-surf', className)}
        {...props}
      >
        {children}
      </section>
    </TitleIdContext>
  )
}

type PanelHeaderProps = Omit<React.ComponentProps<'div'>, 'title'> & {
  /** 面板标题（h2）。 */
  title: React.ReactNode
  /**
   * 紧跟标题的小字，与标题基线对齐。只放数据事实：期间、个数、截至时间（「截至 12-07 13:10」「12 个组件」），
   * 不放解释和教程。
   */
  description?: React.ReactNode
  /** 右侧：链接、按钮、计数。 */
  actions?: React.ReactNode
  /** 标题的级别，默认 h2（14 半粗）；面板套在有 h2 的区块里时用 3（13 中粗）。 */
  level?: 2 | 3
}

function PanelHeader({ title, description, actions, level = 2, className, ...props }: PanelHeaderProps) {
  const titleId = use(TitleIdContext)
  const Heading = level === 2 ? 'h2' : 'h3'
  return (
    <div
      data-slot="panel-header"
      className={cn(
        'flex min-h-11 flex-wrap items-center justify-between gap-x-3 gap-y-1.5 border-b border-line px-(--panel-x) py-2',
        className,
      )}
      {...props}
    >
      <div className="flex min-w-0 flex-wrap items-baseline gap-x-2.5 gap-y-0.5">
        <Heading id={titleId} className={level === 2 ? 'text-base font-semibold text-ink' : 'text-sm font-medium text-ink'}>
          {title}
        </Heading>
        {description && <span className="text-xs text-ink3 tabular-nums">{description}</span>}
      </div>
      {actions && <div className="flex flex-wrap items-center gap-1.5 text-xs text-ink3">{actions}</div>}
    </div>
  )
}

/** 面板正文，默认四周 --panel-x（12）；列表、图表各自的留白用 className 调。 */
function PanelBody({ className, ...props }: React.ComponentProps<'div'>) {
  return <div data-slot="panel-body" className={cn('p-(--panel-x)', className)} {...props} />
}

/** 面板底部一行：合计、作用于整块的操作（稿 C「合计 100% · 调整比例」）。不放说明段落。 */
function PanelFooter({ className, ...props }: React.ComponentProps<'div'>) {
  return (
    <div
      data-slot="panel-footer"
      className={cn('border-t border-line px-(--panel-x) py-2 text-xs text-ink3', className)}
      {...props}
    />
  )
}

export { Panel, PanelBody, PanelFooter, PanelHeader }
