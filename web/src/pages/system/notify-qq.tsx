import { cn } from 'cn'
import { useCallback, useEffect, useId, useRef, useState } from 'react'
import type * as React from 'react'
import { useLocation } from 'react-router'
import { toast } from 'sonner'

import { sampleQqScenarios, switchSampleQq, type QqScenario } from '@/api/endpoints/notify-qq'
import { errorMessage, isApiError } from '@/api/http'
import { useNotifications } from '@/api/queries/notify'
import {
  useCreateQqTargetCode,
  useReconnectQq,
  useRefreshAfterTargetConfirmed,
  useResolveQqReview,
  useRetryQqActive,
  useSaveQqBot,
  useSyncQqPanel,
} from '@/api/queries/notify-qq'
import { useAccess } from '@/app/access'
import { BlockError } from '@/components/app/block-boundary'
import { StateLine } from '@/components/app/empty-state'
import { FormError } from '@/components/app/form-field'
import { LockHint } from '@/components/app/hint'
import { IconChevronDown } from '@/components/app/icons'
import { MobileList } from '@/components/app/mobile-list'
import { Panel, PanelFooter, PanelHeader } from '@/components/app/panel'
import { RowMenu } from '@/components/app/row-menu'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import { Input, UnitInput } from '@/components/ui/input'
import { PasswordInput } from '@/components/ui/password-input'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { formatCountdown } from '@/lib/format'
import { copyText } from '@/components/app/clipboard'
import { CollapsePanel } from '@/components/ui/collapse'
import { FIELD_INPUT_CLASS, FormField } from '@/pages/account/form-field'
import { QQ_CODE_WARN_MS, qqCodeDeadline } from '@/pages/account/qq-model'
import type { UnixSeconds } from '@/types/common'
import type { NotifyChannel, QqBot, QqPanel } from '@/types/notify'

import { Code, Dash, Group, Row } from './notify-qq-parts'
import {
  MAX_REPLIES,
  MIN_REPLIES,
  activeRetry,
  activeTag,
  channelEntryPlace,
  confirmSentence,
  connectionTag,
  countsText,
  grantTag,
  panelLine,
  panelRetryText,
  panelSyncAvailable,
  panelSyncError,
  panelSyncToast,
  problemLabel,
  qqBotInput,
  qqChannelEntry,
  qqErrorField,
  qqFormInitial,
  qqFormProblem,
  remainingText,
  reviewLines,
  secretRequired,
  targetActionLabel,
  targetCodeBlock,
  targetConfirmedSince,
  targetConfirmedText,
  targetTag,
  type QqField,
  type QqFormProblem,
} from './notify-qq-model'
import { useNowSeconds } from './use-now-seconds'

/*
 * 通知设置「渠道」标签里的 QQ 机器人（锚点 #qq，总览的 QQ 两类待处理事项链到这里）。
 *
 * 标题行：长连接、目标群、主动发送三个状态，加上动作（重连、确认目标群 / 换目标群）。下面依次是：现在的问题；
 * 没配置过、点了编辑时的配置表单；刚生成的群确认码；四组状态（配置、长连接、目标群、主动发送）；待核的记录；
 * 页脚是最近一次不认识的错误码和只计数的消息。没配置过时只有表单。
 *
 * AppSecret 只在提交时从输入框读，不放进 React 状态，也从不回填；群确认码只在这个组件的状态里，确认了、关掉就丢。
 * 时间都按本机的真实时钟（示例数据里 QQ 的时间也按真实时间算）。
 */

// ───────────────────────── 配置 ─────────────────────────

