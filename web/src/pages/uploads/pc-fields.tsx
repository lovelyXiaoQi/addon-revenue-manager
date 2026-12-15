import { cn } from 'cn'
import { Search } from 'lucide-react'
import { useId, useMemo, useState } from 'react'
import type * as React from 'react'

import { ConfirmDialog } from '@/components/app/confirm-dialog'
import { StatusTag } from '@/components/app/status-tag'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { parseRich, richHasText } from '@/lib/rich-text'
import { FIELD_INPUT_CLASS, FormField } from '@/pages/account/form-field'
import type { IdTitle, SubmissionDetail, SubmissionForm, SubmissionPCOptions } from '@/types/submissions'

import { BaseValue, Changed, IdSelect, Note } from './form-options-fields'
import { Rows, type Row } from './form-rows'
import { comparable, effectiveForm, labelsOf, pcPriTypeText, pcSwitch, pcSyncOn, pcTagCandidates, pcTagsFull, valueText, type FormKey, type PCKey } from './form-model'
import { RichEditor, RichView, type RichEditorHandle } from './rich-editor'
import type { FieldProblem, ProblemField } from './submit-check'
import { text, type FormDraft } from './use-form-draft'
import { charCount, clampChars } from './upload-model'

/*
 * 同步生成电脑版（只有手机版 add-ons 的提交有 options.pc）：资料里手机版那些之后的一组，组标题「电脑版」，旁边是开关。
 * - 开关：网易上已经同步的恒开、不能动（旁边「已同步」和电脑版那件的作品 ID）；配置没读到、网易不允许同步的不能打开，旁边一个
 *   短词；关着时这一组只剩这一行（填过的值留在资料里，不清）；打开时电脑版名称是空的就先填上手机版的作品名。
 * - 名称、主类别（固定功能组件，只读）、次类别、标签（八十几个候选，能筛，选中的在前；选满 tag_limit 个不能再加——更新类从网易
 *   预填的已经超过的不裁、不报错，只是不能再加）、简介（纯文本，计数）、介绍（同详情的编辑器，和详情共用插图；「复制手机版详情」
 *   把详情拷过来，已有内容时先确认覆盖）。
 * - 更新类的提交：和网易现状不一样的项在标签旁写现状的值（同手机版那几项）。
 * 只读（审批的人）时是几行，和网易现状不一样的写「现状 → 这次」。
 */

/** 一个字数的小计数：「37/200」。 */
function Count({ value, max }: { value: string; max: number }) {
  const n = charCount(value)
  return <span className={cn('text-xs tabular-nums', n > max ? 'text-bad' : 'text-ink3')}>{`${n}/${max}`}</span>
}

/** 开关旁「已同步」：网易上已经同步了，带上电脑版那件的作品 ID。 */
function Synced({ itemId }: { itemId: string | undefined }) {
  return (
    <span className="flex items-baseline gap-1.5">
      <StatusTag tone="ok">已同步</StatusTag>
      {itemId && <code className="font-mono text-xs text-ink3">{itemId}</code>}
    </span>
  )
}

/** 电脑版的标签：上面一行筛选，下面是可点的标签（选中的在前）；选满了别的置灰。 */
function PcTagPicker({
  tags,
  value,
  limit,
  onChange,
  labelledBy,
  invalid,
}: {
  tags: readonly IdTitle[]
  value: number[]
  limit: number
  onChange: (ids: number[]) => void
  labelledBy: string
  invalid: boolean
}) {
  const [query, setQuery] = useState('')
  const candidates = useMemo(() => pcTagCandidates(tags, value, query), [tags, value, query])
  const full = pcTagsFull(value, limit)
  return (
    <div className={cn('flex min-w-0 flex-col rounded-md border bg-surf', invalid ? 'border-bad' : 'border-line2')}>
      <div className="flex items-center gap-1.5 border-b border-line px-2.5">
        <Search aria-hidden className="size-3.5 shrink-0 text-ink3" />
        <input
          type="search"
          value={query}
          aria-label="筛选电脑版标签"
          placeholder="筛选"
          onChange={(event) => setQuery(event.target.value)}
          className="h-8 min-w-0 flex-1 border-0 bg-transparent text-base text-ink outline-none placeholder:text-ink3 sm:text-sm"
        />
      </div>
      <fieldset aria-labelledby={labelledBy} className="m-0 flex max-h-[8.75rem] min-w-0 flex-wrap content-start gap-1.5 overflow-y-auto border-0 p-2">
        {candidates.length === 0 ? (
          <span className="text-sm text-ink3">没有匹配的标签</span>
        ) : (
          candidates.map((t) => {
            const on = value.includes(t.id)
            return (
              <button
                key={t.id}
                type="button"
                aria-pressed={on}
                disabled={!on && full}
                onClick={() => onChange(on ? value.filter((x) => x !== t.id) : [...value, t.id])}
                className={cn(
                  'h-[26px] rounded-md border px-2 text-sm transition-colors duration-(--dur-fast) disabled:cursor-not-allowed disabled:opacity-40',
                  on ? 'border-brandhov bg-brand font-medium text-brandink' : 'border-line2 bg-surf text-ink hover:bg-hover',
                )}
              >
                {t.title}
              </button>
            )
          })
        )}
      </fieldset>
    </div>
  )
}

