/** 让浏览器把一段文字存成文件（恢复码）。在浏览器里完成，内容不经过服务器、不进存储。 */
export function saveTextFile(fileName: string, text: string): void {
  const url = URL.createObjectURL(new Blob([text], { type: 'text/plain;charset=utf-8' }))
  const link = document.createElement('a')
  link.href = url
  link.download = fileName
  link.hidden = true
  document.body.append(link)
  link.click()
  link.remove()
  // 下载已经开始；等这一轮事件结束再释放地址
  window.setTimeout(() => URL.revokeObjectURL(url), 0)
}
