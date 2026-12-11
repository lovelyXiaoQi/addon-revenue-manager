import { useQueryClient } from '@tanstack/react-query'
import { ArrowDown, ArrowUp, X } from 'lucide-react'
import { useId, useState } from 'react'
import { toast } from 'sonner'

import { errorIndexOf, errorMessage, isApiError } from '@/api/http'
import { periodKeys, useSetPeriodDeductions } from '@/api/queries/periods'
import { useAccess } from '@/app/access'
import { Num } from '@/components/app/num'
import { Panel, PanelHeader } from '@/components/app/panel'
import { StatusTag } from '@/components/app/status-tag'
import { DiscardDialog } from '@/components/app/unsaved-guard'
import { formChanged, useUnsavedGuard } from '@/components/app/use-unsaved-guard'
import { Badge } from '@/components/ui/badge'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Select, SelectContent, SelectItem, SelectTrigger, SelectValue } from '@/components/ui/select'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { periodName } from '@/lib/period'
import type { Deduction, PeriodDetail } from '@/types/periods'

import {
  GROUP_LABEL,
  KIND_LABEL,
  byGroup,
  checkDrafts,
  draftOf,
  errorTarget,
  groupOf,
  scopeText,
  valueText,
  type DeductionDraft,
  type DeductionGroup,
  type DraftError,
} from './deduction-model'
import { componentName, rowLabel } from './period-model'

/*
 * 结算期的扣除项（概览里各账号到账的上面）：税费 → 共有成本 → 组件成本，每项的方式与数值、范围和本期扣了多少（各行合计；没算过的
 * 是按现在的扣除项预览的，灰字）。这一次没落到任何行上的项弱化、标「未生效」。
 * 能管理收益的人在这里加、改、删、调顺序，保存时整表替换（带版本；被别人改过时提示刷新）。算后改过、算不下去的标在标题旁。
 */

type ScopeOption = { value: string; label: string }

/** 范围的选项：全部、各「账号 × 平台」；组件成本是这一期有分成的组件。 */
function scopeOptions(detail: PeriodDetail): { rows: ScopeOption[]; components: ScopeOption[] } {
  const rows = detail.accounts.map((a) => ({ value: `${a.account_id}:${a.platform}`, label: rowLabel(a) }))
  const seen = new Set<number>()
  const components: ScopeOption[] = []
  for (const r of detail.records) {
    if (r.shares.length === 0 || seen.has(r.component_id)) continue
    seen.add(r.component_id)
    components.push({ value: `c:${r.component_id}`, label: componentName(r) })
  }
  // 已经设了、这一期不在明细里的组件也要能显示
  for (const d of detail.deductions?.items ?? []) {
    if (d.component_id === null || seen.has(d.component_id)) continue
    seen.add(d.component_id)
    components.push({ value: `c:${d.component_id}`, label: d.component_name || `组件 #${d.component_id}` })
  }
  return { rows: [{ value: 'all', label: '全部' }, ...rows], components }
}

function accountLabelOf(detail: PeriodDetail) {
  return (id: number) => detail.accounts.find((a) => a.account_id === id)?.account_label ?? `账号 #${id}`
}

/**
 * 本期金额（服务端给的全期合计）：有算过的行、算后没改过时是定格的；否则是按现在的扣除项预览的，灰字。没落到行上、算不下去的是「—」。
 */
function AmountCell({ item, preview }: { item: Deduction; preview: boolean }) {
  const fen = item.amount_fen ?? null
  return (
    <span className={preview || fen === null ? 'text-ink3' : undefined}>
      <Num value={fen} kind="fen" />
    </span>
  )
}

