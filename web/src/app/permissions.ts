import { useMemo } from 'react'

import { usePrincipal } from '@/api/queries/auth'
import { makePermissions, type Permissions } from '@/lib/perm'

/**
 * 当前账号的生效权限（读 /api/auth/me，按 lib/perm 的规则解析）。会挂起直到账号信息到手。
 * 页面和按钮要不要显示，优先用 app/access.ts 里命名好的谓词，不要在页面里散写节点名。
 */
export function usePermissions(): Permissions {
  const { permissions } = usePrincipal()
  return useMemo(() => makePermissions(permissions), [permissions])
}
