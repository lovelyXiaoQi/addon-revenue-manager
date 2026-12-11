import { useQuery } from '@tanstack/react-query'

import { membersQuery } from '@/api/queries/members'
import { useAccess } from '@/app/access'

export type MemberOption = { id: number; name: string; active: boolean }

export type MemberOptions = {
  options: MemberOption[]
  /** 是完整的成员名单；false 时只有这个组件里出现过的成员。 */
  complete: boolean
  loading: boolean
}

/**
 * 选成员用的名单（GET /api/members）。能改组件的人（items.manage）后端就让读成员名单（listMembers 谓词），
 * 所以一般拿得到完整的；拿不到（没权限、出错）时退回这个组件里已经出现过的成员（负责人、各套比例里的人），
 * 调用方据此说明名单不全。
 */
export function useMemberOptions(known: readonly { id: number; name: string }[]): MemberOptions {
  const can = useAccess()
  const allowed = can('listMembers')
  const query = useQuery({ ...membersQuery(), enabled: allowed })
  if (allowed && query.data) {
    return {
      options: query.data.map((m) => ({ id: m.id, name: m.name, active: m.is_active })),
      complete: true,
      loading: false,
    }
  }
  const byId = new Map<number, string>()
  for (const k of known) byId.set(k.id, k.name)
  return {
    options: [...byId.entries()].toSorted(([a], [b]) => a - b).map(([id, name]) => ({ id, name, active: true })),
    complete: false,
    loading: allowed && query.isPending,
  }
}
