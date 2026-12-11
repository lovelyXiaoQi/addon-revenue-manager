import { Copy } from 'lucide-react'
import { useEffect, useId, useRef, useState } from 'react'
import { useBlocker } from 'react-router'
import { toast } from 'sonner'

import { IconAlert } from '@/components/app/icons'
import { Button } from '@/components/ui/button'
import {
  Dialog,
  DialogBody,
  DialogContent,
  DialogDescription,
  DialogFooter,
  DialogHeader,
  DialogTitle,
} from '@/components/ui/dialog'
import { copyText } from '@/components/app/clipboard'
import type { AdminUser } from '@/types/admin'

type TempPasswordPanelProps = {
  user: Pick<AdminUser, 'username' | 'display_name'>
  /** 只在这个组件的属性里：组件卸载就没了，不进查询缓存、地址栏、本地存储。 */
  password: string
  reason: 'created' | 'reset'
  /** 确认已经交给对方之后。只会调用一次。 */
  onDone: () => void
}

/** 16 位临时密码按 4 位一组显示，方便念、方便核对；选中和复制得到的仍是不带空格的原文。 */
function Groups({ password }: { password: string }) {
  const groups = password.match(/.{1,4}/g) ?? [password]
  return (
    // 普通的行内元素加外边距：选中复制时中间不会多出空格或换行
    <span className="text-center">
      {groups.map((g, i) => (
        // 同一个密码里可能有重复的四位，key 带上位置
        <span key={`${i}-${g}`} className="mr-3 inline-block last:mr-0">
          {g}
        </span>
      ))}
    </span>
  )
}

/**
 * 临时密码只显示这一次：醒目地显示、能复制，说清楚对方第一次登录后必须改掉；
 * 勾选「已经交给对方」之后才能关。没确认之前离开这一页（应用内跳转、关标签页、刷新）会先拦下来问一句。
 */
export function TempPasswordPanel({ user, password, reason, onDone }: TempPasswordPanelProps) {
  const [handed, setHanded] = useState(false)
  const [done, setDone] = useState(false)
  const checkboxId = useId()
  const titleId = useId()

  const blocker = useBlocker(({ currentLocation, nextLocation }) => !done && currentLocation.pathname !== nextLocation.pathname)

  useEffect(() => {
    if (done) return
    const warn = (event: BeforeUnloadEvent) => event.preventDefault()
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [done])

  // 撤掉离开提醒之后再交给调用方关对话框（同一轮里关会被还没撤掉的提醒拦下）；只交一次
  const handedOver = useRef(false)
  useEffect(() => {
    if (!done || handedOver.current) return
    handedOver.current = true
    onDone()
  }, [done, onDone])

  const copy = async (event: React.MouseEvent<HTMLElement>) => {
    if (await copyText(password, event.currentTarget)) toast.success('已复制临时密码')
  }

  return (
    <>
      <DialogHeader>
        <DialogTitle id={titleId}>{reason === 'created' ? `已新建「${user.display_name}」` : `已重置「${user.display_name}」的密码`}</DialogTitle>
      </DialogHeader>
      <DialogBody className="flex flex-col gap-3">
        <dl className="grid grid-cols-[max-content_minmax(0,1fr)] items-center gap-x-4 gap-y-2 rounded-md border border-line2 bg-bg px-4 py-3">
          <dt className="text-sm text-ink3">用户名</dt>
          <dd className="font-mono text-sm text-ink">{user.username}</dd>
          <dt className="text-sm text-ink3">临时密码</dt>
          <dd className="flex flex-wrap items-center gap-3">
            <span className="font-mono text-2xl font-semibold tracking-wider text-ink select-all">
              <Groups password={password} />
            </span>
            <Button size="sm" onClick={copy}>
              <Copy aria-hidden />
              复制
            </Button>
          </dd>
        </dl>
        <p className="flex items-center gap-1.5 text-sm text-warn">
          <IconAlert className="size-3.5 shrink-0" />
          只显示这一次
        </p>
        <label htmlFor={checkboxId} className="flex items-center gap-2 text-sm text-ink select-none">
          <input
            id={checkboxId}
            type="checkbox"
            checked={handed}
            onChange={(event) => setHanded(event.target.checked)}
            className="size-4 shrink-0 accent-acc"
          />
          已交给「{user.display_name}」
        </label>
      </DialogBody>
      <DialogFooter>
        <Button variant="primary" disabled={!handed || done} onClick={() => setDone(true)}>
          完成
        </Button>
      </DialogFooter>

      <Dialog open={blocker.state === 'blocked'} onOpenChange={(open) => !open && blocker.reset?.()}>
        <DialogContent>
          <DialogHeader>
            <DialogTitle>退出此页</DialogTitle>
            <DialogDescription>临时密码将无法再查看。</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button onClick={() => blocker.proceed?.()}>退出</Button>
            <Button variant="primary" onClick={() => blocker.reset?.()}>
              取消
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </>
  )
}
