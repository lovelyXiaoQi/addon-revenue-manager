import { LoaderCircle } from 'lucide-react'
import { useEffect, useRef } from 'react'
import type * as React from 'react'

import { challengeFrameSource } from '@/api/queries/system'
import { IconAlert } from '@/components/app/icons'
import { Button } from '@/components/ui/button'
import type { NeteaseChallenge } from '@/types/system'

import {
  READY_TIMEOUT_MS,
  captchaFrameSize,
  captchaKindLabel,
  formatCountdown,
  parseCaptchaMessage,
  remainingMs,
  type CaptchaMessage,
  type LoginFlow,
} from './accounts-model'

type CaptchaPanelProps = {
  flow: LoginFlow & { challenge: NeteaseChallenge }
  /** 本机时钟（毫秒），倒计时用；由对话框每秒更新。 */
  nowMs: number
  /** 安全验证页发来的、核对过来源的消息。 */
  onMessage: (message: CaptchaMessage) => void
  /** 迟迟收不到 ready。 */
  onSlow: () => void
  onReload: () => void
}

/** 盖在安全验证上面的一层：正在加载、加载不出来、出错、没通过、正在提交。 */
const OVERLAY_CLASS = 'absolute inset-0 flex flex-col items-center justify-center gap-2 bg-surf px-5 text-center'

function Overlay({ busy, title, children }: { busy?: boolean; title: string; children?: React.ReactNode }) {
  if (busy) {
    return (
      <output className={OVERLAY_CLASS}>
        <LoaderCircle aria-hidden className="size-5 animate-spin text-ink3" />
        <span className="text-sm font-medium text-ink">{title}</span>
      </output>
    )
  }
  return (
    <div role="alert" className={OVERLAY_CLASS}>
      <IconAlert className="size-5 text-bad" />
      <p className="text-sm font-medium text-ink">{title}</p>
      {children}
    </div>
  )
}

/**
 * 过安全验证：把服务端的安全验证页放进 sandbox="allow-scripts" 的 iframe（它处在不透明来源里，读不到本站的任何东西），
 * 等它用 postMessage 把结果交回来。
 *
 * - 只理这个 iframe 发来的消息：event.source 必须是它的 contentWindow（sandbox 让它的来源是 "null"，
 *   不能靠 event.origin），内容还要过 parseCaptchaMessage。换一道题、重新加载时 iframe 换了一个，旧的发来的也不理。
 * - 挑战已经不在了（过期、不存在、不是自己的）时那一页写着「安全验证已过期」并发来 type: 'expired'，收到就直接进「已过期」；
 *   别的原因迟迟加载不出来时，READY_TIMEOUT_MS 内收不到 ready 就提示。
 * - 倒计时按挑战的 expires_in（服务器回答时还剩几秒）从收到挑战时起算，不看本机时钟准不准（由对话框负责，到点进入「已过期」）。
 */
export function CaptchaPanel({ flow, nowMs, onMessage, onSlow, onReload }: CaptchaPanelProps) {
  const frame = useRef<HTMLIFrameElement>(null)
  const handlers = useRef({ onMessage, onSlow })
  useEffect(() => {
    handlers.current = { onMessage, onSlow }
  })

  useEffect(() => {
    const listener = (event: MessageEvent) => {
      const current = frame.current
      if (!current || event.source !== current.contentWindow) return
      const message = parseCaptchaMessage(event.data)
      if (message) handlers.current.onMessage(message)
    }
    window.addEventListener('message', listener)
    return () => window.removeEventListener('message', listener)
  }, [])

  // 每次进入「正在加载」（新的一道题、重新加载）都重新计时
  const loading = flow.frame === 'loading'
  useEffect(() => {
    if (!loading) return
    const timer = window.setTimeout(() => handlers.current.onSlow(), READY_TIMEOUT_MS)
    return () => window.clearTimeout(timer)
  }, [loading])

  const { challenge } = flow
  const size = captchaFrameSize(challenge.kind)
  const left = remainingMs(flow.deadline, nowMs)
  const reload = (
    <Button size="sm" onClick={onReload}>
      重新加载安全验证
    </Button>
  )

  let overlay: React.ReactNode = null
  if (flow.phase === 'answering') {
    overlay = <Overlay busy title="正在提交…" />
  } else if (flow.frame === 'loading') {
    overlay = <Overlay busy title="正在加载…" />
  } else if (flow.frame === 'slow') {
    overlay = <Overlay title={`安全验证 ${READY_TIMEOUT_MS / 1000} 秒未加载`}>{reload}</Overlay>
  } else if (flow.frame === 'error') {
    overlay = <Overlay title="安全验证加载出错">{reload}</Overlay>
  } else if (flow.frame === 'failed') {
    overlay = <Overlay title="未通过">{reload}</Overlay>
  }

  return (
    <div className="flex flex-col gap-3">
      <dl className="flex flex-wrap items-baseline justify-between gap-x-4 gap-y-1 text-sm">
        <div className="flex gap-2">
          <dt className="text-ink3">种类</dt>
          <dd className="text-ink">{captchaKindLabel(challenge.kind)}</dd>
        </div>
        <div className="flex gap-2">
          <dt className="text-ink3">剩余</dt>
          <dd role="timer" aria-live="off" className="font-medium text-ink tabular-nums">
            {formatCountdown(left)}
          </dd>
        </div>
      </dl>
      {flow.notice && <output className="block rounded-md bg-track px-3 py-2 text-sm text-ink">{flow.notice}</output>}
      {flow.problem && (
        <p role="alert" className="flex gap-2 rounded-md bg-badbg px-3 py-2 text-sm text-bad">
          <IconAlert className="mt-0.5 size-3.5 shrink-0" />
          <span className="min-w-0 break-words">{flow.problem.message}</span>
        </p>
      )}
      <div
        className="relative mx-auto box-content max-w-full overflow-hidden rounded-md border border-line bg-bg"
        style={{ width: size.width, height: size.height }}
      >
        <iframe
          key={`${challenge.id}-${flow.frameKey}`}
          ref={frame}
          title="网易安全验证"
          sandbox="allow-scripts"
          referrerPolicy="no-referrer"
          className="absolute inset-0 size-full border-0"
          {...challengeFrameSource(challenge)}
        />
        {overlay}
      </div>
    </div>
  )
}
