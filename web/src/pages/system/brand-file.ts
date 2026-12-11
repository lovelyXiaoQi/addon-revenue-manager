import { iconFileProblem, iconSizeProblem } from '@/lib/brand'

/** 选好的图标文件能不能用：格式（PNG、JPEG）、大小（≤ 1 MB），再读出宽高（各 32–2048 像素）。没问题时返回 null。 */
export async function iconProblem(file: File): Promise<string | null> {
  const basic = iconFileProblem(file)
  if (basic) return basic
  try {
    const bitmap = await createImageBitmap(file)
    const problem = iconSizeProblem(bitmap.width, bitmap.height)
    bitmap.close()
    return problem
  } catch {
    return '图标文件读不出来'
  }
}
