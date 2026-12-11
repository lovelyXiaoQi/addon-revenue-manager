import type { UnixSeconds } from '@/types/common'
import type {
  FileRole,
  SendCheck,
  SendCheckDiff,
  SendCheckItem,
  SendPhase,
  SendPreview,
  SendPreviewFile,
  SendResolveInput,
  SendResult,
  SendRetry,
  SendUnverified,
  SubmissionCan,
  SubmissionFile,
  SubmissionForm,
  SubmissionKind,
  SubmissionSend,
  SubmissionState,
  UncertainRef,
} from '@/types/submissions'

/*
 * 示例的假服务端：发往网易（同 internal/submissions 的 send.go、send_guard.go、send_body.go）。规则照后端（评审修复 d257519 之后）：
 * 发送前检查、传文件 → 待确认 → 写作品、结果不明之后的核对与「再发一次」的条件（新建离那次写 30 分钟、两次相隔至少 5 分钟的有效
 * 核对；更新 10 分钟、一次核对；都要带 confirmed_not_on_netease）、算成功、放弃（b83：平台自己认核对出来的作品、列表不完整的核对
 * 不算数、等确认排队不能取消）。不向网易发任何请求。
 *
 * 在这次页面里发起的发送按真实时间推进：每秒约 3 MB 地「传」文件，传完停在待确认（或直接写），写作品约 3 秒出结果（record.outcome
 * 决定：默认成功）。种子里的状态是定格的（clock 为 null），不自己往前走。
 * 都写成函数（不在模块顶层调用），生产构建里连同示例数据一起删掉。
 */

/** 一份提交的发送记录（submission_sends 加回执、核对的历史）。 */
export type SendRecord = {
  phase: SendPhase
  pause_before_commit: boolean
  started_by: number | null
  started_at: UnixSeconds
  updated_at: UnixSeconds
  writes: number
  result: SendResult
  error_code: string
  reason: string
  http_status: number | null
  netease_status: string
  netease_msg: string
  netease_errors: unknown
  queue_length: number | null
  item_id: string
  listing_id: number | null
  item_status: string
  item_version: string
  check: SendCheck | null
  finished_at: UnixSeconds | null
  /** 有回执的文件（传过、没换）。 */
  receipts: number[]
  /** 定格的示例：正在传的那个文件已经发出的字节。 */
  currentSent: number | null
  /** 最近一次结果不明的写的时刻（再发的等待从它算）。 */
  uncertainAt: UnixSeconds | null
  /** 有效核对的时刻。 */
  cleanChecks: UnixSeconds[]
  /** 写之前记下的作品列表（基线）；升级前发的没有。 */
  baseline: boolean
  /** 核对时作品列表里写之后新出现的作品（示例里事先定好）。 */
  newItems: SendCheckItem[]
  /** 更新的核对：和发出去的不一样的键、版本、结论（示例里事先定好）。 */
  updateCheck: { diffs: SendCheckDiff[]; compared: number; versionBefore: string; versionNow: string; outcome: 'applied' | 'not_applied' | 'partial' } | null
  /** 最近一次真的发出去的正文。 */
  sentBody: Record<string, unknown> | null
  /** 这一次写作品的结果（示例怎么演）。 */
  outcome: 'ok' | 'rejected' | 'unknown' | 'queued'
  /** 真实时间里的计时（毫秒）：这一阶段从什么时候开始；null 是定格的示例。 */
  clock: { phaseMs: number } | null
  /** 放弃的时刻（结果不明 / 等确认排队之后由人放弃；提交变成已撤销）。 */
  abandoned_at: UnixSeconds | null
  /** 下一次核对时作品列表不完整的说明（示例里事先定好）；完整时空串。 */
  listIncomplete: string
  /** 新建写之前被账号名下哪一条未了结的新建挡住（fixtures/uncertain-creates 的编号）；重新发送时清空。 */
  uncertainCreateId: number | null
  /** 最早的一份回执是什么时候传的；没记时按 started_at 算（种子）。 */
  receiptsAt: UnixSeconds | null
}

/** 回执传完之后多久之内确认（写作品）还算数（同 ReceiptMaxAge）。 */
export const RECEIPT_MAX_AGE = 2 * 3600

/** 这一次要用的回执里最早的那份的时刻；还没有回执时 null。 */
export function receiptsOldestOf(s: Pick<SendSubject, 'send'>): UnixSeconds | null {
  const r = s.send
  if (!r || r.receipts.length === 0) return null
  return r.receiptsAt ?? r.started_at
}

/** 示例的提交里发送要用到的部分（fixtures/submissions 的 SubmissionRecord 有这些字段）。 */
export type SendSubject = {
  id: number
  kind: SubmissionKind
  state: SubmissionState
  account_id: number
  listing_id: number | null
  form: SubmissionForm
  files: SubmissionFile[]
  ended_at: UnixSeconds | null
  base: { snapshot: { form: SubmissionForm } | null } | null
  send: SendRecord | null
}

/** 假服务端给的环境：时钟、拒绝、作品编号、账号、图位、发生变化时（revision 加 1）。 */
export type SendEnv = {
  now: () => UnixSeconds
  reject: (status: number, code: string, detail: string, extra?: Record<string, unknown>) => never
  itemIdOf: (s: SendSubject) => string
  accountActive: (accountId: number) => boolean
  slotsReady: (accountId: number) => boolean
  slotVersion: (accountId: number, slot: number) => number
  /** 网易上最新的详情（更新类；资料的写法）：审批之后网易那边变了的键从它看出来。 */
  latestOf: (s: SendSubject) => SubmissionForm | null
  touch: (s: SendSubject) => void
  /** 模组标签最多几个（同 tagLimitOf）。 */
  tagLimit: (accountId: number) => number
  /** 一个人现在的显示名；账号删了时 null。 */
  userName: (id: number | null) => string | null
  /**
   * 同一个网易账号里已经传到网易的新建提交、资源包和这一份一样的（同 samePackageCreated，示例按资源包文件的 SHA-256 比）：那份提交和
   * 作品编号；没有时 null。
   */
  samePackage: (s: SendSubject) => { other: number; item: string } | null
  /** 账号名下未了结的新建（fixtures/uncertain-creates）：那一条、它此刻认出来的作品、它的提交此刻的状态、一并了结它。 */
  uncertain: {
    ref: (id: number) => UncertainRef | null
    found: (id: number) => SendCheckItem[]
    submissionState: (id: number) => string
    resolve: (id: number, itemId: string, by: number) => void
  }
}

/** 这份新建还没写过、写之前被账号名下那条未了结的新建挡住（同 foundBeforeWrite）。 */
export function foundBeforeWrite(s: Pick<SendSubject, 'kind' | 'send'>): boolean {
  return s.kind === 'new' && s.send !== null && s.send.writes === 0 && s.send.uncertainCreateId !== null
}