/** 更新类的提交：这一项现状的值（和框里现在的不一样时）；不是更新、没读到现状、一样时为 null。 */
function baseTextOf(detail: SubmissionDetail, key: PCKey, now: unknown, external: ReadonlySet<string>): string | null {
  const was = detail.kind === 'update' ? (detail.base?.form ?? null) : null
  if (!was || now === undefined || comparable(key, now, external) === comparable(key, was[key], external)) return null
  return valueText(key, was, detail.options)
}

type PcFieldsProps = {
  detail: SubmissionDetail
  pc: SubmissionPCOptions
  draft: FormDraft
  problemOf: (key: ProblemField, keys?: readonly FormKey[]) => FieldProblem | null
  external: ReadonlySet<string>
  imageUrl: (id: number) => string
  /** 介绍里插图（和详情共用详情插图）：选好图片交给页面上传，传完放进这个编辑框；满了为 null。 */
  onPickImage: ((file: File) => void) | null
  editorRef: React.Ref<RichEditorHandle>
  /** 介绍里插图的上传进度（页面给）。 */
  uploadsList?: React.ReactNode
}

/** 能改时电脑版那一组（开关和资料）。 */
export function PcFields({ detail, pc, draft, problemOf, external, imageUrl, onPickImage, editorRef, uploadsList }: PcFieldsProps) {
  const groupId = useId()
  const switchId = useId()
  const tagsId = useId()
  const infoId = useId()
  const [copyRound, setCopyRound] = useState(0)
  const [confirmCopy, setConfirmCopy] = useState(false)
  const on = pcSyncOn(pc, draft.get('sync_pc'))
  const state = pcSwitch(pc, on)
  const errorOf = (key: FormKey) => (draft.problem?.field === key ? draft.problem.message : null)
  const tags = labelsOf(draft.get('pc_tags'))
  const bad = {
    sync: problemOf('sync_pc', ['sync_pc']),
    name: problemOf('pc_item_name'),
    sub: problemOf('pc_sub_type'),
    tags: problemOf('pc_tags'),
    brief: problemOf('pc_brief'),
    info: problemOf('pc_info'),
  }
  const baseText = (key: PCKey) => baseTextOf(detail, key, draft.get(key), external)

  const toggle = (next: boolean) => {
    draft.set('sync_pc', next)
    // 打开时电脑版名称是空的：先填上手机版的作品名（可改）
    if (next && !draft.value('pc_item_name').trim()) draft.set('pc_item_name', clampChars(draft.value('item_name'), pc.name_limit))
  }
  const copyInfo = () => {
    draft.set('pc_info', draft.value('info'))
    setCopyRound((n) => n + 1)
    setConfirmCopy(false)
  }

  return (
    <section aria-labelledby={groupId} className="flex flex-col gap-4 rounded-md border border-line px-3 py-2.5" data-problem={bad.sync ? true : undefined}>
      <div className="flex flex-col gap-1">
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1.5">
          <h3 id={groupId} className="text-sm font-semibold text-ink">
            电脑版
          </h3>
          <span className="flex items-center gap-2">
            <input
              id={switchId}
              type="checkbox"
              checked={on}
              disabled={state.disabled}
              aria-invalid={bad.sync ? true : undefined}
              onChange={(event) => toggle(event.target.checked)}
              className="size-4 shrink-0 accent-acc disabled:cursor-not-allowed"
            />
            <label htmlFor={switchId} className={cn('text-sm select-none', state.disabled ? 'text-ink3' : 'text-ink')}>
              同步生成电脑版
            </label>
          </span>
          {state.locked && <Synced itemId={detail.base?.pc_item_id} />}
          {state.reason && <span className="text-xs text-ink3">{state.reason}</span>}
          <BaseValue text={baseText('sync_pc')} />
        </div>
        <Note text={errorOf('sync_pc') ?? bad.sync?.note} />
      </div>

      {on && (
        <>
          <div data-problem={bad.name ? true : undefined}>
            <FormField
              label="名称"
              labelAside={
                <span className="flex min-w-0 items-baseline gap-3">
                  <BaseValue text={baseText('pc_item_name')} />
                  <Count value={draft.value('pc_item_name')} max={pc.name_limit} />
                </span>
              }
              error={errorOf('pc_item_name')}
            >
              {(aria) => (
                <Input
                  {...aria}
                  aria-invalid={aria['aria-invalid'] ?? (bad.name ? true : undefined)}
                  value={draft.value('pc_item_name')}
                  autoComplete="off"
                  onChange={(event) => draft.set('pc_item_name', clampChars(event.target.value, pc.name_limit))}
                  className={FIELD_INPUT_CLASS}
                />
              )}
            </FormField>
          </div>

          <div className="grid grid-cols-1 gap-x-3 gap-y-4 sm:grid-cols-2">
            <div className="flex min-w-0 flex-col gap-1.5">
              <span className="text-sm font-medium text-ink">主类别</span>
              <p className="flex h-8 items-center text-sm text-ink">{pcPriTypeText(pc.pri_type)}</p>
            </div>
            <div data-problem={bad.sub ? true : undefined}>
              <FormField label="次类别" labelAside={<BaseValue text={baseText('pc_sub_type')} />} error={errorOf('pc_sub_type') ?? bad.sub?.note}>
                {(aria) => <IdSelect items={pc.sub_types} value={draft.get('pc_sub_type')} onChange={(v) => draft.set('pc_sub_type', v)} aria={aria} invalid={bad.sub !== null} />}
              </FormField>
            </div>
          </div>

          <div className="flex min-w-0 flex-col gap-1.5" data-problem={bad.tags ? true : undefined}>
            <div className="flex items-baseline justify-between gap-3">
              <span id={tagsId} className="text-sm font-medium text-ink">
                标签
              </span>
              <span className="flex min-w-0 items-baseline gap-3">
                <BaseValue text={baseText('pc_tags')} />
                <span className="text-xs text-ink3 tabular-nums">{`${new Set(tags).size}/${pc.tag_limit}`}</span>
              </span>
            </div>
            <PcTagPicker tags={pc.tags} value={tags} limit={pc.tag_limit} onChange={(ids) => draft.set('pc_tags', ids)} labelledBy={tagsId} invalid={bad.tags !== null} />
            <Note text={errorOf('pc_tags') ?? bad.tags?.note} />
          </div>

          <div data-problem={bad.brief ? true : undefined}>
            <FormField
              label="简介"
              labelAside={
                <span className="flex min-w-0 items-baseline gap-3">
                  <BaseValue text={baseText('pc_brief')} />
                  <Count value={draft.value('pc_brief')} max={pc.brief_limit} />
                </span>
              }
              error={errorOf('pc_brief')}
            >
              {(aria) => (
                <Textarea
                  {...aria}
                  aria-invalid={aria['aria-invalid'] ?? (bad.brief ? true : undefined)}
                  rows={3}
                  value={draft.value('pc_brief')}
                  // 纯文本：只许换行这一种控制字符
                  onChange={(event) => draft.set('pc_brief', clampChars(event.target.value.replace(/\r\n?/g, '\n').replace(/[^\P{Cc}\n]/gu, ''), pc.brief_limit))}
                  className={FIELD_INPUT_CLASS}
                />
              )}
            </FormField>
          </div>

          <div className="flex min-w-0 flex-col gap-1.5" data-problem={bad.info ? true : undefined}>
            <div className="flex items-center justify-between gap-3">
              <span id={infoId} className="text-sm font-medium text-ink">
                介绍
              </span>
              <span className="flex items-center gap-3">
                <Button
                  size="xs"
                  variant="ghost"
                  disabled={!richHasText(parseRich(draft.value('info'), { external }))}
                  onClick={() => (richHasText(parseRich(draft.value('pc_info'), { external })) ? setConfirmCopy(true) : copyInfo())}
                >
                  复制手机版详情
                </Button>
              </span>
            </div>
            <RichEditor
              ref={editorRef}
              html={draft.value('pc_info')}
              resetKey={`${draft.pcEditorKey}:${copyRound}`}
              imageUrl={imageUrl}
              external={external}
              onChange={(html) => draft.set('pc_info', html)}
              onPickImage={onPickImage}
              labelledBy={infoId}
              toolbarLabel="电脑版介绍的格式"
              invalid={errorOf('pc_info') !== null || bad.info !== null}
            />
            <Note text={errorOf('pc_info')} />
            {uploadsList}
            {baseText('pc_info') !== null && <BaseRich html={text(detail.base?.form ?? {}, 'pc_info')} external={external} />}
          </div>
        </>
      )}
      <ConfirmDialog
        open={confirmCopy}
        title="复制手机版详情"
        consequence="电脑版介绍现有的内容将被手机版详情替换。"
        confirmLabel="覆盖"
        danger
        onConfirm={copyInfo}
        onCancel={() => setConfirmCopy(false)}
      />
    </section>
  )
}

