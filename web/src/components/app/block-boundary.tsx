import { useQueryErrorResetBoundary } from '@tanstack/react-query'
import { Component } from 'react'
import type * as React from 'react'

import { Button } from '@/components/ui/button'

import { StateLine } from './empty-state'
import { failureCode, failureText } from './failure'
import { Panel } from './panel'
import { Stat } from './stat-strip'

/**
 * 一块读不出来时那一行（全站界面规范第 5 节「出错」）：红字「读取××失败（代号）」加「重试」，放在这一块原来放内容的地方，
 * 标题照常；别的块不受影响。useQuery 的块直接用它（onRetry 是 refetch），useSuspenseQuery 的块用下面的 BlockBoundary。
 */
export function BlockError({
  what,
  error,
  onRetry,
  retrying = false,
  className,
}: {
  what: string
  error: unknown
  onRetry: () => void
  retrying?: boolean
  className?: string
}) {
  return (
    <StateLine
      kind="error"
      className={className}
      action={
        <Button size="sm" onClick={onRetry} loading={retrying}>
          重试
        </Button>
      }
    >
      {failureText(what, error)}
    </StateLine>
  )
}

/** 统计条的一格读不出来：数值「—」，下面一行「读取失败（代号）」和重试。 */
function StatError({ label, error, onRetry }: { label: string; error: unknown; onRetry: () => void }) {
  const code = failureCode(error)
  return (
    <Stat
      label={label}
      value="—"
      note={
        <span role="alert" className="flex flex-wrap items-center gap-x-2">
          <span className="text-bad">{`读取失败${code ? `（${code}）` : ''}`}</span>
          <button type="button" onClick={onRetry} className="text-link">
            重试
          </button>
        </span>
      }
    />
  )
}

type Look = {
  /** 这一块是什么（「读取××失败」里的××；统计格的名称）。 */
  what: string
  /** line：一行出错（默认）；stat：统计条的一格；none：什么都不画（可有可无的小字）。 */
  as?: 'line' | 'stat' | 'none'
  /** 出错那一行上面的标题（标题本身也在出错的这部分里时，例如 <PanelHeader>）。 */
  header?: React.ReactNode
  /** 出错时自己套一个面板（这一块本身就是一整个面板时）。 */
  panel?: boolean
}

type BoundaryProps = Look & { children: React.ReactNode; onReset: () => void }
type BoundaryState = { error: unknown; failed: boolean }

class Boundary extends Component<BoundaryProps, BoundaryState> {
  override state: BoundaryState = { error: null, failed: false }

  static getDerivedStateFromError(error: unknown): BoundaryState {
    return { error, failed: true }
  }

  retry = () => {
    // 先清掉查询的出错状态，再重画：里面的 useSuspenseQuery 会重新去取
    this.props.onReset()
    this.setState({ error: null, failed: false })
  }

  override render() {
    const { what, as = 'line', header, panel = false, children } = this.props
    const { error, failed } = this.state
    if (!failed) return children
    if (as === 'none') return null
    if (as === 'stat') return <StatError label={what} error={error} onRetry={this.retry} />
    const line = (
      <>
        {header}
        <BlockError what={what} error={error} onRetry={this.retry} />
      </>
    )
    return panel ? <Panel>{line}</Panel> : line
  }
}

/**
 * 一块出错只坏这一块：包住一块里用 useSuspenseQuery 取数（或者自己会出错）的部分。第一次取数失败时，原地换成
 * 「读取××失败（代号）」加重试（as 换成统计格的样子、或者不画），别的块照常；点重试只重取这一块。
 * 已经有数据、后台刷新失败的照旧只弹提示（app/query-client.ts）。整页都靠它的数据（详情页的主体）不要用它包，交给路由的错误边界。
 *
 *   <Panel>
 *     <PanelHeader title="成员结余" />
 *     <BlockBoundary what="结余">
 *       <Suspense fallback={<Skeleton />}><BalanceTable /></Suspense>
 *     </BlockBoundary>
 *   </Panel>
 */
export function BlockBoundary(props: Look & { children: React.ReactNode }) {
  const { reset } = useQueryErrorResetBoundary()
  return <Boundary {...props} onReset={reset} />
}