function QqConfigForm({ bot, onDone }: { bot: QqBot; onDone: (() => void) | null }) {
  const initial = qqFormInitial(bot)
  const [appId, setAppId] = useState(initial.appId)
  const [enabled, setEnabled] = useState(initial.enabled)
  const [maxReplies, setMaxReplies] = useState(initial.maxReplies)
  const [activeSend, setActiveSend] = useState(initial.activeSend)
  const [problem, setProblem] = useState<(QqFormProblem & { code?: string }) | null>(null)
  const refs: Record<QqField, React.RefObject<HTMLInputElement | null>> = {
    app_id: useRef<HTMLInputElement>(null),
    secret: useRef<HTMLInputElement>(null),
    max_replies: useRef<HTMLInputElement>(null),
  }
  const ids = { enabled: useId(), active: useId() }
  const save = useSaveQqBot({
    onSuccess: () => {
      toast.success('已保存 QQ 机器人')
      onDone?.()
    },
    onError: (error) => {
      const field = isApiError(error) ? qqErrorField(error.code) : null
      setProblem({ field, message: errorMessage(error, '保存失败'), code: isApiError(error) && !field ? error.code : undefined })
      if (field) refs[field].current?.focus()
    },
  })
  const pending = save.isPending
  const needSecret = secretRequired(bot, appId)

  const submit = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault()
    if (pending) return
    const data = new FormData(event.currentTarget)
    const form = { appId, secret: String(data.get('app_secret') ?? ''), enabled, maxReplies, activeSend }
    const local = qqFormProblem(form, bot)
    if (local) {
      setProblem(local)
      if (local.field) refs[local.field].current?.focus()
      return
    }
    setProblem(null)
    save.mutate(qqBotInput(form), { onSettled: () => save.reset() })
  }
  const errorOf = (field: QqField) => (problem?.field === field ? problem.message : null)
  const clear = (field: QqField) => problem?.field === field && setProblem(null)

  return (
    <form noValidate onSubmit={submit} aria-busy={pending || undefined} className="flex flex-col gap-3 border-b border-line px-(--panel-x) py-3">
      <div className="grid grid-cols-1 gap-x-4 gap-y-3 sm:grid-cols-2 lg:grid-cols-[minmax(0,14rem)_minmax(0,18rem)_8rem]">
        <FormField label="AppID" error={errorOf('app_id')}>
          {(aria) => (
            <Input
              {...aria}
              ref={refs.app_id}
              value={appId}
              inputMode="numeric"
              autoComplete="off"
              spellCheck={false}
              readOnly={pending}
              autoFocus={onDone !== null}
              onChange={(event) => {
                setAppId(event.target.value)
                clear('app_id')
              }}
              className={`font-mono ${FIELD_INPUT_CLASS}`}
            />
          )}
        </FormField>
        <FormField
          label="AppSecret"
          labelAside={bot.configured ? <StatusTag tone={bot.secret_set ? 'ok' : 'bad'}>{bot.secret_set ? '已设置' : '未设置'}</StatusTag> : undefined}
          error={errorOf('secret')}
        >
          {(aria) => (
            <PasswordInput
              {...aria}
              ref={refs.secret}
              name="app_secret"
              autoComplete="new-password"
              placeholder={needSecret ? undefined : '留空不改'}
              readOnly={pending}
              onChange={() => clear('secret')}
              className={FIELD_INPUT_CLASS}
            />
          )}
        </FormField>
        <FormField label="每条 @ 的回复上限" error={errorOf('max_replies')}>
          {(aria) => (
            <UnitInput
              {...aria}
              ref={refs.max_replies}
              unit="条"
              value={maxReplies}
              inputMode="numeric"
              min={MIN_REPLIES}
              max={MAX_REPLIES}
              autoComplete="off"
              readOnly={pending}
              onChange={(event) => {
                setMaxReplies(event.target.value)
                clear('max_replies')
              }}
              className={FIELD_INPUT_CLASS}
            />
          )}
        </FormField>
      </div>
      <div className="flex flex-wrap items-center gap-x-6 gap-y-2">
        <span className="flex items-center gap-2">
          <input
            id={ids.enabled}
            type="checkbox"
            checked={enabled}
            disabled={pending}
            onChange={(event) => setEnabled(event.target.checked)}
            className="size-4 shrink-0 accent-acc"
          />
          <label htmlFor={ids.enabled} className="text-sm text-ink select-none">
            启用
          </label>
        </span>
        <span className="flex items-center gap-2">
          <input
            id={ids.active}
            type="checkbox"
            checked={activeSend}
            disabled={pending}
            onChange={(event) => setActiveSend(event.target.checked)}
            className="size-4 shrink-0 accent-acc"
          />
          <label htmlFor={ids.active} className="text-sm text-ink select-none">
            主动发送
          </label>
          {bot.configured && bot.target.state !== 'none' && (
            <span className="flex items-center gap-1.5 text-xs text-ink3">
              目标群授权
              <StatusTag tone={grantTag(bot.grant, activeSend).tone}>{grantTag(bot.grant, activeSend).label}</StatusTag>
            </span>
          )}
        </span>
      </div>
      <FormError message={problem && problem.field === null ? problem.message : null} code={problem?.code ?? null} />
      <div className="flex items-center gap-2">
        <Button type="submit" size="sm" variant="primary" loading={pending}>
          保存
        </Button>
        {onDone && (
          <Button size="sm" disabled={pending} onClick={onDone}>
            取消
          </Button>
        )}
      </div>
    </form>
  )
}

// ───────────────────────── 群确认码 ─────────────────────────

/**
 * 生成了、还在等群里确认的码：码、本机时钟上的截止时刻（毫秒）、生成那一刻目标群的确认时刻（before）和 QQ 渠道的编号
 * （channelBefore）——看后来确认了没有、渠道是不是这次确认时建的。
 */
