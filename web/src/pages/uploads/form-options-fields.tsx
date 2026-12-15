import { Combobox } from '@base-ui/react/combobox'
import { cn } from 'cn'
import { CheckIcon, ChevronDownIcon, Plus, XIcon } from 'lucide-react'
import { useId, useMemo, useState } from 'react'
import type * as React from 'react'

import { DatePicker } from '@/components/app/date-picker'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import { UnitInput } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { dayOf } from '@/lib/bjtime'
import { dayShortcuts } from '@/lib/calendar'
import { FormField } from '@/pages/account/form-field'
import type { Day } from '@/types/common'
import type { IdTitle, SubmissionDetail, SubmissionForm, SubmissionTag } from '@/types/submissions'

import {
  OPTIONS_STATUS,
  checkDiscounts,
  comparable,
  discountBad,
  discountDays,
  discountRank,
  discountSpan,
  discountText,
  discountedPrice,
  discountsOf,
  discountsText,
  newDiscount,
  optionsMode,
  labelState,
  labelsOf,
  priceText,
  rankLabel,
  tagProblem,
  tagSuggestions,
  tagsOf,
  valueText,
  zheText,
  type DiscountDraft,
  type FormKey,
} from './form-model'
import { comboField, comboItem, comboPopup } from './combo-styles'
import type { FieldProblem, ProblemField } from './submit-check'
import type { FormDraft } from './use-form-draft'

/*
 * 资料里接上网易配置的那几项（只有手机版 add-ons：options.supported）：次类别、模组类别、modAPI 版本、推荐标签、模组标签、
 * 定价、是否原创。can.edit 时是控件，不能改时是只读的几行（OptionRows）。配置没读到、读失败时只写状态；不支持的类别一句
 * 「这个类别的资料平台不检查」。更新类的提交读到网易现状后，和现状不一样的项在标签旁写出现状的值。
 */

/** 不支持、没读到时代替这几项的一行。 */
export function OptionsNotice({ detail }: { detail: Pick<SubmissionDetail, 'options'> }) {
  const mode = optionsMode(detail)
  if (mode === 'ready') return null
  if (mode === 'unsupported') return <p className="text-sm text-ink3">这个类别的资料平台不检查</p>
  const tag = OPTIONS_STATUS[mode]
  return (
    <div className="flex flex-wrap items-center gap-2 text-sm">
      <span className="font-medium text-ink">类别、标签、定价</span>
      <StatusTag tone={tag.tone}>{tag.label}</StatusTag>
    </div>
  )
}

/** 标签旁的「现状 xxx」：更新类的提交、这一项和网易现状不一样时。 */
export function BaseValue({ text }: { text: string | null }) {
  if (text === null) return null
  return (
    <span className="min-w-0 truncate text-xs text-ink3" title={text}>
      现状 {text || '—'}
    </span>
  )
}

/** modAPI 版本：四十几项，能输入筛选。 */
function VersionPicker({ versions, value, onChange, aria, invalid }: { versions: readonly string[]; value: string | undefined; onChange: (v: string) => void; aria: object; invalid: boolean }) {
  return (
    <Combobox.Root<string>
      items={versions as string[]}
      value={value ?? null}
      onValueChange={(next, details) => {
        if (details.reason === 'escape-key') {
          details.cancel()
          details.allowPropagation()
          return
        }
        if (next !== null) onChange(next)
      }}
      filter={(v, q) => q.trim() === '' || v.includes(q.trim())}
    >
      <Combobox.InputGroup className={comboField} data-invalid={invalid || undefined}>
        <Combobox.Input {...aria} aria-invalid={invalid || undefined} placeholder="选择或输入" className="h-6 min-w-0 flex-1 border-0 bg-transparent text-base text-ink outline-none placeholder:text-ink3" />
        <Combobox.Trigger aria-label="展开版本" className="grid size-6 place-items-center rounded-sm text-ink3 hover:bg-hover hover:text-ink">
          <ChevronDownIcon aria-hidden className="size-4" />
        </Combobox.Trigger>
      </Combobox.InputGroup>
      <Combobox.Portal>
        <Combobox.Positioner className="z-50 outline-none" sideOffset={4}>
          <Combobox.Popup className={comboPopup}>
            <Combobox.Empty>
              <p className="px-2 py-3 text-sm text-ink3">没有这个版本</p>
            </Combobox.Empty>
            <Combobox.List>
              {(v: string) => (
                <Combobox.Item key={v} value={v} className={comboItem}>
                  <Combobox.ItemIndicator className="col-start-1 text-acc">
                    <CheckIcon aria-hidden className="size-4" />
                  </Combobox.ItemIndicator>
                  <span className="col-start-2 tabular-nums">{v}</span>
                </Combobox.Item>
              )}
            </Combobox.List>
          </Combobox.Popup>
        </Combobox.Positioner>
      </Combobox.Portal>
    </Combobox.Root>
  )
}

