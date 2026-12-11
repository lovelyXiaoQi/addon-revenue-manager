import { useQueryClient } from '@tanstack/react-query'
import { useRef, useState } from 'react'

import { deleteSubmissionFile } from '@/api/endpoints/submissions'
import { errorMessage, isApiError } from '@/api/http'
import { submissionQuery, useRefreshSubmission, useSaveSubmission } from '@/api/queries/submissions'
import { parseRich, richImageIds } from '@/lib/rich-text'
import type { SubmissionDetail } from '@/types/submissions'

import { FORM_KEYS, baseImageSet, comparable, effectiveForm, fieldOfCode, optionsMode, rebaseEdits, type FormKey, type TextKey } from './form-model'

/*
 * 资料的草稿：改了的键先放在这里，点「保存」才 PATCH（按键合并，只带改了的键，带上最新的 revision）。
 * 服务端说哪个框不对（400 bad_<键名>），记下是哪个框。
 * 更新类的提交里没有的键是「照网易上的」：框里显示现状的值（effectiveForm），不动就不发这个键；改了才发（改回现状的值也不发）。
 * 不然正文这种长的，框里是空的，写一句就把网易上的整篇换掉了。
 * 服务端的资料变了（更新类的提交读到网易现状后预填了没动过的键、别处改过）：改了又改回去的改动丢掉，真改了的留着
 * （form-model 的 rebaseEdits）。保存时碰上 409 revision_conflict（多半就是刚预填过）：重新取详情，把真改了的键盖在新取到的
 * 资料上再存一次；再撞上才提示「内容已变」。
 * 存好之后，两个正文（手机版的详情、电脑版的介绍，共用详情插图）里都不再引用的详情插图（插进去又删掉的）调删文件的接口删掉：
 * 只在还能改时；删不掉的留着，不挡保存。服务端的正文变了（删详情插图时两处的引用一起清掉、别处改过）而这边没改那一处时，
 * 那个编辑框重新写进内容（各有各的 editorKey）。
 * 是否原创存成「原创」之后，已经传的授权证明同样删掉（存好资料之后才删，不会出现文件删了、资料还是非原创的样子）。
 */

export type { FormKey } from './form-model'

/** 别处改过（版本号对不上）、合并重放也没存上时的说法。 */
export const CONFLICT_TEXT = '内容已变，已重新载入'

export const text = (form: SubmissionDetail['form'], key: TextKey) => (typeof form[key] === 'string' ? form[key] : '')

type Edits = Partial<Record<FormKey, unknown>>

export type FormDraft = {
  /** 文字的键现在的值。 */
  value: (key: TextKey) => string
  /** 任一个键现在的值（没改时是服务端的；没有这个键时 undefined）。 */
  get: (key: FormKey) => unknown
  set: (key: FormKey, value: unknown) => void
  /** 这个键改了没保存。 */
  changed: (key: FormKey) => boolean
  dirty: boolean
  saving: boolean
  problem: { field: FormKey | null; message: string; code: string | null } | null
  /** 存下没保存的改动（没改时只清掉正文里不再引用的插图）；成功时返回最新的提交，失败时 null。 */
  save: () => Promise<SubmissionDetail | null>
  /** 详情的编辑框要重新写进内容的时候变（别处改了详情、而这边没改）。 */
  editorKey: string
  /** 电脑版介绍的编辑框要重新写进内容的时候变。 */
  pcEditorKey: string
}

/**
 * 用不着的文件：正文里不再引用的详情插图、存成原创之后的授权证明，删掉（只在还能改时；删不掉的留着，下次保存再试）。
 * editing 是编辑框里最新的详情，那里面引用的也留着。返回删完之后的提交（revision 跟着服务端的回答）；没删时原样返回。
 */
async function dropUnusedFiles(saved: SubmissionDetail, editing: readonly (string | null)[]): Promise<SubmissionDetail> {
  if (!saved.can.edit) return saved
  const used = new Set([
    ...richImageIds(parseRich(text(saved.form, 'info'))),
    ...richImageIds(parseRich(text(saved.form, 'pc_info'))),
    ...editing.flatMap((html) => richImageIds(parseRich(html ?? '', { images: 'ref' }))),
  ])
  // 有「是否原创」这个控件（配置读到、类别支持）并且存的是原创：授权证明用不着了
  const original = optionsMode(saved) === 'ready' && effectiveForm(saved).is_original === true
  let current = saved
  for (const f of saved.files) {
    const unused = f.role === 'detail_image' ? !used.has(f.id) : f.role === 'proof' && original
    if (!unused) continue
    try {
      const { revision } = await deleteSubmissionFile(saved.id, f.id)
      current = { ...current, revision, files: current.files.filter((x) => x.id !== f.id) }
    } catch {
      // 删不掉的留着：不挡保存
    }
  }
  return current
}

/** 和 form 比真改了的键（按 comparable 比）。 */
function changedKeys(edits: Edits, form: SubmissionDetail['form'], external: ReadonlySet<string>): FormKey[] {
  return FORM_KEYS.filter((k) => edits[k] !== undefined && comparable(k, edits[k], external) !== comparable(k, form[k], external))
}