type ActiveCode = { code: string; deadline: number; before: UnixSeconds | null; channelBefore: number | null }

function CodeStrip({ active, onExpire }: { active: ActiveCode; onExpire: () => void }) {
  const [nowMs, setNowMs] = useState(() => Date.now())
  const left = active.deadline - nowMs
  useEffect(() => {
    const timer = window.setInterval(() => {
      const now = Date.now()
      setNowMs(now)
      if (now >= active.deadline) {
        window.clearInterval(timer)
        onExpire()
      }
    }, 1000)
    return () => window.clearInterval(timer)
  }, [active.deadline, onExpire])

  const sentence = confirmSentence(active.code)
  const copy = async (event: React.MouseEvent<HTMLElement>) => {
    if (await copyText(sentence, event.currentTarget)) toast.success('已复制')
  }
  return (
    <div className="flex flex-wrap items-center gap-x-4 gap-y-2 border-b border-line bg-side px-(--panel-x) py-2.5">
      <span className="text-xs font-medium text-ink2">群确认码</span>
      <span className="flex items-center gap-2">
        <code className="rounded-md border border-line bg-surf px-2.5 py-1 font-mono text-sm text-ink">
          <span className="text-ink3 select-none">@机器人 </span>
          <span className="select-all" aria-label="群里要发的一句">
            {sentence}
          </span>
        </code>
        <Button size="xs" onClick={copy}>
          复制
        </Button>
      </span>
      <span className={`text-sm tabular-nums ${left < QQ_CODE_WARN_MS ? 'text-warn' : 'text-ink2'}`}>
        <span className="text-ink3">有效 </span>
        <time dateTime={`PT${Math.ceil(Math.max(0, left) / 1000)}S`}>{formatCountdown(left)}</time>
      </span>
    </div>
  )
}

// ───────────────────────── 状态 ─────────────────────────

function ConfigGroup({
  bot,
  channel,
  entry,
  entryPlace,
  now,
  onEdit,
  onCreateChannel,
}: {
  bot: QqBot
  channel: NotifyChannel | undefined
  entry: { available: boolean; reason: string | null }
  entryPlace: ReturnType<typeof channelEntryPlace>
  now: UnixSeconds
  onEdit: () => void
  onCreateChannel: () => void
}) {
  return (
    <Group
      title="配置"
      action={
        <Button size="xs" variant="ghost" onClick={onEdit}>
          编辑
        </Button>
      }
    >
      <Row term="AppID" className="font-mono text-xs">
        {bot.app_id}
      </Row>
      <Row term="AppSecret">{bot.secret_set ? '已设置' : <StatusTag tone="bad">未设置</StatusTag>}</Row>
      <Row term="启用">
        {bot.enabled ? '是' : '否'}
        {bot.enabled && !bot.running && <StatusTag tone="warn">未运行</StatusTag>}
      </Row>
      <Row term="回复上限">{bot.max_replies} 条 / @</Row>
      <Row term="QQ 渠道">
        {channel ? (
          <>
            {channel.name}
            {!channel.is_active && <StatusTag status="disabled" />}
          </>
        ) : entryPlace === 'config' ? (
          <Button size="xs" onClick={onCreateChannel}>
            新建 QQ 渠道
          </Button>
        ) : entryPlace === 'problem' ? (
          <span className="text-ink3">无</span>
        ) : (
          <span className="text-ink3">{entry.reason ?? '—'}</span>
        )}
      </Row>
      <Row term="保存于">{bot.updated_at ? <Stamp at={bot.updated_at} now={now} /> : <Dash />}</Row>
    </Group>
  )
}

