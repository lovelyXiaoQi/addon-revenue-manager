/*
 * 点「提交审批」时才看的：服务端给的 blockers 代号落到页面上的哪几处（哪个框、哪个上传位），和按钮旁那一句汇总。
 * 平时不常驻任何「还差……」的句子：必填靠上传位上的小标，出错靠框和上传位的出错样子。细节（缺哪个图位、哪张图不符、
 * 推荐标签差在哪）前端自己从 slots、files、options、form 算，不解析服务端 409 的 detail。
 * 另有几条跟着资料变的上传位规则：视频和封面（钻石定价的新建作品必填、只传了一个也算缺）、授权证明（非原创才要）。
 * node --test 直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { SubmissionDetail, SubmissionFile, SubmissionForm } from '@/types/submissions'

import { PC_LABEL, checkDiscounts, discountsOf, effectiveForm, labelState, labelsOf, pcTagsNote, priceProblem, optionsMode, tagsOf, workIdsOf } from './form-model.ts'
import { fileAt, mismatchedImages, missingPcSlots, missingRequiredSlots, roleLabel, slotKey } from './upload-model.ts'

/** 会出错的资料项（定价三个键合成一项；主类别没有控件，只进汇总；sync_pc 是开关那一处）。 */
export type ProblemField =
  | 'item_name'
  | 'info'
  | 'sub_type'
  | 'mod_second_type'
  | 'mod_version'
  | 'label_type_list'
  | 'tags'
  | 'price'
  | 'discount'
  | 'pri_type'
  | 'dlc_type'
  | 'dlc_master'
  | 'prerequisite_item_ids'
  | 'sync_pc'
  | 'pc_item_name'
  | 'pc_sub_type'
  | 'pc_tags'
  | 'pc_brief'
  | 'pc_info'

/** 一项资料的问题：missing 没填（框标红就够了，不写字）；note 需要一句才能明白的（「每组至少 1 个」「选档位」）。 */
export type FieldProblem = { missing: boolean; note: string | null }

export type SubmitProblems = {
  fields: Partial<Record<ProblemField, FieldProblem>>
  /** 没上传的必填文件位：上传位的键（slotKey）和名字；pc 是电脑版宣传图（汇总时合成一项）。 */
  missingFiles: { key: string; name: string; pc?: boolean }[]
  /** 尺寸、图位不符的图。 */
  mismatched: { key: string; name: string; pc?: boolean }[]
  /** 丢了的文件（file_missing）。 */
  lost: string[]
  noChange: boolean
  /** 更新类的提交，网易现状还没读到：不写字，把那一行滚进视野、闪一下。 */
  baseUnread: boolean
  /** 认不出的代号（后端以后加的）：原样进「不符」。 */
  other: string[]
}

const FIELD_NAME: Record<ProblemField, string> = {
  item_name: '作品名',
  info: '详情',
  sub_type: '次类别',
  mod_second_type: '模组类别',
  mod_version: 'modAPI 版本',
  label_type_list: '推荐标签',
  tags: '模组标签',
  price: '定价',
  discount: '折扣',
  pri_type: '主类别',
  dlc_type: '主包 / 副包',
  dlc_master: '主包',
  prerequisite_item_ids: '前置组件',
  ...PC_LABEL,
}

type CheckDetail = Pick<SubmissionDetail, 'kind' | 'form' | 'base' | 'files' | 'slots' | 'options' | 'blockers'> & Partial<Pick<SubmissionDetail, 'blocker_details'>>

const live = (files: readonly SubmissionFile[], role: SubmissionFile['role']) => files.some((f) => f.role === role && f.purged_at === null)

/**
 * 视频、视频封面的必填（同服务端的 video）：新建作品、定价是钻石时两个都要；免费、还没选定价方式、更新类的不要求；
 * 不论哪种，只传了一个时另一个也要。form 是框里现在的值（小标跟着定价方式变）。
 */
