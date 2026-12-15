import { Ellipsis } from 'lucide-react'
import { useState } from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { useTestNotifyChannel, useUpdateNotifyChannel } from '@/api/queries/notify'
import { StateLine } from '@/components/app/empty-state'
import { IconAlert } from '@/components/app/icons'
import { Panel, PanelHeader } from '@/components/app/panel'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { AnimatedRow, AnimatedRows } from '@/components/motion/list'
import type { UserListChanges } from '@/components/motion/list-changes'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuSeparator, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import type { UnixSeconds } from '@/types/common'
import type { NotifyChannel, NotifySettings, QqBot } from '@/types/notify'

import { Fact, Facts } from './accounts-parts'
import { QQ_CHANNEL, categoriesText, channelHealth, channelTypeLabel, testOutcome, type TestOutcome } from './notify-model'
import { targetTag } from './notify-qq-model'

/** 一个渠道都没有时：一句加一个按钮。 */
export function SetupGuide({ onCreate }: { onCreate: () => void }) {
  return (
    <Panel>
      <PanelHeader title="通知渠道" />
      <StateLine
        action={
          <Button size="sm" variant="primary" onClick={onCreate}>
            新建渠道
          </Button>
        }
      >
        没有通知渠道
      </StateLine>
    </Panel>
  )
}

/**
 * 测试消息的结果：成功一个徽标；失败是代号、服务端给的原因（一行），过一会儿再试可能就好了的标上「可重试」。
 * QQ 渠道：这次没有真发的（仅被动回复、授权未查到、主动发送暂停中、退避中）用中性的标签，不算失败；
 * 真发了的失败在标签上写短说法（腾讯拒绝、网络错误……）。
 */
function TestResult({ note, onDismiss }: { note: TestOutcome; onDismiss: () => void }) {
  if (note.passive) {
    return (
      <output className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
        <span className="text-ink3">测试消息</span>
        <StatusTag tone="neutral">{note.label}</StatusTag>
        {note.retryable && <StatusTag tone="neutral">可重试</StatusTag>}
        <button type="button" onClick={onDismiss} className="text-link text-sm">
          关闭
        </button>
      </output>
    )
  }
  return (
    <output className="flex flex-wrap items-center gap-x-2 gap-y-1 text-sm">
      <span className="text-ink3">测试消息</span>
      <StatusTag tone={note.ok ? 'ok' : 'bad'}>{note.ok ? '已送达' : (note.label ?? '失败')}</StatusTag>
      {note.code && <code className="font-mono text-xs text-ink3">{note.code}</code>}
      {!note.ok && note.retryable && <StatusTag tone="neutral">可重试</StatusTag>}
      {note.text && <span className="min-w-0 break-words text-ink2">{note.text}</span>}
      <button type="button" onClick={onDismiss} className="text-link text-sm">
        关闭
      </button>
    </output>
  )
}

type RowProps = {
  channel: NotifyChannel
  settings: NotifySettings
  /** QQ 渠道那一行用：目标群、存着和待核的条数。 */
  qqBot: QqBot | undefined
  now: UnixSeconds
  onEdit: (channel: NotifyChannel, focus?: 'webhook') => void
  onDelete: (channel: NotifyChannel) => void
  /** 刚亲手新建的：进场高亮一次。 */
  fresh: boolean
}

/** QQ 渠道没有地址和密钥：换成目标群和存着、待核的条数（详情在下面 QQ 机器人那一块）。 */
function QqFacts({ bot }: { bot: QqBot | undefined }) {
  if (!bot) return null
  const target = targetTag(bot.target.state)
  return (
    <>
      <Fact term="目标群">
        <span className="flex flex-wrap items-center gap-2">
          <StatusTag tone={target.tone}>{target.label}</StatusTag>
          {bot.target.group_tail && <span className="font-mono text-xs text-ink2">…{bot.target.group_tail}</span>}
        </span>
      </Fact>
      <Fact term="存着 / 待核" className="tabular-nums">
        {bot.held} / <span className={bot.review > 0 ? 'text-warn' : undefined}>{bot.review}</span>
        <a href="#qq" className="text-link ml-2 text-sm">
          QQ 机器人
        </a>
      </Fact>
    </>
  )
}

