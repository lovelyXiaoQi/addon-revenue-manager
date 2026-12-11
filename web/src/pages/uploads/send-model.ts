/*
 * 发往网易（二期 2.4）不涉及 React 的部分：阶段、代号的叫法；网易回复里 errors 的展开；预览正文里回执占位的认法；结果不明之后
 * 「再发一次」的等待、核对次数。node --test 直接加载（运行时只用相对路径 + .ts 导入）。
 *
 * 术语：发往网易；发送中（传文件中 / 待确认 / 写作品中）、已传到网易、发送失败、结果不明、等确认排队；预览、确认、取消、核对。
 * 「审批」是平台内部的，「审核」是网易的。
 */
import type { SendCheck, SendCheckItem, SendPhase, SendPreviewFile, SendRetry, SubmissionKind, SubmissionSend, SubmissionState } from '@/types/submissions'

/** 发往网易之后的状态（详情页上「发往网易」那一块出现的）。 */
export const SEND_STATES: readonly SubmissionState[] = ['approved', 'sending', 'sent', 'failed', 'unknown', 'confirm_queue']

/** 已批准之后的状态（预览、发送状态那一块显示）。 */
export function afterApproval(state: SubmissionState): boolean {
  return SEND_STATES.includes(state)
}

// ───────────────────────── 阶段 ─────────────────────────

/** 发送中的三步（committing 是已确认、正在准备写，算写作品中）。 */
export const SEND_STEPS = [
  { key: 'uploading', label: '传文件中' },
  { key: 'awaiting_commit', label: '待确认' },
  { key: 'writing', label: '写作品中' },
] as const

export function sendPhaseLabel(phase: SendPhase | string): string {
  if (phase === 'uploading') return '传文件中'
  if (phase === 'awaiting_commit') return '待确认'
  if (phase === 'committing' || phase === 'writing') return '写作品中'
  return ''
}

/** 三步里走到了第几步（0 起）；不是发送中时 -1。 */
export function sendStepIndex(phase: SendPhase | string): number {
  if (phase === 'uploading') return 0
  if (phase === 'awaiting_commit') return 1
  if (phase === 'committing' || phase === 'writing') return 2
  return -1
}

/** 结果不明 / 等确认排队之后放弃了的（提交是已撤销，带着 send）。 */
export function abandoned(s: { state: SubmissionState; send?: Pick<SubmissionSend, 'abandoned'> | null }): boolean {
  return s.state === 'cancelled' && s.send?.abandoned === true
}

/** 列表、页头状态旁的短词：发送中的阶段；发送失败、结果不明的代号（认作品的按凭什么认出来的分开）；放弃了的和普通的已撤销分开。 */
export function sendNote(s: { state: SubmissionState; send?: (Pick<SubmissionSend, 'phase' | 'error_code'> & Partial<Pick<SubmissionSend, 'abandoned' | 'check'>>) | null }): string {
  if (!s.send) return ''
  if (s.state === 'cancelled') return s.send.abandoned ? '发送结果不明后放弃' : ''
  if (s.state === 'sending') return sendPhaseLabel(s.send.phase)
  if (s.state === 'failed' || s.state === 'unknown') return s.send.error_code ? sendErrorLabel(s.send.error_code, s.send.check ?? null) : ''
  return ''
}

// ───────────────────────── 认作品：凭地址、凭资源包 md5 ─────────────────────────

/** 只凭资源包的 md5 认出来的一件（match_by md5）：可能是那次建成的，也可能是有人用同一个资源包另建的。 */
export const byMD5 = (x: Pick<SendCheckItem, 'match' | 'match_by'>) => x.match === 'same' && x.match_by === 'md5'

/**
 * 平台认出来的（same）该怎么选（同 recognized，b119）：有凭文件地址认出来的（url）就是它——只能选它，同一次里只凭 md5 的那几件不能选；
 * 没有的，只凭 md5 的一件就是它，几件时要人指明是哪一件。
 */
export function recognizedOf(found: readonly SendCheckItem[]): { url: SendCheckItem | null; md5: SendCheckItem[] } {
  const same = found.filter((x) => !x.recorded && x.match === 'same')
  return { url: same.find((x) => !byMD5(x)) ?? null, md5: same.filter(byMD5) }
}

/** 没有凭地址认出来的、只凭资源包 md5 的有几件：算成功时要人从这几件里选一件（item_id）。 */
export function needsPick(check: Pick<SendCheck, 'found'> | null): boolean {
  const rc = recognizedOf(check?.found ?? [])
  return rc.url === null && rc.md5.length > 1
}

/** 平台认出来的只凭资源包的 md5（没有凭地址的）：说法、标记和凭地址认出来的分开。 */
export function matchedByMD5(check: Pick<SendCheck, 'found'> | null): boolean {
  const rc = recognizedOf(check?.found ?? [])
  return rc.url === null && rc.md5.length > 0
}