/** 新建结果不明之后要等多久、更新要等多久、新建两次有效核对至少相隔多久（同 send_guard.go）。 */
export const RETRY_WAIT_NEW = 30 * 60
export const RETRY_WAIT_UPDATE = 10 * 60
export const RETRY_CHECK_GAP = 5 * 60
/** 示例里「传」文件的速度（字节 / 秒）。 */
const SEND_SPEED = 3 * (1 << 20)

export function blankSend(over: Partial<SendRecord> = {}): SendRecord {
  return {
    phase: '',
    pause_before_commit: true,
    started_by: 1,
    started_at: 0,
    updated_at: 0,
    writes: 0,
    result: '',
    error_code: '',
    reason: '',
    http_status: null,
    netease_status: '',
    netease_msg: '',
    netease_errors: null,
    queue_length: null,
    item_id: '',
    listing_id: null,
    item_status: '',
    item_version: '',
    check: null,
    finished_at: null,
    receipts: [],
    currentSent: null,
    uncertainAt: null,
    cleanChecks: [],
    baseline: true,
    newItems: [],
    updateCheck: null,
    sentBody: null,
    outcome: 'ok',
    clock: null,
    abandoned_at: null,
    listIncomplete: '',
    uncertainCreateId: null,
    receiptsAt: null,
    ...over,
  }
}

// ───────────────────────── 要传的文件 ─────────────────────────

type SendFile = SubmissionFile & { file_type: string; secure: boolean }

/** 一种用途传网易时的 file_type、secure（同 fileTypeOf）：资源包 zip_package + 私有主机；视频 video；别的 image，公开主机。 */
function fileTypeOf(role: FileRole): { file_type: string; secure: boolean } {
  if (role === 'package') return { file_type: 'zip_package', secure: true }
  if (role === 'video') return { file_type: 'video', secure: false }
  return { file_type: 'image', secure: false }
}

/** 详情里引用的详情插图（按出现的先后，去重）。 */
function detailRefs(info: unknown): number[] {
  if (typeof info !== 'string') return []
  const out: number[] = []
  for (const m of info.matchAll(/src="arris-file:(\d+)"/g)) {
    const id = Number(m[1])
    if (!out.includes(id)) out.push(id)
  }
  return out
}

/** 这一次要传的文件，按正文里的先后（同 sendFiles）：资源包、宣传图（按图位）、视频、视频封面（新建只在有视频时）、授权证明（非原创）、详情里引用的插图。 */
export function sendFilesOf(s: SendSubject): SendFile[] {
  const live = s.files.filter((f) => f.purged_at === null)
  const by = (role: FileRole) => live.filter((f) => f.role === role)
  const images = by('image').toSorted((a, b) => (a.slot ?? 0) - (b.slot ?? 0))
  const video = by('video')
  const cover = s.kind === 'new' && video.length === 0 ? [] : by('video_cover')
  const proof = s.form.is_original === false ? by('proof') : []
  const detail = detailRefs(s.form.info).flatMap((id) => live.filter((f) => f.role === 'detail_image' && f.id === id))
  return [...by('package'), ...images, ...video, ...cover, ...proof, ...detail].map((f) => ({ ...f, ...fileTypeOf(f.role) }))
}

// ───────────────────────── 发送前检查 ─────────────────────────

/** 资料要求了这一版不随发送写出的主包 / 副包（同 dlcRequested）：新建设成副包；更新改了 dlc_type / dlc_master。 */
export function dlcRequested(s: SendSubject): boolean {
  const f = s.form
  if (s.kind === 'new') return f.dlc_type === 'slave'
  const was = s.base?.snapshot?.form ?? {}
  return (['dlc_type', 'dlc_master'] as const).some((k) => f[k] !== undefined && JSON.stringify(f[k]) !== JSON.stringify(was[k] ?? null))
}

/** 挡着再发的作品：没认出「不是它」的（就是它、认不出）。 */
export function blockingItems(found: readonly SendCheckItem[]): SendCheckItem[] {
  return found.filter((x) => x.match !== 'different')
}

/** 发送前检查（同 sendBlockers）：挡住的和提示。 */
export function sendChecks(s: SendSubject, env: SendEnv): { blockers: string[]; details: Record<string, string>; warnings: string[]; warningDetails: Record<string, string> } {
  const blockers: string[] = []
  const details: Record<string, string> = {}
  const warnings: string[] = []
  const warningDetails: Record<string, string> = {}
  const block = (code: string, text: string) => {
    blockers.push(code)
    details[code] = text
  }
  const r = s.send
  if ((s.state === 'approved' || s.state === 'failed') && r) {
    if (s.kind === 'new' && r.item_id) block('item_created', '网易上已经建成了这件作品（编号已落库）：不能再新建')
    if (r.uncertainAt !== null) {
      const wait = r.uncertainAt + (s.kind === 'new' ? RETRY_WAIT_NEW : RETRY_WAIT_UPDATE) - env.now()
      if (wait > 0) block('uncertain_write_recent', `上次写作品的结果不明：离那次写不到 ${s.kind === 'new' ? 30 : 10} 分钟，${Math.ceil(wait / 60)} 分钟后再发`)
    }
  }
  const supported = s.form.pri_type === undefined || s.form.pri_type === 2
  if (!supported) block('not_supported', '这一版只发手机版 add-ons 的提交')
  if (!env.accountActive(s.account_id)) block('account_inactive', '网易账号已停用')
  const pcChanged = s.files.some((f) => f.role === 'pc_image' && f.purged_at === null) || (s.kind === 'new' ? s.form.sync_pc === true : s.form.sync_pc === true && s.base?.snapshot?.form.sync_pc !== true)
  if (supported && pcChanged) block('sync_pc_unverified', '同步生成电脑版（新开、改电脑版资料或图）的写法还没在真机上核实，这一版不发')
  if (s.kind === 'new' && typeof s.form.is_original !== 'boolean') block('is_original', '资料里没写是否原创')
  // 同一个资源包已经由同账号另一份提交建成了作品：带 confirmed_same_package 才放行
  const same = s.kind === 'new' ? env.samePackage(s) : null
  if (same) block('package_already_created', samePackageText(same.other, same.item))
  // 模组标签超过上限（已批准的旧提交也挡：网易收下多的不报错、只留其中几个）；更新只看这次改了的
  const tags = Array.isArray(s.form.tags) ? s.form.tags : null
  const limit = env.tagLimit(s.account_id)
  if (supported && tags && (s.kind === 'new' || JSON.stringify(s.form.tags) !== JSON.stringify(s.base?.snapshot?.form.tags ?? null)) && tags.length > limit) {
    block('tags', `模组标签最多 ${limit} 个（现在 ${tags.length} 个）：网易收下多的不报错、只留其中几个`)
  }
  // 网易上已经是副包 / 主包的作品先不让更新（带着主副包信息的整份往返没核实）
  const was = s.base?.snapshot?.form.dlc_type
  if (s.kind === 'update' && (was === 'slave' || was === 'master')) block('dlc_roundtrip_unverified', '这件作品在网易上是副包 / 主包：带着主副包信息的更新写法还没在真机核实')
  if (sendFilesOf(s).some((f) => f.role === 'image') && !env.slotsReady(s.account_id)) block('slots_unready', '这个账号的图位配置还没读到（宣传图要带配置里的版本号）')
  if (s.kind === 'new' && Array.isArray(s.form.discount) && s.form.discount.length > 0) {
    warnings.push('new_discount_not_sent')
    warningDetails.new_discount_not_sent = '新建作品的正文不带折扣：建成之后再提交一次更新把折扣加上'
  }
  if (dlcRequested(s)) {
    warnings.push('dlc_not_sent')
    warningDetails.dlc_not_sent = s.kind === 'new' ? '主包 / 副包不随新建写出：建成后在作品操作里「挂到主包」' : '主包 / 副包的改动不随更新写出：在作品操作里「挂到主包」'
  }
  return { blockers, details, warnings, warningDetails }
}

