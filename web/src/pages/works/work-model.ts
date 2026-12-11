/*
 * 作品操作（提审、撤回提审、挂到主包）不涉及 React 的部分：状态、代号、核对结论的叫法；提审时刻（网易给的 UTC 原文）怎么读；
 * 确认排队那一条未核实的提醒；没生效还要等多久；挂到主包要发的名单、少了的副包。node --test 直接加载（运行时只用相对路径 +
 * .ts 导入）。
 *
 * 术语：作品操作、提审、撤回提审、挂到主包、确认排队、核对、定结论（生效了 / 没生效）；状态——排队中、发送中、已生效、网易拒绝、
 * 没发出、结果不明、等确认排队；主包已挂 / 主包未挂。「审批」是平台内部的，「审核」是网易的。
 */
import type {
  SlaveRef,
  WorkBlocker,
  WorkPrice,
  WorkLifecycleKind,
  WorkOperation,
  WorkOperationKind,
  WorkOperationState,
  WorkPreview,
  WorkRelatedChange,
  WorkSlaveEntry,
  WorkUnverified,
  WorkView,
} from '@/types/works'

export type Tone = 'neutral' | 'ok' | 'warn' | 'bad'

const STATES: Record<WorkOperationState, { tone: Tone; label: string }> = {
  pending: { tone: 'neutral', label: '排队中' },
  writing: { tone: 'warn', label: '发送中' },
  done: { tone: 'ok', label: '已生效' },
  rejected: { tone: 'bad', label: '网易拒绝' },
  failed: { tone: 'bad', label: '没发出' },
  unknown: { tone: 'bad', label: '结果不明' },
  queue_confirm: { tone: 'warn', label: '等确认排队' },
  not_done: { tone: 'neutral', label: '没生效' },
}

/** 操作状态的标签；后端以后加的原样给出。 */
export function workStateTag(state: string): { tone: Tone; label: string } {
  return STATES[state as WorkOperationState] ?? { tone: 'neutral', label: state }
}

export const KIND_LABEL: Record<WorkOperationKind, string> = {
  apply_review: '提审',
  cancel_review: '撤回提审',
  attach_master: '挂到主包',
  online: '上架',
  appoint_online: '预约上架',
  cancel_appoint: '取消预约',
  delete: '删除作品',
  self_test: '自测',
  cancel_self_test: '取消自测',
  change_price: '改价',
}

/** 自测中、自测准备中（这时不给提审、删除作品：先取消自测）。 */
export const isSelfTesting = (status: string) => status === 'self_test' || status === 'self_test_prepare'

/** 自测中时提审、删除作品被挡住的说法。 */
export const SELF_TEST_HINT = '自测中：先取消自测'

/** 自测中的作品上，提审、删除作品挡住的原因用 SELF_TEST_HINT 说（别的照短词）。 */
export function selfTestBlocked(status: string, kind: WorkOperationKind): boolean {
  return isSelfTesting(status) && (kind === 'apply_review' || kind === 'delete')
}

/** 等确认排队按种类取的词：确认框里摆的那一项、再发一次的那一句。 */
export function queueWords(kind: string): { field: string; resend: string } {
  if (kind === 'self_test') return { field: '方式', resend: '同样的自测申请带 is_check_apply: true 再发一次。' }
  return { field: '审核备注', resend: '同样的审核备注带 is_check_apply: true 再发一次。' }
}

/** 上架、预约上架、取消预约、删除作品（预览会读网易）。 */
export const LIFECYCLE_KINDS: readonly WorkLifecycleKind[] = ['online', 'appoint_online', 'cancel_appoint', 'delete']

export const isLifecycle = (kind: string): kind is WorkLifecycleKind => (LIFECYCLE_KINDS as readonly string[]).includes(kind)

export function kindLabel(kind: string): string {
  return KIND_LABEL[kind as WorkOperationKind] ?? kind
}

/** 一次操作的种类名：认识的用统一的叫法，不认识的用后端的 kind_label。 */
export function opKindLabel(op: Pick<WorkOperation, 'kind' | 'kind_label'>): string {
  return KIND_LABEL[op.kind as WorkOperationKind] ?? (op.kind_label || op.kind)
}

