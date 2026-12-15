import { useSuspenseQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { CopyIcon } from 'lucide-react'
import { useId, useRef, useState } from 'react'
import type * as React from 'react'
import { Link } from 'react-router'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { useSetSkipSync, useUpdateComponent } from '@/api/queries/components'
import { syncSettingsQuery } from '@/api/queries/sync'
import { useAccess } from '@/app/access'
import { copyText } from '@/components/app/clipboard'
import { MobileList } from '@/components/app/mobile-list'
import { Panel, PanelBody, PanelHeader } from '@/components/app/panel'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Label } from '@/components/ui/label'
import { RadioGroup, RadioGroupItem } from '@/components/ui/radio-group'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { formatDiamonds, formatMinutes } from '@/lib/format'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { DisputedDays } from '@/pages/periods/disputed-days'
import { SyncVanishedDialog } from './sync-vanished-dialog'
import { useVanishedSync, type VanishedTarget } from './use-vanished-sync'
import { defaultVanishedRange } from './vanished-model'
import type { Component, ComponentPlatform } from '@/types/components'
import type { FlowSettings } from '@/types/flow'
import type { NeteaseAccount } from '@/types/system'

import {
  MAX_INTERVAL_MINUTES,
  MIN_INTERVAL_MINUTES,
  componentName,
  intervalText,
  lastSyncText,
  nextSyncText,
  parseInterval,
  platformLabel,
  platformName,
  platformStatus,
  skipText,
  syncCoverageText,
  syncedPlatforms,
} from './component-model'
import { Kv, KvList } from './kv'
import { TabLink } from './tab-link'
import { useComponentAccount } from './use-component-sync'

/** 拉取计划（GET /api/sync/settings，任何完整会话都能读）：间隔、回补、定时拉取开没开。 */
function useSyncSettings(): FlowSettings {
  return useSuspenseQuery(syncSettingsQuery()).data
}

/** 复制作品 ID（页头、各平台都用）。复制不了时文字放在按钮旁边等人自己复制（components/app/clipboard.ts）。 */
export function CopyIdButton({ itemId, label }: { itemId: string; label: string }) {
  const copy = async (anchor: HTMLElement) => {
    if (await copyText(itemId, anchor)) toast.success(`已复制${label}`, { description: itemId })
  }
  return (
    <Button
      variant="ghost"
      size="icon-sm"
      aria-label={`复制${label}`}
      className="size-6 align-middle text-ink3"
      onClick={(event) => void copy(event.currentTarget)}
    >
      <CopyIcon aria-hidden className="size-3.5" />
    </Button>
  )
}

/**
 * 各平台的同一种信息排成几行：两个平台结果一样时只写一行（稿 C「12-07 13:10 · 成功」），不一样时分平台写。
 */
function perPlatform(platforms: readonly ComponentPlatform[], render: (p: ComponentPlatform) => React.ReactNode, key: (p: ComponentPlatform) => string) {
  const first = platforms[0]
  if (!first) return null
  if (platforms.every((p) => key(p) === key(first))) return render(first)
  return (
    <span className="flex flex-col gap-0.5">
      {platforms.map((p) => (
        <span key={p.platform}>
          <span className="mr-1.5 text-ink3">{platformLabel(p.platform)}</span>
          {render(p)}
        </span>
      ))}
    </span>
  )
}

