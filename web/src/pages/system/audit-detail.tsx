import { useState } from 'react'
import { toast } from 'sonner'

import { StatusTag } from '@/components/app/status-tag'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { dayOf } from '@/lib/bjtime'
import { formatFullDateTime } from '@/lib/format'
import { copyText } from '@/components/app/clipboard'
import type { AuditItem } from '@/types/admin'
import type { UnixSeconds } from '@/types/common'

import { Fact, Facts } from './accounts-parts'
import {
  ACTOR_BADGE,
  ROLE_ID_NOTE,
  actionLabel,
  actionTone,
  actorOf,
  describeDetail,
  ipText,
  targetText,
  unknownLoginDigest,
  loginAttemptOf,
  LOGIN_ATTEMPT_BADGE,
  viaToken,
  type AuditView,
  type NameLookups,
} from './audit-model'

type AuditDetailProps = {
  item: AuditItem | null
  lookups: NameLookups
  displayNames: ReadonlyMap<number, string>
  now: UnixSeconds
  onClose: () => void
  /** 只看这种操作 / 只看这个人 / 只看这个对象。 */
  onFilter: (change: Partial<AuditView>) => void
}

function DetailContent({ item, lookups, displayNames, now, onFilter }: Omit<AuditDetailProps, 'item' | 'onClose'> & { item: AuditItem }) {
  const [raw, setRaw] = useState(false)
  const actor = actorOf(item, displayNames)
  const detail = describeDetail(item, lookups)
  const target = targetText(item, lookups)
  const unknownAttempt = item.action === 'auth.login_failed' && actor.kind === 'visitor' && loginAttemptOf(item) === 'unknown'
  const copy = async (event: React.MouseEvent<HTMLElement>) => {
    if (await copyText(detail.pretty ?? '', event.currentTarget)) toast.success('已复制详情原文')
  }
  return (
    <>
      <DialogHeader>
        <DialogTitle className="flex flex-wrap items-center gap-2">
          {actionTone(item.action) === 'neutral' ? actionLabel(item.action) : <StatusTag tone={actionTone(item.action)}>{actionLabel(item.action)}</StatusTag>}
        </DialogTitle>
        <p className="flex flex-wrap gap-x-3 text-xs text-ink3 tabular-nums">
          <code className="font-mono">{item.action}</code>
          <span>#{item.id}</span>
        </p>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-4">
        <Facts>
          <Fact term="时间" className="tabular-nums">
            <time dateTime={new Date(item.created_at * 1000).toISOString()} className="whitespace-nowrap">
              {formatFullDateTime(item.created_at)}
            </time>
            {dayOf(item.created_at) === dayOf(now) && <span className="ml-1.5 text-xs whitespace-nowrap text-ink3">今天</span>}
          </Fact>
          <Fact term="操作人">
            <span className="flex flex-wrap items-center gap-1.5">
              {actor.kind === 'user' || actor.kind === 'deleted' || actor.kind === 'unmatched' ? <span className="font-mono">{actor.name}</span> : actor.name}
              {actor.kind !== 'user' && <Badge tone={actor.kind === 'unknown' ? 'bad' : 'neutral'}>{ACTOR_BADGE[actor.kind]}</Badge>}
              {actor.note && <span className="text-ink2">{actor.note}</span>}
              {viaToken(item) && <span className="text-ink2">{viaToken(item)}</span>}
            </span>
          </Fact>
          <Fact term="对象">
            {unknownAttempt ? (
              <span className="flex flex-wrap items-center gap-1.5">
                <Badge tone="bad">{LOGIN_ATTEMPT_BADGE.unknown}</Badge>
                {unknownLoginDigest(item.target) && <span className="font-mono text-xs">{item.target}</span>}
              </span>
            ) : (
              (target ?? <span className="text-ink3">—</span>)
            )}
            {!unknownAttempt && item.target !== null && target !== null && !target.includes(item.target) && (
              <span className="ml-2 font-mono text-xs text-ink3" title="原文">
                {item.target}
              </span>
            )}
          </Fact>
          <Fact term="来访 IP">
            {ipText(item.ip)}
            {item.ip !== null && ipText(item.ip) !== item.ip && <span className="ml-2 font-mono text-xs text-ink3">{item.ip}</span>}
          </Fact>
        </Facts>

        <section aria-label="详情" className="flex flex-col gap-2">
          <div className="flex flex-wrap items-center justify-between gap-2">
            <h3 className="text-sm font-medium text-ink">详情</h3>
            {detail.pretty !== null && (
              <span className="flex items-center gap-1">
                <Button size="xs" variant="ghost" aria-pressed={raw} onClick={() => setRaw((v) => !v)}>
                  {raw ? '字段' : '原文'}
                </Button>
                <Button size="xs" variant="ghost" onClick={copy}>
                  复制原文
                </Button>
              </span>
            )}
          </div>
          {detail.pretty === null ? (
            <p className="text-sm text-ink3">—</p>
          ) : raw || detail.fields.length === 0 ? (
            <pre className="max-h-80 overflow-auto rounded-md border border-line bg-bg px-3 py-2 font-mono text-xs whitespace-pre-wrap break-all text-ink">{detail.pretty}</pre>
          ) : (
            <dl className="grid grid-cols-[minmax(5rem,auto)_1fr] gap-x-4 gap-y-1.5 rounded-md border border-line bg-bg px-3 py-2.5 text-sm">
              {detail.fields.map((f) => (
                <div key={f.key} className="contents">
                  <dt className="text-ink3" title={f.key}>
                    {f.label}
                  </dt>
                  <dd className="min-w-0 break-words text-ink">{f.value}</dd>
                </div>
              ))}
            </dl>
          )}
          {detail.fields.some((f) => f.key === 'role_ids') && <p className="text-xs text-ink3">{ROLE_ID_NOTE}</p>}
        </section>
      </DialogBody>
      <DialogFooter className="justify-between">
        <span className="flex flex-wrap gap-2">
          <Button size="sm" onClick={() => onFilter({ exact: item.action, action: '' })}>
            按此动作筛选
          </Button>
          {item.username && (
            <Button size="sm" onClick={() => onFilter({ user: item.username ?? '' })}>
              按此操作人筛选
            </Button>
          )}
          {item.target && (
            <Button size="sm" onClick={() => onFilter({ target: item.target ?? '' })}>
              按此对象筛选
            </Button>
          )}
        </span>
      </DialogFooter>
    </>
  )
}

/** 一条审计记录的全部内容：时间、操作人（人 / 系统 / 命令行）、对象、来访 IP、详情（整理过的和原文）。 */
export function AuditDetailDialog({ item, onClose, ...props }: AuditDetailProps) {
  const [shown, setShown] = useState<AuditItem | null>(item)
  if (item && item !== shown) setShown(item)
  return (
    <Dialog open={item !== null} onOpenChange={(next) => !next && onClose()}>
      <DialogContent className="max-w-xl">{shown && <DetailContent key={shown.id} item={shown} {...props} />}</DialogContent>
    </Dialog>
  )
}