/** 排队中、发送中（还在往前走的，每 2 秒重取）。 */
export const isActive = (state: string) => state === 'pending' || state === 'writing'

/** 结果不明、等确认排队（还没定结论的）。 */
export const isOpen = (state: string) => state === 'unknown' || state === 'queue_confirm'

/** 不能做的原因的短词（detail 照显示）。 */
const BLOCKS: Readonly<Record<string, string>> = {
  sender_unavailable: '服务未接上网易',
  not_supported: '不是手机版',
  listing_missing: '作品列表里看不到',
  account_inactive: '网易账号已停用',
  status_unknown: '状态没读到',
  status_not_allowed: '状态不允许',
  account_busy: '账号在写',
  submission_open: '有提交没了结',
  operation_open: '有操作没定结论',
  master_not_candidate: '主包不可选',
  already_attached: '已挂到主包',
  list_failed: '读作品列表失败',
  list_incomplete: '作品列表不完整',
  master_missing: '列表里没有主包',
  master_not_online: '主包未上架',
  master_read_failed: '读主包失败',
  master_shape_unknown: '主包的形状认不出',
  master_not_master: '选的不是主包',
  base_read_failed: '读这件作品失败',
  self_shape_unknown: '这件的形状认不出',
  already_slave: '已是别的主包的副包',
  self_is_master: '这件自己是主包',
  master_lost_slaves: '以前挂过的副包不在名单里',
  deleted_on_netease: '已在网易删除',
  has_slaves: '主包名下有副包',
  is_slave: '副包',
  name_changed: '作品名变了',
  has_pc_twin: '同步过电脑版',
  no_appointment: '没有预约',
  price_type_fixed: '不是钻石定价',
  price_options_unavailable: '定价档位没读到',
  price_unchanged: '现价就是这一档',
  price_step_too_large: '不是相邻的一档',
  price_cooldown: '改价冷却中',
  price_quota: '30 天内次数已满',
  has_discount: '有折扣或活动',
  has_channel_price: '开了渠道价',
  price_shape_unknown: '定价读不出',
  price_table_mismatch: '和档位表对不上',
}

export function blockLabel(code: string): string {
  return BLOCKS[code] ?? code
}

