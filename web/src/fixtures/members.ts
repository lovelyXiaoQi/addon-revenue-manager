import type { Member } from '@/types/members'

/*
 * 成员。成员丁没设打款周期（有需要才打款，从不提醒）；成员戊已经停用（没有分成、也没有打款记录，
 * 所以年终结算里不列他，停用的成员这一年有应得或打款时才列）。
 * 删除（只有账目上从没出现过的能删）的几种：甲乙丙丁在分成比例里、有应得、有打款；己只有一笔预支的打款（结余为负）；
 * 庚只在还没生效的比例里；戊、辛什么都没有，能删（戊绑定着平台账号 wu，删的时候解除绑定）。庚、辛已停用（结余 0、
 * 不在今天生效的比例里，不进结余名单和年终结算）。
 * 示例数据模式下新建、改名、停用、删除会改这里的内存（刷新页面复原）；校验在 src/api/endpoints/members.ts。
 */
const members: Member[] = [
  { id: 1, name: '成员甲', is_active: true, payout_cycle_days: 30 },
  { id: 2, name: '成员乙', is_active: true, payout_cycle_days: 30 },
  { id: 3, name: '成员丙', is_active: true, payout_cycle_days: 30 },
  { id: 4, name: '成员丁', is_active: true, payout_cycle_days: null },
  { id: 5, name: '成员戊', is_active: false, payout_cycle_days: 15 },
  { id: 6, name: '成员己', is_active: true, payout_cycle_days: 30 },
  { id: 7, name: '成员庚', is_active: false, payout_cycle_days: null },
  { id: 8, name: '成员辛', is_active: false, payout_cycle_days: null },
]

/** 全部成员（含停用的），按 id（只读视图；写操作见下面的函数）。 */
export const MEMBERS: readonly Member[] = members

export function memberById(id: number): Member | undefined {
  return members.find((m) => m.id === id)
}

export function memberName(id: number): string {
  return memberById(id)?.name ?? `成员 ${id}`
}

/** 新建成员（调用方先校验名称和周期）。 */
/** 发过的最大编号（删掉的不复用；审计里删过的成员壬是 9 号）。 */
let lastMemberId = 9

export function addMember(name: string, payoutCycleDays: number | null): Member {
  lastMemberId = Math.max(lastMemberId, ...members.map((m) => m.id)) + 1
  const member: Member = {
    id: lastMemberId,
    name,
    is_active: true,
    payout_cycle_days: payoutCycleDays,
  }
  members.push(member)
  return member
}

/** 只改 patch 里有的键。成员不存在时返回 undefined。 */
export function patchMember(
  id: number,
  patch: Partial<Pick<Member, 'name' | 'is_active' | 'payout_cycle_days'>>,
): Member | undefined {
  const index = members.findIndex((m) => m.id === id)
  const current = members[index]
  if (!current) return undefined
  const next: Member = { ...current }
  if (patch.name !== undefined) next.name = patch.name
  if (patch.is_active !== undefined) next.is_active = patch.is_active
  if ('payout_cycle_days' in patch) next.payout_cycle_days = patch.payout_cycle_days ?? null
  members[index] = next
  return next
}

/** 删掉成员（调用方先查过能不能删）。成员不存在时返回 undefined。编号不复用。 */
export function removeMember(id: number): Member | undefined {
  lastMemberId = Math.max(lastMemberId, ...members.map((m) => m.id))
  const index = members.findIndex((m) => m.id === id)
  const [gone] = index < 0 ? [] : members.splice(index, 1)
  return gone
}
