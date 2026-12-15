/*
 * 「上传」（二期的提交与审批）不涉及 React 的部分：状态、种类、位置的叫法；文件信息（meta）怎么读；选文件时先在前端挡一次；
 * 更新纪要的过滤；字节、时长、速度的写法；列表筛选存在地址栏里的样子；页面上显示哪些操作。
 * node --test 可以直接加载（运行时只用相对路径 + .ts 导入）。
 */
import type { UploadSnapshot } from '@/lib/chunked-upload'
import type { Platform } from '@/types/common'
import type {
  FileRole,
  SubmissionCan,
  SubmissionDetail,
  SubmissionFile,
  SubmissionKind,
  SubmissionLimits,
  SubmissionNeteaseBase,
  SubmissionPCSlot,
  SubmissionSlot,
  SubmissionState,
  SubmissionSummary,
} from '@/types/submissions'

/** 与 components/app/status-tag 的 tone 相同（这里不能引用 .tsx）。 */
export type Tone = 'neutral' | 'ok' | 'warn' | 'bad'
export type Tag = { tone: Tone; label: string }

// ───────────────────────── 叫法 ─────────────────────────

const STATE: Record<SubmissionState, Tag> = {
  draft: { tone: 'neutral', label: '草稿' },
  pending: { tone: 'warn', label: '待审批' },
  returned: { tone: 'bad', label: '已退回' },
  approved: { tone: 'ok', label: '已批准' },
  cancelled: { tone: 'neutral', label: '已撤销' },
  sending: { tone: 'warn', label: '发送中' },
  sent: { tone: 'ok', label: '已传到网易' },
  confirm_queue: { tone: 'warn', label: '等确认排队' },
  unknown: { tone: 'bad', label: '结果不明' },
  failed: { tone: 'bad', label: '发送失败' },
}

/** 状态的标签；后端以后加的原样给出。 */
export function stateTag(state: string): Tag {
  return STATE[state as SubmissionState] ?? { tone: 'neutral', label: state }
}

/** 列表筛选里的状态。 */
export const STATE_FILTERS: readonly SubmissionState[] = ['draft', 'pending', 'returned', 'approved', 'sending', 'sent', 'failed', 'unknown', 'confirm_queue', 'cancelled']

// ───────────────────────── 删除 ─────────────────────────

/** 删除一份已撤销的提交的确认：标题是编号和作品名，后果一句。 */
export function deleteOnePlan(s: { id: number; title: string }): { title: string; consequence: string } {
  return { title: s.title ? `删除 #${s.id}「${s.title}」` : `删除 #${s.id}`, consequence: '删除后不可恢复。' }
}

/**
 * 全部删除的确认。count：当前列表里能删的已撤销提交的份数；more：列表还没取完（份数是下限）；everyone：审批人在「全部」视图下
 * 删所有人的（mine=false），否则只删自己建的。
 */
export function deleteAllPlan(count: number, more: boolean, everyone: boolean): { title: string; consequence: string } {
  const n = more ? `至少 ${count} 份` : `共 ${count} 份`
  return everyone
    ? { title: '删除全部已撤销的提交', consequence: `所有人的已撤销提交${n}，删除后不可恢复。` }
    : { title: '删除我的已撤销提交', consequence: `我的已撤销提交${n}，删除后不可恢复。` }
}

/** 全部删除进行中的一行：「已删除 2 / 5」。 */
export function deleteProgressText(p: { done: number; total: number }): string {
  return `已删除 ${p.done} / ${Math.max(p.total, p.done)}`
}

export function kindLabel(kind: SubmissionKind): string {
  return kind === 'new' ? '新建' : '更新'
}

export function platformLabel(platform: Platform): string {
  return platform === 'pe' ? 'PE' : 'PC'
}

const ROLE: Record<FileRole, string> = {
  package: '资源包',
  image: '宣传图',
  video: '视频',
  video_cover: '视频封面',
  proof: '授权证明',
  detail_image: '详情插图',
  pc_image: '电脑版宣传图',
}

export function roleLabel(role: FileRole): string {
  return ROLE[role]
}

