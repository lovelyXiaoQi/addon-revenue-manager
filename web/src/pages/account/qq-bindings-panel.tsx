import { useCallback, useEffect, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { liveNowSeconds } from '@/api/clock'
import { errorMessage, isApiError } from '@/api/http'
import { useCreateQqBindCode, useDeleteQqBinding, useQqBindings } from '@/api/queries/auth'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { StateLine } from '@/components/app/empty-state'
import { FormError } from '@/components/app/form-field'
import { Panel, PanelHeader } from '@/components/app/panel'
import { Stamp } from '@/components/app/stamp'
import { Button } from '@/components/ui/button'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { formatCountdown } from '@/lib/format'
import type { QqBinding } from '@/types/auth'

import { errorCodeShown } from './account-model'
import { copyText } from '@/components/app/clipboard'
import { QQ_CODE_WARN_MS, newBindings, qqBindSentence, qqCodeDeadline, qqSceneLabel } from './qq-model'

/** 生成了、还在等人用的绑定码：码、本机时钟上的截止时刻（毫秒）、生成那一刻已有的绑定。 */
type ActiveCode = { code: string; deadline: number; known: ReadonlySet<number> }

/**
 * 绑定码、倒计时和群里要发的那一句。每秒走一下倒计时，到点 onExpire（区块回到初始状态）。
 * 码只在这个组件的上级状态里，不进查询缓存、不存储。
 */
function CodeRow({ active, onExpire }: { active: ActiveCode; onExpire: () => void }) {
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

  const copy = async (event: React.MouseEvent<HTMLElement>) => {
    if (await copyText(active.code, event.currentTarget)) toast.success('已复制绑定码')
  }

  return (
    <div className="flex flex-col gap-2 border-b border-line px-(--panel-x) py-3">
      <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
        <span className="flex items-center gap-2">
          <code aria-label="绑定码" className="font-mono text-xl tracking-[0.2em] text-ink tabular-nums select-all">
            {active.code}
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
      <code className="w-fit rounded-md border border-line bg-bg px-2.5 py-1 font-mono text-sm text-ink select-all">{qqBindSentence(active.code)}</code>
    </div>
  )
}


/**
 * 「QQ 绑定」：本人绑过的 QQ（场景、昵称、绑定时间、解绑），和生成一次性绑定码（5 分钟有效，再生成作废旧的）。
 * 有码在等人用时每 3 秒、切回标签页时取一次绑定列表；出现新的绑定就收起码。码过期区块回到初始状态。解绑先确认。
 */
export function QqBindingsPanel() {
  const [active, setActive] = useState<ActiveCode | null>(null)
  const [problem, setProblem] = useState<{ message: string; code: string | null } | null>(null)
  const [unbinding, setUnbinding] = useState<QqBinding | null>(null)
  const [unbindError, setUnbindError] = useState<string | null>(null)
  /** 最近一次用码绑上的那一条（提示一次「已绑定」）。 */
  const [boundId, setBoundId] = useState<number | null>(null)
  const bindings = useQqBindings(active !== null)
  const list = bindings.data ?? []
  const now = liveNowSeconds()

  const create = useCreateQqBindCode({
    onError: (error) => setProblem({ message: errorMessage(error, '生成绑定码失败'), code: isApiError(error) ? errorCodeShown(error.code) : null }),
  })
  const remove = useDeleteQqBinding({
    onError: (error) => {
      setUnbindError(errorMessage(error, '解绑失败'))
      // 已经不在了（别处解绑过）：列表换成最新的
      if (isApiError(error) && error.code === 'not_found') void bindings.refetch()
    },
  })

  // 码用掉了（出现了生成那一刻没有的绑定）：收起码、不再轮询（渲染时就改，不多等一轮）
  const used = active && bindings.data ? newBindings(active.known, bindings.data)[0] : undefined
  if (used) {
    setActive(null)
    setBoundId(used.id)
  }
  useEffect(() => {
    if (boundId !== null) toast.success('QQ 已绑定')
  }, [boundId])

  const generate = () => {
    setProblem(null)
    create.mutate(undefined, {
      onSuccess: (result) => {
        const receivedAt = Date.now()
        create.reset()
        setActive({ code: result.code, deadline: qqCodeDeadline(result.expires_in, receivedAt), known: new Set(list.map((b) => b.id)) })
      },
    })
  }
  const expire = useCallback(() => setActive(null), [])

  let body: React.ReactNode
  if (bindings.isPending) {
    body = <StateLine kind="loading">正在读取 QQ 绑定…</StateLine>
  } else if (bindings.isError && list.length === 0) {
    const code = isApiError(bindings.error) ? bindings.error.code : ''
    body = (
      <StateLine
        kind="error"
        action={
          <Button size="sm" onClick={() => bindings.refetch()} loading={bindings.isFetching}>
            重试
          </Button>
        }
      >
        读取 QQ 绑定失败{code ? `（${code}）` : ''}
      </StateLine>
    )
  } else if (list.length === 0) {
    body = active ? null : <StateLine>没有 QQ 绑定</StateLine>
  } else {
    body = (
      <Table density="compact">
        <TableCaption>QQ 绑定</TableCaption>
        <TableHeader>
          <TableRow>
            <TableHead>场景</TableHead>
            <TableHead>昵称</TableHead>
            <TableHead>绑定时间</TableHead>
            <TableHead className="w-0">
              <span className="sr-only">操作</span>
            </TableHead>
          </TableRow>
        </TableHeader>
        <TableBody>
          {list.map((b) => (
            <TableRow key={b.id}>
              <TableRowHeader className="font-normal">{qqSceneLabel(b.scene)}</TableRowHeader>
              <TableCell className={b.nickname ? 'max-w-56 truncate text-ink' : 'text-ink3'} title={b.nickname || undefined}>
                {b.nickname || '—'}
              </TableCell>
              <TableCell className="text-ink2">
                <Stamp at={b.created_at} now={now} />
              </TableCell>
              <TableCell className="text-right">
                <Button
                  size="xs"
                  disabled={remove.isPending}
                  onClick={() => {
                    setUnbindError(null)
                    setUnbinding(b)
                  }}
                  aria-label={`解绑：${qqSceneLabel(b.scene)}${b.nickname ? `，${b.nickname}` : ''}`}
                >
                  解绑
                </Button>
              </TableCell>
            </TableRow>
          ))}
        </TableBody>
      </Table>
    )
  }

  return (
    <Panel>
      <PanelHeader
        title="QQ 绑定"
        description={bindings.data ? <span className="tabular-nums">{list.length}</span> : undefined}
        actions={
          <Button size="sm" loading={create.isPending} onClick={generate}>
            {active ? '重新生成' : '生成绑定码'}
          </Button>
        }
      />
      {problem && <FormError message={problem.message} code={problem.code} className="px-(--panel-x) pt-3" />}
      {active && <CodeRow key={active.deadline} active={active} onExpire={expire} />}
      {body}
      <ConfirmDialog
        open={unbinding !== null}
        title="解除 QQ 绑定"
        consequence={`${unbinding?.nickname ? `「${unbinding.nickname}」` : '这个 QQ'}在群里 @机器人 将不能再查询本账号的数据。`}
        confirmLabel="解绑"
        danger
        pending={remove.isPending}
        error={unbindError}
        onCancel={() => setUnbinding(null)}
        onConfirm={() => {
          if (!unbinding) return
          setUnbindError(null)
          remove.mutate(unbinding.id, {
            onSuccess: () => {
              setUnbinding(null)
              toast.success('已解绑')
            },
          })
        }}
      />
    </Panel>
  )
}
