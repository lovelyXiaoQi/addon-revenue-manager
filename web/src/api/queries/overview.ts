import { queryOptions, useSuspenseQuery } from '@tanstack/react-query'

import { fetchTodos } from '@/api/endpoints/overview'
import type { Todo } from '@/types/overview'

export const overviewKeys = {
  all: ['overview'] as const,
  todos: () => [...overviewKeys.all, 'todos'] as const,
}

/** 待处理事项：总览面板和顶栏通知共用同一份缓存。 */
export const todosQuery = () =>
  queryOptions({ queryKey: overviewKeys.todos(), queryFn: ({ signal }) => fetchTodos({ signal }) })

export function useTodos(): Todo[] {
  return useSuspenseQuery(todosQuery()).data
}
