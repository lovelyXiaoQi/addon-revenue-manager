import type { MemberDeleteBlocker } from '@/types/members'

import { SHARE_SETS } from './components.ts'
import { PAYMENTS } from './payments.ts'
import { PERIOD_DETAILS } from './periods.ts'

/**
 * 示例里成员不能删的原因（同 catalog.memberBlockersSQL）：在任何一套分成比例里（含历史的、还没生效的）、有应得记录、
 * 有打款记录；能删时为空数组。按现在的示例数据算（记了打款、设了比例之后跟着变）。
 */
export function memberDeleteBlockers(id: number): MemberDeleteBlocker[] {
  const out: MemberDeleteBlocker[] = []
  if (SHARE_SETS.some((set) => set.entries.some((e) => e.member_id === id))) out.push('shares')
  if (PERIOD_DETAILS.some((d) => d.member_shares.some((s) => s.member_id === id))) out.push('earned')
  if (PAYMENTS.some((p) => p.member_id === id)) out.push('payments')
  return out
}
