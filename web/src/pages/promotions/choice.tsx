import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'

// 只有几个选项的设置（件数、提前几周、星期几）用切换组：点一下就选好，手机上也好点，不用下拉框。
export function Choice<V extends string>({ label, value, options, onChange }: {
  label: string; value: V; options: readonly { value: V; label: string }[]; onChange: (v: V) => void
}) {
  return (
    <div className="flex min-w-0 flex-col gap-1.5">
      <span className="text-sm font-medium text-ink">{label}</span>
      <ToggleGroup<V> size="sm" aria-label={label} value={value} onValueChange={onChange} className="flex-wrap">
        {options.map((o) => <ToggleGroupItem key={o.value} value={o.value}>{o.label}</ToggleGroupItem>)}
      </ToggleGroup>
    </div>
  )
}