function ConnectionGroup({ bot, now }: { bot: QqBot; now: UnixSeconds }) {
  const c = bot.connection
  const tag = connectionTag(c.state, bot.running)
  const s = bot.sessions
  return (
    <Group title="长连接">
      <Row term="状态">
        <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
        {c.since && (
          <span className="text-xs text-ink3">
            <Stamp at={c.since} now={now} /> 起
          </span>
        )}
      </Row>
      <Row term="原因">
        {c.reason || c.close_code ? (
          <>
            {c.reason && <span className={c.state === 'terminal' ? 'text-bad' : undefined}>{c.reason}</span>}
            {c.close_code > 0 && <Code>{c.close_code}</Code>}
          </>
        ) : (
          <Dash />
        )}
      </Row>
      {c.next_attempt_at && (c.state === 'offline' || c.state === 'waiting_quota') && (
        <Row term="下次拨号">
          <Stamp at={c.next_attempt_at} now={now} />
        </Row>
      )}
      <Row term="最近上线">
        {c.last_ready_at || c.last_resumed_at ? (
          <>
            {c.last_ready_at && (
              <span>
                <span className="text-ink3">新建 </span>
                <Stamp at={c.last_ready_at} now={now} />
              </span>
            )}
            {c.last_resumed_at && (
              <span>
                <span className="text-ink3">恢复 </span>
                <Stamp at={c.last_resumed_at} now={now} />
              </span>
            )}
          </>
        ) : (
          <Dash />
        )}
      </Row>
      <Row term="心跳">
        {c.ack_latency_ms > 0 ? <span>{c.ack_latency_ms} ms</span> : <Dash />}
        {c.last_ack_at && (
          <span className="text-xs text-ink3">
            <Stamp at={c.last_ack_at} now={now} />
          </span>
        )}
      </Row>
      <Row term="会话配额">
        {s.remaining !== null && s.total !== null ? (
          <span className={s.remaining === 0 ? 'text-bad' : undefined}>
            {s.remaining} / {s.total}
          </span>
        ) : (
          <Dash />
        )}
        {s.reset_at && (
          <span className="text-xs text-ink3">
            <Stamp at={s.reset_at} now={now} /> 重置
          </span>
        )}
      </Row>
      <Row term="漏收时段">
        {bot.gap ? (
          <span className="text-warn">
            <Stamp at={bot.gap.from} now={now} /> – <Stamp at={bot.gap.to} now={now} />
          </span>
        ) : (
          <Dash />
        )}
      </Row>
    </Group>
  )
}

function TargetGroup({ bot, now, onReviews }: { bot: QqBot; now: UnixSeconds; onReviews: () => void }) {
  const t = bot.target
  const tag = targetTag(t.state)
  return (
    <Group title="目标群">
      <Row term="状态">
        <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
        {t.group_tail && <span className="font-mono text-xs text-ink2">…{t.group_tail}</span>}
      </Row>
      <Row term="确认于">{t.confirmed_at ? <Stamp at={t.confirmed_at} now={now} /> : <Dash />}</Row>
      {(t.problem || t.problem_code !== null) && (
        <Row term="问题">
          <span className="text-bad">{t.problem}</span>
          {t.problem_code !== null && <Code>{t.problem_code}</Code>}
          {t.problem_at && (
            <span className="text-xs text-ink3">
              <Stamp at={t.problem_at} now={now} />
            </span>
          )}
        </Row>
      )}
      <Row term="回复锚点">
        {bot.anchor ? (
          <>
            <span>{remainingText(bot.anchor.remaining_seconds)}</span>
            <span className="text-xs text-ink3">余 {bot.anchor.seq_left} 个序号</span>
          </>
        ) : (
          <Dash />
        )}
      </Row>
      <Row term="存着">{bot.held > 0 ? <span>{bot.held} 条</span> : <Dash />}</Row>
      <Row term="发出中">{bot.sending > 0 ? <span>{bot.sending} 条</span> : <Dash />}</Row>
      <Row term="待核">
        {bot.review > 0 ? (
          <button type="button" onClick={onReviews} className="text-link text-sm text-warn">
            {bot.review} 条
          </button>
        ) : (
          <Dash />
        )}
      </Row>
    </Group>
  )
}

/** 同步失败之后什么时候自动再试：「12:40 自动重试」「机器人上线时自动重试」「不会自动重试」。 */
function RetryText({ retry, now }: { retry: number | 'online' | null; now: UnixSeconds }) {
  const { at, text } = panelRetryText(retry)
  return (
    <span className="text-xs text-ink3">
      {at !== null && (
        <>
          <Stamp at={at} now={now} />{' '}
        </>
      )}
      {text}
    </span>
  )
}

/**
 * 指令面板（群里 ＠机器人 时弹出的那一排可点的指令，平台调腾讯的接口设）：同步状态、失败的原因和下一次自动重试、重新同步、
 * 这一版的面板项（默认收起）。重新同步做完才回来，回答是整份状态，结果看 panel。
 */
