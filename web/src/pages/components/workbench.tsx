import { useQueryErrorResetBoundary, useSuspenseQueries } from '@tanstack/react-query'
import { cn } from 'cn'
import { Component as ErrorBoundaryBase, Suspense, useCallback, useMemo, useState } from 'react'
import type { ReactNode } from 'react'
import { Link, useParams, useSearchParams } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { componentsQuery, useComponents } from '@/api/queries/components'
import { componentFlowsQuery } from '@/api/queries/flow'
import { useAccess } from '@/app/access'
import { EmptyState } from '@/components/app/empty-state'
import { IconAlert, IconCompass, IconComponents } from '@/components/app/icons'
import { PageContent } from '@/components/app/page'
import { Button, ButtonLink } from '@/components/ui/button'
import { dayOf } from '@/lib/bjtime'
import type { Component } from '@/types/components'

import { ComponentDetail } from './component-detail'
import { ComponentList } from './component-list'
import { defaultFlowRange, needsShares, readListFilter, type FlowRange } from './component-model'
import { DetailSkeleton, WorkbenchSkeleton } from './component-skeletons'
import { SPLIT_QUERY, useMediaQuery } from './use-media-query'

/*
 * 组件工作台（稿 C 的内容区，不搬它的图标栏）：左边组件列表，右边选中组件的详情。
 * /components 和 /components/:id 两个路由用的是同一个组件（见 components-page.tsx），所以在列表里换组件时
 * 列表不会重新挂载：滚动位置、键盘焦点、搜索框都留着；只有详情按 id 重新挂载。
 * 1100px 以下分成两步：/components 只有列表，/components/:id 只有详情（顶栏的「← 组件」回到列表）。
 */

/** 地址里的选择：没选、选了某个 id、编号不合法。 */
type Selection = { kind: 'none' } | { kind: 'id'; id: number } | { kind: 'invalid' }

function parseSelection(param: string | undefined): Selection {
  if (param === undefined) return { kind: 'none' }
  const id = Number(param)
  return Number.isSafeInteger(id) && id > 0 && String(id) === param ? { kind: 'id', id } : { kind: 'invalid' }
}

const selectionKey = (s: Selection) => (s.kind === 'id' ? `id:${s.id}` : s.kind)

/** 一个组件都还没发现：先去登录网易账号。 */
function NothingDiscovered() {
  const can = useAccess()
  return (
    <PageContent>
      <div className="rounded-lg border border-line bg-surf">
        <EmptyState
          icon={<IconComponents className="size-[18px]" />}
          title="没有组件"
          action={
            can('accounts') && (
              <ButtonLink variant="primary" render={<Link to="/system/accounts" />}>
                网易账号
              </ButtonLink>
            )
          }
        />
      </div>
    </PageContent>
  )
}

/** 宽屏没选组件时右边的样子：「未选择组件」，有未设分成的给一个只看它们的入口。 */
function NoSelection({ components }: { components: readonly Component[] }) {
  const [params] = useSearchParams()
  const filtering = readListFilter(params).unshared
  const unshared = components.filter(needsShares).length
  return (
    <PageContent>
      <div className="rounded-lg border border-line bg-surf">
        <EmptyState
          icon={<IconComponents className="size-[18px]" />}
          title="未选择组件"
          action={
            unshared > 0 &&
            !filtering && <ButtonLink render={<Link to="?filter=unshared" />}>未设分成 {unshared}</ButtonLink>
          }
        />
      </div>
    </PageContent>
  )
}

/** 地址里的编号对不上任何组件。 */
function ComponentNotFound() {
  return (
    <PageContent>
      <div className="rounded-lg border border-line bg-surf">
        <EmptyState
          icon={<IconCompass className="size-[18px]" />}
          title="组件不存在"
          action={<ButtonLink render={<Link to="/components" />}>返回组件列表</ButtonLink>}
        />
      </div>
    </PageContent>
  )
}

/** 详情没能加载出来（不是 404、403）：服务端的说明和错误代号、重试；列表照常可用。 */
function DetailError({ error, onRetry }: { error: unknown; onRetry: () => void }) {
  return (
    <PageContent>
      <div className="rounded-lg border border-line bg-surf">
        <EmptyState
          icon={<IconAlert className="size-[18px] text-bad" />}
          title={
            <span role="alert">
              {errorMessage(error, '组件加载失败')}
              {isApiError(error) && <code className="ml-2 font-mono text-xs font-normal text-ink3">{error.code || `HTTP ${error.status}`}</code>}
            </span>
          }
          action={<Button onClick={onRetry}>重试</Button>}
        />
      </div>
    </PageContent>
  )
}

type BoundaryProps = { children: ReactNode; onReset: () => void }
type BoundaryState = { error: unknown }

/** 接住详情里的错误：404 显示「找不到」，403 交给路由的错误边界（无权访问），其余就地给出重试。 */
class DetailBoundary extends ErrorBoundaryBase<BoundaryProps, BoundaryState> {
  override state: BoundaryState = { error: null }

