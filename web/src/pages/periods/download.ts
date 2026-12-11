/** 让浏览器把一段文字存成文件（导出 CSV 用）。不经过服务器，也不需要额外的依赖。 */
export function downloadText(fileName: string, text: string, type = 'text/csv;charset=utf-8'): void {
  const url = URL.createObjectURL(new Blob([text], { type }))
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