/** 稿 C「拉取设置」：拉取间隔、上次 / 下次拉取、每日回补、拉取内容（去掉了广告收益）。流水标签里用。 */
export function SyncSummaryPanel({ component, className }: { component: Component; className?: string }) {
  const can = useAccess()
  const settings = useSyncSettings()
  const account = useComponentAccount(component)
  const now = liveNowSeconds()
  const synced = syncedPlatforms(component)
  const interval = intervalText(component, settings)
  return (
    <Panel className={className}>
      <PanelHeader title="拉取设置" actions={<TabLink tab="sync">{can('manageItems') ? '修改' : '查看'}</TabLink>} />
      <KvList className="px-(--panel-x) pt-1 pb-1.5">
        <Kv term="拉取间隔">
          {synced.length === 0 ? (
            <span className="text-ink2">{skipText(component) ?? '跳过拉取'}</span>
          ) : (
            <span className="flex flex-wrap items-center gap-2">
              {interval.text}
              <Badge>{interval.following ? '跟随全局默认' : '单独设置'}</Badge>
            </span>
          )}
        </Kv>
        {synced.length > 0 && (
          <>
            <Kv term="上次拉取" className="tabular-nums">
              {perPlatform(
                synced,
                (p) => {
                  const last = lastSyncText(p.sync)
                  return <span className={cn(last.tone === 'bad' && 'text-bad')}>{last.text}</span>
                },
                (p) => lastSyncText(p.sync).text,
              )}
            </Kv>
            <Kv term="下次拉取" className="tabular-nums">
              {perPlatform(
                synced,
                (p) => nextSyncText(p, settings, now, account),
                (p) => nextSyncText(p, settings, now, account),
              )}
            </Kv>
          </>
        )}
      </KvList>
    </Panel>
  )
}

/** 这个平台拉不拉流水（免费作品、前置模组设成跳过）。改的时候先按新值显示，失败了写出原因。 */
function SkipToggle({ component, platform }: { component: Component; platform: ComponentPlatform }) {
  const [error, setError] = useState<string | null>(null)
  const name = `${componentName(component)} ${platformName(platform.platform)}`
  const set = useSetSkipSync(component.id, { onError: (e) => setError(errorMessage(e, '修改失败')) })
  const skip = set.isPending && set.variables ? set.variables.skip : platform.skip_sync
  return (
    <div className="flex flex-col items-end gap-1">
      <ToggleGroup
        size="sm"
        aria-label={`${platformName(platform.platform)}拉不拉流水`}
        value={skip ? 'skip' : 'sync'}
        disabled={set.isPending}
        aria-busy={set.isPending || undefined}
        onValueChange={(value) => {
          const next = value === 'skip'
          if (next === platform.skip_sync) return
          setError(null)
          set.mutate(
            { platform: platform.platform, skip: next },
            {
              onSuccess: () =>
                next
                  ? toast.success(`${name}已设为跳过拉取`)
                  : toast.success(`${name}已恢复拉取`),
            },
          )
        }}
      >
        <ToggleGroupItem value="sync">拉取流水</ToggleGroupItem>
        <ToggleGroupItem value="skip">跳过拉取</ToggleGroupItem>
      </ToggleGroup>
      {error && (
        <p role="alert" className="text-xs text-bad">
          {error}
        </p>
      )}
    </div>
  )
}

/**
 * 各平台的拉取：每个平台一行——作品 ID（这个平台自己的，可复制）、上架状态、拉不拉流水、上次拉取（失败带对方的原话）、
 * 下次拉取、已拉全到、起拉日（上架下限：这一天之前不要求拉全）、售价、上架时间（网易的原文，只作显示）。手机宽度下每个平台
 * 一张卡片（状态、上次和下次拉取，点开看其余的）；表格放不下时在面板里横着滚，平台一列固定。已经从网易作品列表消失的平台（定时拉取不再拉它）有「补拉…」，要 sync.manage。
 */