function ItemsTable({ detail, items }: { detail: PeriodDetail; items: readonly Deduction[] }) {
  const accountLabel = accountLabelOf(detail)
  const preview = !(detail.progress.calculated > 0 && !detail.deductions?.changed_after_calculation)
  // 算不下去的是哪一项（服务端给的位置）
  const broken = detail.deductions?.error?.index ?? null
  const ordered = byGroup(items.map((d, position) => ({ ...d, position })))
  return (
    <Table density="compact">
      <TableCaption>{`${periodName(detail.period)} 结算期的扣除项`}</TableCaption>
      <TableHeader>
        <TableRow>
          <TableHead>名称</TableHead>
          <TableHead>阶段</TableHead>
          <TableHead numeric>数值</TableHead>
          <TableHead>范围</TableHead>
          <TableHead numeric>本期（元）</TableHead>
        </TableRow>
      </TableHeader>
      <TableBody>
        {ordered.map((d) => {
          const off = d.applied === false
          return (
            <TableRow key={`${d.stage}-${d.name}`} className={off ? 'text-ink3' : undefined}>
              <TableRowHeader className={off ? 'font-normal text-ink3' : undefined}>
                <span className="inline-flex items-center gap-1.5">
                  {d.name}
                  {off && <Badge>未生效</Badge>}
                  {d.position === broken && <StatusTag tone="bad">算不下去</StatusTag>}
                </span>
              </TableRowHeader>
              <TableCell className={off ? undefined : 'text-ink2'}>{GROUP_LABEL[groupOf(d)]}</TableCell>
              <TableCell numeric>{valueText(d)}</TableCell>
              <TableCell className="whitespace-nowrap">{scopeText(d, accountLabel)}</TableCell>
              <TableCell numeric>
                <AmountCell item={d} preview={preview} />
              </TableCell>
            </TableRow>
          )
        })}
      </TableBody>
    </Table>
  )
}

let nextKey = 1
const newKey = () => `n${nextKey++}`

const blankDraft = (): DeductionDraft => ({ key: newKey(), name: '', group: 'tax', kind: 'percent', value: '', scope: 'all' })

/** 比较改没改过时不看行的 key（每次打开都重新编）。 */
const withoutKey = ({ key: _key, ...rest }: DeductionDraft) => rest

type EditorProps = { detail: PeriodDetail; onDone: () => void }

