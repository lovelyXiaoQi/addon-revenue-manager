import { keepPreviousData, useQuery } from '@tanstack/react-query'
import { useListingFlags } from '@/pages/components/use-listing-flags'
import { useId, useState } from 'react'
import type * as React from 'react'

import { componentFlowsQuery } from '@/api/queries/flow'
import { ResponsiveFilters } from '@/components/app/mobile-filters'
import { useRememberedParams } from '@/components/app/use-remembered-params'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import type { Day } from '@/types/common'

import {
  RANGE_PRESETS,
  accountOptions,
  checkRange,
  componentOptions,
  type FlowFilter,
  type FlowFilterChange,
  type PlatformChoice,
  type RangePreset,
} from './flow-model'

type RangeChoice = RangePreset | 'custom'

/** 自定义范围：两个日期框和「查看」。按「查看」（或回车）才换，免得输到一半就去查。 */
function CustomRange({
  from: initialFrom,
  to: initialTo,
  today,
  onApply,
}: {
  from: Day
  to: Day
  today: Day
  onApply: (range: { from: Day; to: Day }) => void
}) {
  const [from, setFrom] = useState(initialFrom)
  const [to, setTo] = useState(initialTo)
  const [error, setError] = useState<string | null>(null)
  const fromId = useId()
  const toId = useId()
  const errorId = useId()

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    const problem = checkRange(from, to)
    setError(problem)
    if (!problem) onApply({ from, to })
  }

  return (
    <form noValidate onSubmit={submit} className="flex flex-col gap-1.5">
      <div className="flex flex-wrap items-center gap-2">
        <label htmlFor={fromId} className="sr-only">
          开始日期
        </label>
        <Input
          id={fromId}
          type="date"
          value={from}
          max={today}
          onChange={(event) => {
            setFrom(event.target.value)
            setError(null)
          }}
          aria-invalid={error ? true : undefined}
          aria-describedby={error ? errorId : undefined}
          className="h-[30px] w-[9.5rem] tabular-nums"
        />
        <span aria-hidden className="text-sm text-ink3">
          至
        </span>
        <label htmlFor={toId} className="sr-only">
          结束日期
        </label>
        <Input
          id={toId}
          type="date"
          value={to}
          max={today}
          onChange={(event) => {
            setTo(event.target.value)
            setError(null)
          }}
          aria-invalid={error ? true : undefined}
          aria-describedby={error ? errorId : undefined}
          className="h-[30px] w-[9.5rem] tabular-nums"
        />
        <Button type="submit" size="sm">
          查看
        </Button>
      </div>
      {error && (
        <p id={errorId} role="alert" className="text-xs text-bad">
          {error}
        </p>
      )}
    </form>
  )
}

type FlowToolbarProps = {
  filter: FlowFilter
  today: Day
  onChange: (change: FlowFilterChange) => void
}

/**
 * 筛选：时间（快捷范围或自定义）、网易账号、组件、平台。都存在地址栏，刷新、分享链接都还在。
 * 下拉里的账号和组件取自这段时间的「按组件流水」（与下面的表是同一份数据，只看自己的人只有与自己有关的组件）。
 */