/** 只凭资源包 md5 认出来的那件的短词、标签。 */
export const MD5_MATCH = '只有资源包 md5 相同'
export const MD5_TAG = '可能是它'

/** 失败、结果不明的代号短词：写之前认出的那件只凭资源包 md5 时另说（check 是最近一次核对）。 */
export function sendErrorLabel(code: string, check: Pick<SendCheck, 'found'> | null): string {
  return code === 'uncertain_create_found' && matchedByMD5(check) ? MD5_MATCH : errorLabel(code)
}

/** 再发被挡的原因短词：同上。 */
export function retryBlockLabelOf(code: string, check: Pick<SendCheck, 'found'> | null): string {
  return code === 'uncertain_create_found' && matchedByMD5(check) ? MD5_MATCH : retryBlockLabel(code)
}

/** 核对的结论：平台认出来的只凭资源包 md5 时另说。 */
export function checkOutcomeLabel(check: Pick<SendCheck, 'outcome' | 'found'>): string {
  return check.outcome === 'matched' && matchedByMD5(check) ? MD5_MATCH : outcomeLabel(check.outcome)
}

// ───────────────────────── 代号 ─────────────────────────

/** 失败、结果不明、排队的代号：短词和发生在哪一步（传文件、准备写、写作品）。 */
const ERRORS: Readonly<Record<string, { label: string; stage: 'upload' | 'prepare' | 'write' }>> = {
  upload_rejected: { label: '文件服务器拒收', stage: 'upload' },
  upload_failed: { label: '传文件失败', stage: 'upload' },
  file_missing: { label: '文件不在了', stage: 'upload' },
  file_changed: { label: '文件和入库时不一样', stage: 'upload' },
  receipts_missing: { label: '回执不全', stage: 'prepare' },
  base_read_failed: { label: '读现状失败', stage: 'prepare' },
  list_failed: { label: '读作品列表失败', stage: 'prepare' },
  body_failed: { label: '拼正文失败', stage: 'prepare' },
  master_read_failed: { label: '读主包失败', stage: 'prepare' },
  master_shape_unknown: { label: '主包的形状没见过', stage: 'prepare' },
  list_incomplete: { label: '作品列表不完整，没写', stage: 'prepare' },
  uncertain_create_unresolved: { label: '这个账号有未了结的新建', stage: 'prepare' },
  uncertain_create_found: { label: '认出了那次建成的作品', stage: 'prepare' },
  dlc_roundtrip_unverified: { label: '副包 / 主包的更新未核实', stage: 'prepare' },
  receipts_stale: { label: '回执过期，重新发送', stage: 'prepare' },
  new_items_found: { label: '列表里有新作品，没写', stage: 'prepare' },
  item_created: { label: '作品编号已落库，没写', stage: 'prepare' },
  baseline_missing: { label: '没有写之前的作品列表，没写', stage: 'prepare' },
  package_already_created: { label: '资源包已建成过作品，没写', stage: 'prepare' },
  netease_rejected: { label: '网易拒绝', stage: 'write' },
  netease_no_login: { label: '网易账号未登录', stage: 'write' },
  netease_unavailable: { label: '没发出去', stage: 'write' },
  write_unknown: { label: '写作品无确定回复', stage: 'write' },
  no_item_id: { label: '回复里没有作品编号', stage: 'write' },
  interrupted: { label: '写作品时服务中断', stage: 'write' },
  need_check_apply: { label: '要排队确认', stage: 'write' },
}

export function errorLabel(code: string): string {
  return ERRORS[code]?.label ?? code
}

const STAGE_LABEL = { upload: '传文件', prepare: '准备写', write: '写作品' } as const

/** 停在哪一步：「传文件」「准备写」「写作品」；不认识的代号为空串。 */
export function errorStage(code: string): string {
  const e = ERRORS[code]
  return e ? STAGE_LABEL[e.stage] : ''
}

/** 发送前检查挡住的（409 send_blocked 的 reasons、预览的 blockers）。 */
const BLOCKS: Readonly<Record<string, string>> = {
  not_supported: '不是手机版 add-ons',
  sync_pc_unverified: '同步生成电脑版未核实',
  is_original: '没写是否原创',
  slots_unready: '图位配置未读到',
  account_inactive: '网易账号已停用',
  sender_unavailable: '服务未接上网易',
  item_created: '网易上已建成',
  uncertain_write_recent: '上次结果不明，未到时间',
  tags: '模组标签超过上限',
  dlc_roundtrip_unverified: '副包 / 主包的更新未核实',
  package_already_created: '资源包已建成过作品',
}

export function blockLabel(code: string): string {
  return BLOCKS[code] ?? code
}

