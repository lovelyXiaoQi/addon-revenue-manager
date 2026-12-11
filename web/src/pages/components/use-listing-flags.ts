import { useQuery } from '@tanstack/react-query'
import { useMemo } from 'react'

import { componentsQuery } from '@/api/queries/components'
import { useAccess } from '@/app/access'
import type { Platform } from '@/types/common'

/**
 * 按组件 id 认的上架情况，用组件列表（GET /api/components）给的标记：哪些从未上架（never_listed）、哪些免费（free）、
 * 哪些要设分成比例（needs_shares）、哪些「组件 × 平台」没上过架（platforms[].never_listed）。
 */
export type ListingFlags = {
  /** 取到了组件列表（有看组件的权限）；没取到时下面都是空的，调用方照接口自己的字段显示。 */
  known: boolean
  unlisted: ReadonlySet<number>
  free: ReadonlySet<number>
  needsShares: ReadonlySet<number>
  /** `${component_id}:${platform}` */
  unlistedPlatforms: ReadonlySet<string>
  /** 每个网易账号下从未上架的组件个数（没有的不在里面）。 */
  unlistedByAccount: ReadonlyMap<number, number>
}

const EMPTY: ListingFlags = {
  known: false,
  unlisted: new Set(),
  free: new Set(),
  needsShares: new Set(),
  unlistedPlatforms: new Set(),
  unlistedByAccount: new Map(),
}

export const platformKey = (componentId: number, platform: Platform) => `${componentId}:${platform}`

/**
 * 流水、拉取状态、网易账号这些页面的数据里没有作品的上架情况：有看组件的权限时从组件列表取，
 * 没有权限时都当成上过架、收费（照原来显示）。
 */
export function useListingFlags(): ListingFlags {
  const can = useAccess()
  const components = useQuery({ ...componentsQuery(), enabled: can('components') })
  const list = components.data
  return useMemo(() => {
    if (!list) return EMPTY
    const unlisted = new Set<number>()
    const free = new Set<number>()
    const needsShares = new Set<number>()
    const unlistedPlatforms = new Set<string>()
    const unlistedByAccount = new Map<number, number>()
    for (const c of list) {
      if (c.never_listed) {
        unlisted.add(c.id)
        unlistedByAccount.set(c.account_id, (unlistedByAccount.get(c.account_id) ?? 0) + 1)
      }
      if (c.free) free.add(c.id)
      if (c.needs_shares) needsShares.add(c.id)
      for (const p of c.platforms) if (p.never_listed) unlistedPlatforms.add(platformKey(c.id, p.platform))
    }
    return { known: true, unlisted, free, needsShares, unlistedPlatforms, unlistedByAccount }
  }, [list])
}
