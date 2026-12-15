import { useMutation } from '@tanstack/react-query'
import { cn } from 'cn'
import { PencilIcon, SlidersHorizontalIcon } from 'lucide-react'
import { useState } from 'react'

import { liveNowSeconds } from '@/api/clock'
import { savePromotionRule } from '@/api/endpoints/promotions'
import { errorMessage } from '@/api/http'
import { StateLine } from '@/components/app/empty-state'
import { FormError, FormField } from '@/components/app/form-field'
import { Hint, LockHint } from '@/components/app/hint'
import { Panel, PanelHeader } from '@/components/app/panel'
import { SearchBox } from '@/components/app/search-box'
import { SortBar, SortHead } from '@/components/app/sort-head'
import { Stamp } from '@/components/app/stamp'
import { StatusTag } from '@/components/app/status-tag'
import { Toolbar } from '@/components/app/toolbar'
import { GuardedDialog } from '@/components/app/unsaved-guard'
import { useTableSort } from '@/components/app/use-table-sort'
import { formChanged, useDialogForm } from '@/components/app/use-unsaved-guard'
import { Button } from '@/components/ui/button'
import { DialogBody, DialogContent, DialogFooter, DialogHeader, DialogTitle } from '@/components/ui/dialog'
import { Input } from '@/components/ui/input'
import { Table, TableBody, TableCaption, TableCell, TableHead, TableHeader, TableRow, TableRowHeader } from '@/components/ui/table'
import { ToggleGroup, ToggleGroupItem } from '@/components/ui/toggle-group'
import { useMediaQuery } from '@/pages/components/use-media-query'
import type { ApplicationTarget, MaterialSummary, PlanRow, PlanState, PromotionRule, WeekPlan } from '@/types/promotions'

import { filterPlan, MODE_NAMES, PLAN_STATES, planSortValue, type PlanSortKey } from './material-model'
import { Pager, SIZE, WorkName } from './promotion-shared'
import { Choice } from './choice'
import { CAP_OPTIONS, LEAD_OPTIONS, WEEKDAY_OPTIONS } from './schedule-model'

type Props = {
  id: number
  /** 选中的那一周的预演；没有（不在预演范围里的周）时为空。 */
  plan?: WeekPlan
  rule: PromotionRule
  editable: MaterialSummary[]
  edit: (component: number) => void
  apply?: (target: ApplicationTarget) => void
  /** 「立即申请」此刻不能点的原因；为空时可以点。 */
  lock?: string | null
  manage: boolean
  onRuleSaved: () => void
}

// 选中那一周的候选名单。周由页面顶上的周卡片选，这里不再有选周的控件；统计压成标题后面的一行。
export function PreviewPanel({ id, plan, rule, editable, edit, apply, lock, manage, onRuleSaved }: Props) {
  const [settings, setSettings] = useState(false)
  return (
    <>
      <Panel>
        <PanelHeader title="候选名单" description={plan && <PlanStats plan={plan} />} actions={
          <div className="flex flex-wrap items-center gap-3">
            <span className="text-sm text-ink3 tabular-nums max-sm:hidden">提前 {rule.lead_weeks} 周 · 每周上限 {rule.weekly_cap} 件</span>
            {manage && <Button size="sm" onClick={() => setSettings(true)}><SlidersHorizontalIcon />预演规则</Button>}
          </div>
        } />
        {!plan ? <StateLine>这一周没有预演</StateLine> : <PlanList key={plan.start_time} plan={plan} editable={editable} edit={edit} apply={apply} lock={lock} />}
      </Panel>
      {settings && <GuardedDialog open onClose={() => setSettings(false)}>
        <RuleForm id={id} rule={rule} onDone={() => { setSettings(false); onRuleSaved() }} />
      </GuardedDialog>}
    </>
  )
}

// 「已申请 2 · 可新增 3 · 拟申请 3 · 备选 2」。整周被挡住或余量读不出来时没有名额可算，后三项写「—」，不写 0。
function PlanStats({ plan }: { plan: WeekPlan }) {
  const counted = plan.capacity !== null
  return (
    <span className="inline-flex flex-wrap items-center gap-x-1.5 tabular-nums">
      <span className="inline-flex items-center gap-1">已申请 <b className="font-medium text-ink">{plan.used}</b><Hint label="已申请的口径">手机版与电脑版合计</Hint></span>
      <span aria-hidden>·</span><span>可新增 <b className="font-medium text-ink">{plan.capacity ?? '—'}</b></span>
      <span aria-hidden>·</span><span>拟申请 <b className={cn('font-medium', counted ? 'text-acc' : 'text-ink')}>{counted ? plan.selected : '—'}</b></span>
      <span aria-hidden>·</span><span>备选 <b className="font-medium text-ink">{counted ? plan.reserve : '—'}</b></span>
    </span>
  )
}

