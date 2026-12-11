import { cn } from 'cn'
import { XIcon } from 'lucide-react'
import { useId, useMemo, useState } from 'react'
import type * as React from 'react'

import { LockHint } from '@/components/app/hint'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import type { PermissionNodeInfo } from '@/types/admin'

import {
  advancedPatterns,
  describePattern,
  explainNodes,
  groupNodes,
  isEffective,
  labelOf,
  patternProblem,
  patternSuggestions,
  sourceText,
  type NodeExplain,
  type PatternSource,
  type SourcedPattern,
} from './roles-model'
import { PatternCode, PrivilegedBadge, ScopeBadge } from './roles-perm-view'

type NodePickerProps = {
  registry: readonly PermissionNodeInfo[]
  /** 正在编辑的这组写法（角色的写法，或单独加给账号的写法）。原样保留通配、否定和不认识的写法。 */
  value: readonly string[]
  onChange: (next: string[]) => void
  /** 这组写法在结论里叫什么：角色「X」或单独写法。 */
  self: PatternSource
  /** 别处已有的写法（编辑账号时是所选角色的写法）：只用来显示每一项最后的结论，不改它们。 */
  base?: readonly SourcedPattern[]
  /** 当前登录的人有的权限：没有的不能授予（勾选框禁用并说明原因）。 */
  actorPerms: ReadonlySet<string>
  disabled?: boolean
}

/**
 * 勾选权限节点 + 通配和否定的写法。
 *
 * - 勾选框 = 这组写法里有没有这个节点本身。被通配放行、由 .all 带出的显示为已放行（不能直接取消），
 *   旁边给一个「去掉」，即加一条否定写法；被这组写法的否定去掉的，给一个「撤销」。
 * - 每一项都写出最后的结论（连同别处的写法一起算），以及要双因素身份认证、数据范围。
 * - 当前的人没有的节点不能勾选，行末的锁给出原因（服务端：不能授予你自己没有的权限）。
 * - 通配、否定、不认识的写法单独列出，带说明，可以删；可以照格式加新的。保存时整组原样交给服务端，不会悄悄改掉。
 */
export function NodePicker({ registry, value, onChange, self, base = [], actorPerms, disabled = false }: NodePickerProps) {
  const keys = useMemo(() => registry.map((n) => n.key), [registry])
  const own = useMemo(() => value.map((pattern) => ({ pattern, source: self })), [value, self])
  const combined = useMemo(() => new Map(explainNodes([...base, ...own], keys).map((n) => [n.key, n])), [base, own, keys])
  const mine = useMemo(() => new Map(explainNodes(own, keys).map((n) => [n.key, n])), [own, keys])
  const has = (pattern: string) => value.includes(pattern)

  const toggle = (key: string, checked: boolean) => {
    const rest = value.filter((p) => p !== key && p !== `-${key}`)
    onChange(checked ? [...rest, key] : value.filter((p) => p !== key))
  }
  const addPattern = (pattern: string) => {
    if (!has(pattern)) onChange([...value, pattern])
  }
  const removePattern = (pattern: string) => onChange(value.filter((p) => p !== pattern))

  return (
    <div className="flex flex-col gap-4">
      {groupNodes(registry).map((group) => (
        <fieldset key={group.name} className="flex flex-col">
          <legend className="mb-1 text-xs font-medium text-ink3">{group.name}</legend>
          <ul className="flex flex-col divide-y divide-line rounded-md border border-line">
            {group.nodes.map((info) => {
              const result = combined.get(info.key)
              const ownResult = mine.get(info.key)
              if (!result || !ownResult) return null
              return (
                <NodeRow
                  key={info.key}
                  info={info}
                  keys={keys}
                  self={self}
                  result={result}
                  ownResult={ownResult}
                  exact={has(info.key)}
                  negatedHere={has(`-${info.key}`)}
                  canGrant={actorPerms.has(info.key)}
                  disabled={disabled}
                  registry={registry}
                  onToggle={(checked) => toggle(info.key, checked)}
                  onDeny={() => addPattern(`-${info.key}`)}
                  onUndeny={() => removePattern(`-${info.key}`)}
                />
              )
            })}
          </ul>
        </fieldset>
      ))}
      <AdvancedPatterns
        registry={registry}
        value={value}
        actorPerms={actorPerms}
        disabled={disabled}
        onAdd={addPattern}
        onRemove={removePattern}
      />
    </div>
  )
}

