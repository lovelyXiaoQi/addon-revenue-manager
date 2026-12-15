import { useEffect, useState } from 'react'

import { DURATION_MS } from './tokens'

/*
 * 记住列表里哪些是用户亲手做的增删（给 ./list.tsx 的 AnimatedRows、AnimatedRow）。新增、删除的请求都在对话框里，对话框等列表
 * 重新取回来才关（请求的 onSuccess 会等刷新），所以按对话框开没开着来判断：
 * - adding：新增的对话框开着。开着的时候、关掉之后再等一会儿，单独新出现的那一个编号算亲手新增的；一次出现好几个的是翻页、
 *   筛选、头一次取回来，不算。轮询、翻页、筛选带来的新编号都不算；
 * - removing：删除的确认对话框开着，要删的是这一个。它离开列表时淡出收起；对话框关了过一会儿忘掉（取消了的，之后因为翻页、
 *   筛选离开时照常瞬时）。
 * 知道新编号的（上传完回答了文件）用 expectAdded(id)；亲手改了、行还在的（吊销）用 markChanged(id)：都高亮一次。
 */

export type Key = string | number

export type UserListChanges<K extends Key> = {
  /** 亲手删掉的（给 AnimatedRows）。 */
  removed: ReadonlySet<Key>
  /** 这一行是不是亲手新增、亲手改了的（高亮一次）。 */
  isFresh: (id: Key) => boolean
  /** 亲手新增、知道新编号的：它出现时高亮一次。 */
  expectAdded: (id: K) => void
  /** 亲手改了、行还在的（吊销之类，可能换了位置）：整行高亮一次。 */
  markChanged: (id: K) => void
}

type DialogState<K> = {
  /** 新增的对话框开着。 */
  adding?: boolean
  /** 删除的确认对话框开着，要删的是这一个。 */
  removing?: K | null
}

/** 新增的对话框关掉之后再等多久（对话框不等列表取回来就关的）；删除的确认对话框关掉之后多久忘掉要删的那一个。 */
const DIALOG_GRACE_MS = 5000

const NONE: ReadonlySet<Key> = new Set()
const plus = (set: ReadonlySet<Key>, id: Key): ReadonlySet<Key> => (set.has(id) ? set : new Set([...set, id]))
const minus = (set: ReadonlySet<Key>, id: Key): ReadonlySet<Key> => {
  if (!set.has(id)) return set
  const next = new Set(set)
  next.delete(id)
  return next
}

/** ids 是现在列表里的编号（显示的那些）。 */
export function useUserListChanges<K extends Key>(ids: readonly K[], { adding = false, removing = null }: DialogState<K> = {}): UserListChanges<K> {
  const idsKey = ids.join('\u0000')
  const [seen, setSeen] = useState(() => ({ key: idsKey, ids: new Set<Key>(ids) }))
  const [fresh, setFresh] = useState(NONE)
  const [removed, setRemoved] = useState(NONE)
  /** 在等亲手新增的那一个出现：对话框开着（dialog）、关掉之后的一会儿（grace）。 */
  const [waiting, setWaiting] = useState<'no' | 'dialog' | 'grace'>(adding ? 'dialog' : 'no')
  const [dialogs, setDialogs] = useState({ adding, removing })
  /** 关了的删除确认对话框要删的那几个：过一会儿从 removed 里拿掉。 */
  const [forgetting, setForgetting] = useState<readonly Key[]>([])

  // 渲染时就要知道（进场、退场动画才赶得上）：照 React 的「渲染时按上一次的值调整状态」写法
  if (adding !== dialogs.adding || removing !== dialogs.removing) {
    setDialogs({ adding, removing })
    if (adding !== dialogs.adding) setWaiting((w) => (adding ? 'dialog' : w === 'dialog' ? 'grace' : w))
    const before = dialogs.removing
    if (removing !== before) {
      setForgetting((f) => [...f.filter((k) => k !== removing), ...(before === null ? [] : [before])])
      if (removing !== null) setRemoved((r) => plus(r, removing))
    }
  }
  if (idsKey !== seen.key) {
    const added = ids.filter((id) => !seen.ids.has(id))
    setSeen({ key: idsKey, ids: new Set([...seen.ids, ...ids]) })
    if (added.length > 0 && waiting !== 'no') {
      const [only] = added
      if (added.length === 1 && only !== undefined) setFresh((f) => plus(f, only))
      setWaiting('no')
    }
  }

  // 高亮放完之后不再算新增的（再挂载时不重放）
  useEffect(() => {
    if (fresh.size === 0) return
    const timer = setTimeout(() => setFresh(NONE), DURATION_MS.highlight)
    return () => clearTimeout(timer)
  }, [fresh])
  useEffect(() => {
    if (waiting !== 'grace') return
    const timer = setTimeout(() => setWaiting('no'), DIALOG_GRACE_MS)
    return () => clearTimeout(timer)
  }, [waiting])
  // 确认对话框关了（或者换了一个要删的）：过一会儿忘掉上一个（删掉了的这时早已退场）
  useEffect(() => {
    if (forgetting.length === 0) return
    const timer = setTimeout(() => {
      setRemoved((r) => forgetting.reduce(minus, r))
      setForgetting([])
    }, DIALOG_GRACE_MS)
    return () => clearTimeout(timer)
  }, [forgetting])

  return {
    removed,
    isFresh: (id) => fresh.has(id),
    expectAdded: (id) => setFresh((f) => plus(f, id)),
    markChanged: (id) => setFresh((f) => plus(f, id)),
  }
}