/** 网易侧的上架状态原文的叫法（新建提交时选上架项、更新类的提交显示现状用）；不认识的原样给出。 */
export function listingStatusLabel(status: string): string {
  // 真机的作品详情里驳回的是 reject（2026-12-09 的探测报告第二节），列表里见过 rejected
  const LISTING: Record<string, string> = {
    online: '已上架',
    reviewing: '审核中',
    preparing: '审核准备中',
    init: '未提审',
    offline: '已下架',
    reject: '审核未通过',
    rejected: '审核未通过',
    accept: '审核通过，待上架',
    appoint_online: '定时上架',
    self_test: '自测中',
    self_test_prepare: '自测准备中',
  }
  return LISTING[status] ?? status
}

// ───────────────────────── 数字的写法 ─────────────────────────

/** 字节：1024 进位，「856 KB」「12.4 MB」「1.2 GB」；不到 1 KB 写字节数。 */
export function formatBytes(n: number): string {
  if (!Number.isFinite(n) || n < 0) return '—'
  if (n < 1024) return `${Math.round(n)} B`
  const units = ['KB', 'MB', 'GB']
  let v = n / 1024
  let i = 0
  while (v >= 1024 && i < units.length - 1) {
    v /= 1024
    i++
  }
  const text = v >= 100 || Number.isInteger(v) ? String(Math.round(v)) : v.toFixed(1).replace(/\.0$/, '')
  return `${text} ${units[i]}`
}

