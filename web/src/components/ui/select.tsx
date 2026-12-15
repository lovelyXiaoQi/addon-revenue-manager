import { Select as SelectPrimitive } from '@base-ui/react/select'
import { cn } from 'cn'
import { CheckIcon, ChevronDownIcon } from 'lucide-react'

const Select = SelectPrimitive.Root

function SelectTrigger({ className, children, ...props }: SelectPrimitive.Trigger.Props) {
  return (
    <SelectPrimitive.Trigger
      data-slot="select-trigger"
      className={cn(
        'flex h-8 w-full min-w-0 items-center justify-between gap-2 rounded-md border border-line2 bg-surf pr-2 pl-2.5 text-left text-base whitespace-nowrap text-ink transition-colors duration-(--dur-fast) outline-none select-none hover:border-ink3 focus-visible:border-acc focus-visible:outline-1 focus-visible:outline-offset-0 focus-visible:outline-acc disabled:cursor-not-allowed disabled:opacity-50 aria-invalid:border-bad data-popup-open:border-acc',
        className,
      )}
      {...props}
    >
      {children}
      <SelectPrimitive.Icon className="flex text-ink3">
        <ChevronDownIcon aria-hidden className="size-4" />
      </SelectPrimitive.Icon>
    </SelectPrimitive.Trigger>
  )
}

function SelectValue({ className, ...props }: SelectPrimitive.Value.Props) {
  return (
    <SelectPrimitive.Value
      data-slot="select-value"
      className={cn('truncate data-placeholder:text-ink3', className)}
      {...props}
    />
  )
}

function SelectContent({
  className,
  children,
  ...props
}: SelectPrimitive.Popup.Props) {
  return (
    <SelectPrimitive.Portal>
      <SelectPrimitive.Positioner
        className="z-50 outline-none select-none"
        sideOffset={4}
        alignItemWithTrigger={false}
      >
        <SelectPrimitive.Popup
          data-slot="select-content"
          className={cn(
            'min-w-(--anchor-width) origin-(--transform-origin) rounded-lg border border-line2 bg-surf p-1 text-ink shadow-overlay outline-none transition-[opacity,scale] duration-(--dur-fast) ease-(--ease-enter) data-ending-style:scale-[0.98] data-ending-style:opacity-0 data-starting-style:scale-[0.98] data-starting-style:opacity-0',
            className,
          )}
          {...props}
        >
          <SelectPrimitive.List className="max-h-(--available-height) overflow-y-auto">
            {children}
          </SelectPrimitive.List>
        </SelectPrimitive.Popup>
      </SelectPrimitive.Positioner>
    </SelectPrimitive.Portal>
  )
}

function SelectItem({ className, children, ...props }: SelectPrimitive.Item.Props) {
  return (
    <SelectPrimitive.Item
      data-slot="select-item"
      className={cn(
        'relative flex min-h-8 cursor-default items-center rounded-md pr-8 pl-2 text-base text-ink outline-none select-none data-disabled:pointer-events-none data-disabled:opacity-50 data-highlighted:bg-hover data-selected:font-medium',
        className,
      )}
      {...props}
    >
      <SelectPrimitive.ItemText className="truncate">{children}</SelectPrimitive.ItemText>
      <SelectPrimitive.ItemIndicator className="absolute right-2 flex">
        <CheckIcon aria-hidden className="size-4 text-acc" />
      </SelectPrimitive.ItemIndicator>
    </SelectPrimitive.Item>
  )
}

export { Select, SelectContent, SelectItem, SelectTrigger, SelectValue }