function PlatformTable({ component, settings, account }: { component: Component; settings: FlowSettings; account: NeteaseAccount | undefined }) {
  const can = useAccess()
  const now = liveNowSeconds()
  const multi = component.platforms.length > 1
  const vanished = useVanishedSync()
  const [pulling, setPulling] = useState<VanishedTarget | null>(null)
  const pullVanished = (p: ComponentPlatform) =>
    p.missing_since !== null &&
    setPulling({ componentId: component.id, name: componentName(component), platform: p.platform, ...defaultVanishedRange(p.missing_since) })
  const canPull = (p: ComponentPlatform) => p.missing_since !== null && !p.skip_sync && can('runSync')
  const coverageCell = (p: ComponentPlatform) => {
    const coverage = syncCoverageText(p.sync, now)
    if (p.skip_sync) return '—'
    if (!p.sync || p.sync.recent_disputed_days === 0) return coverage.text
    return (
      <span className="inline-flex flex-wrap items-baseline gap-x-2">
        <span>{coverage.text}</span>
        <DisputedDays componentId={component.id} platform={p.platform} days={p.sync.recent_disputed_days} />
      </span>
    )
  }
  return (
    <>
      <div className="max-sm:hidden">
        <Table density="compact" stickyFirst>
          <TableCaption>各平台的拉取</TableCaption>
          <TableHeader>
            <TableRow>
              <TableHead>平台</TableHead>
              <TableHead>作品 ID</TableHead>
              <TableHead>状态</TableHead>
              <TableHead>拉取</TableHead>
              <TableHead>上次拉取</TableHead>
              <TableHead>代号</TableHead>
              <TableHead>下次拉取</TableHead>
              <TableHead>已拉全到</TableHead>
              <TableHead>起拉日</TableHead>
              <TableHead numeric>售价（钻石）</TableHead>
              <TableHead>上架时间</TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {component.platforms.map((p) => {
              const status = platformStatus(p)
              const last = lastSyncText(p.sync)
              const coverage = syncCoverageText(p.sync, now)
              return (
                <TableRow key={p.platform} detail={last.error !== '' || p.missing_since !== null}>
                  <TableRowHeader>
                    <span className="flex items-center gap-1.5">
                      <Badge>{platformLabel(p.platform)}</Badge>
                      <span className="hidden sm:inline">{platformName(p.platform)}</span>
                    </span>
                  </TableRowHeader>
                  <TableCell>
                    <span className="inline-flex items-center gap-1.5">
                      <span className="tabular-nums select-all">{p.item_id}</span>
                      <CopyIdButton itemId={p.item_id} label={`${platformName(p.platform)}的作品 ID`} />
                      {multi && p.item_id === component.item_id && <Badge>主 ID</Badge>}
                    </span>
                  </TableCell>
                  <TableCell>
                    <StatusTag tone={status.tone}>{status.label}</StatusTag>
                    {p.missing_since !== null && (
                      <span className="block text-xs text-ink3 tabular-nums">
                        <Stamp at={p.missing_since} now={now} /> 起
                      </span>
                    )}
                    {canPull(p) && (
                      <Button size="xs" className="mt-1" onClick={() => pullVanished(p)}>
                        补拉…
                      </Button>
                    )}
                  </TableCell>
                  <TableCell>{can('manageItems') ? <SkipToggle component={component} platform={p} /> : <span className="text-ink2">{p.skip_sync ? '跳过' : '拉取'}</span>}</TableCell>
                  <TableCell className="tabular-nums">
                    {p.skip_sync ? (
                      <span className="text-ink3">—</span>
                    ) : (
                      <>
                        <span className={cn(last.tone === 'bad' && 'text-bad')}>{last.text}</span>
                        {/* 拉取的原话可能带着「；接着拉到今天：原因」，整句换行显示，不截断 */}
                        {last.error && <span className="block w-64 text-xs break-words whitespace-normal text-bad">{last.error}</span>}
                      </>
                    )}
                  </TableCell>
                  <TableCell className="font-mono text-xs text-ink3">{p.sync?.last_error_code || '—'}</TableCell>
                  <TableCell className="text-ink2 tabular-nums">{p.skip_sync ? '—' : nextSyncText(p, settings, now, account)}</TableCell>
                  <TableCell className={cn('tabular-nums', coverage.tone === 'warn' ? 'text-warn' : 'text-ink2')}>{coverageCell(p)}</TableCell>
                  <TableCell className="text-ink2 tabular-nums">{p.listed_from || '—'}</TableCell>
                  <TableCell numeric>{p.price_type === 'free' ? <StatusTag status="free" /> : formatDiamonds(p.price)}</TableCell>
                  <TableCell className="text-ink2 tabular-nums">{p.online_time || '—'}</TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      </div>
      <MobileList
        label="各平台的拉取"
        items={component.platforms.map((p) => {
          const status = platformStatus(p)
          const last = lastSyncText(p.sync)
          return {
            key: p.platform,
            title: (
              <span className="inline-flex items-center gap-1.5">
                <Badge>{platformLabel(p.platform)}</Badge>
                {platformName(p.platform)}
              </span>
            ),
            value: <StatusTag tone={status.tone}>{status.label}</StatusTag>,
            meta: p.skip_sync ? (
              <span>跳过</span>
            ) : (
              <>
                <span className={cn('tabular-nums', last.tone === 'bad' && 'text-bad')}>{`上次 ${last.text}`}</span>
                <span className="tabular-nums">{`下次 ${nextSyncText(p, settings, now, account)}`}</span>
              </>
            ),
            details: [
              {
                label: '作品 ID',
                value: (
                  <span className="inline-flex items-center gap-1.5">
                    <span className="tabular-nums select-all">{p.item_id}</span>
                    <CopyIdButton itemId={p.item_id} label={`${platformName(p.platform)}的作品 ID`} />
                    {multi && p.item_id === component.item_id && <Badge>主 ID</Badge>}
                  </span>
                ),
              },
              {
                label: '拉取',
                value: can('manageItems') ? <SkipToggle component={component} platform={p} /> : p.skip_sync ? '跳过' : '拉取',
              },
              ...(last.error ? [{ label: '原因', value: <span className="text-bad">{last.error}</span> }] : []),
              { label: '代号', value: <span className="font-mono text-xs">{p.sync?.last_error_code || '—'}</span> },
              { label: '已拉全到', value: coverageCell(p) },
              { label: '起拉日', value: p.listed_from || '—' },
              { label: '售价（钻石）', value: p.price_type === 'free' ? <StatusTag status="free" /> : formatDiamonds(p.price) },
              { label: '上架时间', value: p.online_time || '—' },
            ],
            actions: canPull(p) ? (
              <Button size="sm" onClick={() => pullVanished(p)}>
                补拉…
              </Button>
            ) : undefined,
          }
        })}
      />
      <SyncVanishedDialog target={pulling} sync={vanished} onClose={() => setPulling(null)} />
    </>
  )
}

function IntervalForm({ component, settings }: { component: Component; settings: FlowSettings }) {
  const initial = component.sync_interval_minutes
  const [mode, setMode] = useState<'default' | 'custom'>(initial === null ? 'default' : 'custom')
  const [text, setText] = useState(initial === null ? '' : String(initial))
  const [error, setError] = useState<string | null>(null)
  const input = useRef<HTMLInputElement>(null)
  const ids = { group: useId(), followed: useId(), custom: useId(), hint: useId(), error: useId() }
  const save = useUpdateComponent(component.id, {
    onError: (e) => {
      setError(isApiError(e) && e.code === 'bad_interval' ? e.message : errorMessage(e, '保存失败'))
      input.current?.focus()
    },
  })
  const parsed = parseInterval(text)
  const target = mode === 'default' ? null : parsed.ok ? parsed.minutes : undefined
  const dirty = target !== initial

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (save.isPending) return
    if (mode === 'custom' && !parsed.ok) {
      setError(parsed.error)
      input.current?.focus()
      return
    }
    if (!dirty || target === undefined) return
    setError(null)
    save.mutate(
      { sync_interval_minutes: target },
      {
        onSuccess: () =>
          toast.success(
            target === null
              ? `已改为跟随全局默认（每 ${formatMinutes(settings.default_interval_minutes)}）`
              : `已改为每 ${formatMinutes(target)}拉取一次`,
            { description: componentName(component) },
          ),
      },
    )
  }

  return (
    <form noValidate onSubmit={submit} className="flex flex-col gap-3">
      <span id={ids.group} className="sr-only">
        拉取间隔
      </span>
      <RadioGroup
        aria-labelledby={ids.group}
        value={mode}
        onValueChange={(value) => {
          if (value !== 'default' && value !== 'custom') return
          setMode(value)
          setError(null)
        }}
        className="gap-2.5"
      >
        <div className="flex items-center gap-2">
          <RadioGroupItem id={ids.followed} value="default" />
          <Label htmlFor={ids.followed} className="font-normal">
            跟随全局默认
            <span className="text-ink3">（现在每 {formatMinutes(settings.default_interval_minutes)}）</span>
          </Label>
        </div>
        <div className="flex flex-wrap items-center gap-2">
          <RadioGroupItem id={ids.custom} value="custom" />
          <Label htmlFor={ids.custom} className="font-normal">
            单独设置
          </Label>
          <span className="flex items-center gap-1.5 text-sm text-ink2">
            每
            <Input
              ref={input}
              value={text}
              inputMode="numeric"
              autoComplete="off"
              readOnly={save.isPending}
              aria-label="单独设置的拉取间隔（分钟）"
              min={MIN_INTERVAL_MINUTES}
              max={MAX_INTERVAL_MINUTES}
              aria-invalid={error ? true : undefined}
              aria-describedby={error ? `${ids.error} ${ids.hint}` : ids.hint}
              onFocus={() => setMode('custom')}
              onChange={(event) => {
                setText(event.target.value)
                setMode('custom')
                setError(null)
              }}
              className="h-[30px] w-20 text-right tabular-nums"
            />
            分钟
            {mode === 'custom' && parsed.ok && parsed.minutes >= 60 && (
              <span className="text-ink3 tabular-nums">= {formatMinutes(parsed.minutes)}</span>
            )}
          </span>
        </div>
      </RadioGroup>
      {error && (
        <p id={ids.error} role="alert" className="text-xs text-bad">
          {error}
        </p>
      )}
      <div>
        <Button type="submit" size="sm" variant="primary" loading={save.isPending} disabled={!dirty}>
          保存间隔
        </Button>
      </div>
    </form>
  )
}

/** 「拉取」标签：各平台一行（作品 ID、拉不拉流水、上次与下次、拉全到哪天）；拉取间隔。共用的规则在拉取计划。 */
export function SyncTab({ component }: { component: Component }) {
  const can = useAccess()
  const settings = useSyncSettings()
  const account = useComponentAccount(component)
  const interval = intervalText(component, settings)
  return (
    <div className="flex flex-wrap items-start gap-(--page-gap)">
      <Panel className="min-w-0 flex-[3_1_460px]">
        <PanelHeader title="各平台的拉取" />
        <PlatformTable component={component} settings={settings} account={account} />
      </Panel>
      <div className="flex min-w-0 flex-[2_1_300px] flex-col gap-(--page-gap)">
        <Panel>
          <PanelHeader
            title="拉取间隔"
            actions={
              can('sync') && (
                <Link to="/system/sync" className="text-link text-sm">
                  拉取计划
                </Link>
              )
            }
          />
          <PanelBody className="py-3.5">
            {can('manageItems') ? (
              <IntervalForm component={component} settings={settings} />
            ) : (
              <p className="flex flex-wrap items-center gap-2 text-sm">
                {interval.text}
                <Badge>{interval.following ? '跟随全局默认' : '单独设置'}</Badge>
              </p>
            )}
            {!settings.enabled && (
              <p className="mt-3">
                <StatusTag status="disabled">定时拉取已停用</StatusTag>
              </p>
            )}
          </PanelBody>
        </Panel>
      </div>
    </div>
  )
}