type NodeRowProps = {
  info: PermissionNodeInfo
  keys: readonly string[]
  registry: readonly PermissionNodeInfo[]
  self: PatternSource
  /** 连同别处的写法一起算的结论。 */
  result: NodeExplain
  /** 只看这组写法的结论。 */
  ownResult: NodeExplain
  exact: boolean
  negatedHere: boolean
  canGrant: boolean
  disabled: boolean
  onToggle: (checked: boolean) => void
  onDeny: () => void
  onUndeny: () => void
}

/** 几条写法：这组写法自己的只写写法，别处的带上出处。 */
function SourcedCodes({ patterns, self }: { patterns: readonly SourcedPattern[]; self: PatternSource }) {
  return (
    <>
      {patterns.map((p, i) => (
        <span key={`${sourceText(p.source)}${p.pattern}`}>
          {i > 0 && '、'}
          {p.source !== self && `${sourceText(p.source)}的 `}
          <PatternCode pattern={p.pattern} />
        </span>
      ))}
    </>
  )
}

function NodeRow({ info, keys, registry, self, result, ownResult, exact, negatedHere, canGrant, disabled, onToggle, onDeny, onUndeny }: NodeRowProps) {
  const id = useId()
  const noteId = useId()
  // 这组写法自己用通配放行、或由 .all 带出：看起来是放行的，但不是勾出来的，取消要靠加否定
  const implied = !exact && isEffective(ownResult)
  const cannotGrant = !canGrant && !exact
  const boxDisabled = disabled || implied || cannotGrant

  let note: React.ReactNode = null
  let action: React.ReactNode = null
  if (negatedHere) {
    note = (
      <>
        已用 <PatternCode pattern={`-${info.key}`} /> 去掉，别处给了也不生效
      </>
    )
    action = !disabled && <InlineAction onClick={onUndeny}>撤销否定</InlineAction>
  } else if (result.state === 'denied') {
    note = (
      <>
        被 <SourcedCodes patterns={result.deniedBy} self={self} /> 去掉{exact ? '，勾上也不生效' : ''}
      </>
    )
  } else if (implied) {
    note =
      ownResult.state === 'derived' ? (
        `继承自「${labelOf(registry, ownResult.derivedFrom ?? '')}」`
      ) : (
        <>
          由 <SourcedCodes patterns={ownResult.grantedBy} self={self} /> 放行
        </>
      )
    action = !disabled && <InlineAction onClick={onDeny}>去掉（加否定）</InlineAction>
  } else if (!exact && isEffective(result)) {
    note =
      result.state === 'derived'
        ? `继承自「${labelOf(registry, result.derivedFrom ?? '')}」`
        : `已由${[...new Set(result.grantedBy.map((p) => sourceText(p.source)))].join('、')}给出`
  }

  return (
    <li className={cn('flex items-start gap-2.5 px-3 py-2', cannotGrant && 'bg-bg')}>
      <input
        id={id}
        type="checkbox"
        checked={exact || implied}
        disabled={boxDisabled}
        onChange={(event) => onToggle(event.target.checked)}
        aria-describedby={note ? noteId : undefined}
        className="mt-0.5 size-4 shrink-0 accent-acc disabled:cursor-not-allowed"
      />
      <div className="flex min-w-0 flex-1 flex-col gap-0.5">
        <label htmlFor={id} className={cn('flex flex-wrap items-center gap-x-2 gap-y-1 text-sm', boxDisabled ? 'text-ink2' : 'text-ink')}>
          <span className={cn(result.state === 'denied' && 'line-through')}>{info.label}</span>
          <code className="font-mono text-xs text-ink3">{info.key}</code>
          {info.privileged && <PrivilegedBadge />}
          <ScopeBadge nodeKey={info.key} keys={keys} />
        </label>
        {note && (
          <p id={noteId} className="flex flex-wrap items-center gap-x-2 text-xs text-ink2">
            <span>{note}</span>
            {action}
          </p>
        )}
      </div>
      {/* 整块锁着时（改自己）锁在外面的标题旁，行里不再重复 */}
      {cannotGrant && !disabled && <LockHint what={info.label} reason="超出你的权限" className="mt-0.5" />}
    </li>
  )
}