/** 编辑：每项一行（名称、阶段、方式、数值、范围、上移下移删除），最下面是添加、取消、保存。 */
function Editor({ detail, onDone }: EditorProps) {
  const source = detail.deductions
  const [initial] = useState<DeductionDraft[]>(() => {
    const list = byGroup(source?.items ?? []).map((d) => draftOf(d, newKey()))
    return list.length > 0 ? list : [blankDraft()]
  })
  const [drafts, setDrafts] = useState<DeductionDraft[]>(initial)
  // 改过（增删、挪动、改了哪一格）没保存：跳页、刷新、点「取消」先问
  const dirty = formChanged(initial.map(withoutKey), drafts.map(withoutKey))
  useUnsavedGuard({ dirty })
  const [asking, setAsking] = useState(false)
  const cancel = () => (dirty ? setAsking(true) : onDone())
  const [errors, setErrors] = useState<DraftError[]>([])
  const [failure, setFailure] = useState<{ message: string; stale: boolean } | null>(null)
  const client = useQueryClient()
  const save = useSetPeriodDeductions(detail.period.id, {
    onError: (e) => {
      if (isApiError(e) && e.code === 'deductions_stale') {
        setFailure({ message: '扣除项已被改过', stale: true })
        return
      }
      if (isApiError(e)) {
        const target = errorTarget(e.code, errorIndexOf(e), drafts.length)
        if (target) {
          setErrors([{ ...target, message: e.message }])
          return
        }
      }
      setFailure({ message: errorMessage(e, '保存失败'), stale: false })
    },
  })
  const options = scopeOptions(detail)
  const id = useId()

  const update = (index: number, patch: Partial<DeductionDraft>) => {
    setDrafts((list) => list.map((d, i) => (i === index ? { ...d, ...patch } : d)))
    setErrors((list) => list.filter((e) => e.index !== index))
    setFailure(null)
  }
  const move = (index: number, by: -1 | 1) => {
    setDrafts((list) => {
      const next = [...list]
      const [item] = next.splice(index, 1)
      if (item) next.splice(index + by, 0, item)
      return next
    })
    setErrors([])
  }
  const remove = (index: number) => {
    setDrafts((list) => list.filter((_, i) => i !== index))
    setErrors([])
  }
  const changeGroup = (index: number, group: DeductionGroup) => {
    const d = drafts[index]
    if (!d) return
    // 组件成本只能指组件；别的不能指组件
    const scope = group === 'component' ? (d.scope.startsWith('c:') ? d.scope : '') : d.scope.startsWith('c:') ? 'all' : d.scope
    update(index, { group, scope })
  }
  const submit = () => {
    if (save.isPending) return
    const checked = checkDrafts(drafts)
    if (checked.errors.length > 0) {
      setErrors(checked.errors)
      return
    }
    save.mutate(
      { revision: source?.revision ?? 0, items: checked.items },
      {
        onSuccess: () => {
          toast.success(`已保存 ${periodName(detail.period)} 的扣除项`)
          onDone()
        },
      },
    )
  }
  const errorOf = (index: number, field: DraftError['field']) => errors.find((e) => e.index === index && e.field === field)
  const cell = (index: number, field: DraftError['field']) => {
    const e = errorOf(index, field)
    return e ? { 'aria-invalid': true as const, 'aria-describedby': `${id}-${index}-${field}` } : {}
  }
  const message = (index: number, field: DraftError['field']) => {
    const e = errorOf(index, field)
    return e ? (
      <span id={`${id}-${index}-${field}`} role="alert" className="mt-0.5 block text-xs whitespace-normal text-bad">
        {e.message}
      </span>
    ) : null
  }

  return (
    <div className="flex flex-col">
      {drafts.length > 0 && (
        <Table density="compact">
          <TableCaption>编辑扣除项</TableCaption>
          <TableHeader>
            <TableRow>
              <TableHead>名称</TableHead>
              <TableHead>阶段</TableHead>
              <TableHead>方式</TableHead>
              <TableHead numeric>数值</TableHead>
              <TableHead>范围</TableHead>
              <TableHead>
                <span className="sr-only">调整</span>
              </TableHead>
            </TableRow>
          </TableHeader>
          <TableBody>
            {drafts.map((d, index) => {
              const scopes = d.group === 'component' ? options.components : options.rows
              const label = `第 ${index + 1} 项`
              return (
                <TableRow key={d.key} className="align-top">
                  <TableCell className="min-w-36">
                    <Input
                      value={d.name}
                      onChange={(e) => update(index, { name: e.target.value })}
                      aria-label={`${label}名称`}
                      maxLength={40}
                      className="h-[30px] px-2 text-sm"
                      {...cell(index, 'name')}
                    />
                    {message(index, 'name')}
                  </TableCell>
                  <TableCell>
                    <Select<DeductionGroup> value={d.group} onValueChange={(v) => v && changeGroup(index, v)}>
                      <SelectTrigger aria-label={`${label}阶段`} className="h-[30px] w-28 text-sm">
                        <SelectValue>{(v: DeductionGroup) => GROUP_LABEL[v]}</SelectValue>
                      </SelectTrigger>
                      <SelectContent>
                        {(['tax', 'cost', 'component'] as const).map((g) => (
                          <SelectItem key={g} value={g}>
                            {GROUP_LABEL[g]}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                  </TableCell>
                  <TableCell>
                    <Select<Deduction['kind']> value={d.kind} onValueChange={(v) => v && update(index, { kind: v, value: '' })}>
                      <SelectTrigger aria-label={`${label}方式`} className="h-[30px] w-28 text-sm">
                        <SelectValue>{(v: Deduction['kind']) => KIND_LABEL[v]}</SelectValue>
                      </SelectTrigger>
                      <SelectContent>
                        <SelectItem value="percent">{KIND_LABEL.percent}</SelectItem>
                        <SelectItem value="fixed">{KIND_LABEL.fixed}</SelectItem>
                      </SelectContent>
                    </Select>
                  </TableCell>
                  <TableCell numeric>
                    <span className="inline-flex items-center gap-1">
                      <Input
                        value={d.value}
                        onChange={(e) => update(index, { value: e.target.value })}
                        aria-label={`${label}${d.kind === 'percent' ? '比例（%）' : '金额（元）'}`}
                        inputMode="decimal"
                        autoComplete="off"
                        placeholder={d.kind === 'percent' ? '0' : '0.00'}
                        className="h-[30px] w-24 px-2 text-right text-sm tabular-nums"
                        {...cell(index, 'value')}
                      />
                      <span className="w-4 text-left text-xs text-ink3">{d.kind === 'percent' ? '%' : '元'}</span>
                    </span>
                    {message(index, 'value')}
                  </TableCell>
                  <TableCell>
                    <Select<string> value={d.scope} onValueChange={(v) => v !== null && update(index, { scope: v })}>
                      <SelectTrigger aria-label={`${label}范围`} className="h-[30px] w-36 text-sm" {...cell(index, 'scope')}>
                        <SelectValue>{(v: string) => [...scopes, ...options.rows, ...options.components].find((o) => o.value === v)?.label ?? (d.group === 'component' ? '选组件' : '全部')}</SelectValue>
                      </SelectTrigger>
                      <SelectContent>
                        {scopes.map((o) => (
                          <SelectItem key={o.value} value={o.value}>
                            {o.label}
                          </SelectItem>
                        ))}
                      </SelectContent>
                    </Select>
                    {message(index, 'scope')}
                  </TableCell>
                  <TableCell className="whitespace-nowrap">
                    <span className="inline-flex items-center">
                      <Button variant="ghost" size="icon-sm" className="size-7 text-ink3" disabled={index === 0} onClick={() => move(index, -1)} aria-label={`${label}上移`}>
                        <ArrowUp aria-hidden className="size-3.5" />
                      </Button>
                      <Button
                        variant="ghost"
                        size="icon-sm"
                        className="size-7 text-ink3"
                        disabled={index === drafts.length - 1}
                        onClick={() => move(index, 1)}
                        aria-label={`${label}下移`}
                      >
                        <ArrowDown aria-hidden className="size-3.5" />
                      </Button>
                      <Button variant="ghost" size="icon-sm" className="size-7 text-ink3 hover:text-bad" onClick={() => remove(index)} aria-label={`删除${label}`}>
                        <X aria-hidden className="size-3.5" />
                      </Button>
                    </span>
                  </TableCell>
                </TableRow>
              )
            })}
          </TableBody>
        </Table>
      )}
      <div className="flex flex-wrap items-center justify-between gap-2 border-t border-line px-(--panel-x) py-2.5">
        <Button size="sm" onClick={() => setDrafts((list) => [...list, blankDraft()])} disabled={drafts.length >= 40}>
          添加
        </Button>
        <span className="flex flex-wrap items-center justify-end gap-2">
          {failure && (
            <span role="alert" className="text-sm text-bad">
              {failure.message}
            </span>
          )}
          {failure?.stale && (
            <Button
              size="sm"
              onClick={() => {
                void client.invalidateQueries({ queryKey: periodKeys.detail(detail.period.id) })
                onDone()
              }}
            >
              刷新
            </Button>
          )}
          {errors.length > 0 && !failure && <span className="text-sm text-bad">{`${new Set(errors.map((e) => e.index)).size} 项有误`}</span>}
          <Button size="sm" onClick={cancel} disabled={save.isPending}>
            取消
          </Button>
          <Button size="sm" variant="primary" loading={save.isPending} onClick={submit}>
            保存
          </Button>
        </span>
      </div>
      <DiscardDialog open={asking} onDiscard={onDone} onKeep={() => setAsking(false)} />
    </div>
  )
}

/** 扣除项一块；只有 .own 的人（deductions 为 null）整块不显示。 */
export function DeductionsPanel({ detail, onCalculate, className }: { detail: PeriodDetail; onCalculate: (() => void) | null; className?: string }) {
  const can = useAccess()
  const manage = can('manageIncome')
  const [editing, setEditing] = useState(false)
  const deductions = detail.deductions
  if (!deductions) return null
  const { items } = deductions
  const groups = new Set(items.map(groupOf))
  const description = items.length > 0 ? (['tax', 'cost', 'component'] as const).filter((g) => groups.has(g)).map((g) => `${GROUP_LABEL[g]} ${items.filter((d) => groupOf(d) === g).length}`).join(' · ') : undefined
  return (
    <Panel className={className}>
      <PanelHeader
        title="扣除项"
        description={description}
        actions={
          <>
            {deductions.changed_after_calculation && <StatusTag tone="warn">算后改过</StatusTag>}
            {deductions.error && <StatusTag tone="bad">算不下去</StatusTag>}
            {deductions.changed_after_calculation && onCalculate && (
              <Button size="xs" onClick={onCalculate}>
                重新计算
              </Button>
            )}
            {manage && !editing && (
              <Button size="xs" onClick={() => setEditing(true)}>
                {items.length > 0 ? '编辑' : '添加'}
              </Button>
            )}
          </>
        }
      />
      {deductions.error && (
        <output className="block border-b border-line px-(--panel-x) py-2 text-sm text-bad">{deductions.error.detail}</output>
      )}
      {editing ? <Editor detail={detail} onDone={() => setEditing(false)} /> : items.length > 0 && <ItemsTable detail={detail} items={items} />}
    </Panel>
  )
}