/** 提示（照样能发）。 */
const WARNINGS: Readonly<Record<string, string>> = { new_discount_not_sent: '新建不带折扣', dlc_not_sent: '主包 / 副包不随发送写出' }

export function warningLabel(code: string): string {
  return WARNINGS[code] ?? code
}

/** 不能再发的原因（send.retry.blocked）的短词。 */
const RETRY_BLOCKS: Readonly<Record<string, string>> = {
  item_created: '编号已落库，只能算成功',
  found_on_netease: '核对发现了新作品',
  list_incomplete: '作品列表不完整',
  baseline_missing: '没有写之前的作品列表',
  retry_too_soon: '未到时间',
  checks_required: '有效核对不够',
  update_applied: '更新已生效',
  update_partial: '部分生效',
  uncertain_create_found: '认出了那次建成的作品',
  same_work_claimed: '资源包已建成作品：只能放弃',
}

export function retryBlockLabel(code: string): string {
  return RETRY_BLOCKS[code] ?? code
}

/** 核对的结论。 */
const OUTCOMES: Readonly<Record<string, string>> = {
  created: '作品编号已落库',
  matched: '认出了这次建成的',
  found: '有写之后新出现的作品',
  none: '没有新出现的作品',
  applied: '已生效',
  not_applied: '没生效',
  partial: '部分生效',
}

export function outcomeLabel(outcome: string): string {
  return OUTCOMES[outcome] ?? outcome
}

// ───────────────────────── 网易的原文 ─────────────────────────

/** 网易回复里 errors 的原文展开成「字段 → 文案」：嵌套的子字段、下标用「.」连起来，同一处的几条文案用「；」。 */
export function neteaseErrorLines(errors: unknown): { field: string; text: string }[] {
  const out: { field: string; text: string }[] = []
  const walk = (v: unknown, path: string) => {
    if (Array.isArray(v) && v.every((x) => typeof x === 'string' || typeof x === 'number')) {
      out.push({ field: path, text: v.map(String).join('；') })
    } else if (v !== null && typeof v === 'object') {
      for (const [k, x] of Object.entries(v)) walk(x, path ? `${path}.${k}` : k)
    } else if (v !== null && v !== undefined) {
      out.push({ field: path, text: typeof v === 'string' ? v : JSON.stringify(v) })
    }
  }
  if (errors !== null && typeof errors === 'object') walk(errors, '')
  else if (errors !== null && errors !== undefined) walk(errors, '')
  return out
}

// ───────────────────────── 预览的正文 ─────────────────────────

/** 回执的占位（同 send_body.go 的 placeholder）：{body: "<已传：文件 #3（a.zip）的回执原文>" | "<回执原文：文件 #3（a.zip），传完才有>", file_type, sign}。 */
export function receiptOf(v: unknown): { uploaded: boolean; fileId: number | null; name: string } | null {
  if (v === null || typeof v !== 'object' || Array.isArray(v)) return null
  const r = v as Record<string, unknown>
  if (typeof r.body !== 'string' || !('sign' in r) || !('file_type' in r)) return null
  const uploaded = r.body.startsWith('<已传：')
  if (!uploaded && !r.body.startsWith('<回执原文：')) return null
  const m = /文件 #(\d+)（(.*?)）/.exec(r.body)
  return { uploaded, fileId: m?.[1] ? Number(m[1]) : null, name: m?.[2] ?? '' }
}

/** 回执占位在表里的写法：「回执（已传）a.zip」「回执（待传）a.zip」。 */
export function receiptText(r: { uploaded: boolean; name: string }): string {
  return `回执（${r.uploaded ? '已传' : '待传'}）${r.name}`
}

/** 正文里一个值写成一行字：回执占位换成「回执（已传 / 待传）文件名」，字符串照原样，别的是紧凑的 JSON。 */
export function bodyValueText(v: unknown): string {
  const receipt = receiptOf(v)
  if (receipt) return receiptText(receipt)
  if (typeof v === 'string') return v
  if (v === undefined) return ''
  const swap = (x: unknown): unknown => {
    const r = receiptOf(x)
    if (r) return `‹${receiptText(r)}›`
    if (Array.isArray(x)) return x.map(swap)
    if (x !== null && typeof x === 'object') return Object.fromEntries(Object.entries(x).map(([k, y]) => [k, swap(y)]))
    return x
  }
  return JSON.stringify(swap(v))
}

/** 正文按键列成的一行；long 的（长于一行能放下的）折叠。receipts 是这个值里回执的个数（已传、待传）。 */
export type BodyRow = { key: string; text: string; long: boolean; receipts: { uploaded: number; pending: number } }