function InlineAction({ onClick, children }: { onClick: () => void; children: React.ReactNode }) {
  return (
    <button type="button" onClick={onClick} className="text-link text-xs">
      {children}
    </button>
  )
}

type AdvancedProps = {
  registry: readonly PermissionNodeInfo[]
  value: readonly string[]
  actorPerms: ReadonlySet<string>
  disabled: boolean
  onAdd: (pattern: string) => void
  onRemove: (pattern: string) => void
}

/** 通配、否定（和不认识的）写法：列出来带说明，可以删，可以加。 */
function AdvancedPatterns({ registry, value, actorPerms, disabled, onAdd, onRemove }: AdvancedProps) {
  const keys = registry.map((n) => n.key)
  const list = advancedPatterns(value, keys)
  const [draft, setDraft] = useState('')
  const [error, setError] = useState<string | null>(null)
  const inputId = useId()
  const errorId = useId()
  const listId = useId()

  const add = () => {
    const result = patternProblem(draft, actorPerms, registry)
    if ('error' in result) {
      setError(result.error)
      return
    }
    onAdd(result.pattern)
    setDraft('')
    setError(null)
  }

  return (
    <section aria-labelledby={`${inputId}-title`} className="flex flex-col gap-2 rounded-md border border-line px-3 py-3">
      <p id={`${inputId}-title`} className="text-sm font-medium text-ink">
        通配和否定
      </p>
      {list.length === 0 ? (
        <p className="text-sm text-ink3">—</p>
      ) : (
        <ul className="flex flex-col gap-1.5">
          {list.map((pattern) => {
            const info = describePattern(pattern, registry)
            return (
              <li key={pattern} className="flex items-start gap-2 text-sm">
                <PatternCode pattern={pattern} className="mt-0.5 shrink-0" />
                <span className={cn('min-w-0 flex-1 text-xs', info.matches.length === 0 ? 'text-bad' : 'text-ink2')}>{info.text}</span>
                {!disabled && (
                  <Button size="icon-sm" variant="ghost" aria-label={`删掉写法 ${pattern}`} onClick={() => onRemove(pattern)} className="-my-1 shrink-0">
                    <XIcon aria-hidden className="size-3.5" />
                  </Button>
                )}
              </li>
            )
          })}
        </ul>
      )}
      {!disabled && (
        <div className="flex flex-col gap-1">
          <div className="flex flex-wrap items-center gap-2">
            <label htmlFor={inputId} className="sr-only">
              加一条写法
            </label>
            <Input
              id={inputId}
              value={draft}
              list={listId}
              autoComplete="off"
              spellCheck={false}
              placeholder="items.*、-payments.view.all"
              onChange={(event) => {
                setDraft(event.target.value)
                if (error) setError(null)
              }}
              onKeyDown={(event) => {
                if (event.key === 'Enter') {
                  event.preventDefault()
                  add()
                }
              }}
              aria-invalid={error ? true : undefined}
              aria-describedby={error ? errorId : undefined}
              className="h-7 max-w-72 flex-1 font-mono text-sm"
            />
            <datalist id={listId}>
              {patternSuggestions(keys, value).map((p) => (
                <option key={p} value={p}>
                  {p}
                </option>
              ))}
            </datalist>
            <Button size="sm" onClick={add} disabled={draft.trim() === ''}>
              加上
            </Button>
          </div>
          {error && (
            <p id={errorId} role="alert" className="text-xs text-bad">
              {error}
            </p>
          )}
        </div>
      )}
    </section>
  )
}
