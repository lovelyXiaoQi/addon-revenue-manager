import { brandIconSrc } from '@/api/endpoints/brand'
import { useBrand } from '@/api/queries/brand'
import { DEFAULT_BRAND_NAME } from '@/lib/brand'

/**
 * 侧栏顶部（和设置页左上角）的品牌块：30px 的圆角方块里放团队的图标（裁成方块铺满），右边是团队名称，下面一行小字
 * 「组件管理平台」；没设过名称时只有一行「组件管理平台」。还没取到时只占着位置，不先显示默认的再换掉。
 */
export function Brand() {
  const { brand, ready } = useBrand()
  const name = brand.name.trim()
  return (
    <div className="flex min-h-[34px] items-center gap-2.5 px-1.5 py-0.5">
      <span className="size-[30px] shrink-0 overflow-hidden rounded-lg bg-track">
        {ready && <img src={brandIconSrc(brand.icon_version)} alt="" width={30} height={30} className="size-full object-cover" />}
      </span>
      {ready &&
        (name ? (
          <span className="flex min-w-0 flex-col">
            <strong className="truncate text-base/tight font-semibold text-ink">{name}</strong>
            <span className="text-xs/tight text-ink3">{DEFAULT_BRAND_NAME}</span>
          </span>
        ) : (
          <strong className="truncate text-base/tight font-semibold text-ink">{DEFAULT_BRAND_NAME}</strong>
        ))}
    </div>
  )
}