/** 单选的编号（次类别、模组类别、电脑版次类别）。 */
export function IdSelect({ items, value, onChange, aria, invalid }: { items: readonly IdTitle[]; value: unknown; onChange: (id: number) => void; aria: object; invalid: boolean }) {
  return (
    <Select<string>
      value={typeof value === 'number' ? String(value) : ''}
      onValueChange={(next) => {
        if (next) onChange(Number(next))
      }}
    >
      <SelectTrigger {...aria} aria-invalid={invalid || undefined}>
        <SelectValue>{(v: string) => (v ? (items.find((x) => String(x.id) === v)?.title ?? `#${v}`) : '选择')}</SelectValue>
      </SelectTrigger>
      <SelectContent>
        {items.map((x) => (
          <SelectItem key={x.id} value={String(x.id)}>
            {x.title}
          </SelectItem>
        ))}
      </SelectContent>
    </Select>
  )
}

/** 推荐标签：按组一排可点的标签，各组至少 1 个，合计不超过上限（选满了别的置灰）。 */
function LabelPicker({ detail, value, onChange, labelledBy, invalid }: { detail: SubmissionDetail; value: number[]; onChange: (ids: number[]) => void; labelledBy: string; invalid: boolean }) {
  const { options } = detail
  const state = labelState(options, value)
  return (
    <fieldset aria-labelledby={labelledBy} className="m-0 flex min-w-0 flex-col gap-1.5 border-0 p-0">
      {options.label_groups.map((g) => (
        <div key={g.group} className="flex flex-wrap items-center gap-1.5">
          <span className={cn('w-8 shrink-0 text-xs', invalid && !state.counts.get(g.group) ? 'text-bad' : 'text-ink3')}>{g.title}</span>
          {g.items.map((it) => {
            const on = value.includes(it.id)
            return (
              <button
                key={it.id}
                type="button"
                aria-pressed={on}
                disabled={!on && state.full}
                onClick={() => onChange(on ? value.filter((x) => x !== it.id) : [...value, it.id])}
                className={cn(
                  'h-[26px] rounded-md border px-2 text-sm transition-colors duration-(--dur-fast) disabled:cursor-not-allowed disabled:opacity-40',
                  on ? 'border-brandhov bg-brand font-medium text-brandink' : 'border-line2 bg-surf text-ink hover:bg-hover',
                )}
              >
                {it.title}
              </button>
            )
          })}
        </div>
      ))}
    </fieldset>
  )
}

