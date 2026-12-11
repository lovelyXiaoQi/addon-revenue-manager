/*
 * 平台带的命令行工具 arrisctl（internal/api/routes_client.go）：GET /api/client/latest 给出这一版带的文件，
 * GET /api/client/download/{name} 下载（会话 Cookie，Content-Disposition: attachment）。
 */

export type ClientOS = 'windows' | 'darwin' | 'linux'
export type ClientArch = 'amd64' | 'arm64'

export type ClientFile = {
  os: ClientOS
  arch: ClientArch
  /** 文件名，下载用 GET /api/client/download/{name}。 */
  name: string
  /** 字节数。 */
  size: number
  /** 64 位小写十六进制。 */
  sha256: string
}

/** GET /api/client/latest。 */
export type ClientRelease = {
  /** 原样显示，不解析（打了标签的前面带标签）。 */
  version: string
  /** 顺序固定：windows/amd64、darwin/arm64、darwin/amd64、linux/amd64；这一版没带时为空数组，校验不过的那一个不列。 */
  files: ClientFile[]
}