/** 时长（秒）：「0:42」「1:30」「1:02:03」。 */
export function formatDuration(seconds: number): string {
  if (!Number.isFinite(seconds) || seconds < 0) return '—'
  const total = Math.round(seconds)
  const h = Math.floor(total / 3600)
  const m = Math.floor((total % 3600) / 60)
  const s = total % 60
  const ss = String(s).padStart(2, '0')
  return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${ss}` : `${m}:${ss}`
}

/** 上传速度：「342 KB/s」「1.4 MB/s」。 */
export function formatSpeed(bytesPerSecond: number | null): string {
  return bytesPerSecond === null || bytesPerSecond <= 0 ? '—' : `${formatBytes(bytesPerSecond)}/s`
}

/** 剩余时间：「剩 0:42」；算不出来为空。 */
export function formatEta(seconds: number | null): string {
  return seconds === null ? '' : `剩 ${formatDuration(seconds)}`
}

/**
 * 上传在等时上传位上的那句话：服务端忙时照它的原话加剩下的秒数「你已连续上传 10 分钟，有别人在等，1 分钟后继续 · 47 秒」
 * （没给原话时「上传通道忙 · 3 秒」）；一片被断开、网络出错之后问过平台、等一会儿接着传时「这一片被断开，1 秒后接着传」；
 * 建会话、结束时网络出错「网络出错，2 秒后第 1 次重试」。nowMs 是现在（毫秒）。
 */
export function waitText(wait: UploadSnapshot['wait'], nowMs: number): string {
  const seconds = wait ? Math.max(0, Math.ceil((wait.until - nowMs) / 1000)) : 0
  if (wait?.reason === 'busy') return `${wait.detail || '上传通道忙'} · ${seconds} 秒`
  if (wait?.reason === 'resume') return `${wait.detail || '这一片被断开'}，${seconds} 秒后接着传`
  return `网络出错，${seconds} 秒后第 ${wait?.attempt || 1} 次重试`
}

/** 线路较慢时进度旁的短状态：「线路较慢，已改用小片（128 KB）」；不慢时为空串。 */
export function slowText(p: Pick<UploadSnapshot, 'slow' | 'chunkSize'>): string {
  return p.slow ? `线路较慢，已改用小片（${formatBytes(p.chunkSize)}）` : ''
}

/** 字数：按 Unicode 字符数（同服务端按 rune 数），不是 UTF-16 的长度。 */
export function charCount(text: string): number {
  return Array.from(text).length
}

/** 截到 n 个字。 */
export function clampChars(text: string, n: number): string {
  const chars = Array.from(text)
  return chars.length <= n ? text : chars.slice(0, n).join('')
}

/** 更新纪要：网易不许有空白（空格、换行、制表……），输入时直接滤掉；最多 200 字。 */
export const MAX_UPDATE_SUMMARY = 200
export const MAX_REVIEW_NOTE = 500
export const MAX_ITEM_NAME = 60

export function cleanUpdateSummary(text: string): string {
  return clampChars(text.replace(/\s+/gu, ''), MAX_UPDATE_SUMMARY)
}

// ───────────────────────── 文件信息 ─────────────────────────

export type PackageEntry = { path: string; size: number }
export type PackageManifest = { path: string; name: string; uuid: string; version: string; modules: string[] }

/**
 * 文件信息（meta，internal/submissions 的 inspect.go、mp4.go）里能读出来的：图片 {format, width, height}；视频
 * {duration_ms, codec, width, height}；资源包 {entries, unpacked_size, files（前 100 个，路径截到 256 个字）, manifests: [{path,
 * name, uuid, version, modules}], truncated}。键名不认识、类型不对的略过。
 */
export type FileFacts = {
  /** 图片的格式（png、jpeg）。 */
  format: string
  width: number | null
  height: number | null
  /** 视频时长（秒）。 */
  duration: number | null
  codec: string
  /** 资源包：条目数、解压后总大小、前 500 个文件、各 manifest。 */
  entries: number | null
  unpacked: number | null
  files: PackageEntry[]
  manifests: PackageManifest[]
  /** 服务端截过（清单只列了一部分、路径或 manifest 截短了）；条目总数以 entries 为准。 */
  truncated: boolean
}

const num = (v: unknown): number | null => (typeof v === 'number' && Number.isFinite(v) && v >= 0 ? v : null)
const str = (v: unknown): string => (typeof v === 'string' ? v : '')

function versionText(v: unknown): string {
  if (Array.isArray(v)) return v.filter((x) => typeof x === 'number' || typeof x === 'string').join('.')
  if (typeof v === 'string' || typeof v === 'number') return String(v)
  return ''
}

export function fileFacts(meta: Record<string, unknown> | null | undefined): FileFacts {
  const m = meta ?? {}
  const durationMs = num(m.duration_ms)
  const files = Array.isArray(m.files) ? m.files : []
  const manifests = Array.isArray(m.manifests) ? m.manifests : []
  return {
    format: str(m.format),
    width: num(m.width),
    height: num(m.height),
    duration: durationMs === null ? null : durationMs / 1000,
    codec: str(m.codec),
    entries: num(m.entries),
    unpacked: num(m.unpacked_size),
    files: files.flatMap((f): PackageEntry[] => {
      if (!f || typeof f !== 'object') return []
      const e = f as Record<string, unknown>
      const path = str(e.path)
      return path ? [{ path, size: num(e.size) ?? 0 }] : []
    }),
    manifests: manifests.flatMap((x): PackageManifest[] => {
      if (!x || typeof x !== 'object') return []
      const e = x as Record<string, unknown>
      const modules = Array.isArray(e.modules) ? e.modules.filter((t): t is string => typeof t === 'string') : []
      return [{ path: str(e.path), name: str(e.name), uuid: str(e.uuid), version: versionText(e.version), modules }]
    }),
    truncated: m.truncated === true,
  }
}

/** 包内文件清单的表头：列全了写条数；只列了一部分写「前 100 个 / 412」。 */
export function packageListCount(facts: Pick<FileFacts, 'files' | 'entries'>): string {
  const shown = facts.files.length
  return facts.entries !== null && facts.entries > shown ? `前 ${shown} 个 / ${facts.entries}` : String(shown)
}

/** 一行关键信息：图片「PNG · 992×558」；视频「0:42 · avc1 · 1920×1080」；资源包「412 个条目 · 解压后 38.2 MB」。 */
export function factsLine(role: FileRole, facts: FileFacts): string {
  const size = facts.width !== null && facts.height !== null ? `${facts.width}×${facts.height}` : ''
  if (role === 'video') {
    return [facts.duration === null ? '' : formatDuration(facts.duration), facts.codec, size].filter(Boolean).join(' · ')
  }
  if (role === 'package') {
    return [facts.entries === null ? '' : `${facts.entries} 个条目`, facts.unpacked === null ? '' : `解压后 ${formatBytes(facts.unpacked)}`].filter(Boolean).join(' · ')
  }
  return [facts.format.toUpperCase(), size].filter(Boolean).join(' · ')
}

// ───────────────────────── 选文件时先挡一次 ─────────────────────────

const EXTENSIONS: Record<FileRole, readonly string[]> = {
  package: ['zip', 'mcpack', 'mcaddon', 'mcworld'],
  image: ['png', 'jpg', 'jpeg'],
  video: ['mp4'],
  video_cover: ['png', 'jpg', 'jpeg'],
  proof: ['png', 'jpg', 'jpeg'],
  detail_image: ['png', 'jpg', 'jpeg'],
  pc_image: ['png', 'jpg', 'jpeg'],
}

/** 文件选择框的 accept。 */
export function acceptOf(role: FileRole): string {
  return EXTENSIONS[role].map((e) => `.${e}`).join(',')
}

/** 扩展名的写法（「zip、mcpack、mcaddon、mcworld」）。 */
export function extensionsText(role: FileRole): string {
  return EXTENSIONS[role].join('、')
}

function extensionOf(name: string): string {
  const dot = name.lastIndexOf('.')
  return dot < 0 ? '' : name.slice(dot + 1).toLowerCase()
}

/**
 * 选文件时在前端先挡一次（服务端还会按实际收到的字节、文件头再查）：扩展名、这个位置的上限、这份提交的合计上限。
 * replacing 是这个位置上现在的文件大小（替换时算合计要减掉它）。能传时为 null。
 */
export function localProblem(file: { name: string; size: number }, role: FileRole, limits: SubmissionLimits, replacing = 0): string | null {
  const ext = extensionOf(file.name)
  if (!EXTENSIONS[role].includes(ext)) return `${roleLabel(role)}只收 ${extensionsText(role)}`
  if (file.size <= 0) return '文件是空的'
  const limit = limits.files[role]
  if (limit > 0 && file.size > limit) return `${roleLabel(role)}不能超过 ${formatBytes(limit)}（这个 ${formatBytes(file.size)}）`
  if (limits.submission > 0 && limits.used - replacing + file.size > limits.submission) {
    return `一份提交合计不能超过 ${formatBytes(limits.submission)}（已用 ${formatBytes(limits.used)}）`
  }
  return null
}

/** 带图位编号的位置：宣传图、电脑版宣传图（同一个编号在两边是不同的图位）。 */
export function slotted(role: FileRole): boolean {
  return role === 'image' || role === 'pc_image'
}

/** 上传位的键：同一个位置只能有一个在传（宣传图、电脑版宣传图按图位；详情插图每张一个）。 */
export function slotKey(role: FileRole, slot: number | null = null): string {
  return slot === null ? role : `${role}:${slot}`
}

/** 这个位置上现在的文件（详情插图不在这里找）。 */
export function fileAt(files: readonly SubmissionFile[], role: FileRole, slot: number | null = null): SubmissionFile | undefined {
  return files.find((f) => f.role === role && (!slotted(role) || f.slot === slot))
}

/**
 * 传完的文件先放进手上的详情（同一个位置的旧文件换掉，revision 用结束时回答的 submission_revision），再去重新取：
 * 重新取失败（传完那一下网断了）时上传位上也是新文件，不是空的；revision 跟上，接着保存资料不会撞上「已被修改」。
 * blockers 等重新取到了再更新。这个文件已经在里面（重新取得更快）时原样返回。
 */
export function withUploadedFile(detail: SubmissionDetail, uploaded: SubmissionFile & { submission_revision?: unknown }): SubmissionDetail {
  if (detail.files.some((f) => f.id === uploaded.id)) return detail
  const { submission_revision: revision, ...file } = uploaded
  const replaced = file.role === 'detail_image' ? [] : detail.files.filter((f) => f.role === file.role && (!slotted(file.role) || f.slot === file.slot))
  const freed = replaced.reduce((sum, f) => sum + (f.purged_at === null ? f.size : 0), 0)
  return {
    ...detail,
    files: [...detail.files.filter((f) => !replaced.includes(f)), file],
    revision: typeof revision === 'number' && revision > detail.revision ? revision : detail.revision,
    limits: { ...detail.limits, used: Math.max(0, detail.limits.used - freed + file.size) },
  }
}

/** 图片能不能在页面上直接显示（PNG、JPEG）。 */
export function isPreviewableImage(file: Pick<SubmissionFile, 'role' | 'content_type'>): boolean {
  return file.role !== 'package' && file.role !== 'video' && /^image\/(png|jpeg)$/.test(file.content_type)
}

// ───────────────────────── 操作 ─────────────────────────

export type ActionKey = 'submit' | 'withdraw' | 'approve' | 'return' | 'cancel'

export const ACTION_LABEL: Record<ActionKey, string> = {
  submit: '提交审批',
  withdraw: '撤回',
  approve: '批准',
  return: '退回',
  cancel: '撤销',
}

/** 页头显示哪些操作（只照 can，前端不自己推规则），按这个先后排。 */
export function actionsOf(can: SubmissionCan): ActionKey[] {
  return (['submit', 'withdraw', 'return', 'approve', 'cancel'] as const).filter((k) => can[k])
}

/** 这个操作要不要写意见：退回必须写；撤销看 cancel_needs_note；批准可以写也可以不写。 */
export function noteRule(action: ActionKey, can: Pick<SubmissionCan, 'cancel_needs_note'>): 'required' | 'optional' | 'none' {
  if (action === 'return') return 'required'
  if (action === 'cancel') return can.cancel_needs_note ? 'required' : 'optional'
  if (action === 'approve') return 'optional'
  return 'none'
}

/**
 * 意见框的名字：退回、撤销要写的是原因；批准时可写的是审批意见；提交人撤销自己的提交时可写的是撤销原因（他不是在审批，
 * 服务端也不把它当审批意见存）。
 */
export function noteLabel(action: ActionKey, rule: 'required' | 'optional' | 'none'): string {
  if (action === 'return') return '退回原因'
  if (action === 'cancel') return rule === 'required' ? '撤销原因' : '撤销原因（可选）'
  return '审批意见（可选）'
}

/** 必填、还没有图的图位（从 slots 和 files 算出来；清掉的文件不算有图）。 */
export function missingRequiredSlots(slots: readonly SubmissionSlot[], files: readonly Pick<SubmissionFile, 'role' | 'slot' | 'purged_at'>[]): SubmissionSlot[] {
  return slots.filter((s) => s.required && !files.some((f) => f.role === 'image' && f.slot === s.id && f.purged_at === null))
}

/**
 * 电脑版必填、还没有图的图位（同服务端 pc_required_images）：清掉的文件不算有图；更新类的提交网易上已有图的（有 version 的）
 * 不算缺。
 */
export function missingPcSlots<S extends Pick<SubmissionPCSlot, 'id' | 'required'>>(
  slots: readonly S[],
  files: readonly Pick<SubmissionFile, 'role' | 'slot' | 'purged_at'>[],
  base: Pick<SubmissionNeteaseBase, 'pc_images'> | null | undefined,
): S[] {
  const kept = new Set((base?.pc_images ?? []).filter((x) => x.version > 0).map((x) => x.slot))
  return slots.filter((s) => s.required && !kept.has(s.id) && !files.some((f) => f.role === 'pc_image' && f.slot === s.id && f.purged_at === null))
}

/** 图位写进说明的样子（同服务端）：「图位 3（迭代ICON）」。 */
export function slotLabel(slot: Pick<SubmissionSlot, 'id' | 'title'>): string {
  return slot.title ? `图位 ${slot.id}（${slot.title}）` : `图位 ${slot.id}`
}

/** 一张和图位配置不符的宣传图：want 为 null 是图位已不在配置里；width、height 是检查时读出来的（读不出时为 null）。 */
export type ImageMismatch<S extends SlotSize = SubmissionSlot> = { file: SubmissionFile; slot: number; width: number | null; height: number | null; want: S | null }

/** 图位的编号、名字、宽高（手机版、电脑版的图位都有）。 */
export type SlotSize = Pick<SubmissionSlot, 'id' | 'title' | 'width' | 'height'>

/**
 * 和此刻的图位配置对不上的宣传图（同服务端 blockers 的 image_slots；按图位编号排）：图位不在 slots 里，或者宽高和图位的
 * 不一样。只看还在的文件；slots 要是配置已读到（slots_status 为 ready）时的。
 */
export function mismatchedImages<S extends SlotSize>(slots: readonly S[], files: readonly SubmissionFile[], role: 'image' | 'pc_image' = 'image'): ImageMismatch<S>[] {
  const out: ImageMismatch<S>[] = []
  for (const file of files) {
    if (file.role !== role || file.slot === null || file.purged_at !== null) continue
    const { width, height } = fileFacts(file.meta)
    const want = slots.find((s) => s.id === file.slot) ?? null
    if (want === null || width !== want.width || height !== want.height) out.push({ file, slot: file.slot, width, height, want })
  }
  return out.toSorted((a, b) => a.slot - b.slot)
}

/** 图位不在 slots 里的宣传图（图位配置没读到、读失败时 slots 为空：全部宣传图），按图位编号排。 */
export function imagesOutsideSlots(slots: readonly Pick<SubmissionSlot, 'id'>[], files: readonly SubmissionFile[], role: 'image' | 'pc_image' = 'image'): SubmissionFile[] {
  return files
    .filter((f): f is SubmissionFile & { slot: number } => f.role === role && f.slot !== null && !slots.some((s) => s.id === f.slot))
    .toSorted((a, b) => a.slot - b.slot)
}

/** 现有尺寸的写法：读不出来时「尺寸不明」。 */
export function sizeText(width: number | null, height: number | null): string {
  return width && height ? `${width}×${height}` : '尺寸不明'
}

/** 图位已不在配置里的宣传图上的标记。 */
export const SLOT_GONE = '图位已不在配置里'

/** 视频封面的尺寸（网易客户端写死的）。 */
export const VIDEO_COVER = { width: 992, height: 558 } as const

/**
 * 选好的图片尺寸对不对（前端先挡一次，读不出宽高时交给服务端）：宣传图要正好是图位的宽高，视频封面要 992×558。
 * 说法同服务端的 422 file_rejected。对时为 null。
 */
export function imageSizeProblem(target: { role: 'image' | 'pc_image'; slot: SlotSize } | { role: 'video_cover' }, width: number, height: number): string | null {
  if (target.role === 'video_cover') {
    return width === VIDEO_COVER.width && height === VIDEO_COVER.height ? null : `视频封面要 ${VIDEO_COVER.width}×${VIDEO_COVER.height}（这张 ${width}×${height}）`
  }
  const { slot } = target
  const label = `${target.role === 'pc_image' ? '电脑版' : ''}${slotLabel(slot)}`
  return width === slot.width && height === slot.height ? null : `${label}要 ${slot.width}×${slot.height}，传的是 ${width}×${height}`
}

/**
 * 页上的审批信息（reviewed_*、review_note）是哪一轮的：服务端在再提交、撤回、提交人自己撤销时不清这几个字段。
 * - returned：这一轮被退回；
 * - previous：上一轮的退回（已退回之后改了再提交、撤回成草稿，或者提交人自己撤销）——不是这一轮的审批；
 * - current：这一轮的批准、审批人的撤销。
 * 没审批过为 null。有 review_decision（最近一次审批动作）时照它：退回而现在不是已退回的就是上一轮的；没有这个字段时按状态和
 * 时刻推。
 */
export type ReviewRound = 'returned' | 'previous' | 'current'

export function reviewRound(d: {
  state: SubmissionState
  reviewed_at: number | null
  ended_at: number | null
  review_decision?: 'returned' | 'approved' | 'cancelled' | null
}): ReviewRound | null {
  if (d.review_decision !== undefined) {
    if (d.review_decision === null) return null
    if (d.review_decision === 'returned') return d.state === 'returned' ? 'returned' : 'previous'
    return 'current'
  }
  if (d.reviewed_at === null) return null
  if (d.state === 'returned') return 'returned'
  if (d.state === 'draft' || d.state === 'pending') return 'previous'
  // 审批人撤销时审批时刻和结束时刻同时写；审批时刻更早的是撤销之前那次退回
  if (d.state === 'cancelled' && d.ended_at !== null && d.reviewed_at < d.ended_at) return 'previous'
  return 'current'
}

/** 审批信息在页上的叫法：意见那一块的标题、页头那一项的名字。 */
export const REVIEW_LABEL: Record<ReviewRound, { note: string; meta: string }> = {
  returned: { note: '退回意见', meta: '审批' },
  previous: { note: '上次的退回意见', meta: '上次退回' },
  current: { note: '审批意见', meta: '审批' },
}

/** 审批意见的上限（同服务端 MaxNoteRunes）。 */
export const MAX_NOTE = 1000

// ───────────────────────── 列表筛选（地址栏）─────────────────────────

export type ListView = { state: SubmissionState | ''; mine: boolean }

export function readListView(params: URLSearchParams): ListView {
  const state = params.get('state') ?? ''
  return {
    state: (STATE_FILTERS as readonly string[]).includes(state) ? (state as SubmissionState) : '',
    mine: params.get('mine') === '1',
  }
}

export function writeListView(prev: URLSearchParams, change: Partial<ListView>): URLSearchParams {
  const next = new URLSearchParams(prev)
  if (change.state !== undefined) {
    if (change.state) next.set('state', change.state)
    else next.delete('state')
  }
  if (change.mine !== undefined) {
    if (change.mine) next.set('mine', '1')
    else next.delete('mine')
  }
  return next
}

/** 列表里的作品名：update 的另带组件名（和作品名一样时不重复写）。 */
export function titleLine(s: { kind: SubmissionKind; title: string; component_name: string }): { title: string; component: string } {
  return { title: s.title, component: s.kind === 'update' && s.component_name !== s.title ? s.component_name : '' }
}

/**
 * 手机上列表的一项（宽屏上是表格的一行）：第一行作品名（没填时「未填作品名」，untitled 为真时弱化）和状态；
 * 第二行编号、账号 · 平台、种类、更新的组件名（和作品名不同时），时间由页面接在后面。
 */
export function uploadCard(s: Pick<SubmissionSummary, 'id' | 'kind' | 'title' | 'component_name' | 'account_label' | 'platform'>): {
  title: string
  untitled: boolean
  meta: string[]
} {
  const { title, component } = titleLine(s)
  const meta = [`#${s.id}`, `${s.account_label} · ${platformLabel(s.platform)}`, kindLabel(s.kind)]
  if (component) meta.push(component)
  return { title: title || '未填作品名', untitled: !title, meta }
}

