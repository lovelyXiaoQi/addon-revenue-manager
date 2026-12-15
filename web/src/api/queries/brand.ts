import { queryOptions, useMutation, useQuery, useQueryClient } from '@tanstack/react-query'

import { fetchBrand, removeBrandIcon, saveBrandAccent, saveBrandName, uploadBrandIcon } from '@/api/endpoints/brand'
import { skipReauthCancelled } from '@/api/http'
import { DEFAULT_BRAND } from '@/lib/brand'
import type { Brand } from '@/types/brand'

/*
 * 团队名称和图标：应用一启动就取（app/app.tsx），全局共用一份；改了之后用回答直接换掉缓存，侧栏、标签标题、图标立刻跟着变。
 * 读不到（网络、后端还没有这个接口）时当作没设过，不挡住页面。
 */

export const brandKeys = {
  all: ['brand'] as const,
}

export const brandQuery = () =>
  queryOptions({
    queryKey: brandKeys.all,
    queryFn: ({ signal }) => fetchBrand({ signal }),
    // 很少改；别的管理员改了的，切回标签页时（过期之后）重新取
    staleTime: 5 * 60_000,
  })

/**
 * 团队名称和图标（还没取到、取不到时是没设过的样子）。ready：有结果了（取到了，或者确定取不到）；loaded：真的取到了
 * （取不到时不能当成「没设过」去要求填团队信息）。error、retry、retrying：取不到时那一行的「重试」。
 */
export function useBrand(): { brand: Brand; ready: boolean; loaded: boolean; error: unknown; retry: () => void; retrying: boolean } {
  const query = useQuery(brandQuery())
  return {
    brand: query.data ?? DEFAULT_BRAND,
    ready: !query.isPending,
    loaded: query.data !== undefined,
    error: query.error,
    retry: () => void query.refetch(),
    retrying: query.isFetching,
  }
}

type MutationOptions = { onError?: (error: unknown) => void }

function useBrandMutation<T>(fn: (input: T) => Promise<Brand>, options: MutationOptions) {
  const client = useQueryClient()
  return useMutation({
    mutationFn: fn,
    onSuccess: (next) => client.setQueryData(brandKeys.all, next),
    ...skipReauthCancelled(options.onError),
  })
}

export function useSaveBrandName(options: MutationOptions = {}) {
  return useBrandMutation((name: string) => saveBrandName(name), options)
}

export function useUploadBrandIcon(options: MutationOptions = {}) {
  return useBrandMutation((file: Blob) => uploadBrandIcon(file), options)
}

export function useSaveBrandAccent(options: MutationOptions = {}) {
  return useBrandMutation((accent: string) => saveBrandAccent(accent), options)
}

export function useRemoveBrandIcon(options: MutationOptions = {}) {
  return useBrandMutation<void>(() => removeBrandIcon(), options)
}