function planStatus(row: PlanRow) {
  const tag = PLAN_STATES[row.state]
  return <StatusTag tone={tag.tone}>{tag.label}{row.rank ? ' · ' + row.rank : ''}</StatusTag>
}

const SORT_LABELS: Record<PlanSortKey, string> = { plan: '本周安排', name: '组件', mode: '参与方式', last: '上次申请', version: '版本' }

function PlanList({ plan, editable, edit, apply, lock }: Pick<Props, 'editable' | 'edit' | 'apply' | 'lock'> & { plan: WeekPlan }) {
  const narrow = useMediaQuery('(width < 48rem)')
  const active = plan.rows.filter((r) => r.state === 'selected' || r.state === 'reserve').length
  // 手机上默认只看拟申请和备选（要做的就这几件），「全部」可以展开；宽屏默认全部。
  const [filter, setFilter] = useState(() => narrow && active ? 'active' : 'all')
  const [q, setQ] = useState('')
  const [index, setIndex] = useState(0)
  const sort = useTableSort<PlanSortKey>('plan_sort', { plan: 'asc', name: 'asc', mode: 'asc', last: 'desc', version: 'desc' }, { key: 'plan', dir: 'asc' })
  const states = (Object.keys(PLAN_STATES) as PlanState[]).filter((state) => plan.rows.some((row) => row.state === state))
  const options = narrow
    ? [...(active ? [{ value: 'active', label: '拟申请+备选', count: active }] : []), { value: 'all', label: '全部', count: plan.rows.length }]
    : [{ value: 'all', label: '全部', count: plan.rows.length }, ...states.map((state) => ({ value: state, label: PLAN_STATES[state].label, count: plan.rows.filter((r) => r.state === state).length }))]
  const shown = options.some((o) => o.value === filter) ? filter : options[0]?.value ?? 'all'
  const list = sort.apply(filterPlan(plan.rows, shown, q), planSortValue(plan.rows))
  const page = Math.min(index, Math.max(0, Math.ceil(list.length / SIZE) - 1))
  const visible = list.slice(page * SIZE, (page + 1) * SIZE)
  const canEdit = new Set(editable.map((m) => m.component_id))
  const hasActions = canEdit.size > 0 || (!!apply && plan.selected > 0)
  const now = liveNowSeconds()
  // 整周不可申请时名单整体变灰：这一周没有要做的事，别让一排状态抢眼。
  const muted = !!plan.blocked
  function action(row: PlanRow) {
    const submit = apply && row.state === 'selected'
    if (!canEdit.has(row.component_id) && !submit) return null
    return (
      <div className="flex shrink-0 items-center justify-end gap-1.5">
        {canEdit.has(row.component_id) && (narrow
          ? <Button size="icon-sm" title="素材" aria-label={'编辑素材 · ' + row.item_name} onClick={() => edit(row.component_id)}><PencilIcon aria-hidden /></Button>
          : <Button size="sm" aria-label={'编辑素材 · ' + row.item_name} onClick={() => edit(row.component_id)}>素材</Button>)}
        {submit && <span className="flex items-center gap-1.5">
          <Button size="sm" aria-label={'立即申请 · ' + row.item_name} disabled={!!lock}
            onClick={() => { if (!lock) apply({ component_id: row.component_id, start_time: plan.start_time, version: row.version }) }}>立即申请</Button>
          {lock && <LockHint what="立即申请" reason={lock} />}
        </span>}
      </div>
    )
  }
  return (
    <>
      {plan.blocked && <div className="flex min-w-0 flex-wrap items-center gap-2 border-b border-line px-(--panel-x) py-2 text-sm text-ink2">
        <StatusTag tone="neutral">不可申请</StatusTag><output className="break-all">{plan.blocked}</output>
      </div>}
      <Toolbar label="筛选候选名单">
        <ToggleGroup size="sm" aria-label="本周安排" value={shown} onValueChange={(v) => { setFilter(v); setIndex(0) }}>
          {options.map((o) => <ToggleGroupItem key={o.value} value={o.value}>{o.label} {o.count}</ToggleGroupItem>)}
        </ToggleGroup>
        <SearchBox label="搜索候选名单" placeholder="组件名、作品 ID 或原因" value={q} onChange={(v) => { setQ(v); setIndex(0) }} />
      </Toolbar>
      {!visible.length ? <StateLine>{plan.rows.length ? '无匹配的组件' : '暂无组件'}</StateLine> : narrow ? (
        <>
          <SortBar by={sort} labels={SORT_LABELS} mode="always" />
          {/* 手机上每件两行：名称和状态一行，原因和操作一行。 */}
          <ul className="divide-y divide-line">
            {visible.map((r) => <li key={r.item_id} className="flex flex-col gap-1 px-(--panel-x) py-2 text-sm">
              <div className="flex items-center justify-between gap-2">
                <span className={cn('min-w-0 font-medium break-all', muted ? 'text-ink2' : 'text-ink')}>
                  {r.item_name} <span className="text-xs font-normal text-ink3 tabular-nums">{r.version > 0 ? 'v' + r.version + ' · ' : ''}{MODE_NAMES[r.mode]}</span>
                </span>
                {planStatus(r)}
              </div>
              <div className={cn('flex items-center justify-between gap-3', muted ? 'text-ink3' : 'text-ink2')}>
                <span className="min-w-0 break-all">{r.reasons.join(' · ')}</span>{action(r)}
              </div>
            </li>)}
          </ul>
        </>
      ) : (
        <Table density="compact" stickyHeader>
          <TableCaption>选中展示周的候选组件</TableCaption>
          <TableHeader><TableRow>
            <SortHead by={sort} col="plan">本周安排</SortHead><SortHead by={sort} col="name">组件</SortHead>
            <SortHead by={sort} col="mode">参与方式</SortHead><SortHead by={sort} col="last">上次申请</SortHead>
            <TableHead>原因</TableHead><SortHead by={sort} col="version">版本</SortHead>
            {hasActions && <TableHead className="text-right">操作</TableHead>}
          </TableRow></TableHeader>
          <TableBody className={cn(muted && 'text-ink3')}>
            {visible.map((r) => <TableRow key={r.item_id} detail>
              <TableCell>{planStatus(r)}</TableCell>
              <TableRowHeader><WorkName row={r} muted={muted} /></TableRowHeader>
              <TableCell>{MODE_NAMES[r.mode]}</TableCell>
              <TableCell>{r.last_applied ? <Stamp at={r.last_applied} now={now} /> : '—'}</TableCell>
              <TableCell className={cn('max-w-80 min-w-36 whitespace-normal break-words', !muted && 'text-ink2')}>{r.reasons.join(' · ')}</TableCell>
              <TableCell>{r.version ? 'v' + r.version : '—'}</TableCell>
              {hasActions && <TableCell className="text-right">{action(r)}</TableCell>}
            </TableRow>)}
          </TableBody>
        </Table>
      )}
      <Pager count={list.length} page={page} setPage={setIndex} />
    </>
  )
}

