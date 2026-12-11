import { cn } from 'cn'
import { useEffect, useId, useRef, useState } from 'react'
import type * as React from 'react'
import { Link, useSearchParams } from 'react-router'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { useResolveUncertain, useUncertainCreates, useUncertainSummary } from '@/api/queries/uncertain-creates'
import { useAccess } from '@/app/access'
import { DeletedRef } from '@/components/app/deleted-ref'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import { Dialog, DialogBody, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { itemTail } from '@/pages/uploads/send-model'
import { listingStatusLabel, stateTag } from '@/pages/uploads/upload-model'
import type { UnixSeconds } from '@/types/common'
import type { SendCheckItem, UncertainBlocker, UncertainCreate } from '@/types/submissions'

import { ageText, blockLabel, choiceBlock, createTimeOf, defaultPick, matchGate, matchTag, orderedFound, sameFoundLabel, selectableFound, splitBlockers } from './uncertain-model'

/*
 * 「未了结的新建」（要 works.operate；没有时不显示）：一份新建写作品结果不明之后，它的基线记在账号名下，之后这个账号任何新建写之前
 * 都要过它。两个地方：网易账号页里每个账号一块（账号上的 uncertain_creates_open 不为 0 才去列出）；上传列表顶上一条「未了结的新建
 * N 条」（只查库的汇总），点开是同一块、按账号分组。列出时会读网易（慢，读的时候显示正在读）。每一条：作品名、哪份提交、第一次写、
 * 最后一次写（24 小时从它算）、多久了、基线之后新出现的作品（同名的置顶）；两种了结：没建成（要在网页上确认过）、就是这一件（选一件；
 * 选的不是认出来的、也不同名的要勾确认，并受 24 小时、列表完整的限制）。不能了结时摆原因。提交详情里被它挡住的链到上传列表的入口
 * （?uncertain=编号）：打开面板、定位到那一条；总览的待处理链过来（?uncertain_account=账号）：打开面板、定位到那个账号。
 */

/** 等一会儿还在才算（列出很快就回的账号不闪一下「正在读」）。 */
function useDelayed(on: boolean, ms: number): boolean {
  const [late, setLate] = useState(false)
  useEffect(() => {
    if (!on) return
    const timer = window.setTimeout(() => setLate(true), ms)
    return () => {
      window.clearTimeout(timer)
      setLate(false)
    }
  }, [on, ms])
  return on && late
}

/** 账号卡片标题旁的计数（账号上的 uncertain_creates_open，只查库）。 */
export function UncertainBadge({ open }: { open: number }) {
  const can = useAccess()
  if (!can('operateWorks') || open === 0) return null
  return <StatusTag tone="warn">{`未了结的新建 ${open}`}</StatusTag>
}

function Blockers({ list, item, now }: { list: readonly UncertainBlocker[]; item: UncertainCreate; now: UnixSeconds }) {
  return (
    <>
      {list.map((b) => (
        <span key={b.code} className="inline-flex min-w-0 flex-wrap items-baseline gap-x-1.5">
          <StatusTag tone="bad">{b.code === 'same_found' ? sameFoundLabel(item.found) : blockLabel(b.code)}</StatusTag>
          <span className="text-xs break-words text-ink2">
            {b.code === 'resolve_too_soon' ? (
              <>
                最早 <Stamp at={item.resolvable_at} now={now} />
              </>
            ) : b.code === 'submission_open' && item.submission_id !== null ? (
              <Link to={`/uploads/${item.submission_id}`} className="text-link">{`去提交 #${item.submission_id}`}</Link>
            ) : b.code === 'same_name_found' || b.code === 'same_found' || b.code === 'list_incomplete' || b.code === 'nothing_found' ? null : (
              b.detail
            )}
          </span>
        </span>
      ))}
    </>
  )
}

/** 基线之后新出现的一件：名字、同名、认法、状态、建立时刻、编号后几位、比了什么。 */
function FoundRow({ item, now }: { item: SendCheckItem; now: UnixSeconds }) {
  const tag = matchTag(item.match, item.match_by)
  const created = createTimeOf(item.create_time)
  return (
    <li className={cn('flex min-w-0 flex-col gap-0.5 border-t border-line py-1.5 first:border-t-0', item.same_name && 'font-medium')}>
      <span className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-0.5 text-sm">
        <span className={cn('min-w-0 truncate', item.match === 'different' ? 'text-ink3' : 'text-ink')}>{item.name || '（没有名字）'}</span>
        {item.same_name && <StatusTag tone="warn">同名</StatusTag>}
        <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
        <span className="text-xs font-normal text-ink3">{listingStatusLabel(item.status)}</span>
        {created !== null && (
          <span className="text-xs font-normal text-ink3 tabular-nums">
            建于 <Stamp at={created} now={now} />
          </span>
        )}
        <code className="ml-auto shrink-0 font-mono text-xs font-normal text-ink3" title={item.item_id}>
          {itemTail(item.item_id)}
        </code>
      </span>
      {item.match_reason && <span className="text-xs font-normal break-words text-ink3">{item.match_reason}</span>}
    </li>
  )
}

/** 没建成：必须勾上「我已在网易开发者平台的网页上确认没有建成」。 */
function NotCreatedDialog({ item, pending, error, onConfirm, onCancel }: { item: UncertainCreate | null; pending: boolean; error: string | null; onConfirm: () => void; onCancel: () => void }) {
  const checkId = useId()
  const [confirmed, setConfirmed] = useState(false)
  return (
    <Dialog open={item !== null} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-md">
        <DialogHeader>
          <DialogTitle>{`了结「${item?.item_name ?? ''}」：没建成`}</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-2 text-sm">
          <p className="text-ink2">{`基线之后新出现的 ${item?.found.length ?? 0} 件都记进审计；之后这个账号的新建不再过这一条。`}</p>
          <label htmlFor={checkId} className="flex min-h-8 items-center gap-2 text-ink select-none">
            <input id={checkId} type="checkbox" checked={confirmed} onChange={(e) => setConfirmed(e.target.checked)} className="size-4 shrink-0 accent-acc" />
            我已在网易开发者平台的网页上确认没有建成
          </label>
          {error && (
            <p role="alert" className="text-bad">
              {error}
            </p>
          )}
        </DialogBody>
        <DialogFooter>
          <Button onClick={onCancel} disabled={pending}>
            取消
          </Button>
          <Button variant="primary" loading={pending} disabled={!confirmed} onClick={onConfirm}>
            没建成
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/**
 * 就是这一件：从基线之后新出现的里选一件（凭地址认出来的、同名的、就是它的在前、默认选上；凭地址认出了一件时别的都灭掉、写出短词）；
 * 确认框写出选中的那件。选的不是认出来的、也不同名的：
 * 多一个必须勾上的选项，离最后一次写不满 24 小时、这次读到的列表不完整时不能选（摆原因）。选的是只凭资源包 md5 认出来的（可能是
 * 另建的）：多一个必须勾上的「我已在网易开发者平台的网页上看过，确实是那次建的」，请求带 confirmed_platform_created。
 */
function MatchedDialog({
  item,
  list,
  now,
  pending,
  error,
  onConfirm,
  onCancel,
}: {
  item: UncertainCreate | null
  list: { complete: boolean; problem: string }
  now: UnixSeconds
  pending: boolean
  error: string | null
  onConfirm: (itemId: string, confirmedSameWork: boolean, confirmedPlatformCreated: boolean) => void
  onCancel: () => void
}) {
  const checkId = useId()
  const platformId = useId()
  const [picked, setPicked] = useState<string | null>(item ? defaultPick(item.found) : null)
  const [confirmed, setConfirmed] = useState(false)
  const [seen, setSeen] = useState(false)
  const choices = item ? selectableFound(item.found) : []
  const chosen = choices.find((x) => x.item_id === picked) ?? null
  const gate = item && chosen ? matchGate(chosen, item, list.complete, now) : null
  return (
    <Dialog open={item !== null} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent className="max-w-lg">
        <DialogHeader>
          <DialogTitle>{`了结「${item?.item_name ?? ''}」：就是这一件`}</DialogTitle>
        </DialogHeader>
        <DialogBody className="flex flex-col gap-2 text-sm">
          <fieldset className="m-0 flex flex-col gap-1 border-0 p-0">
            <legend className="mb-1 text-ink3">那次建成的</legend>
            {choices.map((x) => {
              const tag = matchTag(x.match, x.match_by)
              // 凭地址认出了另一件：这一件不能选
              const blocked = item ? choiceBlock(item.found, x) : ''
              return (
                <label
                  key={x.item_id}
                  aria-label={`${x.name || x.item_id} ${x.item_id}`}
                  className={cn('flex min-h-8 min-w-0 items-center gap-2 rounded-md border border-line px-2.5 py-1.5 select-none has-checked:border-acc', blocked && 'opacity-60')}
                >
                  <input
                    type="radio"
                    name="uncertain-item"
                    value={x.item_id}
                    disabled={blocked !== ''}
                    checked={picked === x.item_id}
                    onChange={() => {
                      setPicked(x.item_id)
                      setConfirmed(false)
                      setSeen(false)
                    }}
                    className="size-4 shrink-0 accent-acc"
                  />
                  <span className="min-w-0 truncate text-ink">{x.name || '（没有名字）'}</span>
                  {x.same_name && <StatusTag tone="warn">同名</StatusTag>}
                  <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
                  <span className="text-xs text-ink3">{listingStatusLabel(x.status)}</span>
                  {blocked && <span className="text-xs text-ink3">{blocked}</span>}
                  <code className="ml-auto shrink-0 font-mono text-xs text-ink3">{itemTail(x.item_id)}</code>
                </label>
              )
            })}
          </fieldset>
          {chosen && <p className="text-ink">{`记成那次建成的就是「${chosen.name || chosen.item_id}」（${chosen.item_id}）。`}</p>}
          {gate?.needsPlatform && chosen?.match_reason && <p className="text-xs break-words text-ink2">{chosen.match_reason}</p>}
          {gate?.needsPlatform && (
            <label htmlFor={platformId} className="flex min-h-8 items-center gap-2 text-ink select-none">
              <input id={platformId} type="checkbox" checked={seen} onChange={(e) => setSeen(e.target.checked)} className="size-4 shrink-0 accent-acc" />
              我已在网易开发者平台的网页上看过，确实是那次建的
            </label>
          )}
          {gate?.needsConfirm && (
            <>
              {(gate.tooSoon || !list.complete) && (
                <div className="flex flex-col gap-1">
                  {gate.tooSoon && (
                    <span className="flex flex-wrap items-baseline gap-x-1.5">
                      <StatusTag tone="bad">{blockLabel('resolve_too_soon')}</StatusTag>
                      <span className="text-xs text-ink2 tabular-nums">
                        最早 <Stamp at={gate.after} now={now} />
                      </span>
                    </span>
                  )}
                  {!list.complete && (
                    <span className="flex flex-wrap items-baseline gap-x-1.5">
                      <StatusTag tone="bad">{blockLabel('list_incomplete')}</StatusTag>
                      <span className="text-xs text-ink2">{list.problem}</span>
                    </span>
                  )}
                </div>
              )}
              <label htmlFor={checkId} className="flex min-h-8 items-center gap-2 text-ink select-none">
                <input id={checkId} type="checkbox" checked={confirmed} disabled={!gate.allowed} onChange={(e) => setConfirmed(e.target.checked)} className="size-4 shrink-0 accent-acc" />
                我已在网易开发者平台的网页上确认那次建成的就是它
              </label>
            </>
          )}
          {error && (
            <p role="alert" className="text-bad">
              {error}
            </p>
          )}
        </DialogBody>
        <DialogFooter>
          <Button onClick={onCancel} disabled={pending}>
            取消
          </Button>
          <Button
            variant="primary"
            loading={pending}
            disabled={!chosen || (gate?.needsConfirm === true && (!gate.allowed || !confirmed)) || (gate?.needsPlatform === true && !seen)}
            onClick={() => chosen && onConfirm(chosen.item_id, gate?.needsConfirm === true, gate?.needsPlatform === true)}
          >
            就是这一件
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 一条：作品名、哪份提交、第一次写、多久了；不能了结的原因；基线之后新出现的作品。 */
function UncertainItem({ item, now, target, busy, onOpen }: { item: UncertainCreate; now: UnixSeconds; target: boolean; busy: boolean; onOpen: (d: 'not_created' | 'matched') => void }) {
  const ref = useRef<HTMLLIElement>(null)
  useEffect(() => {
    if (target) ref.current?.scrollIntoView({ block: 'center' })
  }, [target])
  const split = splitBlockers(item)
  const state = item.submission_state ? stateTag(item.submission_state) : null
  const found = orderedFound(item.found)
  return (
    <li ref={ref} id={`uncertain-${item.id}`} className={cn('flex flex-col gap-2 border-t border-line px-(--panel-x) py-2.5', target && 'bg-sel')}>
      <div className="flex flex-wrap items-center justify-between gap-2">
        <span className="flex min-w-0 flex-wrap items-center gap-x-2.5 gap-y-1 text-sm">
          <span className="font-medium text-ink">{item.item_name}</span>
          <span className="text-xs text-ink3 tabular-nums">{`#${item.id}`}</span>
          {item.submission_id === null ? (
            <DeletedRef>已删除的提交</DeletedRef>
          ) : (
            <Link to={`/uploads/${item.submission_id}`} className="text-link">{`提交 #${item.submission_id}`}</Link>
          )}
          {state && <StatusTag tone={state.tone}>{state.label}</StatusTag>}
          <span className="text-xs text-ink3 tabular-nums">
            第一次写 <Stamp at={item.first_write_at} now={now} />
            {item.last_write_at > item.first_write_at && (
              <>
                {' · 最后一次写 '}
                <Stamp at={item.last_write_at} now={now} />
              </>
            )}
            {ageText(item.age_seconds) && ` · ${ageText(item.age_seconds)}`}
          </span>
        </span>
        <span className="flex flex-wrap items-center gap-1.5">
          <Button size="sm" disabled={busy || !item.can.not_created} onClick={() => onOpen('not_created')}>
            没建成
          </Button>
          <Button size="sm" disabled={busy || !item.can.matched} onClick={() => onOpen('matched')}>
            就是这一件
          </Button>
        </span>
      </div>
      {(split.common.length > 0 || split.notCreated.length > 0 || split.matched.length > 0) && (
        <div className="flex flex-col gap-1">
          {split.common.length > 0 && (
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1">
              <Blockers list={split.common} item={item} now={now} />
            </div>
          )}
          {split.notCreated.length > 0 && (
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1">
              <span className="w-16 shrink-0 text-xs text-ink3">没建成</span>
              <Blockers list={split.notCreated} item={item} now={now} />
            </div>
          )}
          {split.matched.length > 0 && (
            <div className="flex min-w-0 flex-wrap items-baseline gap-x-3 gap-y-1">
              <span className="w-16 shrink-0 text-xs text-ink3">就是这一件</span>
              <Blockers list={split.matched} item={item} now={now} />
            </div>
          )}
        </div>
      )}
      {found.length > 0 ? (
        <ul aria-label={`「${item.item_name}」基线之后新出现的作品`} className="flex flex-col rounded-md border border-line px-2.5">
          {found.map((x) => (
            <FoundRow key={x.item_id} item={x} now={now} />
          ))}
        </ul>
      ) : (
        <p className="text-xs text-ink3">基线之后没有新出现的作品</p>
      )}
    </li>
  )
}

/** 一个网易账号的「未了结的新建」（账号卡片的最下面；上传列表的面板里按账号各一块，title 是账号名）。open 是账号上只查库的个数：为 0 时不去列出。 */
export function UncertainCreates({ accountId, open, title = '未了结的新建' }: { accountId: number; open: number; title?: string }) {
  const can = useAccess()
  const enabled = can('operateWorks') && open > 0
  const list = useUncertainCreates(accountId, enabled)
  const [params] = useSearchParams()
  const target = Number(params.get('uncertain') ?? 0)
  // 总览的待处理链过来（?uncertain_account=账号）：读到之后滚到这个账号
  const targetAccount = Number(params.get('uncertain_account') ?? 0) === accountId
  const sectionRef = useRef<HTMLElement>(null)
  const loaded = list.isSuccess
  useEffect(() => {
    if (targetAccount && loaded) sectionRef.current?.scrollIntoView({ block: 'start' })
  }, [targetAccount, loaded])
  const now = liveNowSeconds()
  const [dialog, setDialog] = useState<{ kind: 'not_created' | 'matched'; item: UncertainCreate } | null>(null)
  const [dialogError, setDialogError] = useState<string | null>(null)
  const resolve = useResolveUncertain(accountId, {
    onError: (error) => {
      if (isApiError(error) && ['already_resolved', 'submission_open', 'list_incomplete', 'same_name_found', 'same_found', 'resolve_too_soon'].includes(error.code)) void list.refetch()
      setDialogError(errorMessage(error, '了结失败'))
    },
  })
  const slow = useDelayed(list.isPending && enabled, 400)
  if (!enabled) return null
  if (list.isError && isApiError(list.error) && (list.error.status === 403 || list.error.status === 404)) return null

  let body: React.ReactNode = null
  if (list.isPending) {
    if (!slow) return null
    body = <p className="px-(--panel-x) py-2 text-sm text-ink3">正在读网易…</p>
  } else if (list.isError) {
    body = (
      <p className="flex flex-wrap items-center gap-2 px-(--panel-x) py-2 text-sm">
        <span className="text-bad">{errorMessage(list.error, '读取失败')}</span>
        <Button size="sm" loading={list.isFetching} onClick={() => void list.refetch()}>
          重试
        </Button>
      </p>
    )
  } else if (list.data.items.length === 0) {
    return null
  }

  const data = list.data
  const run = (input: { decision: 'not_created' | 'matched'; item_id?: string; confirmed_same_work?: boolean; confirmed_platform_created?: boolean }, item: UncertainCreate) => {
    setDialogError(null)
    resolve.mutate(
      {
        id: item.id,
        input:
          input.decision === 'not_created'
            ? { decision: 'not_created', confirmed_not_on_netease: true }
            : {
                decision: 'matched',
                item_id: input.item_id,
                ...(input.confirmed_same_work ? { confirmed_same_work: true } : {}),
                ...(input.confirmed_platform_created ? { confirmed_platform_created: true } : {}),
              },
      },
      {
        onSuccess: () => {
          setDialog(null)
          toast.success(`已了结「${item.item_name}」`)
        },
      },
    )
  }

  return (
    <section ref={sectionRef} aria-label="未了结的新建" className="scroll-mt-2 border-t border-line">
      <div className={cn('flex flex-wrap items-center gap-x-3 gap-y-1 px-(--panel-x) py-2', targetAccount && 'bg-sel')}>
        <h3 className="text-sm font-semibold text-ink">{title}</h3>
        {data && <span className="text-xs text-ink3 tabular-nums">{`${data.items.length} 条`}</span>}
        {data && data.read_at > 0 && (
          <span className="text-xs text-ink3 tabular-nums">
            读于 <Stamp at={data.read_at} now={now} />
          </span>
        )}
        {data && !data.list_complete && (
          <span className="inline-flex flex-wrap items-baseline gap-1.5">
            <StatusTag tone="warn">作品列表不完整</StatusTag>
            <span className="text-xs text-ink2">{data.list_problem}</span>
          </span>
        )}
        {data && (
          <Button size="sm" variant="ghost" className="ml-auto" loading={list.isFetching} onClick={() => void list.refetch()}>
            重新读
          </Button>
        )}
      </div>
      {body}
      {data && data.items.length > 0 && (
        <ul className="flex flex-col">
          {data.items.map((item) => (
            <UncertainItem
              key={item.id}
              item={item}
              now={now}
              target={item.id === target}
              busy={resolve.isPending}
              onOpen={(kind) => {
                setDialogError(null)
                setDialog({ kind, item })
              }}
            />
          ))}
        </ul>
      )}
      <NotCreatedDialog
        key={dialog?.kind === 'not_created' ? `nc-${dialog.item.id}` : 'nc-closed'}
        item={dialog?.kind === 'not_created' ? dialog.item : null}
        pending={resolve.isPending}
        error={dialogError}
        onCancel={() => setDialog(null)}
        onConfirm={() => dialog && run({ decision: 'not_created' }, dialog.item)}
      />
      <MatchedDialog
        key={dialog?.kind === 'matched' ? `mt-${dialog.item.id}` : 'mt-closed'}
        item={dialog?.kind === 'matched' ? dialog.item : null}
        list={{ complete: data?.list_complete ?? false, problem: data?.list_problem ?? '' }}
        now={now}
        pending={resolve.isPending}
        error={dialogError}
        onCancel={() => setDialog(null)}
        onConfirm={(itemId, confirmedSameWork, confirmedPlatformCreated) =>
          dialog && run({ decision: 'matched', item_id: itemId, confirmed_same_work: confirmedSameWork, confirmed_platform_created: confirmedPlatformCreated }, dialog.item)
        }
      />
    </section>
  )
}

/**
 * 上传列表顶上的入口：只查库的汇总 total > 0、本人有 works.operate 时一条「未了结的新建 N 条」（各账号几条），点开是按账号分组的面板
 * （每个账号一块，打开时才去列出，会读网易）。地址栏带 ?uncertain=编号 时（提交详情链过来）直接打开、定位到那一条；关上时去掉它。
 */
export function UncertainCreatesEntry() {
  const can = useAccess()
  const enabled = can('operateWorks')
  const summary = useUncertainSummary(enabled)
  const [params, setParams] = useSearchParams()
  const linked = params.has('uncertain') || params.has('uncertain_account')
  const [opened, setOpened] = useState(false)
  const open = opened || linked
  const data = summary.data
  if (!enabled || !data) return null
  // 链过来、但已经都了结了：照样打开（面板里写都已了结），免得点了没反应
  if (data.total === 0 && !linked) return null
  const close = () => {
    setOpened(false)
    if (linked)
      setParams(
        (prev) => {
          const next = new URLSearchParams(prev)
          next.delete('uncertain')
          next.delete('uncertain_account')
          return next
        },
        { replace: true, preventScrollReset: true },
      )
  }
  return (
    <>
      {data.total > 0 && (
        <button
          type="button"
          onClick={() => setOpened(true)}
          className="flex w-full min-w-0 flex-wrap items-center gap-x-3 gap-y-1 rounded-md border border-warn/40 bg-warnbg/50 px-(--panel-x) py-2 text-left text-sm hover:bg-warnbg"
        >
          <span className="font-medium text-warn">{`未了结的新建 ${data.total} 条`}</span>
          <span className="flex flex-wrap gap-x-3 text-xs">
            {data.accounts.map((a) => (
              <span key={a.account_id} className="inline-flex items-baseline gap-1">
                <span className="text-ink2">{a.account_label}</span>
                <span className="font-medium text-ink tabular-nums">{`${a.open} 条`}</span>
              </span>
            ))}
          </span>
        </button>
      )}
      <Dialog open={open} onOpenChange={(next) => !next && close()}>
        <DialogContent className="max-w-3xl">
          <DialogHeader>
            <DialogTitle>{`未了结的新建 · ${data.total} 条`}</DialogTitle>
          </DialogHeader>
          <DialogBody className="flex flex-col p-0 pb-2">
            {data.accounts.length === 0 && <p className="px-(--panel-x) py-3 text-sm text-ink3">都已了结</p>}
            {data.accounts.map((a) => (
              <UncertainCreates key={a.account_id} accountId={a.account_id} open={a.open} title={a.account_label} />
            ))}
          </DialogBody>
        </DialogContent>
      </Dialog>
    </>
  )
}
