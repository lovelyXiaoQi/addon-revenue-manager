import { createContext, use, useEffect, useId, useLayoutEffect, useRef } from 'react'

/*
 * 未保存的修改：表单（对话框里的、页面上的）改过东西时，关闭、站内跳转、刷新或关标签页之前先问一句（components/app/unsaved-guard.tsx
 * 的 DiscardDialog）。外壳里只有一个导航拦截（react-router 一次只认一个 useBlocker），表单在这里登记自己的状态：
 *
 *   页面上的表单：useUnsavedGuard({ dirty })                    ——跳到别的页面、换标签页、刷新时问
 *   对话框里的表单：外面用 <GuardedDialog>，里面 useDialogForm({ dirty, busy }) ——点遮罩、Esc、关闭、返回手势时问
 *
 * 规则（leavesPage、跟 react-router 无关的部分在这里，node --test 直接测）。
 */

/** 一个登记了的表单：改没改过；开着的对话框还要接「返回」（手机的返回手势、浏览器的后退等于取消）。 */
export type GuardEntry = { dirty: boolean; onPop: (() => void) | null }

export type GuardRegistry = { set: (id: string, entry: GuardEntry | null) => void }

export const GuardContext = createContext<GuardRegistry | null>(null)

/**
 * 对话框里的表单和外层 GuardedDialog 之间：report 报告改没改过、是不是正在提交（提交中照旧不让关）；requestClose 是表单自己的
 * 「取消」按钮用的（同点关闭：改过先问）。
 */
export const DialogFormContext = createContext<{ report: (state: { dirty: boolean; busy: boolean }) => void; requestClose: () => void } | null>(null)

/**
 * 这次跳转算不算离开了表单：换了页面（路径变了），或者换了标签页（?tab= 变了）。别的查询参数（排序、筛选）不算——
 * 表单还在。
 */
export function leavesPage(current: { pathname: string; search: string }, next: { pathname: string; search: string }): boolean {
  if (current.pathname !== next.pathname) return true
  return new URLSearchParams(current.search).get('tab') !== new URLSearchParams(next.search).get('tab')
}

/**
 * 拦下来的跳转该怎么处理：后退（POP）而且有开着的对话框——关对话框（有改动就先问），地址不变；
 * 页面上有改过的表单、要离开这一页——问「放弃未保存的修改？」；别的不拦。对话框里的表单不在这里拦跳转：对话框开着时点不到
 * 别的链接，跳转只会是它自己提交成功之后（这时不该拦）；它改没改过只管关标签页、刷新时浏览器的提示。
 */
export function blockReason(
  entries: readonly GuardEntry[],
  nav: { historyAction: string; current: { pathname: string; search: string }; next: { pathname: string; search: string } },
): 'pop' | 'dirty' | null {
  if (nav.historyAction === 'POP' && entries.some((e) => e.onPop !== null)) return 'pop'
  if (entries.some((e) => e.dirty && e.onPop === null) && leavesPage(nav.current, nav.next)) return 'dirty'
  return null
}

/**
 * 在外壳里登记一个表单：dirty 改过没保存；onPop 给开着的对话框用（后退等于取消）。不在外壳里（登录页之类）时什么也不做。
 */
export function useUnsavedGuard({ dirty, onPop }: { dirty: boolean; onPop?: () => void }) {
  const registry = use(GuardContext)
  const id = useId()
  const pop = useRef(onPop)
  useEffect(() => {
    pop.current = onPop
  })
  const hasPop = onPop !== undefined
  // 同步登记（布局阶段）：刚打完字马上点关闭、按 Esc 时也已经算改过
  useLayoutEffect(() => {
    if (!registry || (!dirty && !hasPop)) return
    registry.set(id, { dirty, onPop: hasPop ? () => pop.current?.() : null })
    return () => registry.set(id, null)
  }, [registry, id, dirty, hasPop])
}

/** 对话框里的表单报告自己的状态（外层是 GuardedDialog 时）；返回表单自己的「取消」该调的（改过先问）。 */
export function useDialogForm({ dirty, busy = false }: { dirty: boolean; busy?: boolean }): { requestClose: () => void } {
  const context = use(DialogFormContext)
  const report = context?.report
  // 同步报告（布局阶段）：刚打完字马上按 Esc 也已经算改过
  useLayoutEffect(() => {
    report?.({ dirty, busy })
  }, [report, dirty, busy])
  useEffect(() => () => report?.({ dirty: false, busy: false }), [report])
  return { requestClose: context?.requestClose ?? noop }
}

function noop() {}

/**
 * 表单改过没有：把当前值和打开时的值各自序列化后比较（键的先后不影响；字符串首尾空白算改动，免得漏）。
 * 值里只放可序列化的东西（字符串、数字、布尔、数组、普通对象）。
 */
export function formChanged(initial: unknown, current: unknown): boolean {
  return stableJson(initial) !== stableJson(current)
}

function stableJson(value: unknown): string {
  return JSON.stringify(value, (_key, v: unknown) => {
    if (v && typeof v === 'object' && !Array.isArray(v)) {
      return Object.fromEntries(Object.entries(v as Record<string, unknown>).toSorted(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
    }
    return v
  })
}
