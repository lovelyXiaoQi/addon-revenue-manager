import { cn } from 'cn'
import { useEffect, useRef, useState } from 'react'
import type * as React from 'react'

import { Button } from '@/components/ui/button'

/*
 * 图片、视频的预览。视频每人同时最多取 4 个（多的 429 download_busy），网络也会抖：<img>、<video> 拿不到状态码，取不到时就
 * 过一会儿换个地址（加 ?retry=N，服务端不认这个参数、浏览器当成新地址重取）再试，几次之后停下、给「重试」。不当成文件坏了。
 * 本机的地址（示例数据的 blob:、data:）、网易文件服务器上的地址（更新类的提交对照的现状，可能有防盗链）不自动重试，
 * 取不到时写一行（unavailable，默认「预览暂时取不到」）和「重试」，版面不塌。已经清掉的文件（purged_at）页面不来取。
 */

const MAX_RETRIES = 4

function useRetrySrc(url: string) {
  const [attempt, setAttempt] = useState(0)
  const [stopped, setStopped] = useState(false)
  const timer = useRef<number | undefined>(undefined)
  useEffect(() => () => window.clearTimeout(timer.current), [])
  const retryable = url.startsWith('/')
  const src = attempt === 0 || !retryable ? url : `${url}${url.includes('?') ? '&' : '?'}retry=${attempt}`
  const onError = () => {
    if (!retryable || attempt >= MAX_RETRIES) {
      setStopped(true)
      return
    }
    window.clearTimeout(timer.current)
    timer.current = window.setTimeout(() => setAttempt((a) => a + 1), 1500 * (attempt + 1))
  }
  const retry = () => {
    setStopped(false)
    setAttempt((a) => a + 1)
  }
  return { src, onError, stopped, retry }
}

/** 预览暂时取不到：一行字和「重试」。 */
function Unavailable({ onRetry, label = '预览暂时取不到', className }: { onRetry: () => void; label?: string; className?: string }) {
  return (
    <span className={cn('flex min-h-16 items-center justify-center gap-2 rounded-md border border-dashed border-line2 px-3 text-xs text-ink3', className)}>
      {label}
      <Button size="xs" onClick={onRetry}>
        重试
      </Button>
    </span>
  )
}

type ImageProps = Omit<React.ComponentProps<'img'>, 'src' | 'onError'> & {
  src: string
  fallbackClassName?: string
  /** 点图看原尺寸：包一层新标签页打开的链接（取不到时不包）。 */
  link?: { label: string; className?: string }
  /** 取不到时的那行字。 */
  unavailable?: string
}

/** 取不到时过一会儿自己再试的图片。 */
export function PreviewImage({ src: url, fallbackClassName, link, unavailable, alt = '', ...props }: ImageProps) {
  const { src, onError, stopped, retry } = useRetrySrc(url)
  if (stopped) return <Unavailable onRetry={retry} label={unavailable} className={fallbackClassName} />
  const img = <img {...props} alt={alt} src={src} onError={onError} />
  if (!link) return img
  return (
    <a href={url} target="_blank" rel="noopener noreferrer" aria-label={link.label} className={link.className}>
      {img}
    </a>
  )
}

type VideoProps = Omit<React.ComponentProps<'video'>, 'src' | 'onError' | 'children'> & { src: string; unavailable?: string }

/** 取不到时过一会儿自己再试的视频（preload="metadata"）。 */
export function PreviewVideo({ src: url, className, unavailable, ...props }: VideoProps) {
  const { src, onError, stopped, retry } = useRetrySrc(url)
  if (stopped) return <Unavailable onRetry={retry} label={unavailable} className={cn('aspect-video', className)} />
  return (
    <video {...props} controls preload="metadata" src={src || undefined} onError={src ? onError : undefined} className={className}>
      <track kind="captions" />
    </video>
  )
}