function RuleForm({ id, rule, onDone }: { id: number; rule: PromotionRule; onDone: () => void }) {
  const [draft, setDraft] = useState(rule)
  const save = useMutation({
    mutationFn: () => savePromotionRule(id, draft),
    onSuccess: onDone,
  })
  const dirty = formChanged(rule, draft)
  const { requestClose } = useDialogForm({ dirty, busy: save.isPending })
  return (
    <DialogContent className="max-w-md">
      <DialogHeader><DialogTitle>预演规则</DialogTitle></DialogHeader>
      <DialogBody>
        <fieldset className="grid gap-4" disabled={save.isPending}>
          <Choice label="每周上限（含已有申请）" value={String(draft.weekly_cap)} options={CAP_OPTIONS} onChange={(v) => setDraft({ ...draft, weekly_cap: Number(v) })} />
          <Choice label="展示周（执行周之后）" value={String(draft.lead_weeks)} options={LEAD_OPTIONS} onChange={(v) => setDraft({ ...draft, lead_weeks: Number(v) })} />
          <Choice label="模拟执行日" value={String(draft.weekday)} options={WEEKDAY_OPTIONS} onChange={(v) => setDraft({ ...draft, weekday: Number(v) })} />
          <FormField label="北京时间" className="max-w-40">{(aria) => (
            <Input {...aria} type="time" value={draft.run_time} onChange={(e) => setDraft({ ...draft, run_time: e.target.value })} />
          )}</FormField>
        </fieldset>
      </DialogBody>
      <DialogFooter>
        <FormError message={save.isError ? errorMessage(save.error) : null} />
        <Button disabled={save.isPending} onClick={requestClose}>取消</Button>
        <Button variant="primary" loading={save.isPending} disabled={!dirty || !draft.run_time} onClick={() => save.mutate()}>保存并预演</Button>
      </DialogFooter>
    </DialogContent>
  )
}
