import { cn } from 'cn'
import { useEffect, useId, useState } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { errorMessage } from '@/api/http'
import { useSaveBrandAccent } from '@/api/queries/brand'
import { setAccentPreview } from '@/app/accent-style'
import { IconCheck } from '@/components/app/icons'
import { useUnsavedGuard } from '@/components/app/use-unsaved-guard'
import { Button } from '@/components/ui/button'
import { UnitInput } from '@/components/ui/input'
import { Tooltip, TooltipContent, TooltipTrigger } from '@/components/ui/tooltip'
import { ACCENT_PRESETS, contrast, DEFAULT_PRESET_ID, normalizeHex, presetById, presetOf } from '@/lib/accent'

/*
 * 系统 → 团队信息的「主色」：几套预设、自定义颜色。挑的时候整个页面先换成它看效果（只在这个页面上、不写缓存），
 * 「保存」以后所有人打开都是它；离开时没保存就换回保存的那个。没设过（""）的是默认那一套。
 */

const DEFAULT_COLOR = presetById(DEFAULT_PRESET_ID)?.color ?? ''

/** accent 在色块、色值框里的颜色（"" = 默认那一套的颜色）。 */
const colorOf = (accent: string) => (accent === '' ? DEFAULT_COLOR : accent)

/** 挑中的颜色存成什么：默认那一套的颜色存 ""。 */
const accentOf = (hex: string) => (hex === DEFAULT_COLOR ? '' : hex)

/** 色值框里输的：带不带「#」都认。 */
const typedHex = (raw: string) => normalizeHex(raw.trim().startsWith('#') ? raw : `#${raw.trim()}`)

/** 色块上的勾用黑的还是白的。 */
const checkColor = (hex: string) => (contrast(hex, '#ffffff') >= contrast(hex, '#000000') ? '#ffffff' : '#000000')

const SWATCH_CLASS =
  'relative grid size-8 shrink-0 place-items-center rounded-full outline-offset-2 sm:size-7 pointer-coarse:size-9 focus-visible:outline-2 focus-visible:outline-acc'

function Swatch({ name, color, selected, onPick }: { name: string; color: string; selected: boolean; onPick: () => void }) {
  return (
    <Tooltip>
      <TooltipTrigger
        render={
          <button
            type="button"
            aria-label={name}
            aria-pressed={selected}
            onClick={onPick}
            style={{ backgroundColor: color, color: checkColor(color) }}
            className={cn(SWATCH_CLASS, 'shadow-[inset_0_0_0_1px_rgb(0_0_0/0.12)]', selected && 'ring-2 ring-ink ring-offset-2 ring-offset-surf')}
          />
        }
      >
        {selected && <IconCheck aria-hidden className="size-4" />}
      </TooltipTrigger>
      <TooltipContent>{name}</TooltipContent>
    </Tooltip>
  )
}

/** 自定义：色块背后是浏览器的取色器；挑的是自定义颜色时色块就是那个颜色。 */
function CustomSwatch({ color, selected, onPick }: { color: string; selected: boolean; onPick: (hex: string) => void }) {
  return (
    <label
      style={selected ? { backgroundColor: color, color: checkColor(color) } : undefined}
      className={cn(
        SWATCH_CLASS,
        'cursor-pointer shadow-[inset_0_0_0_1px_rgb(0_0_0/0.12)] has-focus-visible:outline-2 has-focus-visible:outline-acc',
        selected
          ? 'ring-2 ring-ink ring-offset-2 ring-offset-surf'
          : 'bg-[conic-gradient(#e5484d,#f5a524,#46a758,#0090ff,#8e4ec6,#e5484d)]',
      )}
    >
      <input
        type="color"
        aria-label="自定义"
        value={color}
        onChange={(event) => {
          const hex = normalizeHex(event.target.value)
          if (hex) onPick(hex)
        }}
        className="absolute inset-0 size-full cursor-pointer opacity-0"
      />
      {selected && <IconCheck aria-hidden className="size-4" />}
    </label>
  )
}

/** 主色：预设色块、自定义取色器和色值框；「保存」「恢复默认」。 */
export function AccentRow({ saved }: { saved: string }) {
  const labelId = useId()
  const [draft, setDraft] = useState(saved)
  const [text, setText] = useState(colorOf(saved))
  const [base, setBase] = useState(saved)
  // 保存了、别处改了：换成新的
  if (base !== saved) {
    setBase(saved)
    setDraft(saved)
    setText(colorOf(saved))
  }
  const [problem, setProblem] = useState<string | null>(null)
  const [restoring, setRestoring] = useState(false)
  const save = useSaveBrandAccent({ onError: (error) => setProblem(errorMessage(error, '保存失败')) })
  const changed = draft !== saved
  useUnsavedGuard({ dirty: changed })

  // 挑的时候整个页面先换成它；离开这个页面时换回保存的
  useEffect(() => setAccentPreview(changed ? draft : null), [changed, draft])
  useEffect(() => () => setAccentPreview(null), [])

  const color = colorOf(draft)
  const preset = presetOf(draft)
  const textValid = typedHex(text) !== null

  const pick = (hex: string) => {
    setDraft(accentOf(hex))
    setText(hex)
    setProblem(null)
  }

  const commit = (accent: string, restore: boolean) => {
    setProblem(null)
    setRestoring(restore)
    save.mutate(accent, { onSuccess: () => toast.success(restore ? '已恢复默认主色' : '主色已保存') })
  }

  const submit = (event: React.FormEvent) => {
    event.preventDefault()
    if (!changed || save.isPending) return
    commit(draft, false)
  }

  return (
    <form noValidate onSubmit={submit}>
      <fieldset aria-labelledby={labelId} className="flex min-w-0 flex-col gap-1.5">
        <legend id={labelId} className="mb-1.5 text-sm font-medium text-ink">
          主色
        </legend>
        <div className="flex flex-wrap items-center gap-x-3 gap-y-3">
          <div className="grid grid-cols-5 gap-3 sm:flex sm:flex-wrap sm:items-center sm:gap-2 pointer-coarse:sm:gap-3">
            {ACCENT_PRESETS.map((item) => (
              <Swatch
                key={item.id}
                name={item.id === DEFAULT_PRESET_ID ? `${item.name}（默认）` : item.name}
                color={item.color}
                selected={preset?.id === item.id}
                onPick={() => pick(item.color)}
              />
            ))}
            <CustomSwatch color={color} selected={!preset} onPick={pick} />
          </div>
          <div className="flex flex-wrap items-center gap-2">
            <UnitInput
              unit={preset?.name ?? ''}
              value={text}
              aria-label="色值"
              aria-invalid={!textValid || undefined}
              spellCheck={false}
              autoComplete="off"
              maxLength={9}
              readOnly={save.isPending}
              onChange={(event) => {
                setText(event.target.value)
                const hex = typedHex(event.target.value)
                if (hex) {
                  setDraft(accentOf(hex))
                  setProblem(null)
                }
              }}
              onBlur={() => {
                if (!textValid) setText(color)
              }}
              containerClassName="w-32"
              className="font-mono"
            />
            <Button type="submit" variant="primary" disabled={!changed} loading={save.isPending && !restoring}>
              保存
            </Button>
            <Button
              type="button"
              variant="ghost"
              disabled={saved === '' || save.isPending}
              loading={save.isPending && restoring}
              onClick={() => commit('', true)}
            >
              恢复默认
            </Button>
          </div>
        </div>
        {problem && (
          <p role="alert" className="text-xs text-bad">
            {problem}
          </p>
        )}
      </fieldset>
    </form>
  )
}
