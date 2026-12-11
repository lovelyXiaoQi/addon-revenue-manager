import { queryOptions, useMutation, useQueryClient, useSuspenseQuery } from '@tanstack/react-query'

import { isApiError } from '@/api/http'
import { createMember, deleteMember, fetchBalances, fetchMemberDetail, fetchMembers, updateMember } from '@/api/endpoints/members'
import type { Balance, MemberCreateInput, MemberDetail, MemberListItem, MemberPatch } from '@/types/members'

export const memberKeys = {
  all: ['members'] as const,
  list: () => [...memberKeys.all, 'list'] as const,
  balances: () => [...memberKeys.all, 'balances'] as const,
  /** 成员详情（结余、各期应得、打款都在里面：记打款、录到账、计算之后跟着刷新）。 */
  details: () => [...memberKeys.all, 'detail'] as const,
  detail: (id: number) => [...memberKeys.details(), id] as const,
}

export const membersQuery = () =>
  queryOptions({ queryKey: memberKeys.list(), queryFn: ({ signal }) => fetchMembers({ signal }) })

export const balancesQuery = () =>
  queryOptions({ queryKey: memberKeys.balances(), queryFn: ({ signal }) => fetchBalances({ signal }) })

export const memberDetailQuery = (id: number) =>
  queryOptions({ queryKey: memberKeys.detail(id), queryFn: ({ signal }) => fetchMemberDetail(id, { signal }) })

/** 成员详情，一次取全；没有权限的那几块是 null。看不到这位（不存在，或者只能看自己的人看别人）时抛 404。 */
export function useMemberDetail(id: number): MemberDetail {
  return useSuspenseQuery(memberDetailQuery(id)).data
}

/** 全部成员（含已停用），按 id。 */
export function useMembers(): MemberListItem[] {
  return useSuspenseQuery(membersQuery()).data
}

/** 结余：balance.view.all 是全部在职成员，只有 .own 时只有自己（停用了也有）。 */
export function useBalances(): Balance[] {
  return useSuspenseQuery(balancesQuery()).data
}

/*
 * 写操作。成员的名字出现在很多地方（结余、打款记录、组件的负责人和比例、结算期、待处理、命令面板），
 * 停用、启用又会改变结余和打款提醒，所以改完之后让所有数据都失效：正在显示的马上重新取，其余的下次用到时再取。
 * 成员不常改，这样做比逐个列出要刷新的地方更不容易漏。
 */

type MutationOptions = { onError?: (error: unknown) => void }

export function useCreateMember(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (input: MemberCreateInput) => createMember(input),
    onSuccess: () => client.invalidateQueries(),
    onError: options.onError,
  })
}

/** 改名、改打款周期、停用或启用。 */
export function useUpdateMember(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: ({ id, patch }: { id: number; patch: MemberPatch }) => updateMember(id, patch),
    onSuccess: () => client.invalidateQueries(),
    onError: options.onError,
  })
}

/**
 * 删除成员（成功后页面回成员列表）。和改动一样让所有数据失效（绑定的账号、组件的负责人都跟着变）；他的详情不在这里清
 * （详情页上删的马上回列表），没人看了自然回收。
 */
export function useDeleteMember(options: MutationOptions = {}) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: (id: number) => deleteMember(id),
    onSuccess: (_, id) => client.invalidateQueries({ predicate: (q) => !isDetailOf(q.queryKey, id) }),
    onError: (error) => {
      // 列表过期（这期间他进了分成比例、记了应得或打款）：重新取，删除跟着灰掉
      if (isApiError(error) && error.code === 'member_in_use') void client.invalidateQueries({ queryKey: memberKeys.all })
      options.onError?.(error)
    },
  })
}

const isDetailOf = (key: readonly unknown[], id: number) => key[0] === memberKeys.all[0] && key[1] === 'detail' && key[2] === id