/** 失败、结果不明的代号：短词和停在哪一步（准备 / 写）。 */
const ERRORS: Readonly<Record<string, { label: string; stage: 'prepare' | 'write' }>> = {
  sender_unavailable: { label: '服务未接上网易', stage: 'prepare' },
  list_failed: { label: '读作品列表失败', stage: 'prepare' },
  listing_missing: { label: '作品列表里看不到', stage: 'prepare' },
  status_not_allowed: { label: '状态不允许', stage: 'prepare' },
  account_busy: { label: '账号在写', stage: 'prepare' },
  submission_open: { label: '有提交没了结', stage: 'prepare' },
  operation_open: { label: '有操作没定结论', stage: 'prepare' },
  account_inactive: { label: '网易账号已停用', stage: 'prepare' },
  not_supported: { label: '不是手机版', stage: 'prepare' },
  changed_before_confirm: { label: '确认前状态变了，没发', stage: 'prepare' },
  list_incomplete: { label: '作品列表不完整', stage: 'prepare' },
  stale_pending: { label: '排了太久没发', stage: 'prepare' },
  master_not_candidate: { label: '主包不可选', stage: 'prepare' },
  master_missing: { label: '列表里没有主包', stage: 'prepare' },
  master_not_online: { label: '主包未上架', stage: 'prepare' },
  master_read_failed: { label: '读主包失败', stage: 'prepare' },
  master_shape_unknown: { label: '主包的形状认不出', stage: 'prepare' },
  master_not_master: { label: '选的不是主包', stage: 'prepare' },
  base_read_failed: { label: '读这件作品失败', stage: 'prepare' },
  self_shape_unknown: { label: '这件的形状认不出', stage: 'prepare' },
  already_slave: { label: '已是别的主包的副包', stage: 'prepare' },
  self_is_master: { label: '这件自己是主包', stage: 'prepare' },
  already_attached: { label: '已挂上，没发', stage: 'prepare' },
  slaves_missing: { label: '原有的副包少了', stage: 'write' },
  list_changed: { label: '主包的名单在预览之后变了，重新预览', stage: 'prepare' },
  master_lost_slaves: { label: '以前挂过的副包不在名单里', stage: 'prepare' },
  related_changed: { label: '主包或副包变了', stage: 'write' },
  rejected_unverified: { label: '被拒之后没读到主包', stage: 'write' },
  has_slaves: { label: '主包名下有副包', stage: 'prepare' },
  is_slave: { label: '副包', stage: 'prepare' },
  name_changed: { label: '作品名变了', stage: 'prepare' },
  appoint_time_passed: { label: '预约时刻已过', stage: 'prepare' },
  deleted_on_netease: { label: '已在网易删除', stage: 'prepare' },
  has_pc_twin: { label: '同步过电脑版', stage: 'prepare' },
  unexpected_online: { label: '取消预约后作品已上架', stage: 'write' },
  appoint_time_mismatch: { label: '网易记的预约时刻不一样', stage: 'write' },
  netease_rejected: { label: '网易拒绝', stage: 'write' },
  netease_no_login: { label: '网易账号未登录', stage: 'write' },
  netease_unavailable: { label: '没发出去', stage: 'write' },
  write_unknown: { label: '写的结果不明', stage: 'write' },
  interrupted: { label: '发送时服务中断', stage: 'write' },
  need_check_apply: { label: '要排队确认', stage: 'write' },
  queue_again: { label: '确认后仍要排队', stage: 'write' },
  not_reflected: { label: '列表里没看到变化', stage: 'write' },
  price_type_fixed: { label: '不是钻石定价', stage: 'prepare' },
  price_options_unavailable: { label: '定价档位没读到', stage: 'prepare' },
  price_unchanged: { label: '现价就是这一档', stage: 'prepare' },
  price_step_too_large: { label: '不是相邻的一档', stage: 'prepare' },
  price_cooldown: { label: '改价冷却中', stage: 'prepare' },
  price_quota: { label: '30 天内次数已满', stage: 'prepare' },
  has_discount: { label: '有折扣或活动', stage: 'prepare' },
  has_channel_price: { label: '开了渠道价', stage: 'prepare' },
  price_shape_unknown: { label: '定价读不出', stage: 'prepare' },
  price_table_mismatch: { label: '和档位表对不上', stage: 'prepare' },
  price_mismatch: { label: '读到的定价不是发出去的', stage: 'write' },
}

/** 只摆停在哪一步、不另写短词的代号：说明照后端给的（not_reflected 改价说详情里的定价没变，别的说作品列表里还没看到变化）。 */
const REASON_ONLY: ReadonlySet<string> = new Set(['not_reflected'])

/** 一次操作的代号短词（「停在」那一项）；说明照后端的那几种为空串。 */
export function opErrorLabel(code: string): string {
  return REASON_ONLY.has(code) ? '' : errorLabel(code)
}

export function errorLabel(code: string): string {
  return ERRORS[code]?.label ?? code
}

/** 停在哪：「准备」「写」；不认识的为空串。 */
export function errorStage(code: string): string {
  const e = ERRORS[code]
  return e ? (e.stage === 'prepare' ? '准备' : '写') : ''
}

/** 核对的结论。 */
const OUTCOMES: Readonly<Record<string, { tone: Tone; label: string }>> = {
  effective: { tone: 'ok', label: '生效了' },
  not_effective: { tone: 'neutral', label: '没生效' },
  unclear: { tone: 'warn', label: '看不出来' },
}

export function outcomeTag(outcome: string): { tone: Tone; label: string } {
  return OUTCOMES[outcome] ?? { tone: 'neutral', label: outcome }
}

/** 网易给的时刻原文（2026-12-07T03:12:40.000000+00:00）→ Unix 秒；空的、认不出时 null。 */
export function reviewTimeOf(text: string): number | null {
  if (!text) return null
  const ms = Date.parse(text.replace(/(\.\d{3})\d+/, '$1'))
  return Number.isFinite(ms) ? Math.floor(ms / 1000) : null
}