/** package_already_created 的说明（同 samePackageText）。 */
export function samePackageText(other: number, item: string): string {
  return `这个资源包已经由提交 #${other} 传到网易建成了作品${item ? ` …${item.slice(-4)}` : ''}：再建就是第二件。确实要用同一个资源包再建一件时，在发送的确认框里勾选`
}

/** 发送前检查里人带确认字段放行了的去掉（同 drop）。 */
export function dropConfirmed<T extends { blockers: string[] }>(c: T, confirmedSamePackage: boolean): T {
  return confirmedSamePackage ? { ...c, blockers: c.blockers.filter((b) => b !== 'package_already_created') } : c
}

// ───────────────────────── 再发的条件 ─────────────────────────

/** 此刻能不能再发（同 retryGate）：只在结果不明、等确认排队时有。 */
export function retryGateOf(s: SendSubject, env: SendEnv): SendRetry | null {
  const r = s.send
  if (!r || (s.state !== 'unknown' && s.state !== 'confirm_queue')) return null
  const now = env.now()
  const base = r.uncertainAt ?? r.updated_at
  const g: SendRetry = { allowed: false, blocked: '', reason: '', wait_until: 0, wait_seconds: 0, clean_checks: 0, checks_needed: 1, next_check_at: 0 }
  g.wait_until = base + (s.kind === 'new' ? RETRY_WAIT_NEW : RETRY_WAIT_UPDATE)
  g.wait_seconds = Math.max(0, g.wait_until - now)
  const block = (code: string, reason: string) => Object.assign(g, { blocked: code, reason })
  const chk = r.check
  if (foundBeforeWrite(s)) {
    // 还没写过：不用等、不用有效核对；最近一次核对还认得出那次建成的（或有认不出的新作品）时挡着
    g.wait_until = now
    g.wait_seconds = 0
    g.checks_needed = 0
    // 那一条已经认领了作品、这一份的资源包和它一样：只能放弃
    if (chk?.uncertain_create?.claimed) return block('same_work_claimed', `${chk.found[0]?.match_reason || '这个资源包已经建成了作品'}：只能放弃`)
    if (!chk || blockingItems(chk.found).length > 0) {
      return block('uncertain_create_found', '账号名下那条未了结的新建在作品列表里还认得出（或者有认不出的新作品）：算成功并选中认出来的那件，或者确认这是另一件作品')
    }
    if (chk.list_incomplete) return block('list_incomplete', `最近一次核对时作品列表不完整（${chk.list_problem}）：再核对一次`)
    g.allowed = true
    return g
  }
  if (s.kind === 'new') {
    g.checks_needed = 2
    let n = 0
    let last = 0
    for (const t of r.cleanChecks.toSorted((a, b) => a - b)) {
      if (t >= g.wait_until && (n === 0 || t >= last + RETRY_CHECK_GAP)) {
        n++
        last = t
      }
    }
    g.clean_checks = n
    g.next_check_at = n >= 2 ? 0 : n === 0 ? g.wait_until : last + RETRY_CHECK_GAP
    if (r.item_id) return block('item_created', '网易上已经建成了这件作品（编号已落库）：只能算成功')
    if (!r.baseline) return block('baseline_missing', '没有记下写之前的作品列表：不能再建，只能核对后算成功')
    if (chk && blockingItems(chk.found).length > 0) return block('found_on_netease', '最近一次核对发现了写之后新出现、没认出不是它的作品：先看是不是它')
    if (chk?.list_incomplete) return block('list_incomplete', `最近一次核对时作品列表不完整（${chk.list_problem}）：再核对一次`)
    if (g.wait_seconds > 0) return block('retry_too_soon', '离结果不明的那一次写不到 30 分钟')
    if (n < 2) return block('checks_required', `等够时间之后要做 2 次相隔至少 5 分钟、都没发现新作品的核对（现在 ${n} 次）`)
    g.allowed = true
    return g
  }
  if (chk && chk.checked_at >= g.wait_until) g.clean_checks = 1
  else g.next_check_at = g.wait_until
  if (chk?.outcome === 'applied') return block('update_applied', '网易上的版本涨了、发出去的值都在：已经生效，只能算成功')
  if (chk?.outcome === 'partial') return block('update_partial', '部分生效（或版本读不出）：只能算成功，别的改动在网页上补')
  if (g.wait_seconds > 0) return block('retry_too_soon', '离结果不明的那一次写不到 10 分钟')
  if (g.clean_checks === 0) return block('checks_required', '等够时间之后再核对一次')
  g.allowed = true
  return g
}

// ───────────────────────── 视图、能做的操作 ─────────────────────────

