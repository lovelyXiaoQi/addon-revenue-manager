import { apiFetch } from '@/api/http'
import { sampleResponse, usesBackendAuth } from '@/api/sample'
import { sampleClientDownload, sampleClientRelease } from '@/fixtures/client'
import type { ClientRelease } from '@/types/client'

/*
 * 命令行工具的下载（internal/api/routes_client.go）：任何登录的完整会话都能取，不要权限节点。
 * 下载直接用 <a href download>（会话 Cookie；服务端带 Content-Disposition: attachment）。错误：404 not_found、
 * 429 rate_limited（每人每分钟 6 次，带 retry_after）——出在浏览器的下载里。
 * 开发服务器上选了示例身份时改用示例数据（`if (import.meta.env.DEV && …)`，生产构建里整段删掉）。
 */

type Options = { signal?: AbortSignal }

/** GET /api/client/latest：这一版带的命令行工具。 */
export async function fetchClientRelease(options: Options = {}): Promise<ClientRelease> {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleResponse(() => sampleClientRelease())
  return apiFetch<ClientRelease>('/api/client/latest', { signal: options.signal })
}

/** GET /api/client/download/{name} 的地址（name 只认 latest 里列的文件名）。 */
export function clientDownloadHref(name: string): string {
  if (import.meta.env.DEV && !usesBackendAuth()) return sampleClientDownload(name)
  return `/api/client/download/${encodeURIComponent(name)}`
}
