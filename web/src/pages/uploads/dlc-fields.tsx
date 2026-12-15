import { Combobox } from '@base-ui/react/combobox'
import { CheckIcon, ChevronDownIcon, XIcon } from 'lucide-react'
import { useId } from 'react'

import { Button } from '@/components/ui/button'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import type { BaseDLC, SubmissionDetail, WorkOption } from '@/types/submissions'

import { comboField, comboItem, comboPopup } from './combo-styles'
import { BaseValue, Note } from './form-options-fields'
import { comparable, dlcTypeOf, valueText, workIdsOf, workLabel, workNames, workTail, type FormKey } from './form-model'
import type { FieldProblem, ProblemField } from './submit-check'
import type { FormDraft } from './use-form-draft'

/*
 * 前置组件与主包 / 副包（只有手机版 add-ons 的提交）：资料里类别、标签之后、定价之前的一组。
 * - 主包 / 副包：不设 / 副包两项；副包时旁边是主包的下拉（能输入筛选，项里是作品名和编号后几位）。网易现状是主包时只读：「主包」和
 *   名下副包的个数（点开看名单）；被别处改成了别的时给「恢复为主包」。
 * - 前置组件：下拉，能清空；能选几个看 options.prerequisite_limit（大于 1 时变成多选，选满了不能再加）。
 * - 候选为空时下拉里只有「暂无可选的作品」；现状里的主包、前置组件已不在候选里时，名字从现状里取。
 */

