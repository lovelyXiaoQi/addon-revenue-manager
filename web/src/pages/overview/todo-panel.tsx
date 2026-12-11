import { Suspense, useState } from 'react'

import { liveNowSeconds } from '@/api/clock'
import { useTodos } from '@/api/queries/overview'
import { BlockBoundary } from '@/components/app/block-boundary'
import { StateLine } from '@/components/app/empty-state'
import { Panel, PanelHeader } from '@/components/app/panel'
import { TodoList } from '@/components/app/todo-list'
import { urgentFirst } from '@/components/app/todo-model'
import { Skeleton } from '@/components/ui/skeleton'

/** 面板里先列这么多项（和旁边的图差不多高），多的点一下再展开。 */
const VISIBLE = 4

function TodoContent() {
  // 要紧的排前面（发往网易、作品操作里有要紧的那几类）
  const todos = urgentFirst(useTodos())
  const [expanded, setExpanded] = useState(false)
  const hidden = todos.length - VISIBLE
  const shown = expanded || hidden <= 0 ? todos : todos.slice(0, VISIBLE)
  return (
    <>
      <PanelHeader title="待处理" description={todos.length > 0 ? String(todos.length) : undefined} />
      {todos.length > 0 ? (
        <>
          <TodoList todos={shown} now={liveNowSeconds()} />
          {hidden > 0 && (
            <div className="border-t border-line px-(--panel-x) py-2">
              <button
                type="button"
                aria-expanded={expanded}
                onClick={() => setExpanded((v) => !v)}
                className="text-link text-sm"
              >
                {expanded ? '收起' : `再显示 ${hidden} 项`}
              </button>
            </div>
          )}
        </>
      ) : (
        <StateLine>没有待处理</StateLine>
      )}
    </>
  )
}

function TodoSkeleton() {
  return (
    <>
      <PanelHeader title="待处理" />
      <div aria-busy="true" className="flex flex-col gap-4 px-(--panel-x) py-3.5">
        {[0, 1, 2].map((i) => (
          <div key={i} className="flex flex-col gap-1.5">
            <Skeleton className="h-[22px] w-16 rounded-sm" />
            <Skeleton className="h-4 w-4/5" />
          </div>
        ))}
      </div>
    </>
  )
}

/** 稿 A「待处理」：当前账号能处理的提醒（数据与顶栏的通知是同一份）。 */
export function TodoPanel({ className }: { className?: string }) {
  return (
    <Panel className={className}>
      <BlockBoundary what="待处理" header={<PanelHeader title="待处理" />}>
        <Suspense fallback={<TodoSkeleton />}>
          <TodoContent />
        </Suspense>
      </BlockBoundary>
    </Panel>
  )
}