export function videoRequired(kind: SubmissionDetail['kind'], form: Pick<SubmissionForm, 'price_type'>, files: readonly SubmissionFile[]): { video: boolean; cover: boolean } {
  const hasVideo = live(files, 'video')
  const hasCover = live(files, 'video_cover')
  const paid = kind === 'new' && form.price_type === 'diamond'
  return { video: paid || hasCover, cover: paid || hasVideo }
}

/**
 * 授权证明（同服务端的 proof）：是否原创明确是否（非原创）时要——新建作品一律要；更新类只有这次从原创改成非原创才要
 * （本来就是非原创的沿用网易上的）。isOriginal 是框里现在的值（更新类没有这个键时是现状的值）。
 */
export function proofRequired(detail: Pick<SubmissionDetail, 'kind' | 'base'>, isOriginal: unknown): boolean {
  if (isOriginal !== false) return false
  if (detail.kind === 'new') return true
  return detail.base?.form?.is_original !== false
}

/**
 * 授权证明的上传位显不显示：表单配置读到了、类别支持（有「是否原创」这个控件）时只在非原创时显示；只读的（审批的人）
 * 另外在这份提交里确实有授权证明文件时也显示。配置没读到、不支持的类别照常显示（不然非原创的作品没处传）。
 */
export function proofShown(detail: Pick<SubmissionDetail, 'options' | 'files' | 'can'>, isOriginal: unknown): boolean {
  if (optionsMode(detail) !== 'ready') return true
  if (isOriginal === false) return true
  return !detail.can.edit && fileAt(detail.files, 'proof') !== undefined
}

/** 推荐标签差在哪（框下那一句；都没选时不写字）。 */
function labelNote(detail: CheckDetail, form: SubmissionForm): FieldProblem {
  if (form.label_type_list === undefined) return { missing: true, note: null }
  const state = labelState(detail.options, labelsOf(form.label_type_list))
  if (state.total === 0) return { missing: true, note: null }
  const notes: string[] = []
  for (const p of state.problems) {
    if (p.endsWith('至少选 1 个')) {
      if (!notes.includes('每组至少 1 个')) notes.push('每组至少 1 个')
    } else if (p.startsWith('合计最多')) notes.push(`最多 ${detail.options.label_limit} 个`)
    else if (p === '有重复') notes.push('有重复')
    else if (!notes.includes('有不可选的')) notes.push('有不可选的')
  }
  return { missing: false, note: notes.join('，') || null }
}

/** 模组标签差在哪：超过上限（options.tag_limit）、有重名。 */
function tagsNote(detail: CheckDetail, form: SubmissionForm): string {
  const names = tagsOf(form.tags).map((t) => t.name)
  const notes: string[] = []
  if (detail.options.tag_limit > 0 && names.length > detail.options.tag_limit) notes.push(`最多 ${detail.options.tag_limit} 个`)
  if (new Set(names).size < names.length) notes.push('有重名')
  return notes.join('，') || '有重名'
}

/** 定价差在哪（新建作品）。 */
function priceNote(detail: CheckDetail, form: SubmissionForm): FieldProblem {
  const p = priceProblem(form, detail.options)
  if (p === '没选定价方式') return { missing: true, note: null }
  // 钻石没选档位也是没填完（框下写「选档位」）；价格和档位对不上是选的不对
  if (p === '钻石定价要选一个档位') return { missing: true, note: '选档位' }
  if (p.startsWith('价格要和档位一致')) return { missing: false, note: '选档位' }
  if (p.startsWith('免费的不选档位')) return { missing: false, note: '免费不选档位' }
  return { missing: false, note: p ? '定价方式不对' : null }
}

/** 一个选一项的框：没有这个键是没选，有了但不在选项里是「已不可选」。 */
function choiceNote(value: unknown): FieldProblem {
  return value === undefined ? { missing: true, note: null } : { missing: false, note: '已不可选' }
}