/** 一个可输入筛选的作品下拉：value 为 null 是没选；onClear 给了时有清空（作品操作的挂到主包也用它选主包）。 */
export function WorkPicker({
  candidates,
  names,
  value,
  onChange,
  onClear,
  label,
  invalid,
  disabled = false,
}: {
  candidates: readonly WorkOption[]
  names: ReadonlyMap<string, string>
  value: string | null
  onChange: (id: string) => void
  onClear?: () => void
  label: string
  invalid: boolean
  disabled?: boolean
}) {
  // 现在的值不在候选里（下架了、作品列表还没读到）：也列出来，显示名字
  const ids = candidates.map((c) => c.item_id)
  const items = value !== null && !ids.includes(value) ? [value, ...ids] : ids
  const text = (id: string) => workLabel(id, names)
  return (
    <Combobox.Root<string>
      items={items}
      value={value}
      disabled={disabled}
      itemToStringLabel={text}
      onValueChange={(next, details) => {
        if (details.reason === 'escape-key') {
          details.cancel()
          details.allowPropagation()
          return
        }
        if (next !== null) onChange(next)
      }}
      filter={(id, q) => {
        const query = q.trim().toLowerCase()
        return query === '' || text(id).toLowerCase().includes(query) || id.includes(query)
      }}
    >
      <Combobox.InputGroup className={comboField} data-invalid={invalid || undefined}>
        <Combobox.Input aria-label={label} aria-invalid={invalid || undefined} placeholder="选择" className="h-6 min-w-0 flex-1 border-0 bg-transparent text-base text-ink outline-none placeholder:text-ink3 sm:text-sm" />
        {onClear && value !== null && (
          <button type="button" aria-label={`清空${label}`} onClick={onClear} className="grid size-6 place-items-center rounded-sm text-ink3 hover:bg-hover hover:text-ink">
            <XIcon aria-hidden className="size-3.5" />
          </button>
        )}
        <Combobox.Trigger aria-label={`展开${label}`} className="grid size-6 place-items-center rounded-sm text-ink3 hover:bg-hover hover:text-ink">
          <ChevronDownIcon aria-hidden className="size-4" />
        </Combobox.Trigger>
      </Combobox.InputGroup>
      <Combobox.Portal>
        <Combobox.Positioner className="z-50 outline-none" sideOffset={4}>
          <Combobox.Popup className={comboPopup}>
            <Combobox.Empty>
              <p className="px-2 py-3 text-sm text-ink3">{items.length === 0 ? '暂无可选的作品' : '没有匹配的作品'}</p>
            </Combobox.Empty>
            <Combobox.List>
              {(id: string) => (
                <Combobox.Item key={id} value={id} className={comboItem}>
                  <Combobox.ItemIndicator className="col-start-1 text-acc">
                    <CheckIcon aria-hidden className="size-4" />
                  </Combobox.ItemIndicator>
                  <span className="col-start-2 flex min-w-0 items-baseline justify-between gap-3">
                    <span className="truncate">{text(id)}</span>
                    <span className="shrink-0 font-mono text-xs text-ink3">{workTail(id)}</span>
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

/** 现状是主包：「主包」和名下副包的个数，点开看名单。 */
export function MasterSlaves({ dlc }: { dlc: Pick<BaseDLC, 'slaves'> | null | undefined }) {
  const slaves = dlc?.slaves ?? []
  if (slaves.length === 0) return <span>主包</span>
  return (
    <details className="motion-details group min-w-0">
      <summary className="cursor-pointer select-none">
        主包 <span className="text-ink3">{`· 副包 ${slaves.length} 个`}</span>
      </summary>
      <ul className="mt-1 flex flex-col gap-0.5 text-sm">
        {slaves.map((w) => (
          <li key={w.item_id} className="flex min-w-0 items-baseline justify-between gap-3">
            <span className="truncate text-ink2">{w.item_name || w.item_id}</span>
            <span className="shrink-0 font-mono text-xs text-ink3">{workTail(w.item_id)}</span>
          </li>
        ))}
      </ul>
    </details>
  )
}

/** 能改时的这一组。problemOf：点过「提交审批」时这一项的问题。 */
export function DlcFields({
  detail,
  draft,
  problemOf,
}: {
  detail: SubmissionDetail
  draft: FormDraft
  problemOf: (key: ProblemField, keys?: readonly FormKey[]) => FieldProblem | null
}) {
  const dlcId = useId()
  const prereqId = useId()
  const { options } = detail
  const base = detail.kind === 'update' ? detail.base : undefined
  const was = base?.form ?? null
  const names = workNames(options, base)
  const errorOf = (key: FormKey) => (draft.problem?.field === key ? draft.problem.message : null)
  const type = dlcTypeOf(draft.get('dlc_type'))
  const master = typeof draft.get('dlc_master') === 'string' ? (draft.get('dlc_master') as string) : null
  const prereqs = workIdsOf(draft.get('prerequisite_item_ids'))
  const limit = Math.max(1, options.prerequisite_limit ?? 1)
  const masterLocked = dlcTypeOf(was?.dlc_type) === 'master'
  const bad = {
    type: problemOf('dlc_type', ['dlc_type']),
    master: problemOf('dlc_master', ['dlc_type', 'dlc_master']),
    prereq: problemOf('prerequisite_item_ids'),
  }
  // 和网易现状不一样时标签旁写现状的值
  const baseText = (key: 'dlc' | 'prerequisite_item_ids', keys: readonly FormKey[]) => {
    if (!was) return null
    const differs = keys.some((k) => draft.get(k) !== undefined && comparable(k, draft.get(k)) !== comparable(k, was[k]))
    return differs ? valueText(key, was, options, base) : null
  }
  const dlcError = errorOf('dlc_type') ?? errorOf('dlc_master')
  return (
    <div className="grid grid-cols-1 gap-x-3 gap-y-4 sm:grid-cols-[minmax(0,3fr)_minmax(0,2fr)]">
      <div className="flex min-w-0 flex-col gap-1.5" data-problem={bad.type || bad.master ? true : undefined}>
        <div className="flex items-baseline justify-between gap-3">
          <span id={dlcId} className="text-sm font-medium text-ink">
            主包 / 副包
          </span>
          {/* 现状是主包时下面写的就是现状 */}
          {!masterLocked && <BaseValue text={baseText('dlc', ['dlc_type', 'dlc_master'])} />}
        </div>
        {masterLocked ? (
          <div aria-labelledby={dlcId} className="flex min-h-8 flex-wrap items-center gap-x-3 gap-y-1 text-sm text-ink">
            <MasterSlaves dlc={base?.dlc} />
            {type !== 'master' && (
              <Button size="xs" onClick={() => draft.set('dlc_type', 'master')}>
                恢复为主包
              </Button>
            )}
          </div>
        ) : (
          <div className="flex min-w-0 flex-wrap items-center gap-2">
            <ToggleGroup<string>
              aria-labelledby={dlcId}
              aria-label="主包 / 副包"
              size="sm"
              value={type === 'slave' ? 'slave' : 'off'}
              onValueChange={(next) => {
                if (next === 'slave' || next === 'off') draft.set('dlc_type', next)
              }}
            >
              <ToggleGroupItem value="off">不设</ToggleGroupItem>
              <ToggleGroupItem value="slave">副包</ToggleGroupItem>
            </ToggleGroup>
            {type === 'slave' && (
              <div className="min-w-40 flex-1">
                <WorkPicker
                  candidates={options.dlc_masters ?? []}
                  names={names}
                  value={master}
                  label="主包"
                  invalid={bad.master !== null || errorOf('dlc_master') !== null}
                  onChange={(id) => draft.set('dlc_master', id)}
                />
              </div>
            )}
          </div>
        )}
        <Note text={dlcError ?? bad.type?.note ?? bad.master?.note} />
      </div>

      <div className="flex min-w-0 flex-col gap-1.5" data-problem={bad.prereq ? true : undefined}>
        <div className="flex items-baseline justify-between gap-3">
          <span id={prereqId} className="text-sm font-medium text-ink">
            前置组件
          </span>
          <span className="flex min-w-0 items-baseline gap-3">
            <BaseValue text={baseText('prerequisite_item_ids', ['prerequisite_item_ids'])} />
            {limit > 1 && <span className="text-xs text-ink3 tabular-nums">{`${prereqs.length}/${limit}`}</span>}
          </span>
        </div>
        {limit === 1 ? (
          <WorkPicker
            candidates={options.prerequisites ?? []}
            names={names}
            value={prereqs[0] ?? null}
            label="前置组件"
            invalid={bad.prereq !== null || errorOf('prerequisite_item_ids') !== null}
            onChange={(id) => draft.set('prerequisite_item_ids', [id])}
            onClear={() => draft.set('prerequisite_item_ids', [])}
          />
        ) : (
          <div className="flex flex-col gap-1.5">
            {prereqs.length > 0 && (
              <ul aria-labelledby={prereqId} className="flex flex-wrap gap-1.5">
                {prereqs.map((id) => (
                  <li key={id} className="flex h-[22px] items-center gap-1 rounded-sm bg-track pr-0.5 pl-[7px] text-sm text-ink">
                    {workLabel(id, names)}
                    <button
                      type="button"
                      aria-label={`去掉「${workLabel(id, names)}」`}
                      onClick={() => draft.set('prerequisite_item_ids', prereqs.filter((x) => x !== id))}
                      className="grid size-[18px] place-items-center rounded-sm text-ink3 hover:bg-hover hover:text-ink"
                    >
                      <XIcon aria-hidden className="size-3" />
                    </button>
                  </li>
                ))}
              </ul>
            )}
            <WorkPicker
              candidates={(options.prerequisites ?? []).filter((o) => !prereqs.includes(o.item_id))}
              names={names}
              value={null}
              label="前置组件"
              disabled={prereqs.length >= limit}
              invalid={bad.prereq !== null || errorOf('prerequisite_item_ids') !== null}
              onChange={(id) => draft.set('prerequisite_item_ids', [...prereqs, id])}
            />
          </div>
        )}
        <Note text={errorOf('prerequisite_item_ids') ?? bad.prereq?.note} />
      </div>
    </div>
  )
}
