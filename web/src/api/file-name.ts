/*
 * 下载文件的文件名（api/http.ts 的 apiDownload 用）。单独成文件：没有运行时依赖，node --test 可以直接加载。
 */

/**
 * 从 Content-Disposition 里取文件名：先看 filename*（RFC 5987，UTF-8 百分号编码，中文名在这里），再看 filename。
 * 拿不到、写法不对时返回 null，由调用方用自己的名字。
 */
export function fileNameFromDisposition(header: string | null): string | null {
  if (!header) return null
  const extended = /filename\*\s*=\s*([^']*)'[^']*'([^;]+)/i.exec(header)
  if (extended?.[2] && (extended[1] ?? '').toLowerCase() === 'utf-8') {
    try {
      const name = decodeURIComponent(extended[2].trim())
      if (name) return name
    } catch {
      // 编码坏了：退回 filename
    }
  }
  const plain = /filename\s*=\s*(?:"([^"]*)"|([^;]+))/i.exec(header)
  const name = (plain?.[1] ?? plain?.[2] ?? '').trim()
  return name || null
}
