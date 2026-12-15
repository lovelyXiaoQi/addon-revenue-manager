import { cn } from 'cn'
import { useEffect, useId, useRef, useTransition } from 'react'
import type * as React from 'react'
import { Link, useSearchParams } from 'react-router'

import { NARROW_QUERY } from '@/components/app/breakpoints'
import { StateLine } from '@/components/app/empty-state'
import { ResponsiveFilters } from '@/components/app/mobile-filters'
import { useRememberedParams } from '@/components/app/use-remembered-params'
import { SearchBox } from '@/components/app/search-box'
import { SortButton } from '@/components/app/sort-head'
import { StatusTag } from '@/components/app/status-tag'
import { useTableSort } from '@/components/app/use-table-sort'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { formatDiamonds } from '@/lib/format'
import type { Component } from '@/types/components'

import { useMediaQuery } from './use-media-query'

import {
  accountsOf,
  componentName,
  isFiltering,
  listColumns,
  listCount,
  listHints,
  listSortValue,
  matchesFilter,
  hiddenUnlisted,
  needsShares,
  platformLabel,
  readListFilter,
  skipText,
  sortForList,
  writeListFilter,
  type FlowRange,
  type ListFilter,
} from './component-model'

type ComponentListProps = {
  components: readonly Component[]
  /** 每个组件在 range 里的净钻石（列表右侧的数字）；看不到流水的账号为 null。 */
  net: ReadonlyMap<number, number> | null
  /** net 里有全部组件；false 时（只看自己的）不在 net 里的组件是看不到，而不是 0。 */
  netComplete: boolean
  /** 数字对应的时间范围（稿 C「右侧数字是本结算期净钻石」）。 */
  range: FlowRange
  selectedId: number | null
  /** 宽屏（列表和详情并排）。 */
  wide: boolean
  /** 窄屏从详情回到列表时，把焦点放回刚才打开的那一项。 */
  restoreFocusId: number | null
  onFocusRestored: () => void
}

/** 列表里的一行（稿 C 的 .li）：名称、平台标签、要紧的提示；账号 · 负责人、本期净钻石（或「免费，不拉流水」）。 */
function ListItem({
  component: c,
  selected,
  search,
  net,
  netComplete,
  range,
  onKeyDown,
}: {
  component: Component
  selected: boolean
  search: string
  net: ReadonlyMap<number, number> | null
  netComplete: boolean
  range: FlowRange
  onKeyDown: (event: React.KeyboardEvent<HTMLAnchorElement>) => void
}) {
  const hints = listHints(c)
  const skip = skipText(c)
  const value = net?.get(c.id)
  const hidden = net !== null && value === undefined && !netComplete
  return (
    <li>
      <Link
        to={{ pathname: `/components/${c.id}`, search }}
        data-component-id={c.id}
        aria-current={selected ? 'page' : undefined}
        onKeyDown={onKeyDown}
        className={cn(
          'flex flex-col gap-[3px] border-b border-line px-(--panel-x) py-2.5 text-ink transition-colors duration-(--dur-quick) focus-visible:outline-offset-[-2px]',
          selected ? 'bg-sel' : 'hover:bg-hover',
        )}
      >
        <span className="flex flex-wrap items-center gap-1.5">
          <span className={cn('min-w-0 truncate font-medium', !c.name && 'tabular-nums')}>{componentName(c)}</span>
          {c.platforms.map((p) => (
            <Badge key={p.platform}>{platformLabel(p.platform)}</Badge>
          ))}
          {hints.length > 0 && (
            <span className="ml-auto flex flex-wrap justify-end gap-1">
              {hints.map((h) => (
                <StatusTag key={h.label} tone={h.tone}>
                  {h.label}
                </StatusTag>
              ))}
            </span>
          )}
        </span>
        <span className="flex justify-between gap-2 text-xs text-ink2">
          <span className="min-w-0 truncate">
            {c.account_label} ·{' '}
            {c.owner_member_name ?? <span className="text-ink3">未指定负责人</span>}
          </span>
          {skip ? (
            <span className="shrink-0">{skip}</span>
          ) : hidden ? (
            <span className="shrink-0 text-ink3" title="与你无关的组件，看不到它的流水">
              <span aria-hidden>—</span>
              <span className="sr-only">看不到它的流水</span>
            </span>
          ) : (
            net && (
              <span className="shrink-0 tabular-nums">
                <span className="sr-only">{range.label}净钻石 </span>
                {formatDiamonds(value ?? 0)}
              </span>
            )
          )}
        </span>
      </Link>
    </li>
  )
}