/** 详情、列表里的 send（同 sendView）。 */
export function sendViewOf(s: SendSubject, env: SendEnv): SubmissionSend | null {
  const r = s.send
  if (!r) return null
  const need = sendFilesOf(s)
  const done = need.filter((f) => r.receipts.includes(f.id)).length
  const sending = s.state === 'sending'
  const retry = retryGateOf(s, env)
  let current: SubmissionSend['current'] = null
  if (sending && r.phase === 'uploading') {
    const f = need.find((x) => !r.receipts.includes(x.id))
    if (f) current = { file_id: f.id, role: f.role, slot: f.slot, name: f.name, size: f.size, sent: Math.min(f.size, r.currentSent ?? 0) }
  }
  const itemId = r.item_id || (s.kind === 'update' && r.writes > 0 ? env.itemIdOf(s) : '')
  return {
    phase: sending ? r.phase : '',
    pause_before_commit: r.pause_before_commit,
    started_by: r.started_by,
    started_by_name: env.userName(r.started_by),
    started_by_deleted: r.started_by === null,
    started_at: r.started_at,
    updated_at: r.updated_at,
    files_total: need.length,
    files_done: done,
    current,
    writes: r.writes,
    result: r.result,
    error_code: r.error_code,
    reason: r.reason,
    http_status: r.http_status,
    netease_status: r.netease_status,
    netease_msg: r.netease_msg,
    netease_errors: r.netease_errors === null ? null : structuredClone(r.netease_errors),
    queue_length: r.queue_length,
    item_id: itemId,
    listing_id: r.listing_id,
    item_status: r.item_status,
    item_version: r.item_version,
    check: r.check ? { ...structuredClone(r.check), can_retry: retry?.allowed ?? false } : null,
    retry,
    finished_at: r.finished_at,
    abandoned: r.abandoned_at !== null,
    abandoned_at: r.abandoned_at,
    dlc_not_sent: dlcRequested(s) && (s.state === 'sent' || r.writes > 0),
    uncertain_create_id: r.uncertainCreateId,
    receipts_oldest_at: receiptsOldestOf(s),
    receipts_valid_until: receiptsOldestOf(s) === null ? null : (receiptsOldestOf(s) ?? 0) + RECEIPT_MAX_AGE,
  }
}

/** 发送相关的 can（同 sendCan，要 works.operate）。 */
export function sendCanOf(s: SendSubject, operate: boolean, env: SendEnv): Partial<SubmissionCan> {
  const c: Partial<SubmissionCan> = {
    send_preview: false,
    send: false,
    send_commit: false,
    send_cancel: false,
    send_check: false,
    send_resolve: false,
    send_retry: false,
    send_confirm_queue: false,
    send_different_work: false,
  }
  if (!operate) return c
  const phase = s.send?.phase ?? ''
  switch (s.state) {
    case 'approved':
    case 'failed':
      c.send = true
      break
    case 'sending':
      c.send_commit = phase === 'awaiting_commit'
      c.send_cancel = phase === 'uploading' || phase === 'awaiting_commit'
      break
    case 'unknown':
    case 'confirm_queue':
      // 等确认排队也不能取消（取消之后重新发送会绕开再发的门槛）
      c.send_check = true
      c.send_resolve = s.send?.check != null
      c.send_retry = c.send_resolve && (retryGateOf(s, env)?.allowed ?? false)
      if (c.send_resolve && foundBeforeWrite(s)) {
        const chk = s.send?.check
        const ref = chk?.uncertain_create
        c.send_different_work = !!ref && !ref.same_work && ref.resolution === '' && (chk?.found.some((x) => x.match === 'same') ?? false)
      }
      break
  }
  c.send_preview = ['approved', 'failed', 'sending', 'confirm_queue', 'unknown', 'sent'].includes(s.state)
  return c
}

// ───────────────────────── 预览 ─────────────────────────

/** 预览里回执的占位（同 placeholder）。 */
function placeholder(f: SendFile, uploaded: boolean): Record<string, string> {
  const what = `文件 #${f.id}（${f.name}）`
  return uploaded
    ? { body: `<已传：${what}的回执原文>`, file_type: f.file_type, sign: '<已传：签名>' }
    : { body: `<回执原文：${what}，传完才有>`, file_type: f.file_type, sign: '<签名>' }
}

const HOST = (secure: boolean) => (secure ? 'pfp.ps.netease.com' : 'fp.ps.netease.com')

/** 两个值一样（按 JSON 比）。 */
const same = (a: unknown, b: unknown) => JSON.stringify(a ?? null) === JSON.stringify(b ?? null)

/** 键按字典序（同 encodeBody 对 map 的写法）。 */
function sorted(m: Record<string, unknown>): Record<string, unknown> {
  return Object.fromEntries(Object.entries(m).toSorted(([a], [b]) => (a < b ? -1 : a > b ? 1 : 0)))
}

/** 没有实证的写法（同 sendUnverified 的几条）。 */
function unverifiedOf(s: SendSubject, files: SendFile[], update: boolean, changed: readonly string[]): SendUnverified[] {
  const out: SendUnverified[] = []
  // 新建的钻石定价、模组标签、视频、授权证明、详情插图真机核实过（2026-12-10 测试提交），不再列；更新时同样的写法没试过
  const verified = '新建时同样的写法真机核实过（2026-12-10 测试提交：建成后读回来对得上）；更新时没试过'
  if (update && changed.includes('tags')) {
    out.push({ key: 'tags', how: '模组标签 [{name, source}]：网易现状里原有的照旧，默认标签表里的 source 1，别的 0', basis: `${verified}（读回来 source 都是 0）`, check: '更新成功后读详情的 tags：名字、个数对上' })
  }
  if (update && files.some((f) => f.role === 'video')) {
    out.push({
      key: 'video_info_list',
      how: '[{cover: 封面的回执, size: 视频回执里的 fsize, url: 视频的回执}]；视频 file_type video、封面 image，都是 secure=false（公开主机）',
      basis: verified,
      check: '更新成功后读详情：video_info_list[0] 的 url、cover 是新的地址；网页上能播',
    })
  }
  if (update && files.some((f) => f.role === 'proof')) {
    out.push({ key: 'corp_proof_image', how: '授权证明：回执里的地址（字符串；传到公开主机，image、secure=false）', basis: `${verified}（发回执对象被拒：corp_proof_image：URL格式错误）`, check: '更新成功后读详情看 corp_proof_image 是不是新的地址' })
  }
  if (update && files.some((f) => f.role === 'detail_image')) {
    out.push({
      key: 'info',
      how: '详情插图先传到公开主机（image、secure=false），<img src> 换成回执里的 url，不带 data-fp-body / data-fp-sign',
      basis: verified,
      check: '更新成功后读详情 info 里 img 的地址还在、网页上显示得出来',
    })
  }
  if (update && files.some((f) => f.role === 'image')) {
    out.push({
      key: 'channel',
      how: '换宣传图：该图位那一项换成 {channel_id, channel_url: 回执, version: 配置里的版本}，别的图位照最新详情原样带回（地址字符串）',
      basis: '新建时 W1 核实过回执的写法；更新时混着地址和回执没核实',
      check: '更新后网页上各图位的图',
    })
  }
  if (Array.isArray(s.form.prerequisite_item_ids) && s.form.prerequisite_item_ids.length > 0) {
    out.push({
      key: 'prerequisite_items、prerequisite_item_ids',
      how: 'prerequisite_items [{item_id, item_name}] 与 prerequisite_item_ids 两个键都带',
      basis: '真机读回来的详情里两个键都有',
      check: '网页上作品的前置组件',
    })
  }
  return out
}