/** 模组标签：已选的是可以去掉的小标签；输入时从默认标签表里筛出候选，也能加表里没有的（回车）。 */
function TagPicker({
  table,
  value,
  limit,
  onChange,
  aria,
  invalid,
}: {
  table: readonly string[]
  value: SubmissionTag[]
  /** 最多几个（options.tag_limit）：选满了不能再加；已有的超了不裁，只是标红。 */
  limit: number
  onChange: (tags: SubmissionTag[]) => void
  aria: object
  invalid: boolean
}) {
  const [query, setQuery] = useState('')
  const [problem, setProblem] = useState<string | null>(null)
  const full = value.length >= limit
  const suggestions = useMemo(() => (query.trim() && !full ? tagSuggestions(table, query, value, 10) : []), [table, query, value, full])
  const add = (name: string) => {
    const wrong = tagProblem(name, value, limit)
    setProblem(wrong)
    if (wrong) return
    onChange([...value, { name }])
    setQuery('')
  }
  const exact = !full && query.trim() !== '' && !value.some((t) => t.name === query.trim())
  return (
    <div className="flex flex-col gap-1.5">
      <div className={cn(comboField, 'h-auto min-h-8 flex-wrap py-[3px] pl-1.5')} data-invalid={invalid || undefined}>
        {value.map((t) => (
          <span key={t.name} className="flex h-[22px] items-center gap-1 rounded-sm bg-track pr-0.5 pl-[7px] text-sm text-ink">
            {t.name}
            <button
              type="button"
              aria-label={`去掉「${t.name}」`}
              onClick={() => onChange(value.filter((x) => x.name !== t.name))}
              className="grid size-[18px] place-items-center rounded-sm text-ink3 hover:bg-hover hover:text-ink"
            >
              <XIcon aria-hidden className="size-3" />
            </button>
          </span>
        ))}
        <input
          {...aria}
          value={query}
          placeholder={value.length === 0 ? '输入标签，回车添加' : ''}
          readOnly={full && query === ''}
          enterKeyHint="enter"
          onChange={(event) => {
            setQuery(event.target.value)
            setProblem(null)
          }}
          onKeyDown={(event) => {
            if (event.key === 'Enter') {
              event.preventDefault()
              if (query.trim()) add(query.trim())
            } else if (event.key === 'Backspace' && query === '' && value.length > 0) {
              onChange(value.slice(0, -1))
            }
          }}
          className="h-6 min-w-28 flex-1 border-0 bg-transparent px-1 text-base text-ink outline-none placeholder:text-ink3"
        />
        <span className={cn('shrink-0 pr-1 text-xs tabular-nums', value.length > limit ? 'text-bad' : 'text-ink3')}>{`${value.length}/${limit}`}</span>
      </div>
      {(suggestions.length > 0 || exact) && (
        <div className="flex flex-wrap items-center gap-1.5">
          {suggestions.map((s) => (
            <button key={s} type="button" onClick={() => add(s)} className="h-[22px] rounded-sm border border-line2 px-1.5 text-sm text-ink2 hover:bg-hover hover:text-ink">
              {s}
            </button>
          ))}
          {exact && !suggestions.includes(query.trim()) && (
            <button type="button" onClick={() => add(query.trim())} className="h-[22px] rounded-sm border border-dashed border-line2 px-1.5 text-sm text-ink2 hover:bg-hover hover:text-ink">
              {`添加「${query.trim()}」`}
            </button>
          )}
        </div>
      )}
      {problem && (
        <p role="alert" className="text-xs text-bad">
          {problem}
        </p>
      )}
    </div>
  )
}

/** 更新类的提交：这一项现状的值（和这次不一样时）；不是更新、没读到现状、一样时为 null。 */
function useBaseText(detail: SubmissionDetail, draft: FormDraft) {
  const was = detail.base?.form ?? null
  return (key: FormKey | 'price', keys: readonly FormKey[] = [key as FormKey]): string | null => {
    if (!was) return null
    const now = Object.fromEntries(keys.map((k) => [k, draft.get(k)])) as SubmissionForm
    const differs = keys.some((k) => now[k] !== undefined && comparable(k, now[k]) !== comparable(k, was[k]))
    return differs ? valueText(key, was, detail.options) : null
  }
}

/** 一句框下的短话（点过「提交审批」时，需要一句才能明白的）。 */
export function Note({ text }: { text: string | null | undefined }) {
  if (!text) return null
  return (
    <p role="alert" className="text-xs text-bad">
      {text}
    </p>
  )
}

type DiscountFieldProps = {
  detail: SubmissionDetail
  draft: FormDraft
  /** 框里现在的定价和折扣（更新类的提交没改的键是现状的）。 */
  form: SubmissionForm
  /** 点过「提交审批」、服务端说折扣不对时。 */
  problem: FieldProblem | null
  /** 保存时服务端说折扣的形状不对（400 bad_discount）。 */
  error: string | null
  baseText: string | null
}