/** 确认排队那一条未核实的写法（置顶照显示）；没有时 null。 */
export function queueUnverified(list: readonly WorkUnverified[]): WorkUnverified | null {
  // 提审是「确认排队（…）」，自测是「自测的确认排队（…）」
  return list.find((u) => u.key.includes('确认排队')) ?? null
}

/** 「没生效」还要等几秒（到 resolve_after）；不用等、没有时 0。 */
export function notDoneWait(op: Pick<WorkOperation, 'resolve_after'>, now: number): number {
  return op.resolve_after === null ? 0 : Math.max(0, op.resolve_after - now)
}

/** 这一种操作被挡住的原因（能做时空数组）。 */
export function blockersFor(can: { blockers: Record<WorkOperationKind, WorkBlocker[]> }, kind: WorkOperationKind): WorkBlocker[] {
  return can.blockers[kind] ?? []
}

/** 审核备注最多几个字（同 MaxNoteRunes）。 */
export const MAX_NOTE = 500

/** 审核备注前端先挡一次（同 NormalizeNote 的说法）；合规时 null。 */
export function noteProblem(note: string): string | null {
  const s = note.trim()
  if (Array.from(s).length > MAX_NOTE) return `审核备注最多 ${MAX_NOTE} 个字`
  if (/<\s*\/?\s*[A-Za-z!?]/.test(s)) return '审核备注里不能有 HTML 标签'
  // oxlint-disable-next-line no-control-regex -- 就是要挡控制字符（换行、制表除外）
  if (/[\u0000-\u0008\u000B-\u001F\u007F-\u009F]/.test(s.replaceAll('\r', ''))) return '审核备注里不能有控制字符'
  return null
}

/** 网易作品状态的中文（同 netease.ItemStatusLabel）；空的写「（没读到）」，不认识的原样。 */
const NET_STATUS: Readonly<Record<string, string>> = {
  init: '待提交审核',
  preparing: '审核准备中',
  reviewing: '审核中',
  accept: '审核通过，待上架',
  reject: '审核未通过',
  online: '已上架',
  offline: '已下架',
  self_test: '自测中',
  self_test_prepare: '自测准备中',
  online_preparing: '上架准备中',
  system_offline: '系统下架',
  appoint_online: '定时上架',
}

export function netStatusLabel(status: string): string {
  if (status === '') return '（没读到）'
  return NET_STATUS[status] ?? status
}

/** 网易状态的说法：用后端给的 status_label；没给时用页面自己的叫法（同 netease.ItemStatusLabel），不认识的原样。 */
export function statusText(status: string, label: string): string {
  if (status === '') return netStatusLabel(status)
  return label || netStatusLabel(status)
}

/** 作品编号的后几位。 */
export function tailOf(id: string, n = 4): string {
  return id.length > n ? `…${id.slice(-n)}` : id
}

/**
 * 挂到主包要发的名单的一行：in_list 为 null 是没读到列表里的情况（自己那一项）；other_account 不空是平台里别的网易账号的作品
 * （不在这个账号的列表里，但不是残留）。
 */
export type SlaveRow = SlaveRef & { in_list: boolean | null; status: string; self: boolean; other_account: string }

/** 挂到主包要发的名单：dlc_info 的 slave_list（原样 + 末尾自己），没有时是主包此刻的名单；状态从主包的名单里取。 */
export function slaveRows(preview: Pick<WorkPreview, 'master' | 'dlc_info'>, selfId: string): SlaveRow[] {
  const entries = new Map((preview.master?.slaves ?? []).map((e) => [e.item_id, e]))
  const list = preview.dlc_info?.slave_list ?? preview.master?.slaves ?? []
  return list.map((x) => {
    const e = entries.get(x.item_id)
    return { item_id: x.item_id, item_name: x.item_name, in_list: e ? e.in_list : null, status: e?.status ?? '', self: x.item_id === selfId, other_account: e?.other_account ?? '' }
  })
}