/** 发送预览（同 Preview）：不发任何请求。 */
export function previewOf(s: SendSubject, env: SendEnv): SendPreview {
  const files = sendFilesOf(s)
  const receipts = new Set(s.send?.receipts ?? [])
  const ref = (f: SendFile) => placeholder(f, receipts.has(f.id))
  const checks = s.state === 'approved' || s.state === 'failed' ? sendChecks(s, env) : { blockers: [], details: {}, warnings: [], warningDetails: {} }
  const previewFiles: SendPreviewFile[] = files.map((f) => ({
    file_id: f.id,
    role: f.role,
    slot: f.slot,
    name: f.name,
    size: f.size,
    file_type: f.file_type,
    secure: f.secure,
    host: HOST(f.secure),
    uploaded: receipts.has(f.id),
    uploaded_at: receipts.has(f.id) ? (s.send?.updated_at ?? null) : null,
    url: receipts.has(f.id) ? `https://${f.secure ? 'pfp' : 'x19.fp'}.ps.netease.com/file/${(f.id * 2654435761).toString(16).padStart(8, '0')}a3f1` : null,
  }))
  const info = typeof s.form.info === 'string' ? s.form.info : ''
  const infoOut = info.replace(/src="arris-file:(\d+)"/g, (_m, id: string) => {
    const f = files.find((x) => x.id === Number(id))
    if (!f) return `src="arris-file:${id}"`
    const p = previewFiles.find((x) => x.file_id === f.id)
    return `src="${p?.url ?? `<回执里的 url：文件 #${f.id}（${f.name}）>`}"`
  })
  const channel = files.filter((f) => f.role === 'image').map((f) => ({ channel_id: f.slot, channel_url: ref(f), version: env.slotVersion(s.account_id, f.slot ?? 0) }))
  const video = files.find((f) => f.role === 'video')
  const cover = files.find((f) => f.role === 'video_cover')
  const videoList = video ? [{ ...(cover ? { cover: ref(cover) } : {}), size: video.size, url: ref(video) }] : []
  const proof = files.find((f) => f.role === 'proof')
  const pkg = files.filter((f) => f.role === 'package').map((f) => ({ add_version: true, mc_version: [], res_name: f.name, res_url: ref(f) }))
  const f = s.form
  const name = typeof f.item_name === 'string' ? f.item_name.trim() : ''
  const prereq = Array.isArray(f.prerequisite_item_ids) && f.prerequisite_item_ids.length > 0 ? f.prerequisite_item_ids : null
  if (s.kind === 'new') {
    const free = f.price_type !== 'diamond'
    const body = sorted({
      item_id: '',
      item_name: name,
      info: infoOut,
      pri_type: 2,
      sub_type: f.sub_type ?? null,
      mod_second_type: f.mod_second_type ?? null,
      mod_version: f.mod_version ?? null,
      mc_version: [],
      label_type_list: f.label_type_list ?? [],
      tags: (Array.isArray(f.tags) ? f.tags : []).map((t) => ({ name: t.name, source: t.source ?? 0 })),
      update_summary: typeof f.update_summary === 'string' ? f.update_summary : '',
      charge_type: 'worlds',
      charge_desc: `${name}付费备注`,
      is_check_apply: false,
      is_original: f.is_original === true,
      price_type: free ? 'free' : 'diamond',
      price: free ? 0 : (f.price ?? 0),
      price_rank: free ? -4 : (f.price_rank ?? null),
      res: pkg,
      channel,
      video_info_list: videoList,
      ...(prereq ? { prerequisite_items: prereq.map((id) => ({ item_id: id, item_name: '核心前置库' })), prerequisite_item_ids: prereq } : {}),
      ...(f.is_original === false && proof ? { corp_proof_image: ref(proof) } : {}),
    })
    return {
      kind: 'new',
      state: s.state,
      phase: s.state === 'sending' ? (s.send?.phase ?? '') : '',
      blockers: checks.blockers,
      blocker_details: checks.details,
      warnings: checks.warnings,
      warning_details: checks.warningDetails,
      files: previewFiles,
      method: 'POST',
      path: 'items/categories/pe/upload',
      body,
      base_from: 'none',
      removed_keys: [],
      changed_keys: [],
      drifted: [],
      receipts_oldest_at: receiptsOldestOf(s),
      receipts_valid_until: receiptsOldestOf(s) === null ? null : (receiptsOldestOf(s) ?? 0) + RECEIPT_MAX_AGE,
      unverified: unverifiedOf(s, files, false, []),
      sent_body: s.send?.sentBody ? structuredClone(s.send.sentBody) : null,
    }
  }
  // 更新：最新详情整份往返，资料里相对于快照改过的键合进去
  const snapshot = s.base?.snapshot?.form ?? {}
  const latest = env.latestOf(s) ?? snapshot
  const keys = ['item_name', 'info', 'update_summary', 'sub_type', 'mod_second_type', 'mod_version', 'label_type_list', 'tags', 'discount', 'is_original'] as const
  const changed: string[] = keys.filter((k) => f[k] !== undefined && !same(f[k], snapshot[k]))
  if (files.some((x) => x.role === 'image')) changed.push('channel')
  if (files.some((x) => x.role === 'package')) changed.push('res')
  if (video || cover) changed.push('video_info_list')
  const itemId = env.itemIdOf(s)
  const merged: Record<string, unknown> = {
    item_id: itemId,
    pri_type: 2,
    item_name: changed.includes('item_name') ? name : latest.item_name,
    info: changed.includes('info') ? infoOut : latest.info,
    sub_type: changed.includes('sub_type') ? f.sub_type : latest.sub_type,
    mod_second_type: latest.mod_second_type,
    mod_version: changed.includes('mod_version') ? f.mod_version : latest.mod_version,
    label_type_list: changed.includes('label_type_list') ? f.label_type_list : latest.label_type_list,
    tags: changed.includes('tags') ? f.tags : latest.tags,
    update_summary: typeof f.update_summary === 'string' ? f.update_summary : '',
    price_type: latest.price_type,
    price: latest.price,
    price_rank: latest.price_rank,
    discount: changed.includes('discount') ? f.discount : (latest.discount ?? []),
    is_original: latest.is_original,
    channel: [
      ...[3, 5, 6, 1001, 1002]
        .filter((slot) => !channel.some((c) => c.channel_id === slot))
        .map((slot) => ({ channel_id: slot, channel_url: `https://x19.fp.ps.netease.com/file/5f3c${slot}a9e2`, version: env.slotVersion(s.account_id, slot) })),
      ...channel,
    ],
    ...(pkg.length > 0 ? { res: pkg } : {}),
    is_check_apply: false,
  }
  const drifted = keys
    .filter((k) => !same(snapshot[k], latest[k]))
    .map((k) => ({ key: k, snapshot: snapshot[k] ?? null, latest: latest[k] ?? null, overwritten: changed.includes(k) }))
  return {
    kind: 'update',
    state: s.state,
    phase: s.state === 'sending' ? (s.send?.phase ?? '') : '',
    blockers: checks.blockers,
    blocker_details: checks.details,
    warnings: checks.warnings,
    warning_details: checks.warningDetails,
    files: previewFiles,
    method: 'POST',
    path: `items/categories/pe/${itemId}/update`,
    body: merged,
    base_from: s.state === 'approved' ? 'snapshot' : 'latest',
    removed_keys: ['create_time', 'update_time', 'item_status', 'item_version', 'dlc_info', 'pri_effect_type'],
    changed_keys: changed,
    drifted,
    receipts_oldest_at: receiptsOldestOf(s),
    receipts_valid_until: receiptsOldestOf(s) === null ? null : (receiptsOldestOf(s) ?? 0) + RECEIPT_MAX_AGE,
    unverified: unverifiedOf(s, files, true, changed),
    sent_body: s.send?.sentBody ? structuredClone(s.send.sentBody) : null,
  }
}

