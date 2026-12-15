import { cn } from 'cn'
import { ChevronDown } from 'lucide-react'
import { useId, useState } from 'react'
import { Link } from 'react-router'

import { StatusTag } from '@/components/app/status-tag'
import { describeTodo, groupEntries, isGroupTodo, todoKey, type GroupTodo } from '@/components/app/todo-model'
import { CollapsePanel } from '@/components/ui/collapse'
import { ROW_LINK, openRowLink } from '@/components/ui/row-link'
import type { UnixSeconds } from '@/types/common'
import type { Todo } from '@/types/overview'

/*
 * 待处理事项列表（总览的「待处理」面板、顶栏的通知都用它）。每项一行：状态、对象、事实（期限、次数、账号），
 * 行尾一个直达产生它的对象的动作；网易账号出错的再带一行对方的原话和时间。每一项怎么写在 todo-model.ts。
 * 整行可点（行尾那个链接盖满整行，见 components/ui/row-link）；左右留白在每一行上（悬停的底色铺满）。
 * 发往网易、作品操作、推广位停下来等人的几类每类一行（短标题、件数、最早的时刻或最早的截止），点开列出每一件，点一件去对应的页面。
 * 每一行不收缩（顶栏弹层里列表限高滚动时，多行的那几项不被压扁、叠在一起）。
 */

type TodoListProps = {
  todos: readonly Todo[]
  /** 算「还剩几天」、失败时间的当前时刻。 */
  now: UnixSeconds
  /** 点了某项的链接之后（例如关掉通知弹层）。 */
  onNavigate?: () => void
  className?: string
}

const ROW = 'relative flex min-h-11 items-start gap-2 border-b border-line px-(--panel-x) py-2 transition-colors duration-(--dur-quick) last:border-b-0 hover:bg-hover'

const POINT_TONE = { neutral: 'neutral', warn: 'warn', bad: 'bad' } as const

/** 一类：标题行能展开，展开后每一件一行（链到对应的页面）。 */
function GroupItem({ todo, now, onNavigate }: { todo: GroupTodo; now: UnixSeconds; onNavigate?: () => void }) {
  const [open, setOpen] = useState(false)
  const listId = useId()
  const view = describeTodo(todo, now)
  return (
    <li className="shrink-0 border-b border-line last:border-b-0">
      <button
        type="button"
        aria-expanded={open}
        aria-controls={listId}
        onClick={() => setOpen((v) => !v)}
        className={cn(ROW, 'w-full border-b-0 text-left focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-acc')}
      >
        <StatusTag status={view.status} className="mt-px">
          {view.tag}
        </StatusTag>
        <span className="min-w-0 flex-1 pt-0.5 text-sm">
          <span className="text-ink tabular-nums">{view.object}</span>
          {view.fact && <span className={cn('ml-2 tabular-nums', view.factUrgent ? 'font-medium text-bad' : 'text-ink2')}>{view.fact}</span>}
        </span>
        <ChevronDown aria-hidden className={cn('mt-1 size-4 shrink-0 text-ink3 transition-transform duration-(--dur-fast)', open && 'rotate-180')} />
      </button>
      <CollapsePanel open={open} id={listId}>
        <ul aria-label={view.tag} className="flex flex-col border-t border-line bg-bg/60 py-1">
          {groupEntries(todo, now).map((v) => {
            return (
              <li key={v.key}>
                <Link
                  to={v.to}
                  onClick={onNavigate}
                  className="flex min-w-0 flex-wrap items-baseline gap-x-2 gap-y-0.5 py-1 pr-(--panel-x) pl-[calc(var(--panel-x)+0.75rem)] text-sm hover:bg-hover focus-visible:outline-2 focus-visible:-outline-offset-2 focus-visible:outline-acc"
                >
                  <span className={cn('min-w-0 truncate', v.urgent ? 'font-medium text-ink' : 'text-ink')}>{v.name}</span>
                  {v.ref && <span className="text-xs text-ink3 tabular-nums">{v.ref}</span>}
                  {v.where && <span className="text-xs text-ink3">{v.where}</span>}
                  {v.points.map((p) =>
                    p.tone === 'plain' ? (
                      <span key={p.text} className="text-xs break-words text-ink2">
                        {p.text}
                      </span>
                    ) : (
                      <StatusTag key={p.text} tone={POINT_TONE[p.tone]}>
                        {p.text}
                      </StatusTag>
                    ),
                  )}
                  {v.at && <span className="ml-auto shrink-0 text-xs text-ink3 tabular-nums">{v.at}</span>}
                </Link>
              </li>
            )
          })}
        </ul>
      </CollapsePanel>
    </li>
  )
}

function TodoList({ todos, now, onNavigate, className }: TodoListProps) {
  return (
    <ul className={cn('flex flex-col', className)}>
      {todos.map((todo) => {
        if (isGroupTodo(todo)) return <GroupItem key={todoKey(todo)} todo={todo} now={now} onNavigate={onNavigate} />
        const view = describeTodo(todo, now)
        return (
          // 点行里别的地方等于点「去处理」那个链接（鼠标的方便）；键盘、读屏用那个链接本身
          // oxlint-disable-next-line jsx-a11y/click-events-have-key-events, jsx-a11y/no-noninteractive-element-interactions
          <li
            key={todoKey(todo)}
            onClick={openRowLink}
            className={cn(ROW, 'shrink-0 cursor-pointer has-[[data-row-link]:focus-visible]:bg-hover has-[[data-row-link]:focus-visible]:outline-2 has-[[data-row-link]:focus-visible]:-outline-offset-2 has-[[data-row-link]:focus-visible]:outline-acc')}
          >
            <StatusTag status={view.status} className="mt-px">
              {view.tag}
            </StatusTag>
            <span className="flex min-w-0 flex-1 flex-col gap-0.5 pt-0.5 text-sm">
              <span className="min-w-0">
                <span className="text-ink">{view.object}</span>
                {view.fact && <span className="ml-2 text-ink2 tabular-nums">{view.fact}</span>}
              </span>
              {view.detail && <span className="text-xs break-words text-ink3">{view.detail}</span>}
            </span>
            <Link
              to={view.to}
              onClick={onNavigate}
              data-row-link
              className={cn('text-link shrink-0 pt-0.5 text-sm', ROW_LINK)}
              aria-label={`${view.action}：${view.object}`}
            >
              {view.action}
            </Link>
          </li>
        )
      })}
    </ul>
  )
}

export { TodoList }