/** 主包名下原有的副包此刻少了的：核对过看最近一次核对，没核对过看写完时读到的。 */
export function missingOf(op: Pick<WorkOperation, 'missing' | 'check'>): SlaveRef[] {
  return op.check ? (op.check.missing ?? []) : op.missing
}

/** 面板上给不给「挂到主包」：还没挂、不是挡在「不是手机版 add-ons」上，并且能做或者是待提交审核的作品。 */
export function offersAttach(view: Pick<WorkView, 'dlc' | 'status' | 'can'>): boolean {
  if (view.dlc !== null) return false
  if (view.can.blockers.attach_master.some((b) => b.code === 'not_supported')) return false
  return view.can.attach_master || view.status === 'init'
}

/** 确认排队还要等几秒（到 confirm_after，离第一次请求 3 分钟）；不用等、没有时 0。 */
export function confirmWait(op: Pick<WorkOperation, 'confirm_after'>, now: number): number {
  return op.confirm_after === null ? 0 : Math.max(0, op.confirm_after - now)
}

/** 此刻能不能确认排队：服务端说能，或者只差时间、时间到了（倒计时走完不用等重取）。 */
export function canConfirmNow(op: Pick<WorkOperation, 'state' | 'can' | 'blockers' | 'confirm_after'>, now: number): boolean {
  return op.can.confirm_queue || (op.state === 'queue_confirm' && op.blockers.length === 0 && op.confirm_after !== null && now >= op.confirm_after)
}

/** 此刻能不能定成 decision：服务端说能，或者看不出来（resolve_needs_web）、满 10 分钟了。 */
export function canResolveNow(op: Pick<WorkOperation, 'can' | 'resolve_after'>, decision: 'done' | 'not_done', now: number): boolean {
  const server = decision === 'done' ? op.can.resolve_done : op.can.resolve_not_done
  return server || (op.can.resolve_needs_web && op.resolve_after !== null && now >= op.resolve_after)
}

/** 名单的一行（写之前的名单、少了的、残留）：带写之前在不在作品列表里、状态。 */
export function entryRows(list: readonly (SlaveRef & Partial<Pick<WorkSlaveEntry, 'in_list' | 'status' | 'other_account'>>)[]): SlaveRow[] {
  return list.map((x) => ({ item_id: x.item_id, item_name: x.item_name, in_list: x.in_list ?? null, status: x.status ?? '', self: false, other_account: x.other_account ?? '' }))
}

const RELATED_KEYS: Readonly<Record<string, string>> = { status: '状态', apply_review_time: '提审时刻', item_version: '版本', in_list: '在不在作品列表里' }

/** 主包或原有副包变了的一样：哪一件是主包还是副包、哪一项。 */
export function relatedLabel(c: Pick<WorkRelatedChange, 'role' | 'key'>): { role: string; key: string } {
  return { role: c.role === 'master' ? '主包' : c.role === 'slave' ? '副包' : c.role, key: RELATED_KEYS[c.key] ?? c.key }
}

/** 变了的那一项的值怎么写：状态写中文、在不在列表里写在 / 不在、空的写「—」（提审时刻由页面换成北京时间）。 */
export function relatedValue(key: string, value: string): string {
  if (value === '') return '—'
  if (key === 'status') return netStatusLabel(value)
  if (key === 'in_list') return value === 'true' ? '在' : value === 'false' ? '不在' : value
  return value
}

// ───────────────────────── 上架、预约上架、取消预约、删除作品 ─────────────────────────

const REAL_STATUS: Readonly<Record<number, string>> = { 1: '在架', 8: '上过架、现在不在架', 99: '从未上架', 100: '自测' }

/** 详情里的 item_real_status；没有时「—」，不认识的原样。 */
export function realStatusLabel(n: number | null): string {
  if (n === null) return '—'
  return REAL_STATUS[n] ?? String(n)
}

/** 定价：免费、钻石 N；没读到时「—」。 */
export function priceText(type: string, price: number): string {
  if (type === 'free') return '免费'
  if (type === 'diamond') return `钻石 ${price}`
  return type ? `${type} ${price}` : '—'
}

