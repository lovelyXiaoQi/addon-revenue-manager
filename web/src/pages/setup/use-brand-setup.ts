import { useBrand } from '@/api/queries/brand'
import { useAccess } from '@/app/access'

import type { BrandSetup } from './setup-model'

/**
 * 团队信息那一步要不要做（见 setup-model 的 pendingSetup）：能改团队信息、团队名称还没设过。
 * ready：能下结论了（团队信息还在取的时候，能改的人先等一等，免得先进了平台又被带走）；取不到时当设过，不挡人。
 */
export function useBrandSetup(): BrandSetup & { ready: boolean } {
  const can = useAccess()
  const { brand, ready, loaded } = useBrand()
  const canEdit = can('brand')
  return { canEdit, named: !loaded || brand.name.trim() !== '', ready: !canEdit || ready }
}