  static getDerivedStateFromError(error: unknown): BoundaryState {
    return { error }
  }

  override render() {
    const { error } = this.state
    if (error === null) return this.props.children
    if (isApiError(error) && error.status === 404) return <ComponentNotFound />
    if (isApiError(error) && error.status === 403) throw error
    return (
      <DetailError
        error={error}
        onRetry={() => {
          this.props.onReset()
          this.setState({ error: null })
        }}
      />
    )
  }
}

function DetailErrorBoundary({ children }: { children: ReactNode }) {
  const { reset } = useQueryErrorResetBoundary()
  return <DetailBoundary onReset={reset}>{children}</DetailBoundary>
}

type WorkbenchProps = {
  components: readonly Component[]
  net: ReadonlyMap<number, number> | null
  /** net 里有全部组件（能看全部流水）；只看自己的账号只有与自己有关的组件，其余的数字显示「—」。 */
  netComplete: boolean
  range: FlowRange
  selection: Selection
}

function Workbench({ components, net, netComplete, range, selection }: WorkbenchProps) {
  const wide = useMediaQuery(SPLIT_QUERY)
  const selected = selection.kind !== 'none'

  // 窄屏两步之间的焦点：从列表打开详情 → 焦点给详情的标题；回到列表 → 焦点回到刚才打开的那一项
  const [previous, setPrevious] = useState(selection)
  const [focusTitle, setFocusTitle] = useState(false)
  const [restoreFocusId, setRestoreFocusId] = useState<number | null>(null)
  if (selectionKey(previous) !== selectionKey(selection)) {
    setPrevious(selection)
    setFocusTitle(!wide && previous.kind === 'none' && selection.kind !== 'none')
    setRestoreFocusId(!wide && selection.kind === 'none' && previous.kind === 'id' ? previous.id : null)
  }
  const onFocusRestored = useCallback(() => setRestoreFocusId(null), [])

  if (components.length === 0) return <NothingDiscovered />

  return (
    <div className="split:flex split:items-start">
      <div
        className={cn(
          'p-(--page-x) shell:p-(--page-x-shell) split:sticky split:top-14 split:h-[calc(100dvh-3.5rem)] split:w-[300px] split:shrink-0 split:p-0',
          selected && 'hidden split:block',
        )}
      >
        <div className="overflow-hidden rounded-lg border border-line bg-surf split:h-full split:rounded-none split:border-0 split:border-r">
          <ComponentList
            components={components}
            net={net}
            netComplete={netComplete}
            range={range}
            selectedId={selection.kind === 'id' ? selection.id : null}
            wide={wide}
            restoreFocusId={restoreFocusId}
            onFocusRestored={onFocusRestored}
          />
        </div>
      </div>
      <div className={cn('min-w-0 flex-1', !selected && 'hidden split:block')}>
        {selection.kind === 'none' && <NoSelection components={components} />}
        {selection.kind === 'invalid' && <ComponentNotFound />}
        {selection.kind === 'id' && (
          <DetailErrorBoundary key={selection.id}>
            <Suspense fallback={<DetailSkeleton />}>
              <ComponentDetail id={selection.id} focusTitle={focusTitle} />
            </Suspense>
          </DetailErrorBoundary>
        )}
      </div>
    </div>
  )
}

/**
 * 能看流水的账号：列表右侧带上最近一个已结束结算期的净钻石（与总览同一份数据），两份数据一起取。
 * 只看自己的账号拿到的流水只有与自己有关的组件，别的组件不显示数字。
 */
function WithNumbers({ selection }: { selection: Selection }) {
  const can = useAccess()
  const range = defaultFlowRange(dayOf(liveNowSeconds()))
  const [components, flows] = useSuspenseQueries({
    queries: [componentsQuery(), componentFlowsQuery({ from: range.from, to: range.to })],
  })
  const net = useMemo(() => new Map(flows.data.map((f) => [f.component_id, f.totals.net_diamonds])), [flows.data])
  return (
    <Workbench components={components.data} net={net} netComplete={can('incomeAll')} range={range} selection={selection} />
  )
}

/** 看不到流水的账号（只有 items.view）：列表不带数字。 */
function WithoutNumbers({ selection }: { selection: Selection }) {
  const components = useComponents()
  return (
    <Workbench
      components={components}
      net={null}
      netComplete={false}
      range={defaultFlowRange(dayOf(liveNowSeconds()))}
      selection={selection}
    />
  )
}

/** 组件工作台：/components（没选）和 /components/:componentId（选中一个）共用。 */
export function ComponentsWorkbench() {
  const can = useAccess()
  const { componentId } = useParams()
  const selection = parseSelection(componentId)
  return (
    <Suspense fallback={<WorkbenchSkeleton selected={selection.kind !== 'none'} />}>
      {can('flow') ? <WithNumbers selection={selection} /> : <WithoutNumbers selection={selection} />}
    </Suspense>
  )
}