/**
 * 预约的时刻 →「MM-DD HH:MM」（北京时间）：带时区的（…Z、…+00:00）、Unix 秒按那一刻换成北京时间；不带时区的「YYYY-MM-DD HH:MM[:SS]」
 * 就是北京时间的墙上时间（发给网易、列表里的写法）；认不出的原样。
 */
export function appointShort(text: string): string {
  const raw = text.trim()
  if (/^\d{9,11}$/.test(raw)) return bjShort(Number(raw))
  if (/^\d{4}-\d{2}-\d{2}[ T]\d{2}:\d{2}(:\d{2}(\.\d+)?)?(Z|[+-]\d{2}:?\d{2})$/.test(raw)) {
    const ms = Date.parse(raw.replace(' ', 'T').replace(/(\.\d{3})\d+/, '$1'))
    if (Number.isFinite(ms)) return bjShort(Math.floor(ms / 1000))
  }
  const m = /^\d{4}-(\d{2})-(\d{2})[ T](\d{2}):(\d{2})/.exec(raw)
  return m ? `${m[1]}-${m[2]} ${m[3]}:${m[4]}` : text
}

/** Unix 秒 → 北京时间「MM-DD HH:MM」。 */
function bjShort(t: number): string {
  const d = new Date((t + 8 * 3600) * 1000).toISOString()
  return `${d.slice(5, 10)} ${d.slice(11, 16)}`
}

const BJ = 8 * 3600

/** Unix 秒 → 北京时间的日期「YYYY-MM-DD」与时分「HH:MM」。 */
function bjParts(t: number): { date: string; time: string } {
  const d = new Date((t + BJ) * 1000).toISOString()
  return { date: d.slice(0, 10), time: d.slice(11, 16) }
}

/** 预约上架的默认时刻：明天北京时间 10:00。 */
export function defaultAppoint(now: number): { date: string; time: string } {
  return { date: bjParts(now + 24 * 3600).date, time: '10:00' }
}

/** 预约上架的时刻最早、最晚（10 分钟之后、90 天以内）。日期、时分都是北京时间的墙上时间：只用 UTC 加固定 8 小时算，不经过浏览器的时区。 */
export const APPOINT_MIN_LEAD = 10 * 60
export const APPOINT_MAX_LEAD = 90 * 24 * 3600

/** 本地先校验预约的时刻（北京时间的日期 + 时分）：对时给出请求里的写法「YYYY-MM-DD HH:MM」，不对时给出那一句。 */
export function appointCheck(date: string, time: string, now: number): { value: string | null; problem: string | null } {
  const dm = /^(\d{4})-(\d{2})-(\d{2})$/.exec(date)
  const tm = /^(\d{2}):(\d{2})$/.exec(time)
  if (!dm || !tm) return { value: null, problem: '选日期和时分' }
  const t = Date.UTC(Number(dm[1]), Number(dm[2]) - 1, Number(dm[3]), Number(tm[1]), Number(tm[2])) / 1000 - BJ
  const back = bjParts(t)
  if (!Number.isFinite(t) || back.date !== date || back.time !== time) return { value: null, problem: '没有这个时刻' }
  if (t < now + APPOINT_MIN_LEAD) return { value: null, problem: '要在 10 分钟之后' }
  if (t > now + APPOINT_MAX_LEAD) return { value: null, problem: '不能超过 90 天之后' }
  return { value: `${date} ${time}`, problem: null }
}

/** 预约的时刻能选的范围（日期输入框的 min、max）。 */
export function appointRange(now: number): { min: string; max: string } {
  return { min: bjParts(now + APPOINT_MIN_LEAD).date, max: bjParts(now + APPOINT_MAX_LEAD).date }
}

/**
 * 此刻状态下说得通的动作（不堆一排灰按钮）：能做的都算；另外未提审、审核未通过的给提审，审核中的给撤回提审，未提审的给删除作品，
 * 审核通过的给上架、预约上架，有预约的（定时上架，或网易上记着预约时刻 appoint_online_time）给取消预约；未提审的给自测，自测中、
 * 自测准备中的给取消自测；已上架、钻石定价的给改价；挂到主包另看 offersAttach。
 * 删掉了的什么都不给。
 */
