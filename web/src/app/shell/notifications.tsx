import { useQuery } from '@tanstack/react-query'
import { cn } from 'cn'
import { useState } from 'react'
import { Link } from 'react-router'

import { liveNowSeconds } from '@/api/clock'
import { todosQuery } from '@/api/queries/overview'
import { StateLine } from '@/components/app/empty-state'
import { IconBell } from '@/components/app/icons'
import { TodoList } from '@/components/app/todo-list'
import { isGroupTodo, urgentFirst } from '@/components/app/todo-model'
import { Button } from '@/components/ui/button'
import { Popover, PopoverContent, PopoverTitle, PopoverTrigger } from '@/components/ui/popover'

/** 顶栏的通知按钮：有待处理事项时右上角一个小点，点开列出来（与总览的「待处理」同一份数据）。 */
export function NotificationsButton() {
  const [open, setOpen] = useState(false)
  const { data, isPending } = useQuery(todosQuery())
  const todos = data ? urgentFirst(data) : undefined
  const count = todos?.length ?? 0
  // 有要紧的（发送结果不明、未了结的新建、作品操作结果不明、副包缺失、回执快过期；推广位的等待二次确认、确认已过期、结果不明）时小点是红的
  const urgent = todos?.some((t) => isGroupTodo(t) && t.urgent) ?? false

  return (
    <Popover open={open} onOpenChange={setOpen}>
      <PopoverTrigger
        render={
          <Button
            size="icon"
            className="relative"
            aria-label={count > 0 ? `通知，${count} 项待处理` : '通知'}
          />
        }
      >
        <IconBell />
        {count > 0 && (
          <span aria-hidden className={cn('absolute top-1.5 right-1.5 size-1.5 rounded-full ring-2 ring-surf', urgent ? 'bg-bad' : 'bg-warn')} />
        )}
      </PopoverTrigger>
      <PopoverContent className="w-[min(340px,calc(100vw-1.5rem))]">
        <div className="flex min-h-11 items-center justify-between gap-3 border-b border-line px-(--panel-x) py-2">
          <PopoverTitle>待处理</PopoverTitle>
          {!isPending && <span className="text-xs text-ink3 tabular-nums">{count}</span>}
        </div>
        {count > 0 && todos ? (
          <TodoList
            todos={todos}
            now={liveNowSeconds()}
            onNavigate={() => setOpen(false)}
            className="max-h-[min(420px,60vh)] overflow-y-auto"
          />
        ) : (
          <StateLine kind={isPending ? 'loading' : 'empty'}>{isPending ? '正在读取待处理…' : '没有待处理'}</StateLine>
        )}
        <div className="border-t border-line px-(--panel-x) py-2 text-sm">
          <Link to="/" onClick={() => setOpen(false)} className="text-link">
            总览
          </Link>
        </div>
      </PopoverContent>
    </Popover>
  )
}
