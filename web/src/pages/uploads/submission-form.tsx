import { useId, useMemo, useRef } from 'react'
import type * as React from 'react'
import { toast } from 'sonner'

import { submissionFileUrl } from '@/api/endpoints/submissions'
import { FormError } from '@/components/app/form-field'
import { Panel, PanelFooter, PanelHeader } from '@/components/app/panel'
import { Button } from '@/components/ui/button'
import { Input } from '@/components/ui/input'
import { Textarea } from '@/components/ui/textarea'
import { FIELD_INPUT_CLASS, FormField } from '@/pages/account/form-field'
import type { SubmissionDetail, SubmissionForm } from '@/types/submissions'

import { DlcFields, MasterSlaves } from './dlc-fields'
import { Changed, OptionFields, OptionsNotice } from './form-options-fields'
import { baseImageSet, comparable, discountText, dlcTypeOf, optionsMode, valueText, type FormKey } from './form-model'
import { Rows, type Row } from './form-rows'
import { PcFields, PcReadOnly } from './pc-fields'
import { RichEditor, RichView, type RichEditorHandle } from './rich-editor'
import { UploadProgress } from './submission-files'
import type { FieldProblem, ProblemField, SubmitProblems } from './submit-check'
import { text, type FormDraft } from './use-form-draft'
import { MAX_ITEM_NAME, MAX_REVIEW_NOTE, MAX_UPDATE_SUMMARY, charCount, clampChars, cleanUpdateSummary } from './upload-model'
import type { Uploads } from './use-uploads'

/*
 * 资料：作品名；接上网易配置的那几项（次类别、模组类别、modAPI 版本、推荐标签、模组标签、主包 / 副包、前置组件、定价、
 * 是否原创——只有手机版 add-ons；主包 / 副包与前置组件见 dlc-fields.tsx，网易配置没读到时也有）；详情；更新纪要（只有更新）；审核备注。can.edit 时可改，点「保存」才存（草稿见 use-form-draft.ts）；不能改时只读。
 * 更新类的提交读到网易现状后，和现状不一样的项标出来：能改时在标签旁写现状的值，只读时写「现状 → 这次」；详情这种长的给
 * 「看现状」的展开。没保存的改动由页面拦住离开；提交审批前先保存。
 * 手机版 add-ons 的提交（有 options.pc）在详情之后另有「电脑版」一组（同步生成电脑版，见 pc-fields.tsx）。
 */

/** 一个字数的小计数：「37/200」。 */
function Count({ value, max }: { value: string; max: number }) {
  const n = charCount(value)
  return <span className={`text-xs tabular-nums ${n > max ? 'text-bad' : 'text-ink3'}`}>{`${n}/${max}`}</span>
}

/** 现状的详情（更新类的提交，和这次不一样时）：点开才显示。 */
function BaseInfo({ detail, external }: { detail: SubmissionDetail; external: ReadonlySet<string> }) {
  const info = detail.base?.form?.info
  if (typeof info !== 'string') return null
  return (
    <details className="motion-details group min-w-0 rounded-md border border-line">
      <summary className="cursor-pointer px-2.5 py-1.5 text-xs text-ink2 select-none hover:bg-hover">看现状</summary>
      <div className="border-t border-line px-2.5 py-2">
        <RichView html={info} imageUrl={() => ''} external={external} />
      </div>
    </details>
  )
}

/**
 * 只读时那几项的行（审批的人看）：资料里有的照写；更新类的提交里没有的键是「照网易上的」，写现状的值；和现状不一样的写成
 * 「现状 → 这次」。不支持、配置没读到时编号写不成名字，照编号写。
 */