function CommandPanelGroup({ bot, panel, now }: { bot: QqBot; panel: QqPanel; now: UnixSeconds }) {
  const can = useAccess()
  const [open, setOpen] = useState(false)
  const listId = useId()
  const sync = useSyncQqPanel({
    onError: (error) => toast.error(panelSyncError(isApiError(error) ? error.code : null, errorMessage(error, '重新同步失败'))),
  })
  const line = panelLine({ ...bot, panel }, sync.isPending)
  const available = panelSyncAvailable(panel, can('notify'))
  const resync = () =>
    sync.mutate(undefined, {
      onSuccess: (next) => {
        const result = next.panel ? panelSyncToast(next.panel) : null
        if (result?.ok) toast.success(result.text)
        else if (result) toast.error(result.text)
      },
    })
  return (
    <Group
      title="指令面板"
      action={
        available !== null && (
          <Button size="xs" variant="ghost" loading={sync.isPending} disabled={!available} onClick={resync}>
            重新同步
          </Button>
        )
      }
      after={
        panel.items.length > 0 && (
          <div className="border-t border-line py-1.5 text-sm">
            <button
              type="button"
              aria-expanded={open}
              aria-controls={open ? listId : undefined}
              onClick={() => setOpen((v) => !v)}
              className="inline-flex items-center gap-1 text-ink2 hover:text-ink"
            >
              <IconChevronDown aria-hidden className={cn('size-3.5 text-ink3 transition-transform duration-(--dur-fast)', !open && '-rotate-90')} />
              面板项 <span className="tabular-nums">{panel.items.length}</span>
            </button>
            <CollapsePanel open={open} id={listId}>
              <ol aria-label="面板项" className="mt-1 flex flex-col">
                {panel.items.map((item) => (
                  <li key={item.name} className="grid gap-x-3 border-t border-line py-1 first:border-t-0 sm:grid-cols-[6.5rem_minmax(0,1fr)]">
                    <span className="text-ink">{item.name}</span>
                    <span className="text-ink2 max-sm:text-xs">{item.desc}</span>
                  </li>
                ))}
              </ol>
            </CollapsePanel>
          </div>
        )
      }
    >
      <Row term="状态">
        <StatusTag tone={line.tag.tone}>{line.tag.label}</StatusTag>
        {line.state === 'ok' && line.at !== null && (
          <span className="text-xs text-ink3">
            <Stamp at={line.at} now={now} />
          </span>
        )}
        {line.state === 'off' && <LockHint what="指令面板" reason={line.lock} />}
      </Row>
      {line.state === 'failed' && (
        <Row term="原因">
          <span className="text-bad">{line.reason}</span>
          <RetryText retry={line.retry} now={now} />
        </Row>
      )}
    </Group>
  )
}

function ActiveGroup({ bot, now }: { bot: QqBot; now: UnixSeconds }) {
  const a = bot.active
  const tag = activeTag(a.state)
  const grant = grantTag(bot.grant, bot.active_send)
  const retryLabel = activeRetry(bot)
  const retry = useRetryQqActive()
  return (
    <Group
      title="主动发送"
      action={
        retryLabel && (
          <Button
            size="xs"
            variant="ghost"
            loading={retry.isPending}
            onClick={() => retry.mutate(undefined, { onSuccess: () => toast.success(retryLabel === '重试主动发送' ? '已恢复尝试' : '已重新查询') })}
          >
            {retryLabel}
          </Button>
        )
      }
    >
      <Row term="开关">{bot.active_send ? '开' : '关'}</Row>
      <Row term="状态">
        <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
        {a.state === 'backoff' && a.retry_at && (
          <span className="text-xs text-ink3">
            <Stamp at={a.retry_at} now={now} /> 再试
          </span>
        )}
      </Row>
      <Row term="目标群授权">
        <StatusTag tone={grant.tone}>{grant.label}</StatusTag>
        {bot.grant.state === 'denied' && bot.grant.denied_since && (
          <span className="text-xs text-ink3">
            <Stamp at={bot.grant.denied_since} now={now} /> 起
          </span>
        )}
        {bot.grant.checked_at && (
          <span className="text-xs text-ink3">
            <Stamp at={bot.grant.checked_at} now={now} /> 查到
          </span>
        )}
        {bot.grant.error && <span className="text-xs text-ink2">{bot.grant.error}</span>}
      </Row>
      <Row term="最近成功">{a.last_ok_at ? <Stamp at={a.last_ok_at} now={now} /> : <Dash />}</Row>
      <Row term="最近被拒">
        {a.code !== null || a.at ? (
          <>
            {a.code !== null && <Code>{a.code}</Code>}
            {a.at && <Stamp at={a.at} now={now} />}
          </>
        ) : (
          <Dash />
        )}
      </Row>
    </Group>
  )
}

// ───────────────────────── 待核 ─────────────────────────