/** 折扣的一段：开始、结束日期（北京日期）、折扣（原价的百分数），旁边是几折和折后价、删除；出错时下面贴一行短话。 */
function DiscountRow({
  index,
  seg,
  price,
  min,
  max,
  today,
  fixedStart,
  notes,
  onChange,
  onRemove,
}: {
  index: number
  seg: DiscountDraft
  price: number
  min: number
  max: number
  today: Day
  /** 网易上已有的那一段（开始日没改）：开始日可以在今天之前。 */
  fixedStart: boolean
  notes: readonly string[]
  onChange: (next: DiscountDraft) => void
  onRemove: () => void
}) {
  const { from, to } = discountDays(seg)
  const n = index + 1
  const has = (m: string) => notes.includes(m)
  const badBegin = has('开始晚于结束') || has('开始早于今天') || has('时间重叠') || (has('没填日期') && from === '')
  const badEnd = has('已经结束') || has('时间重叠') || (has('没填日期') && to === '')
  const badRate = notes.some((m) => m.startsWith('最低') || m.startsWith('最高') || m.startsWith('折后最低') || m === '没填折扣')
  const after = seg.discount === null ? null : discountedPrice(price, seg.discount)
  // 原生日期框的 min、max 换成日历里点不了的日子：开始不早于今天（网易上已有、没改的那段除外）、不晚于结束；结束不早于今天和开始
  const beginLimits = { ...(fixedStart ? {} : { min: today }), ...(to ? { max: to } : {}) }
  const endLimits = { min: from && from > today ? from : today }
  return (
    <li className="flex flex-col gap-1">
      <div className="flex flex-wrap items-center gap-x-1.5 gap-y-1">
        <DatePicker
          aria={{ 'aria-invalid': badBegin || undefined }}
          value={from}
          today={today}
          limits={beginLimits}
          shortcuts={dayShortcuts(today, ['today'], beginLimits)}
          label={`第 ${n} 段开始日期`}
          placeholder="开始"
          className="h-8 w-[8.75rem] justify-start px-2"
          onChange={(day) => onChange(discountSpan(day, to, seg.discount))}
        />
        <span aria-hidden className="text-ink3">
          ～
        </span>
        <DatePicker
          aria={{ 'aria-invalid': badEnd || undefined }}
          value={to}
          today={today}
          limits={endLimits}
          label={`第 ${n} 段结束日期`}
          placeholder="结束"
          className="h-8 w-[8.75rem] justify-start px-2"
          onChange={(day) => onChange(discountSpan(from, day, seg.discount))}
        />
        <UnitInput
          unit="%"
          aria-label={`第 ${n} 段折扣（原价的百分数）`}
          inputMode="numeric"
          autoComplete="off"
          placeholder={`${min}–${max}`}
          value={seg.discount === null ? '' : String(seg.discount)}
          aria-invalid={badRate || undefined}
          onChange={(e) => {
            const digits = e.target.value.replace(/\D/g, '').slice(0, 3)
            onChange({ ...seg, discount: digits === '' ? null : Number(digits) })
          }}
          containerClassName="w-20"
          className="h-8 text-right"
        />
        {seg.discount !== null && after !== null && (
          <span className={cn('text-sm whitespace-nowrap tabular-nums', badRate ? 'text-bad' : 'text-ink2')}>{`${zheText(seg.discount)} · ${after} 钻石`}</span>
        )}
        <Button size="icon-sm" variant="ghost" aria-label={`删除第 ${n} 段折扣`} onClick={onRemove} className="text-ink3 hover:text-bad">
          <XIcon aria-hidden />
        </Button>
      </div>
      {notes.length > 0 && (
        <p role="alert" className="text-xs text-bad">
          {notes.join('，')}
        </p>
      )}
    </li>
  )
}

/**
 * 限时折扣（钻石定价、档位能打折时才有）：几段紧凑的行，每段开始、结束日期（北京日期）、折扣（原价的百分数，范围写在占位里），
 * 旁边是几折和折后价、删除；「加一段」默认今天到 7 天后、九折，满了置灰。前端能先判的（同服务端的短话）贴在出错的那一段上。
 * 「今天」用服务端给的 options.discount.today_begin_at。更新类的提交定价只读、折扣能改（全部删掉存成空数组）；现状的折扣截断过时
 * 不让改（改了会把取不出的那段覆盖掉）。现状里的平台活动折扣只读列在下面。
 */