/** 服务端的 blockers 落到页面上的哪几处（见文件开头）。没有 blockers 时各项都是空的。 */
export function submitProblems(detail: CheckDetail): SubmitProblems {
  const out: SubmitProblems = { fields: {}, missingFiles: [], mismatched: [], lost: [], noChange: false, baseUnread: false, other: [] }
  const form = effectiveForm(detail)
  const missingFile = (key: string, name: string, pc = false) => {
    if (!out.missingFiles.some((f) => f.key === key)) out.missingFiles.push(pc ? { key, name, pc } : { key, name })
  }
  for (const code of detail.blockers) {
    switch (code) {
      case 'item_name':
      case 'info':
        out.fields[code as ProblemField] = { missing: true, note: null }
        break
      case 'package':
        missingFile('package', roleLabel('package'))
        break
      case 'required_images':
        for (const s of missingRequiredSlots(detail.slots, detail.files)) missingFile(slotKey('image', s.id), s.title)
        break
      case 'video': {
        const hasVideo = live(detail.files, 'video')
        const hasCover = live(detail.files, 'video_cover')
        if (!hasVideo) missingFile('video', roleLabel('video'))
        if (!hasCover) missingFile('video_cover', roleLabel('video_cover'))
        break
      }
      case 'proof':
        missingFile('proof', roleLabel('proof'))
        break
      case 'image_slots':
        for (const m of mismatchedImages(detail.slots, detail.files)) out.mismatched.push({ key: slotKey('image', m.slot), name: m.want?.title || `图位 ${m.slot}` })
        break
      case 'base_unread':
        out.baseUnread = true
        break
      case 'pri_type_locked':
        out.fields.pri_type = { missing: false, note: '更新里不能改' }
        break
      case 'sub_type':
      case 'mod_second_type':
      case 'mod_version':
        out.fields[code as ProblemField] = choiceNote(form[code as 'sub_type'])
        break
      case 'labels':
        out.fields.label_type_list = labelNote(detail, form)
        break
      case 'tags':
        out.fields.tags = { missing: false, note: tagsNote(detail, form) }
        break
      case 'price':
        out.fields.price = priceNote(detail, form)
        break
      case 'price_locked':
        out.fields.price = { missing: false, note: '更新里不能改' }
        break
      case 'discount': {
        // 折扣不对的都进「不符」；每一段的短话贴在那一段上（折扣区自己判），这里只给整块的（「这一档不能打折」）
        const check = checkDiscounts(discountsOf(form.discount), form, detail.options, discountsOf(detail.base?.form?.discount), detail.kind === 'update')
        out.fields.discount = { missing: false, note: check.block }
        break
      }
      case 'no_change':
        out.noChange = true
        break
      case 'file_missing':
        for (const f of detail.files) {
          if (f.purged_at === null) continue
          out.lost.push(f.slot === null ? roleLabel(f.role) : `${f.role === 'pc_image' ? '电脑版' : ''}图位 ${f.slot}`)
        }
        break
      // 前置组件与主包 / 副包：没选的标红；不在候选里的写「已不可选」；别的（主包不能改、不能是自己、超过上限）写服务端的那一句
      case 'dlc_type':
        out.fields.dlc_type = { missing: false, note: detail.blocker_details?.[code] ?? '主包不能在这里改' }
        break
      case 'dlc_master':
      case 'prerequisite_item_ids':
        out.fields[code as 'dlc_master'] = workNote(detail.blocker_details?.[code], code === 'dlc_master' ? !form.dlc_master : workIdsOf(form.prerequisite_item_ids).length === 0)
        break
      // 同步生成电脑版：开关那一处的三种写服务端的那一句；资料没填的标红，选的不对的写短话；电脑版宣传图同手机版的做法
      case 'pc_locked':
        out.fields.sync_pc = { missing: false, note: detail.blocker_details?.[code] ?? '网易上已同步，不能关' }
        break
      case 'pc_config':
        out.fields.sync_pc = { missing: false, note: detail.blocker_details?.[code] ?? '电脑版配置未读到' }
        break
      case 'pc_not_allowed':
        out.fields.sync_pc = { missing: false, note: detail.blocker_details?.[code] ?? '网易不允许同步' }
        break
      case 'pc_item_name':
      case 'pc_brief':
      case 'pc_info':
        out.fields[code as ProblemField] = { missing: true, note: null }
        break
      case 'pc_sub_type':
        out.fields.pc_sub_type = choiceNote(form.pc_sub_type)
        break
      case 'pc_tags': {
        const pc = detail.options.pc
        const note = pc ? pcTagsNote(pc, form.pc_tags) : null
        out.fields.pc_tags = labelsOf(form.pc_tags).length === 0 ? { missing: true, note: null } : { missing: false, note: note ?? detail.blocker_details?.[code] ?? null }
        break
      }
      case 'pc_required_images':
        for (const s of missingPcSlots(detail.options.pc?.slots ?? [], detail.files, detail.kind === 'update' ? detail.base : null)) {
          missingFile(slotKey('pc_image', s.id), `电脑版${s.title}`, true)
        }
        break
      case 'pc_image_slots':
        for (const m of mismatchedImages(detail.options.pc?.slots ?? [], detail.files, 'pc_image')) {
          out.mismatched.push({ key: slotKey('pc_image', m.slot), name: `电脑版${m.want?.title || `图位 ${m.slot}`}`, pc: true })
        }
        break
      default:
        out.other.push(code)
    }
  }
  return out
}