/**
 * 稿 C 的左栏：组件列表。搜索（名称、任何一个平台的作品 ID）、按网易账号筛选、只看没设分成比例的，
 * 条件都存在地址栏（?q=、?account=、?filter=unshared）。选中的组件由地址决定（/components/:id）。
 * 键盘：Tab 进到列表后，↑ ↓ 在各项之间移动，Home / End 到头尾，Enter（或空格）打开。
 */
export function ComponentList({
  components,
  net,
  netComplete,
  range,
  selectedId,
  wide,
  restoreFocusId,
  onFocusRestored,
}: ComponentListProps) {
  const [params, setParams] = useSearchParams()
  const [, startTransition] = useTransition()
  const headingId = useId()
  const list = useRef<HTMLUListElement>(null)
  const filter = readListFilter(params)
  const filtering = isFiltering(filter)
  // 默认净钻石从多到少、全部跳过拉取的在最后（sortForList）；点上面那一行的「组件」「净钻石」按那一项（地址栏 sort，打开组件时带着）
  const sort = useTableSort('sort', listColumns(net !== null))
  const shown = sort.apply(
    sortForList(
      components.filter((c) => matchesFilter(c, filter)),
      net,
    ),
    (c, key) => listSortValue(c, key, net, netComplete),
    (c) => c.id,
  )
  const accounts = accountsOf(components)
  const unshared = components.filter(needsShares).length
  const unlisted = components.filter((c) => c.never_listed).length
  const count = listCount(components, filter)
  const hidden = hiddenUnlisted(components, filter)
  const selectedHidden = selectedId !== null && !shown.some((c) => c.id === selectedId)
  const selectedComponent = components.find((c) => c.id === selectedId)
  // 点列表换组件时带上当前的筛选、标签页和时间范围
  const search = params.toString() ? `?${params.toString()}` : ''

  const update = (next: Partial<ListFilter>) =>
    startTransition(() =>
      setParams((prev) => writeListFilter(prev, { ...readListFilter(prev), ...next }), {
        replace: true,
        preventScrollReset: true,
      }),
    )

  // 宽屏：选中的那一项在列表外面时（例如从总览、命令面板直接打开）滚到看得见的地方
  useEffect(() => {
    if (!wide || selectedId === null) return
    list.current?.querySelector(`a[data-component-id="${selectedId}"]`)?.scrollIntoView({ block: 'nearest' })
  }, [wide, selectedId])

  // 窄屏从详情回到列表：焦点回到刚才打开的那一项
  useEffect(() => {
    if (restoreFocusId === null) return
    const link = list.current?.querySelector<HTMLAnchorElement>(`a[data-component-id="${restoreFocusId}"]`)
    link?.focus()
    onFocusRestored()
  }, [restoreFocusId, onFocusRestored])

  const moveFocus = (event: React.KeyboardEvent<HTMLAnchorElement>) => {
    const links = [...(list.current?.querySelectorAll<HTMLAnchorElement>('a[data-component-id]') ?? [])]
    const index = links.indexOf(event.currentTarget)
    let target: number
    switch (event.key) {
      case 'ArrowDown':
        target = index + 1
        break
      case 'ArrowUp':
        target = index - 1
        break
      case 'Home':
        target = 0
        break
      case 'End':
        target = links.length - 1
        break
      case ' ':
        event.preventDefault()
        event.currentTarget.click()
        return
      default:
        return
    }
    event.preventDefault()
    links[Math.min(Math.max(target, 0), links.length - 1)]?.focus()
  }

  const clear = () => update({ q: '', account: null, unshared: false, unlisted: false })
  const narrow = useMediaQuery(NARROW_QUERY)
  // 本机记住上次的排序、账号、未设分成、未上架（搜索词不记，「恢复默认」时一并去掉）
  const memory = useRememberedParams('components', ['sort', 'account', 'filter', 'unlisted'], ['q'])
  // 未设分成、未上架两个切换：宽屏在标题旁边，手机上在「筛选」弹层里
  const toggles = (
    <>
      {(unshared > 0 || filter.unshared) && (
        <Button
          size="sm"
          variant={filter.unshared ? 'primary' : 'default'}
          aria-pressed={filter.unshared}
          onClick={() => update({ unshared: !filter.unshared })}
        >
          未设分成
          <span className="tabular-nums">{unshared}</span>
        </Button>
      )}
      {(unlisted > 0 || filter.unlisted) && (
        <Button size="sm" variant={filter.unlisted ? 'primary' : 'default'} aria-pressed={filter.unlisted} onClick={() => update({ unlisted: !filter.unlisted })}>
          未上架
          <span className="tabular-nums">{unlisted}</span>
        </Button>
      )}
    </>
  )

  return (
    <section aria-labelledby={headingId} className="flex flex-col split:h-full">
      <div className="flex flex-col gap-2.5 border-b border-line px-(--panel-x) pt-3.5 pb-3">
        <div className="flex min-h-7 flex-wrap items-center justify-between gap-2">
          <div className="flex items-center gap-2">
            <h2 id={headingId} className="text-md font-semibold text-ink">
              组件
            </h2>
            <Badge className="tabular-nums">{filtering ? `${count.shown} / ${count.total}` : count.total}</Badge>
          </div>
          <span className="flex flex-wrap items-center gap-1.5">
            {!narrow && toggles}
            {memory.custom && (
              <Button variant="link" size="sm" onClick={memory.reset}>
                恢复默认
              </Button>
            )}
          </span>
        </div>
        <SearchBox value={filter.q} onChange={(q) => update({ q })} label="搜索组件" className="sm:w-full sm:flex-none" />
        {/* 账号、未设分成、未上架：手机上收进「筛选」弹层（搜索留在外面） */}
        <ResponsiveFilters
          keys={['account', 'filter', 'unlisted']}
          count={[filter.account !== null, filter.unshared, filter.unlisted].filter(Boolean).length}
          chips={[
            ...(filter.account !== null ? [{ label: accounts.find((x) => x.id === filter.account)?.label ?? `账号 ${filter.account}`, keys: ['account'] }] : []),
            ...(filter.unshared ? [{ label: '未设分成', keys: ['filter'] }] : []),
            ...(filter.unlisted ? [{ label: '未上架', keys: ['unlisted'] }] : []),
          ]}
        >
          {narrow && <span className="flex flex-wrap items-center gap-1.5">{toggles}</span>}
          {accounts.length > 1 && (
            <ToggleGroup
              size="sm"
              aria-label="按网易账号筛选"
              value={filter.account === null ? 'all' : String(filter.account)}
              onValueChange={(value) => update({ account: value === 'all' ? null : Number(value) })}
            >
              <ToggleGroupItem value="all">全部</ToggleGroupItem>
              {accounts.map((a) => (
                <ToggleGroupItem key={a.id} value={String(a.id)}>
                  {a.label}
                </ToggleGroupItem>
              ))}
            </ToggleGroup>
          )}
        </ResponsiveFilters>
      </div>

      {selectedHidden && selectedComponent && (
        <p className="flex flex-wrap items-center gap-x-2 border-b border-line bg-bg px-(--panel-x) py-2 text-xs text-ink2">
          「{componentName(selectedComponent)}」不在筛选结果中
          <button type="button" onClick={clear} className="text-link">
            清除筛选
          </button>
        </p>
      )}

      {hidden > 0 && filter.q.trim() !== '' && (
        <p className="flex flex-wrap items-center gap-2 border-b border-line px-(--panel-x) py-2 text-xs text-ink2">
          <StatusTag status="unlisted">
            未上架 · <span className="tabular-nums">{hidden}</span> 项匹配
          </StatusTag>
          <button type="button" onClick={() => update({ unlisted: true })} className="text-link">
            显示
          </button>
        </p>
      )}

      {shown.length === 0 ? (
        <StateLine
          action={
            filtering ? (
              <Button size="sm" onClick={clear}>
                清除筛选
              </Button>
            ) : undefined
          }
        >
          {filtering ? '无匹配组件' : '没有组件'}
        </StateLine>
      ) : (
        <>
        {/* 列头（能点着排序）：右边的数字是哪一段时间的净钻石；只看自己的人只有与自己有关的组件有数字 */}
        <div className="flex items-center justify-between gap-2 border-b border-line bg-side px-(--panel-x) py-1 text-xs text-ink2">
          <SortButton by={sort} col="name">
            组件
          </SortButton>
          {net && (
            <SortButton by={sort} col="net" numeric className="tabular-nums">
              {`净钻石 · ${range.label}${netComplete ? '' : ' · 与你有关的'}`}
            </SortButton>
          )}
        </div>
        {/*
          * 宽屏时列表自己滚（overflow-y-auto）。relative 让它成为里面绝对定位元素（各项的 sr-only 读屏文字）的包含块：
          * 不然它们的包含块是外面 sticky 的那一栏，列表的 overflow 裁不到它们，它们照列表没滚时的位置把整个文档撑高
          * （项一多、窗口一矮，页面底下就多出一大段空白还能滚）。
          */}
        <ul ref={list} aria-labelledby={headingId} className="relative flex flex-col split:min-h-0 split:flex-1 split:overflow-y-auto">
          {shown.map((c) => (
            <ListItem
              key={c.id}
              component={c}
              selected={c.id === selectedId}
              search={search}
              net={net}
              netComplete={netComplete}
              range={range}
              onKeyDown={moveFocus}
            />
          ))}
        </ul>
        </>
      )}

    </section>
  )
}