/** 手机上「筛选」弹层收起后，列表上方已生效的条件（各自能去掉）。 */
export function uploadFilterChips(view: ListView, showMine: boolean): { label: string; keys: readonly string[] }[] {
  const chips: { label: string; keys: readonly string[] }[] = []
  if (view.state) chips.push({ label: stateTag(view.state).label, keys: ['state'] })
  if (showMine && view.mine) chips.push({ label: '只看我的', keys: ['mine'] })
  return chips
}

// ───────────────────────── 列表的排序 ─────────────────────────

export type UploadSortKey = 'id' | 'title' | 'account' | 'kind' | 'state' | 'creator' | 'submitted' | 'updated'

/** 编号、时间第一次点降序，文字升序，状态第一次点「要处理的在前」。默认是编号降序（新的在前）。 */
export const UPLOAD_COLUMNS = {
  id: 'desc',
  title: 'asc',
  account: 'asc',
  kind: 'asc',
  state: 'asc',
  creator: 'asc',
  submitted: 'desc',
  updated: 'desc',
} as const

/** 状态的先后：退回、失败、结果不明在前，然后待审批、发送中、等确认排队，草稿、已撤销，已批准、已传到网易在后。 */
const TONE_RANK: Record<Tone, number> = { bad: 0, warn: 1, neutral: 2, ok: 3 }

/** 提交一行的值：作品名没填的、提交人账号已删除的、还没提交过的是空值。 */
export function uploadSortValue(s: SubmissionSummary, key: UploadSortKey): string | number | null {
  switch (key) {
    case 'id':
      return s.id
    case 'title':
      return titleLine(s).title || null
    case 'account':
      return `${s.account_label} · ${platformLabel(s.platform)}`
    case 'kind':
      return kindLabel(s.kind)
    case 'state':
      return TONE_RANK[stateTag(s.state).tone]
    case 'creator':
      return s.creator_deleted ? null : s.creator_name || null
    case 'submitted':
      return s.submitted_at
    case 'updated':
      return s.updated_at
  }
}