/** 主包、前置组件的问题：没选（框标红就够了）；不在候选里（服务端那一句以「不符：」开头）写「已不可选」；别的写服务端的那一句。 */
function workNote(detail: string | undefined, empty: boolean): FieldProblem {
  if (empty || detail?.startsWith('未填')) return { missing: true, note: null }
  if (!detail || detail.startsWith('不符')) return { missing: false, note: '已不可选' }
  return { missing: false, note: detail }
}

/** 有没有要标出来的。 */
export function hasProblems(p: SubmitProblems): boolean {
  return Object.keys(p.fields).length > 0 || p.missingFiles.length > 0 || p.mismatched.length > 0 || p.lost.length > 0 || p.noChange || p.baseUnread || p.other.length > 0
}

/** 一组上传位的名字：电脑版宣传图有两个以上时合成「电脑版宣传图 N 个」（12 个图位逐个列太长）。 */
function slotNames(list: readonly { name: string; pc?: boolean }[]): string[] {
  const pc = list.filter((x) => x.pc)
  const names = list.filter((x) => !x.pc).map((x) => x.name)
  if (pc.length === 1) names.push(pc[0]?.name ?? '')
  else if (pc.length > 1) names.push(`电脑版宣传图 ${pc.length} 个`)
  return names
}

/**
 * 按钮旁那一句：只列名目，分段，没有的段不写——「未上传：资源包、视频、组件ICON、电脑版宣传图 7 个 · 不符：组件ICON、推荐标签 ·
 * 未填 4 项」，「没有改动」。base_unread 不写字（那一行本来就写着读取中、读取失败）。什么都没有时为空串。
 */
export function problemSummary(p: SubmitProblems): string {
  const fields = Object.entries(p.fields) as [ProblemField, FieldProblem][]
  const unfilled = fields.filter(([, f]) => f.missing).length
  const wrong = [...slotNames(p.mismatched), ...fields.filter(([, f]) => !f.missing).map(([k]) => FIELD_NAME[k]), ...p.other]
  return [
    p.missingFiles.length > 0 ? `未上传：${slotNames(p.missingFiles).join('、')}` : '',
    wrong.length > 0 ? `不符：${wrong.join('、')}` : '',
    unfilled > 0 ? `未填 ${unfilled} 项` : '',
    p.lost.length > 0 ? `丢失：${p.lost.join('、')}` : '',
    p.noChange ? '没有改动' : '',
  ]
    .filter(Boolean)
    .join(' · ')
}

/** 某个上传位出没出错（没上传的必填位、不符的图）。 */
export function slotProblem(p: SubmitProblems | null, key: string): boolean {
  return p !== null && (p.missingFiles.some((f) => f.key === key) || p.mismatched.some((m) => m.key === key))
}