function ChannelRow({ channel: c, settings, qqBot, now, onEdit, onDelete, fresh }: RowProps) {
  const [note, setNote] = useState<TestOutcome | null>(null)
  const health = channelHealth(c)
  const test = useTestNotifyChannel({
    onError: (error) => setNote({ ok: false, code: isApiError(error) ? error.code : '', text: errorMessage(error, ''), retryable: false }),
  })
  const toggle = useUpdateNotifyChannel()

  const runTest = () => {
    setNote(null)
    test.mutate(c.id, {
      onSuccess: (result) => {
        const outcome = testOutcome(result, c.type)
        setNote(outcome)
        if (result.ok) toast.success(`「${c.name}」测试消息已送达`)
        else if (outcome.passive) toast(`「${c.name}」${outcome.label}`)
        else toast.error(`「${c.name}」测试消息失败`, { description: outcome.label === '失败' ? result.code : outcome.label })
      },
    })
  }

  const setActive = (active: boolean) =>
    toggle.mutate(
      { id: c.id, patch: { is_active: active } },
      {
        onSuccess: () => {
          toggle.reset()
          toast.success(active ? `已启用「${c.name}」` : `已停用「${c.name}」`)
        },
      },
    )

  return (
    <AnimatedRow as="li" rowKey={c.id} fresh={fresh} className="flex flex-col gap-2 border-b border-line px-(--panel-x) py-3 last:border-b-0">
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="flex min-w-0 flex-wrap items-center gap-2">
          <span className="font-medium text-ink">{c.name}</span>
          <Badge>{channelTypeLabel(c.type, settings.channel_types)}</Badge>
          <StatusTag tone={health.tone}>{health.label}</StatusTag>
        </span>
        <span className="flex flex-wrap items-center gap-1.5">
          <Button size="sm" loading={test.isPending} disabled={test.isPending} onClick={runTest}>
            {test.isPending ? '正在发…' : '发测试消息'}
          </Button>
          <Button size="sm" onClick={() => onEdit(c)}>
            编辑
          </Button>
          <DropdownMenu>
            <DropdownMenuTrigger render={<Button size="icon-sm" aria-label={`「${c.name}」的更多操作`} />}>
              <Ellipsis aria-hidden />
            </DropdownMenuTrigger>
            <DropdownMenuContent align="end">
              {c.is_active ? (
                <DropdownMenuItem disabled={toggle.isPending} onClick={() => setActive(false)}>
                  停用
                </DropdownMenuItem>
              ) : (
                <DropdownMenuItem disabled={toggle.isPending} onClick={() => setActive(true)}>
                  启用
                </DropdownMenuItem>
              )}
              <DropdownMenuSeparator />
              <DropdownMenuItem className="text-bad" onClick={() => onDelete(c)}>
                删除…
              </DropdownMenuItem>
            </DropdownMenuContent>
          </DropdownMenu>
        </span>
      </div>

      {c.config_error && (
        <div role="alert" className="flex flex-wrap items-start justify-between gap-2 rounded-md bg-badbg px-3 py-2 text-sm text-bad">
          <span className="flex min-w-0 gap-2">
            <IconAlert className="mt-0.5 size-3.5 shrink-0" />
            <span className="min-w-0 break-words">
              <span className="font-medium">配置无效：</span>
              {c.config_error}
            </span>
          </span>
          <Button size="xs" onClick={() => onEdit(c, 'webhook')}>
            重新填地址
          </Button>
        </div>
      )}

      <Facts>
        {c.type === QQ_CHANNEL ? (
          <QqFacts bot={qqBot} />
        ) : (
          <>
            <Fact term="Webhook 地址">
              {c.webhook ? <span className="font-mono text-xs break-all">{c.webhook}</span> : <span className="text-bad">无法解密</span>}
            </Fact>
            <Fact term="签名密钥">{c.secret_set ? '已设置' : <span className="text-ink2">未设置</span>}</Fact>
          </>
        )}
        <Fact term="订阅" wide>
          {categoriesText(c.categories, settings.categories)}
        </Fact>
        <Fact term="最近成功" className="tabular-nums">
          {c.last_sent_at ? <Stamp at={c.last_sent_at} now={now} /> : <span className="text-ink3">—</span>}
        </Fact>
        <Fact term="最近失败" className="tabular-nums">
          {c.last_error ? (
            <span className="text-bad">
              {c.last_error_at ? (
                <>
                  <Stamp at={c.last_error_at} now={now} />
                  {' · '}
                </>
              ) : null}
              {c.last_error}
            </span>
          ) : (
            <span className="text-ink3">—</span>
          )}
        </Fact>
      </Facts>
      {note && <TestResult note={note} onDismiss={() => setNote(null)} />}
    </AnimatedRow>
  )
}

/** 全部通知渠道（含停用的）。 */
export function ChannelsPanel({
  channels,
  settings,
  qqBot,
  onEdit,
  onDelete,
  changes,
}: {
  channels: readonly NotifyChannel[]
  settings: NotifySettings
  qqBot: QqBot | undefined
  onEdit: (channel: NotifyChannel, focus?: 'webhook') => void
  onDelete: (channel: NotifyChannel) => void
  /** 亲手新建、删除的渠道：新建的高亮一次，删除的淡出收起。 */
  changes: UserListChanges<number>
}) {
  const now = liveNowSeconds()
  const active = channels.filter((c) => c.is_active).length
  return (
    <Panel>
      <PanelHeader
        title="通知渠道"
        description={`${channels.length} 个 · 启用 ${active}`}
        actions={active === 0 && <StatusTag tone="warn">无启用的渠道</StatusTag>}
      />
      <ul className="flex flex-col">
        <AnimatedRows removed={changes.removed}>
          {channels.map((c) => (
            <ChannelRow
              key={c.id}
              channel={c}
              settings={settings}
              qqBot={qqBot}
              now={now}
              onEdit={onEdit}
              onDelete={onDelete}
              fresh={changes.isFresh(c.id)}
            />
          ))}
        </AnimatedRows>
      </ul>
    </Panel>
  )
}
