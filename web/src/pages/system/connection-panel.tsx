import { useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { useEffect, useId, useState } from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { sampleConnectionScenarios } from '@/api/endpoints/netease-connection'
import { errorMessage, isApiError } from '@/api/http'
import { neteaseConnectionQuery, useTestNeteaseConnection, useUpdateNeteaseConnection } from '@/api/queries/netease-connection'
import { useAccess } from '@/app/access'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { StateLine } from '@/components/app/empty-state'
import { FormError } from '@/components/app/form-field'
import { Panel, PanelFooter, PanelHeader } from '@/components/app/panel'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { useUnsavedGuard } from '@/components/app/use-unsaved-guard'
import { Button } from '@/components/ui/button'
import { UnitInput } from '@/components/ui/input'
import { Skeleton } from '@/components/ui/skeleton'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import type { Egress, EgressTest, NeteaseConnection } from '@/types/netease-connection'

import { EGRESS_LABEL, egressPlan, intervalPlan, parseInterval, probeText, recentlySwitched, shortReason } from './connection-model'

/*
 * 网易连接（拉取计划页的「计划」里；没有 sync.manage、只有 settings.netease 的人在网易账号页看到）：
 * - 出口：直连 / 经中转两段，旁边中转地址、刚切换的标记，下面经现在的出口最近一次成功、失败（原因）；没配置中转时经中转不可选。
 *   切换先确认（后果一句），再由请求层要身份确认。
 * - 测试：两条出口各测一次，并排写耗时或失败原因；429 时按 retry_after 置灰、倒数。
 * - 请求间隔：毫秒，范围写在框后，能恢复默认；保存先确认（比默认值小时多一句后果），再要身份确认。
 * 只有 settings.netease 的人能改、能测；只有 sync.manage 的人只看。
 */

/** 一行：名字、内容（窄屏上下排）。 */
const ROW = 'grid grid-cols-1 gap-x-4 gap-y-1.5 border-b border-line py-2.5 last:border-b-0 sm:grid-cols-[6rem_minmax(0,1fr)]'

/** 倒数（秒）：start(n) 起数，每秒减 1，到 0 停。 */
function useCountdown(): [number, (seconds: number) => void] {
  const [left, setLeft] = useState(0)
  useEffect(() => {
    if (left <= 0) return
    const timer = window.setTimeout(() => setLeft((n) => Math.max(0, n - 1)), 1000)
    return () => window.clearTimeout(timer)
  }, [left])
  return [left, setLeft]
}

function EgressRow({ conn, canEdit, now, onSwitch }: { conn: NeteaseConnection; canEdit: boolean; now: number; onSwitch: (to: Egress) => void }) {
  const labelId = useId()
  return (
    <div className={ROW}>
      <span id={labelId} className="text-sm text-ink sm:pt-1">
        出口
      </span>
      <div className="flex min-w-0 flex-col gap-1.5">
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
          <ToggleGroup<Egress>
            aria-labelledby={labelId}
            aria-label="出口"
            size="sm"
            value={conn.egress}
            onValueChange={(next) => {
              if (next && next !== conn.egress) onSwitch(next)
            }}
          >
            <ToggleGroupItem value="direct" disabled={!canEdit && conn.egress !== 'direct'}>
              {EGRESS_LABEL.direct}
            </ToggleGroupItem>
            <ToggleGroupItem value="relay" disabled={!conn.relay_configured || (!canEdit && conn.egress !== 'relay')}>
              {EGRESS_LABEL.relay}
            </ToggleGroupItem>
          </ToggleGroup>
          {conn.relay_configured ? (
            <code className="font-mono text-xs text-ink2">{conn.relay_addr}</code>
          ) : (
            <span className="text-xs text-ink3">未配置中转</span>
          )}
          {recentlySwitched(conn, now) && <StatusTag tone="warn">刚切换</StatusTag>}
        </div>
        <p className="flex flex-wrap gap-x-4 gap-y-0.5 text-xs text-ink3 tabular-nums">
          <span>
            最近成功 <span className="text-ink2">{conn.last_ok_at ? <Stamp at={conn.last_ok_at} now={now} /> : '—'}</span>
          </span>
          {conn.last_fail_at > 0 && (
            <span className="min-w-0">
              最近失败 <Stamp at={conn.last_fail_at} now={now} className="text-bad" />
              {conn.last_fail_reason && (
                <span className="ml-1.5 break-all text-bad" title={conn.last_fail_reason}>
                  {shortReason(conn.last_fail_reason)}
                </span>
              )}
            </span>
          )}
        </p>
        {conn.relay_configured && conn.relay_hosts.length > 0 && (
          <p className="text-xs text-ink3">
            经中转的主机 <span className="font-mono break-all text-ink2">{conn.relay_hosts.join('、')}</span>
          </p>
        )}
      </div>
    </div>
  )
}

/** 测试：两条出口并排。 */
function TestRow({ now }: { now: number }) {
  const [result, setResult] = useState<EgressTest | null>(null)
  const [problem, setProblem] = useState<string | null>(null)
  const [wait, startWait] = useCountdown()
  const test = useTestNeteaseConnection({
    onError: (error) => {
      if (isApiError(error) && error.status === 429) {
        startWait(Math.max(1, error.retryAfter ?? 60))
        setProblem(null)
      } else setProblem(errorMessage(error, '测试失败'))
    },
  })
  return (
    <div className={ROW}>
      <span className="text-sm text-ink sm:pt-1">测试</span>
      <div className="flex min-w-0 flex-col gap-1.5">
        <div className="flex flex-wrap items-center gap-x-3 gap-y-1.5">
          <Button
            size="sm"
            loading={test.isPending}
            disabled={wait > 0}
            onClick={() => {
              setProblem(null)
              test.mutate(undefined, { onSuccess: setResult })
            }}
          >
            {test.isPending ? '测试中' : '测试'}
          </Button>
          {wait > 0 && <span className="text-xs text-ink3 tabular-nums">{`${wait} 秒后可再测`}</span>}
          {result && !test.isPending && <Stamp at={result.tested_at} now={now} className="text-xs text-ink3" />}
          {problem && (
            <span role="alert" className="text-xs text-bad">
              {problem}
            </span>
          )}
        </div>
        {result && (
          <ul aria-label="测试结果" className={cn('grid grid-cols-1 gap-2 sm:grid-cols-2', test.isPending && 'opacity-60')}>
            {result.results.map((r) => (
              <li key={r.egress} className="flex min-w-0 flex-col gap-0.5 rounded-md border border-line px-2.5 py-1.5">
                <span className="flex items-center justify-between gap-2">
                  <span className="text-sm text-ink">{EGRESS_LABEL[r.egress]}</span>
                  <StatusTag tone={r.ok ? 'ok' : 'bad'}>{r.ok ? '连通' : '失败'}</StatusTag>
                </span>
                <span className={cn('text-sm tabular-nums break-words', r.ok ? 'text-ink' : 'text-bad')} title={r.ok ? `HTTP ${r.status}` : r.error}>
                  {probeText(r)}
                </span>
              </li>
            ))}
          </ul>
        )}
      </div>
    </div>
  )
}

/** 请求间隔：毫秒；能改的人有恢复默认、保存。 */
function IntervalRow({
  conn,
  canEdit,
  onSave,
  saving,
  error,
}: {
  conn: NeteaseConnection
  canEdit: boolean
  onSave: (value: number) => void
  saving: boolean
  error: string | null
}) {
  const id = useId()
  const [text, setText] = useState(String(conn.min_interval_ms))
  const [seen, setSeen] = useState(conn.min_interval_ms)
  const [local, setLocal] = useState<string | null>(null)
  // 存好了、或别处改了：框里换成新的值
  if (conn.min_interval_ms !== seen) {
    setSeen(conn.min_interval_ms)
    setText(String(conn.min_interval_ms))
    setLocal(null)
  }
  const dirty = text.trim() !== String(conn.min_interval_ms)
  // 改过没保存：跳页、换标签页、刷新先问
  useUnsavedGuard({ dirty })
  const shown = local ?? error
  const range = `${conn.min_interval_min_ms}–${conn.min_interval_max_ms}`
  const submit = () => {
    const parsed = parseInterval(text, conn)
    if (!parsed.ok) {
      setLocal(parsed.message)
      return
    }
    setLocal(null)
    onSave(parsed.value)
  }
  return (
    <div className={ROW}>
      <label htmlFor={id} className="text-sm text-ink sm:pt-1.5">
        请求间隔
      </label>
      <div className="flex min-w-0 flex-col gap-1">
        {canEdit ? (
          <form
            noValidate
            className="flex flex-wrap items-center gap-x-3 gap-y-1.5"
            onSubmit={(event) => {
              event.preventDefault()
              if (!saving && dirty) submit()
            }}
          >
            <UnitInput
              id={id}
              unit="毫秒"
              inputMode="numeric"
              autoComplete="off"
              value={text}
              readOnly={saving}
              aria-invalid={shown ? true : undefined}
              aria-describedby={shown ? `${id}-error` : `${id}-range`}
              onChange={(event) => {
                setText(event.target.value.replace(/[^\d]/g, '').slice(0, 6))
                setLocal(null)
              }}
              containerClassName="w-32"
              className="pr-12! text-right"
            />
            <span id={`${id}-range`} className="text-xs text-ink3 tabular-nums">
              {range}
            </span>
            {text.trim() !== String(conn.min_interval_default_ms) && (
              <Button
                size="xs"
                variant="ghost"
                onClick={() => {
                  setText(String(conn.min_interval_default_ms))
                  setLocal(null)
                }}
              >
                {`恢复默认 ${conn.min_interval_default_ms}`}
              </Button>
            )}
            {dirty && (
              <>
                <Button type="submit" size="sm" variant="primary" loading={saving}>
                  保存
                </Button>
                <span className="text-xs text-ink3 tabular-nums">{`已存 ${conn.min_interval_ms}`}</span>
              </>
            )}
          </form>
        ) : (
          <p className="flex h-8 items-center gap-2 text-sm text-ink tabular-nums">
            {`${conn.min_interval_ms} 毫秒`}
            {conn.min_interval_ms !== conn.min_interval_default_ms && <span className="text-xs text-ink3">{`默认 ${conn.min_interval_default_ms}`}</span>}
          </p>
        )}
        {shown && (
          <p id={`${id}-error`} role="alert" className="text-xs text-bad">
            {shown}
          </p>
        )}
      </div>
    </div>
  )
}

/** 示例里切换几种状态（只在开发服务器的示例模式里）。 */
function SampleScenarios({ onSwitch }: { onSwitch: () => void }) {
  const [control] = useState(sampleConnectionScenarios)
  const [current, setCurrent] = useState(control?.current)
  if (!control) return null
  return (
    <PanelFooter className="flex flex-wrap items-center gap-1.5">
      <span>示例状态</span>
      {control.list.map((s) => (
        <button
          key={s.key}
          type="button"
          aria-pressed={current === s.key}
          onClick={() => {
            control.set(s.key)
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

type Pending = { kind: 'egress'; to: Egress } | { kind: 'interval'; value: number }

export function ConnectionPanel({ className }: { className?: string }) {
  const can = useAccess()
  const canEdit = can('accounts')
  const conn = useQuery(neteaseConnectionQuery())
  const now = liveNowSeconds()
  const [pending, setPending] = useState<Pending | null>(null)
  const [shownPending, setShownPending] = useState<Pending | null>(pending)
  if (pending && pending !== shownPending) setShownPending(pending)
  const [problem, setProblem] = useState<string | null>(null)
  const [fieldError, setFieldError] = useState<string | null>(null)
  const update = useUpdateNeteaseConnection({
    onError: (error) => {
      if (isApiError(error) && (error.code === 'bad_min_interval_ms' || error.code === 'invalid_input')) {
        setFieldError(errorMessage(error))
        setPending(null)
        return
      }
      setProblem(errorMessage(error, '保存失败'))
    },
  })

  const data = conn.data
  const plan = shownPending
    ? shownPending.kind === 'egress'
      ? { ...egressPlan(shownPending.to), confirm: '切换' }
      : {
          ...(data ? intervalPlan(data, shownPending.value) : { title: '', consequence: '' }),
          confirm: '保存',
        }
    : { title: '', consequence: '', confirm: '' }

  return (
    <Panel className={className}>
      <PanelHeader title="网易连接" />
      {conn.isPending ? (
        <div aria-busy="true" className="flex flex-col gap-3 px-(--panel-x) py-3">
          <span className="sr-only">正在读取网易连接</span>
          {[0, 1, 2].map((i) => (
            <Skeleton key={i} className="h-8" />
          ))}
        </div>
      ) : !data ? (
        <StateLine
          kind="error"
          action={
            <Button size="sm" onClick={() => void conn.refetch()}>
              重试
            </Button>
          }
        >
          {errorMessage(conn.error, '读取网易连接失败')}
        </StateLine>
      ) : (
        <div className="flex flex-col px-(--panel-x)">
          <div className="flex flex-col">
            <EgressRow
              conn={data}
              canEdit={canEdit}
              now={now}
              onSwitch={(to) => {
                setProblem(null)
                setPending({ kind: 'egress', to })
              }}
            />
            {canEdit && <TestRow now={now} />}
            <IntervalRow
              conn={data}
              canEdit={canEdit}
              saving={update.isPending && pending?.kind === 'interval'}
              error={fieldError}
              onSave={(value) => {
                setProblem(null)
                setFieldError(null)
                setPending({ kind: 'interval', value })
              }}
            />
          </div>
          <FormError className={pending === null && problem ? 'mb-2' : undefined} message={pending === null ? problem : null} />
        </div>
      )}
      <SampleScenarios onSwitch={() => void conn.refetch()} />
      <ConfirmDialog
        open={pending !== null}
        title={plan.title}
        consequence={plan.consequence}
        confirmLabel={plan.confirm}
        danger={shownPending?.kind === 'egress'}
        pending={update.isPending}
        error={pending ? problem : null}
        onCancel={() => {
          setPending(null)
          setProblem(null)
        }}
        onConfirm={() => {
          if (!pending) return
          setProblem(null)
          const patch = pending.kind === 'egress' ? { egress: pending.to } : { min_interval_ms: pending.value }
          update.mutate(patch, {
            onSuccess: (next) => {
              setPending(null)
              toast.success(pending.kind === 'egress' ? `出口已切换为${EGRESS_LABEL[next.egress]}` : `请求间隔已改为 ${next.min_interval_ms} 毫秒`)
            },
          })
        }}
      />
    </Panel>
  )
}
