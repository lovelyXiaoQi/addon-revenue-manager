import { useQueryClient, useSuspenseQuery } from '@tanstack/react-query'
import { Plus } from 'lucide-react'
import { Suspense, useCallback, useState } from 'react'

import { notifyChannelsQuery, notifyKeys, notifySettingsQuery } from '@/api/queries/notify'
import { useQqBot } from '@/api/queries/notify-qq'
import { overviewKeys } from '@/api/queries/overview'
import { TopbarActions } from '@/app/shell/topbar-slots'
import { PageContent } from '@/components/app/page'
import { UrlTabs, UrlTabsList, type UrlTabItem } from '@/components/app/url-tabs'
import { useRememberedParams } from '@/components/app/use-remembered-params'
import { useUserListChanges } from '@/components/motion/list-changes'
import { TabsContent } from '@/components/ui/tabs'
import { Button } from '@/components/ui/button'
import { Skeleton } from '@/components/ui/skeleton'

import { ChannelDialog, DeleteChannelDialog, type ChannelTarget } from './notify-channel-dialog'
import { ChannelsPanel, SetupGuide } from './notify-channels'
import { HistoryPanel } from './notify-history'
import { PendingPanel } from './notify-pending'
import { QqPanel } from './notify-qq'
import { QqAiPanel } from './notify-qq-ai'
import { SettingsPanel } from './notify-settings'

/*
 * 通知设置（要 settings.notify，特权节点，要双因素身份认证），按标签分组（存在地址栏 ?tab=）：
 * - 渠道（飞书群机器人、QQ 机器人）：新建、修改、停用启用、删除、发测试消息；下面是 QQ 机器人（#qq）的配置和状态，
 *   再往下是 QQ 机器人的模糊指令识别（#qq-ai）；
 * - 发送计划：安静时段和每日汇总，排着待发的通知；
 * - 送达记录：最近的通知和各渠道的送达情况，没发出去的可以重发。
 * 类别、渠道种类的名字都用 GET /api/notify/settings 给的。
 */

const TABS: readonly UrlTabItem[] = [
  { value: 'channels', label: '渠道' },
  { value: 'plan', label: '发送计划' },
  { value: 'history', label: '送达记录' },
]

function NotifySkeleton() {
  return (
    <PageContent aria-busy="true" className="max-w-[72rem]">
      <output className="sr-only">正在加载通知设置</output>
      {[0, 1].map((i) => (
        <div key={i} aria-hidden className="rounded-lg border border-line bg-surf">
          <div className="flex items-center justify-between gap-3 border-b border-line px-4 py-3">
            <Skeleton className="h-5 w-24" />
            <Skeleton className="h-7 w-24" />
          </div>
          <div className="flex flex-col gap-2.5 px-4 py-3">
            <Skeleton className="h-4 w-2/3" />
            <Skeleton className="h-4 w-1/2" />
            <Skeleton className="h-4 w-3/5" />
          </div>
        </div>
      ))}
    </PageContent>
  )
}

function NotifyContent() {
  const settings = useSuspenseQuery(notifySettingsQuery()).data
  // 本机记住上次的标签页和条件（地址栏没带时套用）
  const memory = useRememberedParams('notify', ['tab', 'category', 'channel', 'failed', 'review'], [])
  const channels = useSuspenseQuery(notifyChannelsQuery()).data
  const [target, setTarget] = useState<ChannelTarget | null>(null)
  const [deleting, setDeleting] = useState<number | null>(null)
  // 亲手新建的渠道高亮一次，删掉的淡出收起
  const changes = useUserListChanges(channels.map((c) => c.id), { adding: target?.mode === 'create', removing: deleting })
  /** QQ 机器人那一块在等群里确认（状态刷新得更勤）。 */
  const [waitingTarget, setWaitingTarget] = useState(false)
  const qq = useQqBot({ waitingTarget })
  const client = useQueryClient()
  const create = () => setTarget({ mode: 'create' })
  const onSampleSwitch = useCallback(() => {
    void client.invalidateQueries({ queryKey: notifyKeys.all })
    void client.invalidateQueries({ queryKey: overviewKeys.todos() })
  }, [client])

  return (
    <UrlTabs items={TABS}>
      <TopbarActions>
        <Button variant="primary" onClick={create}>
          <Plus aria-hidden />
          新建渠道
        </Button>
      </TopbarActions>
      <div className="flex items-center justify-between gap-2 border-b border-line bg-surf px-(--page-x) shell:px-(--page-x-shell)">
        <UrlTabsList aria-label="通知设置" />
        {memory.custom && (
          <Button variant="link" size="sm" className="shrink-0" onClick={memory.reset}>
            恢复默认
          </Button>
        )}
      </div>
      <PageContent className="max-w-[72rem]">
        <TabsContent value="channels" className="flex flex-col gap-(--page-gap)">
          {channels.length === 0 ? (
            <SetupGuide onCreate={create} />
          ) : (
            <ChannelsPanel
              channels={channels}
              settings={settings}
              qqBot={qq.data}
              onEdit={(channel, focus) => setTarget({ mode: 'edit', channel, focus })}
              onDelete={(channel) => setDeleting(channel.id)}
              changes={changes}
            />
          )}
          <QqPanel
            query={qq}
            channels={channels}
            onWaitingChange={setWaitingTarget}
            onCreateChannel={() => setTarget({ mode: 'create', type: 'qq' })}
            onSampleSwitch={onSampleSwitch}
          />
          <QqAiPanel />
        </TabsContent>
        <TabsContent value="plan" className="flex flex-col gap-(--page-gap)">
          <SettingsPanel settings={settings} className="max-w-[44rem]" />
          <PendingPanel settings={settings} />
        </TabsContent>
        <TabsContent value="history">
          <HistoryPanel settings={settings} channels={channels} />
        </TabsContent>
      </PageContent>

      <ChannelDialog target={target} settings={settings} channels={channels} qqBot={qq.data} onClose={() => setTarget(null)} />
      <DeleteChannelDialog channel={channels.find((c) => c.id === deleting) ?? null} onClose={() => setDeleting(null)} />
    </UrlTabs>
  )
}

/** 通知设置页。 */
export function NotifyPage() {
  return (
    <Suspense fallback={<NotifySkeleton />}>
      <NotifyContent />
    </Suspense>
  )
}