function optionRows(detail: SubmissionDetail): { term: string; body: React.ReactNode; changed: boolean }[] {
  const was = detail.base?.form ?? null
  const base = detail.kind === 'update' ? detail.base : undefined
  const shown: SubmissionForm = { ...was, ...detail.form }
  const rows: { term: string; key: FormKey | 'price' | 'dlc'; keys: readonly FormKey[] }[] = [
    { term: '次类别', key: 'sub_type', keys: ['sub_type'] },
    { term: '模组类别', key: 'mod_second_type', keys: ['mod_second_type'] },
    { term: 'modAPI 版本', key: 'mod_version', keys: ['mod_version'] },
    { term: '推荐标签', key: 'label_type_list', keys: ['label_type_list'] },
    { term: '模组标签', key: 'tags', keys: ['tags'] },
    { term: '主包 / 副包', key: 'dlc', keys: ['dlc_type', 'dlc_master'] },
    { term: '前置组件', key: 'prerequisite_item_ids', keys: ['prerequisite_item_ids'] },
    { term: '定价', key: 'price', keys: ['price_type', 'price', 'price_rank', 'discount'] },
    { term: '是否原创', key: 'is_original', keys: ['is_original'] },
  ]
  // 网易上的平台活动折扣（只读，不在资料里）
  const activity = detail.base?.activity_discounts ?? []
  const price = typeof shown.price === 'number' ? shown.price : undefined
  const extra = activity.length > 0 ? [{ term: '平台活动', changed: false, body: activity.map((d) => discountText(d, price)).join('、') }] : []
  const option = rows.map((r) => {
    const after = valueText(r.key, shown, detail.options, base)
    const changed = was !== null && r.keys.some((k) => detail.form[k] !== undefined && comparable(k, detail.form[k]) !== comparable(k, was[k]))
    // 主包：「主包 · 副包 N 个」点开看名单
    const master = r.key === 'dlc' && dlcTypeOf(shown.dlc_type) === 'master'
    return {
      term: r.term,
      changed,
      body: changed ? (
        <Changed before={valueText(r.key, was ?? {}, detail.options, base)} after={after || '—'} />
      ) : master ? (
        <MasterSlaves dlc={base?.dlc} />
      ) : (
        after || <span className="text-ink3">—</span>
      ),
    }
  })
  return [...option, ...extra]
}


function ReadOnly({ detail }: { detail: SubmissionDetail }) {
  const external = useMemo(() => baseImageSet(detail.base), [detail.base])
  // 清掉了的插图不去取（410 file_purged），详情里标出来
  const purged = new Set(detail.files.filter((f) => f.purged_at !== null).map((f) => f.id))
  const imageUrl = (id: number) => (purged.has(id) ? '' : submissionFileUrl(detail.id, id))
  const was = detail.base?.form ?? null
  // 更新类的提交里没有的键是「照网易上的」：显示现状的值
  const shown = { ...was, ...detail.form }
  const differs = (key: 'item_name' | 'info') => was !== null && detail.form[key] !== undefined && comparable(key, detail.form[key], external) !== comparable(key, was[key], external)
  const name = text(shown, 'item_name')
  const rows: Row[] = [
    {
      term: '作品名',
      changed: differs('item_name'),
      body: differs('item_name') ? <Changed before={text(was ?? {}, 'item_name')} after={name} /> : name || <span className="text-ink3">—</span>,
    },
  ]
  const mode = optionsMode(detail)
  if (mode === 'unsupported') rows.push({ term: '类别', body: <span className="text-ink3">这个类别的资料平台不检查</span> })
  else rows.push(...optionRows(detail))
  rows.push({
    term: '详情',
    changed: differs('info'),
    body: (
      <div className="flex flex-col gap-2">
        <RichView html={text(shown, 'info')} imageUrl={imageUrl} external={external} />
        {differs('info') && <BaseInfo detail={detail} external={external} />}
      </div>
    ),
  })
  if (detail.kind === 'update') {
    rows.push({ term: '更新纪要', body: text(detail.form, 'update_summary') || <span className="text-ink3">—</span> })
  }
  rows.push({ term: '审核备注', body: text(detail.form, 'review_note') ? <p className="whitespace-pre-wrap">{text(detail.form, 'review_note')}</p> : <span className="text-ink3">—</span> })
  const pc = detail.options.pc
  return (
    <>
      <Rows rows={rows} />
      {pc && <PcReadOnly detail={detail} pc={pc} imageUrl={imageUrl} external={external} />}
    </>
  )
}