// ───────────────────────── 只读 ─────────────────────────

/**
 * 只读时电脑版那一组的行（审批的人看）：开关（网易上已同步的标出来），开着时名称、主类别、次类别、标签、简介、介绍。
 * 更新类的提交里没有的键是「照网易上的」，写现状的值；和现状不一样的短项写「现状 → 这次」，长的（简介、介绍）标「改」、
 * 给「看现状」的展开。
 */
function pcRows(detail: SubmissionDetail, pc: SubmissionPCOptions, imageUrl: (id: number) => string, external: ReadonlySet<string>): Row[] {
  const was = detail.kind === 'update' ? (detail.base?.form ?? null) : null
  const shown: SubmissionForm = effectiveForm(detail)
  const on = pcSyncOn(pc, shown.sync_pc)
  const differs = (key: PCKey) => was !== null && detail.form[key] !== undefined && comparable(key, detail.form[key], external) !== comparable(key, was[key], external)
  const short = (term: string, key: PCKey): Row => {
    const after = valueText(key, shown, detail.options)
    return {
      term,
      changed: differs(key),
      body: differs(key) ? <Changed before={was ? valueText(key, was, detail.options) : ''} after={after || '—'} /> : after || <span className="text-ink3">—</span>,
    }
  }
  const rows: Row[] = [
    {
      term: '同步',
      changed: differs('sync_pc'),
      body: (
        <span className="flex flex-wrap items-baseline gap-x-2 gap-y-1">
          {differs('sync_pc') ? <Changed before={was?.sync_pc ? '开' : '关'} after={on ? '开' : '关'} /> : <span>{on ? '开' : '关'}</span>}
          {pc.locked_on && <Synced itemId={detail.base?.pc_item_id} />}
        </span>
      ),
    },
  ]
  if (!on) return rows
  const brief = text(shown, 'pc_brief')
  rows.push(
    short('名称', 'pc_item_name'),
    { term: '主类别', body: pcPriTypeText(pc.pri_type) },
    short('次类别', 'pc_sub_type'),
    short('标签', 'pc_tags'),
    {
      term: '简介',
      changed: differs('pc_brief'),
      body: (
        <div className="flex flex-col gap-2">
          {brief ? <p className="whitespace-pre-wrap">{brief}</p> : <span className="text-ink3">—</span>}
          {differs('pc_brief') && <BaseText text={text(was ?? {}, 'pc_brief')} />}
        </div>
      ),
    },
    {
      term: '介绍',
      changed: differs('pc_info'),
      body: (
        <div className="flex flex-col gap-2">
          <RichView html={text(shown, 'pc_info')} imageUrl={imageUrl} external={external} />
          {differs('pc_info') && <BaseRich html={text(was ?? {}, 'pc_info')} external={external} />}
        </div>
      ),
    },
  )
  return rows
}