function Reviews({ channelId, count, now }: { channelId: number; count: number; now: UnixSeconds }) {
  const query = useNotifications({ review: true, channel_id: channelId })
  const resolve = useResolveQqReview({
    onSuccess: (delivered) => toast.success(delivered ? '已记为已送达' : '已放回存着'),
    onError: (error) => {
      toast.error('没能处理', { description: errorMessage(error, '请稍后再试') })
      if (isApiError(error) && error.code === 'not_found') void query.refetch()
    },
  })
  const lines = reviewLines(query.data?.pages.flatMap((p) => p.items) ?? [], channelId)
  const act = (notificationId: number, delivered: boolean) => resolve.mutate({ notificationId, delivered })

  let body: React.ReactNode
  if (query.isPending) body = <StateLine kind="loading">正在读取待核的记录…</StateLine>
  else if (query.isError && lines.length === 0) {
    body = (
      <BlockError what="待核的记录" error={query.error} onRetry={() => void query.refetch()} retrying={query.isFetching} />
    )
  } else if (lines.length === 0) body = <StateLine>没有待核的记录</StateLine>
  else {
    body = (
      <>
        <div className="max-sm:hidden">
          <Table density="compact">
            <TableCaption>结果待核的送达记录</TableCaption>
            <TableHeader>
              <TableRow>
                <TableHead>通知</TableHead>
                <TableHead>产生</TableHead>
                <TableHead>发出</TableHead>
                <TableHead>回复</TableHead>
                <TableHead>腾讯的码</TableHead>
                <TableHead>原因</TableHead>
                <TableHead className="w-0">
                  <span className="sr-only">操作</span>
                </TableHead>
              </TableRow>
            </TableHeader>
            <TableBody>
              {lines.map(({ notification: n, delivery: d }) => (
                <TableRow key={n.id}>
                  <TableRowHeader className="max-w-72 truncate font-normal" title={n.title}>
                    {n.title}
                  </TableRowHeader>
                  <TableCell className="text-ink2">
                    <Stamp at={n.created_at} now={now} />
                  </TableCell>
                  <TableCell className="text-ink2">{d.last_attempt_at ? <Stamp at={d.last_attempt_at} now={now} /> : <Dash />}</TableCell>
                  <TableCell className="text-ink2 tabular-nums">{d.qq_reply_id !== null ? `#${d.qq_reply_id}` : <Dash />}</TableCell>
                  <TableCell>{d.provider_code !== null ? <span className="font-mono text-xs">{d.provider_code}</span> : <Dash />}</TableCell>
                  <TableCell className="max-w-64 truncate text-ink2" title={d.last_error || undefined}>
                    {d.last_error || <Dash />}
                  </TableCell>
                  <TableCell className="text-right whitespace-nowrap">
                    <span className="inline-flex gap-1.5">
                      <Button size="xs" disabled={resolve.isPending} onClick={() => act(n.id, true)} aria-label={`已送达：${n.title}`}>
                        已送达
                      </Button>
                      <Button size="xs" disabled={resolve.isPending} onClick={() => act(n.id, false)} aria-label={`未送达：${n.title}`}>
                        未送达
                      </Button>
                    </span>
                  </TableCell>
                </TableRow>
              ))}
            </TableBody>
          </Table>
        </div>
        <MobileList
          label="结果待核的送达记录"
          items={lines.map(({ notification: n, delivery: d }) => ({
            key: n.id,
            title: <span className="font-normal">{n.title}</span>,
            value: d.provider_code !== null ? <span className="font-mono text-xs">{d.provider_code}</span> : undefined,
            meta: (
              <>
                <span>
                  {'产生 '}
                  <Stamp at={n.created_at} now={now} />
                </span>
                {d.last_attempt_at && (
                  <span>
                    {'发出 '}
                    <Stamp at={d.last_attempt_at} now={now} />
                  </span>
                )}
                {d.qq_reply_id !== null && <span className="tabular-nums">{`回复 #${d.qq_reply_id}`}</span>}
                {d.last_error && <span className="text-bad">{d.last_error}</span>}
              </>
            ),
            aside: (
              <RowMenu
                label={`「${n.title}」怎么记`}
                items={[
                  { label: '已送达', onSelect: () => act(n.id, true), disabled: resolve.isPending },
                  { label: '未送达', onSelect: () => act(n.id, false), disabled: resolve.isPending },
                ]}
              />
            ),
          }))}
        />
      </>
    )
  }

  return (
    <section id="qq-reviews" aria-labelledby="qq-reviews-title" className="border-t border-line">
      <h3 id="qq-reviews-title" className="flex items-center gap-2 px-(--panel-x) pt-2.5 pb-1.5 text-xs font-medium text-ink2">
        待核
        <span className="text-ink3 tabular-nums">{count}</span>
      </h3>
      {body}
    </section>
  )
}

// ───────────────────────── 示例状态的切换（只在开发服务器的示例模式里）─────────────────────────

function SampleScenarios({ list, initial, onSwitch }: { list: readonly { key: QqScenario; label: string }[]; initial: QqScenario; onSwitch: () => void }) {
  const [current, setCurrent] = useState<QqScenario>(initial)
  return (
    <PanelFooter className="flex flex-wrap items-center gap-1.5">
      <span>示例状态</span>
      {list.map((s) => (
        <button
          key={s.key}
          type="button"
          aria-pressed={current === s.key}
          onClick={() => {
            switchSampleQq(s.key)
            setCurrent(s.key)
            onSwitch()
          }}
          className={`rounded-sm border px-1.5 py-0.5 ${current === s.key ? 'border-brandhov bg-brand text-brandink' : 'border-line2 bg-surf text-ink2 hover:bg-hover'}`}
        >
          {s.label}
        </button>
      ))}
    </PanelFooter>
  )
}

