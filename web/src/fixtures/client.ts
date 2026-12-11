import type { ClientRelease } from '@/types/client'

/*
 * 示例数据：平台带的命令行工具（GET /api/client/latest）。写成函数，不在模块顶层调用（生产构建里连同数据一起删掉）。
 * 摘要是虚构的；开发服务器的地址加 ?sample-client=none 时演示这一版没带命令行工具。
 */

/** 一个看起来像 SHA-256 的十六进制串（虚构）。 */
function fakeDigest(seed: string): string {
  let h = 0x811c9dc5
  let out = ''
  while (out.length < 64) {
    for (const ch of seed + out.length) h = Math.imul(h ^ ch.charCodeAt(0), 0x01000193) >>> 0
    out += h.toString(16).padStart(8, '0')
  }
  return out.slice(0, 64)
}

export function sampleClientRelease(): ClientRelease {
  if (new URLSearchParams(window.location.search).get('sample-client') === 'none') return { version: '20261209-16cf2b7a1c3e', files: [] }
  const files = [
    { os: 'windows', arch: 'amd64', name: 'arrisctl-windows-amd64.exe', size: 9_043_456 },
    { os: 'darwin', arch: 'arm64', name: 'arrisctl-darwin-arm64', size: 8_587_458 },
    { os: 'darwin', arch: 'amd64', name: 'arrisctl-darwin-amd64', size: 9_011_376 },
    { os: 'linux', arch: 'amd64', name: 'arrisctl-linux-amd64', size: 8_896_696 },
  ] as const
  return { version: 'v0.9.0-20261209-16cf2b7a1c3e', files: files.map((f) => ({ ...f, sha256: fakeDigest(f.name) })) }
}

/** 示例里的下载：一小段文字（开发服务器没有这些文件）。 */
export function sampleClientDownload(name: string): string {
  return `data:application/octet-stream;base64,${btoa(`sample ${name}\n`)}`
}