export function relevantKinds(view: Pick<WorkView, 'status' | 'can' | 'deleted_on_netease' | 'appoint_online_time'>): WorkOperationKind[] {
  if (view.deleted_on_netease !== null) return []
  const s = view.status
  const want: Record<WorkOperationKind, boolean> = {
    apply_review: s === 'init' || s === 'reject',
    cancel_review: s === 'preparing' || s === 'reviewing',
    self_test: s === 'init',
    cancel_self_test: isSelfTesting(s),
    // 已上架、平台记的定价是钻石的（免费的、电脑版的不给）
    change_price: s === 'online' && !view.can.blockers.change_price.some((b) => b.code === 'price_type_fixed' || b.code === 'not_supported'),
    attach_master: false,
    online: s === 'accept',
    appoint_online: s === 'accept',
    cancel_appoint: s === 'appoint_online' || view.appoint_online_time.trim() !== '',
    delete: s === 'init',
  }
  const order: WorkOperationKind[] = ['apply_review', 'cancel_review', 'self_test', 'cancel_self_test', 'online', 'appoint_online', 'cancel_appoint', 'change_price', 'delete']
  return order.filter((k) => want[k] || view.can[k])
}

/** 删除没发出、因为作品名和网易上的不一样（name_changed）时摆的那一句。 */
export const NAME_CHANGED_TEXT = '作品名和网易上的不一样：重新预览后照预览里的名字输入'

// ───────────────────────── 改价 ─────────────────────────

/** 一个定价的钻石数：钻石定价写「600 钻」，免费写「免费」，别的原样带上定价方式。 */
export function diamondText(p: Pick<WorkPrice, 'price_type' | 'price'> | null): string {
  if (!p) return '—'
  if (p.price_type === 'diamond') return `${p.price} 钻`
  if (p.price_type === 'free') return '免费'
  return p.price_type ? `${p.price_type} ${p.price}` : '—'
}

/** 改价的「300 → 600 钻」：写之前没读到时只写「→ 600 钻」。 */
export function priceShift(before: Pick<WorkPrice, 'price_type' | 'price'> | null, after: Pick<WorkPrice, 'price_type' | 'price'> | null): string {
  const unit = (p: Pick<WorkPrice, 'price_type' | 'price'> | null) => (p && p.price_type === 'diamond' ? String(p.price) : diamondText(p))
  const tail = after && after.price_type === 'diamond' ? ' 钻' : ''
  if (!before) return `→ ${unit(after)}${tail}`
  // 两头都是钻石时单位只写一次
  if (before.price_type === 'diamond' && after?.price_type === 'diamond') return `${before.price} → ${after.price} 钻`
  return `${diamondText(before)} → ${diamondText(after)}`
}

/** 档位的「档位 0 → 1」：没有时空串。 */
export function rankShift(before: Pick<WorkPrice, 'price_rank'> | null, after: Pick<WorkPrice, 'price_rank'> | null): string {
  if (!after) return ''
  return before ? `档位 ${before.price_rank} → ${after.price_rank}` : `档位 ${after.price_rank}`
}

/** 输入的新价钻石数和选的那一档对得上（只认人自己输入的整数，前后空白不算）。 */
export function confirmPriceOk(typed: string, price: number | null): boolean {
  const t = typed.trim()
  return price !== null && /^\d{1,9}$/.test(t) && Number(t) === price
}

// ───────────────────────── 审核 ─────────────────────────

/** 一轮审核的颜色：驳回危险色，审核中、审核准备中警示色，通过了（审核通过、已上架、定时上架）成功色，别的平常色。 */
export function roundTone(status: string): Tone {
  if (status === 'reject') return 'bad'
  if (status === 'reviewing' || status === 'preparing') return 'warn'
  if (status === 'accept' || status === 'online' || status === 'appoint_online') return 'ok'
  return 'neutral'
}

/** 最近一次读网易审核反馈的结果：读到了不另说；网易说没有（从未提审）、没读成照说。 */
export function fetchText(outcome: string): string {
  if (outcome === 'none') return '网易说没有'
  if (outcome === 'failed') return '没读成'
  return ''
}