// ───────────────────────── 推进（这次页面里发起的） ─────────────────────────

/** 一件新作品的编号（示例）：19 位数字。 */
export function sampleItemId(id: number): string {
  return `46209${String(7_301_000_000 + id * 7919).padStart(14, '0')}`.slice(0, 19)
}

/** 写作品的结果（示例按 record.outcome 演）。 */
function finishWrite(s: SendSubject, env: SendEnv) {
  const r = s.send
  if (!r) return
  const now = env.now()
  r.writes++
  r.phase = ''
  r.clock = null
  r.sentBody = previewOf(s, env).body
  r.updated_at = now
  switch (r.outcome) {
    case 'ok':
      s.state = 'sent'
      s.ended_at = now
      Object.assign(r, {
        result: 'ok',
        error_code: '',
        reason: '',
        http_status: 200,
        item_id: s.kind === 'new' ? sampleItemId(s.id) : env.itemIdOf(s),
        item_status: s.kind === 'new' ? 'init' : 'online',
        item_version: s.kind === 'new' ? '1.0' : '1.1',
        finished_at: now,
      })
      break
    case 'rejected':
      s.state = 'failed'
      Object.assign(r, { result: 'rejected', error_code: 'netease_rejected', reason: '网易拒绝了写作品的请求', http_status: 200, netease_status: 'params error', netease_msg: '参数错误' })
      r.receipts = []
      break
    case 'unknown':
      s.state = 'unknown'
      Object.assign(r, { result: 'unknown', error_code: 'write_unknown', reason: '写作品的请求 2 分钟没有回复', http_status: null, uncertainAt: now, check: null, cleanChecks: [] })
      break
    case 'queued':
      s.state = 'confirm_queue'
      Object.assign(r, { result: 'queued', error_code: 'need_check_apply', reason: '网易要排队确认，回复里没有作品编号', http_status: 200, queue_length: 7, uncertainAt: now, check: null })
      break
  }
  env.touch(s)
}

/** 按真实时间推进这次页面里发起的发送：传文件 → 待确认（或直接写）→ 写作品中 → 结果。 */
export function settleSend(s: SendSubject, env: SendEnv): void {
  const r = s.send
  if (!r?.clock || s.state !== 'sending') return
  const elapsed = (Date.now() - r.clock.phaseMs) / 1000
  if (r.phase === 'uploading') {
    let budget = elapsed * SEND_SPEED
    const need = sendFilesOf(s).filter((f) => !r.receipts.includes(f.id))
    for (const f of need) {
      if (budget >= f.size) {
        budget -= f.size
        if (r.receipts.length === 0) r.receiptsAt = env.now()
        r.receipts.push(f.id)
        r.currentSent = null
        continue
      }
      r.currentSent = Math.floor(budget)
      return
    }
    // 传完了：停下等确认，或者直接写
    r.currentSent = null
    r.phase = r.pause_before_commit ? 'awaiting_commit' : 'committing'
    r.clock = r.pause_before_commit ? null : { phaseMs: Date.now() }
    r.updated_at = env.now()
    return
  }
  if (r.phase === 'committing' && elapsed >= 1) {
    r.phase = 'writing'
    r.clock = { phaseMs: Date.now() }
    return
  }
  if (r.phase === 'writing' && elapsed >= 2.5) finishWrite(s, env)
}

// ───────────────────────── 动作 ─────────────────────────

/** 发往网易（approved / failed → sending/uploading）。调用方先查过权限、revision。 */
export function startSend(s: SendSubject, env: SendEnv, by: number, pause: boolean, confirmedSamePackage = false): void {
  const checks = dropConfirmed(sendChecks(s, env), confirmedSamePackage)
  if (checks.blockers.length > 0) {
    env.reject(409, 'send_blocked', `不能发：${checks.blockers.map((b) => checks.details[b]).join('；')}`, { reasons: checks.blockers })
  }
  const now = env.now()
  const prev = s.send
  s.state = 'sending'
  s.send = blankSend({
    ...(prev
      ? {
          receipts: prev.result === 'rejected' ? [] : prev.receipts,
          writes: prev.writes,
          uncertainAt: prev.uncertainAt,
          baseline: prev.baseline,
          newItems: prev.newItems,
          sentBody: prev.sentBody,
          item_id: prev.item_id,
          outcome: prev.outcome === 'ok' ? 'ok' : prev.outcome,
        }
      : {}),
    phase: 'uploading',
    pause_before_commit: pause,
    started_by: by,
    started_at: now,
    updated_at: now,
    clock: { phaseMs: Date.now() },
  })
  // 示例：失败之后再发的按成功演
  if (prev && prev.result !== 'ok') s.send.outcome = 'ok'
  env.touch(s)
}

/** 确认写作品（待确认 → 写作品中）。 */
/**
 * 确认之前看回执的年龄（同 receiptsFresh）：最早的一份超过 2 小时就不写，回执作废、状态收成发送失败（receipts_stale），回 409。
 * 调用方在身份确认之前调用。
 */
export function checkReceiptsFresh(s: SendSubject, env: SendEnv): void {
  const r = s.send
  const oldest = receiptsOldestOf(s)
  if (!r || oldest === null || env.now() - oldest <= RECEIPT_MAX_AGE) return
  const at = new Date((oldest + 8 * 3600) * 1000).toISOString()
  const reason = `最早的一份回执传了超过 2 小时（${at.slice(5, 10)} ${at.slice(11, 16)} 传的），网易还认不认没验过：没有写作品，回执已作废，重新发往网易会重传全部文件`
  s.state = 'failed'
  Object.assign(r, { phase: '', result: 'failed', error_code: 'receipts_stale', reason, receipts: [], receiptsAt: null, clock: null, updated_at: env.now() })
  env.touch(s)
  env.reject(409, 'receipts_stale', reason)
}