/** 详情、电脑版介绍里插图的上传进度和被拒的原因（各在各的编辑框下面；prefix 是上传位的键的前缀）。 */
function InsertUploads({ uploads, prefix }: { uploads: Uploads; prefix: string }) {
  const items = uploads.items.filter((i) => i.key.startsWith(prefix))
  const errors = Object.entries(uploads.localErrors).filter(([k]) => k.startsWith(prefix))
  if (items.length === 0 && errors.length === 0) return null
  return (
    <ul className="flex flex-col gap-2">
      {items.map((item) =>
        item.state === 'rejected' || item.state === 'failed' ? (
          <li key={item.key} role="alert" className="flex items-start justify-between gap-2 rounded-md bg-badbg px-2.5 py-1.5 text-sm text-bad">
            <span className="min-w-0 break-words">
              <span className="mr-1.5 text-xs opacity-80">{item.name}</span>
              {item.progress.message}
            </span>
            <button type="button" className="shrink-0 text-xs hover:underline" onClick={() => uploads.dismiss(item.key)}>
              关闭
            </button>
          </li>
        ) : (
          <li key={item.key} className="rounded-md border border-line px-2.5 py-2">
            <UploadProgress item={item} onCancel={() => uploads.cancel(item.key)} onResume={() => uploads.resume(item.key)} />
          </li>
        ),
      )}
      {errors.map(([key, message]) => (
        <li key={key} role="alert" className="flex items-start justify-between gap-2 rounded-md bg-badbg px-2.5 py-1.5 text-sm text-bad">
          <span className="min-w-0 break-words">{message}</span>
          <button type="button" className="shrink-0 text-xs hover:underline" onClick={() => uploads.dismiss(key)}>
            关闭
          </button>
        </li>
      ))}
    </ul>
  )
}