/** 现状的介绍（更新类的提交，和这次不一样时）：点开才显示。 */
function BaseRich({ html, external }: { html: string; external: ReadonlySet<string> }) {
  return (
    <details className="motion-details group min-w-0 rounded-md border border-line">
      <summary className="cursor-pointer px-2.5 py-1.5 text-xs text-ink2 select-none hover:bg-hover">看现状</summary>
      <div className="border-t border-line px-2.5 py-2">
        <RichView html={html} imageUrl={() => ''} external={external} />
      </div>
    </details>
  )
}

/** 长的纯文本现状（简介）：点开才显示。 */
function BaseText({ text: value }: { text: string }) {
  return (
    <details className="motion-details group min-w-0 rounded-md border border-line">
      <summary className="cursor-pointer px-2.5 py-1.5 text-xs text-ink2 select-none hover:bg-hover">看现状</summary>
      <p className="border-t border-line px-2.5 py-2 whitespace-pre-wrap text-ink2">{value || '—'}</p>
    </details>
  )
}

/** 只读时电脑版那一组：一个小标题「电脑版」，下面是几行（见 pcRows）。 */
export function PcReadOnly({ detail, pc, imageUrl, external }: { detail: SubmissionDetail; pc: SubmissionPCOptions; imageUrl: (id: number) => string; external: ReadonlySet<string> }) {
  return (
    <section aria-label="电脑版" className="border-t border-line">
      <h3 className="bg-track/60 px-(--panel-x) py-1.5 text-xs font-semibold text-ink2">电脑版</h3>
      <Rows rows={pcRows(detail, pc, imageUrl, external)} />
    </section>
  )
}