function DiscountField({ detail, draft, form, problem, error, baseText }: DiscountFieldProps) {
  const labelId = useId()
  const limits = detail.options.discount
  const today = dayOf(limits.today_begin_at)
  const rank = discountRank(form, detail.options)
  const activity = detail.base?.activity_discounts ?? []
  const truncated = detail.base?.truncated?.includes('discount') ?? false
  if (!rank) return null
  const list = discountsOf(form.discount)
  const base = discountsOf(detail.base?.form?.discount)
  const update = detail.kind === 'update'
  const check = checkDiscounts(list, form, detail.options, base, update)
  const price = typeof form.price === 'number' ? form.price : rank.price
  const write = (next: DiscountDraft[]) => draft.set('discount', next)
  const full = list.length >= limits.max_segments
  return (
    <div className="flex min-w-0 flex-col gap-1.5" data-problem={problem || error || discountBad(check) ? true : undefined}>
      <div className="flex items-baseline justify-between gap-3">
        <span id={labelId} className="text-sm font-medium text-ink">
          限时折扣
        </span>
        <span className="flex min-w-0 items-baseline gap-3">
          <BaseValue text={baseText} />
          {!truncated && <span className="text-xs text-ink3 tabular-nums">{`${list.length}/${limits.max_segments}`}</span>}
        </span>
      </div>
      {truncated ? (
        <p className="flex flex-wrap items-center gap-2 text-sm text-ink tabular-nums">
          <span>{discountsText(base, price) || '—'}</span>
          <StatusTag tone="warn">现状的折扣已截断</StatusTag>
        </p>
      ) : (
        <>
          {list.length > 0 && (
            <ul aria-labelledby={labelId} className="flex flex-col gap-1.5">
              {list.map((seg, i) => (
                <DiscountRow
                  // 段的顺序只在这里变（加在最后、删掉一段）：按位置做键，改日期时焦点不跳
                  key={i}
                  index={i}
                  seg={seg}
                  price={price}
                  min={rank.min_discount}
                  max={limits.max}
                  today={today}
                  fixedStart={base.some((b) => b.begin_at !== null && b.begin_at === seg.begin_at)}
                  notes={check.segments[i] ?? []}
                  onChange={(next) => write(list.map((x, j) => (j === i ? next : x)))}
                  onRemove={() => write(list.filter((_, j) => j !== i))}
                />
              ))}
            </ul>
          )}
          <span>
            <Button size="sm" disabled={full} onClick={() => write([...list, newDiscount(today)])}>
              <Plus aria-hidden />
              加一段
            </Button>
          </span>
        </>
      )}
      {activity.length > 0 && (
        <p className="flex flex-wrap gap-x-2 text-xs text-ink2 tabular-nums">
          <span className="text-ink3">平台活动</span>
          {activity.map((d) => (
            <span key={`${d.begin_at}-${d.end_at}-${d.discount}`}>{discountText(d, price)}</span>
          ))}
        </p>
      )}
      <Note text={error ?? check.block ?? problem?.note} />
    </div>
  )
}

/**
 * 能改时的那几项（options 是 ready 且 supported）。problemOf：点过「提交审批」时这一项的问题（框标红；note 写在框下）。
 * works：模组标签之后、定价之前的那一组（前置组件与主包 / 副包）。
 */
