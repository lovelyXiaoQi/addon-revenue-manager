import { LoaderCircle } from 'lucide-react'
import { Link } from 'react-router'

import { useAccess } from '@/app/access'
import { IconAlert, IconSync } from '@/components/app/icons'
import { Button } from '@/components/ui/button'
import { formatClock } from '@/lib/format'
import type { Component } from '@/types/components'

import type { ComponentSync } from './use-component-sync'

/*
 * 页头的「立即拉取」按钮和它下面的那一行（正在后台拉取、账号不可用）。状态和请求在 use-component-sync.ts。
 */

/** 页头的「立即拉取」按钮：请求路上是「正在拉取」，后台拉取时是「正在后台拉取」，都不能再点。 */
export function SyncNowButton({ sync }: { sync: ComponentSync }) {
  if (sync.background && !sync.pending) {
    return (
      <Button variant="primary" disabled aria-busy>
        <LoaderCircle aria-hidden className="animate-spin" />
        正在后台拉取
      </Button>
    )
  }
  return (
    <Button variant="primary" loading={sync.pending} onClick={sync.run}>
      {!sync.pending && <IconSync />}
      {sync.pending ? '正在拉取' : '立即拉取'}
    </Button>
  )
}

/**
 * 页头下面的一行：账号不可用的提醒（原因原样显示，引导去网易账号页）、请求路上要等多久、或者正在后台拉取。
 * 都没有时不占地方。
 */
export function SyncNotice({ component, sync }: { component: Component; sync: ComponentSync }) {
  const can = useAccess()
  if (sync.unavailable) {
    return (
      <div role="alert" className="flex items-start gap-2 rounded-md bg-badbg px-3 py-2 text-sm text-bad">
        <IconAlert className="mt-0.5 size-3.5" />
        <p className="min-w-0 flex-1">
          拉取失败 · 网易{component.account_label}不可用：{sync.unavailable}
          {can('accounts') && (
            <>
              {' '}
              <Link to="/system/accounts" className="font-medium underline underline-offset-3">
                网易账号
              </Link>
            </>
          )}
        </p>
        <button type="button" onClick={sync.dismiss} className="shrink-0 text-ink2 underline underline-offset-3 hover:text-ink">
          知道了
        </button>
      </div>
    )
  }
  if (sync.pending) {
    // 服务端拉完才回答，这个网易账号手上有别的拉取时要排队：最多等 90 秒，等不及就转到后台
    return (
      <output className="flex items-start gap-2 text-sm text-ink2">
        <LoaderCircle aria-hidden className="mt-0.5 size-4 shrink-0 animate-spin text-ink3" />
        <span>正在拉取</span>
      </output>
    )
  }
  if (!sync.background) return null
  const job = sync.background.job
  return (
    <output className="flex items-start gap-2 text-sm text-ink2">
      <LoaderCircle aria-hidden className="mt-0.5 size-4 shrink-0 animate-spin text-ink3" />
      <span>
        后台拉取中
        {job && <span className="tabular-nums">{` · ${job.requested_by_name} ${formatClock(job.started_at)}`}</span>}
      </span>
    </output>
  )
}
