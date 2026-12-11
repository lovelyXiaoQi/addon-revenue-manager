import { useRef, type ReactNode } from 'react'

import { Button } from '@/components/ui/button'
import { Dialog, DialogContent, DialogDescription, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'

/**
 * 不可恢复操作的确认（全站界面规范第 6 节）：标题写动词和对象，正文一句写会改变的业务数据（涉及谁、何时生效），
 * 按钮写实际动作。不列解释，不问「确定吗」。打开时焦点在「取消」上；出错时服务端的说明写在按钮上方一行。
 *
 *   <ConfirmDialog title="重新生成恢复码" consequence="新码生成后，原有恢复码将全部失效。" confirmLabel="重新生成" … />
 */
export function ConfirmDialog({
  open,
  title,
  consequence,
  confirmLabel,
  danger = false,
  pending = false,
  error = null,
  onConfirm,
  onCancel,
  children,
}: {
  open: boolean
  title: string
  consequence: string
  confirmLabel: string
  danger?: boolean
  pending?: boolean
  error?: string | null
  onConfirm: () => void
  onCancel: () => void
  /** 后果下面的一块（如批量操作的进度）；没有时不占地方。 */
  children?: ReactNode
}) {
  const cancelRef = useRef<HTMLButtonElement>(null)
  return (
    <Dialog open={open} onOpenChange={(next) => !next && !pending && onCancel()}>
      <DialogContent compact className="max-w-md" initialFocus={cancelRef}>
        <DialogHeader>
          <DialogTitle>{title}</DialogTitle>
          <DialogDescription>{consequence}</DialogDescription>
        </DialogHeader>
        {children && <div className="px-5 pt-3">{children}</div>}
        {error && (
          <p role="alert" className="px-5 pt-3 text-sm text-bad">
            {error}
          </p>
        )}
        <DialogFooter>
          <Button ref={cancelRef} onClick={onCancel} disabled={pending}>
            取消
          </Button>
          <Button variant={danger ? 'danger' : 'primary'} loading={pending} onClick={onConfirm}>
            {confirmLabel}
          </Button>
        </DialogFooter>
      </DialogContent>
    </Dialog>
  )
}
