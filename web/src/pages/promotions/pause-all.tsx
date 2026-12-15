import { useMutation, useQueries } from '@tanstack/react-query'
import { Ellipsis } from 'lucide-react'
import { useState } from 'react'

import { fetchSchedule, pauseSchedule } from '@/api/endpoints/promotion-schedule'
import { errorMessage } from '@/api/http'
import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { Button } from '@/components/ui/button'
import { DropdownMenu, DropdownMenuContent, DropdownMenuItem, DropdownMenuTrigger } from '@/components/ui/dropdown-menu'
import type { PromotionAccount } from '@/types/promotions'

/**
 * 页面右上「刷新」旁的「⋯」：暂停全部账号的自动申请。全局的操作不挂在单个账号的面板上；只有至少一个账号开着自动申请时才出现，
 * 确认框里列出会被暂停的账号。各账号的排期逐个读（只读本地库，不访问网易），和各账号页面用同一份缓存。
 */
export function PauseAllMenu({ account, accounts, onPaused }: { account: number; accounts: PromotionAccount[]; onPaused: () => void }) {
  const schedules = useQueries({
    queries: accounts.map((a) => ({
      queryKey: ['promotions', 'schedule', a.id],
      queryFn: ({ signal }: { signal: AbortSignal }) => fetchSchedule(a.id, signal),
      retry: false, meta: { quiet: true }, staleTime: 30_000,
    })),
  })
  const enabled = accounts.filter((_, i) => schedules[i]?.data?.enabled)
  const [open, setOpen] = useState(false)
  const pause = useMutation({
    mutationFn: async () => { await pauseSchedule(account, true) }, retry: false, meta: { quiet: true },
    onSuccess: () => { setOpen(false); onPaused() },
  })
  if (!enabled.length && !open) return null
  return (
    <>
      <DropdownMenu>
        <DropdownMenuTrigger render={<Button size="icon" aria-label="更多操作" />}><Ellipsis aria-hidden /></DropdownMenuTrigger>
        <DropdownMenuContent align="end">
          <DropdownMenuItem onClick={() => setOpen(true)}>暂停全部账号</DropdownMenuItem>
        </DropdownMenuContent>
      </DropdownMenu>
      {open && <ConfirmDialog open title="暂停全部账号的自动申请" consequence="停止这些账号还没发出的申请，保留网易已收到的申请。再次启用需重新授权。"
        confirmLabel="全部暂停" pending={pause.isPending} error={pause.isError ? errorMessage(pause.error) : null}
        onCancel={() => { setOpen(false); pause.reset() }} onConfirm={() => pause.mutate()}>
        <ul aria-label="会被暂停的账号" className="flex flex-wrap gap-x-4 gap-y-1 text-sm text-ink">
          {enabled.map((a) => <li key={a.id}>{a.label}</li>)}
        </ul>
      </ConfirmDialog>}
    </>
  )
}