export function commitSend(s: SendSubject, env: SendEnv): void {
  const r = s.send
  if (!r) return
  r.phase = 'committing'
  r.clock = { phaseMs: Date.now() }
  r.updated_at = env.now()
  env.touch(s)
}

/** 取消发送（传文件中、待确认、等确认排队 → 已批准）；已传的回执留着。 */
export function cancelSend(s: SendSubject, env: SendEnv): void {
  const r = s.send
  if (!r) return
  s.state = 'approved'
  r.phase = ''
  r.clock = null
  r.currentSent = null
  r.updated_at = env.now()
  env.touch(s)
}

/** 核对（结果不明、等确认排队）：只读网易。 */
export function checkSend(s: SendSubject, env: SendEnv): void {
  const r = s.send
  if (!r) return
  const now = env.now()
  const retry = retryGateOf(s, env)
  const waitUntil = retry?.wait_until ?? now
  if (s.kind === 'new') {
    let found: SendCheckItem[]
    let outcome: SendCheck['outcome']
    const listProblem = r.listIncomplete
    let ref: UncertainRef | null = null
    if (foundBeforeWrite(s) && r.uncertainCreateId !== null) {
      ref = env.uncertain.ref(r.uncertainCreateId)
      // 那一条已经认领了作品、资源包一样的：found 是认领的那件（不能算成功、不能再发）
      found = ref && (ref.resolution === '' || ref.claimed) ? env.uncertain.found(r.uncertainCreateId) : []
      outcome = found.some((x) => x.match === 'same') ? 'matched' : blockingItems(found).length > 0 ? 'found' : 'none'
    } else if (r.item_id) {
      found = [{ item_id: r.item_id, name: typeof s.form.item_name === 'string' ? s.form.item_name : '', status: 'init', create_time: '', same_name: true, after_write: true, recorded: true, match: '', match_by: '', match_reason: '' }]
      outcome = 'created'
    } else {
      found = r.newItems.toSorted((a, b) => Number(b.same_name) - Number(a.same_name)).map((x) => ({ ...x }))
      // 平台自己认：认出来是它的只能算成功；认出来不是它的不挡；列表不完整的这一次不算有效核对
      if (found.some((x) => x.match === 'same')) {
        outcome = 'matched'
        r.cleanChecks = []
      } else if (blockingItems(found).length > 0) {
        outcome = 'found'
        r.cleanChecks = []
      } else {
        outcome = 'none'
        if (listProblem === '' && now >= waitUntil) r.cleanChecks = [...r.cleanChecks, now]
      }
    }
    r.listIncomplete = ''
    r.check = {
      kind: 'new',
      checked_at: now,
      outcome,
      list_incomplete: listProblem !== '',
      list_problem: listProblem,
      found,
      diffs: [],
      compared: 0,
      version_before: '',
      version_now: '',
      can_mark_sent: (r.item_id !== '' || blockingItems(found).length > 0) && !ref?.claimed,
      can_retry: false,
      uncertain_create: ref,
    }
  } else {
    const u = r.updateCheck ?? { diffs: [], compared: 6, versionBefore: '1.0', versionNow: '1.0', outcome: 'not_applied' as const }
    r.check = {
      kind: 'update',
      checked_at: now,
      outcome: u.outcome,
      list_incomplete: false,
      list_problem: '',
      found: [],
      diffs: structuredClone(u.diffs),
      compared: u.compared,
      version_before: u.versionBefore,
      version_now: u.versionNow,
      can_mark_sent: true,
      can_retry: false,
    }
  }
  r.updated_at = now
  env.touch(s)
}

/** 定结论之前先回答的拒绝（同 CheckResolve）：没核对、再发的条件不够、没带确认字段、编号不对。 */
export function checkResolveInput(s: SendSubject, env: SendEnv, input: SendResolveInput): void {
  const r = s.send
  if (!r?.check) env.reject(409, 'check_required', '先核对，再定结论')
  if (!['sent', 'retry', 'abandon', 'different_work'].includes(input.decision)) env.reject(400, 'bad_decision', 'decision 是 sent、retry、abandon 或 different_work')
  // 那一条已经认领了作品、这一份的资源包和它一样：只能放弃
  const claimed = r?.check?.uncertain_create?.claimed === true
  if (claimed && input.decision !== 'abandon') {
    env.reject(409, 'same_work_claimed', `${r?.check?.found[0]?.match_reason || '这个资源包已经建成了作品'}：只能放弃`)
  }
  if (input.decision === 'different_work') {
    const chk = r?.check
    const ref = chk?.uncertain_create
    if (!foundBeforeWrite(s) || !ref || !chk) return env.reject(409, 'not_applicable', '只有写之前被账号名下那条未了结的新建挡住、认出了那次建成的作品（error_code uncertain_create_found）的新建能定成另一件作品')
    const sameItems = chk.found.filter((x) => !x.recorded && x.match === 'same')
    if (ref.resolution !== '') env.reject(409, 'check_outdated', '那一条已经了结了：再核对一次')
    if (sameItems.length === 0) return env.reject(409, 'check_not_matched', '最近一次核对没有认出那次建成的作品：先核对；认不出的等账号名下那一条了结')
    if (ref.same_work) {
      const sole = sameItems.find((x) => x.match_by !== 'md5') ?? (sameItems.length === 1 ? sameItems[0] : undefined)
      env.reject(409, 'same_work', `这一份的资源包和那次新建的一样，是同一件作品：只能算成功并选中 ${sole?.item_id ?? '认出来的那件'}`)
    }
    const hit = pickRecognized(chk.found, input.item_id ?? '', '那次建成的', env)
    const title = typeof s.form.item_name === 'string' ? s.form.item_name : ''
    if (title !== '' && normName(hit.name) === normName(title)) {
      env.reject(409, 'same_name_as_found', `认出来的那件和这一份同名（${hit.name}），又认出来是同一件：要另建一件先改名`)
    }
    if (input.confirmed_different_work !== true) env.reject(400, 'confirmation_required', '要带 confirmed_different_work: true：确认认出来的那件是另一件作品、这一份要另建一件')
    if (env.uncertain.ref(ref.id)?.resolution) env.reject(409, 'check_outdated', '账号名下那一条未了结的新建已经了结了：再核对一次')
    return
  }
  if (input.decision === 'abandon') {
    if (input.confirmed_abandon !== true) env.reject(400, 'confirmation_required', '放弃要带 confirmed_abandon: true')
    return
  }
  if (input.decision === 'retry') {
    const g = retryGateOf(s, env)
    if (g && !g.allowed) env.reject(409, g.blocked, g.reason, g.blocked === 'retry_too_soon' ? { retry_after: g.wait_seconds } : undefined)
    if (input.confirmed_not_on_netease !== true) env.reject(400, 'confirmation_required', '再发之前要确认已经在网易的网页上看过没有建成（没有生效）')
    return
  }
  // 写之前被账号名下那条挡住的：那一条已经了结 → 再核对；那一条的提交还没定结论 → 先在那份上定（免得两份都认同一件）
  if (input.decision === 'sent' && foundBeforeWrite(s) && r?.uncertainCreateId != null) {
    const ref = env.uncertain.ref(r.uncertainCreateId)
    if (!ref || ref.resolution !== '') env.reject(409, 'check_outdated', '账号名下那一条未了结的新建已经了结了：再核对一次')
    if (ref?.submission_id != null && ['sending', 'unknown', 'confirm_queue'].includes(env.uncertain.submissionState(ref.submission_id))) {
      env.reject(409, 'uncertain_create_open', `那次新建的提交 ${ref.submission_id} 还没定结论：先在那份提交上核对、定结论`)
    }
  }
  if (s.kind === 'new') {
    const recorded = r?.item_id ?? ''
    const recognized = r?.check?.found.some((x) => !x.recorded && x.match === 'same') ?? false
    if (recorded) {
      if (input.item_id && input.item_id !== recorded) env.reject(400, 'bad_item_id', '编号已经落库：只能是那一件')
    } else if (recognized && r?.check) {
      const matched = pickRecognized(r.check.found, input.item_id ?? '', '这次建成的', env)
      // 只凭资源包 md5 认出来的（b117）：要人确认在网易的网页上看过、确实是这次建的
      if (matched.match_by === 'md5' && input.confirmed_platform_created !== true) {
        env.reject(400, 'confirmation_required', `作品 ${matched.item_id} 只有资源包的 md5 和这次的一样（文件的地址一个都不同）：可能是那次建成的，也可能是有人用同一个资源包另建的。在网易的网页上看过、确实是这次建的，带 confirmed_platform_created: true；不是的话放弃`)
      }
    } else if (!r?.check?.found.some((x) => x.item_id === input.item_id && x.match !== 'different')) {
      env.reject(400, 'bad_item_id', 'item_id 要是核对找到的、没认出不是它的作品之一')
    }
  }
}