export function FormPanel({ detail, draft, uploads, problems }: { detail: SubmissionDetail; draft: FormDraft; uploads: Uploads; problems: SubmitProblems | null }) {
  const infoLabel = useId()
  const infoError = useId()
  const editorRef = useRef<RichEditorHandle>(null)
  const pcEditorRef = useRef<RichEditorHandle>(null)
  const counter = useRef(0)
  const external = useMemo(() => baseImageSet(detail.base), [detail.base])
  const errorOf = (key: Parameters<FormDraft['get']>[0]) => (draft.problem?.field === key ? draft.problem.message : null)
  // 点过「提交审批」时这一项的问题（改了这一项就先不标）
  const problemOf = (key: ProblemField, keys: readonly Parameters<FormDraft['get']>[0][] = [key as Parameters<FormDraft['get']>[0]]): FieldProblem | null => {
    const p = problems?.fields[key]
    return p && !keys.some((k) => draft.changed(k)) ? p : null
  }

  if (!detail.can.edit) {
    return (
      <Panel>
        <PanelHeader title="资料" />
        <ReadOnly detail={detail} />
      </Panel>
    )
  }

  const was = detail.base?.form ?? null
  const differs = (key: 'item_name' | 'info') => was !== null && draft.get(key) !== undefined && comparable(key, draft.get(key), external) !== comparable(key, was[key], external)
  const imageUrl = (id: number) => submissionFileUrl(detail.id, id)
  // 详情、电脑版介绍共用详情插图（上限算两边合计）：各在各的编辑框里插，进度写在各自下面
  const inserting = uploads.items.filter((i) => (i.key.startsWith('detail:') || i.key.startsWith('pcdetail:')) && (i.state === 'queued' || i.state === 'active')).length
  const used = detail.files.filter((f) => f.role === 'detail_image').length + inserting
  const full = used >= detail.limits.detail_images
  const pickImage = (file: File) => {
    counter.current += 1
    uploads.start(`detail:${counter.current}`, 'detail_image', null, file, (uploaded) => editorRef.current?.insertImage(uploaded.id))
  }
  const pickPcImage = (file: File) => {
    counter.current += 1
    uploads.start(`pcdetail:${counter.current}`, 'detail_image', null, file, (uploaded) => pcEditorRef.current?.insertImage(uploaded.id))
  }
  const pc = detail.options.pc

  return (
    <Panel>
      <PanelHeader title="资料" actions={draft.dirty ? <span className="text-warn">未保存</span> : undefined} />
      <form
        noValidate
        aria-busy={draft.saving || undefined}
        onSubmit={(event) => {
          event.preventDefault()
          void draft.save().then((next) => next && toast.success('已保存'))
        }}
        className="flex flex-col"
      >
        <div className="flex flex-col gap-4 px-(--panel-x) py-3">
          <FormField
            label="作品名"
            labelAside={
              <span className="flex min-w-0 items-baseline gap-3">
                {differs('item_name') && (
                  <span className="min-w-0 truncate text-xs text-ink3" title={text(was ?? {}, 'item_name')}>
                    现状 {text(was ?? {}, 'item_name') || '—'}
                  </span>
                )}
                <Count value={draft.value('item_name')} max={MAX_ITEM_NAME} />
              </span>
            }
            error={errorOf('item_name')}
          >
            {(aria) => (
              <Input
                {...aria}
                aria-invalid={aria['aria-invalid'] ?? (problemOf('item_name') ? true : undefined)}
                data-problem={problemOf('item_name') ? true : undefined}
                value={draft.value('item_name')}
                autoComplete="off"
                onChange={(event) => draft.set('item_name', clampChars(event.target.value, MAX_ITEM_NAME))}
                className={FIELD_INPUT_CLASS}
              />
            )}
          </FormField>
          {optionsMode(detail) === 'ready' ? (
            <OptionFields detail={detail} draft={draft} problemOf={problemOf} works={<DlcFields detail={detail} draft={draft} problemOf={problemOf} />} />
          ) : (
            <>
              <OptionsNotice detail={detail} />
              {detail.options.supported && <DlcFields detail={detail} draft={draft} problemOf={problemOf} />}
            </>
          )}
          <div className="flex min-w-0 flex-col gap-1.5" data-problem={problemOf('info') ? true : undefined}>
            <div className="flex items-baseline justify-between gap-3">
              <span id={infoLabel} className="text-sm font-medium text-ink">
                详情
              </span>
              <span className="text-xs text-ink3 tabular-nums">{`插图 ${detail.files.filter((f) => f.role === 'detail_image').length}/${detail.limits.detail_images}`}</span>
            </div>
            <RichEditor
              ref={editorRef}
              html={draft.value('info')}
              resetKey={draft.editorKey}
              imageUrl={imageUrl}
              external={external}
              onChange={(html) => draft.set('info', html)}
              onPickImage={full ? null : pickImage}
              labelledBy={infoLabel}
              describedBy={errorOf('info') ? infoError : undefined}
              invalid={errorOf('info') !== null || problemOf('info') !== null}
            />
            {errorOf('info') && (
              <p id={infoError} role="alert" className="text-xs text-bad">
                {errorOf('info')}
              </p>
            )}
            {differs('info') && <BaseInfo detail={detail} external={external} />}
            <InsertUploads uploads={uploads} prefix="detail:" />
          </div>
          {pc && (
            <PcFields
              detail={detail}
              pc={pc}
              draft={draft}
              problemOf={problemOf}
              external={external}
              imageUrl={imageUrl}
              onPickImage={full ? null : pickPcImage}
              editorRef={pcEditorRef}
              uploadsList={<InsertUploads uploads={uploads} prefix="pcdetail:" />}
            />
          )}
          {detail.kind === 'update' && (
            <FormField
              label="更新纪要"
              labelAside={<Count value={draft.value('update_summary')} max={MAX_UPDATE_SUMMARY} />}
              error={errorOf('update_summary')}
            >
              {(aria) => (
                <Textarea
                  {...aria}
                  rows={2}
                  value={draft.value('update_summary')}
                  onChange={(event) => draft.set('update_summary', cleanUpdateSummary(event.target.value))}
                  className={FIELD_INPUT_CLASS}
                />
              )}
            </FormField>
          )}
          <FormField label="审核备注" labelAside={<Count value={draft.value('review_note')} max={MAX_REVIEW_NOTE} />} error={errorOf('review_note')}>
            {(aria) => (
              <Textarea
                {...aria}
                rows={3}
                value={draft.value('review_note')}
                onChange={(event) => draft.set('review_note', clampChars(event.target.value, MAX_REVIEW_NOTE))}
                className={FIELD_INPUT_CLASS}
              />
            )}
          </FormField>
        </div>
        <PanelFooter className="flex flex-wrap items-center gap-3">
          <Button type="submit" size="sm" variant="primary" loading={draft.saving} disabled={!draft.dirty}>
            保存
          </Button>
          <FormError className="[&>p]:mb-0" message={draft.problem && draft.problem.field === null ? draft.problem.message : null} code={draft.problem?.code ?? null} />
        </PanelFooter>
      </form>
    </Panel>
  )
}