export function useFormDraft(detail: SubmissionDetail): FormDraft {
  const [edits, setEdits] = useState<Edits>({})
  const [problem, setProblem] = useState<FormDraft['problem']>(null)
  const refresh = useRefreshSubmission(detail.id)
  const client = useQueryClient()
  // 出错由 save() 自己写在框下面或表单上方，不再弹全局提示
  const mutation = useSaveSubmission(detail.id, { onError: () => {} })
  const external = baseImageSet(detail.base)
  const server = effectiveForm(detail)

  // 服务端的资料变了（预填、现状读到了、别处改过）：没有净改动的编辑丢掉，让新的值显示出来
  const [seen, setSeen] = useState(server)
  const changedServer = FORM_KEYS.some((k) => comparable(k, seen[k], external) !== comparable(k, server[k], external))
  if (changedServer) {
    setSeen(server)
    const next = rebaseEdits(edits, seen, server, external)
    if (next !== edits) setEdits(next)
  }

  // 编辑框里现在是什么：服务端的详情变了、而这边没改详情时，换上新的
  const serverInfo = comparable('info', text(server, 'info'), external)
  const [shown, setShown] = useState(serverInfo)
  const [editorRound, setEditorRound] = useState(0)
  if (edits.info === undefined && serverInfo !== shown) {
    setShown(serverInfo)
    setEditorRound((n) => n + 1)
  }

  // 电脑版介绍同样
  const serverPcInfo = comparable('pc_info', text(server, 'pc_info'), external)
  const [shownPc, setShownPc] = useState(serverPcInfo)
  const [pcEditorRound, setPcEditorRound] = useState(0)
  if (edits.pc_info === undefined && serverPcInfo !== shownPc) {
    setShownPc(serverPcInfo)
    setPcEditorRound((n) => n + 1)
  }

  /** 编辑框里最新的详情、电脑版介绍（存的过程中又插了图，那张图不能当成没用的删掉）。 */
  const latestInfo = useRef<string | null>(null)
  const latestPcInfo = useRef<string | null>(null)
  const editing = () => [latestInfo.current, latestPcInfo.current]

  const get = (key: FormKey) => (edits[key] !== undefined ? edits[key] : server[key])
  const value = (key: TextKey) => {
    const v = get(key)
    return typeof v === 'string' ? v : ''
  }
  const pending = changedKeys(edits, server, external)

  const send = async (base: SubmissionDetail, keys: readonly FormKey[]) => {
    const sent = Object.fromEntries(keys.map((k) => [k, edits[k] ?? null]))
    const saved = await mutation.mutateAsync({ revision: base.revision, form: sent })
    // 存的时候又改了的留着
    setEdits((current) => Object.fromEntries(Object.entries(current).filter(([k, v]) => sent[k] !== v)))
    return saved
  }

  const fail = (error: unknown) => {
    // 状态已经变了（被撤回、批准、撤销）：重新取，页面跟着变成只读
    if (isApiError(error) && error.code === 'bad_state') void refresh()
    const field = isApiError(error) ? fieldOfCode(error.code) : null
    setProblem({ field, message: errorMessage(error, '保存失败'), code: isApiError(error) && !field ? error.code : null })
  }

  const save = async (): Promise<SubmissionDetail | null> => {
    if (pending.length === 0) {
      // 没改资料：只清掉没用的插图（提交审批前也会走这里）
      const next = await dropUnusedFiles(detail, editing())
      if (next !== detail) void refresh()
      return next
    }
    setProblem(null)
    try {
      const saved = await send(detail, pending)
      const next = await dropUnusedFiles(saved, editing())
      if (next !== saved) void refresh()
      return next
    } catch (error) {
      if (!isApiError(error) || error.code !== 'revision_conflict') {
        fail(error)
        return null
      }
    }
    // 409 revision_conflict：重新取详情，把真改了的键盖在新的资料上再存一次
    try {
      const fresh = await client.fetchQuery({ ...submissionQuery(detail.id), staleTime: 0 })
      const keys = changedKeys(edits, effectiveForm(fresh), baseImageSet(fresh.base))
      if (keys.length === 0) return fresh
      const saved = await send(fresh, keys)
      const next = await dropUnusedFiles(saved, editing())
      if (next !== saved) void refresh()
      return next
    } catch (error) {
      if (isApiError(error) && error.code === 'revision_conflict') {
        setProblem({ field: null, message: CONFLICT_TEXT, code: null })
        void refresh()
      } else fail(error)
      return null
    }
  }

  return {
    value,
    get,
    set: (key, next) => {
      setEdits((current) => ({ ...current, [key]: next }))
      if (key === 'info' && typeof next === 'string') {
        setShown(next)
        latestInfo.current = next
      }
      if (key === 'pc_info' && typeof next === 'string') {
        setShownPc(next)
        latestPcInfo.current = next
      }
      if (problem?.field === key) setProblem(null)
    },
    changed: (key) => pending.includes(key),
    dirty: pending.length > 0,
    saving: mutation.isPending,
    problem,
    save,
    editorKey: `${detail.id}:${editorRound}`,
    pcEditorKey: `${detail.id}:pc:${pcEditorRound}`,
  }
}
