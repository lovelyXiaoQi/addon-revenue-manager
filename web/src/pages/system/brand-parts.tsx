import { cn } from 'cn'
import { useRef } from 'react'
import type * as React from 'react'

import { Button } from '@/components/ui/button'

/** 团队图标：圆角方块里裁成方块铺满（同侧栏的品牌块）。 */
export function BrandIcon({ src, className }: { src: string | null; className?: string }) {
  return (
    <span className={cn('block shrink-0 overflow-hidden rounded-xl bg-track', className)}>
      {src && <img src={src} alt="" className="size-full object-cover" />}
    </span>
  )
}

/** 选一个图标文件（PNG、JPEG）：一个按钮，背后是藏起来的文件框；同一个文件再选一次也算。 */
export function IconFileButton({
  onFile,
  disabled,
  loading,
  describedBy,
  children,
}: {
  onFile: (file: File) => void
  disabled?: boolean
  loading?: boolean
  describedBy?: string
  children: React.ReactNode
}) {
  const input = useRef<HTMLInputElement>(null)
  return (
    <>
      <input
        ref={input}
        type="file"
        accept="image/png,image/jpeg"
        tabIndex={-1}
        aria-hidden
        className="hidden"
        onChange={(event) => {
          const file = event.target.files?.[0]
          event.target.value = ''
          if (file) onFile(file)
        }}
      />
      <Button type="button" size="sm" disabled={disabled} loading={loading} aria-describedby={describedBy} onClick={() => input.current?.click()}>
        {children}
      </Button>
    </>
  )
}
