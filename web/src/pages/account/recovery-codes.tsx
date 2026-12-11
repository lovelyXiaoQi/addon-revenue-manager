import { useEffect, useId, useRef, useState } from 'react'
import { useBlocker } from 'react-router'
import { toast } from 'sonner'

import { useBrand } from '@/api/queries/brand'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { brandName } from '@/lib/brand'
import type { UnixSeconds } from '@/types/common'

import { recoveryCodesText, recoveryFileName } from './account-model'
import { copyText } from '@/components/app/clipboard'
import { saveTextFile } from './save-file'

type RecoveryCodesProps = {
  codes: readonly string[]
  username: string
  generatedAt: UnixSeconds
  /** 刚启用，还是重新生成 / 更换身份验证器之后（这时原有的一组已经失效，标出来）。 */
  reason: 'enabled' | 'regenerated'
  /** 勾选「已保存」之后才能点的按钮。 */
  confirmLabel: string
  /** 确认已经保存。页面离开、跳转都在这之后做（这时离开提醒已经撤掉）。只会调用一次。 */
  onConfirm: () => void
  /** 标题的级别：比外面最近的一级标题低一级。 */
  headingLevel?: 2 | 3 | 4
}

/**
 * 一组新恢复码：只显示这一次。下载、复制，勾选「已保存」之后才能继续。
 * 保存之前离开这一页（点了别的链接、关标签页、刷新）会先拦下来问一句。恢复码只在这个组件的属性里，组件卸载就没了。
 */
export function RecoveryCodes({ codes, username, generatedAt, reason, confirmLabel, onConfirm, headingLevel = 3 }: RecoveryCodesProps) {
  const [saved, setSaved] = useState(false)
  const [confirmed, setConfirmed] = useState(false)
  const handedOver = useRef(false)
  const stayRef = useRef<HTMLButtonElement>(null)
  const titleId = useId()
  const checkboxId = useId()
  const { brand } = useBrand()
  const text = recoveryCodesText({ team: brandName(brand), username, codes, generatedAt })
  const Heading = (['h2', 'h3', 'h4'] as const)[headingLevel - 2] ?? 'h3'

  // 应用内跳到别的页面：先问一句
  const blocker = useBlocker(({ currentLocation, nextLocation }) => !confirmed && currentLocation.pathname !== nextLocation.pathname)

  // 关标签页、刷新、整页跳转：浏览器自己的「确定离开？」
  useEffect(() => {
    if (confirmed) return
    const warn = (event: BeforeUnloadEvent) => event.preventDefault()
    window.addEventListener('beforeunload', warn)
    return () => window.removeEventListener('beforeunload', warn)
  }, [confirmed])

  // 撤掉离开提醒之后再交给页面继续（同一轮里跳转会被还没撤掉的提醒拦下）
  useEffect(() => {
    if (!confirmed || handedOver.current) return
    handedOver.current = true
    onConfirm()
  }, [confirmed, onConfirm])

  const copy = async (event: React.MouseEvent<HTMLElement>) => {
    if (await copyText(text, event.currentTarget)) toast.success(`已复制 ${codes.length} 个恢复码`)
  }

  return (
    <section aria-labelledby={titleId} className="flex flex-col gap-3">
      <div className="flex flex-wrap items-center gap-2">
        <Heading id={titleId} className="text-sm font-medium text-ink">
          恢复码
        </Heading>
        <Badge tone="warn">仅显示一次</Badge>
        {reason === 'regenerated' && <Badge>原有恢复码已失效</Badge>}
      </div>

      <ol
        aria-label="恢复码"
        className="grid max-w-md grid-cols-1 gap-x-6 gap-y-1 rounded-md border border-line bg-bg px-3 py-2.5 font-mono text-md text-ink min-[22rem]:grid-cols-2"
      >
        {codes.map((code, index) => (
          <li key={code} className="flex items-baseline gap-2 tabular-nums">
            <span aria-hidden className="w-5 text-right text-xs text-ink3">
              {index + 1}
            </span>
            <span className="select-all">{code}</span>
          </li>
        ))}
      </ol>

      <div className="flex flex-wrap gap-2">
        <Button size="sm" onClick={() => saveTextFile(recoveryFileName(username, generatedAt), text)}>
          下载
        </Button>
        <Button size="sm" onClick={copy}>
          复制
        </Button>
      </div>

      <div className="flex flex-wrap items-center gap-x-4 gap-y-2 pt-1">
        <label htmlFor={checkboxId} className="flex min-h-8 items-center gap-2 text-sm text-ink select-none">
          <input
            id={checkboxId}
            type="checkbox"
            checked={saved}
            onChange={(event) => setSaved(event.target.checked)}
            className="size-4 shrink-0 accent-acc"
          />
          已保存
        </label>
        <Button variant="primary" disabled={!saved || confirmed} onClick={() => setConfirmed(true)}>
          {confirmLabel}
        </Button>
      </div>

      <Dialog open={blocker.state === 'blocked'} onOpenChange={(open) => !open && blocker.reset?.()}>
        <DialogContent initialFocus={stayRef}>
          <DialogHeader>
            <DialogTitle>退出此页</DialogTitle>
            <DialogDescription>这组恢复码不会再显示。</DialogDescription>
          </DialogHeader>
          <DialogFooter>
            <Button ref={stayRef} onClick={() => blocker.reset?.()}>
              取消
            </Button>
            <Button variant="danger" onClick={() => blocker.proceed?.()}>
              退出
            </Button>
          </DialogFooter>
        </DialogContent>
      </Dialog>
    </section>
  )
}
