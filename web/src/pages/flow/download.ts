/** blob: 地址留多久再释放：有的浏览器在点击之后才开始读它，释放早了下载会失败。 */
const REVOKE_AFTER_MS = 30_000

/**
 * 让浏览器保存一个文件。导出时内容已经取回来了（blob: 地址，见 api/endpoints/flow 的 exportFlow），
 * 这里只是让浏览器按给定的文件名存下来，过一会儿释放地址。
 */
export function downloadUrl(url: string, fileName: string): void {
  const link = document.createElement('a')
  link.href = url
  link.download = fileName
  link.hidden = true
  document.body.append(link)
  link.click()
  link.remove()
  if (url.startsWith('blob:')) window.setTimeout(() => URL.revokeObjectURL(url), REVOKE_AFTER_MS)
}
