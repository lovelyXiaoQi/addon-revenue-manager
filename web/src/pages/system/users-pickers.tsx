import { Combobox } from '@base-ui/react/combobox'
import { cn } from 'cn'
import { CheckIcon, ChevronDownIcon, XIcon } from 'lucide-react'
import { useMemo } from 'react'

import type { ComponentOption, MemberOption } from '@/types/admin'

/*
 * 可搜索的选择：绑定的成员（单选，可以不绑定）、授权的组件（多选）。输入名字筛选，不用填 ID。
 * 基于 Base UI 的 Combobox；外观与 ui/select、ui/input 一致。
 */

const fieldClassName =
  'flex min-h-8 w-full min-w-0 flex-wrap items-center gap-1 rounded-md border border-line2 bg-surf px-1.5 py-[3px] text-base text-ink transition-colors duration-(--dur-fast) hover:border-ink3 focus-within:border-acc focus-within:outline-1 focus-within:outline-offset-0 focus-within:outline-acc has-[input[disabled]]:cursor-not-allowed has-[input[disabled]]:bg-track'

const inputClassName =
  'h-6 min-w-24 flex-1 border-0 bg-transparent px-1 text-base text-ink outline-none placeholder:text-ink3 disabled:cursor-not-allowed'

const popupClassName =
  'max-h-[min(var(--available-height),20rem)] w-(--anchor-width) max-w-(--available-width) origin-(--transform-origin) overflow-y-auto overscroll-contain rounded-lg border border-line2 bg-surf p-1 text-ink shadow-overlay outline-none transition-[opacity,scale] duration-(--dur-fast) ease-(--ease-enter) data-ending-style:scale-[0.98] data-ending-style:opacity-0 data-starting-style:scale-[0.98] data-starting-style:opacity-0'

const itemClassName =
  'grid min-h-8 cursor-default grid-cols-[1rem_1fr] items-center gap-2 rounded-md px-2 py-1 text-base text-ink outline-none select-none data-highlighted:bg-hover data-selected:font-medium'

type Labelled = { id?: string; 'aria-describedby'?: string; 'aria-invalid'?: true }

/**
 * Base UI 的 Combobox 在列表收起时按 Esc 会清空已选的值（像搜索框的「清除」）。在这里那等于悄悄解绑成员、
 * 去掉全部授权组件，所以不接受这种改动；Esc 照常往外传，由对话框处理（关掉对话框，和别处一致）。
 */
function escapeClears(details: { reason: string; cancel: () => void; allowPropagation: () => void }): boolean {
  if (details.reason !== 'escape-key') return false
  details.cancel()
  details.allowPropagation()
  return true
}

function includesText(haystack: readonly string[], query: string): boolean {
  const q = query.trim().toLowerCase()
  return q === '' || haystack.some((s) => s.toLowerCase().includes(q))
}

// ───────────────────────── 成员（单选）─────────────────────────

type MemberPickerProps = Labelled & {
  options: readonly MemberOption[] | undefined
  value: number | null
  onChange: (id: number | null) => void
  disabled?: boolean
}

/** 选一位成员，或者不绑定（点右边的 × 清掉）。在职的在前，停用的标出来。 */
export function MemberPicker({ options, value, onChange, disabled, ...aria }: MemberPickerProps) {
  const items = useMemo(() => (options ?? []).toSorted((a, b) => Number(b.is_active) - Number(a.is_active) || a.id - b.id), [options])
  const selected = items.find((m) => m.id === value) ?? null
  const unknown = value !== null && !selected
  return (
    <Combobox.Root<MemberOption>
      items={items}
      value={selected}
      onValueChange={(next, details) => {
        if (!escapeClears(details)) onChange(next?.id ?? null)
      }}
      itemToStringLabel={(m) => m.name}
      filter={(m, q) => includesText([m.name], q)}
      disabled={disabled || options === undefined}
    >
      <Combobox.InputGroup className={cn(fieldClassName, 'pr-1')}>
        <Combobox.Input
          {...aria}
          placeholder={options === undefined ? '正在读取成员…' : unknown ? `成员 #${value}（不在名单里）` : '不绑定'}
          className={inputClassName}
        />
        {selected && !disabled && (
          <Combobox.Clear aria-label="不绑定成员" className="grid size-6 place-items-center rounded-sm text-ink3 hover:bg-hover hover:text-ink">
            <XIcon aria-hidden className="size-3.5" />
          </Combobox.Clear>
        )}
        <Combobox.Trigger aria-label="展开成员名单" className="grid size-6 place-items-center rounded-sm text-ink3 hover:bg-hover hover:text-ink">
          <ChevronDownIcon aria-hidden className="size-4" />
        </Combobox.Trigger>
      </Combobox.InputGroup>
      <Combobox.Portal>
        <Combobox.Positioner className="z-50 outline-none" sideOffset={4}>
          <Combobox.Popup className={popupClassName}>
            <Combobox.Empty>
              <p className="px-2 py-3 text-sm text-ink3">没有叫这个名字的成员</p>
            </Combobox.Empty>
            <Combobox.List>
              {(m: MemberOption) => (
                <Combobox.Item key={m.id} value={m} className={itemClassName}>
                  <Combobox.ItemIndicator className="col-start-1 text-acc">
                    <CheckIcon aria-hidden className="size-4" />
                  </Combobox.ItemIndicator>
                  <span className="col-start-2 truncate">
                    {m.name}
                    {!m.is_active && <span className="ml-1.5 text-sm text-ink3">已停用</span>}
                  </span>
                </Combobox.Item>
              )}
            </Combobox.List>
          </Combobox.Popup>
        </Combobox.Positioner>
      </Combobox.Portal>
    </Combobox.Root>
  )
}