export function FlowToolbar({ filter, today, onChange }: FlowToolbarProps) {
  const flows = useQuery({
    ...componentFlowsQuery({ from: filter.range.from, to: filter.range.to }),
    placeholderData: keepPreviousData,
  })
  const data = flows.data ?? []
  const accounts = accountOptions(data)
  const flags = useListingFlags()
  const components = componentOptions(data, filter.account).filter((c) => !flags.unlisted.has(c.id) || c.id === filter.component)
  const [customOpen, setCustomOpen] = useState(false)
  // 本机记住上次的时间范围、账号、组件、平台、排序（搜索词不记，「恢复默认」时一并去掉）
  const memory = useRememberedParams('flow', ['range', 'from', 'to', 'account', 'component', 'platform', 'sort'], ['q'])
  const accountLabelId = useId()
  const componentLabelId = useId()

  const custom = filter.range.preset === null
  const rangeChoice: RangeChoice = customOpen || custom ? 'custom' : (filter.range.preset ?? 'custom')
  // 平台按钮：选中的账号、组件里没有这个平台时不能点（已经选中的除外，好让人点回别的）
  const scoped = data.filter(
    (f) => (filter.account === null || f.account_id === filter.account) && (filter.component === null || f.component_id === filter.component),
  )
  const has = (p: 'pe' | 'pc') => scoped.some((f) => f.platforms.some((x) => x.platform === p))

  const pickRange = (next: RangeChoice) => {
    if (next === 'custom') {
      setCustomOpen(true)
      return
    }
    setCustomOpen(false)
    onChange({ range: next })
  }

  return (
    <section aria-label="筛选流水" className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-x-3 gap-y-2">
        <span className="text-sm text-ink2">时间</span>
        <ToggleGroup aria-label="时间范围" size="sm" value={rangeChoice} onValueChange={pickRange}>
          {RANGE_PRESETS.map((p) => (
            <ToggleGroupItem key={p.value} value={p.value}>
              {p.label}
            </ToggleGroupItem>
          ))}
          <ToggleGroupItem value="custom">自定义</ToggleGroupItem>
        </ToggleGroup>
        <span className="text-sm text-ink2 tabular-nums">
          {filter.range.label}
          <span className="text-ink3"> · {filter.range.span} · {filter.range.days} 天</span>
        </span>
        {memory.custom && (
          <Button variant="link" size="sm" className="ml-auto" onClick={memory.reset}>
            恢复默认
          </Button>
        )}
      </div>

      {(customOpen || custom) && (
        <CustomRange
          key={`${filter.range.from}_${filter.range.to}`}
          from={filter.range.from}
          to={filter.range.to}
          today={today}
          onApply={(range) => {
            setCustomOpen(false)
            onChange({ range })
          }}
        />
      )}

      {/* 账号、组件、平台：手机上收进「筛选」弹层（时间范围留在外面） */}
      <ResponsiveFilters
        keys={['account', 'component', 'platform']}
        count={[filter.account !== null, filter.component !== null, filter.platform !== 'all'].filter(Boolean).length}
        chips={[
          ...(filter.account !== null ? [{ label: accounts.find((a) => a.id === filter.account)?.label ?? `账号 ${filter.account}`, keys: ['account', 'component'] }] : []),
          ...(filter.component !== null ? [{ label: components.find((c) => c.id === filter.component)?.label ?? `组件 ${filter.component}`, keys: ['component'] }] : []),
          ...(filter.platform !== 'all' ? [{ label: filter.platform === 'pe' ? '手机版' : '电脑版', keys: ['platform'] }] : []),
        ]}
      >
        <div className="flex flex-wrap items-center gap-x-5 gap-y-2.5">
          {/* 第一次加载时先占着位置（禁用），数据到了只有一个账号再收起，免得下拉跳来跳去 */}
          {(flows.isPending || accounts.length > 1) && (
            <div className="flex items-center gap-2">
              <span id={accountLabelId} className="text-sm text-ink2">
                网易账号
              </span>
              <Select<number | 'all'>
                value={filter.account ?? 'all'}
                disabled={data.length === 0}
                onValueChange={(next) => {
                  if (next === null) return
                  const account = next === 'all' ? null : next
                  // 换了账号，原来选的组件不在这个账号下就一并清掉
                  const keep = account === null || data.some((f) => f.component_id === filter.component && f.account_id === account)
                  onChange({ account, ...(keep ? {} : { component: null }) })
                }}
              >
                <SelectTrigger aria-labelledby={accountLabelId} className="h-[30px] w-32">
                  <SelectValue>
                    {(value: number | 'all') =>
                      value === 'all' ? '全部账号' : (accounts.find((a) => a.id === value)?.label ?? `账号 ${value}`)
                    }
                  </SelectValue>
                </SelectTrigger>
                <SelectContent>
                  <SelectItem value="all">全部账号</SelectItem>
                  {accounts.map((a) => (
                    <SelectItem key={a.id} value={a.id}>
                      {a.label}
                    </SelectItem>
                  ))}
                </SelectContent>
              </Select>
            </div>
          )}
          <div className="flex items-center gap-2">
            <span id={componentLabelId} className="text-sm text-ink2">
              组件
            </span>
            <Select<number | 'all'>
              value={filter.component ?? 'all'}
              disabled={data.length === 0}
              onValueChange={(next) => next !== null && onChange({ component: next === 'all' ? null : next })}
            >
              <SelectTrigger aria-labelledby={componentLabelId} className="h-[30px] w-48">
                <SelectValue>
                  {(value: number | 'all') =>
                    value === 'all'
                      ? '全部组件'
                      : (components.find((c) => c.id === value)?.label ??
                        data.find((f) => f.component_id === value)?.name ??
                        `组件 ${value}`)
                  }
                </SelectValue>
              </SelectTrigger>
              <SelectContent>
                <SelectItem value="all">全部组件</SelectItem>
                {components.map((c) => (
                  <SelectItem key={c.id} value={c.id}>
                    {c.label}
                    {filter.account === null && accounts.length > 1 && <span className="ml-2 text-ink3">{c.account_label}</span>}
                  </SelectItem>
                ))}
              </SelectContent>
            </Select>
          </div>
          <div className="flex items-center gap-2">
            <span className="text-sm text-ink2">平台</span>
            <ToggleGroup<PlatformChoice>
              aria-label="平台"
              size="sm"
              value={filter.platform}
              onValueChange={(platform) => onChange({ platform })}
            >
              <ToggleGroupItem value="all">合计</ToggleGroupItem>
              <ToggleGroupItem value="pe" disabled={!has('pe') && filter.platform !== 'pe'}>
                手机版
              </ToggleGroupItem>
              <ToggleGroupItem value="pc" disabled={!has('pc') && filter.platform !== 'pc'}>
                电脑版
              </ToggleGroupItem>
            </ToggleGroup>
          </div>
        </div>
      </ResponsiveFilters>
    </section>
  )
}