/** 一个值里的回执（递归数）。 */
function countReceipts(v: unknown, acc = { uploaded: 0, pending: 0 }): { uploaded: number; pending: number } {
  const r = receiptOf(v)
  if (r) {
    if (r.uploaded) acc.uploaded++
    else acc.pending++
    return acc
  }
  if (Array.isArray(v)) for (const x of v) countReceipts(x, acc)
  else if (v !== null && typeof v === 'object') for (const x of Object.values(v)) countReceipts(x, acc)
  return acc
}

/** 正文按键列成表（照正文的先后）。 */
export function bodyRows(body: Record<string, unknown> | null): BodyRow[] {
  if (!body) return []
  return Object.entries(body).map(([key, v]) => {
    const text = bodyValueText(v)
    return { key, text, long: text.length > 96 || text.includes('\n'), receipts: countReceipts(v) }
  })
}

/** 一个值（drifted、diffs 里的，资料的写法）写成一行字：没有时「—」。 */
export function plainValue(v: unknown): string {
  if (v === null || v === undefined) return '—'
  if (typeof v === 'string') return v === '' ? '（空）' : v
  return JSON.stringify(v)
}

/** 文件传到哪：「私有 pfp.ps.netease.com」「公开 fp.ps.netease.com」。 */
export function fileTarget(f: Pick<SendPreviewFile, 'secure' | 'host'>): string {
  return `${f.secure ? '私有' : '公开'} ${f.host}`
}

// ───────────────────────── 进度 ─────────────────────────

/** 当前文件的字节进度（0–100 的整数）。 */
export function progressPercent(p: { sent: number; size: number } | null): number {
  if (!p || p.size <= 0) return 0
  return Math.min(100, Math.floor((p.sent / p.size) * 100))
}

// ───────────────────────── 结果不明之后 ─────────────────────────

/** 作品编号的后几位（核对列出的作品）：「…039217」。 */
export function itemTail(id: string, n = 6): string {
  return id.length > n ? `…${id.slice(-n)}` : id
}

/** 倒计时：「12:05」「1:02:03」。 */
export function countdownText(seconds: number): string {
  const s = Math.max(0, Math.ceil(seconds))
  const h = Math.floor(s / 3600)
  const m = Math.floor((s % 3600) / 60)
  const sec = String(s % 60).padStart(2, '0')
  return h > 0 ? `${h}:${String(m).padStart(2, '0')}:${sec}` : `${m}:${sec}`
}

/**
 * 「再发一次」此刻的情况（按 now 算，页面每秒刷新）：还要等几秒（到 wait_until）、有效核对 N / M、下一次核对最早什么时候
 * 才算数（够了时 null）、下一次核对现在做算不算数。
 */
export function retryFacts(retry: SendRetry, now: number): { waitLeft: number; checks: string; nextCheckAt: number | null; checkCountsNow: boolean } {
  const waitLeft = Math.max(0, retry.wait_until - now)
  const nextCheckAt = retry.next_check_at > 0 ? retry.next_check_at : null
  return { waitLeft, checks: `${retry.clean_checks} / ${retry.checks_needed}`, nextCheckAt, checkCountsNow: nextCheckAt !== null && now >= nextCheckAt }
}

/**
 * 核对列出的作品按平台认的结果分开（服务端已经按同名排好）：就是它（凭文件地址认出来的，只能算成功并选中它）、可能是它（只凭资源包
 * md5 认出来的：同样只能选它，选它要人确认）、认不出（挡着再发）、不是它（不挡）、已落库的那件（网易回过的编号）。
 */
export function foundGroups(found: readonly SendCheckItem[]): { same: SendCheckItem[]; maybe: SendCheckItem[]; unknown: SendCheckItem[]; different: SendCheckItem[]; recorded: SendCheckItem[] } {
  return {
    recorded: found.filter((x) => x.recorded),
    same: found.filter((x) => !x.recorded && x.match === 'same' && !byMD5(x)),
    maybe: found.filter((x) => !x.recorded && byMD5(x)),
    unknown: found.filter((x) => !x.recorded && x.match !== 'same' && x.match !== 'different'),
    different: found.filter((x) => !x.recorded && x.match === 'different'),
  }
}

/** 核对列出的作品：同名的在前（服务端已经排好），编号已落库的那件。 */
export function recordedItem(check: Pick<SendCheck, 'found'> | null): string | null {
  return check?.found.find((f) => f.recorded)?.item_id ?? null
}

// ───────────────────────── 确认框的一句后果 ─────────────────────────

export function commitConsequence(kind: SubmissionKind): string {
  return kind === 'new' ? '将在网易上新建作品。' : '将更新网易上的作品。'
}

export function retryConfirmLabel(kind: SubmissionKind): string {
  return kind === 'new' ? '我已在网易开发者平台的网页上确认没有建成' : '我已在网易开发者平台的网页上确认没有生效'
}
