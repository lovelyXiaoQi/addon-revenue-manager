import { cn } from 'cn'
import { CopyIcon } from 'lucide-react'
import type * as React from 'react'
import { toast } from 'sonner'

import { Button } from '@/components/ui/button'

import { copyText } from './clipboard'

/** 写进剪贴板（复制不了时文字放在按钮旁边等人自己复制，见 components/app/clipboard.ts）。 */
async function copyValue(value: string, label: string, anchor: HTMLElement) {
  if (await copyText(value, anchor)) toast.success(`已复制${label}`, { description: value })
}

/**
 * 表格里常被抄走的一格（作品 ID、到账、结余）：格子里的字照常能选；鼠标移到这一行、或者键盘聚焦到按钮时，旁边出一个只有图标的
 * 复制按钮，复制的是 value（金额写成不带千分位的「6634.32」，作品 ID 原样）。触屏上不出（点行进详情，复制在详情里；字也能长按选）。
 * 数字列（numeric）按钮在数字左边，数字照样右对齐。
 */
export function CopyCell({ value, label, numeric = false, children }: { value: string; label: string; numeric?: boolean; children: React.ReactNode }) {
  return (
    <span className={cn('inline-flex items-center gap-1', numeric && 'flex-row-reverse')}>
      <span className="select-text">{children}</span>
      <Button
        variant="ghost"
        size="icon-sm"
        aria-label={`复制${label}`}
        className="size-6 text-ink3 opacity-0 group-focus-within/row:opacity-100 group-hover/row:opacity-100 focus-visible:opacity-100 pointer-coarse:hidden"
        onClick={(event) => void copyValue(value, label, event.currentTarget)}
      >
        <CopyIcon aria-hidden className="size-3.5" />
      </Button>
    </span>
  )
}