// ───────────────────────── 整块 ─────────────────────────

const showReviews = () => document.getElementById('qq-reviews')?.scrollIntoView({ block: 'nearest' })

function header(actions?: React.ReactNode, description?: React.ReactNode) {
  return <PanelHeader title="QQ 机器人" description={description} actions={actions} />
}

type QqPanelProps = {
  query: { data: QqBot | undefined; isPending: boolean; isError: boolean; error: unknown; isFetching: boolean; refetch: () => unknown }
  channels: readonly NotifyChannel[]
  /** 正在等群里确认（刷新得更勤）。 */
  onWaitingChange: (waiting: boolean) => void
  onCreateChannel: () => void
  /** 示例模式下换了状态之后（重新取状态、渠道、通知）。 */
  onSampleSwitch: () => void
}

/** 通知设置里的 QQ 机器人。 */
export function QqPanel({ query, channels, onWaitingChange, onCreateChannel, onSampleSwitch }: QqPanelProps) {
  const bot = query.data
  const now = useNowSeconds()
  const location = useLocation()
  const [editing, setEditing] = useState(false)
  const [code, setCode] = useState<ActiveCode | null>(null)
  const [expired, setExpired] = useState(false)
  /** 刚在群里确认的那一次（提示一次、重新取一次）。 */
  const [confirmed, setConfirmed] = useState<{ text: string } | null>(null)
  const [codeProblem, setCodeProblem] = useState<{ message: string; code: string | null } | null>(null)

  const reconnect = useReconnectQq()
  const createCode = useCreateQqTargetCode({
    onError: (error) => setCodeProblem({ message: errorMessage(error, '生成群确认码失败'), code: isApiError(error) ? error.code : null }),
  })
  const refreshConfirmed = useRefreshAfterTargetConfirmed()

  // 群里确认了（目标群的确认时刻变了）：收起码（渲染时就改，不多等一轮）
  if (code && bot && targetConfirmedSince({ confirmed_at: code.before }, bot)) {
    setCode(null)
    setConfirmed({ text: targetConfirmedText(code.channelBefore, bot) })
  }
  // 还没有 QQ 渠道时服务端在确认的那一刻建了一个：渠道列表、状态马上重新取，新渠道在列表和「QQ 渠道」那一行里马上出现
  useEffect(() => {
    if (confirmed === null) return
    toast.success(confirmed.text)
    void refreshConfirmed()
  }, [confirmed, refreshConfirmed])
  useEffect(() => onWaitingChange(code !== null), [code, onWaitingChange])

  // 从总览的待处理事项（…#qq）进来：滚到这一块
  useEffect(() => {
    if (location.hash === '#qq') document.getElementById('qq')?.scrollIntoView({ block: 'start' })
  }, [location.hash])

  const generate = () => {
    setCodeProblem(null)
    createCode.mutate(undefined, {
      onSuccess: (result) => {
        const receivedAt = Date.now()
        createCode.reset()
        setExpired(false)
        setCode({
          code: result.code,
          deadline: qqCodeDeadline(result.expires_in, receivedAt),
          before: bot?.target.confirmed_at ?? null,
          channelBefore: bot?.channel_id ?? channels.find((c) => c.type === 'qq')?.id ?? null,
        })
      },
    })
  }
  const expire = useCallback(() => {
    setCode(null)
    setExpired(true)
  }, [])
  const [scenarios] = useState(sampleQqScenarios)


  let content: React.ReactNode
  if (!bot) {
    content = (
      <>
        {header()}
        {query.isPending ? (
          <StateLine kind="loading">正在读取 QQ 机器人…</StateLine>
        ) : (
          <BlockError what="QQ 机器人" error={query.error} onRetry={() => void query.refetch()} retrying={query.isFetching} />
        )}
      </>
    )
  } else if (!bot.configured) {
    content = (
      <>
        {header(<StatusTag tone="neutral">未配置</StatusTag>)}
        <QqConfigForm key="new" bot={bot} onDone={null} />
      </>
    )
  } else {
    const conn = connectionTag(bot.connection.state, bot.running)
    const target = targetTag(bot.target.state)
    const active = activeTag(bot.active.state)
    const channel = channels.find((c) => c.type === 'qq')
    const entry = qqChannelEntry(bot, channels)
    const entryPlace = channelEntryPlace(bot, entry)
    const counts = countsText(bot.counts)
    const codeBlock = targetCodeBlock(bot)
    content = (
      <>
        {header(
          <>
            <StatusTag tone={conn.tone}>连接 · {conn.label}</StatusTag>
            <StatusTag tone={target.tone}>目标群 · {target.label}</StatusTag>
            <StatusTag tone={active.tone}>主动发送 · {active.label}</StatusTag>
            <Button size="sm" loading={reconnect.isPending} onClick={() => reconnect.mutate(undefined, { onSuccess: () => toast.success('已发起重连') })}>
              重连
            </Button>
            {codeBlock && <span className="text-xs text-ink3">{codeBlock}</span>}
            <Button size="sm" loading={createCode.isPending} disabled={codeBlock !== null || createCode.isPending} onClick={generate}>
              {targetActionLabel(bot.target.state)}
            </Button>
          </>,
        )}
        {bot.problems.length > 0 && (
          <ul role="alert" className="flex flex-col gap-1 border-b border-line bg-badbg px-(--panel-x) py-2 text-sm text-bad">
            {bot.problems.map((p) => (
              <li key={p.problem} className="flex flex-wrap items-baseline gap-x-2">
                <span className="font-medium">{problemLabel(p.problem)}</span>
                {p.reason && <span>{p.reason}</span>}
                <span className="text-xs tabular-nums opacity-80">
                  <Stamp at={p.since} now={now} /> 起
                </span>
                {p.problem === 'channel_missing' && entryPlace === 'problem' && (
                  <Button size="xs" onClick={onCreateChannel}>
                    新建 QQ 渠道
                  </Button>
                )}
              </li>
            ))}
          </ul>
        )}
        {editing && <QqConfigForm key="edit" bot={bot} onDone={() => setEditing(false)} />}
        {code && <CodeStrip active={code} onExpire={expire} />}
        {!code && expired && (
          <div className="flex flex-wrap items-center gap-2 border-b border-line bg-side px-(--panel-x) py-2 text-sm">
            <span className="text-xs font-medium text-ink2">群确认码</span>
            <StatusTag status="expired" />
            <Button size="xs" loading={createCode.isPending} disabled={codeBlock !== null || createCode.isPending} onClick={generate}>
              重新生成
            </Button>
            <button type="button" className="text-link text-sm" onClick={() => setExpired(false)}>
              关闭
            </button>
          </div>
        )}
        <FormError
          className="px-(--panel-x) [&>p]:mt-2 [&>p]:mb-0"
          message={codeProblem?.message ?? null}
          code={codeProblem?.code ?? null}
        />
        <div className="grid grid-cols-1 gap-x-6 gap-y-3 px-(--panel-x) py-3 md:grid-cols-2 xl:grid-cols-4">
          <ConfigGroup
            bot={bot}
            channel={channel}
            entry={entry}
            entryPlace={entryPlace}
            now={now}
            onEdit={() => setEditing(true)}
            onCreateChannel={onCreateChannel}
          />
          <ConnectionGroup bot={bot} now={now} />
          {/* 指令面板关联着目标群：放在目标群下面 */}
          <div className="flex min-w-0 flex-col gap-3">
            <TargetGroup bot={bot} now={now} onReviews={showReviews} />
            {bot.panel && <CommandPanelGroup bot={bot} panel={bot.panel} now={now} />}
          </div>
          <ActiveGroup bot={bot} now={now} />
        </div>
        {bot.review > 0 && bot.channel_id !== null && <Reviews channelId={bot.channel_id} count={bot.review} now={now} />}
        {(bot.last_error || counts) && (
          <PanelFooter className="flex flex-wrap gap-x-6 gap-y-1">
            {bot.last_error && (
              <span className="flex flex-wrap items-baseline gap-x-2">
                <span>未识别的错误码</span>
                <span className="font-mono text-ink2">{bot.last_error.code}</span>
                <span className="text-ink2">{bot.last_error.reason}</span>
                <Stamp at={bot.last_error.at} now={now} />
              </span>
            )}
            {counts && (
              <span className="flex flex-wrap items-baseline gap-x-2">
                <span>只计数</span>
                <span className="text-ink2 tabular-nums">{counts}</span>
              </span>
            )}
          </PanelFooter>
        )}
      </>
    )
  }

  return (
    <Panel id="qq" className="scroll-mt-20">
      {content}
      {import.meta.env.DEV && scenarios && (
        <SampleScenarios
          list={scenarios.list}
          initial={scenarios.current}
          onSwitch={() => {
            setEditing(false)
            setCode(null)
            setExpired(false)
            onSampleSwitch()
          }}
        />
      )}
    </Panel>
  )
}
