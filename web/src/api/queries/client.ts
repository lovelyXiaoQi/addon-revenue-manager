import { queryOptions, useQuery } from '@tanstack/react-query'

import { fetchClientRelease } from '@/api/endpoints/client'

export { clientDownloadHref } from '@/api/endpoints/client'

export const clientKeys = {
  all: ['client'] as const,
  latest: () => [...clientKeys.all, 'latest'] as const,
}

export const clientReleaseQuery = () => queryOptions({ queryKey: clientKeys.latest(), queryFn: ({ signal }) => fetchClientRelease({ signal }) })

/** 这一版带的命令行工具：不挂起，面板自己显示加载和出错。 */
export function useClientRelease() {
  return useQuery(clientReleaseQuery())
}
