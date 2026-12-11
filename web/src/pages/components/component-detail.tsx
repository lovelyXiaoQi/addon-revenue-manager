import { cn } from 'cn'
import { Suspense, useEffect, useRef } from 'react'

import { useComponent } from '@/api/queries/components'
import { useAccess } from '@/app/access'
import { useDocumentTitle } from '@/app/shell/document-title'
import { StateLine } from '@/components/app/empty-state'
import { PageContent, PageHeader } from '@/components/app/page'
import { Panel, PanelHeader } from '@/components/app/panel'
import { StatusTag } from '@/components/app/status-tag'
import { UrlTabs, UrlTabsList, type UrlTabItem } from '@/components/app/url-tabs'
import { Badge } from '@/components/ui/badge'
import { TabsContent } from '@/components/ui/tabs'
import { WorkPanel } from '@/pages/works/work-panel'
import { ReviewPanel } from '@/pages/works/work-review'
import type { Component } from '@/types/components'

import { DETAIL_TABS, componentName, headerStatuses, listingTags, platformName, pullablePlatforms } from './component-model'
import { PanelSkeleton } from './component-skeletons'
import { EditComponentDialog } from './edit-dialog'
import { FlowTab } from './flow-tab'
import { SharesTab } from './shares-tab'
import { SyncNotice, SyncNowButton } from './sync-now'
import { CopyIdButton, SyncTab } from './sync-tab'
import { useComponentAccount, useComponentSync } from './use-component-sync'

/** 稿 C 的标签页，选中的存在地址栏 ?tab=。「发布」是二期：有 works.operate 时是各手机版上架项的作品操作，否则一段说明。 */
const TABS: readonly UrlTabItem[] = DETAIL_TABS.map((t) =>
  t.value === 'release'
    ? {
        value: t.value,
        label: (
          <>
            {t.label}
            <Badge>二期</Badge>
          </>
        ),
      }
    : t,
)

/**
 * 稿 C 的页头：名称（没有名字时是作品 ID）、上架状态、编辑 / 立即拉取、网易账号 · 负责人 · 平台 · 作品 ID、
 * 立即拉取之后的那一行（正在后台拉取、账号不可用）、标签条。
 */
function DetailHeader({ component, focusTitle }: { component: Component; focusTitle: boolean }) {
  const can = useAccess()
  const title = useRef<HTMLSpanElement>(null)
  const email = useComponentAccount(component)?.email_masked
  const statuses = headerStatuses(component)
  const tags = listingTags(component)
  const pullable = pullablePlatforms(component).length > 0
  // 没有 sync.manage 时它不发请求（不问后台任务），只是不显示按钮
  const sync = useComponentSync(component)

  // 窄屏从列表点进来：列表已经不在了，焦点交给标题
  useEffect(() => {
    if (focusTitle) title.current?.focus()
  }, [focusTitle])

  return (
    <PageHeader
      className="gap-3"
      title={
        <span ref={title} tabIndex={-1} className={cn('outline-none', !component.name && 'tabular-nums')}>
          {componentName(component)}
        </span>
      }
      after={
        <>
          {tags.includes('unlisted') && <StatusTag status="unlisted" />}
          {statuses.map((s) => (
            <StatusTag key={s.label} tone={s.tone}>
              {s.label}
            </StatusTag>
          ))}
          {tags.includes('free') && <StatusTag status="free" />}
        </>
      }
      actions={
        (can('manageItems') || (can('runSync') && pullable)) && (
          <>
            {can('manageItems') && <EditComponentDialog component={component} />}
            {can('runSync') && pullable && <SyncNowButton sync={sync} />}
          </>
        )
      }
      meta={
        <>
          <span>
            网易账号{' '}
            <span className="text-ink">
              {component.account_label}
              {email && ` · ${email}`}
            </span>
          </span>
          <span>
            负责人{' '}
            {component.owner_member_name ? (
              <span className="text-ink">{component.owner_member_name}</span>
            ) : (
              <span className="text-ink3">未指定</span>
            )}
          </span>
          <span>
            平台 <span className="text-ink">{component.platforms.map((p) => platformName(p.platform)).join('、')}</span>
          </span>
          <span className="inline-flex items-center gap-1">
            作品 ID <span className="text-ink tabular-nums">{component.item_id}</span>
            <CopyIdButton itemId={component.item_id} label="作品 ID" />
          </span>
        </>
      }
      tabs={<UrlTabsList aria-label="组件内容" />}
    >
      {component.notes && (
        <p className="-mt-1 text-sm text-ink2">
          备注 <span className="text-ink">{component.notes}</span>
        </p>
      )}
      {can('runSync') && <SyncNotice component={component} sync={sync} />}
    </PageHeader>
  )
}

/**
 * 「发布」（二期）：有 works.operate 的人在这里对每个手机版上架项做作品操作（面板里带审核那一块）；电脑版、没有作品操作权限的人
 * 每个上架项一块「审核」（只看，意见原文只给组件的负责人；刷新要 works.operate）。上架项编号取组件的 platforms[].listing_id。
 */
function ReleaseTab({ component }: { component: Component }) {
  const can = useAccess()
  const operate = can('operateWorks')
  const panels = component.platforms.filter((p) => !operate || p.platform !== 'pe')
  if (component.platforms.length > 0) {
    return (
      <div className="flex flex-col gap-(--page-gap)">
        {operate &&
          component.platforms
            .filter((p) => p.platform === 'pe')
            .map((p) => <WorkPanel key={p.item_id} listingId={p.listing_id} title="作品操作 · 手机版" />)}
        {panels.map((p) => (
          <ReviewPanel key={p.item_id} listingId={p.listing_id} title={`审核 · ${p.platform === 'pe' ? '手机版' : '电脑版'}`} />
        ))}
      </div>
    )
  }
  return (
    <Panel>
      <PanelHeader title="发布" />
      <StateLine>
        <span className="inline-flex items-center gap-2">
          发布单尚未开放
          <Badge>二期</Badge>
        </span>
      </StateLine>
    </Panel>
  )
}

/** 一个组件的详情（稿 C 的右栏）。标签页的内容只在选中时渲染、各自取数据。 */
export function ComponentDetail({ id, focusTitle }: { id: number; focusTitle: boolean }) {
  const component = useComponent(id)
  useDocumentTitle(`${componentName(component)} · 组件`)
  return (
    <UrlTabs items={TABS}>
      <DetailHeader component={component} focusTitle={focusTitle} />
      <PageContent>
        <TabsContent value="flow">
          <FlowTab component={component} />
        </TabsContent>
        <TabsContent value="shares">
          <Suspense
            fallback={
              <div className="flex flex-wrap items-start gap-5">
                <PanelSkeleton rows={3} className="flex-[1_1_340px]" />
                <PanelSkeleton rows={4} className="flex-[1_1_340px]" />
              </div>
            }
          >
            <SharesTab component={component} />
          </Suspense>
        </TabsContent>
        <TabsContent value="sync">
          <Suspense fallback={<PanelSkeleton rows={6} />}>
            <SyncTab component={component} />
          </Suspense>
        </TabsContent>
        <TabsContent value="release">
          <ReleaseTab component={component} />
        </TabsContent>
      </PageContent>
    </UrlTabs>
  )
}
