import { useEffect, useMemo, useRef, useState } from 'react'
import type * as React from 'react'
import { useBlocker } from 'react-router'

import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'

import { DialogFormContext, GuardContext, blockReason, useUnsavedGuard, type GuardEntry, type GuardRegistry } from './use-unsaved-guard'

/*
 * 未保存的修改的确认和拦截（规则、登记见 use-unsaved-guard.ts）：
 * - DiscardDialog：「放弃未保存的修改？」「放弃」「继续编辑」，焦点在「继续编辑」；
 * - UnsavedGuardProvider：外壳里放一个；有登记了的表单时才挂上唯一的导航拦截和关标签页、刷新时浏览器自己的提示；
 * - GuardedDialog：带表单的对话框用它代替 <Dialog>，点遮罩、Esc、关闭、返回手势时，改过就先问，提交中不让关。
 */

/** 「放弃未保存的修改？」一句，两个按钮。打开时焦点在「继续编辑」。 */
export function DiscardDialog({ open, onDiscard, onKeep }: { open: boolean; onDiscard: () => void; onKeep: () => void }) {
  const keep = useRef<HTMLButtonElement>(null)
  return (
    <Dialog open={open} onOpenChange={(next) => !next && onKeep()}>
      <DialogContent compact className="max-w-sm" initialFocus={keep} showCloseButton={false}>
        <DialogHeader className="border-b-0 pr-5 pb-1">
          <DialogTitle>放弃未保存的修改？</DialogTitle>
        </DialogHeader>
        <DialogFooter className="border-t-0">
          <Button variant="danger" onClick={onDiscard}>
            放弃
          </Button>
          <Button ref={keep} variant="primary" onClick={onKeep}>
            继续编辑
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}

/** 外壳里唯一的导航拦截：只在有登记了的表单时挂上（react-router 一次只认一个 useBlocker）。 */
function NavigationGuard({ entries }: { entries: readonly GuardEntry[] }) {
  const latest = useRef(entries)
  useEffect(() => {
    latest.current = entries
  })
  const [reason, setReason] = useState<'pop' | 'dirty' | null>(null)
  const blocker = useBlocker(({ currentLocation, nextLocation, historyAction }) => {
    const why = blockReason(latest.current, { historyAction, current: currentLocation, next: nextLocation })
    if (why) setReason(why)
    return why !== null
  })
  const dirty = entries.some((e) => e.dirty)

  // 关标签页、刷新：浏览器自己的提示（改不了文字）
  useEffect(() => {
    if (!dirty) return
    const warn = (event: BeforeUnloadEvent) => event.preventDefault()
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [dirty])

  // 后退时有开着的对话框：地址不变，交给最上面那个对话框（等于点了关闭）
  useEffect(() => {
    if (blocker.state !== 'blocked' || reason !== 'pop') return
    blocker.reset()
    latest.current.findLast((e) => e.onPop !== null)?.onPop?.()
  }, [blocker, reason])

  return <DiscardDialog open={blocker.state === 'blocked' && reason === 'dirty'} onDiscard={() => blocker.proceed?.()} onKeep={() => blocker.reset?.()} />
}

/** 放在外壳里、包住页面：页面和对话框里的表单在这里登记。 */
export function UnsavedGuardProvider({ children }: { children: React.ReactNode }) {
  const [entries, setEntries] = useState<ReadonlyMap<string, GuardEntry>>(() => new Map())
  const registry = useMemo<GuardRegistry>(
    () => ({
      set: (id, entry) =>
        setEntries((prev) => {
          if (!entry && !prev.has(id)) return prev
          const next = new Map(prev)
          if (entry) next.set(id, entry)
          else next.delete(id)
          return next
        }),
    }),
    [],
  )
  const list = [...entries.values()]
  return (
    <GuardContext value={registry}>
      {children}
      {list.length > 0 && <NavigationGuard entries={list} />}
    </GuardContext>
  )
}

type GuardedDialogProps = Omit<React.ComponentProps<typeof Dialog>, 'onOpenChange' | 'children' | 'open'> & {
  open: boolean
  children: React.ReactNode
  /** 真的关掉（没改过，或者选了「放弃」）。 */
  onClose: () => void
  /** 由里面的 DialogTrigger 打开时。 */
  onOpen?: () => void
}

/**
 * 带表单的对话框：代替 <Dialog open onOpenChange>。里面的表单用 useDialogForm({ dirty, busy }) 报告状态；
 * 点遮罩、Esc、关闭、手机的返回手势：提交中不理，改过就问「放弃未保存的修改？」，没改过直接关。
 */
export function GuardedDialog({ open, onClose, onOpen, children, ...props }: GuardedDialogProps) {
  const [form, setForm] = useState({ dirty: false, busy: false })
  const [asking, setAsking] = useState(false)
  const attempt = () => {
    if (form.busy) return
    if (form.dirty) setAsking(true)
    else onClose()
  }
  useUnsavedGuard({ dirty: open && form.dirty, onPop: open ? attempt : undefined })
  const latest = useRef(attempt)
  useEffect(() => {
    latest.current = attempt
  })
  const context = useMemo(() => ({ report: setForm, requestClose: () => latest.current() }), [])
  return (
    <DialogFormContext value={context}>
      <Dialog open={open} onOpenChange={(next) => (next ? onOpen?.() : attempt())} {...props}>
        {children}
        <DiscardDialog
          open={open && asking}
          onDiscard={() => {
            setAsking(false)
            onClose()
          }}
          onKeep={() => setAsking(false)}
        />
      </Dialog>
    </DialogFormContext>
  )
}