/**
 * 平台认出来的（same）该怎么选（同 recognized，b119）：有凭文件地址认出来的就是它（不给 item_id 就是它，不要确认；只凭 md5 的不能选）；
 * 没有的，只凭 md5 的一件就是它、几件要用 item_id 指明（400 item_id_required），都要带 confirmed_platform_created。返回选中的那件。
 */
export function pickRecognized(found: readonly SendCheckItem[], itemId: string, what: string, env: Pick<SendEnv, 'reject'>): SendCheckItem {
  const recognized = found.filter((x) => !x.recorded && x.match === 'same')
  const url = recognized.find((x) => x.match_by !== 'md5')
  if (url) {
    if (itemId && itemId !== url.item_id) env.reject(400, 'bad_item_id', `凭文件的地址认出来${what}是作品 ${url.item_id}：只能选它（item_id 不给，或者给它）；只凭资源包 md5 认出来的不能选`)
    return url
  }
  const md5 = recognized.filter((x) => x.match_by === 'md5')
  const ids = md5.map((x) => x.item_id).join('、')
  if (!itemId) {
    if (md5.length > 1) {
      env.reject(400, 'item_id_required', `只凭资源包的 md5 认出来的有 ${md5.length} 件（${ids}）：可能都是有人用同一个资源包另建的，也可能其中一件是${what}——在网易的网页上看过之后用 item_id 指明是哪一件`)
    }
    return md5[0] as SendCheckItem
  }
  return md5.find((x) => x.item_id === itemId) ?? env.reject(400, 'bad_item_id', `平台只凭资源包 md5 认出来的是 ${ids}：item_id 要是其中之一`)
}

/** 定结论（同 Resolve）：算成功 → 已传到网易；再发 → 回到待确认（文件不重传）。调用方先跑过 checkResolveInput。 */
export function resolveSend(s: SendSubject, env: SendEnv, input: SendResolveInput, by = 0): void {
  const r = s.send
  if (!r) return
  const now = env.now()
  const blockedBy = foundBeforeWrite(s) ? r.uncertainCreateId : null
  if (input.decision === 'abandon') {
    // 放弃：平台不再往网易写；之前那次写有没有生效不确定，提交结束（已撤销）
    s.state = 'cancelled'
    s.ended_at = now
    Object.assign(r, { phase: '', abandoned_at: now, clock: null })
  } else if (input.decision === 'sent') {
    const recognized = r.check?.found.some((x) => !x.recorded && x.match === 'same') ?? false
    const matched = recognized && r.check ? pickRecognized(r.check.found, input.item_id ?? '', '这次建成的', env).item_id : ''
    const id = s.kind === 'new' ? r.item_id || matched || (input.item_id ?? '') : env.itemIdOf(s)
    const hit = r.check?.found.find((x) => x.item_id === id)
    s.state = 'sent'
    s.ended_at = now
    Object.assign(r, { result: 'ok', error_code: '', reason: '核对后算成功', item_id: id, item_status: hit?.status ?? (s.kind === 'new' ? 'init' : 'online'), finished_at: now, phase: '' })
    // 选中的就是账号名下那条未了结的新建建成的：一并了结它
    if (blockedBy !== null) env.uncertain.resolve(blockedBy, id, by)
  } else if (input.decision === 'different_work') {
    // 认出来的那件是另一件作品：了结那一条（matched），这一份回到待确认、照常发
    const hit = r.check ? pickRecognized(r.check.found, input.item_id ?? '', '那次建成的', env) : undefined
    if (blockedBy !== null && hit) env.uncertain.resolve(blockedBy, hit.item_id, by)
    s.state = 'sending'
    Object.assign(r, { phase: 'awaiting_commit', check: null, clock: null, outcome: 'ok', uncertainCreateId: null, error_code: '', reason: '' })
  } else {
    s.state = 'sending'
    Object.assign(r, { phase: 'awaiting_commit', check: null, clock: null, outcome: 'ok', uncertainCreateId: null })
  }
  r.updated_at = now
  env.touch(s)
}

/** 比作品名用的规整：去掉首尾空白、连续空白并成一个。 */
const normName = (name: string) => name.trim().replace(/\s+/g, ' ')