export function OptionFields({
  detail,
  draft,
  problemOf,
  works,
}: {
  detail: SubmissionDetail
  draft: FormDraft
  problemOf: (key: ProblemField, keys?: readonly FormKey[]) => FieldProblem | null
  works?: React.ReactNode
}) {
  const labelsId = useId()
  const priceId = useId()
  const originalId = useId()
  const errorOf = (key: FormKey) => (draft.problem?.field === key ? draft.problem.message : null)
  const baseText = useBaseText(detail, draft)
  const { options } = detail
  // 更新类的提交里没有的键是「照网易上的」：控件上显示现状的值（不动就不发这个键）
  const was = detail.kind === 'update' ? (detail.base?.form ?? null) : null
  const get = (key: FormKey): unknown => {
    const v = draft.get(key)
    return v !== undefined ? v : was?.[key]
  }
  const labels = labelsOf(get('label_type_list'))
  const priceForm = { price_type: get('price_type'), price: get('price'), price_rank: get('price_rank'), discount: get('discount') } as SubmissionForm
  const diamond = priceForm.price_type === 'diamond'
  const update = detail.kind === 'update'
  const state = labelState(options, labels)
  const bad = {
    sub_type: problemOf('sub_type'),
    mod_second_type: problemOf('mod_second_type'),
    mod_version: problemOf('mod_version'),
    labels: problemOf('label_type_list'),
    tags: problemOf('tags'),
    price: problemOf('price', ['price_type', 'price', 'price_rank']),
    discount: problemOf('discount', ['discount']),
  }
  // 档位换成不能打折的、改成免费：已填的折扣清掉
  const dropDiscount = () => {
    if (discountsOf(get('discount')).length > 0) draft.set('discount', [])
  }

  return (
    <div className="flex flex-col gap-4">
      <div className="grid grid-cols-1 gap-x-3 gap-y-4 sm:grid-cols-3">
        <div data-problem={bad.sub_type ? true : undefined}>
          <FormField label="次类别" labelAside={<BaseValue text={baseText('sub_type')} />} error={errorOf('sub_type') ?? bad.sub_type?.note}>
            {(aria) => <IdSelect items={options.sub_types} value={get('sub_type')} onChange={(v) => draft.set('sub_type', v)} aria={aria} invalid={bad.sub_type !== null} />}
          </FormField>
        </div>
        <div data-problem={bad.mod_second_type ? true : undefined}>
          <FormField label="模组类别" labelAside={<BaseValue text={baseText('mod_second_type')} />} error={errorOf('mod_second_type') ?? bad.mod_second_type?.note}>
            {(aria) => (
              <IdSelect items={options.mod_second_types} value={get('mod_second_type')} onChange={(v) => draft.set('mod_second_type', v)} aria={aria} invalid={bad.mod_second_type !== null} />
            )}
          </FormField>
        </div>
        <div data-problem={bad.mod_version ? true : undefined}>
          <FormField label="modAPI 版本" labelAside={<BaseValue text={baseText('mod_version')} />} error={errorOf('mod_version') ?? bad.mod_version?.note}>
            {(aria) => (
              <VersionPicker
                versions={options.mod_versions}
                value={typeof get('mod_version') === 'string' ? (get('mod_version') as string) : undefined}
                onChange={(v) => draft.set('mod_version', v)}
                aria={aria}
                invalid={bad.mod_version !== null}
              />
            )}
          </FormField>
        </div>
      </div>

      <div className="flex flex-col gap-1.5" data-problem={bad.labels ? true : undefined}>
        <div className="flex items-baseline justify-between gap-3">
          <span id={labelsId} className="text-sm font-medium text-ink">
            推荐标签
          </span>
          <span className="flex min-w-0 items-baseline gap-3">
            <BaseValue text={baseText('label_type_list')} />
            {options.label_limit > 0 && <span className={cn('text-xs tabular-nums', state.total > options.label_limit ? 'text-bad' : 'text-ink3')}>{`${state.total}/${options.label_limit}`}</span>}
          </span>
        </div>
        <LabelPicker detail={detail} value={labels} onChange={(ids) => draft.set('label_type_list', ids)} labelledBy={labelsId} invalid={bad.labels !== null} />
        <Note text={errorOf('label_type_list') ?? bad.labels?.note} />
      </div>

      <div data-problem={bad.tags ? true : undefined}>
        <FormField label="模组标签" labelAside={<BaseValue text={baseText('tags')} />} error={errorOf('tags') ?? bad.tags?.note}>
          {(aria) => <TagPicker table={options.tags} value={tagsOf(get('tags'))} limit={options.tag_limit} onChange={(tags) => draft.set('tags', tags)} aria={aria} invalid={bad.tags !== null || tagsOf(get('tags')).length > options.tag_limit} />}
        </FormField>
      </div>

      {works}

      <div className="grid grid-cols-1 gap-x-3 gap-y-4 sm:grid-cols-[minmax(0,2fr)_minmax(0,1fr)]">
        <div className="flex min-w-0 flex-col gap-1.5" data-problem={bad.price ? true : undefined}>
          <span id={priceId} className="text-sm font-medium text-ink">
            定价
          </span>
          {update ? (
            <p aria-labelledby={priceId} className="flex h-8 items-center text-sm text-ink tabular-nums">
              {priceText({ ...(detail.base?.form ?? priceForm), discount: undefined } as SubmissionForm) || '—'}
            </p>
          ) : (
            <div className="flex flex-wrap items-center gap-2">
              <ToggleGroup<string>
                aria-label="定价方式"
                size="sm"
                value={typeof priceForm.price_type === 'string' ? priceForm.price_type : ''}
                onValueChange={(next) => {
                  draft.set('price_type', next)
                  if (next === 'free') {
                    draft.set('price', 0)
                    draft.set('price_rank', null)
                    dropDiscount()
                  }
                }}
              >
                {options.price_types.map((t) => (
                  <ToggleGroupItem key={t.id} value={t.id} className={bad.price && priceForm.price_type === undefined ? 'not-data-pressed:border-bad' : undefined}>
                    {t.title}
                  </ToggleGroupItem>
                ))}
              </ToggleGroup>
              {diamond && (
                <div className="min-w-44 flex-1">
                  <Select<string>
                    value={typeof priceForm.price_rank === 'number' ? String(priceForm.price_rank) : ''}
                    onValueChange={(next) => {
                      const r = options.price_ranks.find((x) => String(x.rank) === next)
                      if (!r) return
                      draft.set('price_rank', r.rank)
                      draft.set('price', r.price)
                      if (!r.can_use_discount) dropDiscount()
                    }}
                  >
                    <SelectTrigger aria-label="钻石档位" aria-invalid={errorOf('price_rank') || errorOf('price') || bad.price ? true : undefined}>
                      <SelectValue>
                        {(v: string) => {
                          const r = options.price_ranks.find((x) => String(x.rank) === v)
                          return r ? rankLabel(r) : '选择档位'
                        }}
                      </SelectValue>
                    </SelectTrigger>
                    <SelectContent>
                      {options.price_ranks.map((r) => (
                        <SelectItem key={r.rank} value={String(r.rank)}>
                          {rankLabel(r)}
                        </SelectItem>
                      ))}
                    </SelectContent>
                  </Select>
                </div>
              )}
            </div>
          )}
          <Note text={errorOf('price_type') ?? errorOf('price') ?? errorOf('price_rank') ?? bad.price?.note} />
        </div>
        <div className="flex min-w-0 flex-col gap-1.5">
          <div className="flex items-baseline justify-between gap-3">
            <span id={originalId} className="text-sm font-medium text-ink">
              是否原创
            </span>
            <BaseValue text={baseText('is_original')} />
          </div>
          <ToggleGroup<string>
            aria-labelledby={originalId}
            aria-label="是否原创"
            size="sm"
            value={get('is_original') === true ? 'yes' : get('is_original') === false ? 'no' : ''}
            onValueChange={(next) => draft.set('is_original', next === 'yes')}
          >
            <ToggleGroupItem value="yes">原创</ToggleGroupItem>
            <ToggleGroupItem value="no">非原创</ToggleGroupItem>
          </ToggleGroup>
          {errorOf('is_original') && (
            <p role="alert" className="text-xs text-bad">
              {errorOf('is_original')}
            </p>
          )}
        </div>
      </div>
      <DiscountField detail={detail} draft={draft} form={priceForm} problem={bad.discount} error={errorOf('discount')} baseText={baseText('discount')} />
    </div>
  )
}

/** 现状 → 这次（只读时，和现状不一样的项）。 */
export function Changed({ before, after }: { before: string; after: React.ReactNode }) {
  return (
    <span className="flex min-w-0 flex-wrap items-baseline gap-x-1.5">
      <span className="text-ink3">{before || '—'}</span>
      <span aria-hidden className="text-ink3">
        →
      </span>
      <span className="sr-only">改成</span>
      <span>{after}</span>
    </span>
  )
}
