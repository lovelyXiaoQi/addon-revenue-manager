import { cn } from 'cn'
import { XIcon } from 'lucide-react'
import { useRef, useState } from 'react'

import { TOUCH_TARGET } from '@/components/ui/touch'

import { IconSearch } from './icons'

type SearchBoxProps = {
  /** 地址栏里的搜索词（别处改了它、清除筛选、后退时框里跟着变）。 */
  value: string
  /** 搜索词变了（中文输入法组字时不报，组完才报）。 */
  onChange: (q: string) => void
  /** 读屏用的名字，如「搜索组件」。 */
  label: string
  placeholder?: string
  /** 有搜索词时右边写「匹配的 / 全部」。 */
  shown?: number
  total?: number
  className?: string
}

/**
 * 列表、表格上方的即时搜索（全站一个件）：输入即筛，组字完成后才筛；有内容时右边出清除，Esc 也清除；有搜索词时写「n / 总数」。
 * 匹配规则见 search.ts。宽的时候在工具栏里占一段，手机宽度下占满一行。
 */
export function SearchBox({ value, onChange, label, placeholder = '按名称或作品 ID', shown, total, className }: SearchBoxProps) {
  const [text, setText] = useState(value)
  const [synced, setSynced] = useState(value)
  const composing = useRef(false)
  const input = useRef<HTMLInputElement>(null)
  if (value !== synced) {
    setSynced(value)
    if (value.trim() !== text.trim()) setText(value)
  }
  const clear = () => {
    setText('')
    onChange('')
    input.current?.focus()
  }
  return (
    <div className={cn('flex w-full min-w-0 items-center gap-2 sm:w-auto sm:flex-[0_1_18rem]', className)}>
      <label className="flex h-8 min-w-0 flex-1 items-center gap-2 rounded-md border border-line2 bg-surf px-2.5 text-ink3 transition-colors duration-(--dur-fast) focus-within:border-acc focus-within:outline-1 focus-within:outline-acc hover:border-ink3 pointer-coarse:h-11">
        <IconSearch />
        <span className="sr-only">{label}</span>
        <input
          ref={input}
          type="search"
          value={text}
          placeholder={placeholder}
          autoComplete="off"
          spellCheck={false}
          onCompositionStart={() => {
            composing.current = true
          }}
          onCompositionEnd={(event) => {
            composing.current = false
            onChange(event.currentTarget.value)
          }}
          onChange={(event) => {
            setText(event.target.value)
            if (!composing.current) onChange(event.target.value)
          }}
          onKeyDown={(event) => {
            if (event.key === 'Escape' && text !== '') {
              event.preventDefault()
              event.stopPropagation()
              clear()
            }
          }}
          className="h-full min-w-0 flex-1 bg-transparent text-base text-ink outline-none focus-visible:outline-none [&::-webkit-search-cancel-button]:hidden"
        />
        {text !== '' && (
          <button type="button" aria-label="清除搜索" onClick={clear} className={cn(TOUCH_TARGET, '-mr-1 grid size-6 shrink-0 place-items-center rounded-sm text-ink3 hover:text-ink')}>
            <XIcon aria-hidden className="size-3.5" />
          </button>
        )}
      </label>
      {text.trim() !== '' && total !== undefined && shown !== undefined && <span className="shrink-0 text-xs text-ink3 tabular-nums">{`${shown} / ${total}`}</span>}
    </div>
  )
}