// ───────────────────────── 组件（多选）─────────────────────────

type ComponentPickerProps = Labelled & {
  options: readonly ComponentOption[] | undefined
  value: readonly number[]
  onChange: (ids: number[]) => void
  disabled?: boolean
}

const componentName = (c: ComponentOption) => c.name || c.item_id

/** 选若干组件：已选的是可以去掉的小标签，输入名字、作品 ID 或网易账号筛选。 */
export function ComponentPicker({ options, value, onChange, disabled, ...aria }: ComponentPickerProps) {
  // 从未上架的组件不列（已经选了的照样显示，能去掉）
  const items = useMemo(() => (options ?? []).filter((c) => !c.unlisted || value.includes(c.id)), [options, value])
  const selected = items.filter((c) => value.includes(c.id))
  // 名单里没有的 id（例如读不到组件名单时）也要显示，并且能去掉
  const missing = value.filter((id) => !items.some((c) => c.id === id))
  return (
    <Combobox.Root<ComponentOption, true>
      multiple
      items={items}
      value={selected}
      onValueChange={(next, details) => {
        if (!escapeClears(details)) onChange([...next.map((c) => c.id), ...missing])
      }}
      itemToStringLabel={componentName}
      filter={(c, q) => includesText([c.name, c.item_id, c.account_label], q)}
      disabled={disabled || options === undefined}
    >
      <Combobox.InputGroup className={fieldClassName}>
        <Combobox.Chips className="contents">
          {selected.map((c) => (
            <Combobox.Chip
              key={c.id}
              aria-label={componentName(c)}
              className="flex h-[22px] max-w-full items-center gap-1 rounded-sm bg-track pr-0.5 pl-[7px] text-sm text-ink outline-none data-highlighted:bg-sel focus-within:bg-sel"
            >
              <span className="truncate">{componentName(c)}</span>
              {!disabled && (
                <Combobox.ChipRemove aria-label={`去掉「${componentName(c)}」`} className="grid size-[18px] place-items-center rounded-sm text-ink3 hover:bg-hover hover:text-ink">
                  <XIcon aria-hidden className="size-3" />
                </Combobox.ChipRemove>
              )}
            </Combobox.Chip>
          ))}
        </Combobox.Chips>
        {missing.map((id) => (
          <span key={id} className="flex h-[22px] items-center gap-1 rounded-sm bg-track pr-0.5 pl-[7px] text-sm text-ink2">
            组件 #{id}
            {!disabled && (
              <button
                type="button"
                aria-label={`去掉组件 #${id}`}
                onClick={() => onChange(value.filter((v) => v !== id))}
                className="grid size-[18px] place-items-center rounded-sm text-ink3 hover:bg-hover hover:text-ink"
              >
                <XIcon aria-hidden className="size-3" />
              </button>
            )}
          </span>
        ))}
        <Combobox.Input
          {...aria}
          placeholder={options === undefined ? '读不到组件名单' : value.length > 0 ? '' : '组件名、作品 ID、网易账号'}
          className={inputClassName}
        />
      </Combobox.InputGroup>
      <Combobox.Portal>
        <Combobox.Positioner className="z-50 outline-none" sideOffset={4}>
          <Combobox.Popup className={popupClassName}>
            <Combobox.Empty>
              <p className="px-2 py-3 text-sm text-ink3">没有找到这样的组件</p>
            </Combobox.Empty>
            <Combobox.List>
              {(c: ComponentOption) => (
                <Combobox.Item key={c.id} value={c} className={itemClassName}>
                  <Combobox.ItemIndicator className="col-start-1 text-acc">
                    <CheckIcon aria-hidden className="size-4" />
                  </Combobox.ItemIndicator>
                  <span className="col-start-2 flex min-w-0 items-baseline justify-between gap-3">
                    <span className="truncate">{componentName(c)}</span>
                    <span className="shrink-0 text-xs text-ink3">{c.account_label}</span>
                  </span>
                </Combobox.Item>
              )}
            </Combobox.List>
          </Combobox.Popup>
        </Combobox.Positioner>
      </Combobox.Portal>
    </Combobox.Root>
  )
}
